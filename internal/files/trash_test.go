package files

import (
	"context"
	"io"
	"log/slog"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/greenlogles/fileyard/internal/auth"
	"github.com/greenlogles/fileyard/internal/dbtest"
	"github.com/greenlogles/fileyard/internal/index"
	"github.com/greenlogles/fileyard/internal/space"
)

// The trash moves the user's data rather than copying it, so these cover the
// paths where a mistake loses a file outright: the round trip, restoring when
// the original name has been taken since, folders, and purge.
func newTrashFixture(t *testing.T) (*Service, *TrashService, string, string) {
	t.Helper()
	ctx := context.Background()
	d := dbtest.Open(t)

	as := auth.NewService(d)
	u, err := as.CreateUser(ctx, "t@example.com", "password123", "T", false)
	if err != nil {
		t.Fatal(err)
	}
	spaces := space.NewService(d, filepath.Join(t.TempDir(), "spaces"))
	sp, err := spaces.Create(ctx, "S", u.ID, true)
	if err != nil {
		t.Fatal(err)
	}
	idx := index.NewScanner(d, spaces, slog.New(slog.NewTextHandler(io.Discard, nil)))
	svc := NewService(spaces, idx, 0)
	return svc, NewTrashService(svc, d, time.Hour), sp.ID, u.ID
}

func writeVia(t *testing.T, s *Service, spaceID, p, body string) {
	t.Helper()
	if _, err := s.Write(context.Background(), spaceID, p, strings.NewReader(body), ""); err != nil {
		t.Fatalf("write %q: %v", p, err)
	}
}

func readVia(t *testing.T, s *Service, spaceID, p string) string {
	t.Helper()
	rc, _, err := s.Open(context.Background(), spaceID, p, 0, -1)
	if err != nil {
		t.Fatalf("open %q: %v", p, err)
	}
	defer rc.Close()
	b, _ := io.ReadAll(rc)
	return string(b)
}

func TestTrashDeleteAndRestore(t *testing.T) {
	svc, trash, spaceID, userID := newTrashFixture(t)
	ctx := context.Background()
	writeVia(t, svc, spaceID, "notes.txt", "important")

	item, err := trash.Delete(ctx, spaceID, "notes.txt", userID)
	if err != nil {
		t.Fatalf("delete: %v", err)
	}
	if item.Name != "notes.txt" || item.OrigPath != "notes.txt" {
		t.Errorf("trash item = %+v", item)
	}

	// Gone from the visible tree, but still listed as trash.
	if _, err := svc.Stat(ctx, spaceID, "notes.txt"); err == nil {
		t.Error("the file is still present after being deleted")
	}
	items, err := trash.List(ctx, spaceID)
	if err != nil {
		t.Fatal(err)
	}
	if len(items) != 1 {
		t.Fatalf("trash listing = %d items, want 1", len(items))
	}

	if _, err := trash.Restore(ctx, spaceID, item.ID); err != nil {
		t.Fatalf("restore: %v", err)
	}
	if got := readVia(t, svc, spaceID, "notes.txt"); got != "important" {
		t.Errorf("restored content = %q, want important", got)
	}
	if left, _ := trash.List(ctx, spaceID); len(left) != 0 {
		t.Errorf("%d items left in the trash after restoring", len(left))
	}
}

// Restoring must never overwrite: the file at that path now is one the user
// created deliberately, and replacing it would destroy data to recover data.
func TestTrashRestoreBesideAnExistingFile(t *testing.T) {
	svc, trash, spaceID, userID := newTrashFixture(t)
	ctx := context.Background()
	writeVia(t, svc, spaceID, "doc.txt", "old")

	item, err := trash.Delete(ctx, spaceID, "doc.txt", userID)
	if err != nil {
		t.Fatal(err)
	}
	writeVia(t, svc, spaceID, "doc.txt", "new")

	restored, err := trash.Restore(ctx, spaceID, item.ID)
	if err != nil {
		t.Fatalf("restore: %v", err)
	}
	if restored.Path == "doc.txt" {
		t.Fatal("the restore overwrote the newer file")
	}
	if got := readVia(t, svc, spaceID, "doc.txt"); got != "new" {
		t.Errorf("existing file = %q, want new", got)
	}
	if got := readVia(t, svc, spaceID, restored.Path); got != "old" {
		t.Errorf("restored copy at %s = %q, want old", restored.Path, got)
	}
}

func TestTrashHandlesFolders(t *testing.T) {
	svc, trash, spaceID, userID := newTrashFixture(t)
	ctx := context.Background()
	writeVia(t, svc, spaceID, "project/a.txt", "1")
	writeVia(t, svc, spaceID, "project/sub/b.txt", "2")

	item, err := trash.Delete(ctx, spaceID, "project", userID)
	if err != nil {
		t.Fatalf("delete folder: %v", err)
	}
	if !item.IsDir {
		t.Error("a trashed folder is not marked as one")
	}
	if _, err := svc.Stat(ctx, spaceID, "project/a.txt"); err == nil {
		t.Error("folder contents survived the delete")
	}

	if _, err := trash.Restore(ctx, spaceID, item.ID); err != nil {
		t.Fatalf("restore folder: %v", err)
	}
	if got := readVia(t, svc, spaceID, "project/a.txt"); got != "1" {
		t.Errorf("project/a.txt = %q", got)
	}
	if got := readVia(t, svc, spaceID, "project/sub/b.txt"); got != "2" {
		t.Errorf("nested file did not come back: %q", got)
	}
}

