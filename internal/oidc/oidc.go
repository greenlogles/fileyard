// Package oidc signs users in through an external identity provider: any that
// speaks OpenID Connect and publishes a discovery document.
//
// # Why there is no JWT library here
//
// This implements the confidential-client authorization code flow, and only
// that flow. The ID token is therefore fetched by this server directly from the
// provider's token endpoint over TLS, using a client secret -- not handed to us
// by the browser. OpenID Connect Core 3.1.3.7 says signature validation MAY be
// skipped when the token arrives that way, because TLS server authentication
// already establishes who sent it.
//
// That is what lets this be stdlib-only: no JWKS fetching, no key rotation, no
// JWT dependency, and the static single binary stays intact. The claims are
// still checked -- issuer, audience, expiry, and the nonce this server
// generated -- because those guard against a token that is genuine but meant
// for someone or something else.
//
// This reasoning holds *only* for the code flow. If implicit or hybrid flow is
// ever added, tokens would arrive through the browser, where the channel proves
// nothing, and signature verification would become mandatory. Do not add those
// flows without adding verification first.
package oidc

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
)

var (
	ErrNotConfigured   = errors.New("single sign-on is not configured")
	ErrNoEmail         = errors.New("the identity provider returned no email address")
	ErrEmailUnverified = errors.New("the identity provider has not verified that email address")
)

type Config struct {
	// Issuer is the provider's base URL, e.g. https://auth.example.com.
	Issuer       string
	ClientID     string
	ClientSecret string
	// RedirectURL must match what is registered with the provider.
	RedirectURL string
	// Scopes requested. openid is always included.
	Scopes []string
	// Name is what the sign-in button says, e.g. "My login".
	Name string
	// AllowSignup creates an account for an unrecognised identity. When false,
	// only people who already have an account can use SSO -- which is the safer
	// default for a provider shared with other applications.
	AllowSignup bool
	// AdminGroups grant admin rights when present in the groups claim. Empty
	// means the provider never confers admin.
	AdminGroups []string
	// GroupsClaim names the claim holding group membership.
	GroupsClaim string
}

// discovery is the subset of the provider metadata this package uses.
type discovery struct {
	Issuer      string   `json:"issuer"`
	AuthURL     string   `json:"authorization_endpoint"`
	TokenURL    string   `json:"token_endpoint"`
	UserInfoURL string   `json:"userinfo_endpoint"`
	PKCEMethods []string `json:"code_challenge_methods_supported"`
}

type Provider struct {
	cfg  Config
	http *http.Client

	mu    sync.Mutex
	disco *discovery
	// discoveredAt bounds how long metadata is cached. Providers rotate
	// endpoints rarely, but an hour keeps a reconfigured provider from needing
	// a restart here.
	discoveredAt time.Time
}

func New(cfg Config) *Provider {
	if len(cfg.Scopes) == 0 {
		cfg.Scopes = []string{"openid", "profile", "email"}
	}
	if cfg.GroupsClaim == "" {
		cfg.GroupsClaim = "groups"
	}
	if cfg.Name == "" {
		cfg.Name = "single sign-on"
	}
	return &Provider{
		cfg: cfg,
		// A bounded timeout: a hung identity provider must not hold a request
		// goroutine open indefinitely. Redirects may never downgrade TLS: a
		// token request carries both the client secret and authorization code.
		http: &http.Client{
			Timeout: 15 * time.Second,
			CheckRedirect: func(req *http.Request, via []*http.Request) error {
				if !strings.EqualFold(req.URL.Scheme, "https") {
					return errors.New("OIDC redirect refused a non-HTTPS destination")
				}
				if len(via) >= 10 {
					return errors.New("too many OIDC redirects")
				}
				return nil
			},
		},
	}
}

func (p *Provider) Enabled() bool {
	return p != nil && p.cfg.Issuer != "" && p.cfg.ClientID != ""
}

func (p *Provider) Name() string       { return p.cfg.Name }
func (p *Provider) AllowsSignup() bool { return p.cfg.AllowSignup }

// RedirectURL is the callback address registered with the provider.
func (p *Provider) RedirectURL() string { return p.cfg.RedirectURL }

// Check proves the issuer answers with usable metadata. It cannot prove the
// client ID or secret: a provider only looks at those during a sign-in.
func (p *Provider) Check(ctx context.Context) error {
	_, err := p.metadata(ctx)
	return err
}

