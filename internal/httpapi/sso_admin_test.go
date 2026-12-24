package httpapi

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/greenlogles/fileyard/internal/auth"
	"github.com/greenlogles/fileyard/internal/config"
	"github.com/greenlogles/fileyard/internal/dbtest"
	"github.com/greenlogles/fileyard/internal/oidc"
	"github.com/greenlogles/fileyard/internal/secret"
	"github.com/greenlogles/fileyard/internal/settings"
)

func TestMobileBrowserSignIn(t *testing.T) {
	f := newAPIFixture(t)
	verifier := strings.Repeat("b", 64)
	sum := sha256.Sum256([]byte(verifier))
	q := desktopAuthorizeQuery(base64.RawURLEncoding.EncodeToString(sum[:]))
	q.Set("redirect_uri", auth.MobileRedirect)
	q.Set("device", "Pixel 8")

	w := f.browser(t, http.MethodGet, "/oauth/desktop/authorize?"+q.Encode(), nil)
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "on this phone") ||
		strings.Contains(w.Body.String(), "this computer") {
		t.Fatalf("consent page = %d, body %s", w.Code, w.Body.String())
	}
	q.Set("csrf", f.csrf)
	q.Set("decision", "approve")
	w = f.browser(t, http.MethodPost, "/oauth/desktop/authorize", q)
	loc := w.Header().Get("Location")
	if w.Code != http.StatusFound || !strings.HasPrefix(loc, "app.fileyard:/oauth?") {
		t.Fatalf("approve = %d to %q", w.Code, loc)
	}
	u, err := url.Parse(loc)
	if err != nil || u.Query().Get("state") != "st-123" {
		t.Fatalf("redirect to %q", loc)
	}

	f.session = ""
	w = f.browser(t, http.MethodPost, "/oauth/desktop/token", url.Values{
		"code": {u.Query().Get("code")}, "code_verifier": {verifier}, "redirect_uri": {auth.MobileRedirect}})
	var resp struct {
		AccessToken string `json:"access_token"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil || w.Code != http.StatusOK {
		t.Fatalf("token = %d, body %s", w.Code, w.Body.String())
	}
	if w := f.do(t, http.MethodGet, "/api/spaces", resp.AccessToken, nil); w.Code != http.StatusOK {
		t.Fatalf("the issued token was refused: %d", w.Code)
	}
}

func TestSSOSignInMovesToTheCallbackAddressOnce(t *testing.T) {
	const callback = "https://files.example.com/api/auth/oidc/callback"
	const ret = "/oauth/desktop/authorize?state=a&device=b"
	tests := []struct {
		name, host, query, want string
	}{
		{"same address", "files.example.com", "", ""},
		{"LAN address", "192.168.1.10:8080", "", "https://files.example.com/api/auth/oidc/start?hop=1"},
		{"keeps the app sign-in", "192.168.1.10:8080", "return=" + url.QueryEscape(ret),
			"https://files.example.com/api/auth/oidc/start?hop=1&return=" + url.QueryEscape(ret)},
		{"drops a foreign return", "192.168.1.10:8080", "return=https%3A%2F%2Fevil.example",
			"https://files.example.com/api/auth/oidc/start?hop=1"},
		{"a proxy rewriting Host does not loop", "fileyard:8080", "hop=1", ""},
		{"connecting needs this session", "192.168.1.10:8080", "link=1", ""},
	}
	for _, tt := range tests {
		r := httptest.NewRequest(http.MethodGet, "/api/auth/oidc/start?"+tt.query, nil)
		r.Host = tt.host
		if got := canonicalOIDCStart(r, callback); got != tt.want {
			t.Errorf("%s: %q, want %q", tt.name, got, tt.want)
		}
	}
}

func ssoServer(t *testing.T, args []string, admin bool) func(method, body string) *httptest.ResponseRecorder {
	t.Helper()
	cfg, err := config.Load(args)
	if err != nil {
		t.Fatal(err)
	}
	d := dbtest.Open(t)
	as := auth.NewService(d)
	u, err := as.CreateUser(t.Context(), "a@example.com", "password123", "A", admin)
	if err != nil {
		t.Fatal(err)
	}
	token, sess, err := as.CreateSession(t.Context(), u.ID, "test", "127.0.0.1")
	if err != nil {
		t.Fatal(err)
	}
	box, err := secret.Load(t.TempDir(), "")
	if err != nil {
		t.Fatal(err)
	}
	var fixed *oidc.Provider
	if cfg.OIDCIssuer != "" {
		fixed = oidc.New(oidc.Config{Issuer: cfg.OIDCIssuer, ClientID: cfg.OIDCClientID, ClientSecret: cfg.OIDCClientSecret})
	}
	h := New(Deps{Config: cfg, Log: slog.New(slog.NewTextHandler(io.Discard, nil)), Auth: as,
		OIDC: oidc.NewManager(settings.New(d), box, fixed, ""), UI: http.NotFoundHandler()}).Handler()
	return func(method, body string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(method, "/api/admin/sso", strings.NewReader(body))
		r.AddCookie(&http.Cookie{Name: sessionCookie, Value: token})
		r.Header.Set("X-CSRF-Token", sess.CSRFToken)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w
	}
}

func TestSSOSettingsPinnedByTheEnvironmentAreReadOnly(t *testing.T) {
	t.Setenv("FILEYARD_OIDC_ISSUER", "https://auth.example.com")
	do := ssoServer(t, []string{"--oidc-client-id", "fy", "--oidc-client-secret", "hush-hush",
		"--base-url", "https://f.example.com"}, true)
	w := do(http.MethodGet, "")
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"pinnedBy":"FILEYARD_OIDC_ISSUER"`) {
		t.Fatalf("GET = %d, %s", w.Code, w.Body.String())
	}
	if strings.Contains(w.Body.String(), "hush-hush") {
		t.Fatal("the client secret was returned")
	}
	for _, method := range []string{http.MethodPut, http.MethodDelete} {
		if w := do(method, `{}`); w.Code != http.StatusConflict {
			t.Errorf("%s = %d, want 409", method, w.Code)
		}
	}
}

func TestSSOSettingsAreForAdmins(t *testing.T) {
	if w := ssoServer(t, nil, false)(http.MethodGet, ""); w.Code != http.StatusNotFound {
		t.Errorf("a non-admin got %d, want 404", w.Code)
	}
	do := ssoServer(t, nil, true)
	if w := do(http.MethodGet, ""); w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"editable":true`) {
		t.Errorf("GET = %d, %s", w.Code, w.Body.String())
	}
	if w := do(http.MethodPut, `{"issuer":"http://auth","clientId":"x","clientSecret":"y"}`); w.Code != http.StatusBadRequest {
		t.Errorf("PUT with a plain-http issuer = %d, want 400", w.Code)
	}
}
