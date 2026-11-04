// Package mcpauth implements the OAuth authority used only by FileYard's MCP
// endpoint. Its tokens are intentionally distinct from fyd_ app tokens: an MCP
// connection is limited to the spaces selected on its consent screen and can
// never be used against the ordinary JSON API or WebDAV.
package mcpauth

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/greenlogles/fileyard/internal/auth"
	"github.com/greenlogles/fileyard/internal/db"
	"github.com/greenlogles/fileyard/internal/space"
	"github.com/greenlogles/fileyard/internal/vfs"
)

const (
	ScopeRead  = "mcp:read"
	ScopeWrite = "mcp:write"

	AccessTokenTTL  = time.Hour
	RefreshTokenTTL = 30 * 24 * time.Hour
	AuthCodeTTL     = 5 * time.Minute

	accessPrefix  = "dmc_at_"
	refreshPrefix = "dmc_rt_"
	codePrefix    = "dmc_code_"
)

var (
	ErrInvalidClient    = errors.New("invalid OAuth client")
	ErrInvalidRedirect  = errors.New("redirect URI is not registered")
	ErrInvalidRequest   = errors.New("invalid OAuth request")
	ErrInvalidGrant     = errors.New("invalid or expired OAuth grant")
	ErrInvalidToken     = errors.New("invalid or expired MCP token")
	ErrInsufficient     = errors.New("MCP connection does not grant this access")
	ErrConnectionAbsent = errors.New("MCP connection not found")
)

type Service struct {
	db            *db.DB
	auth          *auth.Service
	spaces        *space.Service
	baseURL       string
	metadataFetch chan struct{}
	clientMu      sync.Mutex
}

func New(database *db.DB, authSvc *auth.Service, spaces *space.Service, baseURL string) *Service {
	return &Service{
		db: database, auth: authSvc, spaces: spaces, baseURL: strings.TrimSuffix(baseURL, "/"),
		metadataFetch: make(chan struct{}, 4),
	}
}

func (s *Service) Issuer() string       { return s.baseURL }
func (s *Service) Resource() string     { return s.baseURL + "/mcp" }
func (s *Service) AuthorizeURL() string { return s.baseURL + "/oauth/authorize" }
func (s *Service) TokenURL() string     { return s.baseURL + "/oauth/token" }

type Client struct {
	ID            string   `json:"client_id"`
	Name          string   `json:"client_name"`
	RedirectURIs  []string `json:"redirect_uris"`
	MetadataURL   string   `json:"-"`
	TokenAuthMode string   `json:"token_endpoint_auth_method"`
}

type Registration struct {
	ClientName              string   `json:"client_name"`
	RedirectURIs            []string `json:"redirect_uris"`
	TokenEndpointAuthMethod string   `json:"token_endpoint_auth_method"`
	GrantTypes              []string `json:"grant_types,omitempty"`
	ResponseTypes           []string `json:"response_types,omitempty"`
}

