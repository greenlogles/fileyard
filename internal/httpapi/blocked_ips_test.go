package httpapi

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"github.com/greenlogles/fileyard/internal/auth"
)

func (f *apiFixture) sessionDo(t *testing.T, method, path, body string) *httptest.ResponseRecorder {
	t.Helper()
	r := httptest.NewRequest(method, path, strings.NewReader(body))
	r.AddCookie(&http.Cookie{Name: sessionCookie, Value: f.session})
	if method != http.MethodGet {
		r.Header.Set(csrfHeader, f.csrf)
	}
	r.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	f.h.ServeHTTP(w, r)
	return w
}

func TestBlockedIPsAreListedAndCanBeUnblocked(t *testing.T) {
	f := newAPIFixtureWith(t, func(c *fixtureConfig) { c.admin = true })

	// httptest requests all come from 192.0.2.1. A spray across different
	// accounts, so it is the address that runs out and not any one account.
	for i := range 10 {
		r := httptest.NewRequest(http.MethodPost, "/api/auth/login",
			strings.NewReader(`{"email":"nobody`+strconv.Itoa(i)+`@example.com","password":"wrong"}`))
		r.Header.Set("Content-Type", "application/json")
		f.h.ServeHTTP(httptest.NewRecorder(), r)
	}
	r := httptest.NewRequest(http.MethodPost, "/api/auth/login",
		strings.NewReader(`{"email":"nobody@example.com","password":"wrong"}`))
	r.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	f.h.ServeHTTP(w, r)
	if w.Code != http.StatusTooManyRequests {
		t.Fatalf("login after the budget = %d, want 429", w.Code)
	}

	// Blocking new sign-ins must not touch a session that already exists.
	w = f.sessionDo(t, http.MethodGet, "/api/admin/blocked-ips", "")
	if w.Code != http.StatusOK {
		t.Fatalf("existing session from a blocked address = %d, want 200: %s", w.Code, w.Body.String())
	}
	var list struct {
		IPs []auth.BlockedIP `json:"ips"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &list); err != nil {
		t.Fatal(err)
	}
	if len(list.IPs) != 1 || list.IPs[0].IP != "192.0.2.1" || !list.IPs[0].Blocked {
		t.Fatalf("list = %+v, want 192.0.2.1 blocked", list.IPs)
	}

	if w = f.sessionDo(t, http.MethodDelete, "/api/admin/blocked-ips/192.0.2.1", ""); w.Code != http.StatusNoContent {
		t.Fatalf("unblock = %d, body %s", w.Code, w.Body.String())
	}
	if w = f.sessionDo(t, http.MethodDelete, "/api/admin/blocked-ips/192.0.2.1", ""); w.Code != http.StatusNotFound {
		t.Errorf("unblocking an address that is not blocked = %d, want 404", w.Code)
	}

	r = httptest.NewRequest(http.MethodPost, "/api/auth/login",
		strings.NewReader(`{"email":"nobody@example.com","password":"wrong"}`))
	r.Header.Set("Content-Type", "application/json")
	w = httptest.NewRecorder()
	f.h.ServeHTTP(w, r)
	if w.Code != http.StatusUnauthorized {
		t.Errorf("login after unblock = %d, want an ordinary 401", w.Code)
	}
}

func TestBlockedIPsAreAdminOnly(t *testing.T) {
	f := newAPIFixture(t) // not an admin
	for _, tc := range []struct{ method, path string }{
		{http.MethodGet, "/api/admin/blocked-ips"},
		{http.MethodDelete, "/api/admin/blocked-ips/192.0.2.1"},
	} {
		if w := f.sessionDo(t, tc.method, tc.path, ""); w.Code != http.StatusNotFound {
			t.Errorf("%s %s as a non-admin = %d, want 404", tc.method, tc.path, w.Code)
		}
	}
}

func TestLoginAllowlistEndpoints(t *testing.T) {
	f := newAPIFixtureWith(t, func(c *fixtureConfig) { c.admin = true })

	w := f.sessionDo(t, http.MethodGet, "/api/admin/login-allowlist", "")
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "192.168.0.0/16") {
		t.Fatalf("list = %d %s, want the built-in private ranges", w.Code, w.Body.String())
	}

	if w = f.sessionDo(t, http.MethodPost, "/api/admin/login-allowlist", `{"cidr":"203.0.113.9/24","note":"office"}`); w.Code != http.StatusCreated ||
		!strings.Contains(w.Body.String(), "203.0.113.0/24") {
		t.Fatalf("add = %d %s, want 201 with the normalised network", w.Code, w.Body.String())
	}
	if w = f.sessionDo(t, http.MethodPost, "/api/admin/login-allowlist", `{"cidr":"0.0.0.0/0"}`); w.Code != http.StatusBadRequest {
		t.Errorf("adding the whole internet = %d, want 400", w.Code)
	}
	if w = f.sessionDo(t, http.MethodDelete, "/api/admin/login-allowlist?cidr=203.0.113.0%2F24", ""); w.Code != http.StatusNoContent {
		t.Errorf("remove = %d %s, want 204", w.Code, w.Body.String())
	}
	if w = f.sessionDo(t, http.MethodDelete, "/api/admin/login-allowlist?cidr=203.0.113.0%2F24", ""); w.Code != http.StatusNotFound {
		t.Errorf("removing again = %d, want 404", w.Code)
	}
}

func TestLoginAllowlistIsAdminOnly(t *testing.T) {
	f := newAPIFixture(t)
	for _, tc := range []struct{ method, path, body string }{
		{http.MethodGet, "/api/admin/login-allowlist", ""},
		{http.MethodPost, "/api/admin/login-allowlist", `{"cidr":"203.0.113.0/24"}`},
		{http.MethodDelete, "/api/admin/login-allowlist?cidr=10.0.0.0%2F8", ""},
	} {
		if w := f.sessionDo(t, tc.method, tc.path, tc.body); w.Code != http.StatusNotFound {
			t.Errorf("%s %s as a non-admin = %d, want 404", tc.method, tc.path, w.Code)
		}
	}
}

func TestConfiguredNetworkIsListedAndCannotBeRemoved(t *testing.T) {
	f := newAPIFixtureWith(t, func(c *fixtureConfig) {
		c.admin = true
		c.allowCIDRs = "203.0.113.0/24"
	})

	w := f.sessionDo(t, http.MethodGet, "/api/admin/login-allowlist", "")
	if !strings.Contains(w.Body.String(), `"source":"FILEYARD_LOGIN_ALLOW_CIDRS"`) {
		t.Fatalf("list = %s, want the configured network marked with its source", w.Body.String())
	}
	if w = f.sessionDo(t, http.MethodDelete, "/api/admin/login-allowlist?cidr=203.0.113.0%2F24", ""); w.Code != http.StatusConflict ||
		!strings.Contains(w.Body.String(), "FILEYARD_LOGIN_ALLOW_CIDRS") {
		t.Errorf("removing it = %d %s, want 409 naming the setting", w.Code, w.Body.String())
	}
}