// ManagesAdmin reports whether admin rights come from the provider's groups.
//
// When no admin groups are configured, the provider has no opinion about admin
// at all and must not be allowed to express one: syncing regardless would read
// "not in any admin group" as "should not be admin" and demote every locally
// granted admin the first time they signed in through SSO.
func (p *Provider) ManagesAdmin() bool { return len(p.cfg.AdminGroups) > 0 }

// metadata fetches and caches the provider's discovery document.
func (p *Provider) metadata(ctx context.Context) (*discovery, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.disco != nil && time.Since(p.discoveredAt) < time.Hour {
		return p.disco, nil
	}

	if err := requireHTTPSURL("issuer", p.cfg.Issuer); err != nil {
		return nil, err
	}
	u := strings.TrimRight(p.cfg.Issuer, "/") + "/.well-known/openid-configuration"
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return nil, fmt.Errorf("build discovery request: %w", err)
	}
	resp, err := p.http.Do(req)
	if err != nil {
		return nil, fmt.Errorf("fetch %s: %w", u, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("discovery %s returned %s", u, resp.Status)
	}

	var d discovery
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&d); err != nil {
		return nil, fmt.Errorf("%s is not an OpenID Connect discovery document: %w", u, err)
	}
	if d.AuthURL == "" || d.TokenURL == "" {
		return nil, fmt.Errorf("discovery document from %s is missing endpoints", u)
	}
	for label, endpoint := range map[string]string{
		"authorization endpoint": d.AuthURL,
		"token endpoint":         d.TokenURL,
		"userinfo endpoint":      d.UserInfoURL,
	} {
		if endpoint != "" {
			if err := requireHTTPSURL(label, endpoint); err != nil {
				return nil, err
			}
		}
	}
	// The issuer in the document is what tokens will claim, and it is what we
	// compare against later; a mismatch with the configured issuer is a
	// misconfiguration worth refusing rather than papering over.
	if d.Issuer == "" {
		return nil, fmt.Errorf("discovery document from %s is missing its issuer", u)
	}
	if strings.TrimRight(d.Issuer, "/") != strings.TrimRight(p.cfg.Issuer, "/") {
		return nil, fmt.Errorf("provider says its issuer is %q, but it is configured as %q",
			d.Issuer, p.cfg.Issuer)
	}

	p.disco = &d
	p.discoveredAt = time.Now()
	return &d, nil
}

func requireHTTPSURL(label, raw string) error {
	u, err := url.Parse(raw)
	if err != nil || !strings.EqualFold(u.Scheme, "https") || u.Host == "" ||
		u.User != nil || u.Fragment != "" {
		return fmt.Errorf("OIDC %s must be an HTTPS URL", label)
	}
	return nil
}

// AuthCodeURL builds the URL to send the browser to.
//
// PKCE is always used, even though this is a confidential client with a secret.
// It costs nothing and closes the authorization-code interception window if the
// secret ever leaks or the provider is misconfigured to treat us as public.
func (p *Provider) AuthCodeURL(ctx context.Context, state, nonce, verifier string) (string, error) {
	if !p.Enabled() {
		return "", ErrNotConfigured
	}
	d, err := p.metadata(ctx)
	if err != nil {
		return "", err
	}

	sum := sha256.Sum256([]byte(verifier))
	q := url.Values{
		"response_type":         {"code"},
		"client_id":             {p.cfg.ClientID},
		"redirect_uri":          {p.cfg.RedirectURL},
		"scope":                 {strings.Join(p.cfg.Scopes, " ")},
		"state":                 {state},
		"nonce":                 {nonce},
		"code_challenge":        {base64.RawURLEncoding.EncodeToString(sum[:])},
		"code_challenge_method": {"S256"},
	}

	sep := "?"
	if strings.Contains(d.AuthURL, "?") {
		sep = "&"
	}
	return d.AuthURL + sep + q.Encode(), nil
}

// Identity is who the provider says this is.
type Identity struct {
	Subject       string
	Email         string
	EmailVerified bool
	Name          string
	Groups        []string
	Issuer        string
}

// IsAdmin reports whether the provider's groups confer admin rights.
func (p *Provider) IsAdmin(id *Identity) bool {
	if len(p.cfg.AdminGroups) == 0 {
		return false
	}
	for _, want := range p.cfg.AdminGroups {
		for _, has := range id.Groups {
			if strings.EqualFold(want, has) {
				return true
			}
		}
	}
	return false
}

type tokenResponse struct {
	AccessToken string `json:"access_token"`
	IDToken     string `json:"id_token"`
	TokenType   string `json:"token_type"`
	Error       string `json:"error"`
	ErrorDesc   string `json:"error_description"`
}

