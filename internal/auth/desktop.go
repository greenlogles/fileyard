package auth

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"errors"
	"fmt"
	"net"
	"net/url"
	"strings"
	"sync"
	"time"
)

// Desktop sign-in follows OAuth 2.0 for native apps (RFC 8252): the desktop
// client opens the system browser on the server's authorize page, the user
// signs in there with whatever the web UI supports -- password, second
// factor, single sign-on -- and approves the device, and the browser is
// redirected to a listener the client runs on the loopback interface. The
// client then trades the one-time code, with its PKCE verifier, for an
// ordinary scoped app token.
//
// So a password never passes through the desktop client at all, and nothing
// the client has to implement changes when the server adds a login method.
//
// The Android app signs in the same way. A phone app can be suspended while
// the browser is in front, so instead of a loopback listener it receives the
// code on a private-use URI scheme (RFC 8252 section 7.1): see MobileRedirect.
//
// Codes live in memory. The server runs as one replica by design, a code is
// good for five minutes, and a restart in that window costs one more click.

var (
	ErrDesktopRequest = errors.New("invalid desktop sign-in request")
	ErrDesktopGrant   = errors.New("desktop sign-in code is invalid or expired")
)

// DefaultDesktopTokenTTL is how long a desktop token lives unless the person
// approving it picks otherwise. A year keeps a forgotten laptop from holding
// a working credential forever, at the cost of one browser sign-in a year.
const DefaultDesktopTokenTTL = 365 * 24 * time.Hour

// DesktopTokenTTLs are the lifetimes the consent page offers, keyed by the
// form value in days. Zero is the explicit "never expires" choice.
var DesktopTokenTTLs = map[string]time.Duration{
	"30":  30 * 24 * time.Hour,
	"90":  90 * 24 * time.Hour,
	"365": DefaultDesktopTokenTTL,
	"0":   0,
}

const (
	DesktopCodeTTL   = 5 * time.Minute
	desktopCodeLimit = 1000
	desktopCodePre   = "fyd_dc_"
)

// MobileRedirect is the one non-loopback redirect accepted, compared exactly.
// Another app on the phone can claim the same scheme and see the code, which
// is why PKCE is mandatory and why the consent page is never skipped.
// The Android manifest declares the same address.
const MobileRedirect = "app.fileyard:/oauth"

// DesktopRequest is what the client puts on the authorize URL.
type DesktopRequest struct {
	RedirectURI string
	State       string
	Challenge   string
	Device      string
}

// Mobile reports whether the request came from a phone app.
func (r DesktopRequest) Mobile() bool { return r.RedirectURI == MobileRedirect }

type desktopCode struct {
	userID      string
	challenge   string
	redirectURI string
	device      string
	tokenTTL    time.Duration
	expires     time.Time
}

// DesktopAuth issues and redeems desktop sign-in codes.
type DesktopAuth struct {
	svc *Service
	now func() time.Time

	mu    sync.Mutex
	codes map[string]desktopCode // keyed by HashToken(code)
}

func NewDesktopAuth(svc *Service) *DesktopAuth {
	return &DesktopAuth{svc: svc, now: time.Now, codes: map[string]desktopCode{}}
}

// Validate checks a request before anything is shown or redirected. The
// redirect must be MobileRedirect or a loopback address with a port: that is
// what keeps the code on the machine that asked for it (RFC 8252 section 7),
// and what keeps the authorize page from being an open redirect.
func (d *DesktopAuth) Validate(req DesktopRequest) error {
	if !req.Mobile() {
		if err := ValidLoopbackRedirect(req.RedirectURI); err != nil {
			return err
		}
	}
	if req.State == "" || len(req.State) > 512 {
		return fmt.Errorf("%w: state is required", ErrDesktopRequest)
	}
	if !validChallenge(req.Challenge) {
		return fmt.Errorf("%w: an S256 code_challenge is required", ErrDesktopRequest)
	}
	return nil
}

