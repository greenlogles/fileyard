package core

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"path"
	"sync"
	"time"

	"github.com/greenlogles/fileyard/clients/vfs"
)

// The sync loop.
//
// One mount, one loop. It walks the tree once to establish initial state, then
// follows the change journal from a cursor. Everything platform-specific is
// behind vfs.Volume, so this file is exercised on any machine with no
// filesystem driver, no signing, and no operating system involvement at all --
// which is the point, because this is where the errors that lose data live.
//
// Two rules govern the whole thing:
//
//   - The cursor advances only after the changes it covers have been applied.
//     Saving it first and crashing loses those changes permanently and
//     silently, and the client would never know to look for them again.
//   - A rename is applied as a rename. The journal reports it as one precisely
//     so a client does not delete and re-download a file that merely moved, and
//     throwing that away here would waste the server-side work that makes it
//     possible.

// Store persists a mount's sync position across restarts.
//
// An interface because the desktop client will keep this in a config file, and
// tests keep it in memory. Nothing here should care which.
type Store interface {
	Save(ctx context.Context, m Mount) error
}

// Engine syncs one mount.
type Engine struct {
	client *Client
	volume vfs.Volume
	store  Store
	log    *slog.Logger

	mount Mount

	// localChanges is the subscription obtained from volume.LocalChanges, for
	// a placeholder backend. Held across cycles rather than re-requested every
	// time: LocalChanges is a one-time subscribe, not a poll (see its own doc
	// comment), and a backend registering OS callbacks again on every cycle
	// would be wrong even where it happened not to fail outright.
	//
	// localChangesInit distinguishes "not subscribed yet" from "subscribed,
	// but the backend has nothing to report" (a nil channel is a valid state
	// for the latter -- vfs.ErrUnsupported means never try again).
	localChanges     <-chan vfs.LocalChange
	localChangesInit bool
	// early holds a change Run received while waiting between cycles. Run
	// listens on localChanges so a local edit starts a cycle at once instead
	// of waiting out PollInterval, but the cycle still pulls first;
	// drainLocalChanges applies this before reading the channel again.
	early []vfs.LocalChange

	// failKey and failCount track a journal entry that keeps failing, so it
	// can be skipped and reported rather than blocking the mount forever.
	failKey   string
	failCount int

	// OnIssue, when set, receives problems the user should see: a change
	// skipped after repeated failures, or a file kept twice because both
	// sides changed it. Like OnCycle it must not block.
	OnIssue func(Issue)

	// lastReconcile is when Reconcile last ran, for a vfs.LocalReconciler
	// backend. Zero means never.
	lastReconcile time.Time

	// PollInterval is how long to wait after an empty poll. Only used when the
	// server has nothing new; a feed reporting More is read again immediately.
	PollInterval time.Duration

	// ReconcileInterval bounds how often a placeholder backend's local tree
	// is re-walked as a fallback against a missed LocalChanges notification
	// (see vfs.LocalReconciler). Zero uses defaultReconcileInterval. Has no
	// effect on a backend that does not implement LocalReconciler, which
	// already re-derives truth from disk every cycle via ScanLocal.
	ReconcileInterval time.Duration

	// OnCycle, when set, is called after every cycle with whatever that cycle
	// produced -- nil when it succeeded. It exists because Run deliberately
	// swallows failures and retries, which is right for the loop and wrong for
	// the user: without this the UI would show a client that looks fine while
	// nothing has transferred for a day.
	//
	// It must not block; the desktop client stores the value and returns.
	OnCycle func(err error)

	// OnProgress reports bounded work while a cycle is active. Total is zero
	// when the complete size of the tree is not knowable without walking it
	// twice; UIs render that as indeterminate while still showing ItemsDone.
	// Like OnCycle, it must not block.
	OnProgress func(Progress)

	// kick lets Kick interrupt Run's PollInterval wait so a manually
	// requested sync starts immediately instead of at the next tick.
	// Buffered 1: a Kick that lands while a cycle is already running (and so
	// nobody is receiving yet) must not block the caller, and a second Kick
	// before the first is consumed collapses to the same one wake-up, which
	// is correct -- there is only ever "a sync was requested," never a count.
	kick chan struct{}

	// pauseMu guards paused and cycleCancel. Pausing cancels the cycle in
	// flight rather than letting it finish, because a first walk or a large
	// upload can run for an hour and a pause that waits for it is not one.
	pauseMu     sync.Mutex
	paused      bool
	cycleCancel context.CancelFunc
}

