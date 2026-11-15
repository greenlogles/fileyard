package httpapi

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"slices"
	"testing"

	"github.com/greenlogles/fileyard/internal/auth"
	"github.com/greenlogles/fileyard/internal/config"
	"github.com/greenlogles/fileyard/internal/dbtest"
	"github.com/greenlogles/fileyard/internal/files"
	"github.com/greenlogles/fileyard/internal/index"
	"github.com/greenlogles/fileyard/internal/space"
)

// The candidate list is a user directory. It must be visible only to someone
// who could share with those people anyway, and never to a device token.
func TestMemberCandidates(t *testing.T) {
	ctx := context.Background()
	d := dbtest.Open(t)
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	as := auth.NewService(d)
	users := map[string]*auth.User{}
	for _, name := range []string{"alice", "bob", "carol", "dave", "erin", "100%_x"} {
		u, err := as.CreateUser(ctx, name+"@example.com", "password123", "Name "+name, false)
		if err != nil {
			t.Fatal(err)
		}
		users[name] = u
	}
	if err := as.SetDisabled(ctx, users["erin"].ID, true); err != nil {
		t.Fatal(err)
	}
	spaces := space.NewService(d, filepath.Join(t.TempDir(), "spaces"))
	idx := index.NewScanner(d, spaces, log)
	h := New(Deps{
		Config: config.Config{BaseURL: "https://files.example.com"},
		Log:    log, Auth: as, Spaces: spaces, Files: files.NewService(spaces, idx, 0), Index: idx,
		UI: http.NotFoundHandler(),
	}).Handler()

	family, err := spaces.Create(ctx, "Family", users["alice"].ID, false)
	if err != nil {
		t.Fatal(err)
	}
	if err := spaces.AddMember(ctx, family.ID, users["bob"].ID, space.RoleViewer); err != nil {
		t.Fatal(err)
	}

	call := func(name, q, path, bearer string) (int, []string) {
		t.Helper()
		v := url.Values{"q": {q}}
		if path != "" {
			v.Set("path", path)
		}
		r := httptest.NewRequest(http.MethodGet, "/api/spaces/"+family.ID+"/members/candidates?"+v.Encode(), nil)
		if bearer != "" {
			r.Header.Set("Authorization", "Bearer "+bearer)
		} else {
			tok, _, err := as.CreateSession(ctx, users[name].ID, "test", "127.0.0.1")
			if err != nil {
				t.Fatal(err)
			}
			r.AddCookie(&http.Cookie{Name: sessionCookie, Value: tok})
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		var body struct {
			Users []userSuggestionDTO `json:"users"`
		}
		_ = json.Unmarshal(w.Body.Bytes(), &body)
		var emails []string
		for _, u := range body.Users {
			emails = append(emails, u.Email)
		}
		return w.Code, emails
	}

	tok, err := as.CreateAppTokenScoped(ctx, users["alice"].ID, "laptop", 0, auth.ClientTokenScopes)
	if err != nil {
		t.Fatal(err)
	}

	cases := []struct {
		name, caller, q, path, bearer string
		wantCode                      int
		want                          []string
	}{
		{"owner lists everyone active but herself", "alice", "", "", "", http.StatusOK,
			[]string{"100%_x@example.com", "bob@example.com", "carol@example.com", "dave@example.com"}},
		{"matches display name case-insensitively", "alice", "NAME CAR", "", "", http.StatusOK,
			[]string{"carol@example.com"}},
		{"LIKE wildcards are literal", "alice", "%_", "", "", http.StatusOK,
			[]string{"100%_x@example.com"}},
		{"disabled accounts are not suggested", "alice", "erin", "", "", http.StatusOK, nil},
		{"a viewer cannot browse the directory", "bob", "", "", "", http.StatusForbidden, nil},
		{"an outsider cannot either", "dave", "", "", "", http.StatusForbidden, nil},
		{"a traversal path is refused", "alice", "", "../x", "", http.StatusBadRequest, nil},
		{"app tokens are refused", "", "", "", tok.Token, http.StatusForbidden, nil},
	}
	for _, c := range cases {
		code, got := call(c.caller, c.q, c.path, c.bearer)
		if code != c.wantCode {
			t.Errorf("%s: status %d, want %d", c.name, code, c.wantCode)
			continue
		}
		if code == http.StatusOK && !slices.Equal(got, c.want) {
			t.Errorf("%s: got %v, want %v", c.name, got, c.want)
		}
	}
}
