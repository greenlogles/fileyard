package index

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// The backfill exists for the library that arrived over rsync: indexed by a
// scan, which never hashes, and therefore invisible to a client's
// same-bytes-or-not decision until something reads it.

// openFromDisk is the opener a real caller supplies, reduced to the fixture's
// single local space.
func (f *fixture) opener() HashOpener {
	return func(ctx context.Context, spaceID, p string) (io.ReadCloser, error) {
		return os.Open(filepath.Join(f.backend.Root(), p))
	}
}

func fastBackfill() BackfillOptions {
	// The pause is the throttle in production; in a test it is dead time.
	return BackfillOptions{Batch: 4, Pause: time.Millisecond}
}

func TestBackfillHashesFilesAScanLeftAlone(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	for _, n := range []string{"a.txt", "b.txt", "sub/c.txt"} {
		writeAt(t, f.backend.Root(), n, "contents of "+n)
	}
	if _, err := f.scanner.ScanSpace(ctx, f.spaceID); err != nil {
		t.Fatal(err)
	}

	// A scan must not have hashed anything: that is the invariant the whole
	// design rests on, and the backfill exists precisely because of it.
	pending, err := f.scanner.PendingHashes(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if pending != 3 {
		t.Fatalf("after a scan, %d files await hashing; want all 3 -- a scan "+
			"that hashes makes a large tree unscannable", pending)
	}

	res, err := f.scanner.BackfillHashes(ctx, fastBackfill(), f.opener())
	if err != nil {
		t.Fatal(err)
	}
	if res.Hashed != 3 {
		t.Errorf("hashed %d, want 3 (skipped %d)", res.Hashed, res.Skipped)
	}

	if pending, _ := f.scanner.PendingHashes(ctx); pending != 0 {
		t.Errorf("%d files still await hashing", pending)
	}
	sum, err := f.scanner.CachedHash(ctx, f.spaceID, "sub/c.txt")
	if err != nil {
		t.Fatal(err)
	}
	if sum == "" {
		t.Error("a nested file was not hashed")
	}
}

// Idempotent and resumable: progress is the column itself, so a second pass
// must find nothing rather than redo the work.
func TestBackfillIsIdempotent(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	writeAt(t, f.backend.Root(), "a.txt", "body")
	if _, err := f.scanner.ScanSpace(ctx, f.spaceID); err != nil {
		t.Fatal(err)
	}
	if _, err := f.scanner.BackfillHashes(ctx, fastBackfill(), f.opener()); err != nil {
		t.Fatal(err)
	}

	res, err := f.scanner.BackfillHashes(ctx, fastBackfill(), f.opener())
	if err != nil {
		t.Fatal(err)
	}
	if res.Hashed != 0 {
		t.Errorf("a second pass re-hashed %d files", res.Hashed)
	}
}

// An unreadable file must not become an infinite read loop. The query is
// ordered, so a file that always fails sits at the head of every batch forever.
func TestBackfillStopsWhenItCannotMakeProgress(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	writeAt(t, f.backend.Root(), "broken.txt", "body")
	if _, err := f.scanner.ScanSpace(ctx, f.spaceID); err != nil {
		t.Fatal(err)
	}

	attempts := 0
	failing := func(ctx context.Context, spaceID, p string) (io.ReadCloser, error) {
		attempts++
		if attempts > 50 {
			t.Fatal("the backfill is looping on a file it cannot read")
		}
		return nil, errors.New("permission denied")
	}

	done := make(chan struct{})
	go func() {
		defer close(done)
		res, err := f.scanner.BackfillHashes(ctx, fastBackfill(), failing)
		if err != nil {
			t.Errorf("backfill returned %v; an unreadable file is not fatal", err)
		}
		if res.Hashed != 0 || res.Skipped == 0 {
			t.Errorf("result = %+v, want nothing hashed and something skipped", res)
		}
	}()

	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("the backfill did not stop on a file it could never hash")
	}
}