// errPaused is what an interrupted cycle returns; Run neither logs it nor
// reports it through OnCycle, since nothing failed.
var errPaused = errors.New("sync paused")

// SetPaused stops or resumes syncing without stopping the engine or its
// volume. The volume stays connected on purpose: an online-only file must
// still open while sync is paused, and stopping a placeholder backend would
// make every unhydrated file unreadable. Safe from any goroutine.
func (e *Engine) SetPaused(paused bool) {
	e.pauseMu.Lock()
	e.paused = paused
	if paused && e.cycleCancel != nil {
		e.cycleCancel()
	}
	e.pauseMu.Unlock()
	if !paused {
		e.Kick()
	}
}

// Paused reports whether SetPaused(true) is in effect.
func (e *Engine) Paused() bool {
	e.pauseMu.Lock()
	defer e.pauseMu.Unlock()
	return e.paused
}

// cycle runs one syncOnce that SetPaused can interrupt.
func (e *Engine) cycle(ctx context.Context) error {
	cctx, cancel := context.WithCancel(ctx)
	defer cancel()
	e.pauseMu.Lock()
	if e.paused {
		e.pauseMu.Unlock()
		return errPaused
	}
	e.cycleCancel = cancel
	e.pauseMu.Unlock()

	err := e.syncOnce(cctx)

	e.pauseMu.Lock()
	e.cycleCancel = nil
	interrupted := e.paused && cctx.Err() != nil && ctx.Err() == nil
	e.pauseMu.Unlock()
	if interrupted {
		// The interrupted cycle may have taken local changes off the
		// backend's channel and dropped them unapplied. A reconcile on the
		// first cycle after resuming finds them again from disk.
		e.lastReconcile = time.Time{}
		return errPaused
	}
	return err
}

// Issue is something the user should know about and may need to act on.
type Issue struct {
	Time    time.Time
	Kind    string // "conflict" (both copies kept) or "skipped" (not applied)
	Path    string
	Message string
}

func (e *Engine) reportIssue(i Issue) {
	if i.Time.IsZero() {
		i.Time = time.Now()
	}
	if e.OnIssue != nil {
		e.OnIssue(i)
	}
}

// maxApplyAttempts is how many cycles in a row one journal entry may fail
// before it is skipped and reported. Three cycles is about a minute and a
// half at the default poll interval.
const maxApplyAttempts = 3

// transient reports a failure that waiting can fix -- the server or the
// network having a bad minute. Those are retried indefinitely and never
// count towards skipping: skipping a change because the server was down
// would leave the folder quietly different from the server.
func transient(err error) bool {
	var apiErr *APIError
	if errors.As(err, &apiErr) {
		return apiErr.Retryable()
	}
	var netErr net.Error
	return errors.As(err, &netErr) || errors.Is(err, io.ErrUnexpectedEOF) ||
		errors.Is(err, context.DeadlineExceeded) || errors.Is(err, vfs.ErrNotHydrated)
}

// Progress is one snapshot of work within a sync cycle.
type Progress struct {
	Phase     string // walking or syncing
	ItemsDone int
	Total     int // zero means not known yet
	Current   string
}

func (e *Engine) reportProgress(p Progress) {
	if e.OnProgress != nil {
		e.OnProgress(p)
	}
}

