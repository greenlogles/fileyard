package main

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"sync"
	"time"

	"github.com/greenlogles/fileyard/clients/core"
	"github.com/greenlogles/fileyard/clients/vfs"
	"github.com/greenlogles/fileyard/clients/vfs/diskfs"
)

// The supervisor: one engine per configured mount, started and stopped as the
// configuration changes.
//
// Everything that changes what should be running -- signing in, signing out,
// adding a folder, removing one, starting up -- ends in a call to reconcile,
// which compares what is running against what is configured and fixes the
// difference. One place to be correct rather than five, and no path where a
// mount is configured but nothing is syncing it.

// runner is one mount's engine, and the status the UI reads from it.
type runner struct {
	mountID string
	cancel  context.CancelFunc
	done    chan struct{}

	// volume is kept so RemoveMount can release whatever OS state a virtual
	// mount reserved (see (*daemon).RemoveMount) once this runner has fully
	// stopped. nil for a runner that never got as far as building one.
	volume vfs.Volume

	// engine is kept so a manual "Sync now" request can Kick this mount's
	// loop directly. nil for a runner that never got as far as building one
	// (the "unavailable"/"error" early returns in startRunner).
	engine *core.Engine

	mu        sync.Mutex
	state     string // starting, syncing, idle, error, unavailable
	detail    string
	completed int
	total     int
	current   string
	issues    []core.Issue
}

type runStatus struct {
	state, detail, current string
	completed, total       int
	issues                 []core.Issue
}

// maxIssues bounds what one folder remembers; the oldest go first. Kept in
// memory only: the log has the full history, and a restart clearing the list
// is better than one that grows forever.
const maxIssues = 50

func (r *runner) addIssue(i core.Issue) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.issues = append(r.issues, i)
	if len(r.issues) > maxIssues {
		r.issues = r.issues[len(r.issues)-maxIssues:]
	}
}

func (r *runner) clearIssues() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.issues = nil
}

func (r *runner) set(state, detail string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.state, r.detail = state, detail
}

func (r *runner) progress(p core.Progress) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.state, r.completed, r.total, r.current = p.Phase, p.ItemsDone, p.Total, p.Current
	if p.Total > 0 {
		r.detail = fmt.Sprintf("%d of %d items", p.ItemsDone, p.Total)
	} else if p.ItemsDone > 0 {
		r.detail = fmt.Sprintf("%d items found", p.ItemsDone)
	} else {
		r.detail = ""
	}
}

func (r *runner) finish() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.state = "idle"
	r.current = ""
	if r.completed > 0 {
		if r.total == 0 {
			r.total = r.completed
		}
		r.detail = fmt.Sprintf("%d items processed", r.completed)
	} else {
		r.detail = ""
	}
}

func (r *runner) status() runStatus {
	r.mu.Lock()
	defer r.mu.Unlock()
	return runStatus{state: r.state, detail: r.detail, current: r.current,
		completed: r.completed, total: r.total, issues: append([]core.Issue(nil), r.issues...)}
}

// reconcile brings the running engines in line with the configuration.
func (d *daemon) reconcile(ctx context.Context) {
	// The client is built here, before any lock this function takes below, so
	// that starting a runner never has to reach back for d.mu while holding
	// runMu -- the status path takes them the other way round, and one of the
	// two orders has to be the rule.
	d.mu.Lock()
	signedIn := d.cfg.ServerURL != "" && d.cfg.Token != ""
	mounts := append([]core.Mount(nil), d.cfg.Mounts...)
	client, clientErr := d.client()
	d.mu.Unlock()

	if signedIn && clientErr != nil {
		d.log.Error("cannot build an API client", "error", clientErr)
		d.record(clientErr)
		return
	}

	wanted := map[string]core.Mount{}
	if signedIn {
		for _, m := range mounts {
			wanted[m.ID] = m
		}
	}

	d.runMu.Lock()
	// Stop what should no longer run. Signing out stops everything, which is
	// the point of signing out.
	for id, r := range d.runners {
		if _, keep := wanted[id]; keep {
			continue
		}
		delete(d.runners, id)
		d.runMu.Unlock()
		d.stopRunner(r)
		d.runMu.Lock()
	}
	// Start what is missing.
	for id, m := range wanted {
		if _, running := d.runners[id]; running {
			continue
		}
		r := d.startRunner(ctx, m, client)
		if r != nil {
			d.runners[id] = r
		}
	}
	d.runMu.Unlock()
}

// stopAll shuts every engine down and waits for them, so a quit does not leave
// a half-written download or a state file that was never flushed.
func (d *daemon) stopAll() {
	d.runMu.Lock()
	runners := make([]*runner, 0, len(d.runners))
	for id, r := range d.runners {
		runners = append(runners, r)
		delete(d.runners, id)
	}
	d.runMu.Unlock()

	for _, r := range runners {
		d.stopRunner(r)
	}
}

// releaseDisconnectedVirtualMounts cleans up registrations that predate the
// current process. This happens only while signed out: a signed-in mount is
// about to reconnect, while a signed-out virtual mount would otherwise remain
// visible in Explorer with placeholders that no provider can hydrate.
func (d *daemon) releaseDisconnectedVirtualMounts(ctx context.Context) {
	d.mu.Lock()
	signedIn := d.cfg.ServerURL != "" && d.cfg.Token != ""
	mounts := append([]core.Mount(nil), d.cfg.Mounts...)
	d.mu.Unlock()
	if signedIn {
		return
	}
	for _, m := range mounts {
		if m.Mode != core.ModeVirtual {
			continue
		}
		if err := releaseDetachedVirtualMount(m.LocalPath); err != nil {
			d.log.Warn("could not release disconnected virtual drive registration",
				"mount", m.ID, "path", m.LocalPath, "error", err)
		}
	}
}

