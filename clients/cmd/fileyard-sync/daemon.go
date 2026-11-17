package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/greenlogles/fileyard/clients/core"
	"github.com/greenlogles/fileyard/clients/ui"
	"github.com/greenlogles/fileyard/clients/vfs"
)

// daemon holds the client's state and implements ui.State, which is the whole
// surface the settings page and the tray can reach.
//
// One mutex around everything. The contention is a handful of UI polls a
// second against a sync loop that spends its time in I/O, so the simple thing
// is also the right one -- and a finer-grained scheme here would be a source
// of bugs in exchange for nothing measurable.
type daemon struct {
	mu             sync.Mutex
	cfg            config
	dir            string
	log            *slog.Logger
	logLevel       *slog.LevelVar
	normalLogLevel slog.Level
	last           error

	// spaceNames maps space id to a readable name, so the UI shows "Photos"
	// rather than an identifier the user has never seen.
	spaceNames map[string]string

	// runMu guards runners, and is always taken after mu, never before. The
	// status path reads the configuration and then each engine's state, so that
	// is the order every other path has to follow.
	runMu   sync.Mutex
	runners map[string]*runner
	// paused mirrors cfg.Paused for startRunner, which runs under runMu and
	// so cannot take mu to read the config.
	paused atomic.Bool

	// runCtx is the daemon's own lifetime, held here because the engines are
	// started from HTTP handlers whose request context ends with the response.
	// Tying a sync engine to the request that configured it would stop it the
	// moment the settings page finished loading.
	runCtx context.Context

	// login is a browser sign-in waiting for the browser to come back, and
	// loginURL the page it opened, offered again in case no browser appeared.
	// loginErr is how the last one ended, shown until the next attempt.
	login    *core.BrowserLogin
	loginURL string
	loginErr string
}

// config is what persists across restarts.
type config struct {
	ServerURL    string       `json:"serverUrl,omitempty"`
	Token        string       `json:"token,omitempty"`
	Account      string       `json:"account,omitempty"`
	Mounts       []core.Mount `json:"mounts,omitempty"`
	DebugLogging bool         `json:"debugLogging,omitempty"`
	Paused       bool         `json:"paused,omitempty"`
}

func newDaemon(dir string, log *slog.Logger, levels ...*slog.LevelVar) (*daemon, error) {
	d := &daemon{
		dir: dir, log: log,
		spaceNames: map[string]string{},
		runners:    map[string]*runner{},
		runCtx:     context.Background(),
	}
	if err := d.load(); err != nil {
		return nil, err
	}
	d.paused.Store(d.cfg.Paused)
	if len(levels) > 0 {
		d.logLevel = levels[0]
		d.normalLogLevel = d.logLevel.Level()
		if d.cfg.DebugLogging {
			d.logLevel.Set(slog.LevelDebug)
		}
	}
	return d, nil
}

// Start begins syncing every configured folder and keeps doing so until ctx
// ends.
func (d *daemon) Start(ctx context.Context) {
	d.mu.Lock()
	d.runCtx = ctx
	d.mu.Unlock()
	d.reconcile(ctx)
	d.releaseDisconnectedVirtualMounts(ctx)
}

// lifetime returns the daemon's context. Read under the lock because Start
// writes it, and the handlers that reconcile run concurrently with startup.
func (d *daemon) lifetime() context.Context {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.runCtx
}

// Stop shuts every engine down and waits, so the tracking state is flushed
// rather than left to be rebuilt from the tree on the next start.
func (d *daemon) Stop() { d.stopAll() }

func (d *daemon) configPath() string { return filepath.Join(d.dir, "config.json") }

func (d *daemon) load() error {
	payload, err := os.ReadFile(d.configPath())
	if errors.Is(err, os.ErrNotExist) {
		return nil // first run
	}
	if err != nil {
		return fmt.Errorf("read config: %w", err)
	}
	return json.Unmarshal(payload, &d.cfg)
}