// NewEngine builds a sync engine for one mount.
func NewEngine(c *Client, m Mount, v vfs.Volume, store Store, log *slog.Logger) (*Engine, error) {
	if err := m.Validate(); err != nil {
		return nil, err
	}
	if log == nil {
		log = slog.Default()
	}
	e := &Engine{
		client:       c,
		volume:       v,
		store:        store,
		log:          log,
		mount:        m,
		PollInterval: 30 * time.Second,
		kick:         make(chan struct{}, 1),
	}
	// A backend that acts on its own -- moving a local file aside so the
	// server's can take its name -- reports it here, so the user hears of it.
	if n, ok := v.(vfs.Notifier); ok {
		n.SetNotify(func(n vfs.Notice) {
			e.reportIssue(Issue{Kind: n.Kind, Path: n.Path, Message: n.Message})
		})
	}
	return e, nil
}

// Mount returns the current mount state, including the cursor.
func (e *Engine) Mount() Mount { return e.mount }

// Run syncs until ctx ends.
//
// Errors are logged and retried rather than returned, because a sync client
// that stops on the first network blip is useless -- with one exception. A
// rejected credential is not a transient condition: the token has been revoked
// or the account disabled, and retrying forever hammers the server while the
// user is never told. That one stops.
func (e *Engine) Run(ctx context.Context) error {
	for {
		err := e.cycle(ctx)
		if e.OnCycle != nil && ctx.Err() == nil && !errors.Is(err, errPaused) {
			e.OnCycle(err)
		}
		switch {
		case ctx.Err() != nil:
			return ctx.Err()
		case err == nil, errors.Is(err, errPaused):
		case IsUnauthorized(err):
			return fmt.Errorf("the server rejected this client's credential: %w", err)
		default:
			e.log.Warn("sync failed; will retry",
				"mount", e.mount.ID, "space", e.mount.SpaceID, "error", err)
		}

		// While paused there is no poll tick: only a resume (which kicks) or
		// the end of ctx wakes this. Local changes are still collected.
		var tick <-chan time.Time
		if !e.Paused() {
			tick = time.After(e.PollInterval)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-tick:
		case <-e.kick:
		case c, open := <-e.localChanges:
			if open {
				e.early = append(e.early, c)
			} else {
				e.localChanges = nil
			}
		}
	}
}

// Kick interrupts the PollInterval wait so a manually requested sync (a
// "Sync now" button) runs immediately instead of waiting for the next tick.
// A no-op while a cycle is already in flight -- syncOnce is already about to
// pick up whatever a kick would have asked for -- and safe to call from any
// goroutine.
func (e *Engine) Kick() {
	select {
	case e.kick <- struct{}{}:
	default:
	}
}

// syncOnce brings the mount up to date and returns.
func (e *Engine) syncOnce(ctx context.Context) error {
	// An unsynced mount has no meaningful cursor. Walking first is not an
	// optimization: a client that resumed from a cursor without initial state
	// would silently never learn about anything that existed before it first
	// connected, and would look like it was working.
	if !e.mount.Synced {
		if err := e.walk(ctx); err != nil {
			return err
		}
	}

	// Drain the journal. A feed reporting More is read again straight away --
	// a client catching up after a large import should not spend an interval
	// per page.
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		more, err := e.pollOnce(ctx)
		if err != nil {
			return err
		}
		if !more {
			break
		}
	}

	// Then the other direction, and in that order deliberately: see push.go.
	// Nothing runs concurrently with this -- a scan that overlapped the pull
	// would see files the pull was in the middle of writing and offer them back
	// to the server as the user's own edits.
	if err := e.pushOnce(ctx); err != nil {
		return err
	}

	// A fallback against a missed LocalChanges notification -- see
	// vfs.LocalReconciler's own doc comment -- runs before the drain below so
	// anything it finds is carried up in the same cycle it was found, rather
	// than waiting a full cycle to be noticed.
	if err := e.reconcileLocalIfDue(ctx); err != nil {
		return err
	}

	// A placeholder backend's edits arrive on a channel instead of a scan (see
	// drainLocalChanges), but the same "nothing concurrent with the pull"
	// discipline applies: this runs in the same sequential phase as pushOnce,
	// never overlapping the pull direction above.
	return e.drainLocalChanges(ctx)
}

