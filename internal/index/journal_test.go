package index

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func kinds(cs []Change) map[string]string {
	out := map[string]string{}
	for _, c := range cs {
		out[c.Path] = c.Kind
	}
	return out
}

// The journal's whole point is that it sees changes no handler did. A file
// dropped in over rsync reaches the index only through a scan, and a client
// that never learns about it has silently lost data.
func TestJournalRecordsOutOfBandChanges(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()

	// Establish a cursor before anything exists. This is the case that used to
	// trap a new client: an empty space yields cursor 0, and if 0 then meant
	// "from now" it would never be told about anything again.
	feed, err := f.scanner.Changes(ctx, f.spaceID, FromNow, 0)
	if err != nil {
		t.Fatal(err)
	}
	start := feed.Cursor
	if start != 0 {
		t.Fatalf("an empty space should start at cursor 0, got %d", start)
	}

	// Written straight to disk, as rsync or SMB would.
	if err := os.WriteFile(filepath.Join(f.backend.Root(), "dropped.txt"), []byte("hi"), 0o640); err != nil {
		t.Fatal(err)
	}
	if _, err := f.scanner.ScanSpace(ctx, f.spaceID); err != nil {
		t.Fatal(err)
	}

	feed, err = f.scanner.Changes(ctx, f.spaceID, start, 0)
	if err != nil {
		t.Fatal(err)
	}
	got := kinds(feed.Changes)
	if got["dropped.txt"] != ChangeCreate {
		t.Fatalf("changes = %v, want a create of dropped.txt", got)
	}
	if feed.Cursor <= start {
		t.Error("the cursor did not advance")
	}
}

func TestJournalRecordsUpdatesAndDeletes(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	p := filepath.Join(f.backend.Root(), "doc.txt")

	if err := os.WriteFile(p, []byte("one"), 0o640); err != nil {
		t.Fatal(err)
	}
	if _, err := f.scanner.ScanSpace(ctx, f.spaceID); err != nil {
		t.Fatal(err)
	}
	after, _ := f.scanner.Changes(ctx, f.spaceID, FromNow, 0)

	// Rewrite with a distinct mtime, since the etag is derived from size+mtime.
	if err := os.WriteFile(p, []byte("two-longer"), 0o640); err != nil {
		t.Fatal(err)
	}
	future := time.Now().Add(2 * time.Second)
	os.Chtimes(p, future, future)
	if _, err := f.scanner.ScanSpace(ctx, f.spaceID); err != nil {
		t.Fatal(err)
	}

	feed, _ := f.scanner.Changes(ctx, f.spaceID, after.Cursor, 0)
	if k := kinds(feed.Changes)["doc.txt"]; k != ChangeUpdate {
		t.Errorf("after a rewrite, kind = %q, want %q", k, ChangeUpdate)
	}

	mid := feed.Cursor
	if err := os.Remove(p); err != nil {
		t.Fatal(err)
	}
	if _, err := f.scanner.ScanSpace(ctx, f.spaceID); err != nil {
		t.Fatal(err)
	}
	feed, _ = f.scanner.Changes(ctx, f.spaceID, mid, 0)
	if k := kinds(feed.Changes)["doc.txt"]; k != ChangeDelete {
		t.Errorf("after a removal, kind = %q, want %q", k, ChangeDelete)
	}
}

