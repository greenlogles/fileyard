package index

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// Identity is what makes a rename cheap for a client. Without it a moved file
// arrives as a delete plus a create, and the only honest response is to
// download the whole thing again -- on a large file over a phone connection,
// the difference between a usable sync client and an unusable one.

func changeByPath(cs []Change, p string) *Change {
	for i := range cs {
		if cs[i].Path == p {
			return &cs[i]
		}
	}
	return nil
}

func writeAt(t *testing.T, root, rel, body string) {
	t.Helper()
	full := filepath.Join(root, rel)
	if err := os.MkdirAll(filepath.Dir(full), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(full, []byte(body), 0o640); err != nil {
		t.Fatal(err)
	}
}

// The exact path: the app was told this was a move, so it must never guess.
func TestInteractiveRenameKeepsIdentity(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	writeAt(t, f.backend.Root(), "notes.txt", "hello")
	if _, err := f.scanner.ScanSpace(ctx, f.spaceID); err != nil {
		t.Fatal(err)
	}

	before, _ := f.scanner.Changes(ctx, f.spaceID, FromNow, 0)
	original, err := f.scanner.Get(ctx, f.spaceID, "notes.txt")
	if err != nil {
		t.Fatal(err)
	}

	if err := os.Rename(filepath.Join(f.backend.Root(), "notes.txt"),
		filepath.Join(f.backend.Root(), "renamed.txt")); err != nil {
		t.Fatal(err)
	}
	if err := f.scanner.Rename(ctx, f.spaceID, "notes.txt", "renamed.txt"); err != nil {
		t.Fatal(err)
	}

	moved, err := f.scanner.Get(ctx, f.spaceID, "renamed.txt")
	if err != nil {
		t.Fatalf("the file is not indexed at its new path: %v", err)
	}
	if moved.ID != original.ID {
		t.Errorf("the id changed across a rename: %q -> %q", original.ID, moved.ID)
	}
	if _, err := f.scanner.Get(ctx, f.spaceID, "notes.txt"); err == nil {
		t.Error("the old path is still indexed")
	}

	feed, _ := f.scanner.Changes(ctx, f.spaceID, before.Cursor, 0)
	if len(feed.Changes) != 1 {
		t.Fatalf("a rename journalled %d changes, want 1: %+v", len(feed.Changes), feed.Changes)
	}
	c := feed.Changes[0]
	if c.Kind != ChangeRename {
		t.Errorf("kind = %q, want %q", c.Kind, ChangeRename)
	}
	if c.OldPath != "notes.txt" || c.Path != "renamed.txt" {
		t.Errorf("rename recorded %q -> %q", c.OldPath, c.Path)
	}
	if c.FileID != original.ID {
		t.Errorf("the change names file %q, want %q", c.FileID, original.ID)
	}
}

// Renaming a folder moves files the client is tracking by their own paths. If
// only the folder were journalled, every file under it would be stranded.
func TestRenamingAFolderJournalsItsChildren(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	writeAt(t, f.backend.Root(), "old/a.txt", "1")
	writeAt(t, f.backend.Root(), "old/sub/b.txt", "2")
	if _, err := f.scanner.ScanSpace(ctx, f.spaceID); err != nil {
		t.Fatal(err)
	}
	before, _ := f.scanner.Changes(ctx, f.spaceID, FromNow, 0)

	childID, err := f.scanner.Get(ctx, f.spaceID, "old/sub/b.txt")
	if err != nil {
		t.Fatal(err)
	}

	if err := os.Rename(filepath.Join(f.backend.Root(), "old"),
		filepath.Join(f.backend.Root(), "new")); err != nil {
		t.Fatal(err)
	}
	if err := f.scanner.Rename(ctx, f.spaceID, "old", "new"); err != nil {
		t.Fatal(err)
	}

	feed, _ := f.scanner.Changes(ctx, f.spaceID, before.Cursor, 0)
	for _, want := range []struct{ from, to string }{
		{"old", "new"},
		{"old/a.txt", "new/a.txt"},
		{"old/sub", "new/sub"},
		{"old/sub/b.txt", "new/sub/b.txt"},
	} {
		c := changeByPath(feed.Changes, want.to)
		if c == nil {
			t.Errorf("no change journalled for %q", want.to)
			continue
		}
		if c.Kind != ChangeRename || c.OldPath != want.from {
			t.Errorf("%q: kind %q from %q, want a rename from %q",
				want.to, c.Kind, c.OldPath, want.from)
		}
	}

	moved, err := f.scanner.Get(ctx, f.spaceID, "new/sub/b.txt")
	if err != nil {
		t.Fatalf("a nested file did not move with its folder: %v", err)
	}
	if moved.ID != childID.ID {
		t.Error("a nested file lost its identity when its folder was renamed")
	}
	// The renamed subtree must be searchable under its new name and not its old.
	hits, err := f.scanner.Search(ctx, []string{f.spaceID}, "new", 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(hits) == 0 {
		t.Error("nothing matches the new folder name; the search index did not follow")
	}
}

// The heuristic path: a file moved with mv, discovered by a scan. The app was
// never told, so this is a guess -- but a guess worth making, because rsync and
// SMB are how a homelab actually reorganises files.
func TestScanPairsAnOutOfBandRename(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	writeAt(t, f.backend.Root(), "photo.jpg", "some bytes here")
	if _, err := f.scanner.ScanSpace(ctx, f.spaceID); err != nil {
		t.Fatal(err)
	}
	before, _ := f.scanner.Changes(ctx, f.spaceID, FromNow, 0)
	original, _ := f.scanner.Get(ctx, f.spaceID, "photo.jpg")

	// mv preserves size and mtime, which is the evidence the pairing uses.
	if err := os.Rename(filepath.Join(f.backend.Root(), "photo.jpg"),
		filepath.Join(f.backend.Root(), "holiday.jpg")); err != nil {
		t.Fatal(err)
	}
	res, err := f.scanner.ScanSpace(ctx, f.spaceID)
	if err != nil {
		t.Fatal(err)
	}
	if res.Renamed != 1 {
		t.Errorf("scan reported %d renames, want 1 (added %d, removed %d)",
			res.Renamed, res.Added, res.Removed)
	}

	moved, err := f.scanner.Get(ctx, f.spaceID, "holiday.jpg")
	if err != nil {
		t.Fatal(err)
	}
	if moved.ID != original.ID {
		t.Error("the paired rename issued a new id instead of keeping the old one")
	}

	feed, _ := f.scanner.Changes(ctx, f.spaceID, before.Cursor, 0)
	if len(feed.Changes) != 1 {
		t.Fatalf("journalled %d changes, want a single rename: %+v", len(feed.Changes), feed.Changes)
	}
	if c := feed.Changes[0]; c.Kind != ChangeRename || c.OldPath != "photo.jpg" {
		t.Errorf("journalled %q from %q, want a rename from photo.jpg", c.Kind, c.OldPath)
	}
}

// The guess must stay a timid one. Pairing two unrelated files tells a client
// to move a file it should have kept, which loses data; failing to pair costs
// one re-download. These are the cases where the evidence does not support it.
func TestScanRefusesAmbiguousRenames(t *testing.T) {
	t.Run("identical files moved together cannot be told apart", func(t *testing.T) {
		f := newFixture(t)
		ctx := context.Background()
		// Same content and the same mtime: copying a tree does this.
		stamp := time.Now().Add(-time.Hour)
		for _, n := range []string{"a.txt", "b.txt"} {
			writeAt(t, f.backend.Root(), n, "same size")
			os.Chtimes(filepath.Join(f.backend.Root(), n), stamp, stamp)
		}
		if _, err := f.scanner.ScanSpace(ctx, f.spaceID); err != nil {
			t.Fatal(err)
		}

		for _, n := range []string{"a.txt", "b.txt"} {
			if err := os.Rename(filepath.Join(f.backend.Root(), n),
				filepath.Join(f.backend.Root(), "moved-"+n)); err != nil {
				t.Fatal(err)
			}
			os.Chtimes(filepath.Join(f.backend.Root(), "moved-"+n), stamp, stamp)
		}
		res, err := f.scanner.ScanSpace(ctx, f.spaceID)
		if err != nil {
			t.Fatal(err)
		}
		if res.Renamed != 0 {
			t.Errorf("paired %d renames between indistinguishable files; "+
				"a wrong pair moves a file the client should have kept", res.Renamed)
		}
	})

	t.Run("empty files carry no evidence", func(t *testing.T) {
		f := newFixture(t)
		ctx := context.Background()
		writeAt(t, f.backend.Root(), "empty.txt", "")
		if _, err := f.scanner.ScanSpace(ctx, f.spaceID); err != nil {
			t.Fatal(err)
		}
		if err := os.Rename(filepath.Join(f.backend.Root(), "empty.txt"),
			filepath.Join(f.backend.Root(), "still-empty.txt")); err != nil {
			t.Fatal(err)
		}
		res, err := f.scanner.ScanSpace(ctx, f.spaceID)
		if err != nil {
			t.Fatal(err)
		}
		if res.Renamed != 0 {
			t.Error("paired a rename on an empty file, where size proves nothing")
		}
	})

	t.Run("a delete and an unrelated create stay separate", func(t *testing.T) {
		f := newFixture(t)
		ctx := context.Background()
		writeAt(t, f.backend.Root(), "gone.txt", "aaaa")
		if _, err := f.scanner.ScanSpace(ctx, f.spaceID); err != nil {
			t.Fatal(err)
		}
		os.Remove(filepath.Join(f.backend.Root(), "gone.txt"))
		// Different length, so a different etag.
		writeAt(t, f.backend.Root(), "fresh.txt", "different length entirely")

		res, err := f.scanner.ScanSpace(ctx, f.spaceID)
		if err != nil {
			t.Fatal(err)
		}
		if res.Renamed != 0 {
			t.Error("paired a delete with an unrelated create")
		}
		if res.Added != 1 || res.Removed != 1 {
			t.Errorf("added %d removed %d, want 1 and 1", res.Added, res.Removed)
		}
	})
}

// Re-indexing after a move must not report a create for a file that only moved.
// files.Service.Move renames the index and then reindexes the destination, so
// this is the path that runs on every interactive move.
func TestReindexingAfterARenameJournalsNothingFurther(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	writeAt(t, f.backend.Root(), "doc.txt", "content")
	if _, err := f.scanner.ScanSpace(ctx, f.spaceID); err != nil {
		t.Fatal(err)
	}

	if err := os.Rename(filepath.Join(f.backend.Root(), "doc.txt"),
		filepath.Join(f.backend.Root(), "moved.txt")); err != nil {
		t.Fatal(err)
	}
	if err := f.scanner.Rename(ctx, f.spaceID, "doc.txt", "moved.txt"); err != nil {
		t.Fatal(err)
	}
	after, _ := f.scanner.Changes(ctx, f.spaceID, FromNow, 0)

	// As files.Service.Move does next.
	fi, err := os.Stat(filepath.Join(f.backend.Root(), "moved.txt"))
	if err != nil {
		t.Fatal(err)
	}
	if err := f.scanner.Upsert(ctx, Entry{
		SpaceID: f.spaceID, Path: "moved.txt", Name: "moved.txt",
		Size: fi.Size(), ModTime: fi.ModTime(), ETag: MakeETag(fi.Size(), fi.ModTime()),
	}); err != nil {
		t.Fatal(err)
	}

	feed, _ := f.scanner.Changes(ctx, f.spaceID, after.Cursor, 0)
	if len(feed.Changes) != 0 {
		t.Errorf("re-indexing a just-renamed file journalled %v", kinds(feed.Changes))
	}

	// And a following scan must also stay quiet.
	if _, err := f.scanner.ScanSpace(ctx, f.spaceID); err != nil {
		t.Fatal(err)
	}
	feed, _ = f.scanner.Changes(ctx, f.spaceID, after.Cursor, 0)
	if len(feed.Changes) != 0 {
		t.Errorf("a scan after a rename journalled %v", kinds(feed.Changes))
	}
}

// Upsert must not mint a new id for a file that already exists, or a client
// would see the same file change identity on every interactive write.
func TestUpsertKeepsAnExistingID(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	writeAt(t, f.backend.Root(), "a.txt", "one")
	if _, err := f.scanner.ScanSpace(ctx, f.spaceID); err != nil {
		t.Fatal(err)
	}
	original, _ := f.scanner.Get(ctx, f.spaceID, "a.txt")
	before, _ := f.scanner.Changes(ctx, f.spaceID, FromNow, 0)

	if err := f.scanner.Upsert(ctx, Entry{
		SpaceID: f.spaceID, Path: "a.txt", Name: "a.txt",
		Size: 12, ModTime: time.Now(), ETag: MakeETag(12, time.Now()),
	}); err != nil {
		t.Fatal(err)
	}

	got, _ := f.scanner.Get(ctx, f.spaceID, "a.txt")
	if got.ID != original.ID {
		t.Errorf("an overwrite changed the id: %q -> %q", original.ID, got.ID)
	}
	feed, _ := f.scanner.Changes(ctx, f.spaceID, before.Cursor, 0)
	if len(feed.Changes) != 1 || feed.Changes[0].Kind != ChangeUpdate {
		t.Fatalf("an overwrite journalled %+v, want a single update", feed.Changes)
	}
	if feed.Changes[0].FileID != original.ID {
		t.Errorf("the change names file %q, want the existing %q",
			feed.Changes[0].FileID, original.ID)
	}
}

func TestUpsertRefreshesFileTypeAndSearchMetadata(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	writeAt(t, f.backend.Root(), "item.txt", "one")
	if _, err := f.scanner.ScanSpace(ctx, f.spaceID); err != nil {
		t.Fatal(err)
	}
	original, err := f.scanner.Get(ctx, f.spaceID, "item.txt")
	if err != nil {
		t.Fatal(err)
	}

	now := time.Now().Add(time.Second)
	if err := f.scanner.Upsert(ctx, Entry{
		SpaceID: f.spaceID, Path: "item.txt", Parent: "", Name: "item.txt",
		IsDir: true, ModTime: now, ETag: MakeETag(0, now),
	}); err != nil {
		t.Fatal(err)
	}
	got, err := f.scanner.Get(ctx, f.spaceID, "item.txt")
	if err != nil {
		t.Fatal(err)
	}
	if got.ID != original.ID || !got.IsDir || got.Ext != "" {
		t.Fatalf("refreshed entry = %+v; want same ID and directory metadata", got)
	}
}

// Every change carries the identity of the file it describes, not just its path.
func TestEveryChangeCarriesAFileID(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	writeAt(t, f.backend.Root(), "x.txt", "content")
	if _, err := f.scanner.ScanSpace(ctx, f.spaceID); err != nil {
		t.Fatal(err)
	}
	os.Remove(filepath.Join(f.backend.Root(), "x.txt"))
	if _, err := f.scanner.ScanSpace(ctx, f.spaceID); err != nil {
		t.Fatal(err)
	}

	feed, err := f.scanner.Changes(ctx, f.spaceID, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(feed.Changes) < 2 {
		t.Fatalf("expected a create and a delete, got %+v", feed.Changes)
	}
	var createID, deleteID string
	for _, c := range feed.Changes {
		if c.FileID == "" {
			t.Errorf("%s of %q carries no file id", c.Kind, c.Path)
		}
		switch c.Kind {
		case ChangeCreate:
			createID = c.FileID
		case ChangeDelete:
			deleteID = c.FileID
		}
	}
	// The delete must name the file that was created, or a client cannot match
	// the two halves of a file's life.
	if createID != "" && deleteID != "" && createID != deleteID {
		t.Errorf("the delete names %q but the create named %q", deleteID, createID)
	}
}

// A cursor ahead of the log means the log it came from is gone -- truncated by
// a migration, or restored from an older backup. Serving it would rewind the
// client to the new tail and skip everything in between, silently.
func TestACursorAheadOfTheLogDemandsResync(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	writeAt(t, f.backend.Root(), "a.txt", "x")
	if _, err := f.scanner.ScanSpace(ctx, f.spaceID); err != nil {
		t.Fatal(err)
	}
	feed, _ := f.scanner.Changes(ctx, f.spaceID, FromNow, 0)

	got, err := f.scanner.Changes(ctx, f.spaceID, feed.Cursor+1000, 0)
	if err != nil {
		t.Fatal(err)
	}
	if !got.ResyncRequired {
		t.Error("a cursor past the end of the log was served as if it were valid")
	}
}