// defaultReconcileInterval is used when Engine.ReconcileInterval is zero.
// Coarser than PollInterval on purpose: unlike the journal poll, a
// reconcile pass walks the entire local tree, so running it every cycle
// would make idle disk I/O scale with how large the mount is rather than
// with how often something actually changes.
const defaultReconcileInterval = 10 * time.Minute

// reconcileLocalIfDue re-derives local state from disk for a
// vfs.LocalReconciler backend, at most once per ReconcileInterval, as a
// fallback against a missed LocalChanges notification -- see that
// interface's own doc comment for why one is needed at all. A no-op for any
// other backend, including one that implements only LocalEditApplier.
func (e *Engine) reconcileLocalIfDue(ctx context.Context) error {
	r, ok := e.volume.(vfs.LocalReconciler)
	if !ok {
		return nil
	}
	applier, ok := e.volume.(vfs.LocalEditApplier)
	if !ok {
		return nil
	}

	interval := e.ReconcileInterval
	if interval <= 0 {
		interval = defaultReconcileInterval
	}
	if !e.lastReconcile.IsZero() && time.Since(e.lastReconcile) < interval {
		return nil
	}
	// Set before running, not after: a reconcile that keeps failing (a
	// permissions problem, an unreadable subtree) must not turn into a tight
	// retry loop hammering the disk every cycle.
	e.lastReconcile = time.Now()

	changes, err := r.Reconcile(ctx)
	if err != nil {
		return fmt.Errorf("reconcile local tree: %w", err)
	}
	if len(changes) == 0 {
		return nil
	}
	e.log.Warn("local reconcile found drift a notification missed",
		"mount", e.mount.ID, "changes", len(changes))

	p := &push{engine: e, tree: applier, listings: map[string]map[string]Entry{}}
	var failed []error
	for i, c := range changes {
		e.reportProgress(Progress{Phase: "syncing", ItemsDone: i,
			Total: len(changes), Current: c.Path})
		if err := p.apply(ctx, c); err != nil {
			if IsUnauthorized(err) {
				return err
			}
			failed = append(failed, fmt.Errorf("%s %q: %w", changeName(c.Kind), c.Path, err))
		}
		e.reportProgress(Progress{Phase: "syncing", ItemsDone: i + 1,
			Total: len(changes), Current: c.Path})
	}
	return errors.Join(failed...)
}

// drainLocalChanges carries edits a placeholder backend's OS callbacks
// reported -- Explorer renames, saves, deletes -- to the server. It is the
// LocalChanges-channel counterpart to pushOnce's ScanLocal loop: same
// destination (push.apply), different discovery mechanism.
//
// The drain is non-blocking: LocalChanges documents its channel as something
// that "blocks until there is something to report," which is right for the
// backend producing it but wrong for this loop to wait on, since syncOnce
// must still return promptly when there is nothing new so the poll cadence
// (and the pull direction on the next cycle) is not held hostage by a quiet
// mount. Whatever is queued is drained now; anything that arrives after is
// picked up on the next cycle.
func (e *Engine) drainLocalChanges(ctx context.Context) error {
	applier, ok := e.volume.(vfs.LocalEditApplier)
	if !ok {
		return nil
	}
	if !e.localChangesInit {
		e.localChangesInit = true
		ch, err := e.volume.LocalChanges(ctx)
		switch {
		case errors.Is(err, vfs.ErrUnsupported):
			return nil
		case err != nil:
			return fmt.Errorf("subscribe to local changes: %w", err)
		}
		e.localChanges = ch
	}
	if e.localChanges == nil && len(e.early) == 0 {
		return nil
	}

	p := &push{engine: e, tree: applier, listings: map[string]map[string]Entry{}}
	var failed []error
	done := 0
	early := e.early
	e.early = nil
	for _, c := range early {
		if err := p.apply(ctx, c); err != nil {
			if IsUnauthorized(err) {
				return err
			}
			failed = append(failed, fmt.Errorf("%s %q: %w", changeName(c.Kind), c.Path, err))
		}
		done++
		e.reportProgress(Progress{Phase: "syncing", ItemsDone: done, Current: c.Path})
	}
	for {
		select {
		case c, open := <-e.localChanges:
			if !open {
				e.localChanges = nil
				return errors.Join(failed...)
			}
			// Total is unknown -- this is a live channel, not a pre-fetched
			// batch -- so it is reported zero, the same "indeterminate" shape
			// walkDir's own progress reports use.
			e.reportProgress(Progress{Phase: "syncing", ItemsDone: done, Current: c.Path})
			if err := p.apply(ctx, c); err != nil {
				if IsUnauthorized(err) {
					// Not a per-file problem; the rest of the batch would fail
					// identically.
					return err
				}
				failed = append(failed, fmt.Errorf("%s %q: %w", changeName(c.Kind), c.Path, err))
			}
			done++
			e.reportProgress(Progress{Phase: "syncing", ItemsDone: done, Current: c.Path})
		default:
			return errors.Join(failed...)
		}
	}
}