// save writes the config atomically. It holds the app token, so it is owner-only.
func (d *daemon) save() error {
	if err := os.MkdirAll(d.dir, 0o700); err != nil {
		return err
	}
	payload, err := json.MarshalIndent(d.cfg, "", "  ")
	if err != nil {
		return err
	}
	tmp := d.configPath() + ".tmp"
	if err := os.WriteFile(tmp, payload, 0o600); err != nil {
		return fmt.Errorf("write config: %w", err)
	}
	if err := os.Rename(tmp, d.configPath()); err != nil {
		os.Remove(tmp)
		return fmt.Errorf("publish config: %w", err)
	}
	return nil
}

// client builds an API client from the stored credential.
func (d *daemon) client() (*core.Client, error) {
	if d.cfg.ServerURL == "" || d.cfg.Token == "" {
		return nil, errors.New("not signed in")
	}
	return core.New(d.cfg.ServerURL, d.cfg.Token, core.WithDevice(hostname()), core.WithLogger(d.log))
}

// --- ui.State ---------------------------------------------------------------

func (d *daemon) Status(ctx context.Context) (ui.StatusReport, error) {
	d.mu.Lock()
	defer d.mu.Unlock()

	st := ui.StatusReport{
		SignedIn:     d.cfg.ServerURL != "" && d.cfg.Token != "",
		ServerURL:    d.cfg.ServerURL,
		Account:      d.cfg.Account,
		Mounts:       d.mountViewsLocked(),
		DebugLogging: d.cfg.DebugLogging,
		Paused:       d.cfg.Paused,

		SigningIn:        d.login != nil,
		SignInURL:        d.loginURL,
		SignInError:      d.loginErr,
		VirtualSupported: virtualSupported(),
		DefaultFolder:    exampleDir(),
	}
	if d.last != nil {
		st.LastError = d.last.Error()
	}
	return st, nil
}

func (d *daemon) SetDebugLogging(ctx context.Context, enabled bool) error {
	d.mu.Lock()
	d.cfg.DebugLogging = enabled
	err := d.save()
	if err == nil && d.logLevel != nil {
		if enabled {
			d.logLevel.Set(slog.LevelDebug)
		} else {
			d.logLevel.Set(d.normalLogLevel)
		}
	}
	d.mu.Unlock()
	if err == nil {
		d.log.Info("debug logging changed", "enabled", enabled)
	}
	return err
}

func (d *daemon) mountViewsLocked() []ui.MountView {
	out := make([]ui.MountView, 0, len(d.cfg.Mounts))
	for _, m := range d.cfg.Mounts {
		rs := runStatus{state: "stopped", detail: "Not syncing. Sign in to start."}
		var volume vfs.Volume
		d.runMu.Lock()
		if r, ok := d.runners[m.ID]; ok {
			rs = r.status()
			volume = r.volume
		}
		d.runMu.Unlock()
		state, detail := rs.state, rs.detail
		// The engine reports what it is doing; the mount itself knows whether
		// its first pass has finished. A folder still being listed says so
		// rather than claiming to be up to date with a fraction of the files.
		if state == "idle" && !m.Synced {
			state = "walking"
		}
		// Overridden here rather than set on the runner: a cycle being
		// cancelled may report one more progress after the pause.
		if d.cfg.Paused {
			switch state {
			case "idle", "walking", "syncing", "starting":
				state, detail = "paused", "Paused"
			}
		}

		// Computed from the running runner, not from Mode: a virtual mount
		// that failed to start (see startRunner's "unavailable" path) has no
		// volume to reclaim space from, and the settings page should not
		// offer a control that can only fail.
		_, canFreeUpSpace := volume.(vfs.SpaceReclaimer)
		pending := rs.total - rs.completed
		if pending < 0 {
			pending = 0
		}

		// Name and Capabilities are not part of vfs.Volume itself -- every
		// backend implements them, but nothing in the engine's own path
		// needs them, so they are read here through a narrow local
		// interface rather than widening the contract every backend must
		// satisfy.
		var backend string
		var caps vfs.Capabilities
		if named, ok := volume.(interface{ Name() string }); ok {
			backend = named.Name()
		}
		if capable, ok := volume.(interface{ Capabilities() vfs.Capabilities }); ok {
			caps = capable.Capabilities()
		}

		issues := make([]ui.IssueView, 0, len(rs.issues))
		for i := len(rs.issues) - 1; i >= 0; i-- { // newest first
			is := rs.issues[i]
			issues = append(issues, ui.IssueView{Time: is.Time, Kind: is.Kind, Path: is.Path, Message: is.Message})
		}

		out = append(out, ui.MountView{
			ID: m.ID, SpaceID: m.SpaceID, SpaceName: d.spaceNames[m.SpaceID],
			Prefix: m.Prefix, LocalPath: m.LocalPath, Mode: string(m.Mode),
			State: state, Detail: detail, Cursor: m.Cursor, Synced: m.Synced,
			Pending: pending, Completed: rs.completed, Total: rs.total, Current: rs.current,
			CanFreeUpSpace: canFreeUpSpace, Backend: backend,
			Placeholders: caps.Placeholders, PartialHydration: caps.PartialHydration,
			Dehydration: caps.Dehydration, Pinning: caps.Pinning,
			Issues: issues,
		})
	}
	return out
}

