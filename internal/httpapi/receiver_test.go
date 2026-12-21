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
	"github.com/greenlogles/fileyard/internal/dbtest"
	"github.com/greenlogles/fileyard/internal/receiver"
	"github.com/greenlogles/fileyard/internal/space"
)

// Slot credentials open one slot and nothing else, and are shown once.
func TestBackupSlotAccess(t *testing.T) {
	ctx := context.Background()
	d := dbtest.Open(t)
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	as := auth.NewService(d)
	h := New(Deps{
		Log: log, Auth: as, Audit: audit.New(d, log), UI: http.NotFoundHandler(),
		Spaces:   space.NewService(d, filepath.Join(t.TempDir(), "spaces")),
		Receiver: receiver.New(d, filepath.Join(t.TempDir(), "received"), func() (int64, error) { return 1 << 40, nil }, log),
	}).Handler()
	login := func(email string, admin bool) session {
		u, err := as.CreateUser(ctx, email, "password123", email, admin)
		if err != nil {
			t.Fatal(err)
		}
		tok, sess, err := as.CreateSession(ctx, u.ID, "test", "127.0.0.1")
		if err != nil {
			t.Fatal(err)
		}
		return session{tok, sess.CSRFToken}
	}
	admin, user := login("admin@example.com", true), login("user@example.com", false)
	do := func(s session, method, path, body string, basic ...string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(method, path, strings.NewReader(body))
		if s.token != "" {
			r.AddCookie(&http.Cookie{Name: sessionCookie, Value: s.token})
			r.Header.Set(csrfHeader, s.csrf)
		}
		if len(basic) == 2 {
			r.SetBasicAuth(basic[0], basic[1])
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w
	}

	const good = `{"name":"Alex","limitBytes":1000000,"holdDays":30,"address":"http://me.tailnet.ts.net:8080/"}`
	if w := do(user, "POST", "/api/admin/backup/slots", good); w.Code != http.StatusNotFound {
		t.Errorf("a non-admin created a slot: %d", w.Code)
	}
	if w := do(admin, "POST", "/api/admin/backup/slots", strings.Replace(good, "http://me", "me", 1)); w.Code != http.StatusBadRequest {
		t.Errorf("an address without http:// = %d, want 400", w.Code)
	}
	w := do(admin, "POST", "/api/admin/backup/slots", good)
	if w.Code != http.StatusCreated {
		t.Fatalf("create = %d, body %s", w.Code, w.Body)
	}
	var made struct {
		Slot    struct{ ID string }
		Pairing struct{ Repository, Username, Password string }
	}
	if err := json.Unmarshal(w.Body.Bytes(), &made); err != nil {
		t.Fatal(err)
	}
	if want := "rest:http://me.tailnet.ts.net:8080/restic/" + made.Slot.ID + "/"; made.Pairing.Repository != want {
		t.Errorf("repository = %q, want %q", made.Pairing.Repository, want)
	}
	if w = do(admin, "GET", "/api/admin/backup/slots", ""); strings.Contains(w.Body.String(), made.Pairing.Password) {
		t.Error("the list shows the password again")
	}

	path := "/restic/" + made.Slot.ID + "/"
	creds := []string{made.Pairing.Username, made.Pairing.Password}
	if w = do(session{}, "POST", path+"?create=true", "", creds...); w.Code != http.StatusOK {
		t.Errorf("slot credentials on the slot = %d, want 200", w.Code)
	}
	if w = do(admin, "GET", path+"config", ""); w.Code != http.StatusUnauthorized {
		t.Errorf("a browser session on a slot = %d, want 401", w.Code)
	}
	if w = do(session{}, "GET", "/api/me", "", creds...); w.Code != http.StatusUnauthorized {
		t.Errorf("slot credentials on the API = %d, want 401", w.Code)
	}
}