// pollOnce reads one page of the journal and applies it. It reports whether
// another page is waiting.
func (e *Engine) pollOnce(ctx context.Context) (bool, error) {
	since := e.mount.Cursor
	if !e.mount.Synced {
		// Should not happen -- syncOnce walks first -- but a cursor read from a
		// mount that never synced would replay history against an empty tree.
		since = FromNow
	}

	feed, err := e.client.Changes(ctx, e.mount.SpaceID, since, 0)
	if err != nil {
		return false, fmt.Errorf("read changes: %w", err)
	}

	// The cursor has fallen outside the retained journal: pruned away while
	// this client was offline, or the log was truncated or restored beneath it.
	// Applying the page anyway would leave the client permanently missing
	// whatever it did not see, with nothing to indicate it.
	if feed.ResyncRequired {
		e.log.Info("the server asked for a resync; walking the tree again",
			"mount", e.mount.ID, "cursor", e.mount.Cursor)
		e.mount.Synced = false
		if err := e.walk(ctx); err != nil {
			return false, err
		}
		// walk sets the cursor from its own pre-walk reading, so the entries
		// this feed carried are either already reflected in the walk or will
		// arrive on the next poll.
		return false, nil
	}

	for i, c := range feed.Changes {
		e.reportProgress(Progress{Phase: "syncing", ItemsDone: i,
			Total: len(feed.Changes), Current: c.Path})
		if err := e.apply(ctx, c); err != nil {
			// Stop at the first failure and leave the cursor where it is. The
			// next pass retries from here, which repeats a few already-applied
			// changes -- harmless, because every Volume operation is required
			// to be idempotent -- rather than skipping one.
			//
			// Except for an entry that keeps failing for a reason waiting will
			// not fix. Left alone it holds every later change hostage, so after
			// maxApplyAttempts cycles it is skipped and shown to the user, who
			// can resync the folder from the server.
			wrapped := fmt.Errorf("apply %s of %q: %w", c.Kind, c.Path, err)
			if ctx.Err() != nil || IsUnauthorized(err) || transient(err) {
				return false, wrapped
			}
			key := fmt.Sprintf("%d/%d/%s/%s", since, i, c.Kind, c.Path)
			if key == e.failKey {
				e.failCount++
			} else {
				e.failKey, e.failCount = key, 1
			}
			if e.failCount < maxApplyAttempts {
				return false, wrapped
			}
			e.log.Warn("skipping a server change that keeps failing",
				"mount", e.mount.ID, "kind", c.Kind, "path", c.Path, "error", err)
			e.reportIssue(Issue{Kind: "skipped", Path: c.Path, Message: fmt.Sprintf(
				"The server's %s of this item could not be applied here: %v. "+
					"Resync the folder to rebuild it from the server.", c.Kind, err)})
			e.failKey, e.failCount = "", 0
		}
		e.reportProgress(Progress{Phase: "syncing", ItemsDone: i + 1,
			Total: len(feed.Changes), Current: c.Path})
	}

	// Only now. Everything above has been applied.
	e.mount.Cursor = feed.Cursor
	if err := e.persist(ctx); err != nil {
		return false, err
	}
	return feed.More, nil
}

