package core

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"
)

// fakeDesktopAuth plays the server's token endpoint: it redeems "good-code"
// only with the verifier matching the challenge the client put on AuthURL.
func fakeDesktopAuth(t *testing.T, challenge *string) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/oauth/desktop/token" {
			http.NotFound(w, r)
			return
		}
		_ = r.ParseForm()
		sum := sha256.Sum256([]byte(r.PostForm.Get("code_verifier")))
		w.Header().Set("Content-Type", "application/json")
		if r.PostForm.Get("code") != "good-code" || base64.RawURLEncoding.EncodeToString(sum[:]) != *challenge {
			w.WriteHeader(http.StatusBadRequest)
			json.NewEncoder(w).Encode(map[string]string{"error": "invalid_grant", "error_description": "bad code"})
			return
		}
		json.NewEncoder(w).Encode(map[string]string{"access_token": "fyd_new", "account": "me@example.com"})
	}))
}

func startTestLogin(t *testing.T) (*BrowserLogin, url.Values) {
	t.Helper()
	var challenge string
	srv := fakeDesktopAuth(t, &challenge)
	t.Cleanup(srv.Close)
	b, err := StartBrowserLogin(srv.URL+"/", "Laptop")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(b.Close)
	u, err := url.Parse(b.AuthURL)
	if err != nil || !strings.HasPrefix(b.AuthURL, srv.URL+"/oauth/desktop/authorize?") {
		t.Fatalf("AuthURL %q", b.AuthURL)
	}
	q := u.Query()
	challenge = q.Get("code_challenge")
	if q.Get("code_challenge_method") != "S256" || q.Get("device") != "Laptop" ||
		!strings.HasPrefix(q.Get("redirect_uri"), "http://127.0.0.1:") {
		t.Fatalf("authorize query %v", q)
	}
	return b, q
}

func browse(t *testing.T, target string) int {
	t.Helper()
	resp, err := http.Get(target)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	return resp.StatusCode
}

func TestBrowserLoginRedeemsTheCode(t *testing.T) {
	b, q := startTestLogin(t)

	// A stray request without the state must not end the sign-in.
	if code := browse(t, q.Get("redirect_uri")+"?code=good-code&state=wrong"); code != http.StatusBadRequest {
		t.Fatalf("wrong state = %d, want 400", code)
	}
	browse(t, q.Get("redirect_uri")+"?code=good-code&state="+url.QueryEscape(q.Get("state")))

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	res, err := b.Wait(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if res.Token != "fyd_new" || res.Account != "me@example.com" {
		t.Fatalf("got %+v", res)
	}
}

func TestBrowserLoginReportsACancelAndARefusal(t *testing.T) {
	tests := []struct {
		name  string
		query string
		want  string
	}{
		{"cancelled", "error=access_denied", "cancelled"},
		{"bad code", "code=stolen", "bad code"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			b, q := startTestLogin(t)
			browse(t, q.Get("redirect_uri")+"?"+tt.query+"&state="+url.QueryEscape(q.Get("state")))
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			_, err := b.Wait(ctx)
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("err = %v, want it to mention %q", err, tt.want)
			}
		})
	}
}

func TestBrowserLoginRefusesAnAddressWithoutAScheme(t *testing.T) {
	if _, err := StartBrowserLogin("files.example.com", "x"); err == nil {
		t.Fatal("accepted a server address with no scheme")
	}
}
