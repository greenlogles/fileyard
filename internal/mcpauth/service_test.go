package mcpauth

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"net"
	"strings"
	"testing"
	"time"

	"github.com/greenlogles/fileyard/internal/auth"
	"github.com/greenlogles/fileyard/internal/dbtest"
	"github.com/greenlogles/fileyard/internal/space"
)

func TestAuthorizationCodePKCERotationAndLiveAccess(t *testing.T) {
	ctx := context.Background()
	d := dbtest.Open(t)
	authSvc := auth.NewService(d)
	spaceSvc := space.NewService(d, t.TempDir())
	user, err := authSvc.CreateUser(ctx, "owner@example.com", "password123", "Owner", false)
	if err != nil {
		t.Fatal(err)
	}
	sp, err := spaceSvc.Create(ctx, "Documents", user.ID, false)
	if err != nil {
		t.Fatal(err)
	}
	svc := New(d, authSvc, spaceSvc, "https://files.example.test")
	client, err := svc.RegisterClient(ctx, Registration{
		ClientName: "Test assistant", RedirectURIs: []string{"https://client.example.test/callback"},
		TokenEndpointAuthMethod: "none", GrantTypes: []string{"authorization_code", "refresh_token"}, ResponseTypes: []string{"code"},
	})
	if err != nil {
		t.Fatal(err)
	}

	verifier := strings.Repeat("v", 43)
	sum := sha256.Sum256([]byte(verifier))
	req := AuthorizationRequest{
		ClientID: client.ID, RedirectURI: client.RedirectURIs[0], Scope: ScopeWrite,
		State: "state", Challenge: base64.RawURLEncoding.EncodeToString(sum[:]), Resource: svc.Resource(),
	}
	code, err := svc.IssueCode(ctx, user.ID, req, []GrantChoice{{SpaceID: sp.ID, Access: "write"}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.ExchangeCode(ctx, client.ID, code, client.RedirectURIs[0], "wrong", svc.Resource()); !errors.Is(err, ErrInvalidGrant) {
		t.Fatalf("wrong verifier error = %v, want invalid grant", err)
	}
	pair, err := svc.ExchangeCode(ctx, client.ID, code, client.RedirectURIs[0], verifier, svc.Resource())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.ExchangeCode(ctx, client.ID, code, client.RedirectURIs[0], verifier, svc.Resource()); !errors.Is(err, ErrInvalidGrant) {
		t.Fatalf("reused code error = %v, want invalid grant", err)
	}
	readOnlyCode, err := svc.IssueCode(ctx, user.ID, req, []GrantChoice{{SpaceID: sp.ID, Access: "read"}})
	if err != nil {
		t.Fatal(err)
	}
	readOnlyPair, err := svc.ExchangeCode(ctx, client.ID, readOnlyCode, client.RedirectURIs[0], verifier, svc.Resource())
	if err != nil {
		t.Fatal(err)
	}
	if readOnlyPair.Scope != ScopeRead {
		t.Fatalf("all-read consent issued scope %q, want %q", readOnlyPair.Scope, ScopeRead)
	}

	p, err := svc.VerifyAccess(ctx, pair.AccessToken)
	if err != nil {
		t.Fatal(err)
	}
	if err := svc.AuthorizePath(ctx, p, sp.ID, "reports/annual.txt", true); err != nil {
		t.Fatalf("write authorized connection was refused: %v", err)
	}
	// SQL LIKE wildcards are valid filename characters. A connection capped at
	// team_1 must not reach the sibling teamX1 merely because '_' is a pattern
	// metacharacter in SQL.
	if _, err := d.ExecContext(ctx, `UPDATE mcp_connection_grants SET path = ? WHERE connection_id = ?`, "team_1", p.ConnectionID); err != nil {
		t.Fatal(err)
	}
	if err := svc.AuthorizePath(ctx, p, sp.ID, "team_1/report.txt", true); err != nil {
		t.Fatalf("literal wildcard path was refused: %v", err)
	}
	if err := svc.AuthorizePath(ctx, p, sp.ID, "teamX1/report.txt", true); !errors.Is(err, ErrInsufficient) {
		t.Fatalf("underscore in grant widened its path cap: %v", err)
	}
	if _, err := d.ExecContext(ctx, `UPDATE mcp_connection_grants SET path = '' WHERE connection_id = ?`, p.ConnectionID); err != nil {
		t.Fatal(err)
	}
	if _, err := d.ExecContext(ctx, `DELETE FROM mcp_connection_grants WHERE connection_id = ?`, p.ConnectionID); err != nil {
		t.Fatal(err)
	}
	if _, err := d.ExecContext(ctx, `
		INSERT INTO mcp_connection_grants (connection_id, space_id, path, access)
		VALUES (?, ?, 'projects', 'write'), (?, ?, 'projects/frozen', 'read')`,
		p.ConnectionID, sp.ID, p.ConnectionID, sp.ID); err != nil {
		t.Fatal(err)
	}
	if err := svc.AuthorizePath(ctx, p, sp.ID, "projects/live.txt", true); err != nil {
		t.Fatalf("writable parent cap was refused: %v", err)
	}
	if err := svc.AuthorizePath(ctx, p, sp.ID, "projects/frozen/readme.txt", false); err != nil {
		t.Fatalf("read-only child cap was refused for a read: %v", err)
	}
	if err := svc.AuthorizePath(ctx, p, sp.ID, "projects/frozen/readme.txt", true); !errors.Is(err, ErrInsufficient) {
		t.Fatalf("writable parent overrode a read-only child cap: %v", err)
	}
	if _, err := d.ExecContext(ctx, `DELETE FROM mcp_connection_grants WHERE connection_id = ?`, p.ConnectionID); err != nil {
		t.Fatal(err)
	}
	if _, err := d.ExecContext(ctx, `
		INSERT INTO mcp_connection_grants (connection_id, space_id, path, access)
		VALUES (?, ?, '', 'write')`, p.ConnectionID, sp.ID); err != nil {
		t.Fatal(err)
	}

	rotated, err := svc.Refresh(ctx, client.ID, pair.RefreshToken, "", svc.Resource())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.VerifyAccess(ctx, rotated.AccessToken); err != nil {
		t.Fatalf("rotated access token is invalid: %v", err)
	}
	if _, err := svc.Refresh(ctx, client.ID, pair.RefreshToken, "", svc.Resource()); !errors.Is(err, ErrInvalidGrant) {
		t.Fatalf("refresh replay error = %v, want invalid grant", err)
	}
	if _, err := svc.VerifyAccess(ctx, rotated.AccessToken); !errors.Is(err, ErrInvalidToken) {
		t.Fatalf("family access token survived replay: %v", err)
	}

	// Live membership is a third, independent boundary. Even an otherwise
	// valid connection loses access immediately when the member is removed.
	// The owner cannot be removed, so create a second user for this assertion.
	viewer, err := authSvc.CreateUser(ctx, "viewer@example.com", "password123", "Viewer", false)
	if err != nil {
		t.Fatal(err)
	}
	if err := spaceSvc.AddMember(ctx, sp.ID, viewer.ID, space.RoleViewer); err != nil {
		t.Fatal(err)
	}
	readReq := req
	readReq.Scope = ScopeRead
	readCode, err := svc.IssueCode(ctx, viewer.ID, readReq, []GrantChoice{{SpaceID: sp.ID, Access: "read"}})
	if err != nil {
		t.Fatal(err)
	}
	readPair, err := svc.ExchangeCode(ctx, client.ID, readCode, client.RedirectURIs[0], verifier, svc.Resource())
	if err != nil {
		t.Fatal(err)
	}
	readPrincipal, err := svc.VerifyAccess(ctx, readPair.AccessToken)
	if err != nil {
		t.Fatal(err)
	}
	if err := spaceSvc.RemoveMember(ctx, sp.ID, viewer.ID); err != nil {
		t.Fatal(err)
	}
	if err := svc.AuthorizePath(ctx, readPrincipal, sp.ID, "", false); !errors.Is(err, ErrInsufficient) {
		t.Fatalf("removed membership still authorized: %v", err)
	}
}

func TestRegistrationRejectsUnsafeRedirect(t *testing.T) {
	d := dbtest.Open(t)
	svc := New(d, auth.NewService(d), space.NewService(d, t.TempDir()), "https://files.example.test")
	for _, redirect := range []string{"http://attacker.example/callback", "https://user:password@client.example.test/callback"} {
		_, err := svc.RegisterClient(context.Background(), Registration{
			ClientName: "Unsafe", RedirectURIs: []string{redirect},
		})
		if !errors.Is(err, ErrInvalidRequest) {
			t.Fatalf("redirect %q error = %v, want invalid request", redirect, err)
		}
	}
}

func TestPurgeExpiredRemovesAbandonedClientRegistration(t *testing.T) {
	ctx := context.Background()
	d := dbtest.Open(t)
	svc := New(d, auth.NewService(d), space.NewService(d, t.TempDir()), "https://files.example.test")
	client, err := svc.RegisterClient(ctx, Registration{
		ClientName: "Abandoned", RedirectURIs: []string{"https://client.example.test/callback"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := d.ExecContext(ctx, `UPDATE mcp_clients SET created_at = ? WHERE client_id = ?`, time.Now().Add(-25*time.Hour).UnixMilli(), client.ID); err != nil {
		t.Fatal(err)
	}
	if err := svc.PurgeExpired(ctx); err != nil {
		t.Fatal(err)
	}
	var count int
	if err := d.QueryRowContext(ctx, `SELECT count(*) FROM mcp_clients WHERE client_id = ?`, client.ID).Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 0 {
		t.Fatalf("abandoned client count = %d, want 0", count)
	}
}

func TestPublicIPRejectsSpecialUseAddresses(t *testing.T) {
	tests := []struct {
		address string
		want    bool
	}{
		{"8.8.8.8", true},
		{"2606:4700:4700::1111", true},
		{"127.0.0.1", false},
		{"10.0.0.1", false},
		{"169.254.169.254", false},
		{"100.64.0.1", false},
		{"198.18.0.1", false},
		{"203.0.113.4", false},
		{"2001:db8::1", false},
	}
	for _, tt := range tests {
		t.Run(tt.address, func(t *testing.T) {
			if got := publicIP(net.ParseIP(tt.address)); got != tt.want {
				t.Fatalf("publicIP(%s) = %v, want %v", tt.address, got, tt.want)
			}
		})
	}
}

func TestCIMDTokenAuthenticationNegotiation(t *testing.T) {
	tests := []struct {
		name      string
		preferred string
		supported []string
		want      bool
	}{
		{"legacy default", "", nil, true},
		{"legacy public client", "none", nil, true},
		{"legacy confidential client", "private_key_jwt", nil, false},
		{"plural public capability overrides legacy preference", "private_key_jwt", []string{"none", "private_key_jwt"}, true},
		{"plural without public capability", "none", []string{"private_key_jwt"}, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := supportsPublicTokenExchange(tt.preferred, tt.supported); got != tt.want {
				t.Fatalf("supportsPublicTokenExchange(%q, %v) = %v, want %v", tt.preferred, tt.supported, got, tt.want)
			}
		})
	}
}

func TestAllowsRedirect(t *testing.T) {
	tests := []struct {
		name       string
		registered []string
		request    string
		want       bool
	}{
		{"exact match", []string{"https://app.example/cb"}, "https://app.example/cb", true},
		{"loopback ephemeral port", []string{"http://localhost/callback"}, "http://localhost:58250/callback", true},
		{"loopback ip ephemeral port", []string{"http://127.0.0.1/callback"}, "http://127.0.0.1:9/callback", true},
		{"different host family", []string{"http://localhost/callback"}, "http://127.0.0.1:58250/callback", false},
		{"different path", []string{"http://localhost/callback"}, "http://localhost:58250/other", false},
		{"different query", []string{"http://localhost/callback"}, "http://localhost:58250/callback?x=1", false},
		{"registered fixed port stays exact", []string{"http://localhost:5000/cb"}, "http://localhost:6000/cb", false},
		{"https is never port-relaxed", []string{"https://localhost/cb"}, "https://localhost:8443/cb", false},
		{"non-loopback is never port-relaxed", []string{"http://example.com/cb"}, "http://example.com:8080/cb", false},
		{"userinfo cannot smuggle a host", []string{"http://localhost/cb"}, "http://localhost:80@evil.example/cb", false},
		{"scheme must match", []string{"http://localhost/cb"}, "https://localhost:8443/cb", false},
	}
	for _, tt := range tests {
		c := &Client{RedirectURIs: tt.registered}
		if got := c.AllowsRedirect(tt.request); got != tt.want {
			t.Errorf("%s: AllowsRedirect(%q) = %v, want %v", tt.name, tt.request, got, tt.want)
		}
	}
}
