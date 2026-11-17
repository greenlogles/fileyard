package core

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/greenlogles/fileyard/clients/vfs/diskfs"
)

// walkEngine is an unsynced sync-mode mount over a real diskfs folder, so the
// first cycle walks, and local holds what is already in the folder.
func walkEngine(t *testing.T, s *spaceServer, local map[string]string) (*Engine, string) {
	t.Helper()
	if s.dirs == nil {
		s.dirs = map[string]bool{}
	}
	dir := t.TempDir()
	for p, body := range local {
		if err := os.WriteFile(filepath.Join(dir, p), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	m := Mount{ID: "m1", SpaceID: "sp1", LocalPath: dir, Mode: ModeSync}
	c := s.start(t)
	v, err := diskfs.New(dir, filepath.Join(t.TempDir(), "state.json"), NewFetcher(c, m), log)
	if err != nil {
		t.Fatal(err)
	}
	if err := v.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	e, err := NewEngine(c, m, v, &memStore{}, log)
	if err != nil {
		t.Fatal(err)
	}
	return e, dir
}

func readLocal(t *testing.T, dir, p string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(dir, p))
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// Adding a folder that already holds a copy of the space used to fail the
// first walk on the first such file, every cycle, so it never finished.
func TestTheFirstWalkSettlesFilesAlreadyInTheFolder(t *testing.T) {
	s := &spaceServer{files: map[string]string{"same.txt": "same", "differs.txt": "server", "new.txt": "new"}}
	e, dir := walkEngine(t, s, map[string]string{"same.txt": "same", "differs.txt": "mine"})

	if err := e.syncOnce(context.Background()); err != nil {
		t.Fatal(err)
	}
	if !e.mount.Synced {
		t.Fatal("the walk did not complete")
	}
	if got := s.downloads.Load(); got != 2 {
		t.Errorf("%d downloads, want 2: the identical file is adopted, not fetched", got)
	}
	if len(s.writes) != 1 || !s.writes[0].fork || s.writes[0].body != "mine" {
		t.Errorf("writes %+v, want the differing local copy kept as one fork", s.writes)
	}
	if got := readLocal(t, dir, "differs.txt"); got != "server" {
		t.Errorf("differs.txt holds %q, want the server's copy beside the fork", got)
	}
	if got := readLocal(t, dir, "new.txt"); got != "new" {
		t.Errorf("new.txt holds %q", got)
	}
}

func TestTheFirstWalkDownloadsSeveralFilesAtOnce(t *testing.T) {
	s := &spaceServer{files: map[string]string{}, downloadDelay: 20 * time.Millisecond}
	for i := range 20 {
		s.files[fmt.Sprintf("f%02d.txt", i)] = fmt.Sprintf("body %d", i)
	}
	e, dir := walkEngine(t, s, nil)

	if err := e.syncOnce(context.Background()); err != nil {
		t.Fatal(err)
	}
	for p, body := range s.files {
		if got := readLocal(t, dir, p); got != body {
			t.Errorf("%s holds %q, want %q", p, got, body)
		}
	}
	if peak := s.peak.Load(); peak < 2 || peak > walkWorkers {
		t.Errorf("at most %d downloads ran at once, want 2..%d", peak, walkWorkers)
	}
}

// A failure in one worker ends the walk with that failure, not with the
// cancellation it causes in the others, and the mount stays unsynced so the
// next cycle walks again.
func TestAFailedDownloadFailsTheWalk(t *testing.T) {
	s := &spaceServer{files: map[string]string{"a.txt": "a", "b.txt": "b"}, gone: map[string]bool{"b.txt": true}}
	e, _ := walkEngine(t, s, nil)

	err := e.syncOnce(context.Background())
	if err == nil || errors.Is(err, context.Canceled) {
		t.Fatalf("syncOnce returned %v, want the download failure", err)
	}
	if e.mount.Synced {
		t.Error("a failed walk marked the mount synced")
	}
}
