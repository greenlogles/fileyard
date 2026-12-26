package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/greenlogles/fileyard/internal/audit"
	"github.com/greenlogles/fileyard/internal/auth"
	"github.com/greenlogles/fileyard/internal/dbtest"
	"github.com/greenlogles/fileyard/internal/files"
	"github.com/greenlogles/fileyard/internal/index"
	"github.com/greenlogles/fileyard/internal/space"
)

func TestDeletingAnAccountDoesNotSilentlyTakeSharedSpaces(t *testing.T) {
	ctx := context.Background()
	d := dbtest.Open(t)
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	as := auth.NewService(d)
	users := map[string]*auth.User{}
	for _, name := range []string{"alice", "bob", "admin"} {
		u, err := as.CreateUser(ctx, name+"@example.com", "password123", name, name == "admin")
		if err != nil {
			t.Fatal(err)
		}
		users[name] = u
	}
	dir := filepath.Join(t.TempDir(), "spaces")
	spaces := space.NewService(d, dir)
	create := func(name string, personal bool) *space.Space {
		t.Helper()
		sp, err := spaces.Create(ctx, name, users["alice"].ID, personal)
		if err != nil {
			t.Fatal(err)
		}
		return sp
	}
	personal, family, alone, photos := create("Alice", true), create("Family", false), create("Alone", false), create("Photos", false)
	if err := spaces.AddMember(ctx, family.ID, users["bob"].ID, space.RoleViewer); err != nil {
		t.Fatal(err)
	}
	// A folder share alone makes Photos somebody else's concern too.
	if _, err := spaces.AddGrant(ctx, photos.ID, "2026", users["bob"].ID, space.RoleViewer, users["alice"].ID); err != nil {
		t.Fatal(err)
	}
	idx := index.NewScanner(d, spaces, log)
	h := New(Deps{Log: log, Auth: as, Spaces: spaces, Files: files.NewService(spaces, idx, 0), Index: idx,
		Audit: audit.New(d, log), UI: http.NotFoundHandler()}).Handler()

	call := func(user, method, path string) *httptest.ResponseRecorder {
		t.Helper()
		tok, sess, err := as.CreateSession(ctx, users[user].ID, "test", "127.0.0.1")
		if err != nil {
			t.Fatal(err)
		}
		r := httptest.NewRequest(method, "/api/admin/users/"+users["alice"].ID+path, nil)
		r.AddCookie(&http.Cookie{Name: sessionCookie, Value: tok})
		r.Header.Set(csrfHeader, sess.CSRFToken)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w
	}

	if w := call("bob", http.MethodGet, "/spaces"); w.Code != http.StatusNotFound {
		t.Errorf("a user who is no admin listed another's spaces: %d", w.Code)
	}
	var listed struct {
		Spaces []struct {
			ID     string
			Others int
		}
	}
	if err := json.Unmarshal(call("admin", http.MethodGet, "/spaces").Body.Bytes(), &listed); err != nil {
		t.Fatal(err)
	}
	others := map[string]int{}
	for _, sp := range listed.Spaces {
		others[sp.ID] = sp.Others
	}
	if len(others) != 4 || others[personal.ID] != 0 || others[family.ID] != 1 || others[alone.ID] != 0 || others[photos.ID] != 1 {
		t.Errorf("others = %v", others)
	}

	w := call("admin", http.MethodDelete, "")
	if w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), "Family") || !strings.Contains(w.Body.String(), "Photos") {
		t.Fatalf("delete = %d %s, want 409 naming both shared spaces", w.Code, w.Body)
	}
	if w := call("admin", http.MethodDelete, "?drop="+photos.ID); w.Code != http.StatusConflict {
		t.Fatalf("delete naming one of two = %d, want 409", w.Code)
	}
	if _, err := as.GetUser(ctx, users["alice"].ID); err != nil {
		t.Fatalf("a refused deletion removed the account: %v", err)
	}

	if err := spaces.TransferOwnership(ctx, family.ID, users["bob"].ID); err != nil {
		t.Fatal(err)
	}
	if w := call("admin", http.MethodDelete, "?drop="+photos.ID); w.Code != http.StatusNoContent {
		t.Fatalf("delete = %d %s", w.Code, w.Body)
	}
	if _, err := spaces.Get(ctx, photos.ID); !errors.Is(err, space.ErrNotFound) {
		t.Errorf("Photos = %v, want gone", err)
	}
	if _, err := spaces.Require(ctx, users["bob"].ID, family.ID, "", space.RoleManager); err != nil {
		t.Errorf("the new owner lost Family: %v", err)
	}
	for _, sp := range []*space.Space{personal, alone, photos, family} {
		if _, err := os.Stat(filepath.Join(dir, sp.Slug)); err != nil {
			t.Errorf("folder of %s: %v", sp.Name, err)
		}
	}
}