// SignIn verifies before storing.
//
// Storing an unchecked credential leaves a client that looks configured, never
// syncs, and gives the user nothing to distinguish a wrong address from a wrong
// token. The round trip costs one request and removes that whole class of
// confused bug report.
func (d *daemon) SignIn(ctx context.Context, serverURL, token string) error {
	c, err := core.New(serverURL, token, core.WithDevice(hostname()), core.WithLogger(d.log))
	if err != nil {
		return err
	}
	user, err := c.Me(ctx)
	if err != nil {
		if core.IsUnauthorized(err) {
			return errors.New("the server did not accept that token; create a new one under Settings in the web interface")
		}
		return fmt.Errorf("could not reach that server: %w", err)
	}

	d.mu.Lock()
	defer d.mu.Unlock()
	d.cfg.ServerURL = serverURL
	d.cfg.Token = token
	d.cfg.Account = user.Email
	d.last = nil
	d.log.Info("signed in", "server", serverURL, "account", user.Email)
	if err := d.save(); err != nil {
		d.mu.Unlock()
		return err
	}
	d.mu.Unlock()

	// Start syncing whatever was already configured. Without this a user who
	// signs in again after rotating a token has a client that looks connected
	// and moves nothing until it is restarted.
	d.reconcile(d.lifetime())
	d.mu.Lock()
	return nil
}

// SignInWithBrowser starts a sign-in through the system browser (see
// core.BrowserLogin) and returns at once with the page it opened. The outcome
// arrives through Status: the user may take minutes in the browser, longer
// than any request to this daemon should be held open.
func (d *daemon) SignInWithBrowser(ctx context.Context, serverURL string) (string, error) {
	serverURL = strings.TrimRight(strings.TrimSpace(serverURL), "/")
	b, err := core.StartBrowserLogin(serverURL, hostname())
	if err != nil {
		return "", err
	}

	d.mu.Lock()
	if d.login != nil {
		d.login.Close() // a second click replaces the first attempt
	}
	d.login, d.loginURL, d.loginErr = b, b.AuthURL, ""
	d.mu.Unlock()

	if err := openURL(d.lifetime(), b.AuthURL); err != nil {
		d.log.Warn("could not open a browser for sign-in; the settings page offers the link", "error", err)
	}
	d.log.Info("browser sign-in started", "server", serverURL)

	go func() {
		wctx, cancel := context.WithTimeout(d.lifetime(), 15*time.Minute)
		defer cancel()
		res, err := b.Wait(wctx)
		b.Close()
		if err == nil {
			err = d.SignIn(wctx, serverURL, res.Token)
		}
		if errors.Is(err, context.DeadlineExceeded) {
			err = errors.New("the browser sign-in was not completed in time; try again")
		}

		d.mu.Lock()
		defer d.mu.Unlock()
		if d.login != b {
			return // replaced by a newer attempt, which owns the status now
		}
		d.login, d.loginURL = nil, ""
		if err != nil && !errors.Is(err, context.Canceled) {
			d.loginErr = err.Error()
			d.log.Warn("browser sign-in failed", "error", err)
		}
	}()
	return b.AuthURL, nil
}

