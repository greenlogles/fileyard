// Package shellsock is the channel file-manager extensions use to ask the sync
// client about the files they are drawing: Nautilus today, Finder Sync or
// Dolphin later. The shape follows OpenCloud's desktop SocketApi -- one local
// socket, short line-delimited requests, the extension holding no credentials
// -- but the wire format is a JSON object per line, because every consumer is
// a scripting language with a JSON parser and none of them needs a tokenizer.
//
// # A Unix socket, not the loopback HTTP control server
//
// The HTTP server on 127.0.0.1 is reachable from every web page the user
// opens, which is why each request there needs a token. A Unix socket in a
// directory only the user can enter is reachable by nothing else, so an
// extension can connect without reading a secret from disk, and a malicious
// page cannot pin or unpin files.
//
// # Protocol (version 1)
//
// Each request is one JSON object on one line; each gets exactly one response
// line, in order, on the same connection.
//
//	{"cmd":"version"}
//	  -> {"ok":true,"version":1}
//	{"cmd":"status","path":"/home/u/FileYard/a.txt"}
//	  -> {"ok":true,"status":"synced","canPin":false}
//	     status is "synced", "pending", "excluded", or "none" when the path is
//	     not inside any mount, or when the mount cannot answer.
//	{"cmd":"pin","path":"...","pin":"offline"|"online"|"inherit"}
//	  -> {"ok":true}   refused with ok:false unless the mount canPin
//	{"cmd":"sync-now"}
//	  -> {"ok":true}
//
// A failure is {"ok":false,"error":"..."}. Unknown commands fail; they do not
// close the connection, so an older client survives a newer extension.
package shellsock

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"github.com/greenlogles/fileyard/clients/vfs"
)

// Version is the protocol version reported by the "version" command.
const Version = 1

// maxLine bounds one request. A path is at most a few KB on every platform;
// anything larger is not a request this server will ever understand.
const maxLine = 64 << 10

// Target is the mount a path resolved to.
type Target struct {
	Volume vfs.Volume
	// Rel is the path relative to the mount root, forward slashes.
	Rel string
	// CanPin is whether the backend records per-item pin state, so the
	// extension offers "keep on this device" only where it does something.
	CanPin bool
}

// Backend is what the daemon provides.
type Backend interface {
	// Resolve finds the running mount containing an absolute local path.
	// ok is false for a path outside every mount.
	Resolve(abs string) (Target, bool)
	SyncNow(ctx context.Context) error
}

// Server listens on one Unix socket.
type Server struct {
	backend Backend
	log     *slog.Logger
	path    string

	mu sync.Mutex
	ln net.Listener
	wg sync.WaitGroup
}

func New(backend Backend, path string, log *slog.Logger) *Server {
	return &Server{backend: backend, path: path, log: log}
}

// Path is where the socket lives.
func (s *Server) Path() string { return s.path }

// SocketPath is where an extension looks: $XDG_RUNTIME_DIR when the session
// has one (it is per-user and mode 0700 by specification), otherwise the
// client's own config directory, which is equally private.
func SocketPath(configDir string) string {
	if rt := os.Getenv("XDG_RUNTIME_DIR"); rt != "" {
		return filepath.Join(rt, "fileyard-sync", "socket")
	}
	return filepath.Join(configDir, "socket")
}

// Start removes a leftover socket file and listens. The caller must already
// know no other instance is running (main's single-instance check); removing
// a live peer's socket would silently steal its extensions.
func (s *Server) Start(ctx context.Context) error {
	dir := filepath.Dir(s.path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("create socket directory: %w", err)
	}
	if err := os.Chmod(dir, 0o700); err != nil {
		return fmt.Errorf("restrict socket directory: %w", err)
	}
	if err := os.Remove(s.path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("remove stale socket: %w", err)
	}
	ln, err := net.Listen("unix", s.path)
	if err != nil {
		return fmt.Errorf("listen on %s: %w", s.path, err)
	}
	// The directory already keeps others out; this is the second lock for a
	// config directory someone has loosened.
	if err := os.Chmod(s.path, 0o600); err != nil {
		ln.Close()
		return fmt.Errorf("restrict socket: %w", err)
	}
	s.mu.Lock()
	s.ln = ln
	s.mu.Unlock()

	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		for {
			conn, err := ln.Accept()
			if err != nil {
				if !errors.Is(err, net.ErrClosed) {
					s.log.Warn("shell integration socket stopped accepting", "error", err)
				}
				return
			}
			s.wg.Add(1)
			go func() {
				defer s.wg.Done()
				s.serve(ctx, conn)
			}()
		}
	}()
	s.log.Info("shell integration socket listening", "path", s.path)
	return nil
}