// apply materializes one journal entry.
func (e *Engine) apply(ctx context.Context, c Change) error {
	local, ok := e.mount.Local(c.Path)
	if !ok {
		// Outside this mount's prefix. The journal covers the whole space and a
		// mount rooted at a subfolder must ignore the rest.
		return nil
	}

	// A name valid on the server -- which may run on Linux -- can be one this
	// filesystem refuses outright, and a Windows os.Rename onto a colon fails
	// with the same "parameter is incorrect" every time. Left as a real error,
	// the cursor never advances past it and the whole mount is stuck retrying
	// this one file forever. Skipped, everything after it still syncs.
	if vfs.LocalNamingRestricted() && (c.Kind == ChangeCreate || c.Kind == ChangeUpdate || c.Kind == ChangeRename) {
		if reason := vfs.UnsyncableReason(path.Base(local)); reason != "" {
			e.log.Warn("skipping an item this filesystem cannot store",
				"mount", e.mount.ID, "path", c.Path, "reason", reason)
			return nil
		}
	}

	switch c.Kind {
	case ChangeCreate, ChangeUpdate:
		item := vfs.Item{
			ID:      c.FileID,
			Path:    local,
			Size:    c.Size,
			ModTime: c.ModTime,
			IsDir:   c.IsDir,
			ETag:    c.ETag,
		}
		var err error
		if c.Kind == ChangeCreate {
			err = e.volume.CreatePlaceholder(ctx, item)
		} else {
			err = e.volume.UpdatePlaceholder(ctx, item)
		}
		if errors.Is(err, vfs.ErrLocallyModified) {
			// The user edited this file since the client last wrote it, and the
			// server has a different version. Neither copy is the server's to
			// discard, so both are kept -- see resolveLocalEdit.
			return e.resolveLocalEdit(ctx, item)
		}
		return err

	case ChangeDelete:
		if local == "" {
			// The mount root is the local container for either the whole space or
			// a mounted subfolder; it is not itself a server placeholder. Folder
			// deletion journals every descendant separately, so those following
			// entries remove the actual contents while this one only preserves the
			// registered/sync root. Older servers could also journal a bogus empty
			// path after accepting mkdir of the space root.
			e.log.Warn("ignoring a delete of the mount container",
				"mount", e.mount.ID, "path", c.Path)
			return nil
		}
		return e.volume.RemovePlaceholder(ctx, local)

	case ChangeRename:
		oldLocal, oldOK := e.mount.Local(c.OldPath)
		switch {
		case oldOK:
			// The ordinary case, and the reason the journal reports renames at
			// all: the file keeps its identity and whatever contents are
			// already local, instead of being downloaded again.
			err := e.volume.RenamePlaceholder(ctx, c.FileID, oldLocal, local)
			if !errors.Is(err, vfs.ErrNotFound) {
				return err
			}
			// Nothing local under either name: create it fresh, which is
			// what this change amounts to here.
			return e.volume.CreatePlaceholder(ctx, vfs.Item{
				ID: c.FileID, Path: local, Size: c.Size,
				ModTime: c.ModTime, IsDir: c.IsDir, ETag: c.ETag,
			})
		default:
			// Moved into this mount from outside its prefix. There is nothing
			// local to rename, so it is a create here.
			return e.volume.CreatePlaceholder(ctx, vfs.Item{
				ID: c.FileID, Path: local, Size: c.Size,
				ModTime: c.ModTime, IsDir: c.IsDir, ETag: c.ETag,
			})
		}

	default:
		// An unknown kind from a newer server. Ignoring it is wrong -- it may
		// have been a delete -- but so is guessing. Report it so the mount
		// resyncs rather than diverging quietly.
		return fmt.Errorf("%w: %q", ErrUnknownChangeKind, c.Kind)
	}
}

