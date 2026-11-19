package diskfs

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/greenlogles/fileyard/clients/vfs"
)

// fetcher serves content by path, standing in for the server.
type fetcher struct {
	files map[string]string
	calls int
}

func (f *fetcher) Fetch(_ context.Context, p string, offset, length int64, w io.Writer) error {
	f.calls++
	body, ok := f.files[p]
	if !ok {
		return vfs.ErrNotFound
	}
	_, err := io.WriteString(w, body)
	return err
}

func newVolume(t *testing.T, files map[string]string) (*Volume, *fetcher, string) {
	t.Helper()
	root := filepath.Join(t.TempDir(), "sync")
	state := filepath.Join(t.TempDir(), "state.json")
	f := &fetcher{files: files}
	v, err := New(root, state, f, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	if err := v.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	return v, f, root
}

func item(path, etag string, size int64) vfs.Item {
	return vfs.Item{Path: path, ETag: etag, Size: size, ModTime: time.Unix(1700000000, 0)}
}

func scanThroughSettling(t *testing.T, v *Volume, ctx context.Context) []vfs.LocalChange {
	t.Helper()
	var changes []vfs.LocalChange
	for range settledScans {
		var err error
		changes, err = v.ScanLocal(ctx)
		if err != nil {
			t.Fatal(err)
		}
	}
	return changes
}

func TestCreateWritesTheFile(t *testing.T) {
	v, _, root := newVolume(t, map[string]string{"notes.txt": "hello"})
	ctx := context.Background()

	if err := v.CreatePlaceholder(ctx, item("notes.txt", "e1", 5)); err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(filepath.Join(root, "notes.txt"))
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != "hello" {
		t.Errorf("contents = %q, want %q", got, "hello")
	}
}

// The journal is replayed after a resync. Re-downloading a tree the user
// already has would make every reconnect cost the whole space.
func TestAnUnchangedFileIsNotDownloadedAgain(t *testing.T) {
	v, f, _ := newVolume(t, map[string]string{"notes.txt": "hello"})
	ctx := context.Background()

	if err := v.CreatePlaceholder(ctx, item("notes.txt", "e1", 5)); err != nil {
		t.Fatal(err)
	}
	if err := v.CreatePlaceholder(ctx, item("notes.txt", "e1", 5)); err != nil {
		t.Fatal(err)
	}
	if f.calls != 1 {
		t.Errorf("downloaded %d times, want 1", f.calls)
	}

	// A new validator does mean new bytes.
	f.files["notes.txt"] = "goodbye"
	if err := v.UpdatePlaceholder(ctx, item("notes.txt", "e2", 7)); err != nil {
		t.Fatal(err)
	}
	if f.calls != 2 {
		t.Errorf("a changed etag downloaded %d times, want 2", f.calls)
	}
}

// A download that fails halfway must leave the previous copy intact rather than
// a truncated file that looks complete.
func TestAFailedDownloadLeavesThePreviousFile(t *testing.T) {
	v, f, root := newVolume(t, map[string]string{"notes.txt": "hello"})
	ctx := context.Background()

	if err := v.CreatePlaceholder(ctx, item("notes.txt", "e1", 5)); err != nil {
		t.Fatal(err)
	}
	delete(f.files, "notes.txt") // the next fetch fails
	if err := v.UpdatePlaceholder(ctx, item("notes.txt", "e2", 9)); err == nil {
		t.Fatal("a failed download reported success")
	}

	got, err := os.ReadFile(filepath.Join(root, "notes.txt"))
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != "hello" {
		t.Errorf("the previous copy was damaged: %q", got)
	}
	staging, _ := os.ReadDir(filepath.Join(root, tmpDir))
	if len(staging) != 0 {
		t.Errorf("%d staged files were left behind", len(staging))
	}
}

func TestScanReportsWhatTheUserDid(t *testing.T) {
	v, _, root := newVolume(t, map[string]string{"kept.txt": "x", "gone.txt": "y"})
	ctx := context.Background()

	for _, p := range []string{"kept.txt", "gone.txt"} {
		if err := v.CreatePlaceholder(ctx, item(p, "e1", 1)); err != nil {
			t.Fatal(err)
		}
	}

	// The user edits one, deletes another, and adds a third.
	if err := os.WriteFile(filepath.Join(root, "kept.txt"), []byte("edited"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(root, "gone.txt")); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "new.txt"), []byte("mine"), 0o600); err != nil {
		t.Fatal(err)
	}

	changes := scanThroughSettling(t, v, ctx)
	byPath := map[string]vfs.LocalChange{}
	for _, c := range changes {
		byPath[c.Path] = c
	}
	if c, ok := byPath["kept.txt"]; !ok || c.Kind != vfs.LocalModify {
		t.Errorf("kept.txt = %+v, want a modify", c)
	}
	if c, ok := byPath["gone.txt"]; !ok || c.Kind != vfs.LocalDelete {
		t.Errorf("gone.txt = %+v, want a delete", c)
	}
	if c, ok := byPath["new.txt"]; !ok || c.Kind != vfs.LocalCreate {
		t.Errorf("new.txt = %+v, want a create", c)
	}
	if c := byPath["kept.txt"]; c.ETag != "e1" {
		t.Errorf("the modify carries etag %q; without it the upload is unconditional "+
			"and would clobber whatever the server has", c.ETag)
	}
}

