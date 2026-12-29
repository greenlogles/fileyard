package httpapi

import (
	"context"
	"errors"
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
	"github.com/greenlogles/fileyard/internal/notify"
	"github.com/greenlogles/fileyard/internal/share"
	"github.com/greenlogles/fileyard/internal/space"
)

func TestPublicPasswordIsExchangedForCookieAndNeverReadFromQuery(t *testing.T) {
	ctx := context.Background()
	database := dbtest.Open(t)
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	authService := auth.NewService(database)
	user, err := authService.CreateUser(ctx, "owner@example.test", "password123", "Owner", false)
	if err != nil {
		t.Fatal(err)
	}
	spaces := space.NewService(database, filepath.Join(t.TempDir(), "spaces"))
	sp, err := spaces.Create(ctx, "Private", user.ID, true)
	if err != nil {
		t.Fatal(err)
	}
	scanner := index.NewScanner(database, spaces, logger)
	fileService := files.NewService(spaces, scanner, 0)
	if _, err := fileService.Write(ctx, sp.ID, "secret.txt", strings.NewReader("private bytes"), ""); err != nil {
		t.Fatal(err)
	}
	links := share.NewService(database, spaces)
	link, err := links.Create(ctx, sp.ID, "secret.txt", user.ID, share.Options{Password: "open sesame"})
	if err != nil {
		t.Fatal(err)
	}
	other, err := links.Create(ctx, sp.ID, "secret.txt", user.ID, share.Options{Password: "open sesame"})
	if err != nil {
		t.Fatal(err)
	}

	server := New(Deps{
		Config: config.Config{}, Log: logger, Auth: authService, Spaces: spaces,
		Files: fileService, Index: scanner, Links: links, UI: http.NotFoundHandler(),
	})
	handler := server.Handler()

	login := httptest.NewRequest(http.MethodPost, "/api/public/"+link.Token,
		strings.NewReader(`{"password":"open sesame"}`))
	login.Header.Set("Content-Type", "application/json")
	login.Header.Set("X-Forwarded-Proto", "https")
	loginResponse := httptest.NewRecorder()
	handler.ServeHTTP(loginResponse, login)
	if loginResponse.Code != http.StatusOK {
		t.Fatalf("password exchange status = %d, body = %s", loginResponse.Code, loginResponse.Body.String())
	}
	cookies := loginResponse.Result().Cookies()
	if len(cookies) != 1 {
		t.Fatalf("password exchange set %d cookies, want 1", len(cookies))
	}
	grant := cookies[0]
	if grant.Name != shareAccessCookie || !grant.HttpOnly || !grant.Secure {
		t.Fatalf("grant cookie = %#v, want secure HttpOnly %q", grant, shareAccessCookie)
	}
	if grant.Path != "/api/public/"+link.Token {
		t.Fatalf("grant cookie path = %q", grant.Path)
	}
	if strings.Contains(grant.Value, "open") || strings.Contains(grant.Value, "sesame") {
		t.Fatal("grant cookie contains the share password")
	}

	// Old clients must not be allowed to keep leaking the password into logs by
	// placing it in the URL. A cookie or X-Share-Password header is required.
	queryRequest := httptest.NewRequest(http.MethodGet,
		"/api/public/"+link.Token+"/download?password=open%20sesame", nil)
	queryResponse := httptest.NewRecorder()
	handler.ServeHTTP(queryResponse, queryRequest)
	if queryResponse.Code != http.StatusUnauthorized {
		t.Fatalf("query password status = %d, want 401", queryResponse.Code)
	}

	download := httptest.NewRequest(http.MethodGet, "/api/public/"+link.Token+"/download", nil)
	download.AddCookie(grant)
	downloadResponse := httptest.NewRecorder()
	handler.ServeHTTP(downloadResponse, download)
	if downloadResponse.Code != http.StatusOK || downloadResponse.Body.String() != "private bytes" {
		t.Fatalf("cookie download status = %d, body = %q", downloadResponse.Code, downloadResponse.Body.String())
	}

	wrongLink := httptest.NewRequest(http.MethodGet, "/api/public/"+other.Token+"/download", nil)
	wrongLink.AddCookie(grant)
	wrongLinkResponse := httptest.NewRecorder()
	handler.ServeHTTP(wrongLinkResponse, wrongLink)
	if wrongLinkResponse.Code != http.StatusUnauthorized {
		t.Fatalf("grant reused for another link status = %d, want 401", wrongLinkResponse.Code)
	}
}

type publicDropFixture struct {
	h       http.Handler
	files   *files.Service
	spaceID string
	token   string
}

