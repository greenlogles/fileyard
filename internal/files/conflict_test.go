package files

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"testing"
)

func hashOf(body string) string {
	sum := sha256.Sum256([]byte(body))
	return hex.EncodeToString(sum[:])
}

func TestHashIsComputedOnWriteAndServedFromCache(t *testing.T) {
	svc, _, spaceID, _ := newTrashFixture(t)
	ctx := context.Background()
	writeVia(t, svc, spaceID, "a.txt", "hello world")

	got, err := svc.Hash(ctx, spaceID, "a.txt")
	if err != nil {
		t.Fatal(err)
	}
	if want := hashOf("hello world"); got != want {
		t.Fatalf("hash = %q, want %q", got, want)
	}

	// The write should have cached it, so nothing needs reading back.
	cached, err := svc.idx.CachedHash(ctx, spaceID, "a.txt")
	if err != nil {
		t.Fatal(err)
	}
	if cached != got {
		t.Errorf("the write did not cache the hash: %q", cached)
	}
}

// A cached hash that outlives the bytes it was taken from is worse than no
// hash: a client trusts it and skips a transfer it needed.
func TestAStaleHashIsNeverServed(t *testing.T) {
	svc, _, spaceID, _ := newTrashFixture(t)
	ctx := context.Background()
	writeVia(t, svc, spaceID, "a.txt", "first")
	if _, err := svc.Hash(ctx, spaceID, "a.txt"); err != nil {
		t.Fatal(err)
	}

	// Rewrite through the index only, as an out-of-band change discovered by a
	// scan would: the etag moves and the cached hash must stop being valid.
	writeVia(t, svc, spaceID, "a.txt", "second, and longer")

	got, err := svc.Hash(ctx, spaceID, "a.txt")
	if err != nil {
		t.Fatal(err)
	}
	if want := hashOf("second, and longer"); got != want {
		t.Errorf("hash = %q, want %q -- a stale hash survived a rewrite", got, want)
	}
}

// The batch endpoint must not compute. One request naming every path in a
// space would otherwise read the entire space off disk.
func TestBatchHashesReturnOnlyWhatIsCached(t *testing.T) {
	svc, _, spaceID, _ := newTrashFixture(t)
	ctx := context.Background()
	writeVia(t, svc, spaceID, "cached.txt", "body")

	// Indexed but never hashed, as a file found by a scan would be.
	writeVia(t, svc, spaceID, "cold.txt", "body two")
	if err := svc.idx.ClearHash(ctx, spaceID, "cold.txt"); err != nil {
		t.Fatal(err)
	}

	got, err := svc.Hashes(ctx, spaceID, []string{"cached.txt", "cold.txt", "missing.txt"})
	if err != nil {
		t.Fatal(err)
	}
	if got["cached.txt"] != hashOf("body") {
		t.Errorf("cached.txt = %q", got["cached.txt"])
	}
	if _, ok := got["cold.txt"]; ok {
		t.Error("the batch computed a hash it did not have; it must be cache-only")
	}
	if _, ok := got["missing.txt"]; ok {
		t.Error("a path that does not exist was given a hash")
	}

	// Asking for it directly does compute it.
	sum, err := svc.Hash(ctx, spaceID, "cold.txt")
	if err != nil {
		t.Fatal(err)
	}
	if sum != hashOf("body two") {
		t.Errorf("computed hash = %q", sum)
	}
}

func TestWriteWithAMatchingETagSucceeds(t *testing.T) {
	svc, _, spaceID, _ := newTrashFixture(t)
	ctx := context.Background()
	writeVia(t, svc, spaceID, "doc.txt", "original")

	e, err := svc.Stat(ctx, spaceID, "doc.txt")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Write(ctx, spaceID, "doc.txt", strings.NewReader("edited"), e.ETag); err != nil {
		t.Fatalf("a write based on the current etag was refused: %v", err)
	}
	if got := readVia(t, svc, spaceID, "doc.txt"); got != "edited" {
		t.Errorf("content = %q", got)
	}
}

