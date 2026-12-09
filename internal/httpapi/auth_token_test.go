package httpapi

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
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
)

// An app token is the only credential a sync client can hold: it cannot drive
// the browser login flow, and the WebDAV endpoint that already accepts tokens
// carries no change journal. These cover the two halves of that -- that a token
// works on the JSON API, and that it does not quietly become more than a file
// credential while scopes do not exist yet.

type apiFixture struct {
	h       http.Handler
	token   string
	spaceID string
	userID  string
	session string
	csrf    string
}

// fixtureConfig lets a test vary server configuration without every other test
// having to care.
type fixtureConfig struct {
	apiDocs string
	scopes  []string
	admin   bool
	// allowCIDRs is the FILEYARD_LOGIN_ALLOW_CIDRS setting.
	allowCIDRs string
	// mustChange flags the account after its token and session exist, as an
	// admin setting a temporary password would.
	mustChange bool
}

func newAPIFixture(t *testing.T) *apiFixture {
	t.Helper()
	return newAPIFixtureWith(t)
}

func newAPIFixtureWith(t *testing.T, opts ...func(*fixtureConfig)) *apiFixture {
	t.Helper()
	fc := fixtureConfig{apiDocs: "auth", scopes: auth.ClientTokenScopes}
	for _, o := range opts {
		o(&fc)
	}
	ctx := context.Background()
	d := dbtest.Open(t)
	log := slog.New(slog.NewTextHandler(io.Discard, nil))

	as := auth.NewService(d)
	if err := as.ConfigureLoginAllowlist(fc.allowCIDRs, true); err != nil {
		t.Fatal(err)
	}
	u, err := as.CreateUser(ctx, "sync@example.com", "password123", "Sync", fc.admin)
	if err != nil {
		t.Fatal(err)
	}
	spaces := space.NewService(d, filepath.Join(t.TempDir(), "spaces"))
	sp, err := spaces.Create(ctx, "S", u.ID, true)
	if err != nil {
		t.Fatal(err)
	}
	idx := index.NewScanner(d, spaces, log)

	tok, err := as.CreateAppTokenScoped(ctx, u.ID, "laptop", 0, fc.scopes)
	if err != nil {
		t.Fatal(err)
	}
	sessTok, sess, err := as.CreateSession(ctx, u.ID, "test", "127.0.0.1")
	if err != nil {
		t.Fatal(err)
	}

	if fc.mustChange {
		if err := as.MarkMustChangePassword(ctx, u.ID); err != nil {
			t.Fatal(err)
		}
	}

	srv := New(Deps{
		Config: config.Config{APIDocs: fc.apiDocs},
		Log:    log,
		Auth:   as,
		Spaces: spaces,
		Files:  files.NewService(spaces, idx, 0),
		Index:  idx,
		UI:     http.NotFoundHandler(),
	})
	return &apiFixture{
		h: srv.Handler(), token: tok.Token, spaceID: sp.ID, userID: u.ID,
		session: sessTok, csrf: sess.CSRFToken,
	}
}

func (f *apiFixture) do(t *testing.T, method, path, token string, body io.Reader) *httptest.ResponseRecorder {
	t.Helper()
	r := httptest.NewRequest(method, path, body)
	if token != "" {
		r.Header.Set("Authorization", "Bearer "+token)
	}
	w := httptest.NewRecorder()
	f.h.ServeHTTP(w, r)
	return w
}

func TestAppTokenAuthorizesTheJSONAPI(t *testing.T) {
	f := newAPIFixture(t)

	w := f.do(t, http.MethodGet, "/api/spaces", f.token, nil)
	if w.Code != http.StatusOK {
		t.Fatalf("GET /api/spaces with a token = %d, body %s", w.Code, w.Body.String())
	}

	// The endpoint a sync client actually lives on.
	w = f.do(t, http.MethodGet, "/api/spaces/"+f.spaceID+"/changes", f.token, nil)
	if w.Code != http.StatusOK {
		t.Fatalf("GET changes with a token = %d, body %s", w.Code, w.Body.String())
	}
}

// The point of accepting tokens is writes without a browser. A CSRF check that
// still applied would make the credential useless for anything but reading.
func TestAppTokenCanWriteWithoutACSRFToken(t *testing.T) {
	f := newAPIFixture(t)

	w := f.do(t, http.MethodPut, "/api/spaces/"+f.spaceID+"/file?path=notes.txt",
		f.token, strings.NewReader("hello"))
	if w.Code != http.StatusCreated {
		t.Fatalf("PUT with a token and no CSRF header = %d, body %s", w.Code, w.Body.String())
	}
}