// Stop closes the listener and every open connection's reads end with it.
func (s *Server) Stop() {
	s.mu.Lock()
	ln := s.ln
	s.ln = nil
	s.mu.Unlock()
	if ln != nil {
		ln.Close()
		os.Remove(s.path)
	}
}

type request struct {
	Cmd  string `json:"cmd"`
	Path string `json:"path,omitempty"`
	Pin  string `json:"pin,omitempty"`
}

type response struct {
	OK      bool   `json:"ok"`
	Error   string `json:"error,omitempty"`
	Version int    `json:"version,omitempty"`
	Status  string `json:"status,omitempty"`
	CanPin  bool   `json:"canPin,omitempty"`
}

func (s *Server) serve(ctx context.Context, conn net.Conn) {
	defer conn.Close()
	stop := context.AfterFunc(ctx, func() { conn.Close() })
	defer stop()

	sc := bufio.NewScanner(conn)
	sc.Buffer(make([]byte, 4096), maxLine)
	enc := json.NewEncoder(conn)
	for sc.Scan() {
		var req request
		var resp response
		if err := json.Unmarshal(sc.Bytes(), &req); err != nil {
			resp = response{Error: "malformed request"}
		} else {
			resp = s.handle(ctx, req)
		}
		if err := enc.Encode(resp); err != nil {
			return
		}
	}
}

func (s *Server) handle(ctx context.Context, req request) response {
	switch req.Cmd {
	case "version":
		return response{OK: true, Version: Version}
	case "status":
		return s.status(ctx, req.Path)
	case "pin":
		return s.pin(ctx, req.Path, req.Pin)
	case "sync-now":
		if err := s.backend.SyncNow(ctx); err != nil {
			return response{Error: err.Error()}
		}
		return response{OK: true}
	default:
		return response{Error: fmt.Sprintf("unknown command %q", req.Cmd)}
	}
}

func (s *Server) status(ctx context.Context, abs string) response {
	if !filepath.IsAbs(abs) {
		return response{Error: "path must be absolute"}
	}
	t, ok := s.backend.Resolve(abs)
	if !ok {
		return response{OK: true, Status: "none"}
	}
	reporter, ok := t.Volume.(vfs.StatusReporter)
	if !ok {
		return response{OK: true, Status: "none", CanPin: t.CanPin}
	}
	st, err := reporter.PathStatus(ctx, t.Rel)
	if err != nil {
		// Not a protocol failure: a file manager asking about a file that
		// vanished a moment ago is ordinary, and the right display is none.
		s.log.Debug("shell integration status unavailable", "path", abs, "error", err)
		return response{OK: true, Status: "none", CanPin: t.CanPin}
	}
	return response{OK: true, Status: string(st), CanPin: t.CanPin}
}

func (s *Server) pin(ctx context.Context, abs, pin string) response {
	if !filepath.IsAbs(abs) {
		return response{Error: "path must be absolute"}
	}
	var state vfs.PinState
	switch pin {
	case "offline":
		state = vfs.PinOffline
	case "online":
		state = vfs.PinOnline
	case "inherit":
		state = vfs.PinUnspecified
	default:
		return response{Error: fmt.Sprintf("unknown pin state %q", pin)}
	}
	t, ok := s.backend.Resolve(abs)
	if !ok {
		return response{Error: "not inside a synced folder"}
	}
	// Refused rather than passed through: diskfs accepts SetPin and does
	// nothing, so a menu item that "worked" would change nothing on disk.
	if !t.CanPin {
		return response{Error: "this folder keeps every file on the device; there is nothing to pin"}
	}
	if err := t.Volume.SetPin(ctx, t.Rel, state); err != nil {
		return response{Error: err.Error()}
	}
	return response{OK: true}
}

// RelPath returns abs relative to root with forward slashes, or ok=false when
// abs is not root or beneath it. Exported for the daemon's Resolve so every
// caller applies the same containment rule.
func RelPath(root, abs string) (string, bool) {
	rel, err := filepath.Rel(filepath.Clean(root), filepath.Clean(abs))
	if err != nil {
		return "", false
	}
	if rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || filepath.IsAbs(rel) {
		return "", false
	}
	if rel == "." {
		return "", true
	}
	return filepath.ToSlash(rel), true
}
