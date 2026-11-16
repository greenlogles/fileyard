package core

import (
	"context"
	"io"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/greenlogles/fileyard/clients/vfs"
)

// drainLocalChanges is the LocalChanges-channel counterpart to pushOnce's
// ScanLocal loop (push_test.go). These exercise it against a minimal
// placeholder-style backend that implements vfs.LocalEditApplier but
// deliberately not vfs.LocalTree, since the two discovery mechanisms are
// meant to be mutually exclusive on any real backend.

type channelVolume struct {
	fakeVolume

	mu     sync.Mutex
	files  map[string]string
	marked map[string]vfs.Item
	forgot []string

	changes chan vfs.LocalChange
}

func newChannelVolume() *channelVolume {
	return &channelVolume{
		files:   map[string]string{},
		marked:  map[string]vfs.Item{},
		changes: make(chan vfs.LocalChange, 16),
	}
}

func (c *channelVolume) LocalChanges(context.Context) (<-chan vfs.LocalChange, error) {
	return c.changes, nil
}

func (c *channelVolume) OpenLocal(_ context.Context, p string) (io.ReadCloser, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	body, ok := c.files[p]
	if !ok {
		return nil, vfs.ErrNotFound
	}
	return io.NopCloser(strings.NewReader(body)), nil
}

func (c *channelVolume) MarkSynced(_ context.Context, item vfs.Item) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.marked[item.Path] = item
	return nil
}

func (c *channelVolume) Forget(_ context.Context, p string) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.forgot = append(c.forgot, p)
	return nil
}

func (c *channelVolume) Overwrite(ctx context.Context, item vfs.Item) error {
	return c.fakeVolume.UpdatePlaceholder(ctx, item)
}

func (c *channelVolume) markedItem(p string) (vfs.Item, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	i, ok := c.marked[p]
	return i, ok
}

var _ vfs.LocalEditApplier = (*channelVolume)(nil)

func pushEngineVolume(t *testing.T, s *spaceServer, vol vfs.Volume, m Mount) *Engine {
	t.Helper()
	if s.files == nil {
		s.files = map[string]string{}
	}
	if s.dirs == nil {
		s.dirs = map[string]bool{}
	}
	if m.ID == "" {
		m.ID = "m1"
	}
	if m.SpaceID == "" {
		m.SpaceID = "sp1"
	}
	if m.LocalPath == "" {
		m.LocalPath = "/tmp/mount"
	}
	if m.Mode == "" {
		m.Mode = ModeSync
	}
	m.Synced = true
	e, err := NewEngine(s.start(t), m, vol, &memStore{}, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	return e
}

func TestDrainLocalChangesUploadsAnEditReportedByTheBackend(t *testing.T) {
	s := &spaceServer{}
	vol := newChannelVolume()
	vol.files["notes.txt"] = "mine"
	vol.changes <- vfs.LocalChange{Kind: vfs.LocalCreate, Path: "notes.txt"}

	e := pushEngineVolume(t, s, vol, Mount{})
	if err := e.drainLocalChanges(context.Background()); err != nil {
		t.Fatal(err)
	}

	if got := s.files["notes.txt"]; got != "mine" {
		t.Errorf("the server holds %q, want %q", got, "mine")
	}
	if _, ok := vol.markedItem("notes.txt"); !ok {
		t.Fatal("the upload was not recorded; the next drain would upload it again")
	}
}

// The channel is documented as blocking until there is something to report --
// right for the backend producing it, wrong for this loop to wait on. With
// nothing queued, drainLocalChanges must return promptly rather than hang
// waiting for a next event.
func TestDrainLocalChangesDoesNotBlockWhenNothingIsQueued(t *testing.T) {
	s := &spaceServer{}
	vol := newChannelVolume()
	e := pushEngineVolume(t, s, vol, Mount{})

	done := make(chan struct{})
	go func() {
		e.drainLocalChanges(context.Background())
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("drainLocalChanges blocked with nothing queued")
	}
}

// A backend that never subscribes must not be asked again every cycle -- the
// second call must not re-invoke LocalChanges (which, for a real cfapi.Volume,
// registers OS callbacks and is not meant to be called repeatedly).
func TestDrainLocalChangesSubscribesOnlyOnce(t *testing.T) {
	s := &spaceServer{}
	vol := newChannelVolume()
	e := pushEngineVolume(t, s, vol, Mount{})

	if err := e.drainLocalChanges(context.Background()); err != nil {
		t.Fatal(err)
	}
	if !e.localChangesInit {
		t.Fatal("localChangesInit was not set after the first drain")
	}
	// A second drain with a fresh, unrelated channel value proves the engine
	// kept the one it already had rather than subscribing again.
	vol.changes = make(chan vfs.LocalChange, 1)
	vol.changes <- vfs.LocalChange{Kind: vfs.LocalCreate, Path: "second.txt"}
	if err := e.drainLocalChanges(context.Background()); err != nil {
		t.Fatal(err)
	}
	if _, ok := s.files["second.txt"]; ok {
		t.Error("the engine subscribed a second time and drained a channel it should have ignored")
	}
}

// A backend with no OpenLocal/MarkSynced/Forget/Overwrite -- a bare
// vfs.Volume, not a LocalEditApplier -- has nothing drainLocalChanges can act
// on, and must be skipped rather than panicking on a failed type assertion.
func TestDrainLocalChangesSkipsAVolumeWithoutOne(t *testing.T) {
	s := &spaceServer{}
	e := pushEngineVolume(t, s, &fakeVolume{}, Mount{})
	if err := e.drainLocalChanges(context.Background()); err != nil {
		t.Fatal(err)
	}
}

// --- reconcileLocalIfDue -----------------------------------------------------
//
// The fallback for a missed LocalChanges notification (vfs.LocalReconciler).
// reconcileVolume embeds channelVolume so it is both a LocalEditApplier (to
// act on what Reconcile finds) and a LocalReconciler (to report it), the same
// combination a real cfapi.Volume is.

type reconcileVolume struct {
	channelVolume

	mu      sync.Mutex
	changes []vfs.LocalChange
	calls   int
}

func (r *reconcileVolume) Reconcile(context.Context) ([]vfs.LocalChange, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.calls++
	c := r.changes
	r.changes = nil // one report only, like a real walk finding nothing next time
	return c, nil
}

func (r *reconcileVolume) callCount() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.calls
}