func newPublicDropFixture(t *testing.T, limit int64) *publicDropFixture {
	t.Helper()
	ctx := context.Background()
	database := dbtest.Open(t)
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	authService := auth.NewService(database)
	user, err := authService.CreateUser(ctx, "drop-owner@example.test", "password123", "Owner", false)
	if err != nil {
		t.Fatal(err)
	}
	spaces := space.NewService(database, filepath.Join(t.TempDir(), "spaces"))
	sp, err := spaces.Create(ctx, "Drop", user.ID, true)
	if err != nil {
		t.Fatal(err)
	}
	scanner := index.NewScanner(database, spaces, logger)
	fileService := files.NewService(spaces, scanner, 0)
	if _, err := fileService.Mkdir(ctx, sp.ID, "Inbox"); err != nil {
		t.Fatal(err)
	}
	links := share.NewService(database, spaces)
	link, err := links.Create(ctx, sp.ID, "Inbox", user.ID, share.Options{Mode: share.ModeDrop})
	if err != nil {
		t.Fatal(err)
	}
	notifications := notify.NewService(database, nil, "", logger)
	server := New(Deps{
		Config: config.Config{PublicUploadMaxBytes: limit}, Log: logger,
		Auth: authService, Spaces: spaces, Files: fileService, Index: scanner,
		Links: links, Notify: notifications, UI: http.NotFoundHandler(),
	})
	return &publicDropFixture{h: server.Handler(), files: fileService, spaceID: sp.ID, token: link.Token}
}

func (f *publicDropFixture) upload(t *testing.T, name, body string) *httptest.ResponseRecorder {
	t.Helper()
	request := httptest.NewRequest(http.MethodPost,
		"/api/public/"+f.token+"/upload?name="+name, strings.NewReader(body))
	response := httptest.NewRecorder()
	f.h.ServeHTTP(response, request)
	return response
}

func (f *publicDropFixture) read(t *testing.T, name string) string {
	t.Helper()
	r, _, err := f.files.Open(context.Background(), f.spaceID, "Inbox/"+name, 0, -1)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	b, err := io.ReadAll(r)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestPublicDropUploadLimitAbortsTheFile(t *testing.T) {
	f := newPublicDropFixture(t, 4)
	response := f.upload(t, "large.txt", "12345")
	if response.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("oversized upload status = %d, body = %s", response.Code, response.Body.String())
	}
	if _, err := f.files.Stat(context.Background(), f.spaceID, "Inbox/large.txt"); !errors.Is(err, files.ErrNotFound) {
		t.Fatalf("oversized upload left a visible file: %v", err)
	}
}

func TestPublicDropNeverOverwritesARepeatedName(t *testing.T) {
	f := newPublicDropFixture(t, 1024)
	for _, body := range []string{"first", "second"} {
		response := f.upload(t, "scan.txt", body)
		if response.Code != http.StatusCreated {
			t.Fatalf("upload %q status = %d, body = %s", body, response.Code, response.Body.String())
		}
	}
	if got := f.read(t, "scan.txt"); got != "first" {
		t.Fatalf("original upload = %q, want first", got)
	}
	if got := f.read(t, "scan (2).txt"); got != "second" {
		t.Fatalf("renamed upload = %q, want second", got)
	}
}

func TestPublicResponsesHidePathsAboveTheShare(t *testing.T) {
	ctx := context.Background()
	database := dbtest.Open(t)
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	authService := auth.NewService(database)
	user, err := authService.CreateUser(ctx, "owner@example.test", "password123", "Owner", false)
	if err != nil {
		t.Fatal(err)
	}
	spaces := space.NewService(database, filepath.Join(t.TempDir(), "spaces"))
	sp, err := spaces.Create(ctx, "Private", user.ID, true)
	if err != nil {
		t.Fatal(err)
	}
	scanner := index.NewScanner(database, spaces, logger)
	fileService := files.NewService(spaces, scanner, 0)
	for _, dir := range []string{"hidden", "hidden/shared", "hidden/shared/sub"} {
		if _, err := fileService.Mkdir(ctx, sp.ID, dir); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := fileService.Write(ctx, sp.ID, "hidden/shared/sub/a.txt", strings.NewReader("a"), ""); err != nil {
		t.Fatal(err)
	}
	links := share.NewService(database, spaces)
	server := New(Deps{
		Config: config.Config{}, Log: logger, Auth: authService, Spaces: spaces,
		Files: fileService, Index: scanner, Links: links, UI: http.NotFoundHandler(),
	})
	handler := server.Handler()

	tests := []struct {
		name, shared, suffix, body, want string
	}{
		{"file info", "hidden/shared/sub/a.txt", "", "", `"path":""`},
		{"folder info", "hidden/shared", "", "", `"path":""`},
		{"folder root listing", "hidden/shared", "/list", "", `"path":"sub"`},
		{"subfolder listing", "hidden/shared", "/list", `{"path":"sub"}`, `"path":"sub/a.txt"`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			link, err := links.Create(ctx, sp.ID, tt.shared, user.ID, share.Options{})
			if err != nil {
				t.Fatal(err)
			}
			req := httptest.NewRequest(http.MethodPost, "/api/public/"+link.Token+tt.suffix, strings.NewReader(tt.body))
			req.Header.Set("Content-Type", "application/json")
			rec := httptest.NewRecorder()
			handler.ServeHTTP(rec, req)
			if rec.Code != http.StatusOK {
				t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
			}
			if body := rec.Body.String(); strings.Contains(body, "hidden") || !strings.Contains(body, tt.want) {
				t.Fatalf("body = %s, want %s and no parent folders", body, tt.want)
			}
		})
	}
}