// Exchange trades the authorization code for an identity.
func (p *Provider) Exchange(ctx context.Context, code, verifier, nonce string) (*Identity, error) {
	if !p.Enabled() {
		return nil, ErrNotConfigured
	}
	d, err := p.metadata(ctx)
	if err != nil {
		return nil, err
	}

	form := url.Values{
		"grant_type":    {"authorization_code"},
		"code":          {code},
		"redirect_uri":  {p.cfg.RedirectURL},
		"client_id":     {p.cfg.ClientID},
		"code_verifier": {verifier},
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, d.TokenURL, strings.NewReader(form.Encode()))
	if err != nil {
		return nil, fmt.Errorf("build token request: %w", err)
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")
	if p.cfg.ClientSecret != "" {
		// client_secret_basic is what providers assume when a secret exists.
		req.SetBasicAuth(url.QueryEscape(p.cfg.ClientID), url.QueryEscape(p.cfg.ClientSecret))
	}

	resp, err := p.http.Do(req)
	if err != nil {
		return nil, fmt.Errorf("token exchange: %w", err)
	}
	defer resp.Body.Close()

	var tok tokenResponse
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&tok); err != nil {
		return nil, fmt.Errorf("parse token response: %w", err)
	}
	if tok.Error != "" {
		return nil, fmt.Errorf("identity provider refused the code: %s %s", tok.Error, tok.ErrorDesc)
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("token endpoint returned %s", resp.Status)
	}
	if tok.IDToken == "" {
		return nil, errors.New("identity provider returned no ID token")
	}

	claims, err := parseIDTokenClaims(tok.IDToken)
	if err != nil {
		return nil, err
	}
	if err := p.checkClaims(claims, nonce); err != nil {
		return nil, err
	}

	id := identityFromClaims(claims, p.cfg.GroupsClaim)

	// The userinfo endpoint is authoritative and often carries claims the ID
	// token omits -- some providers keep groups there unless asked
	// otherwise. Failure is not fatal: the ID token already identified the user.
	if d.UserInfoURL != "" && tok.AccessToken != "" {
		if ui, err := p.userInfo(ctx, d.UserInfoURL, tok.AccessToken); err == nil {
			if err := mergeUserInfo(id, identityFromClaims(ui, p.cfg.GroupsClaim)); err != nil {
				return nil, err
			}
		}
	}

	if id.Subject == "" {
		return nil, errors.New("identity provider returned no subject claim")
	}
	if id.Email == "" {
		return nil, ErrNoEmail
	}
	id.Issuer = p.cfg.Issuer
	return id, nil
}

func (p *Provider) userInfo(ctx context.Context, endpoint, accessToken string) (map[string]any, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+accessToken)
	req.Header.Set("Accept", "application/json")

	resp, err := p.http.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("userinfo returned %s", resp.Status)
	}
	var claims map[string]any
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&claims); err != nil {
		return nil, err
	}
	return claims, nil
}

// parseIDTokenClaims decodes the payload without verifying the signature. See
// the package comment: this is sound for the code flow and nothing else.
func parseIDTokenClaims(idToken string) (map[string]any, error) {
	parts := strings.Split(idToken, ".")
	if len(parts) != 3 {
		return nil, errors.New("malformed ID token")
	}
	payload, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return nil, fmt.Errorf("decode ID token payload: %w", err)
	}
	var claims map[string]any
	if err := json.Unmarshal(payload, &claims); err != nil {
		return nil, fmt.Errorf("parse ID token claims: %w", err)
	}
	return claims, nil
}

