package oidc

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/greenlogles/fileyard/internal/dbtest"
	"github.com/greenlogles/fileyard/internal/secret"
	"github.com/greenlogles/fileyard/internal/settings"
)

func fakeIssuer(t *testing.T) *httptest.Server {
	t.Helper()
	var srv *httptest.Server
	srv = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/.well-known/openid-configuration" {
			http.NotFound(w, r)
			return
		}
		json.NewEncoder(w).Encode(map[string]string{
			"issuer": srv.URL, "authorization_endpoint": srv.URL + "/authorize", "token_endpoint": srv.URL + "/token",
		})
	}))
	t.Cleanup(srv.Close)
	return srv
}

func newTestManager(t *testing.T, store *settings.Store, box *secret.Box, srv *httptest.Server, callback string) *Manager {
	t.Helper()
	m := NewManager(store, box, nil, callback)
	m.transport = srv.Client().Transport
	return m
}

func TestManagerSavesAndReloadsAProvider(t *testing.T) {
	ctx := context.Background()
	srv := fakeIssuer(t)
	store := settings.New(dbtest.Open(t))
	box, err := secret.Load(t.TempDir(), "")
	if err != nil {
		t.Fatal(err)
	}
	const callback = "https://files.example.com" + CallbackPath
	m := newTestManager(t, store, box, srv, callback)
	in := Settings{Issuer: srv.URL, ClientID: "fileyard", Name: "My login", AllowSignup: true}

	if err := m.Save(ctx, in, "", ""); !errors.Is(err, ErrInvalidSettings) {
		t.Fatalf("first save without a secret = %v, want ErrInvalidSettings", err)
	}
	if err := m.Save(ctx, in, "s3cret-value", ""); err != nil {
		t.Fatal(err)
	}
	if p := m.Provider(); !p.Enabled() || p.Name() != "My login" || p.RedirectURL() != callback || !p.AllowsSignup() {
		t.Fatalf("provider in use: %+v", p)
	}
	raw, err := store.Get(ctx, settings.KeyOIDC)
	if err != nil || strings.Contains(raw, "s3cret-value") {
		t.Fatalf("the secret is stored in the clear: %q (%v)", raw, err)
	}

	again := newTestManager(t, store, box, srv, callback)
	if err := again.Load(ctx); err != nil {
		t.Fatal(err)
	}
	if got := again.Provider().cfg.ClientSecret; got != "s3cret-value" {
		t.Fatalf("secret after a restart = %q", got)
	}

	// Editing something else keeps the secret.
	in.AllowSignup = false
	if err := m.Save(ctx, in, "", ""); err != nil {
		t.Fatal(err)
	}
	if p := m.Provider(); p.AllowsSignup() || p.cfg.ClientSecret != "s3cret-value" {
		t.Fatalf("after an edit: signup %v, secret %q", p.AllowsSignup(), p.cfg.ClientSecret)
	}

	if err := m.Disable(ctx, ""); err != nil {
		t.Fatal(err)
	}
	if m.Provider().Enabled() {
		t.Fatal("still enabled after Disable")
	}
	if err := again.Load(ctx); err != nil {
		t.Fatal(err)
	}
}

// Without this, changing only the issuer would hand the stored secret to
// whatever host was typed in.
func TestManagerNeverSendsAStoredSecretToAnotherIssuer(t *testing.T) {
	ctx := context.Background()
	first, second := fakeIssuer(t), fakeIssuer(t)
	box, _ := secret.Load(t.TempDir(), "")
	m := newTestManager(t, settings.New(dbtest.Open(t)), box, first, "https://f.example"+CallbackPath)
	if err := m.Save(ctx, Settings{Issuer: first.URL, ClientID: "a"}, "sec", ""); err != nil {
		t.Fatal(err)
	}
	for _, in := range []Settings{{Issuer: second.URL, ClientID: "a"}, {Issuer: first.URL, ClientID: "b"}} {
		if err := m.Save(ctx, in, "", ""); !errors.Is(err, ErrInvalidSettings) {
			t.Errorf("%+v reused the stored secret: %v", in, err)
		}
	}
	if got := m.Provider().cfg.Issuer; got != first.URL {
		t.Errorf("a refused save replaced the provider: %s", got)
	}
}

func TestManagerRefusesUnusableSettings(t *testing.T) {
	ctx := context.Background()
	srv := fakeIssuer(t)
	box, _ := secret.Load(t.TempDir(), "")
	m := newTestManager(t, settings.New(dbtest.Open(t)), box, srv, "")
	good := "https://files.example.com" + CallbackPath
	tests := []struct {
		name string
		in   Settings
		ok   bool
	}{
		{"plain http issuer", Settings{Issuer: "http://auth.example.com", ClientID: "a", RedirectURL: good}, false},
		{"wrong path on the issuer", Settings{Issuer: srv.URL + "/nothing", ClientID: "a", RedirectURL: good}, false},
		{"no client", Settings{Issuer: srv.URL, RedirectURL: good}, false},
		{"no callback", Settings{Issuer: srv.URL, ClientID: "a"}, false},
		{"callback elsewhere", Settings{Issuer: srv.URL, ClientID: "a", RedirectURL: "https://files.example.com/x"}, false},
		{"callback scheme", Settings{Issuer: srv.URL, ClientID: "a", RedirectURL: "javascript://x" + CallbackPath}, false},
		{"http callback on a LAN", Settings{Issuer: srv.URL, ClientID: "a", RedirectURL: "http://192.168.1.10:8080" + CallbackPath}, true},
	}
	for _, tt := range tests {
		err := m.Save(ctx, tt.in, "sec", "")
		if (err == nil) != tt.ok || (err != nil && !errors.Is(err, ErrInvalidSettings)) {
			t.Errorf("%s: err = %v, want ok=%v", tt.name, err, tt.ok)
		}
	}
}
