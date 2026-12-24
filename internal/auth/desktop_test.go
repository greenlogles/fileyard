package auth

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"strings"
	"testing"
	"time"
)

func pkcePair() (verifier, challenge string) {
	verifier = strings.Repeat("v", 50)
	sum := sha256.Sum256([]byte(verifier))
	return verifier, base64.RawURLEncoding.EncodeToString(sum[:])
}

func TestValidLoopbackRedirect(t *testing.T) {
	tests := []struct {
		uri string
		ok  bool
	}{
		{"http://127.0.0.1:53682/callback", true},
		{"http://[::1]:53682/callback", true},
		{"http://127.0.0.1/callback", false},  // no port
		{"http://localhost:53682/cb", false},  // may not resolve to loopback
		{"https://127.0.0.1:53682/cb", false}, // the listener speaks plain http
		{"http://evil.example:53682/cb", false},
		{"http://10.0.0.5:53682/cb", false},
		{"http://user@127.0.0.1:53682/cb", false},
		{"http://127.0.0.1:53682/cb#frag", false},
		{"fileyard://callback", false},
	}
	for _, tt := range tests {
		err := ValidLoopbackRedirect(tt.uri)
		if (err == nil) != tt.ok {
			t.Errorf("%s: err = %v, want ok=%v", tt.uri, err, tt.ok)
		}
	}
}

func TestDesktopSignInIssuesAScopedToken(t *testing.T) {
	ctx := context.Background()
	s := newTestService(t)
	u, _ := s.CreateUser(ctx, "dev@example.com", "password123", "Dev", false)
	d := NewDesktopAuth(s)
	verifier, challenge := pkcePair()
	req := DesktopRequest{RedirectURI: "http://127.0.0.1:5000/cb", State: "st", Challenge: challenge, Device: "  Office   PC "}

	code, err := d.Issue(u.ID, req, DefaultDesktopTokenTTL)
	if err != nil {
		t.Fatal(err)
	}
	tok, user, err := d.Exchange(ctx, code, verifier, req.RedirectURI)
	if err != nil {
		t.Fatalf("exchange: %v", err)
	}
	if user.ID != u.ID || tok.Name != "Desktop: Office PC" {
		t.Errorf("token %q for %s", tok.Name, user.ID)
	}
	if strings.Join(tok.Scopes, ",") != strings.Join(normalizeScopes(ClientTokenScopes), ",") {
		t.Errorf("scopes %v, want the client set %v", tok.Scopes, ClientTokenScopes)
	}
	if got, err := s.VerifyAppToken(ctx, tok.Token); err != nil || got.ID != u.ID {
		t.Fatalf("issued token does not verify: %v", err)
	}

	if _, _, err := d.Exchange(ctx, code, verifier, req.RedirectURI); !errors.Is(err, ErrDesktopGrant) {
		t.Fatalf("second use of a code: %v, want ErrDesktopGrant", err)
	}
}

func TestMobileRedirectIsMatchedExactly(t *testing.T) {
	d := NewDesktopAuth(nil)
	_, challenge := pkcePair()
	for uri, ok := range map[string]bool{
		"app.fileyard:/oauth":     true,
		"app.fileyard:/other":     false,
		"app.fileyard:/oauth?a=b": false,
		"app.fileyard://evil/":    false,
		"APP.FILEYARD:/oauth":     false,
		"fileyard:/oauth":         false,
		"intent:/oauth":           false,
	} {
		err := d.Validate(DesktopRequest{RedirectURI: uri, State: "s", Challenge: challenge})
		if (err == nil) != ok {
			t.Errorf("%s: err = %v, want ok=%v", uri, err, ok)
		}
	}
}

func TestDesktopCodeIsBurnedByAWrongAttempt(t *testing.T) {
	ctx := context.Background()
	s := newTestService(t)
	u, _ := s.CreateUser(ctx, "dev@example.com", "password123", "Dev", false)
	d := NewDesktopAuth(s)
	verifier, challenge := pkcePair()
	req := DesktopRequest{RedirectURI: "http://127.0.0.1:5000/cb", State: "st", Challenge: challenge}

	tests := []struct {
		name     string
		verifier string
		redirect string
		advance  time.Duration
	}{
		{"wrong verifier", strings.Repeat("x", 50), req.RedirectURI, 0},
		{"different redirect", verifier, "http://127.0.0.1:5001/cb", 0},
		{"expired", verifier, req.RedirectURI, DesktopCodeTTL + time.Second},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			now := time.Now()
			d.now = func() time.Time { return now }
			code, err := d.Issue(u.ID, req, DefaultDesktopTokenTTL)
			if err != nil {
				t.Fatal(err)
			}
			d.now = func() time.Time { return now.Add(tt.advance) }
			if _, _, err := d.Exchange(ctx, code, tt.verifier, tt.redirect); !errors.Is(err, ErrDesktopGrant) {
				t.Fatalf("err = %v, want ErrDesktopGrant", err)
			}
			// Burned: the right verifier no longer works either.
			d.now = func() time.Time { return now }
			if _, _, err := d.Exchange(ctx, code, verifier, req.RedirectURI); !errors.Is(err, ErrDesktopGrant) {
				t.Fatalf("retry after a failed attempt: %v, want ErrDesktopGrant", err)
			}
		})
	}
}

func TestDesktopRequestValidation(t *testing.T) {
	_, challenge := pkcePair()
	d := NewDesktopAuth(nil)
	ok := DesktopRequest{RedirectURI: "http://127.0.0.1:5000/cb", State: "st", Challenge: challenge}
	if err := d.Validate(ok); err != nil {
		t.Fatalf("valid request refused: %v", err)
	}
	bad := []DesktopRequest{
		{RedirectURI: ok.RedirectURI, Challenge: challenge},
		{RedirectURI: ok.RedirectURI, State: "st", Challenge: "short"},
		{RedirectURI: "https://evil.example/cb", State: "st", Challenge: challenge},
	}
	for _, r := range bad {
		if err := d.Validate(r); !errors.Is(err, ErrDesktopRequest) {
			t.Errorf("%+v: err = %v, want ErrDesktopRequest", r, err)
		}
	}
}

func TestDesktopSignInRefusesADisabledAccount(t *testing.T) {
	ctx := context.Background()
	s := newTestService(t)
	u, _ := s.CreateUser(ctx, "dev@example.com", "password123", "Dev", false)
	d := NewDesktopAuth(s)
	verifier, challenge := pkcePair()
	req := DesktopRequest{RedirectURI: "http://127.0.0.1:5000/cb", State: "st", Challenge: challenge}
	code, _ := d.Issue(u.ID, req, DefaultDesktopTokenTTL)
	if err := s.SetDisabled(ctx, u.ID, true); err != nil {
		t.Fatal(err)
	}
	if _, _, err := d.Exchange(ctx, code, verifier, req.RedirectURI); !errors.Is(err, ErrAccountDisabled) {
		t.Fatalf("err = %v, want ErrAccountDisabled", err)
	}
}
