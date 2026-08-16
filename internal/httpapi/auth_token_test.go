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

	"github.com/greenlogles/dormer/internal/auth"
	"github.com/greenlogles/dormer/internal/config"
	"github.com/greenlogles/dormer/internal/dbtest"
	"github.com/greenlogles/dormer/internal/files"
	"github.com/greenlogles/dormer/internal/index"
	"github.com/greenlogles/dormer/internal/space"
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

func newAPIFixture(t *testing.T) *apiFixture {
	t.Helper()
	ctx := context.Background()
	d := dbtest.Open(t)
	log := slog.New(slog.NewTextHandler(io.Discard, nil))

	as := auth.NewService(d)
	u, err := as.CreateUser(ctx, "sync@example.com", "password123", "Sync", false)
	if err != nil {
		t.Fatal(err)
	}
	spaces := space.NewService(d, filepath.Join(t.TempDir(), "spaces"))
	sp, err := spaces.Create(ctx, "S", u.ID, true)
	if err != nil {
		t.Fatal(err)
	}
	idx := index.NewScanner(d, spaces, log)

	tok, err := as.CreateAppToken(ctx, u.ID, "laptop", 0)
	if err != nil {
		t.Fatal(err)
	}
	sessTok, sess, err := as.CreateSession(ctx, u.ID, "test", "127.0.0.1")
	if err != nil {
		t.Fatal(err)
	}

	srv := New(Deps{
		Config: config.Config{},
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
