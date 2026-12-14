package index

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/fsnotify/fsnotify"
	"github.com/greenlogles/fileyard/internal/space"
	"github.com/greenlogles/fileyard/internal/storage"
	"github.com/greenlogles/fileyard/internal/vfs"
)

// The watcher is an optimization, never a correctness mechanism.
//
// Its job is latency: a file that lands over rsync or SMB should appear in the
// UI in seconds rather than at the next scheduled scan. Everything it can miss
// -- a filesystem that does not deliver events, an exhausted watch limit, a
// burst that overflows the kernel queue -- is caught by the periodic scan,
// which is why that scan is never disabled. See CLAUDE.md: disk is the source
// of truth and the database is a rebuildable index.

const (
	// debounceWindow batches a burst of events into one rescan. Copying a
	// directory in emits thousands of events; rescanning per event would spend
	// the whole burst walking the tree.
	debounceWindow = 2 * time.Second
	// maxDebounce bounds how long a continuous stream of events can defer a
	// rescan. Without it, a long upload keeps resetting the timer and nothing
	// is ever indexed until it finishes.
	maxDebounce = 30 * time.Second
)

// Watcher keeps the index current between scheduled scans.
type Watcher struct {
	scanner *Scanner
	spaces  *space.Service
	log     *slog.Logger

	fsw *fsnotify.Watcher

	mu sync.Mutex
	// watched maps a real directory path to the space that owns it, so an
	// event can be attributed without re-querying.
	watched map[string]string
	// dirty holds spaces with pending changes, and when the first change in the
	// current batch arrived.
	dirty map[string]time.Time
	// lastEvent is when any event last arrived, used to detect quiet.
	lastEvent time.Time

	// degraded records that the watcher gave up, so the status endpoint can say
	// so rather than reporting a watcher that silently stopped working.
	degraded bool
	reason   string
}

func NewWatcher(scanner *Scanner, spaces *space.Service, log *slog.Logger) *Watcher {
	return &Watcher{
		scanner: scanner,
		spaces:  spaces,
		log:     log,
		watched: map[string]string{},
		dirty:   map[string]time.Time{},
	}
}

// Status describes what the watcher is actually doing, for the admin panel.
type Status struct {
	Running   bool   `json:"running"`
	Degraded  bool   `json:"degraded"`
	Reason    string `json:"reason,omitempty"`
	WatchDirs int    `json:"watchDirs"`
}

func (w *Watcher) Status() Status {
	w.mu.Lock()
	defer w.mu.Unlock()
	return Status{
		Running:   w.fsw != nil && !w.degraded,
		Degraded:  w.degraded,
		Reason:    w.reason,
		WatchDirs: len(w.watched),
	}
}

// Run watches every space until ctx is cancelled.
//
// It returns nil rather than an error when watching is impossible: a homelab
// install on NFS must still start and serve files, with the periodic scan doing
// the work. The caller logs the degradation; it is not a startup failure.
func (w *Watcher) Run(ctx context.Context) error {
	fsw, err := fsnotify.NewWatcher()
	if err != nil {
		w.markDegraded(fmt.Sprintf("could not create a filesystem watcher: %v", err))
		return nil
	}
	defer fsw.Close()

	w.mu.Lock()
	w.fsw = fsw
	w.mu.Unlock()

	if err := w.addAllSpaces(ctx); err != nil {
		w.log.Warn("could not watch every space", "error", err)
	}

	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return nil

		case ev, ok := <-fsw.Events:
			if !ok {
				return nil
			}
			w.handleEvent(ev)

		case err, ok := <-fsw.Errors:
			if !ok {
				return nil
			}
			// An overflow means the kernel dropped events, so the in-memory
			// picture is now incomplete. Rescanning everything is the only
			// honest response.
			w.log.Warn("filesystem watcher error", "error", err)
			w.markAllDirty()

		case <-ticker.C:
			w.flush(ctx)
		}
	}
}

// AddSpace starts watching a space created while the server was running.
func (w *Watcher) AddSpace(ctx context.Context, spaceID string) {
	w.mu.Lock()
	fsw := w.fsw
	degraded := w.degraded
	w.mu.Unlock()
	if fsw == nil || degraded {
		return
	}
	if err := w.watchSpace(ctx, spaceID); err != nil {
		w.log.Warn("could not watch new space", "space", spaceID, "error", err)
	}
}

func (w *Watcher) addAllSpaces(ctx context.Context) error {
	spaces, err := w.spaces.ListAll(ctx)
	if err != nil {
		return fmt.Errorf("list spaces: %w", err)
	}
	for _, sp := range spaces {
		if err := w.watchSpace(ctx, sp.ID); err != nil {
			w.log.Warn("could not watch space", "space", sp.ID, "slug", sp.Slug, "error", err)
		}
	}
	return nil
}

