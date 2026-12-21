package httpapi

import (
	"context"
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
	"github.com/greenlogles/fileyard/internal/backup"
	"github.com/greenlogles/fileyard/internal/dbtest"
	"github.com/greenlogles/fileyard/internal/secret"
	"github.com/greenlogles/fileyard/internal/space"
)

// Who may see what about backups. The restic side is covered in
// internal/backup; a script stands in for the binary here because only the
// routes and what they reveal are under test.
func TestBackupAccess(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	bin := filepath.Join(dir, "restic")
	// Answers "no repository" to everything but the version and init.
	if err := os.WriteFile(bin, []byte("#!/bin/sh\ncase \"$*\" in version) echo 'restic 0.20.0 fake';; *init*) ;; *) exit 10;; esac\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	d := dbtest.Open(t)
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	as := auth.NewService(d)
	spaces := space.NewService(d, filepath.Join(dir, "spaces"))
	box, err := secret.Load(dir, "")
	if err != nil {
		t.Fatal(err)
	}
	h := New(Deps{
		Log: log, Auth: as, Spaces: spaces, Audit: audit.New(d, log), UI: http.NotFoundHandler(),
		Backup: backup.New(d, spaces, box, backup.Config{Restic: bin, CacheDir: filepath.Join(dir, "cache")}, log),
	}).Handler()

	user := func(email string, admin bool) (*auth.User, session) {
		u, err := as.CreateUser(ctx, email, "password123", email, admin)
		if err != nil {
			t.Fatal(err)
		}
		tok, sess, err := as.CreateSession(ctx, u.ID, "test", "127.0.0.1")
		if err != nil {
			t.Fatal(err)
		}
		return u, session{tok, sess.CSRFToken}
	}
	_, admin := user("admin@example.com", true)
	owner, ownerS := user("owner@example.com", false)
	viewer, viewerS := user("viewer@example.com", false)
	sp, err := spaces.Create(ctx, "Family", owner.ID, false)
	if err != nil {
		t.Fatal(err)
	}
	if err := spaces.AddMember(ctx, sp.ID, viewer.ID, space.RoleViewer); err != nil {
		t.Fatal(err)
	}
	do := func(s session, method, path, body string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(method, path, strings.NewReader(body))
		r.AddCookie(&http.Cookie{Name: sessionCookie, Value: s.token})
		r.Header.Set(csrfHeader, s.csrf)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w
	}

	w := do(admin, "POST", "/api/admin/backup/profiles", `{
		"settings":{"name":"Offsite","enabled":true,"everyHours":24,"atMinute":60,"keepDaily":7,"purge":true},
		"destination":{"kind":"rest","endpoint":"http://buddy:8000/me","username":"me","secret":"s3cr3t-value"}}`)
	if w.Code != http.StatusCreated {
		t.Fatalf("create = %d, body %s", w.Code, w.Body)
	}
	if strings.Contains(w.Body.String(), "s3cr3t-value") {
		t.Error("the answer to create carries the destination's password")
	}
	all, err := as.ListUsers(ctx)
	if err != nil || len(all) != 3 {
		t.Fatal(err)
	}
	var profileID string
	if err := d.QueryRowContext(ctx, `SELECT id FROM backup_profiles`).Scan(&profileID); err != nil {
		t.Fatal(err)
	}
	w = do(admin, "PUT", "/api/admin/backup/profiles/"+profileID+"/spaces", `{"spaceIds":["`+sp.ID+`"]}`)
	if w.Code != http.StatusOK {
		t.Fatalf("assign = %d, body %s", w.Code, w.Body)
	}
	if w = do(admin, "POST", "/api/admin/backup/profiles/"+profileID+"/run", ""); w.Code != http.StatusConflict {
		t.Errorf("run before the key is confirmed = %d, want 409", w.Code)
	}

	w = do(admin, "GET", "/api/admin/backup", "")
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d, body %s", w.Code, w.Body)
	}
	for _, leak := range []string{"s3cr3t-value", `"key"`, `"secret"`} {
		if strings.Contains(w.Body.String(), leak) {
			t.Errorf("the status contains %s", leak)
		}
	}

	if w = do(ownerS, "GET", "/api/admin/backup", ""); w.Code != http.StatusNotFound {
		t.Errorf("a non-admin got %d from the admin status, want 404", w.Code)
	}
	w = do(ownerS, "GET", "/api/spaces/"+sp.ID+"/backup", "")
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "Offsite") {
		t.Errorf("the owner got %d, body %s", w.Code, w.Body)
	}
	if strings.Contains(w.Body.String(), "buddy") {
		t.Error("a manager was told where backups go")
	}
	if w = do(viewerS, "GET", "/api/spaces/"+sp.ID+"/backup", ""); w.Code != http.StatusForbidden {
		t.Errorf("a viewer got %d, want 403", w.Code)
	}
	for _, c := range [][2]string{
		{"GET", "/snapshots"}, {"GET", "/files?profile=x&snapshot=y"}, {"POST", "/restore"}, {"DELETE", "/restore"},
	} {
		path := "/api/spaces/" + sp.ID + "/backup" + c[1]
		if w = do(viewerS, c[0], path, "{}"); w.Code != http.StatusForbidden {
			t.Errorf("%s %s for a viewer = %d, want 403", c[0], c[1], w.Code)
		}
		// Administering the server is not a right to read the files.
		if w = do(admin, c[0], path, "{}"); w.Code == http.StatusOK || w.Code == http.StatusAccepted {
			t.Errorf("%s %s for an admin who is not a member = %d", c[0], c[1], w.Code)
		}
		if _, ok := tokenScopeFor(httptest.NewRequest(c[0], path, nil)); ok {
			t.Errorf("an app token reaches %s %s", c[0], c[1])
		}
	}
	if _, ok := tokenScopeFor(httptest.NewRequest("GET", "/api/spaces/"+sp.ID+"/snapshots/backup/files", nil)); !ok {
		t.Error("a ZFS snapshot named backup is closed to tokens")
	}
	if _, ok := tokenScopeFor(httptest.NewRequest("GET", "/api/spaces/"+sp.ID+"/backup", nil)); ok {
		t.Error("an app token can read backup status")
	}
}
