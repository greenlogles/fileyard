package httpapi

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/greenlogles/fileyard/internal/audit"
	"github.com/greenlogles/fileyard/internal/auth"
	"github.com/greenlogles/fileyard/internal/config"
	"github.com/greenlogles/fileyard/internal/dbtest"
	"github.com/greenlogles/fileyard/internal/files"
	"github.com/greenlogles/fileyard/internal/index"
	"github.com/greenlogles/fileyard/internal/notify"
	"github.com/greenlogles/fileyard/internal/share"
	"github.com/greenlogles/fileyard/internal/space"
)

// Every action the admin panel offers as a filter must actually be written.
// These were defined, and filterable, long before anything recorded them, so
// an admin looking for "who published this folder" found an empty log.
func TestShareAndAdminActionsAreAudited(t *testing.T) {
	ctx := context.Background()
	d := dbtest.Open(t)
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	as := auth.NewService(d)
	admin, err := as.CreateUser(ctx, "admin@example.com", "password123", "Admin", true)
	if err != nil {
		t.Fatal(err)
	}
	bob, err := as.CreateUser(ctx, "bob@example.com", "password123", "Bob", false)
	if err != nil {
		t.Fatal(err)
	}
	spaces := space.NewService(d, filepath.Join(t.TempDir(), "spaces"))
	idx := index.NewScanner(d, spaces, log)
	fileSvc := files.NewService(spaces, idx, 0)
	logger := audit.New(d, log)
	h := New(Deps{
		Config: config.Config{BaseURL: "https://files.example.com"},
		Log:    log, Auth: as, Spaces: spaces, Files: fileSvc, Index: idx,
		Links:  share.NewService(d, spaces),
		Notify: notify.NewService(d, nil, "https://files.example.com", log),
		Audit:  logger,
		UI:     http.NotFoundHandler(),
	}).Handler()

	sessTok, sess, err := as.CreateSession(ctx, admin.ID, "test", "127.0.0.1")
	if err != nil {
		t.Fatal(err)
	}
	do := func(method, path, body string) map[string]any {
		t.Helper()
		r := httptest.NewRequest(method, path, strings.NewReader(body))
		r.AddCookie(&http.Cookie{Name: sessionCookie, Value: sessTok})
		r.Header.Set(csrfHeader, sess.CSRFToken)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code >= 300 {
			t.Fatalf("%s %s = %d, body %s", method, path, w.Code, w.Body.String())
		}
		out := map[string]any{}
		_ = json.Unmarshal(w.Body.Bytes(), &out)
		return out
	}

	sp := do(http.MethodPost, "/api/spaces", `{"name":"Family"}`)
	spaceID := sp["id"].(string)
	do(http.MethodPost, "/api/spaces/"+spaceID+"/folder?path=docs", "")

	do(http.MethodPost, "/api/spaces/"+spaceID+"/members", `{"email":"bob@example.com","role":"viewer"}`)
	do(http.MethodDelete, "/api/spaces/"+spaceID+"/members/"+bob.ID, "")

	g := do(http.MethodPost, "/api/spaces/"+spaceID+"/grants", `{"path":"docs","email":"bob@example.com","role":"editor"}`)
	do(http.MethodDelete, "/api/grants/"+g["id"].(string), "")

	l := do(http.MethodPost, "/api/spaces/"+spaceID+"/links", `{"path":"docs","password":"hunter22","maxDownloads":3}`)
	linkID := l["link"].(map[string]any)["id"].(string)
	do(http.MethodDelete, "/api/links/"+linkID, "")

	tok := do(http.MethodPost, "/api/me/tokens", `{"name":"laptop"}`)
	do(http.MethodDelete, "/api/me/tokens/"+tok["token"].(map[string]any)["id"].(string), "")

	do(http.MethodPost, "/api/admin/users/"+bob.ID+"/admin", `{"isAdmin":true}`)
	do(http.MethodPost, "/api/admin/users/"+bob.ID+"/admin", `{"isAdmin":false}`)
	do(http.MethodPost, "/api/admin/users/"+bob.ID+"/disabled", `{"disabled":true}`)
	do(http.MethodPost, "/api/admin/users/"+bob.ID+"/disabled", `{"disabled":false}`)
	do(http.MethodDelete, "/api/admin/users/"+bob.ID, "")
	do(http.MethodDelete, "/api/spaces/"+spaceID, "")
	do(http.MethodPost, "/api/auth/logout", "")

	entries, err := logger.List(ctx, audit.Query{Limit: 1000})
	if err != nil {
		t.Fatal(err)
	}
	got := map[audit.Action]audit.Entry{}
	for _, e := range entries {
		got[e.Action] = e
	}

	tests := []struct {
		action      audit.Action
		path        string
		detail      string
		wantSpaceID bool
	}{
		{audit.ActionSpaceCreated, "", "Family", true},
		{audit.ActionMemberAdded, "", "bob@example.com as viewer", true},
		{audit.ActionMemberRemoved, "", "bob@example.com", true},
		{audit.ActionGrantAdded, "docs", "bob@example.com as editor", true},
		{audit.ActionGrantRemoved, "docs", "bob@example.com", true},
		{audit.ActionLinkCreated, "docs", "read, password, max 3 downloads", true},
		{audit.ActionLinkRevoked, "docs", "read", true},
		{audit.ActionTokenCreated, "", "laptop (files:read files:write shares:write)", false},
		{audit.ActionTokenRevoked, "", "", false},
		{audit.ActionAdminGranted, "", "bob@example.com", false},
		{audit.ActionAdminRevoked, "", "bob@example.com", false},
		{audit.ActionUserDisabled, "", "bob@example.com", false},
		{audit.ActionUserEnabled, "", "bob@example.com", false},
		{audit.ActionUserDeleted, "", "bob@example.com", false},
		{audit.ActionSpaceDeleted, "", "Family", true},
		{audit.ActionLogout, "", "", false},
	}
	for _, tt := range tests {
		t.Run(string(tt.action), func(t *testing.T) {
			e, ok := got[tt.action]
			if !ok {
				t.Fatalf("no %s entry", tt.action)
			}
			if e.UserID != admin.ID {
				t.Errorf("user = %q, want the admin who acted", e.UserID)
			}
			if tt.wantSpaceID && e.SpaceID != spaceID {
				t.Errorf("space = %q, want %q", e.SpaceID, spaceID)
			}
			if e.Path != tt.path {
				t.Errorf("path = %q, want %q", e.Path, tt.path)
			}
			if tt.detail != "" && e.Detail != tt.detail {
				t.Errorf("detail = %q, want %q", e.Detail, tt.detail)
			}
			if strings.Contains(e.Detail, "hunter22") {
				t.Error("a link password reached the audit log")
			}
		})
	}
}
