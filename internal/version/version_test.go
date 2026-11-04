package version

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/greenlogles/fileyard/internal/auth"
	"github.com/greenlogles/fileyard/internal/db"
	"github.com/greenlogles/fileyard/internal/dbtest"
	"github.com/greenlogles/fileyard/internal/space"
	"github.com/greenlogles/fileyard/internal/storage"
	"github.com/greenlogles/fileyard/internal/vfs"
)

type fixture struct {
	svc     *Service
	root    string
	spaceID string
	db      *db.DB
}

func (f *fixture) pruneRoot(string) (*os.Root, bool) {
	root, err := os.OpenRoot(f.root)
	return root, err == nil
}

func newFixture(t *testing.T, policy Policy) *fixture {
	t.Helper()
	ctx := context.Background()
	d := dbtest.Open(t)

	as := auth.NewService(d)
	user, err := as.CreateUser(ctx, "alice@example.com", "password123", "Alice", false)
	if err != nil {
		t.Fatal(err)
	}
	spaces := space.NewService(d, filepath.Join(t.TempDir(), "spaces"))
	sp, err := spaces.Create(ctx, "Alice", user.ID, true)
	if err != nil {
		t.Fatal(err)
	}
	backend, err := spaces.Backend(ctx, sp.ID)
	if err != nil {
		t.Fatal(err)
	}
	// Versions are files under .yf, so this fixture is filesystem-only by
	// nature -- which is exactly what CapVersioning declares.
	tree, ok := backend.(storage.LocalTree)
	if !ok {
		t.Fatalf("versioning needs a filesystem-backed space, got %T", backend)
	}
	return &fixture{svc: NewService(d, policy), root: tree.Root(), spaceID: sp.ID, db: d}
}

func (f *fixture) write(t *testing.T, name, body string) string {
	t.Helper()
	p := filepath.Join(f.root, name)
	if err := os.MkdirAll(filepath.Dir(p), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(body), 0o640); err != nil {
		t.Fatal(err)
	}
	return p
}

func (f *fixture) capture(ctx context.Context, name, userID string) (*Version, error) {
	root, err := os.OpenRoot(f.root)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	return f.svc.Capture(ctx, f.spaceID, root, name, userID)
}

func (f *fixture) open(ctx context.Context, spaceID, versionID string) (*os.File, *Version, error) {
	root, err := os.OpenRoot(f.root)
	if err != nil {
		return nil, nil, err
	}
	file, v, openErr := f.svc.Open(ctx, spaceID, root, versionID)
	root.Close()
	return file, v, openErr
}

func (f *fixture) delete(ctx context.Context, versionID string) error {
	root, err := os.OpenRoot(f.root)
	if err != nil {
		return err
	}
	defer root.Close()
	return f.svc.Delete(ctx, f.spaceID, root, versionID)
}

func TestCaptureKeepsPreviousContent(t *testing.T) {
	f := newFixture(t, Policy{Keep: 10})
	ctx := context.Background()
	real := f.write(t, "notes.txt", "first")

	v, err := f.capture(ctx, "notes.txt", "")
	if err != nil {
		t.Fatalf("Capture: %v", err)
	}
	if v == nil {
		t.Fatal("no version was recorded for an existing file")
	}

	// Overwrite the live file the way the storage layer does: a fresh file
	// renamed over the old one.
	tmp := filepath.Join(f.root, ".yf", "tmp", "staged")
	os.MkdirAll(filepath.Dir(tmp), 0o750)
	os.WriteFile(tmp, []byte("second"), 0o640)
	if err := os.Rename(tmp, real); err != nil {
		t.Fatal(err)
	}

	// The whole point: the version still holds the old bytes.
	rc, got, err := f.open(ctx, f.spaceID, v.ID)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer rc.Close()
	buf := make([]byte, 16)
	n, _ := rc.Read(buf)
	if string(buf[:n]) != "first" {
		t.Errorf("version content = %q, want %q", buf[:n], "first")
	}
	if got.Size != 5 {
		t.Errorf("size = %d, want 5", got.Size)
	}
}

// The reason hard links are safe here: after the live path is replaced it
// points at a different inode, so writing to it in place -- as rsync --inplace
// or an SMB client would -- cannot reach the version.
func TestVersionSurvivesInPlaceWriteToTheLiveFile(t *testing.T) {
	f := newFixture(t, Policy{Keep: 10})
	ctx := context.Background()
	real := f.write(t, "doc.txt", "original")

	v, err := f.capture(ctx, "doc.txt", "")
	if err != nil || v == nil {
		t.Fatalf("Capture: %v", err)
	}
	if v.Method != MethodLink {
		t.Logf("stored by %s rather than a hard link on this filesystem", v.Method)
	}

	// Replace via rename, as a real write does.
	tmp := filepath.Join(f.root, ".yf", "tmp", "s2")
	os.MkdirAll(filepath.Dir(tmp), 0o750)
	os.WriteFile(tmp, []byte("replaced"), 0o640)
	os.Rename(tmp, real)

	// Now scribble on the live file in place, without a rename.
	fh, err := os.OpenFile(real, os.O_WRONLY, 0o640)
	if err != nil {
		t.Fatal(err)
	}
	fh.WriteAt([]byte("XXXXXXXX"), 0)
	fh.Close()

	rc, _, err := f.open(ctx, f.spaceID, v.ID)
	if err != nil {
		t.Fatal(err)
	}
	defer rc.Close()
	buf := make([]byte, 16)
	n, _ := rc.Read(buf)
	if string(buf[:n]) != "original" {
		t.Fatalf("history was corrupted by an in-place write: got %q", buf[:n])
	}
}

