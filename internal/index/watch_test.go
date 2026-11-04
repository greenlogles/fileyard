package index

import (
	"context"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/greenlogles/fileyard/internal/vfs"
)

// waitForIndexed polls the index for a path, so the test measures "did the
// watcher notice" rather than a fixed sleep.
func waitForIndexed(t *testing.T, f *fixture, path string, within time.Duration) bool {
	t.Helper()
	deadline := time.Now().Add(within)
	for time.Now().Before(deadline) {
		entries, err := f.scanner.loadIndex(context.Background(), f.spaceID)
		if err != nil {
			t.Fatalf("load index: %v", err)
		}
		if _, ok := entries[path]; ok {
			return true
		}
		time.Sleep(100 * time.Millisecond)
	}
	return false
}

// The point of the watcher: a file written outside the application -- by rsync,
// SMB, or a shell -- shows up without an explicit rescan.
func TestWatcherIndexesOutOfBandWrite(t *testing.T) {
	f := newFixture(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	w := NewWatcher(f.scanner, f.spaces, log)

	done := make(chan struct{})
	go func() {
		defer close(done)
		if err := w.Run(ctx); err != nil {
			t.Errorf("Run: %v", err)
		}
	}()

	// Give Run a moment to register the initial watches.
	time.Sleep(300 * time.Millisecond)
	if st := w.Status(); st.Degraded {
		t.Skipf("watcher degraded in this environment: %s", st.Reason)
	}

	// Write straight to disk, bypassing the application entirely.
	if err := os.WriteFile(filepath.Join(f.backend.Root(), "dropped.txt"), []byte("hello"), 0o644); err != nil {
		t.Fatal(err)
	}

	if !waitForIndexed(t, f, "dropped.txt", 15*time.Second) {
		t.Fatal("file written out of band was never indexed")
	}

	cancel()
	<-done
}

// A directory created after startup must be watched too, or files landing in a
// freshly rsynced subtree stay invisible until the next scan.
func TestWatcherPicksUpNewDirectories(t *testing.T) {
	f := newFixture(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	w := NewWatcher(f.scanner, f.spaces, log)

	done := make(chan struct{})
	go func() {
		defer close(done)
		w.Run(ctx)
	}()
	time.Sleep(300 * time.Millisecond)
	if st := w.Status(); st.Degraded {
		t.Skipf("watcher degraded in this environment: %s", st.Reason)
	}

	sub := filepath.Join(f.backend.Root(), "newdir")
	if err := os.Mkdir(sub, 0o755); err != nil {
		t.Fatal(err)
	}
	// Let the create event register a watch on the new directory before the
	// file lands in it.
	time.Sleep(500 * time.Millisecond)
	if err := os.WriteFile(filepath.Join(sub, "inside.txt"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}

	if !waitForIndexed(t, f, "newdir/inside.txt", 15*time.Second) {
		t.Fatal("file in a newly created directory was never indexed")
	}

	cancel()
	<-done
}

// The sidecar carries upload staging and thumbnails. Watching it would make
// every upload's temp write trigger a rescan of the space it belongs to.
func TestWatcherIgnoresSidecar(t *testing.T) {
	f := newFixture(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	w := NewWatcher(f.scanner, f.spaces, log)

	done := make(chan struct{})
	go func() {
		defer close(done)
		w.Run(ctx)
	}()
	time.Sleep(300 * time.Millisecond)

	w.mu.Lock()
	for dir := range w.watched {
		if filepath.Base(dir) == vfs.SidecarDir {
			w.mu.Unlock()
			t.Fatalf("watching the sidecar directory %s", dir)
		}
	}
	w.mu.Unlock()

	cancel()
	<-done
}
