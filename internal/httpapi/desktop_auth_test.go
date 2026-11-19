package httpapi

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
)

func desktopAuthorizeQuery(challenge string) url.Values {
	return url.Values{
		"redirect_uri":          {"http://127.0.0.1:53682/callback"},
		"state":                 {"st-123"},
		"code_challenge":        {challenge},
		"code_challenge_method": {"S256"},
		"device":                {"Office PC"},
	}
}

func (f *apiFixture) browser(t *testing.T, method, target string, form url.Values) *httptest.ResponseRecorder {
	t.Helper()
	var r *http.Request
	if form != nil {
		r = httptest.NewRequest(method, target, strings.NewReader(form.Encode()))
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	} else {
		r = httptest.NewRequest(method, target, nil)
	}
	if f.session != "" {
		r.AddCookie(&http.Cookie{Name: sessionCookie, Value: f.session})
	}
	w := httptest.NewRecorder()
	f.h.ServeHTTP(w, r)
	return w
}

// The whole round trip a desktop client makes: the browser approves, the
// loopback listener receives a code, and the code and verifier become a
// working file token.
func TestDesktopBrowserSignIn(t *testing.T) {
	f := newAPIFixture(t)
	verifier := strings.Repeat("a", 64)
	sum := sha256.Sum256([]byte(verifier))
	q := desktopAuthorizeQuery(base64.RawURLEncoding.EncodeToString(sum[:]))

	w := f.browser(t, http.MethodGet, "/oauth/desktop/authorize?"+q.Encode(), nil)
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "Office PC") {
		t.Fatalf("consent page = %d, body %s", w.Code, w.Body.String())
	}

	approve := url.Values{}
	for k, v := range q {
		approve[k] = v
	}
	approve.Set("csrf", f.csrf)
	approve.Set("decision", "approve")
	w = f.browser(t, http.MethodPost, "/oauth/desktop/authorize", approve)
	if w.Code != http.StatusFound {
		t.Fatalf("approve = %d, body %s", w.Code, w.Body.String())
	}
	loc, err := url.Parse(w.Header().Get("Location"))
	if err != nil || loc.Host != "127.0.0.1:53682" || loc.Query().Get("state") != "st-123" {
		t.Fatalf("redirect to %q", w.Header().Get("Location"))
	}
	code := loc.Query().Get("code")

	exchange := url.Values{"grant_type": {"authorization_code"}, "code": {code},
		"code_verifier": {verifier}, "redirect_uri": {q.Get("redirect_uri")}}
	f.session = ""
	w = f.browser(t, http.MethodPost, "/oauth/desktop/token", exchange)
	if w.Code != http.StatusOK {
		t.Fatalf("token = %d, body %s", w.Code, w.Body.String())
	}
	var resp struct {
		AccessToken string `json:"access_token"`
		Account     string `json:"account"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	if resp.Account != "sync@example.com" {
		t.Errorf("account %q", resp.Account)
	}
	if w := f.do(t, http.MethodGet, "/api/spaces", resp.AccessToken, nil); w.Code != http.StatusOK {
		t.Fatalf("the issued token was refused: %d", w.Code)
	}
	// A device token never reaches account management.
	if w := f.do(t, http.MethodGet, "/api/me/tokens", resp.AccessToken, nil); w.Code == http.StatusOK {
		t.Fatal("the desktop token could list app tokens")
	}
}

func TestDesktopAuthorizeSendsAnonymousVisitorsToTheLogin(t *testing.T) {
	f := newAPIFixture(t)
	f.session = ""
	sum := sha256.Sum256([]byte(strings.Repeat("a", 64)))
	target := "/oauth/desktop/authorize?" + desktopAuthorizeQuery(base64.RawURLEncoding.EncodeToString(sum[:])).Encode()
	w := f.browser(t, http.MethodGet, target, nil)
	if w.Code != http.StatusFound || w.Header().Get("Location") != "/?oauth_return="+url.QueryEscape(target) {
		t.Fatalf("= %d to %q", w.Code, w.Header().Get("Location"))
	}
}

func TestDesktopAuthorizeNeverRedirectsOffTheMachine(t *testing.T) {
	f := newAPIFixture(t)
	sum := sha256.Sum256([]byte(strings.Repeat("a", 64)))
	q := desktopAuthorizeQuery(base64.RawURLEncoding.EncodeToString(sum[:]))
	q.Set("redirect_uri", "https://attacker.example/cb")
	q.Set("csrf", f.csrf)
	q.Set("decision", "approve")
	w := f.browser(t, http.MethodPost, "/oauth/desktop/authorize", q)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("= %d to %q, want 400", w.Code, w.Header().Get("Location"))
	}
}

func TestDesktopApprovalNeedsTheSessionCSRFToken(t *testing.T) {
	f := newAPIFixture(t)
	sum := sha256.Sum256([]byte(strings.Repeat("a", 64)))
	q := desktopAuthorizeQuery(base64.RawURLEncoding.EncodeToString(sum[:]))
	q.Set("decision", "approve")
	q.Set("csrf", "wrong")
	if w := f.browser(t, http.MethodPost, "/oauth/desktop/authorize", q); w.Code != http.StatusForbidden {
		t.Fatalf("= %d, want 403", w.Code)
	}
}

// An account on a temporary password may only change it. Neither a token it
// already holds nor a desktop sign-in may get past that, or whoever was handed
// the temporary password keeps a credential after the owner replaces it.
func TestMustChangePasswordHoldsForTokensAndDesktopSignIn(t *testing.T) {
	f := newAPIFixtureWith(t, func(c *fixtureConfig) { c.mustChange = true })

	if w := f.do(t, http.MethodGet, "/api/spaces", f.token, nil); w.Code != http.StatusForbidden {
		t.Errorf("token on a must-change account = %d, want 403", w.Code)
	}
	if w := f.do(t, http.MethodGet, "/api/me", f.token, nil); w.Code != http.StatusOK {
		t.Errorf("token GET /api/me = %d, want 200", w.Code)
	}

	sum := sha256.Sum256([]byte(strings.Repeat("a", 64)))
	q := desktopAuthorizeQuery(base64.RawURLEncoding.EncodeToString(sum[:]))
	w := f.browser(t, http.MethodGet, "/oauth/desktop/authorize?"+q.Encode(), nil)
	if w.Code != http.StatusFound || !strings.HasPrefix(w.Header().Get("Location"), "/?oauth_return=") {
		t.Errorf("consent page = %d to %q, want a redirect to the web UI", w.Code, w.Header().Get("Location"))
	}

	approve := url.Values{}
	for k, v := range q {
		approve[k] = v
	}
	approve.Set("csrf", f.csrf)
	approve.Set("decision", "approve")
	w = f.browser(t, http.MethodPost, "/oauth/desktop/authorize", approve)
	if w.Code != http.StatusForbidden || w.Header().Get("Location") != "" {
		t.Errorf("approval = %d to %q, want 403 and no code", w.Code, w.Header().Get("Location"))
	}
}

// A desktop token lives a year unless the person approving it picks
// otherwise; the consent page offers a fixed set and nothing else.
func TestDesktopTokenLifetimeIsChosenOnTheConsentPage(t *testing.T) {
	const day = 24 * 60 * 60
	for _, tc := range []struct {
		days       string
		wantStatus int
		wantExpiry int64 // seconds, 0 for none
	}{
		{"", http.StatusOK, 365 * day},
		{"30", http.StatusOK, 30 * day},
		{"0", http.StatusOK, 0},
		{"7", http.StatusBadRequest, 0},
	} {
		f := newAPIFixture(t)
		verifier := strings.Repeat("b", 64)
		sum := sha256.Sum256([]byte(verifier))
		q := desktopAuthorizeQuery(base64.RawURLEncoding.EncodeToString(sum[:]))
		approve := url.Values{}
		for k, v := range q {
			approve[k] = v
		}
		approve.Set("csrf", f.csrf)
		approve.Set("decision", "approve")
		if tc.days != "" {
			approve.Set("expires_days", tc.days)
		}
		w := f.browser(t, http.MethodPost, "/oauth/desktop/authorize", approve)
		if tc.wantStatus != http.StatusOK {
			if w.Code != tc.wantStatus {
				t.Errorf("days %q: approve = %d, want %d", tc.days, w.Code, tc.wantStatus)
			}
			continue
		}
		loc, err := url.Parse(w.Header().Get("Location"))
		if w.Code != http.StatusFound || err != nil {
			t.Fatalf("days %q: approve = %d %s", tc.days, w.Code, w.Body.String())
		}
		f.session = ""
		w = f.browser(t, http.MethodPost, "/oauth/desktop/token", url.Values{
			"code": {loc.Query().Get("code")}, "code_verifier": {verifier}, "redirect_uri": {q.Get("redirect_uri")}})
		var resp struct {
			ExpiresIn int64 `json:"expires_in"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil || w.Code != http.StatusOK {
			t.Fatalf("days %q: token = %d %s", tc.days, w.Code, w.Body.String())
		}
		if d := resp.ExpiresIn - tc.wantExpiry; d < -60 || d > 0 {
			t.Errorf("days %q: expires_in %d, want about %d", tc.days, resp.ExpiresIn, tc.wantExpiry)
		}
	}
}