func TestCaptureIgnoresMissingFile(t *testing.T) {
	f := newFixture(t, Policy{Keep: 10})
	v, err := f.capture(context.Background(), "new.txt", "")
	if err != nil {
		t.Fatalf("a first write must not be an error: %v", err)
	}
	if v != nil {
		t.Error("a file that did not exist should have no version")
	}
}

func TestCaptureNeverFollowsASymlinkOutsideTheSpace(t *testing.T) {
	f := newFixture(t, Policy{Keep: 10})
	outside := filepath.Join(t.TempDir(), "secret.txt")
	if err := os.WriteFile(outside, []byte("host secret"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(f.root, "leak.txt")); err != nil {
		t.Skipf("symlinks unsupported here: %v", err)
	}
	v, err := f.capture(context.Background(), "leak.txt", "")
	if err != nil {
		t.Fatalf("Capture symlink: %v", err)
	}
	if v != nil {
		t.Fatal("a symlink target outside the space was copied into version history")
	}
}

func TestOpenNeverFollowsAVersionSymlinkOutsideTheSpace(t *testing.T) {
	f := newFixture(t, Policy{Keep: 10})
	f.write(t, "doc.txt", "old")
	v, err := f.capture(context.Background(), "doc.txt", "")
	if err != nil {
		t.Fatal(err)
	}
	_, rel, err := f.svc.get(context.Background(), f.spaceID, v.ID)
	if err != nil {
		t.Fatal(err)
	}
	stored := filepath.Join(f.root, vfs.SidecarDir, filepath.FromSlash(rel))
	if err := os.Remove(stored); err != nil {
		t.Fatal(err)
	}
	outside := filepath.Join(t.TempDir(), "secret.txt")
	if err := os.WriteFile(outside, []byte("host secret"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, stored); err != nil {
		t.Skipf("symlinks unsupported here: %v", err)
	}
	if file, _, err := f.open(context.Background(), f.spaceID, v.ID); err == nil {
		file.Close()
		t.Fatal("version download followed a sidecar symlink outside the space")
	}
}

func TestVersionsLiveInsideTheSidecar(t *testing.T) {
	f := newFixture(t, Policy{Keep: 10})
	f.write(t, "sub/deep.txt", "x")
	if _, err := f.capture(context.Background(), "sub/deep.txt", ""); err != nil {
		t.Fatal(err)
	}

	// Anything outside .yf would show up in listings, search, and zips.
	want := filepath.Join(f.root, vfs.SidecarDir, DirName, "sub", "deep.txt")
	entries, err := os.ReadDir(want)
	if err != nil {
		t.Fatalf("versions are not under %s: %v", want, err)
	}
	if len(entries) != 1 {
		t.Errorf("want one version file, found %d", len(entries))
	}
}

func TestPruneEnforcesCount(t *testing.T) {
	f := newFixture(t, Policy{Keep: 3})
	ctx := context.Background()
	f.write(t, "log.txt", "v0")

	for i := 0; i < 6; i++ {
		if _, err := f.capture(ctx, "log.txt", ""); err != nil {
			t.Fatal(err)
		}
		// Distinct timestamps, since the name carries them.
		time.Sleep(2 * time.Millisecond)
	}

	removed, err := f.svc.Prune(ctx, f.pruneRoot)
	if err != nil {
		t.Fatalf("Prune: %v", err)
	}
	if removed != 3 {
		t.Errorf("removed %d, want 3 of 6 to leave the newest 3", removed)
	}

	left, err := f.svc.List(ctx, f.spaceID, "log.txt")
	if err != nil {
		t.Fatal(err)
	}
	if len(left) != 3 {
		t.Fatalf("kept %d versions, want 3", len(left))
	}
	// Newest first, and it is the newest three that survive.
	for i := 1; i < len(left); i++ {
		if left[i].CreatedAt.After(left[i-1].CreatedAt) {
			t.Error("versions are not ordered newest first")
		}
	}
}

func TestPruneEnforcesAge(t *testing.T) {
	f := newFixture(t, Policy{MaxAge: time.Hour})
	ctx := context.Background()
	f.write(t, "old.txt", "x")

	v, err := f.capture(ctx, "old.txt", "")
	if err != nil {
		t.Fatal(err)
	}
	// Backdate it past the window.
	if _, err := f.db.ExecContext(ctx, `UPDATE file_versions SET created_at = ? WHERE id = ?`,
		time.Now().Add(-2*time.Hour).UnixMilli(), v.ID); err != nil {
		t.Fatal(err)
	}

	removed, err := f.svc.Prune(ctx, f.pruneRoot)
	if err != nil {
		t.Fatal(err)
	}
	if removed != 1 {
		t.Fatalf("removed %d, want the one expired version", removed)
	}
	left, _ := f.svc.List(ctx, f.spaceID, "old.txt")
	if len(left) != 0 {
		t.Errorf("%d versions survived the age limit", len(left))
	}
}

// A policy of zero on both limits keeps everything, which is what "unlimited"
// has to mean or an install would silently lose history.
func TestPruneKeepsEverythingWhenUnbounded(t *testing.T) {
	f := newFixture(t, Policy{})
	ctx := context.Background()
	f.write(t, "keep.txt", "x")
	for i := 0; i < 4; i++ {
		f.capture(ctx, "keep.txt", "")
		time.Sleep(2 * time.Millisecond)
	}

	removed, err := f.svc.Prune(ctx, f.pruneRoot)
	if err != nil {
		t.Fatal(err)
	}
	if removed != 0 {
		t.Errorf("pruned %d versions under an unlimited policy", removed)
	}
}

func TestPruneDeletesTheFilesToo(t *testing.T) {
	f := newFixture(t, Policy{Keep: 1})
	ctx := context.Background()
	f.write(t, "a.txt", "x")
	for i := 0; i < 3; i++ {
		f.capture(ctx, "a.txt", "")
		time.Sleep(2 * time.Millisecond)
	}

	dir := filepath.Join(f.root, vfs.SidecarDir, DirName, "a.txt")
	before, _ := os.ReadDir(dir)
	if len(before) != 3 {
		t.Fatalf("expected 3 version files, found %d", len(before))
	}
	if _, err := f.svc.Prune(ctx, f.pruneRoot); err != nil {
		t.Fatal(err)
	}
	after, _ := os.ReadDir(dir)
	if len(after) != 1 {
		t.Errorf("%d files left on disk, want 1 -- rows were pruned without their files", len(after))
	}
}

func TestPruneNeverFollowsAVersionDirectorySymlinkOutsideTheSpace(t *testing.T) {
	f := newFixture(t, Policy{MaxAge: time.Hour})
	ctx := context.Background()
	f.write(t, "private.txt", "old contents")
	v, err := f.capture(ctx, "private.txt", "")
	if err != nil {
		t.Fatal(err)
	}

	var rel string
	if err := f.db.QueryRowContext(ctx,
		`SELECT rel_path FROM file_versions WHERE id = ?`, v.ID).Scan(&rel); err != nil {
		t.Fatal(err)
	}
	stored := filepath.Join(f.root, vfs.SidecarDir, filepath.FromSlash(rel))
	name := filepath.Base(stored)
	if err := os.Remove(stored); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Dir(stored)); err != nil {
		t.Fatal(err)
	}

	outside := t.TempDir()
	external := filepath.Join(outside, name)
	if err := os.WriteFile(external, []byte("must survive"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Dir(stored)); err != nil {
		t.Skipf("symlinks unsupported here: %v", err)
	}
	if _, err := f.db.ExecContext(ctx,
		`UPDATE file_versions SET created_at = ? WHERE id = ?`,
		time.Now().Add(-2*time.Hour).UnixMilli(), v.ID); err != nil {
		t.Fatal(err)
	}

	if _, err := f.svc.Prune(ctx, f.pruneRoot); err != nil {
		t.Fatal(err)
	}
	if got, err := os.ReadFile(external); err != nil || string(got) != "must survive" {
		t.Fatalf("prune touched a file outside the space: contents %q, err %v", got, err)
	}
}

func TestDeleteRemovesRowAndFile(t *testing.T) {
	f := newFixture(t, Policy{Keep: 10})
	ctx := context.Background()
	f.write(t, "b.txt", "x")
	v, _ := f.capture(ctx, "b.txt", "")

	if err := f.delete(ctx, v.ID); err != nil {
		t.Fatalf("Delete: %v", err)
	}
	if left, _ := f.svc.List(ctx, f.spaceID, "b.txt"); len(left) != 0 {
		t.Error("the row survived the delete")
	}
	if _, _, err := f.open(ctx, f.spaceID, v.ID); err == nil {
		t.Error("the version is still openable after deletion")
	}
}

// A version belongs to its space. Asking for one with another space's id must
// not return it, since space membership is the only access check above this.
func TestOpenRefusesAnotherSpacesVersion(t *testing.T) {
	f := newFixture(t, Policy{Keep: 10})
	ctx := context.Background()
	f.write(t, "c.txt", "x")
	v, _ := f.capture(ctx, "c.txt", "")

	if _, _, err := f.open(ctx, "some-other-space", v.ID); err == nil {
		t.Fatal("a version was readable through the wrong space id")
	}
}

func TestIsVersionPath(t *testing.T) {
	for _, p := range []string{"versions", "versions/a.txt/2026"} {
		if !IsVersionPath(p) {
			t.Errorf("IsVersionPath(%q) = false", p)
		}
	}
	for _, p := range []string{"trash", "tmp", "versionsfoo", ""} {
		if IsVersionPath(p) {
			t.Errorf("IsVersionPath(%q) = true", p)
		}
	}
}