// watchSpace registers a watch on every directory in a space.
//
// inotify is not recursive, so each directory needs its own watch descriptor.
// That is also the resource that runs out: fs.inotify.max_user_watches is 8192
// on some distributions and a container cannot raise it, since it is a host
// sysctl.
func (w *Watcher) watchSpace(ctx context.Context, spaceID string) error {
	backend, err := w.spaces.Backend(ctx, spaceID)
	if err != nil {
		return err
	}
	// Only a real directory tree can be watched. An object store has no
	// filesystem to raise events, and no notification API this reaches, so it
	// relies on the periodic rescan alone -- which is the mechanism that
	// guarantees correctness anyway.
	tree, ok := backend.(storage.LocalTree)
	if !ok {
		return nil
	}
	root := tree.Root()

	return filepath.WalkDir(root, func(p string, d os.DirEntry, err error) error {
		if err != nil {
			// An unreadable subtree is not a reason to abandon the rest.
			return nil //nolint:nilerr // deliberate: skip and continue
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if !d.IsDir() {
			return nil
		}
		// The sidecar holds trash, thumbnails, and upload temp files. Watching
		// it would make every upload's staging write trigger a rescan.
		// A visible ZFS snapshot directory is read-only history, and watching
		// it would spend a descriptor per folder per snapshot.
		if d.Name() == vfs.SidecarDir || d.Name() == vfs.SnapshotDir {
			return filepath.SkipDir
		}

		w.mu.Lock()
		fsw := w.fsw
		w.mu.Unlock()
		if fsw == nil {
			return nil
		}

		if err := fsw.Add(p); err != nil {
			if errors.Is(err, syscall.ENOSPC) {
				// Out of watch descriptors. Keep what is already registered and
				// stop adding: partial coverage plus the periodic scan beats
				// tearing the whole thing down.
				w.markDegraded("ran out of inotify watches; raise fs.inotify.max_user_watches on the host " +
					"(a container cannot change it) or rely on the periodic scan")
				return filepath.SkipAll
			}
			return nil
		}

		w.mu.Lock()
		w.watched[p] = spaceID
		w.mu.Unlock()
		return nil
	})
}

func (w *Watcher) handleEvent(ev fsnotify.Event) {
	// Ignore anything inside the sidecar: upload staging and thumbnail writes
	// are our own doing and are already reflected in the index.
	if strings.Contains(ev.Name, string(os.PathSeparator)+vfs.SidecarDir+string(os.PathSeparator)) ||
		filepath.Base(ev.Name) == vfs.SidecarDir {
		return
	}

	dir := filepath.Dir(ev.Name)
	w.mu.Lock()
	spaceID, known := w.watched[dir]
	w.mu.Unlock()
	if !known {
		return
	}

	// A new directory needs its own watch, and it needs one before anything is
	// written inside it -- otherwise files created in the gap are missed until
	// the next scan.
	if ev.Has(fsnotify.Create) {
		if fi, err := os.Stat(ev.Name); err == nil && fi.IsDir() {
			w.mu.Lock()
			fsw := w.fsw
			w.mu.Unlock()
			if fsw != nil && fsw.Add(ev.Name) == nil {
				w.mu.Lock()
				w.watched[ev.Name] = spaceID
				w.mu.Unlock()
			}
		}
	}

	w.mu.Lock()
	if _, pending := w.dirty[spaceID]; !pending {
		w.dirty[spaceID] = time.Now()
	}
	w.lastEvent = time.Now()
	w.mu.Unlock()
}

func (w *Watcher) markAllDirty() {
	w.mu.Lock()
	defer w.mu.Unlock()
	now := time.Now()
	for _, spaceID := range w.watched {
		if _, pending := w.dirty[spaceID]; !pending {
			w.dirty[spaceID] = now
		}
	}
}

// flush rescans spaces whose events have gone quiet, or which have been dirty
// long enough that waiting for quiet is no longer reasonable.
func (w *Watcher) flush(ctx context.Context) {
	w.mu.Lock()
	var due []string
	now := time.Now()
	for spaceID, first := range w.dirty {
		if now.Sub(w.lastEvent) >= debounceWindow || now.Sub(first) >= maxDebounce {
			due = append(due, spaceID)
			delete(w.dirty, spaceID)
		}
	}
	w.mu.Unlock()

	for _, spaceID := range due {
		if ctx.Err() != nil {
			return
		}
		// A whole-space rescan rather than a targeted subtree update: it reuses
		// the one scanning path that is tested, and it is self-correcting if an
		// event was missed. The cost is a walk per burst, which a debounce of a
		// couple of seconds keeps rare.
		res, err := w.scanner.ScanSpace(ctx, spaceID)
		if err != nil {
			// A scan already running for this space is normal here, not an
			// error worth alarming about: it will pick up the changes.
			w.log.Debug("watcher rescan skipped", "space", spaceID, "error", err)
			continue
		}
		if res.Added+res.Updated+res.Removed > 0 {
			w.log.Info("watcher reindexed a space",
				"space", spaceID, "added", res.Added,
				"updated", res.Updated, "removed", res.Removed,
				"took", res.Duration)
		}
	}
}

// Disable marks the watcher as deliberately not running, so the admin panel can
// distinguish "turned off for this storage" from "crashed".
func (w *Watcher) Disable(reason string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.degraded = true
	w.reason = reason
}

func (w *Watcher) markDegraded(reason string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.degraded {
		return
	}
	w.degraded = true
	w.reason = reason
	w.log.Warn("filesystem watcher degraded; relying on the periodic scan", "reason", reason)
}