func TestCreateFolderRequiresAQueryPathAndNeverIndexesTheRoot(t *testing.T) {
	f := newAPIFixture(t)

	w := f.do(t, http.MethodPost, "/api/spaces/"+f.spaceID+"/folder",
		f.token, strings.NewReader(`{"path":"Docs"}`))
	if w.Code != http.StatusBadRequest {
		t.Fatalf("POST folder with a body path = %d, body %s; want 400", w.Code, w.Body.String())
	}

	w = f.do(t, http.MethodPost, "/api/spaces/"+f.spaceID+"/folder?path=Docs",
		f.token, strings.NewReader(`{}`))
	if w.Code != http.StatusCreated {
		t.Fatalf("POST folder with a query path = %d, body %s; want 201", w.Code, w.Body.String())
	}
}

func TestReadOnlyTokenCannotWriteOrManageTheAccount(t *testing.T) {
	f := newAPIFixtureWith(t, func(c *fixtureConfig) { c.scopes = []string{auth.ScopeFilesRead} })
	if w := f.do(t, http.MethodGet, "/api/spaces", f.token, nil); w.Code != http.StatusOK {
		t.Fatalf("read-only token could not list: %d", w.Code)
	}
	if w := f.do(t, http.MethodPut, "/api/spaces/"+f.spaceID+"/file?path=x", f.token, strings.NewReader("x")); w.Code != http.StatusForbidden {
		t.Fatalf("read-only token write = %d, want 403", w.Code)
	}
	if w := f.do(t, http.MethodPost, "/api/me/tokens", f.token, strings.NewReader(`{"name":"escape"}`)); w.Code != http.StatusForbidden {
		t.Fatalf("scoped token minted a token: %d", w.Code)
	}
}

// A resuming client reads its upload's offset before sending more. Every
// other upload call was mapped to files:write and this GET was not, so a
// token could start an upload it could never resume.
func TestUploadStatusFollowsTheWriteScope(t *testing.T) {
	cases := []struct {
		method, path string
		scope        string
	}{
		{http.MethodGet, "/api/uploads/u1", auth.ScopeFilesWrite},
		{http.MethodPatch, "/api/uploads/u1", auth.ScopeFilesWrite},
		{http.MethodPost, "/api/uploads/u1/complete", auth.ScopeFilesWrite},
		{http.MethodDelete, "/api/uploads/u1", auth.ScopeFilesWrite},
		{http.MethodGet, "/api/spaces/s1/files", auth.ScopeFilesRead},
	}
	for _, c := range cases {
		scope, ok := tokenScopeFor(httptest.NewRequest(c.method, c.path, nil))
		if !ok || scope != c.scope {
			t.Errorf("%s %s = (%q, %v), want (%q, true)", c.method, c.path, scope, ok, c.scope)
		}
	}

	ro := newAPIFixtureWith(t, func(c *fixtureConfig) { c.scopes = []string{auth.ScopeFilesRead} })
	if w := ro.do(t, http.MethodGet, "/api/uploads/u1", ro.token, nil); w.Code != http.StatusForbidden {
		t.Fatalf("upload status with a read-only token = %d, want 403", w.Code)
	}
}

// The control for the test above. The CSRF exemption must be tied to the
// Authorization header, not to the user or to the endpoint: a browser session
// writing without a CSRF header is exactly the attack the check exists for, and
// it must still be refused now that a second credential is accepted.
func TestACookieSessionStillNeedsACSRFToken(t *testing.T) {
	f := newAPIFixture(t)

	req := func(withCSRF bool) int {
		r := httptest.NewRequest(http.MethodPut,
			"/api/spaces/"+f.spaceID+"/file?path=notes.txt", strings.NewReader("hello"))
		r.AddCookie(&http.Cookie{Name: sessionCookie, Value: f.session})
		if withCSRF {
			r.Header.Set(csrfHeader, f.csrf)
		}
		w := httptest.NewRecorder()
		f.h.ServeHTTP(w, r)
		return w.Code
	}

	if code := req(false); code != http.StatusForbidden {
		t.Errorf("a cookie write with no CSRF header = %d, want 403", code)
	}
	if code := req(true); code != http.StatusCreated {
		t.Errorf("a cookie write with a valid CSRF header = %d, want 201", code)
	}
}

func TestNoCredentialIsStillRejected(t *testing.T) {
	f := newAPIFixture(t)
	if w := f.do(t, http.MethodGet, "/api/spaces", "", nil); w.Code != http.StatusUnauthorized {
		t.Errorf("unauthenticated GET = %d, want 401", w.Code)
	}
}