var _ vfs.LocalReconciler = (*reconcileVolume)(nil)

func TestReconcileLocalIfDueUploadsWhatItFinds(t *testing.T) {
	s := &spaceServer{}
	vol := &reconcileVolume{channelVolume: *newChannelVolume()}
	vol.files["drifted.txt"] = "found by reconcile"
	vol.changes = []vfs.LocalChange{{Kind: vfs.LocalCreate, Path: "drifted.txt"}}

	e := pushEngineVolume(t, s, vol, Mount{})
	if err := e.reconcileLocalIfDue(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got := s.files["drifted.txt"]; got != "found by reconcile" {
		t.Errorf("the server holds %q, want %q", got, "found by reconcile")
	}
	if _, ok := vol.markedItem("drifted.txt"); !ok {
		t.Error("the upload was not recorded")
	}
}

func TestReconcileLocalIfDueDoesNotRunAgainBeforeTheInterval(t *testing.T) {
	s := &spaceServer{}
	vol := &reconcileVolume{channelVolume: *newChannelVolume()}
	e := pushEngineVolume(t, s, vol, Mount{})
	e.ReconcileInterval = time.Hour

	if err := e.reconcileLocalIfDue(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := e.reconcileLocalIfDue(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got := vol.callCount(); got != 1 {
		t.Errorf("Reconcile was called %d times within the interval, want 1", got)
	}
}

// A backend that implements LocalReconciler but not LocalEditApplier has no
// way to act on what a reconcile would find, so it must not be called at
// all rather than discovering drift it cannot report anywhere.
type reconcilerOnlyVolume struct {
	fakeVolume
	calls int
}

func (r *reconcilerOnlyVolume) Reconcile(context.Context) ([]vfs.LocalChange, error) {
	r.calls++
	return nil, nil
}

func TestReconcileLocalIfDueSkipsAReconcilerThatCannotApplyChanges(t *testing.T) {
	s := &spaceServer{}
	vol := &reconcilerOnlyVolume{}
	e := pushEngineVolume(t, s, vol, Mount{})
	if err := e.reconcileLocalIfDue(context.Background()); err != nil {
		t.Fatal(err)
	}
	if vol.calls != 0 {
		t.Error("Reconcile was called on a backend with no way to apply what it finds")
	}
}

// A local edit must start a cycle as soon as the backend reports it, not wait
// out PollInterval: a placeholder backend has no scan of its own to run, so
// before this a saved file sat in the channel for up to the whole interval.
func TestALocalChangeWakesRunBeforePollInterval(t *testing.T) {
	s := &spaceServer{}
	vol := newChannelVolume()
	e := pushEngineVolume(t, s, vol, Mount{})
	e.PollInterval = time.Hour

	cycles := make(chan error, 8)
	e.OnCycle = func(err error) { cycles <- err }
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go e.Run(ctx)

	select {
	case err := <-cycles:
		if err != nil {
			t.Fatalf("first cycle: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the first cycle never finished")
	}

	vol.mu.Lock()
	vol.files["notes.txt"] = "mine"
	vol.mu.Unlock()
	vol.changes <- vfs.LocalChange{Kind: vfs.LocalCreate, Path: "notes.txt"}

	select {
	case err := <-cycles:
		if err != nil {
			t.Fatalf("second cycle: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the local change did not start a cycle")
	}
	if _, ok := vol.markedItem("notes.txt"); !ok {
		t.Fatal("the change that woke Run was not uploaded")
	}
}