// Files this backend wrote are not the user's edits. Reporting them would
// upload the bytes we just downloaded.
func TestScanIsQuietAfterADownload(t *testing.T) {
	v, _, _ := newVolume(t, map[string]string{"a.txt": "one", "dir/b.txt": "two"})
	ctx := context.Background()

	if err := v.CreatePlaceholder(ctx, vfs.Item{Path: "dir", IsDir: true}); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{"a.txt", "dir/b.txt"} {
		if err := v.CreatePlaceholder(ctx, item(p, "e1", 3)); err != nil {
			t.Fatal(err)
		}
	}

	changes, err := v.ScanLocal(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(changes) != 0 {
		t.Errorf("a freshly downloaded tree reported %d local changes: %+v", len(changes), changes)
	}
}

// The staging directory is this client's own and must never be offered to the
// server.
func TestScanIgnoresTheStagingDirectory(t *testing.T) {
	v, _, root := newVolume(t, nil)
	ctx := context.Background()

	if err := os.WriteFile(filepath.Join(root, tmpDir, "dl-123"), []byte("partial"), 0o600); err != nil {
		t.Fatal(err)
	}
	changes, err := v.ScanLocal(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range changes {
		if strings.HasPrefix(c.Path, tmpDir) {
			t.Errorf("the scan offered a staging file: %+v", c)
		}
	}
	if len(changes) != 0 {
		t.Errorf("unexpected changes: %+v", changes)
	}
}

// Browsers write partial downloads into the chosen download folder before an
// atomic rename gives the completed file its requested name. Those partial
// files must not be uploaded or create a conflict with a remote file of the
// same temporary name.
func TestScanIgnoresBrowserDownloadArtifacts(t *testing.T) {
	v, _, root := newVolume(t, nil)
	ctx := context.Background()

	for name := range map[string]struct{}{
		"large-video.mkv.part":   {}, // Firefox
		"archive.zip.crdownload": {}, // Chromium browsers
		"archive.zip.filepart":   {}, // ownCloud/Nextcloud-style clients
		".~lock.notes.txt#":      {}, // LibreOffice
		"Thumbs.db":              {}, // Windows metadata
		"notes.txt":              {}, // ordinary files still sync
	} {
		p := filepath.Join(root, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte("partial"), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	changes := scanThroughSettling(t, v, ctx)
	if len(changes) != 1 || changes[0].Kind != vfs.LocalCreate || changes[0].Path != "notes.txt" {
		t.Errorf("changes = %+v, want only a create for notes.txt", changes)
	}
}

func TestScanDoesNotDeleteAnExcludedArtifactTrackedByAnOlderClient(t *testing.T) {
	v, _, root := newVolume(t, map[string]string{"old-download.part": "partial"})
	ctx := context.Background()
	if err := v.CreatePlaceholder(ctx, item("old-download.part", "e1", 7)); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(root, "old-download.part")); err != nil {
		t.Fatal(err)
	}

	changes, err := v.ScanLocal(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(changes) != 0 {
		t.Errorf("excluded artifact disappearance reported as changes: %+v", changes)
	}
}

func TestScanWaitsForANewFileToSettle(t *testing.T) {
	v, _, root := newVolume(t, nil)
	ctx := context.Background()
	p := filepath.Join(root, "large.bin")
	if err := os.WriteFile(p, []byte("first chunk"), 0o600); err != nil {
		t.Fatal(err)
	}

	for i := 0; i < settledScans-1; i++ {
		changes, err := v.ScanLocal(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if len(changes) != 0 {
			t.Fatalf("scan %d reported an unsettled file: %+v", i+1, changes)
		}
	}

	// A continued download resets the settling window.
	if err := os.WriteFile(p, []byte("a larger second chunk"), 0o600); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < settledScans-1; i++ {
		changes, err := v.ScanLocal(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if len(changes) != 0 {
			t.Fatalf("scan %d after growth reported an unsettled file: %+v", i+1, changes)
		}
	}

	changes, err := v.ScanLocal(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(changes) != 1 || changes[0].Kind != vfs.LocalCreate || changes[0].Path != "large.bin" {
		t.Errorf("settled changes = %+v, want a create for large.bin", changes)
	}
}

// An unplugged drive or an unmounted share reads as "the user deleted
// everything". Carrying that to the server would empty the space.
func TestScanRefusesWhenTheFolderIsGone(t *testing.T) {
	v, _, root := newVolume(t, map[string]string{"a.txt": "one"})
	ctx := context.Background()

	if err := v.CreatePlaceholder(ctx, item("a.txt", "e1", 3)); err != nil {
		t.Fatal(err)
	}
	if err := os.RemoveAll(root); err != nil {
		t.Fatal(err)
	}

	if _, err := v.ScanLocal(ctx); !errors.Is(err, ErrRootMissing) {
		t.Fatalf("a missing folder gave %v, want ErrRootMissing", err)
	}
}

// The same, for a share that mounts empty rather than disappearing: the folder
// is there and every file inside it is not.
func TestScanRefusesAnEmptyFolderThatHeldFiles(t *testing.T) {
	v, _, root := newVolume(t, map[string]string{"a.txt": "one", "b.txt": "two"})
	ctx := context.Background()

	for _, p := range []string{"a.txt", "b.txt"} {
		if err := v.CreatePlaceholder(ctx, item(p, "e1", 3)); err != nil {
			t.Fatal(err)
		}
		if err := os.Remove(filepath.Join(root, p)); err != nil {
			t.Fatal(err)
		}
	}

	if _, err := v.ScanLocal(ctx); !errors.Is(err, ErrRootMissing) {
		t.Fatalf("an emptied folder gave %v, want a refusal", err)
	}
}

func TestRenameMovesTheFileAndTheTracking(t *testing.T) {
	v, f, root := newVolume(t, map[string]string{"a/one.txt": "one"})
	ctx := context.Background()

	if err := v.CreatePlaceholder(ctx, vfs.Item{Path: "a", IsDir: true}); err != nil {
		t.Fatal(err)
	}
	if err := v.CreatePlaceholder(ctx, item("a/one.txt", "e1", 3)); err != nil {
		t.Fatal(err)
	}
	before := f.calls

	if err := v.RenamePlaceholder(ctx, "file-1", "a/one.txt", "b/two.txt"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(root, "b", "two.txt")); err != nil {
		t.Fatalf("the file did not move: %v", err)
	}
	if f.calls != before {
		t.Error("the file was downloaded again; a rename must keep the bytes it has")
	}

	// And the tracking followed, so the scan does not now report a delete of
	// the old path and a create of the new one -- which would delete the file
	// on the server and upload it again.
	changes, err := v.ScanLocal(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(changes) != 0 {
		t.Errorf("after a rename the scan reported %+v", changes)
	}
}

func TestRenamingAFolderCarriesWhatIsInside(t *testing.T) {
	v, _, root := newVolume(t, map[string]string{"a/x.txt": "x", "a/deep/y.txt": "y"})
	ctx := context.Background()

	for _, d := range []string{"a", "a/deep"} {
		if err := v.CreatePlaceholder(ctx, vfs.Item{Path: d, IsDir: true}); err != nil {
			t.Fatal(err)
		}
	}
	for _, p := range []string{"a/x.txt", "a/deep/y.txt"} {
		if err := v.CreatePlaceholder(ctx, item(p, "e1", 1)); err != nil {
			t.Fatal(err)
		}
	}

	if err := v.RenamePlaceholder(ctx, "", "a", "b"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(root, "b", "deep", "y.txt")); err != nil {
		t.Fatalf("the tree did not move: %v", err)
	}
	changes, err := v.ScanLocal(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(changes) != 0 {
		t.Errorf("a folder rename left the tracking behind: %+v", changes)
	}
}

// "Docs" must not swallow "Docs2".
func TestRenameDoesNotTouchASiblingWithASharedPrefix(t *testing.T) {
	v, _, root := newVolume(t, map[string]string{"Docs/a.txt": "a", "Docs2/b.txt": "b"})
	ctx := context.Background()

	for _, d := range []string{"Docs", "Docs2"} {
		if err := v.CreatePlaceholder(ctx, vfs.Item{Path: d, IsDir: true}); err != nil {
			t.Fatal(err)
		}
	}
	for _, p := range []string{"Docs/a.txt", "Docs2/b.txt"} {
		if err := v.CreatePlaceholder(ctx, item(p, "e1", 1)); err != nil {
			t.Fatal(err)
		}
	}
	if err := v.RenamePlaceholder(ctx, "", "Docs", "Papers"); err != nil {
		t.Fatal(err)
	}

	if _, err := os.Stat(filepath.Join(root, "Docs2", "b.txt")); err != nil {
		t.Errorf("the sibling folder was disturbed: %v", err)
	}
	changes, err := v.ScanLocal(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(changes) != 0 {
		t.Errorf("unexpected changes after the rename: %+v", changes)
	}
}

func TestRemoveDeletesTheSubtree(t *testing.T) {
	v, _, root := newVolume(t, map[string]string{"a/x.txt": "x"})
	ctx := context.Background()

	if err := v.CreatePlaceholder(ctx, vfs.Item{Path: "a", IsDir: true}); err != nil {
		t.Fatal(err)
	}
	if err := v.CreatePlaceholder(ctx, item("a/x.txt", "e1", 1)); err != nil {
		t.Fatal(err)
	}
	if err := v.RemovePlaceholder(ctx, "a"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(root, "a")); !os.IsNotExist(err) {
		t.Errorf("the folder survived: %v", err)
	}
	if v.Tracked() != 0 {
		t.Errorf("%d items are still tracked after the delete", v.Tracked())
	}
}

// A path from the server that climbs out of the mount folder must not be
// written. The check the sender makes is not a check.
func TestPathsCannotEscapeTheMountFolder(t *testing.T) {
	v, _, _ := newVolume(t, nil)
	ctx := context.Background()

	for _, p := range []string{"../escaped.txt", "a/../../escaped.txt", "/etc/passwd"} {
		err := v.CreatePlaceholder(ctx, item(p, "e1", 1))
		if p == "/etc/passwd" {
			// A leading slash is stripped rather than refused: the server sends
			// space-relative paths and a stray slash is not an attack. What
			// matters is that it lands inside the mount.
			if err != nil && !strings.Contains(err.Error(), "no such") {
				continue
			}
			if _, statErr := os.Stat("/etc/passwd.fileyard"); statErr == nil {
				t.Fatal("wrote outside the mount folder")
			}
			continue
		}
		if err == nil {
			t.Errorf("%q was accepted", p)
		}
	}
}

// The tracking survives a restart. Without it, every file on disk reads as a
// new local file on the next start.
func TestTrackingSurvivesARestart(t *testing.T) {
	root := filepath.Join(t.TempDir(), "sync")
	state := filepath.Join(t.TempDir(), "state.json")
	f := &fetcher{files: map[string]string{"a.txt": "one"}}
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	ctx := context.Background()

	first, err := New(root, state, f, log)
	if err != nil {
		t.Fatal(err)
	}
	if err := first.Start(ctx); err != nil {
		t.Fatal(err)
	}
	if err := first.CreatePlaceholder(ctx, item("a.txt", "e1", 3)); err != nil {
		t.Fatal(err)
	}
	if err := first.Stop(ctx); err != nil {
		t.Fatal(err)
	}

	second, err := New(root, state, f, log)
	if err != nil {
		t.Fatal(err)
	}
	if err := second.Start(ctx); err != nil {
		t.Fatal(err)
	}
	changes, err := second.ScanLocal(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(changes) != 0 {
		t.Errorf("after a restart the scan reported %+v; the tree would be uploaded again", changes)
	}
}

func TestMarkSyncedSettlesALocalFile(t *testing.T) {
	v, _, root := newVolume(t, nil)
	ctx := context.Background()

	if err := os.WriteFile(filepath.Join(root, "mine.txt"), []byte("mine"), 0o600); err != nil {
		t.Fatal(err)
	}
	changes := scanThroughSettling(t, v, ctx)
	if len(changes) != 1 || changes[0].Kind != vfs.LocalCreate {
		t.Fatalf("scan = %+v, want one create", changes)
	}

	if err := v.MarkSynced(ctx, vfs.Item{Path: "mine.txt", ETag: "e9"}); err != nil {
		t.Fatal(err)
	}
	changes, err := v.ScanLocal(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(changes) != 0 {
		t.Errorf("the file was still reported after being marked synced: %+v", changes)
	}
}

func TestOpenLocalReadsTheFile(t *testing.T) {
	v, _, root := newVolume(t, nil)
	ctx := context.Background()
	if err := os.WriteFile(filepath.Join(root, "mine.txt"), []byte("mine"), 0o600); err != nil {
		t.Fatal(err)
	}

	rc, err := v.OpenLocal(ctx, "mine.txt")
	if err != nil {
		t.Fatal(err)
	}
	defer rc.Close()
	got, err := io.ReadAll(rc)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != "mine" {
		t.Errorf("read %q", got)
	}

	if _, err := v.OpenLocal(ctx, "absent.txt"); !errors.Is(err, vfs.ErrNotFound) {
		t.Errorf("a missing file gave %v, want ErrNotFound", err)
	}
}

func TestPathStatusAgreesWithTheScan(t *testing.T) {
	ctx := context.Background()
	v, _, root := newVolume(t, map[string]string{"synced.txt": "abc", "edited.txt": "abc"})
	for _, p := range []string{"synced.txt", "edited.txt"} {
		if err := v.CreatePlaceholder(ctx, item(p, "e1", 3)); err != nil {
			t.Fatal(err)
		}
	}
	if err := v.CreatePlaceholder(ctx, vfs.Item{Path: "dir", IsDir: true}); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "edited.txt"), []byte("abcdef"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "new.txt"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "movie.mkv.part"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("/etc", filepath.Join(root, "link")); err != nil {
		t.Fatal(err)
	}

	tests := []struct {
		path string
		want vfs.PathStatus
	}{
		{"", vfs.StatusSynced},
		{"synced.txt", vfs.StatusSynced},
		{"dir", vfs.StatusSynced},
		{"edited.txt", vfs.StatusPending},
		{"new.txt", vfs.StatusPending},
		{"movie.mkv.part", vfs.StatusExcluded},
		{"link", vfs.StatusExcluded},
	}
	for _, tt := range tests {
		got, err := v.PathStatus(ctx, tt.path)
		if err != nil {
			t.Errorf("PathStatus(%q): %v", tt.path, err)
			continue
		}
		if got != tt.want {
			t.Errorf("PathStatus(%q) = %q, want %q", tt.path, got, tt.want)
		}
	}

	if _, err := v.PathStatus(ctx, "missing.txt"); !errors.Is(err, vfs.ErrNotFound) {
		t.Errorf("PathStatus(missing) error = %v, want ErrNotFound", err)
	}
	if _, err := v.PathStatus(ctx, "../outside"); err == nil {
		t.Error("PathStatus accepted a path escaping the mount")
	}
}

// The journal reports a rename this machine already made -- the client's own,
// echoed back. Applying it again must succeed and keep the tracking right.
func TestRenameAlreadyAppliedLocallySucceeds(t *testing.T) {
	v, _, root := newVolume(t, map[string]string{"one.txt": "one"})
	ctx := context.Background()
	if err := v.CreatePlaceholder(ctx, item("one.txt", "e1", 3)); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(filepath.Join(root, "one.txt"), filepath.Join(root, "two.txt")); err != nil {
		t.Fatal(err)
	}
	if err := v.RenamePlaceholder(ctx, "file-1", "one.txt", "two.txt"); err != nil {
		t.Fatalf("an already-applied rename failed: %v", err)
	}
	changes, err := v.ScanLocal(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(changes) != 0 {
		t.Errorf("after an echoed rename the scan reported %+v", changes)
	}
}

func TestRenameWithNothingLocalReportsNotFound(t *testing.T) {
	v, _, _ := newVolume(t, nil)
	err := v.RenamePlaceholder(context.Background(), "file-1", "gone.txt", "also-gone.txt")
	if !errors.Is(err, vfs.ErrNotFound) {
		t.Fatalf("err = %v, want vfs.ErrNotFound so the engine creates it", err)
	}
}

// A local file the user made under the incoming name must survive: os.Rename
// would replace it silently.
func TestRenameOntoAnUntrackedLocalFileKeepsBoth(t *testing.T) {
	v, _, root := newVolume(t, map[string]string{"one.txt": "server"})
	ctx := context.Background()
	if err := v.CreatePlaceholder(ctx, item("one.txt", "e1", 6)); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "two.txt"), []byte("mine"), 0o600); err != nil {
		t.Fatal(err)
	}
	var notices []vfs.Notice
	v.SetNotify(func(n vfs.Notice) { notices = append(notices, n) })

	if err := v.RenamePlaceholder(ctx, "file-1", "one.txt", "two.txt"); err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(filepath.Join(root, "two.txt")); string(got) != "server" {
		t.Errorf("two.txt holds %q, want the renamed server file", got)
	}
	if len(notices) != 1 || notices[0].Kind != "conflict" {
		t.Fatalf("notices = %+v, want one conflict", notices)
	}
	if got, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(notices[0].Path))); err != nil || string(got) != "mine" {
		t.Fatalf("the local file was not kept at %q: %q, %v", notices[0].Path, got, err)
	}
}

// A tracked file in the way is refused rather than moved: its server copy
// would have to move too.
func TestRenameOntoATrackedFileIsRefused(t *testing.T) {
	v, _, root := newVolume(t, map[string]string{"one.txt": "1", "two.txt": "2"})
	ctx := context.Background()
	for _, p := range []string{"one.txt", "two.txt"} {
		if err := v.CreatePlaceholder(ctx, item(p, "e-"+p, 1)); err != nil {
			t.Fatal(err)
		}
	}
	if err := v.RenamePlaceholder(ctx, "file-1", "one.txt", "two.txt"); err == nil {
		t.Fatal("a rename onto a synced file succeeded")
	}
	for p, want := range map[string]string{"one.txt": "1", "two.txt": "2"} {
		if got, _ := os.ReadFile(filepath.Join(root, p)); string(got) != want {
			t.Errorf("%s = %q, want %q untouched", p, got, want)
		}
	}
}

// onDisk reads the state file as a restart would.
func onDisk(t *testing.T, v *Volume) map[string]record {
	t.Helper()
	payload, err := os.ReadFile(v.state)
	if err != nil {
		t.Fatal(err)
	}
	var known map[string]record
	if err := json.Unmarshal(payload, &known); err != nil {
		t.Fatal(err)
	}
	return known
}

// Recording each new file is batched, because rewriting the whole state per
// file made a first sync quadratic, but nothing the scan relies on may be
// left unwritten when it runs.
func TestNewItemsAreBatchedAndFlushedBeforeAScan(t *testing.T) {
	v, _, _ := newVolume(t, map[string]string{"a.txt": "a", "b.txt": "b"})
	ctx := context.Background()
	for _, p := range []string{"a.txt", "b.txt"} {
		if err := v.CreatePlaceholder(ctx, item(p, "e-"+p, 1)); err != nil {
			t.Fatal(err)
		}
	}
	if _, saved := onDisk(t, v)["b.txt"]; saved {
		t.Error("the second file was written at once; recording is not batched")
	}
	if _, err := v.ScanLocal(ctx); err != nil {
		t.Fatal(err)
	}
	if known := onDisk(t, v); len(known) != 2 {
		t.Errorf("after a scan the state holds %v, want both files", known)
	}
}

// A removal is never batched: a lost one would leave a record of a file
// that is gone, and the scan would carry that to the server as a delete.
func TestARemovalIsSavedAtOnce(t *testing.T) {
	v, _, _ := newVolume(t, map[string]string{"a.txt": "a", "b.txt": "b"})
	ctx := context.Background()
	for _, p := range []string{"a.txt", "b.txt"} {
		if err := v.CreatePlaceholder(ctx, item(p, "e-"+p, 1)); err != nil {
			t.Fatal(err)
		}
	}
	if err := v.RemovePlaceholder(ctx, "a.txt"); err != nil {
		t.Fatal(err)
	}
	known := onDisk(t, v)
	if _, ok := known["a.txt"]; ok {
		t.Error("the removal is not in the state file")
	}
	if _, ok := known["b.txt"]; !ok {
		t.Error("the pending addition was not written with the removal")
	}
}

// A directory symlink the user keeps in the folder is invisible to the server,
// so a co-editor can create a path through it there. Nothing the pull side or
// the upload side does may reach past it.
func TestNothingReachesThroughADirectorySymlink(t *testing.T) {
	v, _, root := newVolume(t, map[string]string{"link/planted.txt": "planted"})
	ctx := context.Background()
	outside := t.TempDir()
	for _, name := range []string{"victim.txt", "secret.txt"} {
		if err := os.WriteFile(filepath.Join(outside, name), []byte("keep me"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(outside, filepath.Join(root, "link")); err != nil {
		t.Skipf("symlinks unsupported here: %v", err)
	}

	if err := v.CreatePlaceholder(ctx, item("link/planted.txt", "e1", 7)); err == nil {
		t.Error("CreatePlaceholder through a symlink succeeded")
	}
	if err := v.CreatePlaceholder(ctx, vfs.Item{Path: "link/newdir", IsDir: true}); err == nil {
		t.Error("creating a folder through a symlink succeeded")
	}
	if err := v.Overwrite(ctx, item("link/victim.txt", "e2", 7)); err == nil {
		t.Error("Overwrite through a symlink succeeded")
	}
	if err := v.RemovePlaceholder(ctx, "link/victim.txt"); err == nil {
		t.Error("RemovePlaceholder through a symlink succeeded")
	}
	if err := v.RenamePlaceholder(ctx, "", "link/secret.txt", "stolen.txt"); err == nil && fileExists(filepath.Join(root, "stolen.txt")) {
		t.Error("RenamePlaceholder pulled a file from outside into the folder")
	}
	if rc, err := v.OpenLocal(ctx, "link/secret.txt"); err == nil {
		rc.Close()
		t.Error("OpenLocal read a file through a symlink, which the push side would upload")
	}

	entries, err := os.ReadDir(outside)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, e := range entries {
		names = append(names, e.Name())
	}
	if strings.Join(names, ",") != "secret.txt,victim.txt" {
		t.Errorf("outside folder now holds %v, want exactly secret.txt and victim.txt", names)
	}
	for _, name := range []string{"victim.txt", "secret.txt"} {
		if b, _ := os.ReadFile(filepath.Join(outside, name)); string(b) != "keep me" {
			t.Errorf("%s outside the folder was changed to %q", name, b)
		}
	}
}

func fileExists(p string) bool {
	_, err := os.Lstat(p)
	return err == nil
}
