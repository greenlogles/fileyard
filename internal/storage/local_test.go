package storage

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/greenlogles/fileyard/internal/vfs"
)

func newTestLocal(t *testing.T) (*Local, string) {
	t.Helper()
	root := t.TempDir()
	l, err := NewLocal(root)
	if err != nil {
		t.Fatalf("NewLocal: %v", err)
	}
	return l, l.Root()
}

func writeFile(t *testing.T, l *Local, path, body string) {
	t.Helper()
	w, err := l.Create(context.Background(), path)
	if err != nil {
		t.Fatalf("Create(%q): %v", path, err)
	}
	if _, err := io.WriteString(w, body); err != nil {
		t.Fatalf("Write(%q): %v", path, err)
	}
	if err := w.Close(); err != nil {
		t.Fatalf("Close(%q): %v", path, err)
	}
}

func readAll(t *testing.T, l *Local, path string) string {
	t.Helper()
	r, err := l.Open(context.Background(), path, 0, -1)
	if err != nil {
		t.Fatalf("Open(%q): %v", path, err)
	}
	defer r.Close()
	b, err := io.ReadAll(r)
	if err != nil {
		t.Fatalf("ReadAll(%q): %v", path, err)
	}
	return string(b)
}

func TestCreateIsAtomic(t *testing.T) {
	ctx := context.Background()
	l, _ := newTestLocal(t)
	writeFile(t, l, "notes.txt", "original")

	// An abandoned write must leave the existing file untouched. This is the
	// property that makes a crashed upload safe.
	w, err := l.Create(ctx, "notes.txt")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := io.WriteString(w, "clobbered"); err != nil {
		t.Fatal(err)
	}
	if err := w.Abort(); err != nil {
		t.Fatalf("Abort: %v", err)
	}
	if got := readAll(t, l, "notes.txt"); got != "original" {
		t.Errorf("after abort, content = %q, want %q", got, "original")
	}

	// Nothing may be left behind in the staging area.
	tmpDir := filepath.Join(l.Root(), vfs.SidecarDir, "tmp")
	entries, err := os.ReadDir(tmpDir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 0 {
		t.Errorf("staging dir not cleaned: %d entries remain", len(entries))
	}

	// A completed write replaces the content.
	writeFile(t, l, "notes.txt", "replaced")
	if got := readAll(t, l, "notes.txt"); got != "replaced" {
		t.Errorf("after close, content = %q, want %q", got, "replaced")
	}
}

func TestCreateIsNotVisibleUntilClose(t *testing.T) {
	ctx := context.Background()
	l, _ := newTestLocal(t)

	w, err := l.Create(ctx, "big.bin")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := io.WriteString(w, "partial"); err != nil {
		t.Fatal(err)
	}
	// Mid-write, the destination must not exist at all.
	if _, err := l.Stat(ctx, "big.bin"); !errors.Is(err, ErrNotFound) {
		t.Errorf("during write, Stat = %v, want ErrNotFound", err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := l.Stat(ctx, "big.bin"); err != nil {
		t.Errorf("after close, Stat = %v, want success", err)
	}
}

// A symlink inside the tree pointing outside it must not be followed. CleanPath
// stops lexical traversal, but rsync or a shell user can plant a symlink, and
// following it would serve arbitrary host files.
func TestSymlinkEscapeIsRefused(t *testing.T) {
	ctx := context.Background()
	l, root := newTestLocal(t)

	outside := t.TempDir()
	secret := filepath.Join(outside, "secret.txt")
	if err := os.WriteFile(secret, []byte("host secret"), 0o600); err != nil {
		t.Fatal(err)
	}

	if err := os.Symlink(secret, filepath.Join(root, "link.txt")); err != nil {
		t.Skipf("symlinks unsupported here: %v", err)
	}
	if err := os.Symlink(outside, filepath.Join(root, "linkdir")); err != nil {
		t.Fatal(err)
	}

	for _, p := range []string{"link.txt", "linkdir", "linkdir/secret.txt"} {
		if _, err := l.Open(ctx, p, 0, -1); !errors.Is(err, ErrSymlink) {
			t.Errorf("Open(%q) = %v, want ErrSymlink", p, err)
		}
	}
	if _, err := l.Stat(ctx, "link.txt"); !errors.Is(err, ErrSymlink) {
		t.Errorf("Stat through symlink = %v, want ErrSymlink", err)
	}
	// Writing through a symlinked directory would also land outside the root.
	if _, err := l.Create(ctx, "linkdir/planted.txt"); !errors.Is(err, ErrSymlink) {
		t.Errorf("Create through symlinked dir = %v, want ErrSymlink", err)
	}
	// The nearest parent does not exist in this case. The old implementation
	// stopped checking there, then MkdirAll followed linkdir outside the space.
	if _, err := l.Create(ctx, "linkdir/new/parent/planted.txt"); !errors.Is(err, ErrSymlink) {
		t.Errorf("Create through symlink with missing parents = %v, want ErrSymlink", err)
	}
	if _, err := os.Stat(filepath.Join(outside, "new")); !os.IsNotExist(err) {
		t.Errorf("an escaped directory was created outside the space: %v", err)
	}
}

// Even an in-root symlink is outside the virtual filesystem. Otherwise an
// alias below a public/folder-granted path can jump into a private sibling or
// expose the .yf sidecar while remaining inside os.Root's boundary.
func TestSymlinkInsideRootIsRefusedAndHidden(t *testing.T) {
	l, root := newTestLocal(t)
	writeFile(t, l, "real/target.txt", "inside")
	if err := l.Mkdir(context.Background(), "shared"); err != nil {
		t.Fatal(err)
	}

	if err := os.Symlink(filepath.Join("..", "real"), filepath.Join(root, "shared", "alias")); err != nil {
		t.Skipf("symlinks unsupported here: %v", err)
	}
	if _, err := l.Open(context.Background(), "shared/alias/target.txt", 0, -1); !errors.Is(err, ErrSymlink) {
		t.Errorf("Open through in-root symlink = %v, want ErrSymlink", err)
	}
	entries, err := l.List(context.Background(), "shared")
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 0 {
		t.Fatalf("listing exposed an in-root symlink: %+v", entries)
	}
}

func TestSidecarIsInvisible(t *testing.T) {
	ctx := context.Background()
	l, root := newTestLocal(t)
	writeFile(t, l, "visible.txt", "x")

	// Plant a file inside the sidecar the way the trash and thumb code will.
	if err := os.WriteFile(filepath.Join(root, vfs.SidecarDir, "trash", "ghost.txt"), []byte("y"), 0o600); err != nil {
		t.Fatal(err)
	}

	entries, err := l.List(ctx, "")
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if strings.HasPrefix(e.Name, vfs.SidecarDir) {
			t.Errorf("List exposed the sidecar: %q", e.Path)
		}
	}

	var walked []string
	if err := l.Walk(ctx, "", func(fi FileInfo) error {
		walked = append(walked, fi.Path)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	for _, p := range walked {
		if vfs.IsHidden(p) {
			t.Errorf("Walk exposed the sidecar: %q", p)
		}
	}
	if len(walked) != 1 || walked[0] != "visible.txt" {
		t.Errorf("Walk = %v, want [visible.txt]", walked)
	}

	// It must also be unreachable by direct request.
	if _, err := l.Stat(ctx, ".yf/trash/ghost.txt"); !errors.Is(err, vfs.ErrReservedName) {
		t.Errorf("Stat into sidecar = %v, want ErrReservedName", err)
	}
}

func TestOpenRange(t *testing.T) {
	ctx := context.Background()
	l, _ := newTestLocal(t)
	writeFile(t, l, "data.bin", "0123456789")

	tests := []struct {
		offset, length int64
		want           string
	}{
		{0, -1, "0123456789"},
		{0, 4, "0123"},
		{3, 4, "3456"},
		{8, 10, "89"}, // length beyond EOF is clamped by the reader
		{10, 5, ""},
	}
	for _, tt := range tests {
		r, err := l.Open(ctx, "data.bin", tt.offset, tt.length)
		if err != nil {
			t.Fatalf("Open(off=%d len=%d): %v", tt.offset, tt.length, err)
		}
		b, err := io.ReadAll(r)
		r.Close()
		if err != nil {
			t.Fatal(err)
		}
		if string(b) != tt.want {
			t.Errorf("Open(off=%d len=%d) = %q, want %q", tt.offset, tt.length, b, tt.want)
		}
	}
}

func TestRenameRejectsMoveIntoOwnSubtree(t *testing.T) {
	ctx := context.Background()
	l, _ := newTestLocal(t)
	writeFile(t, l, "a/b/c.txt", "x")

	if err := l.Rename(ctx, "a", "a/b/a"); err == nil {
		t.Error("moving a directory into its own subtree should fail")
	}
	// The original must survive the refused move.
	if _, err := l.Stat(ctx, "a/b/c.txt"); err != nil {
		t.Errorf("after refused move, original is gone: %v", err)
	}
}

func TestRenameRefusesToClobber(t *testing.T) {
	ctx := context.Background()
	l, _ := newTestLocal(t)
	writeFile(t, l, "one.txt", "first")
	writeFile(t, l, "two.txt", "second")

	if err := l.Rename(ctx, "one.txt", "two.txt"); !errors.Is(err, ErrExists) {
		t.Errorf("Rename onto an existing path = %v, want ErrExists", err)
	}
	if got := readAll(t, l, "two.txt"); got != "second" {
		t.Errorf("destination was clobbered: %q", got)
	}
}

func TestRemoveNonEmptyDir(t *testing.T) {
	ctx := context.Background()
	l, _ := newTestLocal(t)
	writeFile(t, l, "dir/file.txt", "x")

	if err := l.Remove(ctx, "dir"); !errors.Is(err, ErrNotEmpty) {
		t.Errorf("Remove(non-empty dir) = %v, want ErrNotEmpty", err)
	}
	if err := l.RemoveAll(ctx, "dir"); err != nil {
		t.Errorf("RemoveAll: %v", err)
	}
	if _, err := l.Stat(ctx, "dir"); !errors.Is(err, ErrNotFound) {
		t.Errorf("after RemoveAll, Stat = %v, want ErrNotFound", err)
	}
}

func TestRootIsProtected(t *testing.T) {
	ctx := context.Background()
	l, _ := newTestLocal(t)
	writeFile(t, l, "keep.txt", "x")

	if err := l.RemoveAll(ctx, ""); err == nil {
		t.Error("RemoveAll on the space root should be refused")
	}
	if err := l.Remove(ctx, "/"); err == nil {
		t.Error("Remove on the space root should be refused")
	}
	if _, err := l.Create(ctx, "/"); err == nil {
		t.Error("Create on the space root should be refused")
	}
	if got := readAll(t, l, "keep.txt"); got != "x" {
		t.Error("root protection failed to preserve contents")
	}
}

func TestTraversalIsRefused(t *testing.T) {
	ctx := context.Background()
	l, _ := newTestLocal(t)
	for _, p := range []string{"../escape.txt", "a/../../escape.txt", `..\escape.txt`} {
		if _, err := l.Create(ctx, p); !errors.Is(err, vfs.ErrTraversal) {
			t.Errorf("Create(%q) = %v, want ErrTraversal", p, err)
		}
		if _, err := l.Stat(ctx, p); !errors.Is(err, vfs.ErrTraversal) {
			t.Errorf("Stat(%q) = %v, want ErrTraversal", p, err)
		}
	}
}

func TestListSortsDirsFirst(t *testing.T) {
	ctx := context.Background()
	l, _ := newTestLocal(t)
	writeFile(t, l, "zebra.txt", "x")
	writeFile(t, l, "Apple.txt", "x")
	if err := l.Mkdir(ctx, "media"); err != nil {
		t.Fatal(err)
	}

	entries, err := l.List(ctx, "")
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, e := range entries {
		names = append(names, e.Name)
	}
	want := []string{"media", "Apple.txt", "zebra.txt"}
	if strings.Join(names, ",") != strings.Join(want, ",") {
		t.Errorf("List order = %v, want %v", names, want)
	}
}

// The etag is size plus millisecond mtime, so a replacement that kept its
// predecessor's millisecond would publish the same etag, and a stale If-Match
// would overwrite it. The destination's clock is pushed an hour ahead to make
// the collision certain rather than a matter of timing.
func TestReplacingAFileAlwaysAdvancesItsMtime(t *testing.T) {
	cases := []struct {
		name   string
		offset time.Duration
		bumped bool
	}{
		{"destination stamped in the future", time.Hour, true},
		{"destination stamped in the past", -time.Hour, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			l, root := newTestLocal(t)
			writeFile(t, l, "doc.txt", "old")
			stamp := time.Now().Add(c.offset).Truncate(time.Millisecond)
			if err := os.Chtimes(filepath.Join(root, "doc.txt"), stamp, stamp); err != nil {
				t.Fatal(err)
			}

			writeFile(t, l, "doc.txt", "new")

			fi, err := os.Stat(filepath.Join(root, "doc.txt"))
			if err != nil {
				t.Fatal(err)
			}
			got := fi.ModTime().UnixMilli()
			if c.bumped && got != stamp.UnixMilli()+1 {
				t.Errorf("mtime = %d, want %d (one millisecond past the replaced file)", got, stamp.UnixMilli()+1)
			}
			if !c.bumped && got <= stamp.UnixMilli() {
				t.Errorf("mtime = %d, not later than the replaced file's %d", got, stamp.UnixMilli())
			}
		})
	}
}

func TestRapidSameSizeWritesNeverRepeatAnMtime(t *testing.T) {
	l, root := newTestLocal(t)
	seen := map[int64]bool{}
	for i := 0; i < 200; i++ {
		writeFile(t, l, "doc.txt", "abc")
		fi, err := os.Stat(filepath.Join(root, "doc.txt"))
		if err != nil {
			t.Fatal(err)
		}
		ms := fi.ModTime().UnixMilli()
		if seen[ms] {
			t.Fatalf("write %d reused mtime %d: two versions would share an etag", i, ms)
		}
		seen[ms] = true
	}
}