// checkClaims rejects a token that is genuine but not for us or not for now.
func (p *Provider) checkClaims(claims map[string]any, nonce string) error {
	if iss, _ := claims["iss"].(string); strings.TrimRight(iss, "/") != strings.TrimRight(p.cfg.Issuer, "/") {
		return fmt.Errorf("ID token issuer %q does not match %q", iss, p.cfg.Issuer)
	}
	audiences, ok := claimAudiences(claims["aud"])
	if !ok || !containsString(audiences, p.cfg.ClientID) {
		return errors.New("ID token was issued for a different application")
	}
	// azp identifies the party the provider authorized when an ID token names
	// more than one audience. It is mandatory in that case, and if present in
	// any case it must name us; otherwise a token shared among several clients
	// can be replayed at the wrong one.
	azp, hasAZP := claims["azp"]
	authorizedParty, azpIsString := azp.(string)
	if (len(audiences) > 1 && !hasAZP) ||
		(hasAZP && (!azpIsString || authorizedParty != p.cfg.ClientID)) {
		return errors.New("ID token authorized party does not match this application")
	}
	if sub, ok := claims["sub"].(string); !ok || sub == "" {
		return errors.New("ID token has no valid subject")
	}
	// exp is mandatory in an ID token. Previously, a missing or wrongly typed
	// value skipped this check entirely and made the token effectively immortal.
	exp, ok := claims["exp"].(float64)
	if !ok || math.IsNaN(exp) || math.IsInf(exp, 0) || exp <= 0 || exp > math.MaxInt64 {
		return errors.New("ID token has no valid expiry")
	}
	// An expired token is one that was captured earlier and replayed.
	if !time.Now().Before(time.Unix(int64(exp), 0)) {
		return errors.New("ID token has expired")
	}
	// iat is a required ID-token claim. A small clock-skew allowance avoids
	// rejecting a correctly minted token when the two homelab clocks differ by
	// a minute or two, while still refusing a token dated implausibly ahead.
	iat, ok := claims["iat"].(float64)
	if !ok || math.IsNaN(iat) || math.IsInf(iat, 0) || iat <= 0 || iat > math.MaxInt64 {
		return errors.New("ID token has no valid issued-at time")
	}
	if time.Unix(int64(iat), 0).After(time.Now().Add(5 * time.Minute)) {
		return errors.New("ID token was issued in the future")
	}
	// The nonce ties this token to the sign-in this browser started, which is
	// what stops a token obtained elsewhere from being injected here.
	if got, _ := claims["nonce"].(string); got != nonce {
		return errors.New("ID token does not match this sign-in attempt")
	}
	return nil
}

func claimAudiences(aud any) ([]string, bool) {
	switch v := aud.(type) {
	case string:
		if v == "" {
			return nil, false
		}
		return []string{v}, true
	case []any:
		if len(v) == 0 {
			return nil, false
		}
		out := make([]string, 0, len(v))
		for _, item := range v {
			s, ok := item.(string)
			if !ok || s == "" {
				return nil, false
			}
			out = append(out, s)
		}
		return out, true
	}
	return nil, false
}

func containsString(items []string, want string) bool {
	for _, item := range items {
		if item == want {
			return true
		}
	}
	return false
}

func identityFromClaims(claims map[string]any, groupsClaim string) *Identity {
	id := &Identity{}
	id.Subject, _ = claims["sub"].(string)
	id.Email, _ = claims["email"].(string)
	id.Name, _ = claims["name"].(string)
	if id.Name == "" {
		id.Name, _ = claims["preferred_username"].(string)
	}

	switch v := claims["email_verified"].(type) {
	case bool:
		id.EmailVerified = v
	case string:
		// Some providers send it as a string. Treating "false" as verified
		// would defeat the check entirely.
		id.EmailVerified = v == "true"
	}

	if raw, ok := claims[groupsClaim]; ok {
		switch v := raw.(type) {
		case []any:
			for _, g := range v {
				if s, ok := g.(string); ok {
					id.Groups = append(id.Groups, s)
				}
			}
		case string:
			id.Groups = strings.Fields(v)
		}
	}
	return id
}

// mergeUserInfo binds UserInfo to the ID token. OIDC requires the two subject
// values to match; without that check a response about a different account
// could supply the verified email or admin groups used for local authorization.
func mergeUserInfo(dst, src *Identity) error {
	if dst.Subject == "" || src.Subject == "" || src.Subject != dst.Subject {
		return errors.New("userinfo subject does not match the ID token")
	}
	mergeIdentity(dst, src)
	return nil
}

// mergeIdentity fills gaps in dst from src without overwriting what is already
// known. Verification belongs to the email address that was verified: a true
// flag next to a different UserInfo address must not bless the ID token's one.
func mergeIdentity(dst, src *Identity) {
	if dst.Email == "" {
		dst.Email = src.Email
		dst.EmailVerified = src.EmailVerified
	} else if strings.EqualFold(dst.Email, src.Email) && src.EmailVerified {
		dst.EmailVerified = true
	}
	if dst.Name == "" {
		dst.Name = src.Name
	}
	if len(dst.Groups) == 0 {
		dst.Groups = src.Groups
	}
}

// RandomString returns a URL-safe random value for state, nonce, and the PKCE
// verifier.
func RandomString() (string, error) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", fmt.Errorf("generate random value: %w", err)
	}
	return base64.RawURLEncoding.EncodeToString(b), nil
}
