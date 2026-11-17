// Package ui is the client's local control interface: what the settings
// window (Fyne, on Windows and Linux), the browser settings page (everywhere
// else, and as the fallback), and the tray menu all talk to.
//
// It is a small HTTP server on the loopback interface. The settings window
// runs in its own process and reaches the daemon only through it, exactly as
// the tray and the browser page do.
//
// Three reasons for a local endpoint rather than in-process calls:
//
//   - The daemon and its UI process have one narrow, authenticated boundary.
//   - Builds without cgo (arm64, headless Linux, macOS) keep a browser page
//     on the same API instead of a second implementation.
//   - The endpoint also gives the tray a deliberately limited control surface.
//
// # This server is dangerous by default, and most of this file is about that
//
// A server on 127.0.0.1 is not private. Every page the user visits can send
// requests to it, because the browser is inside the machine. Sync clients have
// shipped real vulnerabilities here, so the defences are deliberate:
//
//   - Bound to loopback only, never to 0.0.0.0.
//   - Every request must carry a session token in a header. A header, not a
//     cookie, because a cookie is attached automatically by the browser and a
//     header is not -- which makes cross-site request forgery structurally
//     impossible rather than merely defended against.
//   - The Host header is checked, because DNS rebinding turns a name the
//     attacker controls into 127.0.0.1 and gives their page a same-origin path
//     to this server. Rejecting an unexpected Host closes it.
//   - No CORS headers are ever sent. A cross-origin page therefore cannot read
//     a response even if it manages to send a request.
package ui

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	_ "embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"
)

// Server is the local control interface.
type Server struct {
	log   *slog.Logger
	token string

	listener net.Listener
	http     *http.Server

	// state is whatever the daemon wants to expose and accept. Kept as an
	// interface so this package does not depend on the engine, and can be
	// tested with a fake.
	state State
}

// State is what the UI reads and changes. The daemon implements it.
type State interface {
	// Status is the whole client's state, for the status page and the tray.
	Status(ctx context.Context) (StatusReport, error)
	// SignIn stores a server URL and token after verifying they work. It must
	// verify before storing: a credential saved without being checked produces
	// a client that looks configured and silently never syncs.
	SignIn(ctx context.Context, serverURL, token string) error
	// SignInWithBrowser opens the server's own login page in the system
	// browser and returns its URL straight away. The server handles the
	// password, second factor or single sign-on; the result is reported
	// through Status (SigningIn, then SignedIn or SignInError).
	SignInWithBrowser(ctx context.Context, serverURL string) (string, error)
	// CancelSignIn abandons a browser sign-in in progress.
	CancelSignIn(ctx context.Context) error
	// SignOut discards the stored credential.
	SignOut(ctx context.Context) error
	// Spaces lists what the signed-in account can see on the server, so the
	// settings page can offer a choice rather than asking for an opaque id.
	Spaces(ctx context.Context) ([]SpaceView, error)
	// ListFolders lists the direct subfolders of path within a space, so the
	// settings page can offer a folder tree instead of a freely typed
	// subfolder that might not exist -- the mistake that sends a mount into
	// a permanent 404 retry loop.
	ListFolders(ctx context.Context, spaceID, path string) ([]FolderView, error)
	// PickLocalFolder opens a native OS folder-choose dialog on the machine
	// running this daemon, since the settings page is a browser tab with no
	// filesystem access of its own. Returns "" with a nil error when the
	// user cancelled; a non-nil error means no picker is available at all.
	PickLocalFolder(ctx context.Context) (string, error)
	// Mounts lists configured mounts.
	Mounts(ctx context.Context) ([]MountView, error)
	// AddMount configures a new one.
	AddMount(ctx context.Context, m MountRequest) error
	// RemoveMount stops syncing one. It never deletes local files: a user
	// removing a mount is saying "stop managing this", not "throw it away".
	RemoveMount(ctx context.Context, id string) error
	// FreeUpSpace dehydrates a virtual mount's whole tree. A no-op, not an
	// error, for a mount whose backend has no such capability -- see the
	// implementation's own comment on why.
	FreeUpSpace(ctx context.Context, id string) error
	// ResyncMount rebuilds one folder from the server with a full walk,
	// keeping local files. It is the way out after a change was skipped.
	ResyncMount(ctx context.Context, id string) error
	// DismissIssues clears one folder's list of problems.
	DismissIssues(ctx context.Context, id string) error
	// SyncNow interrupts every running mount's poll wait so it starts syncing
	// immediately rather than at its next scheduled tick. A mount with
	// nothing to kick (not yet started, or stopped) is skipped, not an
	// error.
	SyncNow(ctx context.Context) error
	// SetPaused stops or resumes syncing every folder, and is remembered
	// across restarts. Online-only files still open while paused.
	SetPaused(ctx context.Context, paused bool) error
	// Logs returns the tail of the client's log, oldest line first. The Windows
	// build has no console, so this page is the only place a user can see why
	// something is not working -- and the only thing they can paste into a bug
	// report.
	Logs(ctx context.Context, lines int) (LogView, error)
	// SetDebugLogging enables detailed server and transfer events persistently.
	SetDebugLogging(ctx context.Context, enabled bool) error
}

