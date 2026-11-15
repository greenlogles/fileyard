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

func TestTransferSpaceOwnership(t *testing.T) {
	ctx := context.Background()
	d := dbtest.Open(t)
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	as := auth.NewService(d)
	users := map[string]*auth.User{}
	for _, name := range []string{"alice", "bob", "carol", "dave", "admin"} {
		u, err := as.CreateUser(ctx, name+"@example.com", "password123", name, name == "admin")
		if err != nil {
			t.Fatal(err)
		}
		users[name] = u
	}
	spaces := space.NewService(d, filepath.Join(t.TempDir(), "spaces"))
	idx := index.NewScanner(d, spaces, log)
	logger := audit.New(d, log)
	notes := notify.NewService(d, nil, "https://files.example.com", log)
	h := New(Deps{
		Config: config.Config{BaseURL: "https://files.example.com"},
		Log:    log, Auth: as, Spaces: spaces, Files: files.NewService(spaces, idx, 0), Index: idx,
		Links:  share.NewService(d, spaces),
		Notify: notes, Audit: logger,
		UI: http.NotFoundHandler(),
	}).Handler()

	// alice owns Family; bob manages it; carol views it; dave is outside.
	family, err := spaces.Create(ctx, "Family", users["alice"].ID, false)
	if err != nil {
		t.Fatal(err)
	}
	personal, err := spaces.Create(ctx, "Alice", users["alice"].ID, true)
	if err != nil {
		t.Fatal(err)
	}
	if err := spaces.AddMember(ctx, family.ID, users["bob"].ID, space.RoleManager); err != nil {
		t.Fatal(err)
	}
	if err := spaces.AddMember(ctx, family.ID, users["carol"].ID, space.RoleViewer); err != nil {
		t.Fatal(err)
	}

	as_ := func(name, spaceID, to string) int {
		t.Helper()
		tok, sess, err := as.CreateSession(ctx, users[name].ID, "test", "127.0.0.1")
		if err != nil {
			t.Fatal(err)
		}
		r := httptest.NewRequest(http.MethodPut, "/api/spaces/"+spaceID+"/owner",
			strings.NewReader(`{"userId":"`+users[to].ID+`"}`))
		r.AddCookie(&http.Cookie{Name: sessionCookie, Value: tok})
		r.Header.Set(csrfHeader, sess.CSRFToken)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w.Code
	}
	owner := func() string {
		t.Helper()
		sp, err := spaces.Get(ctx, family.ID)
		if err != nil {
			t.Fatal(err)
		}
		return sp.OwnerID
	}

	steps := []struct {
		name      string
		caller    string
		spaceID   string
		to        string
		wantCode  int
		wantOwner string
	}{
		{"outsider is refused", "dave", family.ID, "dave", http.StatusForbidden, "alice"},
		{"a manager cannot give it away", "bob", family.ID, "bob", http.StatusForbidden, "alice"},
		{"owner cannot hand it to a non-member", "alice", family.ID, "dave", http.StatusConflict, "alice"},
		{"personal space stays put", "alice", personal.ID, "bob", http.StatusConflict, "alice"},
		{"owner hands it to a viewer", "alice", family.ID, "carol", http.StatusOK, "carol"},
		{"previous owner is now just a manager", "alice", family.ID, "alice", http.StatusForbidden, "carol"},
		{"admin rescues it to anyone", "admin", family.ID, "dave", http.StatusOK, "dave"},
	}
	for _, st := range steps {
		if code := as_(st.caller, st.spaceID, st.to); code != st.wantCode {
			t.Errorf("%s: status %d, want %d", st.name, code, st.wantCode)
		}
		if got := owner(); got != users[st.wantOwner].ID {
			t.Errorf("%s: owner is %s, want %s", st.name, got, st.wantOwner)
		}
	}

	entries, err := logger.List(ctx, audit.Query{Action: audit.ActionSpaceTransferred})
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 2 {
		t.Fatalf("audit entries = %d, want 2: %+v", len(entries), entries)
	}
	if want := "Family: carol@example.com -> dave@example.com"; entries[0].Detail != want {
		t.Errorf("newest audit detail = %q, want %q", entries[0].Detail, want)
	}
	for _, name := range []string{"carol", "dave"} {
		list, err := notes.List(ctx, users[name].ID, 10)
		if err != nil {
			t.Fatal(err)
		}
		if len(list) == 0 || list[0].Kind != notify.KindSpaceOwner {
			t.Errorf("%s was not told they own the space: %+v", name, list)
		}
	}
}

// Changing ownership moves quota and deletion rights, so a leaked device
// token must not be able to do it, whatever its scopes.
func TestTransferSpaceRefusesAppTokens(t *testing.T) {
	ctx := context.Background()
	d := dbtest.Open(t)
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	as := auth.NewService(d)
	alice, _ := as.CreateUser(ctx, "alice@example.com", "password123", "Alice", false)
	bob, _ := as.CreateUser(ctx, "bob@example.com", "password123", "Bob", false)
	spaces := space.NewService(d, filepath.Join(t.TempDir(), "spaces"))
	idx := index.NewScanner(d, spaces, log)
	h := New(Deps{
		Log: log, Auth: as, Spaces: spaces, Files: files.NewService(spaces, idx, 0), Index: idx,
		Links: share.NewService(d, spaces), Notify: notify.NewService(d, nil, "", log),
		Audit: audit.New(d, log), UI: http.NotFoundHandler(),
	}).Handler()
	family, _ := spaces.Create(ctx, "Family", alice.ID, false)
	_ = spaces.AddMember(ctx, family.ID, bob.ID, space.RoleViewer)

	tok, err := as.CreateAppTokenScoped(ctx, alice.ID, "laptop", 0,
		[]string{auth.ScopeFilesRead, auth.ScopeFilesWrite, auth.ScopeSharesWrite})
	if err != nil {
		t.Fatal(err)
	}
	r := httptest.NewRequest(http.MethodPut, "/api/spaces/"+family.ID+"/owner",
		strings.NewReader(`{"userId":"`+bob.ID+`"}`))
	r.Header.Set("Authorization", "Bearer "+tok.Token)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if w.Code < 400 {
		t.Fatalf("app token transferred a space: %d", w.Code)
	}
	if sp, _ := spaces.Get(ctx, family.ID); sp.OwnerID != alice.ID {
		t.Fatal("owner changed through an app token")
	}
}