func TestWriteNewNeverReplacesAnExistingFile(t *testing.T) {
	svc, _, spaceID, _ := newTrashFixture(t)
	ctx := context.Background()
	writeVia(t, svc, spaceID, "doc.txt", "original")

	if _, err := svc.WriteNew(ctx, spaceID, "doc.txt", strings.NewReader("replacement")); !errors.Is(err, ErrExists) {
		t.Fatalf("WriteNew error = %v, want ErrExists", err)
	}
	if got := readVia(t, svc, spaceID, "doc.txt"); got != "original" {
		t.Fatalf("WriteNew replaced existing content with %q", got)
	}
}

func TestConditionalMoveAndCopyRefuseStaleOrOccupiedTargets(t *testing.T) {
	for _, operation := range []struct {
		name string
		run  func(*Service, context.Context, string, string, string, string) (*Entry, error)
	}{
		{name: "move", run: (*Service).MoveIfMatch},
		{name: "copy", run: (*Service).CopyIfMatch},
	} {
		t.Run(operation.name, func(t *testing.T) {
			svc, _, spaceID, _ := newTrashFixture(t)
			ctx := context.Background()
			writeVia(t, svc, spaceID, "source.txt", "first")
			stale, err := svc.Stat(ctx, spaceID, "source.txt")
			if err != nil {
				t.Fatal(err)
			}
			writeVia(t, svc, spaceID, "source.txt", "changed")
			if _, err := operation.run(svc, ctx, spaceID, "source.txt", "target.txt", stale.ETag); !errors.Is(err, ErrConflict) {
				t.Fatalf("stale ETag error = %v, want ErrConflict", err)
			}

			current, err := svc.Stat(ctx, spaceID, "source.txt")
			if err != nil {
				t.Fatal(err)
			}
			writeVia(t, svc, spaceID, "target.txt", "keep me")
			if _, err := operation.run(svc, ctx, spaceID, "source.txt", "target.txt", current.ETag); !errors.Is(err, ErrExists) {
				t.Fatalf("occupied target error = %v, want ErrExists", err)
			}
			if got := readVia(t, svc, spaceID, "source.txt"); got != "changed" {
				t.Fatalf("refused operation changed source to %q", got)
			}
			if got := readVia(t, svc, spaceID, "target.txt"); got != "keep me" {
				t.Fatalf("refused operation replaced target with %q", got)
			}
		})
	}
}

// The refusal has to carry enough for the client to decide in one round trip.
func TestAConflictReportsTheServersCurrentState(t *testing.T) {
	svc, _, spaceID, _ := newTrashFixture(t)
	ctx := context.Background()
	writeVia(t, svc, spaceID, "doc.txt", "original")
	stale, err := svc.Stat(ctx, spaceID, "doc.txt")
	if err != nil {
		t.Fatal(err)
	}

	// Someone else writes.
	writeVia(t, svc, spaceID, "doc.txt", "someone else's edit")

	_, err = svc.Write(ctx, spaceID, "doc.txt", strings.NewReader("mine"), stale.ETag)
	if err == nil {
		t.Fatal("a write based on a stale etag was accepted")
	}
	if !errors.Is(err, ErrConflict) {
		t.Fatalf("error = %v, want ErrConflict", err)
	}

	var c *Conflict
	if !errors.As(err, &c) {
		t.Fatalf("the conflict carries no detail: %v", err)
	}
	if c.Current == nil {
		t.Fatal("the conflict does not say what the server has")
	}
	if c.Current.ETag == stale.ETag {
		t.Error("the reported etag is the stale one")
	}
	if c.Hash != hashOf("someone else's edit") {
		t.Errorf("conflict hash = %q, want the server version's hash", c.Hash)
	}
	// The file the client tried to overwrite is untouched.
	if got := readVia(t, svc, spaceID, "doc.txt"); got != "someone else's edit" {
		t.Errorf("the refused write still landed: %q", got)
	}
}