// Interactive deletes go through Remove rather than a scan, and must journal
// every path beneath the one removed -- a client that hears only about the
// folder would keep the files inside it forever.
func TestJournalRecordsInteractiveRemoveOfATree(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()

	for _, rel := range []string{"dir/a.txt", "dir/sub/b.txt"} {
		full := filepath.Join(f.backend.Root(), rel)
		os.MkdirAll(filepath.Dir(full), 0o750)
		if err := os.WriteFile(full, []byte("x"), 0o640); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := f.scanner.ScanSpace(ctx, f.spaceID); err != nil {
		t.Fatal(err)
	}
	base, _ := f.scanner.Changes(ctx, f.spaceID, FromNow, 0)

	if err := f.scanner.Remove(ctx, f.spaceID, "dir"); err != nil {
		t.Fatal(err)
	}

	feed, _ := f.scanner.Changes(ctx, f.spaceID, base.Cursor, 0)
	got := kinds(feed.Changes)
	for _, want := range []string{"dir", "dir/a.txt", "dir/sub/b.txt"} {
		if got[want] != ChangeDelete {
			t.Errorf("no delete recorded for %q; got %v", want, got)
		}
	}
}

// since=0 means "start from now". Replaying history to a client that is about
// to walk the tree anyway is wasted work.
func TestJournalFromZeroReturnsCursorOnly(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	os.WriteFile(filepath.Join(f.backend.Root(), "a.txt"), []byte("x"), 0o640)
	if _, err := f.scanner.ScanSpace(ctx, f.spaceID); err != nil {
		t.Fatal(err)
	}

	feed, err := f.scanner.Changes(ctx, f.spaceID, FromNow, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(feed.Changes) != 0 {
		t.Errorf("FromNow returned %d changes, want none", len(feed.Changes))
	}
	if feed.Cursor == 0 {
		t.Error("FromNow must still return a usable cursor")
	}
	if feed.ResyncRequired {
		t.Error("a fresh client should not be told to resync")
	}
}

func TestJournalPagesAndReportsMore(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	for i := 0; i < 12; i++ {
		os.WriteFile(filepath.Join(f.backend.Root(), string(rune('a'+i))+".txt"), []byte("x"), 0o640)
	}
	if _, err := f.scanner.ScanSpace(ctx, f.spaceID); err != nil {
		t.Fatal(err)
	}

	seen := 0
	cursor := int64(0) // 0 is a real cursor: everything from the beginning
	for range 10 {
		feed, err := f.scanner.Changes(ctx, f.spaceID, cursor, 5)
		if err != nil {
			t.Fatal(err)
		}
		seen += len(feed.Changes)
		cursor = feed.Cursor
		if !feed.More {
			break
		}
		if len(feed.Changes) != 5 {
			t.Fatalf("a page reporting More returned %d, want the full 5", len(feed.Changes))
		}
	}
	if seen != 12 {
		t.Errorf("paged through %d changes, want 12", seen)
	}
}

// A cursor older than the retained history cannot be served honestly. Returning
// a partial log would leave the client permanently missing whatever was pruned.
func TestJournalDemandsResyncWhenCursorIsTooOld(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	os.WriteFile(filepath.Join(f.backend.Root(), "a.txt"), []byte("x"), 0o640)
	if _, err := f.scanner.ScanSpace(ctx, f.spaceID); err != nil {
		t.Fatal(err)
	}
	// A client that has seen nothing yet sits at cursor 0.
	staleCursor := int64(0)

	// Age every entry past the retention window, then prune.
	if _, err := f.scanner.db.ExecContext(ctx,
		`UPDATE changes SET at = ?`, time.Now().Add(-48*time.Hour).UnixMilli()); err != nil {
		t.Fatal(err)
	}
	if _, err := f.scanner.PruneChanges(ctx, time.Hour); err != nil {
		t.Fatal(err)
	}

	// New activity, so the space has history again -- just not the client's.
	os.WriteFile(filepath.Join(f.backend.Root(), "b.txt"), []byte("y"), 0o640)
	if _, err := f.scanner.ScanSpace(ctx, f.spaceID); err != nil {
		t.Fatal(err)
	}

	got, err := f.scanner.Changes(ctx, f.spaceID, staleCursor, 0)
	if err != nil {
		t.Fatal(err)
	}
	if !got.ResyncRequired {
		t.Fatalf("a cursor before the pruned history was served %d changes instead of a resync",
			len(got.Changes))
	}
	if got.Cursor == 0 {
		t.Error("a resync response must still carry a cursor to restart from")
	}
}

func TestPruneChangesKeepsRecentEntries(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	os.WriteFile(filepath.Join(f.backend.Root(), "keep.txt"), []byte("x"), 0o640)
	if _, err := f.scanner.ScanSpace(ctx, f.spaceID); err != nil {
		t.Fatal(err)
	}

	n, err := f.scanner.PruneChanges(ctx, 24*time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	if n != 0 {
		t.Errorf("pruned %d recent entries, want 0", n)
	}
}

// One space's journal must not leak into another's.
func TestJournalIsScopedToItsSpace(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	os.WriteFile(filepath.Join(f.backend.Root(), "mine.txt"), []byte("x"), 0o640)
	if _, err := f.scanner.ScanSpace(ctx, f.spaceID); err != nil {
		t.Fatal(err)
	}

	feed, err := f.scanner.Changes(ctx, "some-other-space", 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(feed.Changes) != 0 {
		t.Errorf("another space's feed returned %d changes", len(feed.Changes))
	}
}

// A scan that finds nothing new must journal nothing. If an unchanged file were
// re-journalled on every scan, a sync client would re-download the whole space
// on a timer -- the single most expensive bug this feature could have.
func TestJournalIsSilentWhenNothingChanged(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	os.WriteFile(filepath.Join(f.backend.Root(), "steady.txt"), []byte("x"), 0o640)
	if _, err := f.scanner.ScanSpace(ctx, f.spaceID); err != nil {
		t.Fatal(err)
	}
	settled, _ := f.scanner.Changes(ctx, f.spaceID, FromNow, 0)

	for i := range 3 {
		if _, err := f.scanner.ScanSpace(ctx, f.spaceID); err != nil {
			t.Fatal(err)
		}
		feed, err := f.scanner.Changes(ctx, f.spaceID, settled.Cursor, 0)
		if err != nil {
			t.Fatal(err)
		}
		if len(feed.Changes) != 0 {
			t.Fatalf("rescan %d journalled %d spurious changes: %v",
				i+1, len(feed.Changes), kinds(feed.Changes))
		}
	}
}

// The same, for a file written through the application rather than found by a
// scan: the interactive index update and the scanner must agree on the etag, or
// the next scan reports a change that did not happen.
func TestJournalIsSilentAfterAnInteractiveWrite(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()

	p := filepath.Join(f.backend.Root(), "written.txt")
	os.WriteFile(p, []byte("hello"), 0o640)
	fi, err := os.Stat(p)
	if err != nil {
		t.Fatal(err)
	}
	// As files.Service does after a write.
	if err := f.scanner.Upsert(ctx, Entry{
		SpaceID: f.spaceID, Path: "written.txt", Name: "written.txt",
		Size: fi.Size(), ModTime: fi.ModTime(), ETag: MakeETag(fi.Size(), fi.ModTime()),
	}); err != nil {
		t.Fatal(err)
	}
	after, _ := f.scanner.Changes(ctx, f.spaceID, FromNow, 0)

	if _, err := f.scanner.ScanSpace(ctx, f.spaceID); err != nil {
		t.Fatal(err)
	}
	feed, _ := f.scanner.Changes(ctx, f.spaceID, after.Cursor, 0)
	if len(feed.Changes) != 0 {
		t.Errorf("the scan disagreed with the interactive write and journalled %v",
			kinds(feed.Changes))
	}
}
