package oidc

import (
	"encoding/base64"
	"encoding/json"
	"strings"
	"testing"
	"time"
)

func idToken(t *testing.T, claims map[string]any) string {
	t.Helper()
	payload, err := json.Marshal(claims)
	if err != nil {
		t.Fatal(err)
	}
	enc := base64.RawURLEncoding.EncodeToString
	// The signature is deliberately nonsense: this package does not verify it,
	// for the reason given in the package comment.
	return enc([]byte(`{"alg":"RS256"}`)) + "." + enc(payload) + ".signature-not-checked"
}

func TestParseIDTokenClaims(t *testing.T) {
	tok := idToken(t, map[string]any{"sub": "abc", "email": "a@b.co"})
	claims, err := parseIDTokenClaims(tok)
	if err != nil {
		t.Fatalf("parseIDTokenClaims: %v", err)
	}
	if claims["sub"] != "abc" {
		t.Errorf("sub = %v, want abc", claims["sub"])
	}

	for _, bad := range []string{"", "one.two", "not-a-token", "a.!!!.c"} {
		if _, err := parseIDTokenClaims(bad); err == nil {
			t.Errorf("parseIDTokenClaims(%q) accepted a malformed token", bad)
		}
	}
}

// The claim checks are what stand in for signature verification here, so each
// one has to actually reject.
func TestCheckClaims(t *testing.T) {
	p := New(Config{Issuer: "https://auth.example.com", ClientID: "fileyard"})
	future := float64(time.Now().Add(time.Hour).Unix())

	base := func() map[string]any {
		return map[string]any{
			"iss": "https://auth.example.com", "sub": "person-1",
			"aud": "fileyard", "exp": future,
			"iat": float64(time.Now().Unix()), "nonce": "n1",
		}
	}

	if err := p.checkClaims(base(), "n1"); err != nil {
		t.Fatalf("a valid token was rejected: %v", err)
	}

	tests := []struct {
		name   string
		mutate func(map[string]any)
		nonce  string
		want   string
	}{
		{"issuer from a different provider", func(c map[string]any) { c["iss"] = "https://evil.example.com" }, "n1", "issuer"},
		{"minted for another application", func(c map[string]any) { c["aud"] = "other-app" }, "n1", "different application"},
		{"expired", func(c map[string]any) { c["exp"] = float64(time.Now().Add(-time.Minute).Unix()) }, "n1", "expired"},
		{"no expiry", func(c map[string]any) { delete(c, "exp") }, "n1", "expiry"},
		{"non-numeric expiry", func(c map[string]any) { c["exp"] = "tomorrow" }, "n1", "expiry"},
		{"no issued-at", func(c map[string]any) { delete(c, "iat") }, "n1", "issued-at"},
		{"future issued-at", func(c map[string]any) { c["iat"] = float64(time.Now().Add(time.Hour).Unix()) }, "n1", "future"},
		{"no subject", func(c map[string]any) { delete(c, "sub") }, "n1", "subject"},
		{"nonce from a different sign-in", func(c map[string]any) {}, "n2", "does not match"},
		{"no nonce at all", func(c map[string]any) { delete(c, "nonce") }, "n1", "does not match"},
		{"no audience", func(c map[string]any) { delete(c, "aud") }, "n1", "different application"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			c := base()
			tt.mutate(c)
			err := p.checkClaims(c, tt.nonce)
			if err == nil {
				t.Fatal("accepted a token that should have been rejected")
			}
			if !strings.Contains(err.Error(), tt.want) {
				t.Errorf("error %q does not mention %q", err, tt.want)
			}
		})
	}
}

// A trailing slash on the issuer is a configuration detail, not a mismatch.
func TestCheckClaimsIgnoresTrailingSlash(t *testing.T) {
	p := New(Config{Issuer: "https://auth.example.com/", ClientID: "fileyard"})
	claims := map[string]any{
		"iss": "https://auth.example.com", "sub": "person-1", "aud": "fileyard",
		"exp": float64(time.Now().Add(time.Hour).Unix()),
		"iat": float64(time.Now().Unix()), "nonce": "n",
	}
	if err := p.checkClaims(claims, "n"); err != nil {
		t.Errorf("trailing slash treated as a mismatch: %v", err)
	}
}

func TestOIDCEndpointsRequireHTTPS(t *testing.T) {
	for _, raw := range []string{"http://auth.example.com", "https://", "https://user:pass@auth.example.com"} {
		if err := requireHTTPSURL("issuer", raw); err == nil {
			t.Errorf("requireHTTPSURL(%q) accepted an unsafe URL", raw)
		}
	}
	if err := requireHTTPSURL("issuer", "https://auth.example.com/tenant"); err != nil {
		t.Errorf("valid HTTPS issuer rejected: %v", err)
	}
}

func TestClaimAudiences(t *testing.T) {
	tests := []struct {
		aud  any
		want bool
	}{
		{"fileyard", true},
		{"other", false},
		{[]any{"other", "fileyard"}, true},
		{[]any{"other"}, false},
		{[]any{}, false},
		{nil, false},
		{42, false},
	}
	for _, tt := range tests {
		got, ok := claimAudiences(tt.aud)
		contains := ok && containsString(got, "fileyard")
		if contains != tt.want {
			t.Errorf("claimAudiences(%#v) contains fileyard = %v, want %v", tt.aud, contains, tt.want)
		}
	}
}