// ErrUnknownChangeKind is a journal entry this client does not understand,
// which means the server is newer than it is.
var ErrUnknownChangeKind = errors.New("unknown change kind")

// walk establishes initial state by listing the tree, then records the cursor
// to follow from.
//
// The cursor is read *before* the walk. Anything that changes during the walk
// is then replayed by the journal afterwards -- wasteful but correct. Reading
// it after would leave a window in which a change is in neither the walk nor
// the journal, and that file would be wrong until something else touched it.
func (e *Engine) walk(ctx context.Context) error {
	feed, err := e.client.Changes(ctx, e.mount.SpaceID, FromNow, 0)
	if err != nil {
		return fmt.Errorf("read the journal position: %w", err)
	}
	startCursor := feed.Cursor

	workers := 1
	if e.mount.Mode == ModeSync {
		workers = walkWorkers
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	pool := &walkPool{slots: make(chan struct{}, workers), cancel: cancel}
	e.reportProgress(Progress{Phase: "walking"})
	err = e.walkDir(ctx, e.mount.Prefix, pool)
	pool.wg.Wait()
	// A worker's failure cancels ctx, so the walk itself then reports only
	// that it was cancelled; the worker's error is the one worth showing.
	if perr := pool.firstErr(); perr != nil {
		return perr
	}
	if err != nil {
		return err
	}

	e.mount.Cursor = startCursor
	e.mount.Synced = true
	e.log.Info("initial walk complete",
		"mount", e.mount.ID, "space", e.mount.SpaceID, "cursor", startCursor)
	return e.persist(ctx)
}

// walkWorkers is how many files the initial walk creates at once in sync
// mode, where creating one means downloading it. One at a time, every file
// cost a full round trip, mostly the server reading a small file off a hard
// disk, and a 30,000-file space took most of an hour. A placeholder backend
// transfers nothing on create, and the Windows one has never been driven
// concurrently, so it stays at one.
const walkWorkers = 4

// walkPool bounds the files the walk creates concurrently. Folders are always
// created inline, before anything inside them is queued.
type walkPool struct {
	slots  chan struct{}
	cancel context.CancelFunc
	wg     sync.WaitGroup
	mu     sync.Mutex
	err    error
	done   int
}

func (p *walkPool) firstErr() error {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.err
}

// count records one finished item and returns the running total.
func (p *walkPool) count() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.done++
	return p.done
}

// run runs f on a free slot, or inline with a single slot so a one-worker
// walk keeps the exact order it always had.
func (p *walkPool) run(ctx context.Context, f func() error) error {
	if cap(p.slots) == 1 {
		return f()
	}
	select {
	case p.slots <- struct{}{}:
	case <-ctx.Done():
		return ctx.Err()
	}
	p.wg.Add(1)
	go func() {
		defer p.wg.Done()
		defer func() { <-p.slots }()
		if err := f(); err != nil {
			p.mu.Lock()
			if p.err == nil {
				p.err = err
			}
			p.mu.Unlock()
			p.cancel()
		}
	}()
	return nil
}

// createWalked creates one listed item locally.
//
// A file already there that this client never wrote is what adding a folder
// that holds a copy of the space looks like. The pull refuses to overwrite
// it, and before this was handled the refusal failed the whole walk, which
// restarted from the top every cycle and never finished. It is settled the
// same way as in the journal: identical bytes are adopted with no transfer,
// different ones are kept as a conflicted copy.
func (e *Engine) createWalked(ctx context.Context, item vfs.Item) error {
	err := e.volume.CreatePlaceholder(ctx, item)
	if errors.Is(err, vfs.ErrLocallyModified) {
		err = e.resolveLocalEdit(ctx, item)
	}
	if err != nil {
		return fmt.Errorf("create placeholder %q: %w", item.Path, err)
	}
	return nil
}