// A file deleted underneath a client is a conflict, not a free create.
// Recreating it would undo someone's delete and tell nobody.
func TestWritingToADeletedFileIsAConflict(t *testing.T) {
	svc, trash, spaceID, userID := newTrashFixture(t)
	ctx := context.Background()
	writeVia(t, svc, spaceID, "doc.txt", "original")
	stale, _ := svc.Stat(ctx, spaceID, "doc.txt")

	if _, err := trash.Delete(ctx, spaceID, "doc.txt", userID); err != nil {
		t.Fatal(err)
	}

	_, err := svc.Write(ctx, spaceID, "doc.txt", strings.NewReader("mine"), stale.ETag)
	if err == nil {
		t.Fatal("a write based on a deleted file's etag was accepted")
	}
	var c *Conflict
	if !errors.As(err, &c) {
		t.Fatalf("error = %v, want a Conflict", err)
	}
	if c.Current != nil {
		t.Error("the conflict claims the server still has the file")
	}
	if _, err := svc.Stat(ctx, spaceID, "doc.txt"); err == nil {
		t.Error("the refused write recreated the deleted file")
	}
}

func TestDeletingAChangedFileIsAConflict(t *testing.T) {
	svc, trash, spaceID, userID := newTrashFixture(t)
	ctx := context.Background()
	writeVia(t, svc, spaceID, "doc.txt", "original")
	stale, err := svc.Stat(ctx, spaceID, "doc.txt")
	if err != nil {
		t.Fatal(err)
	}
	writeVia(t, svc, spaceID, "doc.txt", "new server contents")

	_, err = trash.DeleteIfMatch(ctx, spaceID, "doc.txt", userID, stale.ETag)
	if err == nil {
		t.Fatal("a delete based on a stale etag was accepted")
	}
	var conflict *Conflict
	if !errors.As(err, &conflict) || conflict.Current == nil {
		t.Fatalf("error = %v, want conflict with current state", err)
	}
	if got := readVia(t, svc, spaceID, "doc.txt"); got != "new server contents" {
		t.Fatalf("refused delete changed the file: %q", got)
	}
}

func TestDeletingAnAlreadyDeletedFileWithAValidatorIsAConflict(t *testing.T) {
	svc, trash, spaceID, userID := newTrashFixture(t)
	ctx := context.Background()
	writeVia(t, svc, spaceID, "doc.txt", "original")
	stale, _ := svc.Stat(ctx, spaceID, "doc.txt")
	if _, err := trash.Delete(ctx, spaceID, "doc.txt", userID); err != nil {
		t.Fatal(err)
	}

	_, err := trash.DeleteIfMatch(ctx, spaceID, "doc.txt", userID, stale.ETag)
	var conflict *Conflict
	if !errors.As(err, &conflict) || conflict.Current != nil {
		t.Fatalf("error = %v, want deleted-state conflict", err)
	}
}

// Fork is the resolution step: keep both, never overwrite.
func TestForkKeepsBothCopies(t *testing.T) {
	svc, _, spaceID, _ := newTrashFixture(t)
	ctx := context.Background()
	writeVia(t, svc, spaceID, "notes.txt", "the server's version")

	forked, err := svc.Fork(ctx, spaceID, "notes.txt", strings.NewReader("my version"), "laptop")
	if err != nil {
		t.Fatalf("fork: %v", err)
	}
	if forked.Path == "notes.txt" {
		t.Fatal("the fork overwrote the original")
	}
	if got := readVia(t, svc, spaceID, "notes.txt"); got != "the server's version" {
		t.Errorf("the original changed: %q", got)
	}
	if got := readVia(t, svc, spaceID, forked.Path); got != "my version" {
		t.Errorf("the forked copy = %q", got)
	}

	// The name has to tell a user what happened, since they meet it in a folder
	// listing with no other explanation.
	if !strings.Contains(forked.Path, "conflicted copy") {
		t.Errorf("the forked name does not explain itself: %q", forked.Path)
	}
	if !strings.Contains(forked.Path, "laptop") {
		t.Errorf("the forked name does not say which device wrote it: %q", forked.Path)
	}
	if !strings.HasSuffix(forked.Path, ".txt") {
		t.Errorf("the fork lost the extension: %q", forked.Path)
	}
}

