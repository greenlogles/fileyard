package dav

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"testing/iotest"

	"github.com/greenlogles/fileyard/internal/auth"
	"github.com/greenlogles/fileyard/internal/dbtest"
	"github.com/greenlogles/fileyard/internal/disk"
	"github.com/greenlogles/fileyard/internal/space"
)

type davFixture struct {
	h     *Handler
	token string
	dir   string
}

func newDAVFixture(t *testing.T) davFixture {
	t.Helper()
	ctx := context.Background()
	database := dbtest.Open(t)
	authSvc := auth.NewService(database)
	user, err := authSvc.CreateUser(ctx, "webdav@example.com", "webdav-password", "", false)
	if err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	spaces := space.NewService(database, root)
	sp, err := spaces.Create(ctx, "docs", user.ID, false)
	if err != nil {
		t.Fatal(err)
	}
	token, err := authSvc.CreateAppTokenScoped(ctx, user.ID, "laptop", 0, auth.ClientTokenScopes)
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(root, sp.Slug)
	if err := os.WriteFile(filepath.Join(dir, "a.txt"), []byte("the good copy"), 0o640); err != nil {
		t.Fatal(err)
	}
	return davFixture{NewHandler(authSvc, spaces, slog.New(slog.DiscardHandler)), token.Token, dir}
}

func (f davFixture) do(method, path string, body io.Reader, header ...string) int {
	r := httptest.NewRequest(method, path, body)
	r.SetBasicAuth("webdav@example.com", f.token)
	for i := 0; i+1 < len(header); i += 2 {
		r.Header.Set(header[i], header[i+1])
	}
	w := httptest.NewRecorder()
	f.h.ServeHTTP(w, r)
	return w.Code
}

func (f davFixture) want(t *testing.T, name, content string) {
	t.Helper()
	got, err := os.ReadFile(filepath.Join(f.dir, name))
	if err != nil || string(got) != content {
		t.Errorf("%s = %q, %v; want %q", name, clip(got), err, content)
	}
	left, _ := filepath.Glob(filepath.Join(f.dir, ".yf", "tmp", "*"))
	if len(left) > 0 {
		t.Errorf("staged files left behind: %v", left)
	}
}

// The webdav library closes the file whether or not the body arrived, and
// closing is what publishes it.
func TestInterruptedUploadKeepsTheOldFile(t *testing.T) {
	f := newDAVFixture(t)
	body := io.MultiReader(iotest.OneByteReader(io.LimitReader(neverEnding('x'), 5)), iotest.ErrReader(io.ErrUnexpectedEOF))
	if code := f.do(http.MethodPut, "/dav/docs/a.txt", body); code < 400 {
		t.Errorf("status = %d, want a failure", code)
	}
	f.want(t, "a.txt", "the good copy")
}

func TestFullDiskRefusesWritesAndKeepsFiles(t *testing.T) {
	f := newDAVFixture(t)
	if err := os.WriteFile(filepath.Join(f.dir, "b.txt"), []byte("other"), 0o640); err != nil {
		t.Fatal(err)
	}
	f.h.disk = disk.Guard{Measure: func(string) (int64, int64, error) { return 1 << 20, 100 << 30, nil }}

	if code := f.do(http.MethodPut, "/dav/docs/a.txt", io.LimitReader(neverEnding('x'), 5)); code != http.StatusInsufficientStorage {
		t.Errorf("PUT = %d, want 507", code)
	}
	// COPY deletes its target before copying, so it has to be refused first.
	if code := f.do("COPY", "/dav/docs/b.txt", nil, "Destination", "/dav/docs/a.txt"); code != http.StatusInsufficientStorage {
		t.Errorf("COPY = %d, want 507", code)
	}
	f.want(t, "a.txt", "the good copy")

	if code := f.do(http.MethodDelete, "/dav/docs/b.txt", nil); code != http.StatusNoContent {
		t.Errorf("DELETE = %d, want 204: deleting is how room is made", code)
	}
}

// The reserve can be used up while a body of unknown length arrives.
func TestDiskFillingMidUploadKeepsTheOldFile(t *testing.T) {
	f := newDAVFixture(t)
	calls := 0
	f.h.disk = disk.Guard{Measure: func(string) (int64, int64, error) {
		if calls++; calls > 2 {
			return 0, 100 << 30, nil
		}
		return 50 << 30, 100 << 30, nil
	}}
	if code := f.do(http.MethodPut, "/dav/docs/a.txt", io.MultiReader(io.LimitReader(neverEnding('x'), 60<<20))); code < 400 {
		t.Errorf("status = %d, want a failure", code)
	}
	f.want(t, "a.txt", "the good copy")
}

type neverEnding byte

func (b neverEnding) Read(p []byte) (int, error) {
	for i := range p {
		p[i] = byte(b)
	}
	return len(p), nil
}

func clip(b []byte) string {
	if len(b) > 40 {
		return string(b[:40]) + "..."
	}
	return string(b)
}