// walkDir lists one directory and recurses, creating placeholders as it goes.
func (e *Engine) walkDir(ctx context.Context, dir string, pool *walkPool) error {
	cursor := ""
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		page, err := e.client.List(ctx, e.mount.SpaceID, dir, cursor, 0)
		if err != nil {
			return fmt.Errorf("list %q: %w", dir, err)
		}

		for _, entry := range page.Entries {
			local, ok := e.mount.Local(entry.Path)
			if !ok {
				continue
			}
			// A name valid on the server -- which may run on Linux -- can be
			// one this filesystem refuses outright (a colon in the name, on
			// Windows, fails os.Rename with "the parameter is incorrect").
			// Left as a real error, walkDir returns and the whole initial
			// walk retries from the top forever, never reaching anything
			// after this one entry. Skipped, and -- for a folder -- not
			// recursed into, everything else still comes down.
			if vfs.LocalNamingRestricted() {
				if reason := vfs.UnsyncableReason(entry.Name); reason != "" {
					e.log.Warn("skipping an item this filesystem cannot store",
						"mount", e.mount.ID, "path", entry.Path, "reason", reason)
					continue
				}
			}
			// No file id from a listing: the API returns entries, not journal
			// records. A backend that needs identity resolves it on first
			// hydration; until then the path is the handle, which is exactly
			// the state a fresh client is in anyway.
			item := vfs.Item{
				Path: local, Size: entry.Size, ModTime: entry.ModTime,
				IsDir: entry.IsDir, ETag: entry.ETag,
			}
			if !entry.IsDir {
				if err := pool.run(ctx, func() error {
					if err := e.createWalked(ctx, item); err != nil {
						return err
					}
					e.reportProgress(Progress{Phase: "walking", ItemsDone: pool.count(), Current: local})
					return nil
				}); err != nil {
					return err
				}
				continue
			}
			if err := e.createWalked(ctx, item); err != nil {
				return err
			}
			e.reportProgress(Progress{Phase: "walking", ItemsDone: pool.count(), Current: local})
			if err := e.walkDir(ctx, entry.Path, pool); err != nil {
				return err
			}
		}

		if page.NextCursor == "" {
			return nil
		}
		cursor = page.NextCursor
	}
}

func (e *Engine) persist(ctx context.Context) error {
	if e.store == nil {
		return nil
	}
	if err := e.store.Save(ctx, e.mount); err != nil {
		return fmt.Errorf("save sync state: %w", err)
	}
	return nil
}

// Fetcher returns the vfs.Fetcher a platform backend uses to hydrate a file.
func (e *Engine) Fetcher() vfs.Fetcher { return NewFetcher(e.client, e.mount) }

// NewFetcher builds the content source for one mount, without an engine.
//
// Separate from Engine.Fetcher because of the order things are built in: a
// backend is constructed with a fetcher, and the engine is constructed with the
// backend, so a fetcher that could only come from an engine would be a cycle.
//
// Bound to the mount, so a backend never has to know which space it is serving
// or where inside it this mount is rooted -- it has a mount-relative path and
// asks for bytes.
func NewFetcher(c *Client, m Mount) vfs.Fetcher {
	return vfs.FetcherFunc(func(ctx context.Context, p string, offset, length int64, w io.Writer) error {
		started := time.Now()
		rc, err := c.Open(ctx, m.SpaceID, m.Remote(p), offset, length)
		if err != nil {
			if IsNotFound(err) {
				return vfs.ErrNotFound
			}
			return err
		}
		defer rc.Close()
		n, err := io.Copy(w, rc)
		if err != nil {
			return fmt.Errorf("hydrate %q: %w", p, err)
		}
		if c.log != nil {
			c.log.Debug("downloaded file data", "mount", m.ID, "path", p,
				"offset", offset, "requestedLength", length, "bytes", n,
				"duration", time.Since(started))
		}
		return nil
	})
}