// StatusReport is the client's overall state.
type StatusReport struct {
	SignedIn  bool        `json:"signedIn"`
	ServerURL string      `json:"serverUrl,omitempty"`
	Account   string      `json:"account,omitempty"`
	Mounts    []MountView `json:"mounts"`
	// LastError is the most recent failure, shown so a user is never left with
	// a client that is quietly doing nothing.
	LastError    string `json:"lastError,omitempty"`
	DebugLogging bool   `json:"debugLogging"`
	Paused       bool   `json:"paused"`

	// SigningIn is true while a browser sign-in waits for the browser;
	// SignInURL is the page it opened, to offer again if no browser appeared.
	// SignInError is how the last attempt failed.
	SigningIn   bool   `json:"signingIn"`
	SignInURL   string `json:"signInUrl,omitempty"`
	SignInError string `json:"signInError,omitempty"`
	// VirtualSupported says whether "online only" can be offered on this
	// platform. DefaultFolder is where new folders go unless the user
	// chooses otherwise.
	VirtualSupported bool   `json:"virtualSupported"`
	DefaultFolder    string `json:"defaultFolder"`
}

// MountView is one mount as the UI shows it.
type MountView struct {
	ID        string `json:"id"`
	SpaceID   string `json:"spaceId"`
	SpaceName string `json:"spaceName"`
	Prefix    string `json:"prefix,omitempty"`
	LocalPath string `json:"localPath"`
	Mode      string `json:"mode"`
	// State is idle, walking, syncing, paused, or error.
	State   string `json:"state"`
	Detail  string `json:"detail,omitempty"`
	Cursor  int64  `json:"cursor"`
	Synced  bool   `json:"synced"`
	Pending int    `json:"pending"`
	// Completed/Total drive a determinate progress bar. Total is zero while
	// walking a tree whose full size is not known without a second traversal.
	Completed int    `json:"completed"`
	Total     int    `json:"total"`
	Current   string `json:"current,omitempty"`
	// CanFreeUpSpace is true when this mount's backend can dehydrate its
	// whole tree in one call (vfs.SpaceReclaimer) -- so far only the
	// Windows Cloud Filter API backend, and only once it is actually
	// running, which is why this is computed per mount rather than from
	// Mode alone: a virtual mount that failed to start has nothing to
	// reclaim from.
	CanFreeUpSpace bool `json:"canFreeUpSpace"`
	// Backend is the running vfs.Volume implementation's Name() (for
	// example "cfapi" or "diskfs"), and Placeholders/PartialHydration/
	// Dehydration/Pinning mirror its vfs.Capabilities -- diagnostic detail
	// for the settings page so "online only" mounts can show what the
	// platform backend actually supports rather than a mode label alone.
	// Empty/false for a mount with no running volume (not yet started, or
	// "unavailable").
	Backend          string `json:"backend,omitempty"`
	Placeholders     bool   `json:"placeholders"`
	PartialHydration bool   `json:"partialHydration"`
	Dehydration      bool   `json:"dehydration"`
	Pinning          bool   `json:"pinning"`
	// Issues are problems the user should see, newest first: a file kept
	// twice because both sides changed it, or a server change that could not
	// be applied here and was skipped.
	Issues []IssueView `json:"issues"`
}

// IssueView is one problem shown under a folder.
type IssueView struct {
	Time    time.Time `json:"time"`
	Kind    string    `json:"kind"` // conflict or skipped
	Path    string    `json:"path"`
	Message string    `json:"message"`
}

// SpaceView is one space the account can see.
type SpaceView struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	Role string `json:"role"`
}

// FolderView is one subfolder, for the settings page's folder-tree picker.
type FolderView struct {
	Name string `json:"name"`
	Path string `json:"path"`
}

// LogView is the tail of the log file, plus where it lives so a user can attach
// the whole thing to a bug report rather than retyping what they can see.
type LogView struct {
	Path  string   `json:"path"`
	Lines []string `json:"lines"`
}