// ValidLoopbackRedirect accepts http://127.0.0.1:PORT/... and
// http://[::1]:PORT/... only. "localhost" is refused, as RFC 8252 advises:
// it can resolve to something other than the loopback interface.
func ValidLoopbackRedirect(raw string) error {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "http" || u.User != nil || u.Fragment != "" || u.Port() == "" {
		return fmt.Errorf("%w: redirect_uri must be http://127.0.0.1:PORT/...", ErrDesktopRequest)
	}
	ip := net.ParseIP(u.Hostname())
	if ip == nil || !ip.IsLoopback() {
		return fmt.Errorf("%w: redirect_uri must be a loopback address", ErrDesktopRequest)
	}
	return nil
}

// DeviceName is the client-supplied name, trimmed to something that fits a
// token's name column and a consent page.
func DeviceName(raw string) string {
	name := strings.Join(strings.Fields(raw), " ")
	if name == "" {
		return "Desktop"
	}
	if r := []rune(name); len(r) > 40 {
		name = string(r[:40])
	}
	return name
}

// Issue records an approved request and returns the code to redirect with.
// tokenTTL is the lifetime of the token the code will become; zero means it
// never expires.
func (d *DesktopAuth) Issue(userID string, req DesktopRequest, tokenTTL time.Duration) (string, error) {
	if err := d.Validate(req); err != nil {
		return "", err
	}
	if tokenTTL < 0 {
		return "", fmt.Errorf("%w: invalid token lifetime", ErrDesktopRequest)
	}
	raw, err := NewToken()
	if err != nil {
		return "", err
	}
	code := desktopCodePre + raw

	d.mu.Lock()
	defer d.mu.Unlock()
	now := d.now()
	for k, c := range d.codes {
		if now.After(c.expires) {
			delete(d.codes, k)
		}
	}
	if len(d.codes) >= desktopCodeLimit {
		return "", fmt.Errorf("%w: too many sign-ins in progress, try again shortly", ErrDesktopRequest)
	}
	d.codes[HashToken(code)] = desktopCode{
		userID: userID, challenge: req.Challenge, redirectURI: req.RedirectURI,
		device: DeviceName(req.Device), tokenTTL: tokenTTL, expires: now.Add(DesktopCodeTTL),
	}
	return code, nil
}

// Exchange redeems a code for a new app token. A code is consumed by the
// first attempt, right or wrong, so an intercepted code cannot be retried
// against the verifier.
func (d *DesktopAuth) Exchange(ctx context.Context, code, verifier, redirectURI string) (*AppToken, *User, error) {
	d.mu.Lock()
	key := HashToken(code)
	c, ok := d.codes[key]
	delete(d.codes, key)
	d.mu.Unlock()

	if !ok || d.now().After(c.expires) || c.redirectURI != redirectURI || !verifierMatches(verifier, c.challenge) {
		return nil, nil, ErrDesktopGrant
	}
	u, err := d.svc.GetUser(ctx, c.userID)
	if err != nil {
		return nil, nil, ErrDesktopGrant
	}
	if u.Disabled {
		return nil, nil, ErrAccountDisabled
	}
	prefix := "Desktop: "
	if c.redirectURI == MobileRedirect {
		prefix = "Mobile: "
	}
	t, err := d.svc.CreateAppTokenScoped(ctx, u.ID, prefix+c.device, c.tokenTTL, ClientTokenScopes)
	if err != nil {
		return nil, nil, err
	}
	return t, u, nil
}

func validChallenge(c string) bool {
	if len(c) != 43 {
		return false
	}
	_, err := base64.RawURLEncoding.DecodeString(c)
	return err == nil
}

// verifierMatches checks RFC 7636 S256: the verifier is 43-128 characters and
// its SHA-256, base64url-encoded, is the challenge.
func verifierMatches(verifier, challenge string) bool {
	if len(verifier) < 43 || len(verifier) > 128 {
		return false
	}
	sum := sha256.Sum256([]byte(verifier))
	got := base64.RawURLEncoding.EncodeToString(sum[:])
	return subtle.ConstantTimeCompare([]byte(got), []byte(challenge)) == 1
}
