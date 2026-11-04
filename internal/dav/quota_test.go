package dav

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/greenlogles/fileyard/internal/auth"
	"github.com/greenlogles/fileyard/internal/dbtest"
	"github.com/greenlogles/fileyard/internal/index"
	"github.com/greenlogles/fileyard/internal/quota"
	"github.com/greenlogles/fileyard/internal/space"
	"github.com/greenlogles/fileyard/internal/storage"
)

// A fake webdav.File write, exactly what golang.org/x/net/webdav does: Write
// the whole body, then Close. Real coverage for the one path with no test
// file until now.
func writeThroughDAV(t *testing.T, fs *FileSystem, name, body string) error {
	t.Helper()
	f, err := fs.OpenFile(context.Background(), name, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o640)
	if err != nil {
		return err
	}
	if _, err := io.Copy(f, strings.NewReader(body)); err != nil {
		f.Close()
		return err
	}
	return f.Close()
}

func newQuotaFixture(t *testing.T) (*FileSystem, *auth.Service, string, string) {
	t.Helper()
	ctx := context.Background()
	d := dbtest.Open(t)
	log := slog.New(slog.NewTextHandler(io.Discard, nil))

	as := auth.NewService(d)
	u, err := as.CreateUser(ctx, "d@example.com", "password123", "D", false)
	if err != nil {
		t.Fatal(err)
	}
	spaces := space.NewService(d, filepath.Join(t.TempDir(), "spaces"))
	sp, err := spaces.Create(ctx, "S", u.ID, true)
	if err != nil {
		t.Fatal(err)
	}
	q := quota.New(d, as)
	idx := index.NewScanner(d, spaces, log)
	fs := NewFileSystem(spaces, u.ID, log, q, idx)
	return fs, as, u.ID, sp.Slug
}

func TestWebDAVWriteRefusedOverQuota(t *testing.T) {
	fs, as, userID, slug := newQuotaFixture(t)
	ctx := context.Background()

	if err := as.SetQuota(ctx, userID, 10); err != nil {
		t.Fatal(err)
	}

	// Fits.
	if err := writeThroughDAV(t, fs, slug+"/small.txt", "0123456789"); err != nil {
		t.Fatalf("write within quota: %v", err)
	}

	// A second file would push total usage to 20 against a 10-byte quota.
	err := writeThroughDAV(t, fs, slug+"/toobig.txt", "0123456789")
	if !errors.Is(err, quota.ErrExceeded) {
		t.Fatalf("write over quota: got %v, want quota.ErrExceeded", err)
	}

	// The refused file must not exist -- a partial or phantom file would be
	// worse than the write simply failing.
	if _, err := fs.OpenFile(ctx, slug+"/toobig.txt", os.O_RDONLY, 0); err == nil {
		t.Fatal("refused write left a file behind")
	}
}

func TestWebDAVOverwriteSameSizeAtFullQuotaSucceeds(t *testing.T) {
	fs, as, userID, slug := newQuotaFixture(t)
	ctx := context.Background()

	if err := writeThroughDAV(t, fs, slug+"/a.txt", "0123456789"); err != nil {
		t.Fatal(err)
	}
	if err := as.SetQuota(ctx, userID, 10); err != nil {
		t.Fatal(err)
	}

	// Replacing a file with one of the identical size is a zero delta and
	// must never be refused, even sitting exactly at the limit.
	if err := writeThroughDAV(t, fs, slug+"/a.txt", "9876543210"); err != nil {
		t.Fatalf("same-size overwrite at full quota: %v", err)
	}
}

func TestWebDAVUnlimitedByDefault(t *testing.T) {
	fs, _, _, slug := newQuotaFixture(t)

	if err := writeThroughDAV(t, fs, slug+"/big.txt", strings.Repeat("x", 1<<20)); err != nil {
		t.Fatalf("write with no quota set: %v", err)
	}
}

func TestWebDAVDoesNotFollowInSpaceSymlinks(t *testing.T) {
	fsys, _, _, slug := newQuotaFixture(t)
	ctx := context.Background()
	spaces, err := fsys.spaces.ListForUser(ctx, fsys.userID)
	if err != nil || len(spaces) != 1 {
		t.Fatalf("list spaces: %v (%d)", err, len(spaces))
	}
	backend, err := fsys.spaces.Backend(ctx, spaces[0].ID)
	if err != nil {
		t.Fatal(err)
	}
	root := backend.(storage.LocalTree).Root()
	if err := os.MkdirAll(filepath.Join(root, "private"), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(root, "shared"), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "private", "secret.txt"), []byte("secret"), 0o640); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join("..", "private"), filepath.Join(root, "shared", "alias")); err != nil {
		t.Skipf("symlinks unsupported here: %v", err)
	}

	if _, err := fsys.OpenFile(ctx, slug+"/shared/alias/secret.txt", os.O_RDONLY, 0); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("WebDAV followed a symlink into a private sibling: %v", err)
	}
	dir, err := fsys.OpenFile(ctx, slug+"/shared", os.O_RDONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	entries, err := dir.Readdir(-1)
	dir.Close()
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 0 {
		t.Fatalf("WebDAV listed a symlink alias: %+v", entries)
	}
}