// RegisterClient implements public dynamic client registration. MCP clients
// are public PKCE clients, so client_secret-based authentication is not
// accepted or synthesized.
func (s *Service) RegisterClient(ctx context.Context, r Registration) (*Client, error) {
	if r.TokenEndpointAuthMethod == "" {
		r.TokenEndpointAuthMethod = "none"
	}
	if r.TokenEndpointAuthMethod != "none" {
		return nil, fmt.Errorf("%w: only token_endpoint_auth_method=none is supported", ErrInvalidRequest)
	}
	if err := validateRegistration(r.ClientName, r.RedirectURIs); err != nil {
		return nil, err
	}
	name := strings.TrimSpace(r.ClientName)
	if name == "" {
		name = "MCP client"
	}
	for _, gt := range r.GrantTypes {
		if gt != "authorization_code" && gt != "refresh_token" {
			return nil, fmt.Errorf("%w: unsupported grant type %q", ErrInvalidRequest, gt)
		}
	}
	for _, rt := range r.ResponseTypes {
		if rt != "code" {
			return nil, fmt.Errorf("%w: unsupported response type %q", ErrInvalidRequest, rt)
		}
	}
	c := &Client{
		ID: "dmc_client_" + auth.NewID(), Name: name,
		RedirectURIs: append([]string(nil), r.RedirectURIs...), TokenAuthMode: "none",
	}
	encoded, _ := json.Marshal(c.RedirectURIs)
	s.clientMu.Lock()
	defer s.clientMu.Unlock()
	if err := s.checkClientCapacity(ctx, c.ID); err != nil {
		return nil, err
	}
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO mcp_clients (client_id, client_name, redirect_uris, token_endpoint_auth_method, metadata_url, created_at)
		VALUES (?, ?, ?, ?, '', ?)`, c.ID, c.Name, string(encoded), c.TokenAuthMode, db.Now())
	if err != nil {
		return nil, fmt.Errorf("register MCP client: %w", err)
	}
	return c, nil
}

// checkClientCapacity must be called with clientMu held. DCR and CIMD are both
// anonymous entry points, so both share one bound. Serializing the count and
// insert prevents a burst of concurrent requests from all observing the same
// slot. Clients that have reached user consent no longer count toward it.
func (s *Service) checkClientCapacity(ctx context.Context, clientID string) error {
	var exists int
	if err := s.db.QueryRowContext(ctx, `SELECT count(*) FROM mcp_clients WHERE client_id = ?`, clientID).Scan(&exists); err != nil {
		return fmt.Errorf("check MCP client: %w", err)
	}
	if exists != 0 {
		return nil
	}
	var unattached int
	if err := s.db.QueryRowContext(ctx, `
		SELECT count(*) FROM mcp_clients c
		WHERE NOT EXISTS (SELECT 1 FROM mcp_connections x WHERE x.client_id = c.client_id)`).Scan(&unattached); err != nil {
		return fmt.Errorf("count pending MCP clients: %w", err)
	}
	if unattached >= 1000 {
		return fmt.Errorf("%w: registration capacity reached; try again later", ErrInvalidRequest)
	}
	return nil
}

func validateRegistration(name string, redirects []string) error {
	name = strings.TrimSpace(name)
	if len(name) > 128 {
		return fmt.Errorf("%w: client_name must be at most 128 characters", ErrInvalidRequest)
	}
	if len(redirects) == 0 || len(redirects) > 20 {
		return fmt.Errorf("%w: at least one redirect URI is required", ErrInvalidRequest)
	}
	seen := map[string]bool{}
	totalLength := 0
	for _, raw := range redirects {
		totalLength += len(raw)
		if len(raw) > 2048 || totalLength > 8192 || seen[raw] || !validRedirectURI(raw) {
			return fmt.Errorf("%w: unsafe or duplicate redirect URI %q", ErrInvalidRequest, raw)
		}
		seen[raw] = true
	}
	return nil
}

func (s *Service) clientFromDB(ctx context.Context, id string) (*Client, error) {
	var c Client
	var redirects string
	err := s.db.QueryRowContext(ctx, `
		SELECT client_id, client_name, redirect_uris, token_endpoint_auth_method, metadata_url
		FROM mcp_clients WHERE client_id = ?`, id).
		Scan(&c.ID, &c.Name, &redirects, &c.TokenAuthMode, &c.MetadataURL)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrInvalidClient
	}
	if err != nil {
		return nil, fmt.Errorf("look up MCP client: %w", err)
	}
	if err := json.Unmarshal([]byte(redirects), &c.RedirectURIs); err != nil {
		return nil, fmt.Errorf("decode MCP redirect URIs: %w", err)
	}
	return &c, nil
}

// ResolveClient supports both registered opaque client IDs and OAuth Client ID
// Metadata Documents (CIMD), whose HTTPS URL is itself the client_id.
func (s *Service) ResolveClient(ctx context.Context, id string) (*Client, error) {
	if len(id) == 0 || len(id) > 2048 {
		return nil, ErrInvalidClient
	}
	c, err := s.clientFromDB(ctx, id)
	if err == nil {
		return c, nil
	}
	if !errors.Is(err, ErrInvalidClient) || !strings.HasPrefix(strings.ToLower(id), "https://") {
		return nil, err
	}
	select {
	case s.metadataFetch <- struct{}{}:
		defer func() { <-s.metadataFetch }()
	default:
		return nil, fmt.Errorf("%w: client metadata fetch capacity reached", ErrInvalidClient)
	}
	c, err = fetchClientMetadata(ctx, id)
	if err != nil {
		return nil, err
	}
	encoded, _ := json.Marshal(c.RedirectURIs)
	s.clientMu.Lock()
	defer s.clientMu.Unlock()
	if err := s.checkClientCapacity(ctx, c.ID); err != nil {
		if errors.Is(err, ErrInvalidRequest) {
			return nil, fmt.Errorf("%w: client metadata capacity reached", ErrInvalidClient)
		}
		return nil, err
	}
	_, err = s.db.ExecContext(ctx, `
		INSERT INTO mcp_clients (client_id, client_name, redirect_uris, token_endpoint_auth_method, metadata_url, created_at)
		VALUES (?, ?, ?, 'none', ?, ?)
		ON CONFLICT (client_id) DO UPDATE SET
			client_name = excluded.client_name,
			redirect_uris = excluded.redirect_uris,
			metadata_url = excluded.metadata_url`,
		c.ID, c.Name, string(encoded), id, db.Now())
	if err != nil {
		return nil, fmt.Errorf("cache MCP client metadata: %w", err)
	}
	return c, nil
}

func (c *Client) AllowsRedirect(uri string) bool {
	for _, allowed := range c.RedirectURIs {
		if subtle.ConstantTimeCompare([]byte(uri), []byte(allowed)) == 1 || loopbackPortMatch(allowed, uri) {
			return true
		}
	}
	return false
}

// loopbackPortMatch implements RFC 8252 section 7.3: a native app listens on an
// ephemeral port, so a registered loopback redirect with no port matches the
// same URI with any port. Claude Code publishes http://localhost/callback and
// then asks for http://localhost:58250/callback.
//
// Only a registered URI without a port is relaxed, and only on a loopback host,
// so a client that registered a fixed port keeps exact matching. Host, path and
// query still have to be identical.
func loopbackPortMatch(registered, requested string) bool {
	reg, err := url.Parse(registered)
	if err != nil || !validRedirectURI(registered) || !validRedirectURI(requested) {
		return false
	}
	req, err := url.Parse(requested)
	if err != nil {
		return false
	}
	if !strings.EqualFold(reg.Scheme, "http") || !strings.EqualFold(req.Scheme, "http") || reg.Port() != "" {
		return false
	}
	return strings.EqualFold(reg.Hostname(), req.Hostname()) &&
		reg.EscapedPath() == req.EscapedPath() && reg.RawQuery == req.RawQuery
}

type AuthorizationRequest struct {
	ClientID    string
	RedirectURI string
	Scope       string
	State       string
	Challenge   string
	Resource    string
}

func (s *Service) ValidateAuthorization(ctx context.Context, r AuthorizationRequest) (*Client, string, error) {
	c, err := s.ResolveClient(ctx, r.ClientID)
	if err != nil {
		return nil, "", err
	}
	if !c.AllowsRedirect(r.RedirectURI) {
		return nil, "", ErrInvalidRedirect
	}
	if r.Resource != "" && r.Resource != s.Resource() {
		return nil, "", fmt.Errorf("%w: resource does not identify this MCP server", ErrInvalidRequest)
	}
	if !validPKCEChallenge(r.Challenge) {
		return nil, "", fmt.Errorf("%w: PKCE S256 is required", ErrInvalidRequest)
	}
	scopeText, err := normalizeScope(r.Scope)
	if err != nil {
		return nil, "", err
	}
	return c, scopeText, nil
}

type ConsentSpace struct {
	SpaceID  string
	Name     string
	Paths    []string
	CanWrite bool
}

// ConsentSpaces returns both full memberships and folder-only shares. A
// folder-only share remains a folder cap when the connection is created; it is
// never widened to the enclosing space.
func (s *Service) ConsentSpaces(ctx context.Context, userID string) ([]ConsentSpace, error) {
	memberships, err := s.spaces.ListForUser(ctx, userID)
	if err != nil {
		return nil, err
	}
	byID := map[string]*ConsentSpace{}
	for _, sp := range memberships {
		byID[sp.ID] = &ConsentSpace{SpaceID: sp.ID, Name: sp.Name, Paths: []string{""}, CanWrite: sp.Role.Satisfies(space.RoleEditor)}
	}
	grants, err := s.spaces.ListGrantsForUser(ctx, userID)
	if err != nil {
		return nil, err
	}
	for _, g := range grants {
		entry := byID[g.SpaceID]
		if entry == nil {
			entry = &ConsentSpace{SpaceID: g.SpaceID, Name: g.SpaceName}
			byID[g.SpaceID] = entry
		}
		entry.Paths = append(entry.Paths, g.Path)
		entry.CanWrite = entry.CanWrite || g.Role.Satisfies(space.RoleEditor)
	}
	out := make([]ConsentSpace, 0, len(byID))
	for _, sp := range byID {
		sort.Strings(sp.Paths)
		out = append(out, *sp)
	}
	sort.Slice(out, func(i, j int) bool { return strings.ToLower(out[i].Name) < strings.ToLower(out[j].Name) })
	return out, nil
}

type GrantChoice struct {
	SpaceID string
	Access  string
}

// IssueCode records exactly the spaces approved by the user and creates a
// short-lived, one-use authorization code.
func (s *Service) IssueCode(ctx context.Context, userID string, req AuthorizationRequest, choices []GrantChoice) (string, error) {
	client, scopeText, err := s.ValidateAuthorization(ctx, req)
	if err != nil {
		return "", err
	}
	available, err := s.ConsentSpaces(ctx, userID)
	if err != nil {
		return "", err
	}
	allowed := map[string]ConsentSpace{}
	for _, sp := range available {
		allowed[sp.SpaceID] = sp
	}
	wantsWrite := scopeSet(scopeText)[ScopeWrite]
	type row struct{ spaceID, path, access string }
	var grants []row
	seen := map[string]bool{}
	for _, choice := range choices {
		sp, ok := allowed[choice.SpaceID]
		if !ok || seen[choice.SpaceID] {
			continue
		}
		seen[choice.SpaceID] = true
		access := choice.Access
		if access != "read" && access != "write" {
			continue
		}
		if access == "write" && (!wantsWrite || !sp.CanWrite) {
			return "", fmt.Errorf("%w: write access is unavailable for %s", ErrInsufficient, sp.Name)
		}
		for _, p := range sp.Paths {
			role, err := s.spaces.Resolve(ctx, userID, sp.SpaceID, p)
			if err != nil {
				continue
			}
			pathAccess := access
			if pathAccess == "write" && !role.Satisfies(space.RoleEditor) {
				pathAccess = "read"
			}
			grants = append(grants, row{sp.SpaceID, p, pathAccess})
		}
	}
	if len(grants) == 0 {
		return "", fmt.Errorf("%w: select at least one space", ErrInvalidRequest)
	}
	if wantsWrite {
		hasWriteGrant := false
		for _, grant := range grants {
			if grant.access == "write" {
				hasWriteGrant = true
				break
			}
		}
		// OAuth permits an authorization server to issue a narrower scope than
		// requested. Keep the token honest when the user deliberately selected
		// read-only access for every space.
		if !hasWriteGrant {
			scopeText = ScopeRead
		}
	}

	raw, err := auth.NewToken()
	if err != nil {
		return "", err
	}
	code := codePrefix + raw
	connectionID := auth.NewID()
	now := db.Now()
	resource := req.Resource
	if resource == "" {
		resource = s.Resource()
	}
	err = s.db.Tx(ctx, func(tx *db.Tx) error {
		_, err := tx.ExecContext(ctx, `
			INSERT INTO mcp_connections (id, user_id, client_id, name, oauth_scope, created_at)
			VALUES (?, ?, ?, ?, ?, ?)`, connectionID, userID, client.ID, client.Name, scopeText, now)
		if err != nil {
			return err
		}
		for _, g := range grants {
			if _, err := tx.ExecContext(ctx, `
				INSERT INTO mcp_connection_grants (connection_id, space_id, path, access)
				VALUES (?, ?, ?, ?)`, connectionID, g.spaceID, g.path, g.access); err != nil {
				return err
			}
		}
		_, err = tx.ExecContext(ctx, `
			INSERT INTO mcp_auth_codes
			(code_hash, connection_id, redirect_uri, code_challenge, scope, resource, created_at, expires_at)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?)`, auth.HashToken(code), connectionID,
			req.RedirectURI, req.Challenge, scopeText, resource, now, now+AuthCodeTTL.Milliseconds())
		return err
	})
	if err != nil {
		return "", fmt.Errorf("create MCP authorization: %w", err)
	}
	return code, nil
}

type TokenPair struct {
	AccessToken  string `json:"access_token"`
	TokenType    string `json:"token_type"`
	ExpiresIn    int64  `json:"expires_in"`
	RefreshToken string `json:"refresh_token"`
	Scope        string `json:"scope"`
	Resource     string `json:"resource,omitempty"`
}

func (s *Service) ExchangeCode(ctx context.Context, clientID, code, redirectURI, verifier, resource string) (*TokenPair, error) {
	if !validPKCEVerifier(verifier) {
		return nil, ErrInvalidGrant
	}
	var pair *TokenPair
	err := s.db.Tx(ctx, func(tx *db.Tx) error {
		var connectionID, storedClient, storedRedirect, challenge, scopeText, storedResource string
		var expires int64
		err := tx.QueryRowContext(ctx, `
			SELECT c.connection_id, x.client_id, c.redirect_uri, c.code_challenge, c.scope, c.resource, c.expires_at
			FROM mcp_auth_codes c
			JOIN mcp_connections x ON x.id = c.connection_id
			WHERE c.code_hash = ?`, auth.HashToken(code)).
			Scan(&connectionID, &storedClient, &storedRedirect, &challenge, &scopeText, &storedResource, &expires)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrInvalidGrant
		}
		if err != nil {
			return err
		}
		if expires < db.Now() || clientID != storedClient || redirectURI != storedRedirect ||
			(resource != "" && resource != storedResource) || !verifyPKCE(verifier, challenge) {
			return ErrInvalidGrant
		}
		res, err := tx.ExecContext(ctx, `DELETE FROM mcp_auth_codes WHERE code_hash = ?`, auth.HashToken(code))
		if err != nil {
			return err
		}
		// The initial SELECT and this DELETE can overlap in two Postgres
		// transactions. Only the transaction that actually consumes the row may
		// issue credentials; the loser observes zero affected rows after the
		// winner commits and treats the code as already used.
		if n, _ := res.RowsAffected(); n != 1 {
			return ErrInvalidGrant
		}
		pair, err = issueTokenPair(ctx, tx, connectionID, auth.NewID(), scopeText, storedResource)
		return err
	})
	if err != nil {
		if errors.Is(err, ErrInvalidGrant) {
			return nil, ErrInvalidGrant
		}
		return nil, fmt.Errorf("exchange MCP authorization code: %w", err)
	}
	return pair, nil
}

func (s *Service) Refresh(ctx context.Context, clientID, raw, requestedScope, resource string) (*TokenPair, error) {
	var pair *TokenPair
	var replayed bool
	err := s.db.Tx(ctx, func(tx *db.Tx) error {
		var tokenID, connectionID, storedClient, familyID, scopeText, storedResource string
		var expires int64
		var revoked, connectionRevoked sql.NullInt64
		var disabled int
		err := tx.QueryRowContext(ctx, `
			SELECT t.id, t.connection_id, c.client_id, t.family_id, t.scope, t.resource,
			       t.expires_at, t.revoked_at, c.revoked_at, u.disabled
			FROM mcp_tokens t
			JOIN mcp_connections c ON c.id = t.connection_id
			JOIN users u ON u.id = c.user_id
			WHERE t.token_hash = ? AND t.kind = 'refresh'`, auth.HashToken(raw)).
			Scan(&tokenID, &connectionID, &storedClient, &familyID, &scopeText, &storedResource,
				&expires, &revoked, &connectionRevoked, &disabled)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrInvalidGrant
		}
		if err != nil {
			return err
		}
		if revoked.Valid {
			// Refresh-token replay invalidates every access and refresh token in
			// the rotation family, including the attacker's fresh token.
			_, _ = tx.ExecContext(ctx, `UPDATE mcp_tokens SET revoked_at = coalesce(revoked_at, ?) WHERE family_id = ?`, db.Now(), familyID)
			replayed = true
			return nil
		}
		if expires < db.Now() || connectionRevoked.Valid || disabled == 1 || storedClient != clientID || (resource != "" && resource != storedResource) {
			return ErrInvalidGrant
		}
		if requestedScope != "" {
			normalized, err := normalizeScope(requestedScope)
			if err != nil || !scopeSubset(normalized, scopeText) {
				return ErrInvalidGrant
			}
			scopeText = normalized
		}
		newRefreshID := auth.NewID()
		res, err := tx.ExecContext(ctx, `UPDATE mcp_tokens SET revoked_at = ?, replaced_by = ? WHERE id = ? AND revoked_at IS NULL`, db.Now(), newRefreshID, tokenID)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n != 1 {
			_, _ = tx.ExecContext(ctx, `UPDATE mcp_tokens SET revoked_at = coalesce(revoked_at, ?) WHERE family_id = ?`, db.Now(), familyID)
			replayed = true
			return nil
		}
		pair, err = issueTokenPairWithRefreshID(ctx, tx, connectionID, familyID, scopeText, storedResource, newRefreshID)
		return err
	})
	if err != nil {
		if errors.Is(err, ErrInvalidGrant) {
			return nil, ErrInvalidGrant
		}
		return nil, fmt.Errorf("refresh MCP token: %w", err)
	}
	if replayed {
		return nil, ErrInvalidGrant
	}
	return pair, nil
}

func issueTokenPair(ctx context.Context, tx *db.Tx, connectionID, familyID, scopeText, resource string) (*TokenPair, error) {
	return issueTokenPairWithRefreshID(ctx, tx, connectionID, familyID, scopeText, resource, auth.NewID())
}

func issueTokenPairWithRefreshID(ctx context.Context, tx *db.Tx, connectionID, familyID, scopeText, resource, refreshID string) (*TokenPair, error) {
	a, err := auth.NewToken()
	if err != nil {
		return nil, err
	}
	r, err := auth.NewToken()
	if err != nil {
		return nil, err
	}
	access, refresh := accessPrefix+a, refreshPrefix+r
	now := db.Now()
	if _, err := tx.ExecContext(ctx, `
		INSERT INTO mcp_tokens (id, token_hash, connection_id, kind, family_id, scope, resource, created_at, expires_at)
		VALUES (?, ?, ?, 'access', ?, ?, ?, ?, ?)`, auth.NewID(), auth.HashToken(access), connectionID,
		familyID, scopeText, resource, now, now+AccessTokenTTL.Milliseconds()); err != nil {
		return nil, err
	}
	if _, err := tx.ExecContext(ctx, `
		INSERT INTO mcp_tokens (id, token_hash, connection_id, kind, family_id, scope, resource, created_at, expires_at)
		VALUES (?, ?, ?, 'refresh', ?, ?, ?, ?, ?)`, refreshID, auth.HashToken(refresh), connectionID,
		familyID, scopeText, resource, now, now+RefreshTokenTTL.Milliseconds()); err != nil {
		return nil, err
	}
	return &TokenPair{AccessToken: access, TokenType: "Bearer", ExpiresIn: int64(AccessTokenTTL.Seconds()), RefreshToken: refresh, Scope: scopeText, Resource: resource}, nil
}

type Principal struct {
	User         *auth.User
	ConnectionID string
	ClientID     string
	Scopes       map[string]bool
}

func (s *Service) VerifyAccess(ctx context.Context, raw string) (*Principal, error) {
	if !strings.HasPrefix(raw, accessPrefix) {
		return nil, ErrInvalidToken
	}
	var (
		p                                   Principal
		tokenID, scopeText                  string
		expires                             int64
		tokenRevoked, connRevoked, lastUsed sql.NullInt64
		u                                   auth.User
		isAdmin, disabled                   int
		createdAt                           int64
		resource                            string
	)
	err := s.db.QueryRowContext(ctx, `
		SELECT t.id, t.expires_at, t.revoked_at, t.last_used_at, t.scope, t.resource,
		       c.id, c.client_id, c.revoked_at,
		       u.id, u.email, u.display_name, u.is_admin, u.disabled, u.created_at, u.quota_bytes
		FROM mcp_tokens t
		JOIN mcp_connections c ON c.id = t.connection_id
		JOIN users u ON u.id = c.user_id
		WHERE t.token_hash = ? AND t.kind = 'access'`, auth.HashToken(raw)).
		Scan(&tokenID, &expires, &tokenRevoked, &lastUsed, &scopeText, &resource,
			&p.ConnectionID, &p.ClientID, &connRevoked,
			&u.ID, &u.Email, &u.DisplayName, &isAdmin, &disabled, &createdAt, &u.QuotaBytes)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrInvalidToken
	}
	if err != nil {
		return nil, fmt.Errorf("verify MCP token: %w", err)
	}
	if expires < db.Now() || tokenRevoked.Valid || connRevoked.Valid || disabled == 1 || resource != s.Resource() {
		return nil, ErrInvalidToken
	}
	u.IsAdmin = isAdmin == 1
	u.Disabled = disabled == 1
	u.CreatedAt = db.ToTime(createdAt)
	p.User = &u
	p.Scopes = scopeSet(scopeText)
	if !lastUsed.Valid || db.Now()-lastUsed.Int64 > time.Minute.Milliseconds() {
		now := db.Now()
		_, _ = s.db.ExecContext(ctx, `UPDATE mcp_tokens SET last_used_at = ? WHERE id = ?`, now, tokenID)
		_, _ = s.db.ExecContext(ctx, `UPDATE mcp_connections SET last_used_at = ? WHERE id = ?`, now, p.ConnectionID)
	}
	return &p, nil
}

// AuthorizePath intersects OAuth scope, the connection's explicit path cap,
// and the user's live FileYard role. Removing a membership therefore takes
// effect on the next tool call without waiting for a token to expire.
func (s *Service) AuthorizePath(ctx context.Context, p *Principal, spaceID, filePath string, write bool) error {
	clean, err := vfs.CleanPath(filePath)
	if err != nil {
		return err
	}
	if !p.Scopes[ScopeRead] || (write && !p.Scopes[ScopeWrite]) {
		return ErrInsufficient
	}
	var access string
	err = s.db.QueryRowContext(ctx, `
		SELECT access FROM mcp_connection_grants
		WHERE connection_id = ? AND space_id = ?
		  AND (path = '' OR path = ? OR substr(?, 1, length(path) + 1) = path || '/')
		ORDER BY length(path) DESC LIMIT 1`, p.ConnectionID, spaceID, clean, clean).Scan(&access)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrInsufficient
	}
	if err != nil {
		return fmt.Errorf("check MCP grant: %w", err)
	}
	if write && access != "write" {
		return ErrInsufficient
	}
	need := space.RoleViewer
	if write {
		need = space.RoleEditor
	}
	if _, err := s.spaces.Require(ctx, p.User.ID, spaceID, clean, need); err != nil {
		return ErrInsufficient
	}
	return nil
}

type Root struct {
	SpaceID   string `json:"spaceId"`
	SpaceName string `json:"spaceName"`
	Path      string `json:"path"`
	Access    string `json:"access"`
}

// Roots returns the current intersection of connection caps and live access.
// It is used for discovery; every subsequent operation still calls
// AuthorizePath independently.
func (s *Service) Roots(ctx context.Context, p *Principal) ([]Root, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT g.space_id, sp.name, g.path, g.access
		FROM mcp_connection_grants g JOIN spaces sp ON sp.id = g.space_id
		WHERE g.connection_id = ? ORDER BY sp.name, g.path`, p.ConnectionID)
	if err != nil {
		return nil, err
	}
	var caps []Root
	for rows.Next() {
		var r Root
		if err := rows.Scan(&r.SpaceID, &r.SpaceName, &r.Path, &r.Access); err != nil {
			rows.Close()
			return nil, err
		}
		caps = append(caps, r)
	}
	if err := rows.Close(); err != nil {
		return nil, err
	}

	// Build the user's current access roots. Intersecting paths matters when a
	// whole-space membership is later replaced by a narrower folder share: the
	// original connection cap is still the whole space, but live authority is
	// now only that folder.
	var live []Root
	memberships, err := s.spaces.ListForUser(ctx, p.User.ID)
	if err != nil {
		return nil, err
	}
	for _, sp := range memberships {
		access := "read"
		if sp.Role.Satisfies(space.RoleEditor) {
			access = "write"
		}
		live = append(live, Root{SpaceID: sp.ID, SpaceName: sp.Name, Access: access})
	}
	folderGrants, err := s.spaces.ListGrantsForUser(ctx, p.User.ID)
	if err != nil {
		return nil, err
	}
	for _, g := range folderGrants {
		access := "read"
		if g.Role.Satisfies(space.RoleEditor) {
			access = "write"
		}
		live = append(live, Root{SpaceID: g.SpaceID, SpaceName: g.SpaceName, Path: g.Path, Access: access})
	}

	byKey := map[string]Root{}
	for _, cap := range caps {
		for _, current := range live {
			if cap.SpaceID != current.SpaceID {
				continue
			}
			intersection, ok := intersectPaths(cap.Path, current.Path)
			if !ok {
				continue
			}
			access := cap.Access
			if current.Access != "write" || !p.Scopes[ScopeWrite] {
				access = "read"
			}
			// Resolve again at the intersection so a more-specific live grant
			// that lowers a role is honored too.
			role, err := s.spaces.Resolve(ctx, p.User.ID, cap.SpaceID, intersection)
			if err != nil {
				continue
			}
			if access == "write" && !role.Satisfies(space.RoleEditor) {
				access = "read"
			}
			root := Root{SpaceID: cap.SpaceID, SpaceName: cap.SpaceName, Path: intersection, Access: access}
			key := root.SpaceID + "\x00" + root.Path
			if old, exists := byKey[key]; !exists || (old.Access == "read" && root.Access == "write") {
				byKey[key] = root
			}
		}
	}
	out := make([]Root, 0, len(byKey))
	for _, root := range byKey {
		out = append(out, root)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].SpaceName == out[j].SpaceName {
			return out[i].Path < out[j].Path
		}
		return strings.ToLower(out[i].SpaceName) < strings.ToLower(out[j].SpaceName)
	})
	return out, nil
}