// A hash that describes bytes no longer on disk is worse than no hash: a client
// trusts it and skips a transfer it needed. When the file moves on mid-read the
// hash must be discarded, and -- just as important -- not counted as progress,
// or the sweep spins on a file it can never finish.
func TestBackfillDiscardsAHashForContentThatChangedUnderIt(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	writeAt(t, f.backend.Root(), "moving.txt", "first version")
	if _, err := f.scanner.ScanSpace(ctx, f.spaceID); err != nil {
		t.Fatal(err)
	}

	// The opener returns the old bytes, but the row has already moved on --
	// exactly what a write landing mid-read looks like.
	rewritten := false
	racing := func(ctx context.Context, spaceID, p string) (io.ReadCloser, error) {
		if !rewritten {
			rewritten = true
			later := time.Now().Add(2 * time.Second)
			writeAt(t, f.backend.Root(), "moving.txt", "second version, longer")
			os.Chtimes(filepath.Join(f.backend.Root(), "moving.txt"), later, later)
			if _, err := f.scanner.ScanSpace(ctx, f.spaceID); err != nil {
				return nil, err
			}
		}
		return io.NopCloser(strings.NewReader("first version")), nil
	}

	res, err := f.scanner.BackfillHashes(ctx, fastBackfill(), racing)
	if err != nil {
		t.Fatal(err)
	}
	if res.Hashed != 0 {
		t.Errorf("counted %d files as hashed though the content had changed", res.Hashed)
	}

	// Nothing was cached for content that was never on disk together.
	sum, err := f.scanner.CachedHash(ctx, f.spaceID, "moving.txt")
	if err != nil {
		t.Fatal(err)
	}
	if sum != "" {
		t.Errorf("cached %q for bytes that had already been replaced", sum)
	}
}

// Two sweeps would read every file twice, doubling exactly the load this is
// built to keep small.
func TestOnlyOneBackfillRunsAtATime(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	for i := range 8 {
		writeAt(t, f.backend.Root(), string(rune('a'+i))+".txt", "body")
	}
	if _, err := f.scanner.ScanSpace(ctx, f.spaceID); err != nil {
		t.Fatal(err)
	}

	started := make(chan struct{})
	release := make(chan struct{})
	slow := func(ctx context.Context, spaceID, p string) (io.ReadCloser, error) {
		select {
		case <-started:
		default:
			close(started)
		}
		<-release
		return os.Open(filepath.Join(f.backend.Root(), p))
	}

	go func() {
		f.scanner.BackfillHashes(ctx, fastBackfill(), slow)
	}()
	<-started

	_, err := f.scanner.BackfillHashes(ctx, fastBackfill(), f.opener())
	if !errors.Is(err, ErrBackfillRunning) {
		t.Errorf("a second concurrent sweep returned %v, want ErrBackfillRunning", err)
	}
	close(release)
}

// The size limit exists so a 50 GB disk image does not hold up the queue for a
// client that may never ask about it.
func TestBackfillHonoursTheSizeLimit(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	writeAt(t, f.backend.Root(), "small.txt", "tiny")
	writeAt(t, f.backend.Root(), "big.txt", strings.Repeat("x", 500))
	if _, err := f.scanner.ScanSpace(ctx, f.spaceID); err != nil {
		t.Fatal(err)
	}

	opts := fastBackfill()
	opts.MaxFileSize = 100
	res, err := f.scanner.BackfillHashes(ctx, opts, f.opener())
	if err != nil {
		t.Fatal(err)
	}
	if res.Hashed != 1 {
		t.Errorf("hashed %d, want only the small file", res.Hashed)
	}
	if sum, _ := f.scanner.CachedHash(ctx, f.spaceID, "big.txt"); sum != "" {
		t.Error("a file above the limit was hashed anyway")
	}
	// But it is still reachable on demand, which is what makes the limit safe.
	sum, err := f.scanner.Hash(ctx, f.spaceID, "big.txt", f.opener())
	if err != nil {
		t.Fatal(err)
	}
	if sum == "" {
		t.Error("a file skipped by the limit cannot be hashed on demand either")
	}
}

// Cancellation has to be prompt: this runs for hours, and a shutdown must not
// wait for it.
func TestBackfillStopsOnContextCancel(t *testing.T) {
	f := newFixture(t)
	writeAt(t, f.backend.Root(), "a.txt", "body")
	if _, err := f.scanner.ScanSpace(context.Background(), f.spaceID); err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err := f.scanner.BackfillHashes(ctx, fastBackfill(), f.opener())
	if !errors.Is(err, context.Canceled) {
		t.Errorf("err = %v, want context.Canceled", err)
	}
}