// CancelSignIn abandons a browser sign-in in progress.
func (d *daemon) CancelSignIn(ctx context.Context) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.login != nil {
		d.login.Close()
		d.login, d.loginURL = nil, ""
	}
	return nil
}

// SignOut discards the credential but keeps the mounts.
//
// The mounts are the user's arrangement of their own machine, and a sign-out is
// usually about rotating a token rather than abandoning the setup. Throwing
// them away would make that a chore. A virtual mount is the one exception at
// the filesystem-provider layer: its unhydrated placeholders cannot be opened
// after the provider stops, so release its Cloud Filter registration after the
// runner has stopped. The mount remains configured and reconnecting creates
// the placeholders again; hydrated files stay as ordinary local files.
func (d *daemon) SignOut(ctx context.Context) error {
	// Capture the registered volumes before reconcile removes their runners.
	// Releasing one while it is still connected is invalid, hence the two-step
	// order: remember, stop, then uninstall.
	d.runMu.Lock()
	volumes := make([]struct {
		id   string
		path string
		v    vfs.Volume
	}, 0, len(d.runners))
	for id, r := range d.runners {
		volumes = append(volumes, struct {
			id   string
			path string
			v    vfs.Volume
		}{id: id, path: r.mountID, v: r.volume})
	}
	d.runMu.Unlock()

	d.mu.Lock()
	paths := make(map[string]string, len(d.cfg.Mounts))
	for _, m := range d.cfg.Mounts {
		paths[m.ID] = m.LocalPath
	}
	d.cfg.ServerURL, d.cfg.Token, d.cfg.Account = "", "", ""
	d.last = nil
	err := d.save()
	d.mu.Unlock()

	// Stops every engine. Files already downloaded are left where they are.
	d.reconcile(d.lifetime())
	for i := range volumes {
		volumes[i].path = paths[volumes[i].id]
		err = errors.Join(err, d.releaseVirtualMount(ctx, volumes[i].id, volumes[i].path, volumes[i].v))
	}
	return err
}

// Spaces asks the server what this account can see.
//
// Not cached beyond the name lookup: a space added on the server should appear
// in the settings page without restarting the client, and this is one small
// request made only while someone is looking at the page.
func (d *daemon) Spaces(ctx context.Context) ([]ui.SpaceView, error) {
	d.mu.Lock()
	c, err := d.client()
	d.mu.Unlock()
	if err != nil {
		return nil, err
	}

	spaces, err := c.Spaces(ctx)
	if err != nil {
		return nil, fmt.Errorf("list spaces: %w", err)
	}

	out := make([]ui.SpaceView, 0, len(spaces))
	d.mu.Lock()
	for _, sp := range spaces {
		d.spaceNames[sp.ID] = sp.Name
		out = append(out, ui.SpaceView{ID: sp.ID, Name: sp.Name, Role: sp.Role})
	}
	d.mu.Unlock()
	return out, nil
}

// ListFolders lists the direct subfolders of path within a space, so the
// settings page can offer a folder tree instead of a freely typed path --
// the mistake that sends a mount into a permanent 404 retry loop against a
// subfolder that does not exist.
func (d *daemon) ListFolders(ctx context.Context, spaceID, path string) ([]ui.FolderView, error) {
	d.mu.Lock()
	c, err := d.client()
	d.mu.Unlock()
	if err != nil {
		return nil, err
	}

	page, err := c.List(ctx, spaceID, path, "", 0)
	if err != nil {
		return nil, fmt.Errorf("list folders: %w", err)
	}
	out := make([]ui.FolderView, 0, len(page.Entries))
	for _, e := range page.Entries {
		if e.IsDir {
			out = append(out, ui.FolderView{Name: e.Name, Path: e.Path})
		}
	}
	return out, nil
}

// PickLocalFolder opens a native OS folder-choose dialog on the machine this
// daemon runs on. The settings page is a browser tab with no filesystem
// access of its own, so this is the one place that access has to come from
// outside the browser sandbox. Returns "" with no error if the user
// cancelled; a non-nil error means no native picker could be invoked at all,
// and the caller falls back to the manually typed field.
func (d *daemon) PickLocalFolder(ctx context.Context) (string, error) {
	return pickLocalFolder(ctx)
}