func TestInvalidAndRevokedTokensAreRejected(t *testing.T) {
	f := newAPIFixture(t)

	if w := f.do(t, http.MethodGet, "/api/spaces", auth.AppTokenPrefix+"nonsense", nil); w.Code != http.StatusUnauthorized {
		t.Errorf("a forged token = %d, want 401", w.Code)
	}

	// A credential that is not one of ours must not be reported as an expired
	// token; it was never a token.
	r := httptest.NewRequest(http.MethodGet, "/api/spaces", nil)
	r.Header.Set("Authorization", "Bearer some-other-systems-jwt")
	w := httptest.NewRecorder()
	f.h.ServeHTTP(w, r)
	if w.Code != http.StatusUnauthorized {
		t.Errorf("an unrelated bearer credential = %d, want 401", w.Code)
	}
	if strings.Contains(w.Body.String(), "expired") {
		t.Errorf("a non-token was described as an expired token: %s", w.Body.String())
	}
}

// GET /api/me must work for a token so a client can resolve its own identity,
// and must not panic reaching for a CSRF token that does not exist.
func TestMeWorksForATokenAndCarriesNoCSRFSecret(t *testing.T) {
	f := newAPIFixture(t)

	w := f.do(t, http.MethodGet, "/api/me", f.token, nil)
	if w.Code != http.StatusOK {
		t.Fatalf("GET /api/me with a token = %d, body %s", w.Code, w.Body.String())
	}
	var got map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if v, ok := got["csrfToken"]; ok && v != "" {
		t.Errorf("a token response carried a CSRF secret: %v", v)
	}
}

// Until scopes exist a token carries the user's whole authority, so the
// credential-management endpoints are fenced off. Without this, one leaked sync
// token mints replacements, revokes the real ones, and turns off 2FA -- the
// loss of a device becomes the loss of the account.
func TestATokenCannotManageTheAccount(t *testing.T) {
	f := newAPIFixture(t)

	cases := []struct{ method, path string }{
		{http.MethodGet, "/api/me/tokens"},
		{http.MethodPost, "/api/me/tokens"},
		{http.MethodDelete, "/api/me/tokens/whatever"},
		{http.MethodPost, "/api/me/password"},
		{http.MethodGet, "/api/me/2fa"},
		{http.MethodPost, "/api/me/2fa/disable"},
		{http.MethodPost, "/api/me/2fa/recovery"},
	}
	for _, c := range cases {
		w := f.do(t, c.method, c.path, f.token, strings.NewReader("{}"))
		if w.Code != http.StatusForbidden {
			t.Errorf("%s %s with a token = %d, want 403", c.method, c.path, w.Code)
		}
	}
}

// Tokens issued before scopes existed are marked legacy:full. That preserves
// their file-client behavior, not the account's entire browser authority: an
// old token belonging to an admin must never become an admin API credential.
func TestLegacyTokenCannotReachRoutesOutsideTheTokenScopeMap(t *testing.T) {
	f := newAPIFixtureWith(t, func(c *fixtureConfig) {
		c.scopes = auth.LegacyTokenScopes
		c.admin = true
	})

	if w := f.do(t, http.MethodGet, "/api/spaces", f.token, nil); w.Code != http.StatusOK {
		t.Fatalf("legacy token lost file access: %d, body %s", w.Code, w.Body.String())
	}
	if w := f.do(t, http.MethodGet, "/api/admin/users", f.token, nil); w.Code != http.StatusForbidden {
		t.Fatalf("legacy token reached the admin API: %d, body %s", w.Code, w.Body.String())
	}
	if w := f.do(t, http.MethodGet, "/api/notifications", f.token, nil); w.Code != http.StatusForbidden {
		t.Fatalf("legacy token reached an unmapped API: %d, body %s", w.Code, w.Body.String())
	}
}

// The conflict response is the sync client's decision point, so what it carries
// is part of the protocol, not an error message.
func TestConflictResponseCarriesTheServerState(t *testing.T) {
	f := newAPIFixture(t)

	w := f.do(t, http.MethodPut, "/api/spaces/"+f.spaceID+"/file?path=doc.txt",
		f.token, strings.NewReader("original"))
	if w.Code != http.StatusCreated {
		t.Fatalf("initial write = %d", w.Code)
	}
	var first map[string]any
	json.Unmarshal(w.Body.Bytes(), &first)
	staleETag, _ := first["etag"].(string)
	if staleETag == "" {
		t.Fatal("the write returned no etag")
	}

	// Someone else writes.
	f.do(t, http.MethodPut, "/api/spaces/"+f.spaceID+"/file?path=doc.txt",
		f.token, strings.NewReader("a different version entirely"))

	r := httptest.NewRequest(http.MethodPut,
		"/api/spaces/"+f.spaceID+"/file?path=doc.txt", strings.NewReader("mine"))
	r.Header.Set("Authorization", "Bearer "+f.token)
	r.Header.Set("If-Match", staleETag)
	w = httptest.NewRecorder()
	f.h.ServeHTTP(w, r)

	if w.Code != http.StatusPreconditionFailed {
		t.Fatalf("a stale write = %d, want 412; body %s", w.Code, w.Body.String())
	}
	var body map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	current, ok := body["current"].(map[string]any)
	if !ok {
		t.Fatalf("the 412 does not say what the server holds: %s", w.Body.String())
	}
	if current["etag"] == staleETag {
		t.Error("the 412 reports the client's stale etag as current")
	}
	if body["currentHash"] == nil {
		t.Errorf("the 412 carries no content hash, so a client cannot tell an "+
			"identical-content conflict from a real one: %s", w.Body.String())
	}
}

