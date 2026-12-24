package oidc

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/greenlogles/fileyard/internal/secret"
	"github.com/greenlogles/fileyard/internal/settings"
)

// CallbackPath is where the provider returns the browser to on this server.
const CallbackPath = "/api/auth/oidc/callback"

// ErrInvalidSettings wraps every refusal an admin can fix in the form.
var ErrInvalidSettings = errors.New("invalid single sign-on settings")

// Settings is a provider as an admin edits it. The client secret is never
// part of it on the way out: HasSecret says only that one is stored.
type Settings struct {
	Issuer      string `json:"issuer"`
	ClientID    string `json:"clientId"`
	Name        string `json:"name"`
	RedirectURL string `json:"redirectUrl"`
	AllowSignup bool   `json:"allowSignup"`
	HasSecret   bool   `json:"hasSecret"`
}

// stored is the row in the settings table.
type stored struct {
	Issuer      string `json:"issuer"`
	ClientID    string `json:"clientId"`
	SecretEnc   string `json:"secretEnc"`
	Name        string `json:"name"`
	RedirectURL string `json:"redirectUrl"`
	AllowSignup bool   `json:"allowSignup"`
}

// Manager holds the provider in use, which an admin may replace while the
// server runs. A provider from flags or the environment is passed in as fixed
// and is never replaced; the caller refuses edits then.
type Manager struct {
	store *settings.Store
	box   *secret.Box
	// callback comes from the server's configuration and wins over a saved
	// one. Empty when no base URL is configured.
	callback string
	// transport is nil outside tests.
	transport http.RoundTripper

	saveMu sync.Mutex
	cur    atomic.Pointer[Provider]
}

func NewManager(store *settings.Store, box *secret.Box, fixed *Provider, callback string) *Manager {
	m := &Manager{store: store, box: box, callback: callback}
	m.cur.Store(fixed)
	return m
}

// Provider returns the provider in use, or nil. Take it once per request: a
// second call may return a different one.
func (m *Manager) Provider() *Provider {
	if m == nil {
		return nil
	}
	return m.cur.Load()
}

// Callback is the address fixed by the server's configuration, or "".
func (m *Manager) Callback() string { return m.callback }

// Load starts the provider saved by an admin, if there is one.
func (m *Manager) Load(ctx context.Context) error {
	st, err := m.read(ctx)
	if err != nil || st == nil {
		return err
	}
	clientSecret, err := m.box.Decrypt(st.SecretEnc)
	if err != nil {
		return fmt.Errorf("read the saved client secret: %w", err)
	}
	m.cur.Store(m.provider(*st, clientSecret))
	return nil
}

// Settings describes the provider: the one in use when it is fixed, otherwise
// the saved one, even when that could not be started.
func (m *Manager) Settings(ctx context.Context, fixed bool) (Settings, error) {
	if fixed {
		p := m.Provider()
		if p == nil {
			return Settings{RedirectURL: m.callback}, nil
		}
		return Settings{Issuer: p.cfg.Issuer, ClientID: p.cfg.ClientID, Name: p.cfg.Name,
			RedirectURL: p.cfg.RedirectURL, AllowSignup: p.cfg.AllowSignup, HasSecret: p.cfg.ClientSecret != ""}, nil
	}
	st, err := m.read(ctx)
	if err != nil {
		return Settings{}, err
	}
	if st == nil {
		return Settings{RedirectURL: m.callback}, nil
	}
	_, secretErr := m.box.Decrypt(st.SecretEnc)
	return Settings{Issuer: st.Issuer, ClientID: st.ClientID, Name: st.Name,
		RedirectURL: m.redirect(*st), AllowSignup: st.AllowSignup, HasSecret: secretErr == nil}, nil
}

// Save checks a provider, stores it and switches to it. An empty clientSecret
// keeps the stored one, but only for the same issuer and client: otherwise
// pointing the issuer at another host would send that host the secret.
func (m *Manager) Save(ctx context.Context, in Settings, clientSecret, userID string) error {
	m.saveMu.Lock()
	defer m.saveMu.Unlock()

	st := stored{
		Issuer: strings.TrimSpace(in.Issuer), ClientID: strings.TrimSpace(in.ClientID),
		Name: strings.TrimSpace(in.Name), RedirectURL: strings.TrimSpace(in.RedirectURL),
		AllowSignup: in.AllowSignup,
	}
	if err := requireHTTPSURL("issuer", st.Issuer); err != nil || strings.Contains(st.Issuer, "?") {
		return fmt.Errorf("%w: the provider address must start with https://", ErrInvalidSettings)
	}
	if st.ClientID == "" {
		return fmt.Errorf("%w: enter the client ID", ErrInvalidSettings)
	}
	if m.callback != "" {
		st.RedirectURL = ""
	} else if err := validCallback(st.RedirectURL); err != nil {
		return err
	}

	if clientSecret == "" {
		old, err := m.read(ctx)
		if err != nil {
			return err
		}
		if old == nil || old.Issuer != st.Issuer || old.ClientID != st.ClientID {
			return fmt.Errorf("%w: enter the client secret", ErrInvalidSettings)
		}
		if clientSecret, err = m.box.Decrypt(old.SecretEnc); err != nil {
			return fmt.Errorf("%w: the saved client secret cannot be read; enter it again", ErrInvalidSettings)
		}
	}
	enc, err := m.box.Encrypt(clientSecret)
	if err != nil {
		return fmt.Errorf("encrypt the client secret: %w", err)
	}
	st.SecretEnc = enc

	p := m.provider(st, clientSecret)
	if err := p.Check(ctx); err != nil {
		return fmt.Errorf("%w: %w", ErrInvalidSettings, err)
	}
	raw, err := json.Marshal(st)
	if err != nil {
		return fmt.Errorf("encode single sign-on settings: %w", err)
	}
	if err := m.store.Set(ctx, settings.KeyOIDC, string(raw), userID); err != nil {
		return err
	}
	m.cur.Store(p)
	return nil
}

// Disable forgets the saved provider. Identities already connected to accounts
// stay, so turning the same provider on again needs no reconnecting.
func (m *Manager) Disable(ctx context.Context, userID string) error {
	m.saveMu.Lock()
	defer m.saveMu.Unlock()
	if err := m.store.Set(ctx, settings.KeyOIDC, "", userID); err != nil {
		return err
	}
	m.cur.Store(nil)
	return nil
}

func (m *Manager) read(ctx context.Context) (*stored, error) {
	raw, err := m.store.Get(ctx, settings.KeyOIDC)
	if err != nil || raw == "" {
		return nil, err
	}
	var st stored
	if err := json.Unmarshal([]byte(raw), &st); err != nil {
		return nil, fmt.Errorf("parse single sign-on settings: %w", err)
	}
	return &st, nil
}

func (m *Manager) redirect(st stored) string {
	if m.callback != "" {
		return m.callback
	}
	return st.RedirectURL
}

func (m *Manager) provider(st stored, clientSecret string) *Provider {
	p := New(Config{
		Issuer: st.Issuer, ClientID: st.ClientID, ClientSecret: clientSecret,
		RedirectURL: m.redirect(st), Name: st.Name, AllowSignup: st.AllowSignup,
	})
	if m.transport != nil {
		p.http.Transport = m.transport
	}
	return p
}

func validCallback(raw string) error {
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" || u.User != nil ||
		u.RawQuery != "" || u.Fragment != "" || u.Path != CallbackPath {
		return fmt.Errorf("%w: the callback address must be this server's address followed by %s",
			ErrInvalidSettings, CallbackPath)
	}
	return nil
}