func (d *daemon) Mounts(ctx context.Context) ([]ui.MountView, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.mountViewsLocked(), nil
}

func (d *daemon) AddMount(ctx context.Context, req ui.MountRequest) error {
	mode, err := core.ParseMode(req.Mode)
	if err != nil {
		return err
	}
	if req.SpaceID == "" {
		return errors.New("choose a space")
	}
	if mode == core.ModeVirtual && !virtualSupported() {
		return errors.New("online-only folders are available only on Windows so far; choose Download everything")
	}
	abs, err := resolveLocalPath(req.LocalPath)
	if err != nil {
		return err
	}

	d.mu.Lock()
	defer d.mu.Unlock()

	// Two mounts writing to one directory would fight over every file, each
	// undoing the other, and the result would look like corruption rather than
	// like a misconfiguration.
	for _, m := range d.cfg.Mounts {
		if m.LocalPath == abs {
			return fmt.Errorf("%s is already synced", abs)
		}
	}

	mount := core.Mount{
		ID: newID(), SpaceID: req.SpaceID, Prefix: req.Prefix,
		LocalPath: abs, Mode: mode,
	}
	if err := mount.Validate(); err != nil {
		return err
	}

	// Created here, not left for the engine. A mount whose folder does not exist
	// is a mount the user cannot see: the tray's Open folder hands the path to
	// the file manager, and Windows Explorer given a path that is not there
	// silently opens Documents instead -- which reads as the client having synced
	// to the wrong place.
	if err := ensureDir(abs); err != nil {
		return err
	}

	d.cfg.Mounts = append(d.cfg.Mounts, mount)
	if err := d.save(); err != nil {
		return err
	}
	d.log.Info("added a folder", "path", abs, "space", req.SpaceID, "mode", string(mode))

	// Unlocked before reconciling: starting an engine takes the runner lock,
	// and holding both in that order is what the comment on runMu forbids.
	d.mu.Unlock()
	d.reconcile(d.lifetime())
	d.mu.Lock()
	return nil
}

// ResyncMount rebuilds one folder from the server: the mount forgets its
// position in the journal, and its engine restarts with a full walk. The walk
// is the same idempotent pass a new folder makes, so local files are kept --
// one that differs from the server is kept twice, as everywhere else. This is
// the way out after a change had to be skipped.
func (d *daemon) ResyncMount(ctx context.Context, id string) error {
	d.mu.Lock()
	found := false
	for i := range d.cfg.Mounts {
		if d.cfg.Mounts[i].ID == id {
			d.cfg.Mounts[i].Synced = false
			d.cfg.Mounts[i].Cursor = 0
			found = true
		}
	}
	var err error
	if found {
		err = d.save()
	}
	d.mu.Unlock()
	if !found {
		return fmt.Errorf("no folder with id %s", id)
	}
	if err != nil {
		return err
	}

	// Stopped and started again rather than told to walk: the running
	// engine holds its own copy of the mount, and a restart is the one path
	// that is already correct.
	d.runMu.Lock()
	r := d.runners[id]
	delete(d.runners, id)
	d.runMu.Unlock()
	if r != nil {
		d.stopRunner(r)
	}
	d.log.Info("resyncing a folder from the server", "mount", id)
	d.reconcile(d.lifetime())
	return nil
}

// DismissIssues clears one folder's list of problems.
func (d *daemon) DismissIssues(ctx context.Context, id string) error {
	d.runMu.Lock()
	r := d.runners[id]
	d.runMu.Unlock()
	if r != nil {
		r.clearIssues()
	}
	return nil
}

