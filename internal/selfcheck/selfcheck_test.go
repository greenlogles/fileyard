package selfcheck

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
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
