package selfcheck

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/greenlogles/fileyard/internal/auth"
	"github.com/greenlogles/fileyard/internal/dbtest"
	"github.com/greenlogles/fileyard/internal/space"
)

func TestCheckSpaceTreeFindsUnwritableChild(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root bypasses directory write permission bits")
	}
	root := t.TempDir()
	child := filepath.Join(root, "notes", "archive")
	if err := os.MkdirAll(child, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(child, 0o555); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(child, 0o755) })

	check := (&Runner{}).checkSpaceTree(context.Background(), "Notes", root)
	if check.Status != StatusError {
		t.Fatalf("status = %q, want error; detail: %s", check.Status, check.Detail)
	}
	if !strings.Contains(check.Detail, filepath.Join("notes", "archive")+": cannot write") {
		t.Fatalf("detail does not identify the unwritable child: %s", check.Detail)
	}
}

func TestCheckSpaceTreeChecksSidecarButDoesNotCountIt(t *testing.T) {
	root := t.TempDir()
	for _, dir := range []string{"notes", filepath.Join(".yf", "tmp"), filepath.Join(".yf", "trash")} {
		if err := os.MkdirAll(filepath.Join(root, dir), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(root, "notes", "visible.md"), []byte("ok"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, ".yf", "trash", "hidden.md"), []byte("ok"), 0o644); err != nil {
		t.Fatal(err)
	}

	check := (&Runner{}).checkSpaceTree(context.Background(), "Notes", root)
	if check.Status != StatusOK {
		t.Fatalf("status = %q, want ok; detail: %s", check.Status, check.Detail)
	}
	if !strings.Contains(check.Detail, "1 files and 2 folders") {
		t.Fatalf("sidecar entries leaked into user-visible counts: %s", check.Detail)
	}
	var leftovers []string
	if err := filepath.WalkDir(root, func(path string, d os.DirEntry, err error) error {
		if err == nil && strings.HasPrefix(d.Name(), ".fileyard-write-test-") {
			leftovers = append(leftovers, path)
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if len(leftovers) != 0 {
		t.Fatalf("write probes left files behind: %v", leftovers)
	}
}

func TestDirectoryBytesCountsNestedRegularFiles(t *testing.T) {
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "nested"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "one"), []byte("123"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "nested", "two"), []byte("4567"), 0o644); err != nil {
		t.Fatal(err)
	}
	got, err := directoryBytes(root)
	if err != nil {
		t.Fatal(err)
	}
	if got != 7 {
		t.Fatalf("directoryBytes = %d, want 7", got)
	}
}

func TestMeasuredUsageIsKeptUntilRefreshed(t *testing.T) {
	ctx := context.Background()
	d := dbtest.Open(t)
	dataDir := t.TempDir()
	owner, err := auth.NewService(d).CreateUser(ctx, "alice@example.com", "password123", "Alice", false)
	if err != nil {
		t.Fatal(err)
	}
	spaces := space.NewService(d, filepath.Join(dataDir, "spaces"))
	sp, err := spaces.Create(ctx, "Alice", owner.ID, true)
	if err != nil {
		t.Fatal(err)
	}
	thumbs := filepath.Join(dataDir, "spaces", sp.Slug, ".yf", "thumbs")
	if err := os.MkdirAll(thumbs, 0o750); err != nil {
		t.Fatal(err)
	}
	r := New(dataDir, spaces)

	write := func(name string) {
		if err := os.WriteFile(filepath.Join(thumbs, name), make([]byte, 100), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	measure := func(ctx context.Context, refresh bool, want int64) {
		t.Helper()
		got, err := r.MeasuredUsage(ctx, refresh)
		if err != nil {
			t.Fatal(err)
		}
		if got.PreviewBytes != want {
			t.Errorf("refresh=%v: previews = %d bytes, want %d", refresh, got.PreviewBytes, want)
		}
	}

	write("a.jpg")
	// The visitor has already left; the result must be there for the next one.
	gone, cancel := context.WithCancel(ctx)
	cancel()
	measure(gone, false, 100)
	write("b.jpg")
	measure(ctx, false, 100)
	measure(ctx, true, 200)
}