func TestAuthorizedPartyIsRequiredForMultipleAudiences(t *testing.T) {
	p := New(Config{Issuer: "https://auth.example.com", ClientID: "fileyard"})
	base := map[string]any{
		"iss": "https://auth.example.com", "sub": "person-1",
		"aud": []any{"fileyard", "another-client"},
		"exp": float64(time.Now().Add(time.Hour).Unix()),
		"iat": float64(time.Now().Unix()), "nonce": "n",
	}
	if err := p.checkClaims(base, "n"); err == nil {
		t.Fatal("multiple audiences without azp were accepted")
	}
	base["azp"] = "another-client"
	if err := p.checkClaims(base, "n"); err == nil {
		t.Fatal("an azp naming another client was accepted")
	}
	base["azp"] = "fileyard"
	if err := p.checkClaims(base, "n"); err != nil {
		t.Fatalf("the correct azp was rejected: %v", err)
	}
}

func TestIdentityFromClaims(t *testing.T) {
	id := identityFromClaims(map[string]any{
		"sub": "s1", "email": "a@b.co", "name": "Alice",
		"email_verified": true, "groups": []any{"admins", "users"},
	}, "groups")

	if id.Subject != "s1" || id.Email != "a@b.co" || id.Name != "Alice" {
		t.Errorf("unexpected identity: %+v", id)
	}
	if !id.EmailVerified {
		t.Error("email_verified was not read")
	}
	if len(id.Groups) != 2 {
		t.Errorf("groups = %v, want two", id.Groups)
	}
}

// Some providers send email_verified as a string. Reading "false" as verified
// would defeat the check that guards account linking.
func TestEmailVerifiedAsString(t *testing.T) {
	if id := identityFromClaims(map[string]any{"email_verified": "true"}, "groups"); !id.EmailVerified {
		t.Error(`"true" should count as verified`)
	}
	if id := identityFromClaims(map[string]any{"email_verified": "false"}, "groups"); id.EmailVerified {
		t.Error(`"false" must not count as verified`)
	}
	if id := identityFromClaims(map[string]any{"email_verified": "yes"}, "groups"); id.EmailVerified {
		t.Error(`an unrecognised value must not count as verified`)
	}
}

func TestPreferredUsernameFallback(t *testing.T) {
	id := identityFromClaims(map[string]any{"preferred_username": "alice"}, "groups")
	if id.Name != "alice" {
		t.Errorf("Name = %q, want the preferred_username fallback", id.Name)
	}
}

func TestIsAdminAndManagesAdmin(t *testing.T) {
	none := New(Config{Issuer: "https://x", ClientID: "c"})
	if none.ManagesAdmin() {
		t.Error("a provider with no admin groups must not manage admin")
	}
	if none.IsAdmin(&Identity{Groups: []string{"admins"}}) {
		t.Error("without configured groups nothing confers admin")
	}

	p := New(Config{Issuer: "https://x", ClientID: "c", AdminGroups: []string{"fileyard-admins"}})
	if !p.ManagesAdmin() {
		t.Error("configured admin groups should manage admin")
	}
	if !p.IsAdmin(&Identity{Groups: []string{"other", "FILEYARD-ADMINS"}}) {
		t.Error("group matching should be case-insensitive")
	}
	if p.IsAdmin(&Identity{Groups: []string{"users"}}) {
		t.Error("an unrelated group must not confer admin")
	}
}

// userinfo may add claims the ID token omitted, but must not change who the
// token said this is.
func TestMergeIdentity(t *testing.T) {
	dst := &Identity{Subject: "s1", Email: "a@b.co"}
	mergeIdentity(dst, &Identity{Email: "other@evil.co", Name: "Alice", EmailVerified: true, Groups: []string{"g"}})

	if dst.Email != "a@b.co" {
		t.Errorf("Email = %q, want the ID token's address to win", dst.Email)
	}
	if dst.Name != "Alice" || dst.EmailVerified || len(dst.Groups) != 1 {
		t.Errorf("gaps were not filled: %+v", dst)
	}
	mergeIdentity(dst, &Identity{Email: "A@B.CO", EmailVerified: true})
	if !dst.EmailVerified {
		t.Error("verification for the same email was not merged")
	}
}

func TestMergeUserInfoRequiresTheSameSubject(t *testing.T) {
	dst := &Identity{Subject: "id-token-sub", Email: "victim@example.com"}
	err := mergeUserInfo(dst, &Identity{
		Subject: "different-sub", Email: "victim@example.com", EmailVerified: true,
		Groups: []string{"admins"},
	})
	if err == nil {
		t.Fatal("userinfo for another subject was merged")
	}
	if dst.EmailVerified || len(dst.Groups) != 0 {
		t.Fatalf("mismatched userinfo changed the identity: %+v", dst)
	}
}

func TestRandomStringIsUnique(t *testing.T) {
	seen := map[string]bool{}
	for i := 0; i < 100; i++ {
		s, err := RandomString()
		if err != nil {
			t.Fatal(err)
		}
		if len(s) < 40 {
			t.Fatalf("value is too short to be unguessable: %q", s)
		}
		if seen[s] {
			t.Fatal("RandomString repeated a value")
		}
		seen[s] = true
	}
}