// MountRequest is a new mount from the settings page.
type MountRequest struct {
	SpaceID   string `json:"spaceId"`
	Prefix    string `json:"prefix"`
	LocalPath string `json:"localPath"`
	Mode      string `json:"mode"`
}

// New builds the control server. The token is generated here and is the only
// credential; it never leaves this machine.
func New(state State, log *slog.Logger) (*Server, error) {
	if log == nil {
		log = slog.Default()
	}
	raw := make([]byte, 32)
	if _, err := rand.Read(raw); err != nil {
		return nil, fmt.Errorf("generate a local control token: %w", err)
	}
	return &Server{
		log:   log,
		token: hex.EncodeToString(raw),
		state: state,
	}, nil
}

// Token is the credential the UI must present. Written to the config directory
// so the tray and the CLI can open a browser already authenticated.
func (s *Server) Token() string { return s.token }

// URL is where the UI lives, once Start has run.
func (s *Server) URL() string {
	if s.listener == nil {
		return ""
	}
	return "http://" + s.listener.Addr().String()
}

// Start listens on a loopback port chosen by the OS.
//
// Port zero on purpose: a fixed port is one a hostile page can guess, and
// there is no reason to be findable. The real address is written to the config
// directory for the tray to read.
func (s *Server) Start(ctx context.Context) error {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return fmt.Errorf("listen on loopback: %w", err)
	}
	s.listener = ln

	s.http = &http.Server{
		Handler: s.handler(),
		// A local UI has no excuse for a slow request, and a bounded read
		// header timeout closes a trivial way to tie the daemon up.
		ReadHeaderTimeout: 5 * time.Second,
	}
	go func() {
		if err := s.http.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
			s.log.Error("the local control server stopped", "error", err)
		}
	}()
	// With the token, because the bare address is a page that refuses every
	// call and offers nothing to click.
	s.log.Info("local control interface listening", "url", s.URL()+"/#"+s.token)
	return nil
}

// Stop shuts the server down.
func (s *Server) Stop(ctx context.Context) error {
	if s.http == nil {
		return nil
	}
	return s.http.Shutdown(ctx)
}

func (s *Server) handler() http.Handler {
	mux := http.NewServeMux()

	// The page itself. Served without the token check, because the browser has
	// to load something before it can send a header -- but it contains no data
	// and every call it makes is authenticated.
	mux.HandleFunc("GET /", s.serveIndex)

	mux.HandleFunc("GET /api/status", s.guard(s.handleStatus))
	mux.HandleFunc("POST /api/signin", s.guard(s.handleSignIn))
	mux.HandleFunc("POST /api/signin/browser", s.guard(s.handleSignInBrowser))
	mux.HandleFunc("POST /api/signin/cancel", s.guard(s.handleCancelSignIn))
	mux.HandleFunc("POST /api/signout", s.guard(s.handleSignOut))
	mux.HandleFunc("GET /api/spaces", s.guard(s.handleSpaces))
	mux.HandleFunc("GET /api/spaces/{id}/folders", s.guard(s.handleListFolders))
	mux.HandleFunc("POST /api/browse/local", s.guard(s.handlePickLocalFolder))
	mux.HandleFunc("GET /api/mounts", s.guard(s.handleMounts))
	mux.HandleFunc("POST /api/mounts", s.guard(s.handleAddMount))
	mux.HandleFunc("DELETE /api/mounts/{id}", s.guard(s.handleRemoveMount))
	mux.HandleFunc("POST /api/mounts/{id}/free-up-space", s.guard(s.handleFreeUpSpace))
	mux.HandleFunc("POST /api/mounts/{id}/resync", s.guard(s.handleResync))
	mux.HandleFunc("DELETE /api/mounts/{id}/issues", s.guard(s.handleDismissIssues))
	mux.HandleFunc("POST /api/sync-now", s.guard(s.handleSyncNow))
	mux.HandleFunc("PUT /api/paused", s.guard(s.handlePaused))
	mux.HandleFunc("GET /api/logs", s.guard(s.handleLogs))
	mux.HandleFunc("PUT /api/debug-logging", s.guard(s.handleDebugLogging))

	return s.checkHost(mux)
}