// resolveLocalPath turns what the user typed into an absolute path.
//
// A relative path is refused rather than resolved against the working
// directory: launched from Explorer or a login item, that directory is
// somewhere the user has never heard of, and the folder would appear there.
func resolveLocalPath(p string) (string, error) {
	p = strings.TrimSpace(p)
	if p == "" {
		return "", errors.New("choose a local folder")
	}
	if p == "~" || strings.HasPrefix(p, "~/") || strings.HasPrefix(p, `~\`) {
		home, err := os.UserHomeDir()
		if err != nil {
			return "", fmt.Errorf("expand ~: %w", err)
		}
		p = filepath.Join(home, filepath.FromSlash(strings.TrimPrefix(p[1:], "/")))
	}
	if !filepath.IsAbs(p) {
		return "", fmt.Errorf("%s is not a full path; give the whole location, for example %s", p, exampleDir())
	}
	return filepath.Clean(p), nil
}

func exampleDir() string {
	if home, err := os.UserHomeDir(); err == nil {
		return filepath.Join(home, "FileYard")
	}
	if runtime.GOOS == "windows" {
		return `C:\Users\you\FileYard`
	}
	return "/home/you/FileYard"
}

// ensureDir creates the mount folder, and refuses a path that is already
// something else -- a file, or a symlink to one -- rather than failing later
// with an error about a path the user did not think they had chosen.
func ensureDir(dir string) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("create %s: %w", dir, err)
	}
	info, err := os.Stat(dir)
	if err != nil {
		return fmt.Errorf("check %s: %w", dir, err)
	}
	if !info.IsDir() {
		return fmt.Errorf("%s is not a folder", dir)
	}
	return nil
}

// Logs returns the tail of the log file.
func (d *daemon) Logs(ctx context.Context, lines int) (ui.LogView, error) {
	path := logPath(d.dir)
	tail, err := tailLines(path, lines)
	if errors.Is(err, os.ErrNotExist) {
		// Not an error to report as a failure: on a run where the file could not
		// be opened the client still works, and saying so is more use than a
		// stack of words about a missing file.
		return ui.LogView{Path: path, Lines: []string{"No log file yet at " + path}}, nil
	}
	if err != nil {
		return ui.LogView{Path: path}, err
	}
	return ui.LogView{Path: path, Lines: tail}, nil
}

// tailLines reads the last n lines without loading the whole file.
//
// Bounded by tailWindow rather than by n: a log line has no fixed length, so
// seeking back a fixed number of bytes is the only way to avoid reading a file
// that has grown all day. Fewer lines than asked for is a correct answer.
const tailWindow = 256 << 10

func tailLines(path string, n int) ([]string, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()

	info, err := f.Stat()
	if err != nil {
		return nil, err
	}
	size := info.Size()
	offset := int64(0)
	if size > tailWindow {
		offset = size - tailWindow
	}
	if _, err := f.Seek(offset, io.SeekStart); err != nil {
		return nil, err
	}
	payload, err := io.ReadAll(f)
	if err != nil {
		return nil, err
	}

	lines := strings.Split(strings.ReplaceAll(strings.TrimRight(string(payload), "\n"), "\r\n", "\n"), "\n")
	if offset > 0 && len(lines) > 0 {
		// The first line began before the window and is half a line.
		lines = lines[1:]
	}
	if len(lines) > n {
		lines = lines[len(lines)-n:]
	}
	return lines, nil
}

// RemoveMount stops syncing a folder. Real files stay untouched; for an
// online-only mount, releasing the Cloud Filter registration keeps hydrated
// files and removes the unhydrated placeholders that cannot work without its
// provider.
//
// A user removing a mount is saying "stop managing this", not "delete it". The
// UI says so too, because the difference is the one thing they need to be sure
// of before clicking.
func (d *daemon) RemoveMount(ctx context.Context, id string) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	for i, m := range d.cfg.Mounts {
		if m.ID == id {
			d.cfg.Mounts = append(d.cfg.Mounts[:i], d.cfg.Mounts[i+1:]...)
			err := d.save()

			// Captured before reconcile, which deletes it from d.runners as
			// part of stopping it -- this is the only reference left
			// afterwards.
			d.runMu.Lock()
			r := d.runners[id]
			d.runMu.Unlock()

			d.mu.Unlock()
			// Stops the engine for it. The files stay: removing a folder means
			// stop managing this, and the UI says so before asking.
			d.reconcile(d.lifetime())
			unmarkFolder(m.LocalPath, d.log)

			// A virtual mount reserves OS state beyond an ordinary directory --
			// a registered Cloud Filter sync root -- that Stop deliberately
			// leaves behind so that pausing sync or signing out does not
			// revert every un-hydrated placeholder (see vfs.Uninstaller's own
			// comment). Removing the mount is the one action that does mean
			// "release it," and reconcile above has already waited for this
			// runner's Stop to finish, so it is safe to call now. A mode with
			// nothing to release (diskfs) simply does not implement this.
			if r != nil {
				err = errors.Join(err, d.releaseVirtualMount(ctx, id, m.LocalPath, r.volume))
			} else if m.Mode == core.ModeVirtual {
				err = errors.Join(err, releaseDetachedVirtualMount(m.LocalPath))
			}

			d.mu.Lock()
			return err
		}
	}
	return fmt.Errorf("no such folder")
}

// releaseVirtualMount releases the OS registration a virtual mount owns. It
// reports failure to the caller rather than merely logging it: otherwise the
// settings page says removal or sign-out succeeded while Explorer keeps an
// inaccessible folder full of disconnected placeholders.
func (d *daemon) releaseVirtualMount(ctx context.Context, id, localPath string, volume vfs.Volume) error {
	u, ok := volume.(vfs.Uninstaller)
	if !ok {
		return nil
	}
	if err := u.Uninstall(ctx); err != nil {
		d.log.Warn("could not release the virtual drive registration",
			"mount", id, "path", localPath, "error", err)
		return fmt.Errorf("release virtual drive %s: %w", localPath, err)
	}
	return nil
}

// FreeUpSpace dehydrates a virtual mount's whole tree in one call. Not an
// error for a mount whose backend has no such capability (ModeSync, or a
// platform backend that hasn't implemented it) -- the settings page only
// offers the control for a mount where it will do something, but a stale
// page or a race with a mode change must not turn "nothing to do" into a
// failure the user has to make sense of.
func (d *daemon) FreeUpSpace(ctx context.Context, id string) error {
	d.runMu.Lock()
	r, ok := d.runners[id]
	d.runMu.Unlock()
	if !ok {
		return fmt.Errorf("not syncing")
	}
	reclaimer, ok := r.volume.(vfs.SpaceReclaimer)
	if !ok {
		return nil
	}
	return reclaimer.FreeUpSpace(ctx)
}

// SyncNow kicks every running mount's engine so it starts its next cycle
// immediately instead of waiting out PollInterval. A mount with no engine
// yet (still "starting", or stopped on "unavailable"/"error") is silently
// skipped -- there is nothing to kick, and that is not itself an error for
// the other mounts that are running.
func (d *daemon) SyncNow(ctx context.Context) error {
	d.runMu.Lock()
	engines := make([]*core.Engine, 0, len(d.runners))
	for _, r := range d.runners {
		if r.engine != nil {
			engines = append(engines, r.engine)
		}
	}
	d.runMu.Unlock()
	for _, e := range engines {
		e.Kick()
	}
	return nil
}

// SetPaused pauses or resumes every running engine. Engines keep running
// and volumes stay connected (see core.Engine.SetPaused), so an online-only
// file still opens while paused. Remembered in the config: a pause the user
// chose should not end because the computer restarted.
func (d *daemon) SetPaused(ctx context.Context, paused bool) error {
	d.mu.Lock()
	d.cfg.Paused = paused
	err := d.save()
	d.paused.Store(paused)
	d.runMu.Lock()
	for _, r := range d.runners {
		if r.engine != nil {
			r.engine.SetPaused(paused)
		}
	}
	d.runMu.Unlock()
	d.mu.Unlock()
	d.log.Info("sync paused changed", "paused", paused)
	return err
}

// Save persists a mount's advancing cursor. Implements core.Store.
func (d *daemon) Save(ctx context.Context, m core.Mount) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	for i := range d.cfg.Mounts {
		if d.cfg.Mounts[i].ID == m.ID {
			d.cfg.Mounts[i] = m
			return d.save()
		}
	}
	return nil
}