// Two forks of the same file on the same day must not collide, or the second
// destroys the first -- exactly the loss the mechanism exists to prevent.
func TestRepeatedForksDoNotOverwriteEachOther(t *testing.T) {
	svc, _, spaceID, _ := newTrashFixture(t)
	ctx := context.Background()
	writeVia(t, svc, spaceID, "notes.txt", "server")

	first, err := svc.Fork(ctx, spaceID, "notes.txt", strings.NewReader("first fork"), "laptop")
	if err != nil {
		t.Fatal(err)
	}
	second, err := svc.Fork(ctx, spaceID, "notes.txt", strings.NewReader("second fork"), "laptop")
	if err != nil {
		t.Fatal(err)
	}
	if first.Path == second.Path {
		t.Fatalf("both forks landed on %q", first.Path)
	}
	if got := readVia(t, svc, spaceID, first.Path); got != "first fork" {
		t.Errorf("the first fork was overwritten: %q", got)
	}
}

// A device name arrives from a client and ends up in a filename.
func TestForkSanitizesTheDeviceName(t *testing.T) {
	svc, _, spaceID, _ := newTrashFixture(t)
	ctx := context.Background()
	writeVia(t, svc, spaceID, "notes.txt", "server")

	forked, err := svc.Fork(ctx, spaceID, "notes.txt",
		strings.NewReader("mine"), "../../etc/passwd")
	if err != nil {
		t.Fatalf("fork with an awkward device name: %v", err)
	}
	if strings.Contains(forked.Path, "..") || strings.Contains(forked.Path, "/etc/") {
		t.Errorf("a device name escaped into the path: %q", forked.Path)
	}
	// It still landed beside the original, not somewhere else in the tree.
	if strings.Contains(strings.TrimPrefix(forked.Path, "notes"), "/") {
		t.Errorf("the fork left the original's folder: %q", forked.Path)
	}
}

func TestConflictSuffixWithoutADeviceName(t *testing.T) {
	svc, _, spaceID, _ := newTrashFixture(t)
	ctx := context.Background()
	writeVia(t, svc, spaceID, "notes.txt", "server")

	forked, err := svc.Fork(ctx, spaceID, "notes.txt", strings.NewReader("mine"), "")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(forked.Path, "conflicted copy") {
		t.Errorf("path = %q", forked.Path)
	}
	if strings.Contains(forked.Path, "from  ") {
		t.Errorf("an empty device name left a gap in the name: %q", forked.Path)
	}
}

// Same-size rewrites in quick succession are the case the etag (size plus
// millisecond mtime) cannot tell apart on its own: a filesystem stamps mtime
// from a coarse clock. Each version must still get its own etag, or a client
// holding the previous one passes If-Match and overwrites the newer content.
func TestSameSizeRewritesRefuseTheStaleETag(t *testing.T) {
	svc, trash, spaceID, userID := newTrashFixture(t)
	ctx := context.Background()
	writeVia(t, svc, spaceID, "doc.txt", "v00")
	for i := 1; i <= 50; i++ {
		stale, err := svc.Stat(ctx, spaceID, "doc.txt")
		if err != nil {
			t.Fatal(err)
		}
		body := fmt.Sprintf("v%02d", i)
		if _, err := svc.Write(ctx, spaceID, "doc.txt", strings.NewReader(body), stale.ETag); err != nil {
			t.Fatalf("rewrite %d with the current etag: %v", i, err)
		}

		var conflict *Conflict
		if _, err := svc.Write(ctx, spaceID, "doc.txt", strings.NewReader("old"), stale.ETag); !errors.As(err, &conflict) {
			t.Fatalf("rewrite %d: a write with the replaced etag = %v, want a conflict", i, err)
		}
		if _, err := trash.DeleteIfMatch(ctx, spaceID, "doc.txt", userID, stale.ETag); !errors.As(err, &conflict) {
			t.Fatalf("rewrite %d: a delete with the replaced etag = %v, want a conflict", i, err)
		}
		if got := readVia(t, svc, spaceID, "doc.txt"); got != body {
			t.Fatalf("rewrite %d: content = %q, want %q", i, got, body)
		}
	}
}
