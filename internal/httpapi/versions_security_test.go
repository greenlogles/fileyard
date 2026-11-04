package httpapi

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/greenlogles/fileyard/internal/auth"
	"github.com/greenlogles/fileyard/internal/config"
	"github.com/greenlogles/fileyard/internal/dbtest"
	"github.com/greenlogles/fileyard/internal/files"
	"github.com/greenlogles/fileyard/internal/index"
	"github.com/greenlogles/fileyard/internal/space"
	"github.com/greenlogles/fileyard/internal/storage"
	"github.com/greenlogles/fileyard/internal/version"
)

func TestFolderGrantCannotReadAVersionOutsideItsFolder(t *testing.T) {
	ctx := context.Background()
	database := dbtest.Open(t)
	authSvc := auth.NewService(database)
	owner, err := authSvc.CreateUser(ctx, "owner@example.com", "password123", "Owner", false)
	if err != nil {
		t.Fatal(err)
	}
	guest, err := authSvc.CreateUser(ctx, "guest@example.com", "password123", "Guest", false)
	if err != nil {
		t.Fatal(err)
	}
	spaces := space.NewService(database, filepath.Join(t.TempDir(), "spaces"))
	sp, err := spaces.Create(ctx, "Private", owner.ID, false)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := spaces.AddGrant(ctx, sp.ID, "shared", guest.ID, space.RoleViewer, owner.ID); err != nil {
		t.Fatal(err)
	}
	backend, err := spaces.Backend(ctx, sp.ID)
	if err != nil {
		t.Fatal(err)
	}
	write := func(name, body string) {
		w, err := backend.Create(ctx, name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := io.Copy(w, strings.NewReader(body)); err != nil {
			t.Fatal(err)
		}
		if err := w.Close(); err != nil {
			t.Fatal(err)
		}
	}
	write("private/secret.txt", "secret version")

	tree := backend.(storage.RootedLocalTree)
	root, err := tree.OpenRoot()
	if err != nil {
		t.Fatal(err)
	}
	versions := version.NewService(database, version.Policy{})
	secretVersion, err := versions.Capture(ctx, sp.ID, root, "private/secret.txt", owner.ID)
	root.Close()
	if err != nil {
		t.Fatal(err)
	}

	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	idx := index.NewScanner(database, spaces, log)
	sessionToken, _, err := authSvc.CreateSession(ctx, guest.ID, "test", "127.0.0.1")
	if err != nil {
		t.Fatal(err)
	}
	h := New(Deps{
		Config: config.Config{}, Log: log, Auth: authSvc, Spaces: spaces,
		Files: files.NewService(spaces, idx, 0), Index: idx, Versions: versions,
		UI: http.NotFoundHandler(),
	}).Handler()

	req := httptest.NewRequest(http.MethodGet,
		"/api/spaces/"+sp.ID+"/versions/"+secretVersion.ID+"?path=shared", nil)
	req.AddCookie(&http.Cookie{Name: sessionCookie, Value: sessionToken})
	res := httptest.NewRecorder()
	h.ServeHTTP(res, req)
	if res.Code != http.StatusNotFound {
		t.Fatalf("folder grantee downloaded an out-of-folder version: status %d, body %q", res.Code, res.Body.String())
	}
}