func TestDownloadLimitCountsOncePerVisitorPerFile(t *testing.T) {
	ctx := context.Background()
	database := dbtest.Open(t)
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	authService := auth.NewService(database)
	user, err := authService.CreateUser(ctx, "owner@example.test", "password123", "Owner", false)
	if err != nil {
		t.Fatal(err)
	}
	spaces := space.NewService(database, filepath.Join(t.TempDir(), "spaces"))
	sp, err := spaces.Create(ctx, "Private", user.ID, true)
	if err != nil {
		t.Fatal(err)
	}
	scanner := index.NewScanner(database, spaces, logger)
	fileService := files.NewService(spaces, scanner, 0)
	if _, err := fileService.Mkdir(ctx, sp.ID, "d"); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"d/a.txt", "d/b.txt"} {
		if _, err := fileService.Write(ctx, sp.ID, name, strings.NewReader("0123456789"), ""); err != nil {
			t.Fatal(err)
		}
	}
	links := share.NewService(database, spaces)
	server := New(Deps{
		Config: config.Config{}, Log: logger, Auth: authService, Spaces: spaces,
		Files: fileService, Index: scanner, Links: links, UI: http.NotFoundHandler(),
	})
	handler := server.Handler()

	one := 1
	link, err := links.Create(ctx, sp.ID, "d", user.ID, share.Options{MaxDownloads: &one, Password: "open sesame"})
	if err != nil {
		t.Fatal(err)
	}
	get := func(file, rang, password string, cookie *http.Cookie) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodGet, "/api/public/"+link.Token+"/download?path="+file, nil)
		if rang != "" {
			req.Header.Set("Range", rang)
		}
		if password != "" {
			req.Header.Set("X-Share-Password", password)
		}
		if cookie != nil {
			req.AddCookie(cookie)
		}
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		return rec
	}

	first := get("a.txt", "bytes=0-3", "open sesame", nil)
	if first.Code != http.StatusPartialContent {
		t.Fatalf("first request = %d", first.Code)
	}
	visitorOf := func(rec *httptest.ResponseRecorder) *http.Cookie {
		for _, c := range rec.Result().Cookies() {
			if c.Name == visitorCookie {
				return c
			}
		}
		t.Fatal("no visitor cookie")
		return nil
	}
	visitor := visitorOf(first)

	// The limit of one is now reached, and only this visitor's file gets past it.
	if rec := get("a.txt", "bytes=4-", "", visitor); rec.Code != http.StatusPartialContent || rec.Body.String() != "456789" {
		t.Fatalf("later range = %d %q", rec.Code, rec.Body.String())
	}
	if rec := get("b.txt", "", "open sesame", visitor); rec.Code != http.StatusGone {
		t.Fatalf("another file = %d, want 410", rec.Code)
	}
	if rec := get("a.txt", "", "open sesame", nil); rec.Code != http.StatusGone {
		t.Fatalf("another visitor = %d, want 410", rec.Code)
	}

	// 10 of the 50 bytes are spent; four whole copies use up the rest.
	for i := range 4 {
		if rec := get("a.txt", "", "", visitor); rec.Body.String() != "0123456789" {
			t.Fatalf("repeat %d = %d %q", i, rec.Code, rec.Body.String())
		}
	}
	if rec := get("a.txt", "", "open sesame", visitor); rec.Code != http.StatusGone {
		t.Fatalf("spent pass = %d, want 410", rec.Code)
	}

	all, err := links.ListForSpace(ctx, sp.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(all) != 1 || all[0].DownloadCount != 1 {
		t.Fatalf("links = %+v, want one counted download", all)
	}

	// Revocation is not something a pass outlives.
	fresh, err := links.Create(ctx, sp.ID, "d", user.ID, share.Options{})
	if err != nil {
		t.Fatal(err)
	}
	link = fresh
	visitor = visitorOf(get("a.txt", "", "", nil))
	if err := links.Delete(ctx, fresh.ID); err != nil {
		t.Fatal(err)
	}
	if rec := get("a.txt", "", "", visitor); rec.Code == http.StatusOK {
		t.Fatal("a pass outlived its link")
	}
}
