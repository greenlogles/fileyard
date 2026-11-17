package core

import (
	"context"
	"io"
	"testing"
	"time"

	"github.com/greenlogles/fileyard/clients/vfs"
)

func waitCycle(t *testing.T, cycles <-chan error, what string) {
	t.Helper()
	select {
	case err := <-cycles:
		if err != nil {
			t.Fatalf("%s: %v", what, err)
		}
	case <-time.After(5 * time.Second):
		t.Fatalf("%s never finished", what)
	}
}

// While paused, nothing syncs -- not a poll, not a local change -- and
// resuming carries what accumulated in the meantime.
func TestPausedEngineSyncsNothingUntilResumed(t *testing.T) {
	s := &spaceServer{}
	vol := newChannelVolume()
	e := pushEngineVolume(t, s, vol, Mount{})
	e.PollInterval = 20 * time.Millisecond

	cycles := make(chan error, 64)
	e.OnCycle = func(err error) { cycles <- err }
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go e.Run(ctx)
	waitCycle(t, cycles, "first cycle")

	e.SetPaused(true)
	// A cycle may already have been past the pause check; let it drain.
	time.Sleep(100 * time.Millisecond)
	for len(cycles) > 0 {
		<-cycles
	}

	vol.mu.Lock()
	vol.files["notes.txt"] = "mine"
	vol.mu.Unlock()
	vol.changes <- vfs.LocalChange{Kind: vfs.LocalCreate, Path: "notes.txt"}

	select {
	case err := <-cycles:
		t.Fatalf("a cycle ran while paused (err %v)", err)
	case <-time.After(300 * time.Millisecond):
	}
	if _, ok := vol.markedItem("notes.txt"); ok {
		t.Fatal("a local change was uploaded while paused")
	}

	e.SetPaused(false)
	waitCycle(t, cycles, "cycle after resuming")
	if _, ok := vol.markedItem("notes.txt"); !ok {
		t.Fatal("the change made while paused was not uploaded after resuming")
	}
}

// blockingVolume holds every upload open until its context ends.
type blockingVolume struct {
	*channelVolume
	started  chan struct{}
	returned chan struct{}
}

func (b *blockingVolume) OpenLocal(ctx context.Context, p string) (io.ReadCloser, error) {
	select {
	case b.started <- struct{}{}:
	default:
	}
	<-ctx.Done()
	b.returned <- struct{}{}
	return nil, ctx.Err()
}

// Pausing interrupts the cycle in flight instead of waiting for it, and the
// interruption is not reported as a failure.
func TestPauseInterruptsTheCycleInFlight(t *testing.T) {
	s := &spaceServer{}
	vol := &blockingVolume{channelVolume: newChannelVolume(), started: make(chan struct{}, 1), returned: make(chan struct{}, 1)}
	e := pushEngineVolume(t, s, vol, Mount{})
	e.PollInterval = time.Hour

	cycles := make(chan error, 8)
	e.OnCycle = func(err error) { cycles <- err }
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- e.Run(ctx) }()
	waitCycle(t, cycles, "first cycle")

	vol.changes <- vfs.LocalChange{Kind: vfs.LocalCreate, Path: "big.iso"}
	select {
	case <-vol.started:
	case <-time.After(5 * time.Second):
		t.Fatal("the upload never started")
	}

	e.SetPaused(true)
	select {
	case <-vol.returned:
	case <-time.After(5 * time.Second):
		t.Fatal("pausing did not cancel the upload in flight")
	}
	select {
	case err := <-cycles:
		t.Fatalf("the interrupted cycle was reported: %v", err)
	case <-time.After(300 * time.Millisecond):
	}
	select {
	case err := <-done:
		t.Fatalf("Run returned on pause: %v", err)
	default:
	}
	if !e.Paused() {
		t.Fatal("Paused() is false after SetPaused(true)")
	}
}
