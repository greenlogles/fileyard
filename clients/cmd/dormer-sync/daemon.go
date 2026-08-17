package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"sync"

	"github.com/greenlogles/dormer/clients/core"
	"github.com/greenlogles/dormer/clients/ui"
)

// daemon holds the client's state and implements ui.State, which is the whole
// surface the settings page and the tray can reach.
//
// One mutex around everything. The contention is a handful of UI polls a
// second against a sync loop that spends its time in I/O, so the simple thing
// is also the right one -- and a finer-grained scheme here would be a source
// of bugs in exchange for nothing measurable.
type daemon struct {
	mu   sync.Mutex
	cfg  config
	dir  string
	log  *slog.Logger
	last error

	// spaceNames maps space id to a readable name, so the UI shows "Photos"
	// rather than an identifier the user has never seen.
	spaceNames map[string]string
}

// config is what persists across restarts.
type config struct {
	ServerURL string       `json:"serverUrl,omitempty"`
	Token     string       `json:"token,omitempty"`
	Account   string       `json:"account,omitempty"`
	Mounts    []core.Mount `json:"mounts,omitempty"`
}

func newDaemon(dir string, log *slog.Logger) (*daemon, error) {
	d := &daemon{dir: dir, log: log, spaceNames: map[string]string{}}
	if err := d.load(); err != nil {
		return nil, err
	}
	return d, nil
}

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
	return core.New(d.cfg.ServerURL, d.cfg.Token, core.WithDevice(hostname()))
}

// --- ui.State ---------------------------------------------------------------

func (d *daemon) Status(ctx context.Context) (ui.StatusReport, error) {
	d.mu.Lock()
	defer d.mu.Unlock()

	st := ui.StatusReport{
		SignedIn:  d.cfg.ServerURL != "" && d.cfg.Token != "",
		ServerURL: d.cfg.ServerURL,
		Account:   d.cfg.Account,
		Mounts:    d.mountViewsLocked(),
	}
	if d.last != nil {
		st.LastError = d.last.Error()
	}
	return st, nil
}

func (d *daemon) mountViewsLocked() []ui.MountView {
	out := make([]ui.MountView, 0, len(d.cfg.Mounts))
	for _, m := range d.cfg.Mounts {
		state := "idle"
		if !m.Synced {
			state = "walking"
		}
		out = append(out, ui.MountView{
			ID: m.ID, SpaceID: m.SpaceID, SpaceName: d.spaceNames[m.SpaceID],
			Prefix: m.Prefix, LocalPath: m.LocalPath, Mode: string(m.Mode),
			State: state, Cursor: m.Cursor, Synced: m.Synced,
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
	c, err := core.New(serverURL, token, core.WithDevice(hostname()))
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
	return d.save()
}

// SignOut discards the credential but keeps the mounts.
//
// The mounts are the user's arrangement of their own machine, and a sign-out is
// usually about rotating a token rather than abandoning the setup. Throwing
// them away would make that a chore.
func (d *daemon) SignOut(ctx context.Context) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.cfg.ServerURL, d.cfg.Token, d.cfg.Account = "", "", ""
	d.last = nil
	return d.save()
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
	if req.LocalPath == "" {
		return errors.New("choose a local folder")
	}
	abs, err := filepath.Abs(req.LocalPath)
	if err != nil {
		return fmt.Errorf("local folder: %w", err)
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
	d.cfg.Mounts = append(d.cfg.Mounts, mount)
	return d.save()
}

// RemoveMount stops syncing a folder and never touches its files.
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
			return d.save()
		}
	}
	return fmt.Errorf("no such folder")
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
