package mcpserver

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/greenlogles/fileyard/internal/auth"
	"github.com/greenlogles/fileyard/internal/content"
	"github.com/greenlogles/fileyard/internal/dbtest"
	"github.com/greenlogles/fileyard/internal/files"
	"github.com/greenlogles/fileyard/internal/index"
	"github.com/greenlogles/fileyard/internal/mcpauth"
	"github.com/greenlogles/fileyard/internal/space"
)

func TestBinaryFileTransfers(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	database := dbtest.Open(t)
	authSvc := auth.NewService(database)
	user, err := authSvc.CreateUser(ctx, "binary@example.com", "password123", "Binary", false)
	if err != nil {
		t.Fatal(err)
	}
	collaborator, err := authSvc.CreateUser(ctx, "collaborator@example.com", "password123", "Collaborator", false)
	if err != nil {
		t.Fatal(err)
	}
	spaces := space.NewService(database, filepath.Join(t.TempDir(), "spaces"))
	sp, err := spaces.Create(ctx, "Media", user.ID, false)
	if err != nil {
		t.Fatal(err)
	}
	other, err := spaces.Create(ctx, "Private", user.ID, false)
	if err != nil {
		t.Fatal(err)
	}
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	idx := index.NewScanner(database, spaces, log)
	fileSvc := files.NewService(spaces, idx, 0)
	trash := files.NewTrashService(fileSvc, database, time.Hour)
	contentSvc := content.New(database, fileSvc, idx, content.Config{Workers: 1, MaxFileBytes: 1 << 20, MaxTextBytes: 1 << 20}, log)
	oauth := mcpauth.New(database, authSvc, spaces, "https://files.example.test")
	client, err := oauth.RegisterClient(ctx, mcpauth.Registration{
		ClientName: "Binary test", RedirectURIs: []string{"https://client.example.test/callback"},
	})
	if err != nil {
		t.Fatal(err)
	}
	verifier := strings.Repeat("v", 43)
	sum := sha256.Sum256([]byte(verifier))
	issue := func(userID, scope, access string) *mcpauth.TokenPair {
		t.Helper()
		req := mcpauth.AuthorizationRequest{
			ClientID: client.ID, RedirectURI: client.RedirectURIs[0], Scope: scope,
			Challenge: base64.RawURLEncoding.EncodeToString(sum[:]), Resource: oauth.Resource(),
		}
		code, err := oauth.IssueCode(ctx, userID, req, []mcpauth.GrantChoice{{SpaceID: sp.ID, Access: access}})
		if err != nil {
			t.Fatal(err)
		}
		pair, err := oauth.ExchangeCode(ctx, client.ID, code, client.RedirectURIs[0], verifier, oauth.Resource())
		if err != nil {
			t.Fatal(err)
		}
		return pair
	}

	handler := New(oauth, fileSvc, trash, idx, contentSvc, "https://files.example.test", 1<<20, "test", log)
	request := func(method, token, spaceID, path string, data []byte) *http.Request {
		t.Helper()
		query := url.Values{"spaceId": {spaceID}, "path": {path}}
		r := httptest.NewRequest(method, "https://files.example.test/mcp/files?"+query.Encode(), bytes.NewReader(data))
		if token != "" {
			r.Header.Set("Authorization", "Bearer "+token)
		}
		return r
	}
	expect := func(r *http.Request, want int) *httptest.ResponseRecorder {
		t.Helper()
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		if w.Code != want {
			t.Fatalf("%s %s status = %d want %d: %s", r.Method, r.URL.Path, w.Code, want, w.Body.String())
		}
		return w
	}

	if _, err := fileSvc.Mkdir(ctx, sp.ID, "approved"); err != nil {
		t.Fatal(err)
	}
	if _, err := fileSvc.WriteNew(ctx, sp.ID, "private.bin", strings.NewReader("private")); err != nil {
		t.Fatal(err)
	}
	if _, err := fileSvc.WriteNew(ctx, other.ID, "private.bin", strings.NewReader("private")); err != nil {
		t.Fatal(err)
	}
	write := issue(user.ID, mcpauth.ScopeWrite, "write")
	read := issue(user.ID, mcpauth.ScopeRead, "read")
	const name = "approved/café + clip.bin"
	payload := []byte{0x00, 0xff, 0x02, 0x0a, 0x80}
	r := request(http.MethodGet, "", sp.ID, name, nil)
	r.AddCookie(&http.Cookie{Name: "session", Value: "not-a-bearer"})
	expect(r, http.StatusUnauthorized)
	expect(request(http.MethodGet, "fyd_invalid", sp.ID, name, nil), http.StatusUnauthorized)
	expect(request(http.MethodGet, write.RefreshToken, sp.ID, name, nil), http.StatusUnauthorized)
	r = request(http.MethodGet, write.AccessToken, sp.ID, name, nil)
	r.Host = "wrong.example.test"
	expect(r, http.StatusForbidden)
	expect(request(http.MethodGet, write.AccessToken, other.ID, "private.bin", nil), http.StatusForbidden)
	expect(request(http.MethodGet, write.AccessToken, sp.ID, "../private.bin", nil), http.StatusBadRequest)
	expect(request(http.MethodGet, write.AccessToken, sp.ID, ".yf/secret", nil), http.StatusBadRequest)
	expect(request(http.MethodGet, write.AccessToken, sp.ID, "approved", nil), http.StatusBadRequest)
	r = request(http.MethodGet, write.AccessToken, sp.ID, name, nil)
	r.URL.RawQuery += "&path=private.bin"
	expect(r, http.StatusBadRequest)

	expect(request(http.MethodPut, write.AccessToken, sp.ID, name, payload), http.StatusPreconditionRequired)
	r = request(http.MethodPut, read.AccessToken, sp.ID, name, payload)
	r.Header.Set("If-None-Match", "*")
	expect(r, http.StatusForbidden)
	r = request(http.MethodPut, write.AccessToken, sp.ID, "missing/file.bin", payload)
	r.Header.Set("If-None-Match", "*")
	expect(r, http.StatusNotFound)
	if _, err := fileSvc.Stat(ctx, sp.ID, "missing"); err == nil {
		t.Fatal("upload created an unapproved parent directory")
	}
	r = request(http.MethodPut, write.AccessToken, sp.ID, name, payload)
	r.Header.Set("If-None-Match", "*")
	r.ContentLength = BinaryUploadLimit + 1
	expect(r, http.StatusRequestEntityTooLarge)
	r = request(http.MethodPut, write.AccessToken, sp.ID, name, payload)
	r.Header.Set("If-None-Match", "*")
	r.ContentLength = int64(len(payload) + 1)
	expect(r, http.StatusBadRequest)
	r = request(http.MethodPut, write.AccessToken, sp.ID, name, payload)
	r.Header.Set("If-None-Match", "*")
	created := expect(r, http.StatusCreated)
	etag := created.Header().Get("ETag")
	if etag == "" {
		t.Fatal("upload did not return an ETag")
	}

	r = request(http.MethodGet, read.AccessToken, sp.ID, name, nil)
	r.Header.Set("If-Match", etag)
	download := expect(r, http.StatusOK)
	if !bytes.Equal(download.Body.Bytes(), payload) || download.Header().Get("ETag") != etag ||
		download.Header().Get("Content-Type") != "application/octet-stream" ||
		download.Header().Get("Content-Length") != "5" ||
		download.Header().Get("Cache-Control") != "private, no-store" {
		t.Fatalf("download bytes or headers differ: %v", download.Header())
	}
	r.Header.Set("If-Match", strings.Trim(etag, "\""))
	expect(r, http.StatusOK)
	r.Header.Set("If-Match", "stale")
	expect(r, http.StatusPreconditionFailed)
	r.Header.Set("If-Match", "*")
	expect(r, http.StatusBadRequest)

	// Create and replace preconditions cannot silently overwrite; a partial
	// body must not publish any new bytes.
	r = request(http.MethodPut, write.AccessToken, sp.ID, name, []byte("new"))
	r.Header.Set("If-None-Match", "*")
	expect(r, http.StatusPreconditionFailed)
	r.Header.Del("If-None-Match")
	r.Header.Set("If-Match", "stale")
	expect(r, http.StatusPreconditionFailed)
	r = request(http.MethodPut, write.AccessToken, sp.ID, name, []byte("new"))
	r.Header.Set("If-Match", etag)
	r.ContentLength = 2
	expect(r, http.StatusBadRequest)
	if got := expect(request(http.MethodGet, read.AccessToken, sp.ID, name, nil), http.StatusOK); !bytes.Equal(got.Body.Bytes(), payload) {
		t.Fatal("failed conditional upload changed destination")
	}
	r = request(http.MethodPut, write.AccessToken, sp.ID, name, []byte("new"))
	r.Header.Set("If-Match", etag)
	updated := expect(r, http.StatusOK)
	if updated.Header().Get("ETag") == etag {
		t.Fatal("replacement returned the old ETag")
	}
	if got := expect(request(http.MethodGet, read.AccessToken, sp.ID, name, nil), http.StatusOK); got.Body.String() != "new" {
		t.Fatal("replacement bytes not stored")
	}

	grant, err := spaces.AddGrant(ctx, sp.ID, "approved", collaborator.ID, space.RoleEditor, user.ID)
	if err != nil {
		t.Fatal(err)
	}
	folder := issue(collaborator.ID, mcpauth.ScopeWrite, "write")
	expect(request(http.MethodGet, folder.AccessToken, sp.ID, name, nil), http.StatusOK)
	expect(request(http.MethodGet, folder.AccessToken, sp.ID, "private.bin", nil), http.StatusForbidden)
	r = request(http.MethodPut, folder.AccessToken, sp.ID, "private.bin", payload)
	r.Header.Set("If-None-Match", "*")
	expect(r, http.StatusForbidden)
	if err := spaces.RemoveGrant(ctx, grant.ID); err != nil {
		t.Fatal(err)
	}
	expect(request(http.MethodGet, folder.AccessToken, sp.ID, name, nil), http.StatusForbidden)
	oauth.RevokeToken(ctx, write.AccessToken)
	expect(request(http.MethodGet, write.AccessToken, sp.ID, name, nil), http.StatusUnauthorized)
}