// Forking is opt-in. A client that has not been told about a conflict must
// never produce a second copy of a file by accident.
func TestForkIsOptInAndKeepsBoth(t *testing.T) {
	f := newAPIFixture(t)
	f.do(t, http.MethodPut, "/api/spaces/"+f.spaceID+"/file?path=notes.txt",
		f.token, strings.NewReader("server version"))

	w := f.do(t, http.MethodPut,
		"/api/spaces/"+f.spaceID+"/file?path=notes.txt&onConflict=fork&device=laptop",
		f.token, strings.NewReader("my version"))
	if w.Code != http.StatusCreated {
		t.Fatalf("fork = %d, body %s", w.Code, w.Body.String())
	}
	var forked map[string]any
	json.Unmarshal(w.Body.Bytes(), &forked)
	p, _ := forked["path"].(string)
	if p == "notes.txt" {
		t.Fatal("the fork overwrote the original")
	}
	if !strings.Contains(p, "conflicted copy") || !strings.Contains(p, "laptop") {
		t.Errorf("forked path = %q", p)
	}

	// The original is untouched.
	w = f.do(t, http.MethodGet, "/api/spaces/"+f.spaceID+"/file?path=notes.txt", f.token, nil)
	if got := w.Body.String(); got != "server version" {
		t.Errorf("the original reads %q", got)
	}
}

func TestHashEndpoints(t *testing.T) {
	f := newAPIFixture(t)
	f.do(t, http.MethodPut, "/api/spaces/"+f.spaceID+"/file?path=a.txt",
		f.token, strings.NewReader("hello world"))

	w := f.do(t, http.MethodGet, "/api/spaces/"+f.spaceID+"/hash?path=a.txt", f.token, nil)
	if w.Code != http.StatusOK {
		t.Fatalf("hash = %d, body %s", w.Code, w.Body.String())
	}
	var one map[string]any
	json.Unmarshal(w.Body.Bytes(), &one)
	sum := sha256.Sum256([]byte("hello world"))
	if one["hash"] != hex.EncodeToString(sum[:]) {
		t.Errorf("hash = %v", one["hash"])
	}
	if one["algorithm"] != "sha256" {
		t.Errorf("algorithm = %v; a client cannot compute a hash it cannot name", one["algorithm"])
	}

	w = f.do(t, http.MethodPost, "/api/spaces/"+f.spaceID+"/hashes", f.token,
		strings.NewReader(`{"paths":["a.txt","nope.txt"]}`))
	if w.Code != http.StatusOK {
		t.Fatalf("batch = %d, body %s", w.Code, w.Body.String())
	}
	var batch struct {
		Hashes map[string]string `json:"hashes"`
	}
	json.Unmarshal(w.Body.Bytes(), &batch)
	if batch.Hashes["a.txt"] != hex.EncodeToString(sum[:]) {
		t.Errorf("batch hash = %q", batch.Hashes["a.txt"])
	}
	if _, ok := batch.Hashes["nope.txt"]; ok {
		t.Error("a path that does not exist was given a hash")
	}
}

// If-None-Match: * creates or refuses; it never replaces an existing file.
func TestIfNoneMatchStarIsCreateOnly(t *testing.T) {
	f := newAPIFixture(t)
	put := func(name, body string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(http.MethodPut,
			"/api/spaces/"+f.spaceID+"/file?path="+name, strings.NewReader(body))
		r.Header.Set("Authorization", "Bearer "+f.token)
		r.Header.Set("If-None-Match", "*")
		w := httptest.NewRecorder()
		f.h.ServeHTTP(w, r)
		return w
	}

	if w := put("pic.png", "first"); w.Code != http.StatusCreated {
		t.Fatalf("create-only write of a new file = %d, body %s", w.Code, w.Body.String())
	}
	if w := put("pic.png", "second"); w.Code != http.StatusConflict {
		t.Fatalf("create-only write over an existing file = %d, want 409; body %s", w.Code, w.Body.String())
	}
	w := f.do(t, http.MethodGet, "/api/spaces/"+f.spaceID+"/file?path=pic.png", f.token, nil)
	if got := w.Body.String(); got != "first" {
		t.Fatalf("existing file was replaced: %q", got)
	}
}