func TestTrashPurgeRemovesContentsAndRow(t *testing.T) {
	svc, trash, spaceID, userID := newTrashFixture(t)
	ctx := context.Background()
	writeVia(t, svc, spaceID, "gone.txt", "bytes")

	item, err := trash.Delete(ctx, spaceID, "gone.txt", userID)
	if err != nil {
		t.Fatal(err)
	}
	if err := trash.Purge(ctx, spaceID, item.ID); err != nil {
		t.Fatalf("purge: %v", err)
	}
	if left, _ := trash.List(ctx, spaceID); len(left) != 0 {
		t.Errorf("%d items survived the purge", len(left))
	}
	// And it is genuinely unrecoverable now.
	if _, err := trash.Restore(ctx, spaceID, item.ID); err == nil {
		t.Error("a purged item was restored")
	}
}

// The trash lives in the sidecar, which must stay invisible: a deleted file
// reappearing inside a listing under .yf would be both confusing and a leak.
func TestTrashedFilesAreNotVisibleInListings(t *testing.T) {
	svc, trash, spaceID, userID := newTrashFixture(t)
	ctx := context.Background()
	writeVia(t, svc, spaceID, "secret.txt", "x")
	if _, err := trash.Delete(ctx, spaceID, "secret.txt", userID); err != nil {
		t.Fatal(err)
	}

	entries, err := svc.List(ctx, spaceID, "")
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if e.Name == ".yf" || strings.Contains(e.Path, ".yf") {
			t.Errorf("the sidecar is visible in a listing: %+v", e)
		}
		if e.Name == "secret.txt" {
			t.Error("the deleted file is still listed")
		}
	}
	if len(entries) != 0 {
		t.Errorf("listing = %+v, want empty", entries)
	}
}

func TestTrashEmptyRemovesEverything(t *testing.T) {
	svc, trash, spaceID, userID := newTrashFixture(t)
	ctx := context.Background()
	for _, name := range []string{"a.txt", "b.txt", "c.txt"} {
		writeVia(t, svc, spaceID, name, "x")
		if _, err := trash.Delete(ctx, spaceID, name, userID); err != nil {
			t.Fatal(err)
		}
	}
	if items, _ := trash.List(ctx, spaceID); len(items) != 3 {
		t.Fatalf("expected 3 trashed items, got %d", len(items))
	}
	if err := trash.Empty(ctx, spaceID); err != nil {
		t.Fatalf("empty: %v", err)
	}
	if items, _ := trash.List(ctx, spaceID); len(items) != 0 {
		t.Errorf("%d items left after emptying", len(items))
	}
}

// A file written through the application, then found again by a scan, must not
// register as changed. The two paths compute the etag independently, and when
// they disagreed -- one base 16, one base 36 -- every scan reported every such
// file as modified. A sync client answers that by re-downloading the space.
func TestScanDoesNotReportInteractiveWritesAsChanged(t *testing.T) {
	svc, _, spaceID, _ := newTrashFixture(t)
	ctx := context.Background()
	writeVia(t, svc, spaceID, "written.txt", "hello")

	before, err := svc.idx.Changes(ctx, spaceID, index.FromNow, 0)
	if err != nil {
		t.Fatal(err)
	}

	if _, err := svc.idx.ScanSpace(ctx, spaceID); err != nil {
		t.Fatal(err)
	}

	feed, err := svc.idx.Changes(ctx, spaceID, before.Cursor, 0)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range feed.Changes {
		if c.Path == "written.txt" {
			t.Fatalf("a scan reported %q as %s though nothing changed; the write path "+
				"and the scanner disagree on the etag", c.Path, c.Kind)
		}
	}
}

// A move through the API must reach a sync client as a rename, not as a delete
// plus a create. This covers the wiring rather than the index logic: Move used
// to drop the index rows and rebuild them, which issued new identities and told
// every client to download the file again.
func TestMoveJournalsARenameRatherThanADeleteAndCreate(t *testing.T) {
	svc, _, spaceID, _ := newTrashFixture(t)
	ctx := context.Background()
	writeVia(t, svc, spaceID, "reports/q1.txt", "figures")

	before, err := svc.idx.Changes(ctx, spaceID, index.FromNow, 0)
	if err != nil {
		t.Fatal(err)
	}
	original, err := svc.idx.Get(ctx, spaceID, "reports/q1.txt")
	if err != nil {
		t.Fatal(err)
	}

	if _, err := svc.Move(ctx, spaceID, "reports/q1.txt", "archive/q1.txt"); err != nil {
		t.Fatalf("move: %v", err)
	}

	feed, err := svc.idx.Changes(ctx, spaceID, before.Cursor, 0)
	if err != nil {
		t.Fatal(err)
	}
	var renamed *index.Change
	for i := range feed.Changes {
		if feed.Changes[i].Path == "archive/q1.txt" {
			renamed = &feed.Changes[i]
		}
		if feed.Changes[i].Kind == index.ChangeDelete {
			t.Errorf("a move journalled a delete of %q", feed.Changes[i].Path)
		}
	}
	if renamed == nil {
		t.Fatalf("no change journalled for the destination: %+v", feed.Changes)
	}
	if renamed.Kind != index.ChangeRename || renamed.OldPath != "reports/q1.txt" {
		t.Errorf("journalled %q from %q, want a rename from reports/q1.txt",
			renamed.Kind, renamed.OldPath)
	}
	if renamed.FileID != original.ID {
		t.Errorf("the move issued a new identity %q, was %q", renamed.FileID, original.ID)
	}

	// And the file really is readable at the new path.
	if got := readVia(t, svc, spaceID, "archive/q1.txt"); got != "figures" {
		t.Errorf("moved file = %q, want figures", got)
	}
}
