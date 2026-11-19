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
	"github.com/greenlogles/fileyard/internal/space"
)

func TestFirstAdminSetupRequiresOperatorToken(t *testing.T) {
	database := dbtest.Open(t)
	authSvc := auth.NewService(database)
	spaces := space.NewService(database, filepath.Join(t.TempDir(), "spaces"))
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	server := New(Deps{
		Config: config.Config{SetupToken: "correct-horse-battery-staple"},
		Log:    log, Auth: authSvc, Spaces: spaces, UI: http.NotFoundHandler(),
	}).Handler()

	post := func(body string) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(http.MethodPost, "/api/auth/setup", strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		res := httptest.NewRecorder()
		server.ServeHTTP(res, req)
		return res
	}

	bad := post(`{"email":"attacker@example.com","password":"password123","setupToken":"wrong"}`)
	if bad.Code != http.StatusForbidden {
		t.Fatalf("setup with wrong token = %d, body %s", bad.Code, bad.Body.String())
	}
	if n, err := authSvc.CountUsers(context.Background()); err != nil || n != 0 {
		t.Fatalf("wrong token created %d users (err %v)", n, err)
	}

	good := post(`{"email":"owner@example.com","password":"password123","setupToken":"correct-horse-battery-staple"}`)
	if good.Code != http.StatusCreated {
		t.Fatalf("setup with operator token = %d, body %s", good.Code, good.Body.String())
	}

	again := post(`{"email":"second@example.com","password":"password123","setupToken":"correct-horse-battery-staple"}`)
	if again.Code != http.StatusForbidden {
		t.Fatalf("second setup = %d, body %s", again.Code, again.Body.String())
	}
}

func TestBrowserSetupIsDisabledWithoutAToken(t *testing.T) {
	database := dbtest.Open(t)
	authSvc := auth.NewService(database)
	spaces := space.NewService(database, filepath.Join(t.TempDir(), "spaces"))
	server := New(Deps{
		Config: config.Config{}, Auth: authSvc, Spaces: spaces,
		Log: slog.New(slog.NewTextHandler(io.Discard, nil)), UI: http.NotFoundHandler(),
	}).Handler()
	req := httptest.NewRequest(http.MethodPost, "/api/auth/setup", strings.NewReader(
		`{"email":"attacker@example.com","password":"password123"}`))
	req.Header.Set("Content-Type", "application/json")
	res := httptest.NewRecorder()
	server.ServeHTTP(res, req)
	if res.Code != http.StatusForbidden {
		t.Fatalf("setup without configured token = %d, body %s", res.Code, res.Body.String())
	}
}