func (d *daemon) stopRunner(r *runner) {
	r.cancel()
	select {
	case <-r.done:
	case <-time.After(10 * time.Second):
		// A download in flight can take a moment to notice the cancellation. It
		// is not worth blocking a sign-out on forever, and everything it writes
		// is staged rather than in place.
		d.log.Warn("a sync engine did not stop in time", "mount", r.mountID)
	}
}

// startRunner builds the volume and engine for one mount and starts its loop.
//
// A failure to start is recorded on the runner rather than returned: the client
// stays up with the other folders working, and the settings page says which one
// is broken and why. Returning it would leave the caller to decide, and every
// caller would decide the same thing.
func (d *daemon) startRunner(ctx context.Context, m core.Mount, client *core.Client) *runner {
	runCtx, cancel := context.WithCancel(ctx)
	r := &runner{
		mountID: m.ID,
		cancel:  cancel,
		done:    make(chan struct{}),
		state:   "starting",
	}

	// Which backend materializes the mount is the one thing that differs by
	// mode: ModeSync is a real directory (diskfs, every platform); ModeVirtual
	// is a placeholder filesystem, which newVirtualVolume resolves per GOOS --
	// see virtual_windows.go and virtual_other.go. Falling back to a full
	// download when the virtual backend is unavailable would give the user the
	// one thing they chose this mode to avoid: a copy of a library too large
	// for the disk. So an unsupported platform is reported, not silently
	// downgraded.
	var volume vfs.Volume
	var err error
	switch m.Mode {
	case core.ModeSync:
		volume, err = diskfs.New(m.LocalPath, d.statePath(m.ID), core.NewFetcher(client, m), d.log)
	case core.ModeVirtual:
		volume, err = newVirtualVolume(m, d.statePath(m.ID), core.NewFetcher(client, m), d.log)
	default:
		err = fmt.Errorf("unknown mount mode %q", m.Mode)
	}
	switch {
	case errors.Is(err, vfs.ErrUnsupported):
		r.set("unavailable", err.Error())
		close(r.done)
		cancel()
		return r
	case err != nil:
		r.set("error", err.Error())
		close(r.done)
		cancel()
		return r
	}
	r.volume = volume

	engineMount := mountForEngine(m)
	engine, err := core.NewEngine(client, engineMount, volume, d, d.log)
	if err != nil {
		r.set("error", err.Error())
		close(r.done)
		cancel()
		return r
	}
	r.engine = engine
	// Read under runMu, which SetPaused takes after storing: either this
	// sees the new value, or SetPaused sees this runner.
	engine.SetPaused(d.paused.Load())
	engine.OnCycle = func(err error) {
		switch {
		case err == nil:
			r.finish()
		case errors.Is(err, diskfs.ErrRootMissing):
			// Named specially because the message decides what the user does
			// next, and "scan failed" would not.
			r.set("error", "The sync folder is missing. Reconnect the drive, or "+
				"remove this folder from the list.")
		default:
			r.set("error", err.Error())
		}
		d.record(err)
	}
	engine.OnProgress = r.progress
	engine.OnIssue = r.addIssue

	if err := volume.Start(runCtx); err != nil {
		r.set("error", err.Error())
		close(r.done)
		cancel()
		return r
	}

	markFolder(m.LocalPath, d.log)

	d.log.Info("syncing", "mount", m.ID, "space", m.SpaceID, "folder", m.LocalPath,
		"mode", string(m.Mode))

	go func() {
		defer close(r.done)
		defer func() {
			// Best effort: the state file is what keeps the next start from
			// treating the whole tree as new local files.
			stopCtx, cancelStop := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancelStop()
			if err := volume.Stop(stopCtx); err != nil {
				d.log.Warn("could not save the sync state", "mount", m.ID, "error", err)
			}
		}()

		err := engine.Run(runCtx)
		switch {
		case err == nil, errors.Is(err, context.Canceled):
			d.log.Info("stopped syncing", "mount", m.ID)
		case core.IsUnauthorized(err):
			// The engine stops on this deliberately: the token has been revoked
			// or the account disabled, and retrying forever would hammer the
			// server while never telling the user.
			r.set("error", "The server rejected this computer's token. Sign in again.")
			d.record(err)
		default:
			r.set("error", err.Error())
			d.record(err)
		}
	}()
	return r
}

func mountForEngine(m core.Mount) core.Mount {
	if m.Mode == core.ModeVirtual {
		// CFAPI's in-memory item map is deliberately not trusted across process
		// restarts. Rewalking metadata repopulates it, refreshes placeholder
		// state, and prevents Reconcile from mistaking old placeholders for new
		// local files that should be uploaded.
		m.Synced = false
	}
	return m
}

// statePath is where one mount's tracking file lives. In the config directory
// rather than in the synced folder: a file written into the folder would be
// uploaded and would appear on every other machine.
func (d *daemon) statePath(mountID string) string {
	return filepath.Join(d.dir, "state", "mount-"+mountID+".json")
}

// record keeps the most recent failure for the status page, and clears it on
// success so a transient blip does not stay on screen forever.
func (d *daemon) record(err error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if err == nil {
		d.last = nil
		return
	}
	d.last = err
}

// runnerStatus reports one mount's state for the UI.
func (d *daemon) runnerStatus(mountID string) (string, string) {
	d.runMu.Lock()
	r, ok := d.runners[mountID]
	d.runMu.Unlock()
	if !ok {
		return "stopped", "Not syncing. Sign in to start."
	}
	s := r.status()
	return s.state, s.detail
}