func (s *Server) handleDebugLogging(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Enabled bool `json:"enabled"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid request")
		return
	}
	if err := s.state.SetDebugLogging(r.Context(), req.Enabled); err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

// checkHost rejects a request whose Host is not a loopback address.
//
// This is the DNS rebinding defence and it is not optional. An attacker points
// evil.example.com at 127.0.0.1, the user's browser treats their page as
// same-origin with this server, and the token check below is the only thing
// left. Requiring the Host to be loopback means their page cannot reach here
// at all, because the browser sends the name they used.
func (s *Server) checkHost(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		host := r.Host
		if h, _, err := net.SplitHostPort(host); err == nil {
			host = h
		}
		switch host {
		case "127.0.0.1", "[::1]", "::1", "localhost":
		default:
			// Deliberately terse. A page probing for a local service learns
			// nothing from this.
			http.Error(w, "bad host", http.StatusForbidden)
			s.log.Warn("rejected a request with an unexpected Host header",
				"host", r.Host, "path", r.URL.Path)
			return
		}
		next.ServeHTTP(w, r)
	})
}

// guard requires the local control token.
//
// In a header rather than a cookie, which is the whole CSRF defence: a browser
// attaches cookies to cross-site requests on its own and will not attach this.
// A hostile page therefore cannot make an authenticated request no matter what
// it does, without a CORS preflight this server never answers.
func (s *Server) guard(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		got := r.Header.Get("X-FileYard-Local-Token")
		if subtle.ConstantTimeCompare([]byte(got), []byte(s.token)) != 1 {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		next(w, r)
	}
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	// A local page must never be cached; a stale status is worse than none.
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(code)
	json.NewEncoder(w).Encode(v)
}

func writeErr(w http.ResponseWriter, code int, msg string) {
	writeJSON(w, code, map[string]string{"error": msg})
}

func (s *Server) handleStatus(w http.ResponseWriter, r *http.Request) {
	st, err := s.state.Status(r.Context())
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, st)
}

func (s *Server) handleSignIn(w http.ResponseWriter, r *http.Request) {
	var req struct {
		ServerURL string `json:"serverUrl"`
		Token     string `json:"token"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid request")
		return
	}
	req.ServerURL = strings.TrimSpace(req.ServerURL)
	req.Token = strings.TrimSpace(req.Token)
	if req.ServerURL == "" || req.Token == "" {
		writeErr(w, http.StatusBadRequest, "a server address and an app token are both required")
		return
	}

	// SignIn verifies before storing. A credential saved without being checked
	// leaves a client that looks configured and never syncs, and the user has
	// no way to tell which of the two fields was wrong.
	if err := s.state.SignIn(r.Context(), req.ServerURL, req.Token); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *Server) handleSignInBrowser(w http.ResponseWriter, r *http.Request) {
	var req struct {
		ServerURL string `json:"serverUrl"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid request")
		return
	}
	req.ServerURL = strings.TrimSpace(req.ServerURL)
	if req.ServerURL == "" {
		writeErr(w, http.StatusBadRequest, "a server address is required")
		return
	}
	authURL, err := s.state.SignInWithBrowser(r.Context(), req.ServerURL)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"authUrl": authURL})
}

func (s *Server) handleCancelSignIn(w http.ResponseWriter, r *http.Request) {
	if err := s.state.CancelSignIn(r.Context()); err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *Server) handleSignOut(w http.ResponseWriter, r *http.Request) {
	if err := s.state.SignOut(r.Context()); err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *Server) handleSpaces(w http.ResponseWriter, r *http.Request) {
	sp, err := s.state.Spaces(r.Context())
	if err != nil {
		writeErr(w, http.StatusBadGateway, err.Error())
		return
	}
	if sp == nil {
		sp = []SpaceView{}
	}
	writeJSON(w, http.StatusOK, sp)
}

func (s *Server) handleListFolders(w http.ResponseWriter, r *http.Request) {
	folders, err := s.state.ListFolders(r.Context(), r.PathValue("id"), r.URL.Query().Get("path"))
	if err != nil {
		writeErr(w, http.StatusBadGateway, err.Error())
		return
	}
	if folders == nil {
		folders = []FolderView{}
	}
	writeJSON(w, http.StatusOK, folders)
}

func (s *Server) handlePickLocalFolder(w http.ResponseWriter, r *http.Request) {
	path, err := s.state.PickLocalFolder(r.Context())
	if err != nil {
		writeErr(w, http.StatusNotImplemented, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"path": path})
}

func (s *Server) handleMounts(w http.ResponseWriter, r *http.Request) {
	m, err := s.state.Mounts(r.Context())
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	if m == nil {
		m = []MountView{}
	}
	writeJSON(w, http.StatusOK, m)
}

func (s *Server) handleAddMount(w http.ResponseWriter, r *http.Request) {
	var req MountRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid request")
		return
	}
	if err := s.state.AddMount(r.Context(), req); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusCreated, map[string]bool{"ok": true})
}

func (s *Server) handleRemoveMount(w http.ResponseWriter, r *http.Request) {
	if err := s.state.RemoveMount(r.Context(), r.PathValue("id")); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *Server) handleFreeUpSpace(w http.ResponseWriter, r *http.Request) {
	if err := s.state.FreeUpSpace(r.Context(), r.PathValue("id")); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *Server) handleResync(w http.ResponseWriter, r *http.Request) {
	if err := s.state.ResyncMount(r.Context(), r.PathValue("id")); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *Server) handleDismissIssues(w http.ResponseWriter, r *http.Request) {
	if err := s.state.DismissIssues(r.Context(), r.PathValue("id")); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *Server) handleSyncNow(w http.ResponseWriter, r *http.Request) {
	if err := s.state.SyncNow(r.Context()); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *Server) handlePaused(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Paused bool `json:"paused"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid request")
		return
	}
	if err := s.state.SetPaused(r.Context(), req.Paused); err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

// maxLogLines bounds what one request can pull back. The page shows a tail, not
// a log viewer; anyone who needs the rest has the path.
const maxLogLines = 500

func (s *Server) handleLogs(w http.ResponseWriter, r *http.Request) {
	lines := 200
	if v := r.URL.Query().Get("lines"); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n > 0 {
			lines = min(n, maxLogLines)
		}
	}
	view, err := s.state.Logs(r.Context(), lines)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	if view.Lines == nil {
		view.Lines = []string{}
	}
	writeJSON(w, http.StatusOK, view)
}

