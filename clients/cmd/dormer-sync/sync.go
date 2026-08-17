package main

import (
	"context"
	"errors"
	"path/filepath"
	"sync"
	"time"

	"github.com/greenlogles/dormer/clients/core"
	"github.com/greenlogles/dormer/clients/vfs/diskfs"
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

	mu     sync.Mutex
	state  string // starting, syncing, idle, error, unavailable
	detail string
}

func (r *runner) set(state, detail string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.state, r.detail = state, detail
}

func (r *runner) status() (string, string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.state, r.detail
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

	// Online-only needs a placeholder filesystem -- CfAPI, File Provider, FUSE
	// -- and none of those is built. Saying so plainly is the whole of the fix
	// available today; pretending by falling back to a full download would give
	// the user the one thing they chose this mode to avoid, which is a copy of
	// a library too large for the disk.
	if m.Mode != core.ModeSync {
		r.set("unavailable",
			"Online-only folders need the virtual drive, which is not built yet. "+
				"Remove this folder and add it again as Always available.")
		close(r.done)
		cancel()
		return r
	}

	volume, err := diskfs.New(m.LocalPath, d.statePath(m.ID), core.NewFetcher(client, m), d.log)
	if err != nil {
		r.set("error", err.Error())
		close(r.done)
		cancel()
		return r
	}
	engine, err := core.NewEngine(client, m, volume, d, d.log)
	if err != nil {
		r.set("error", err.Error())
		close(r.done)
		cancel()
		return r
	}
	engine.OnCycle = func(err error) {
		switch {
		case err == nil:
			r.set("idle", "")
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

	if err := volume.Start(runCtx); err != nil {
		r.set("error", err.Error())
		close(r.done)
		cancel()
		return r
	}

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
	return r.status()
}