func intersectPaths(a, b string) (string, bool) {
	if a == "" {
		return b, true
	}
	if b == "" {
		return a, true
	}
	if a == b || strings.HasPrefix(a, b+"/") {
		return a, true
	}
	if strings.HasPrefix(b, a+"/") {
		return b, true
	}
	return "", false
}

type Connection struct {
	ID         string     `json:"id"`
	ClientID   string     `json:"clientId"`
	Name       string     `json:"name"`
	Scope      string     `json:"scope"`
	CreatedAt  time.Time  `json:"createdAt"`
	LastUsedAt *time.Time `json:"lastUsedAt,omitempty"`
	Grants     []Root     `json:"grants"`
}

func (s *Service) ListConnections(ctx context.Context, userID string) ([]Connection, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT id, client_id, name, oauth_scope, created_at, last_used_at
		FROM mcp_connections WHERE user_id = ? AND revoked_at IS NULL ORDER BY created_at DESC`, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Connection
	for rows.Next() {
		var c Connection
		var created int64
		var used sql.NullInt64
		if err := rows.Scan(&c.ID, &c.ClientID, &c.Name, &c.Scope, &created, &used); err != nil {
			return nil, err
		}
		c.CreatedAt = db.ToTime(created)
		if used.Valid {
			t := db.ToTime(used.Int64)
			c.LastUsedAt = &t
		}
		gr, err := s.db.QueryContext(ctx, `
			SELECT g.space_id, sp.name, g.path, g.access
			FROM mcp_connection_grants g JOIN spaces sp ON sp.id = g.space_id
			WHERE g.connection_id = ? ORDER BY sp.name, g.path`, c.ID)
		if err != nil {
			return nil, err
		}
		for gr.Next() {
			var root Root
			if err := gr.Scan(&root.SpaceID, &root.SpaceName, &root.Path, &root.Access); err != nil {
				gr.Close()
				return nil, err
			}
			c.Grants = append(c.Grants, root)
		}
		if err := gr.Close(); err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

func (s *Service) RevokeConnection(ctx context.Context, userID, connectionID string) error {
	res, err := s.db.ExecContext(ctx, `
		UPDATE mcp_connections SET revoked_at = ?
		WHERE id = ? AND user_id = ? AND revoked_at IS NULL`, db.Now(), connectionID, userID)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrConnectionAbsent
	}
	_, _ = s.db.ExecContext(ctx, `UPDATE mcp_tokens SET revoked_at = coalesce(revoked_at, ?) WHERE connection_id = ?`, db.Now(), connectionID)
	return nil
}

// RevokeAllForUser is used after a password change. MCP credentials are
// device credentials just like app tokens, so a security reset retires them
// too without deleting the connection history immediately.
func (s *Service) RevokeAllForUser(ctx context.Context, userID string) error {
	now := db.Now()
	_, err := s.db.ExecContext(ctx, `
		UPDATE mcp_connections SET revoked_at = coalesce(revoked_at, ?)
		WHERE user_id = ?`, now, userID)
	return err
}

func (s *Service) RevokeToken(ctx context.Context, raw string) {
	var connectionID, familyID, kind string
	err := s.db.QueryRowContext(ctx, `SELECT connection_id, family_id, kind FROM mcp_tokens WHERE token_hash = ?`, auth.HashToken(raw)).Scan(&connectionID, &familyID, &kind)
	if err != nil {
		return // RFC 7009 deliberately does not reveal whether a token existed.
	}
	if kind == "refresh" {
		_, _ = s.db.ExecContext(ctx, `UPDATE mcp_tokens SET revoked_at = coalesce(revoked_at, ?) WHERE family_id = ?`, db.Now(), familyID)
	} else {
		_, _ = s.db.ExecContext(ctx, `UPDATE mcp_tokens SET revoked_at = coalesce(revoked_at, ?) WHERE token_hash = ?`, db.Now(), auth.HashToken(raw))
	}
	_ = connectionID
}

func (s *Service) PurgeExpired(ctx context.Context) error {
	now := db.Now()
	if _, err := s.db.ExecContext(ctx, `DELETE FROM mcp_auth_codes WHERE expires_at < ?`, now); err != nil {
		return err
	}
	if _, err := s.db.ExecContext(ctx, `DELETE FROM mcp_tokens WHERE expires_at < ?`, now-RefreshTokenTTL.Milliseconds()); err != nil {
		return err
	}
	_, err := s.db.ExecContext(ctx, `
		DELETE FROM mcp_clients
		WHERE created_at < ?
		  AND NOT EXISTS (SELECT 1 FROM mcp_connections c WHERE c.client_id = mcp_clients.client_id)`,
		now-(24*time.Hour).Milliseconds())
	return err
}

func normalizeScope(raw string) (string, error) {
	set := map[string]bool{}
	for _, item := range strings.Fields(raw) {
		switch item {
		case ScopeRead, ScopeWrite:
			set[item] = true
		case "offline_access":
			// Refresh tokens are always rotated and issued; retain this familiar
			// client request semantically without making it an authority bit.
		default:
			return "", fmt.Errorf("%w: unsupported scope %q", ErrInvalidRequest, item)
		}
	}
	if set[ScopeWrite] {
		set[ScopeRead] = true
	}
	if len(set) == 0 {
		set[ScopeRead] = true
	}
	var out []string
	for _, item := range []string{ScopeRead, ScopeWrite} {
		if set[item] {
			out = append(out, item)
		}
	}
	return strings.Join(out, " "), nil
}

func scopeSet(raw string) map[string]bool {
	out := map[string]bool{}
	for _, s := range strings.Fields(raw) {
		out[s] = true
	}
	return out
}

func scopeSubset(sub, sup string) bool {
	all := scopeSet(sup)
	for item := range scopeSet(sub) {
		if !all[item] {
			return false
		}
	}
	return true
}

func validPKCEChallenge(v string) bool {
	if len(v) != 43 {
		return false
	}
	_, err := base64.RawURLEncoding.DecodeString(v)
	return err == nil
}

func validPKCEVerifier(v string) bool {
	if len(v) < 43 || len(v) > 128 {
		return false
	}
	for _, r := range v {
		if !(r >= 'a' && r <= 'z') && !(r >= 'A' && r <= 'Z') && !(r >= '0' && r <= '9') && !strings.ContainsRune("-._~", r) {
			return false
		}
	}
	return true
}

func verifyPKCE(verifier, challenge string) bool {
	sum := sha256.Sum256([]byte(verifier))
	actual := base64.RawURLEncoding.EncodeToString(sum[:])
	return subtle.ConstantTimeCompare([]byte(actual), []byte(challenge)) == 1
}