// --- where the address and token live ---------------------------------------

// Endpoint is what a second process -- the tray, or `fileyard-sync ui` -- needs to
// reach a running daemon.
type Endpoint struct {
	URL   string `json:"url"`
	Token string `json:"token"`
}

// WriteEndpoint records the address and token for the tray and the CLI.
//
// Written with owner-only permissions, because anything that can read this file
// can control the daemon: add a mount pointing anywhere, or read which server
// the user syncs with. On a shared machine that matters.
func (s *Server) WriteEndpoint(dir string) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("create config directory: %w", err)
	}
	payload, err := json.Marshal(Endpoint{URL: s.URL(), Token: s.token})
	if err != nil {
		return err
	}
	path := filepath.Join(dir, "endpoint.json")

	// Written to a temp file and renamed, so a reader never sees a half-written
	// file -- the same discipline the server applies to user data.
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, payload, 0o600); err != nil {
		return fmt.Errorf("write endpoint: %w", err)
	}
	if err := os.Rename(tmp, path); err != nil {
		os.Remove(tmp)
		return fmt.Errorf("publish endpoint: %w", err)
	}
	return nil
}

// ReadEndpoint loads a running daemon's address and token.
func ReadEndpoint(dir string) (*Endpoint, error) {
	payload, err := os.ReadFile(filepath.Join(dir, "endpoint.json"))
	if err != nil {
		return nil, err
	}
	var e Endpoint
	if err := json.Unmarshal(payload, &e); err != nil {
		return nil, fmt.Errorf("read endpoint: %w", err)
	}
	return &e, nil
}

// RemoveEndpoint clears the file on shutdown, so the tray does not offer to
// open a UI that is no longer listening.
func RemoveEndpoint(dir string) error {
	err := os.Remove(filepath.Join(dir, "endpoint.json"))
	if err != nil && !os.IsNotExist(err) {
		return err
	}
	return nil
}

// ConfigDir is where this client keeps its state, per platform convention.
func ConfigDir() (string, error) {
	base, err := os.UserConfigDir()
	if err != nil {
		return "", fmt.Errorf("locate the configuration directory: %w", err)
	}
	name := "fileyard-sync"
	if runtime.GOOS == "windows" || runtime.GOOS == "darwin" {
		// Both conventionally use a capitalised vendor-style directory name.
		name = "FileYard"
	}
	return filepath.Join(base, name), nil
}

// --- the page ---------------------------------------------------------------

//go:embed index.html
var indexHTML []byte

// serveIndex returns the control page.
//
// A strict Content-Security-Policy, because this page holds a credential that
// controls the daemon. Nothing is loaded from anywhere: no CDN, no font host,
// no analytics. If a future version needs a script it goes in the file.
func (s *Server) serveIndex(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != "/" {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Content-Security-Policy",
		"default-src 'none'; script-src 'unsafe-inline'; style-src 'unsafe-inline'; "+
			"connect-src 'self'; form-action 'none'; frame-ancestors 'none'; base-uri 'none'")
	// Not embeddable, so a hostile page cannot frame this and read it.
	w.Header().Set("X-Frame-Options", "DENY")
	w.Header().Set("Referrer-Policy", "no-referrer")
	w.Header().Set("Cache-Control", "no-store")
	w.Write(indexHTML)
}
