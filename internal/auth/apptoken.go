package auth

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/greenlogles/fileyard/internal/db"
)

var ErrTokenInvalid = errors.New("app token is invalid or expired")

const (
	ScopeFilesRead   = "files:read"
	ScopeFilesWrite  = "files:write"
	ScopeSharesWrite = "shares:write"
	ScopeLegacyFull  = "legacy:full"
)

var LegacyTokenScopes = []string{ScopeLegacyFull}
var ClientTokenScopes = []string{ScopeFilesRead, ScopeFilesWrite, ScopeSharesWrite}

// AppTokenPrefix makes a leaked token recognisable in a log or a config file,
// and lets the WebDAV handler tell a token from an account password without
// trying both.
const AppTokenPrefix = "fyd_"

type AppToken struct {
	ID         string     `json:"id"`
	Name       string     `json:"name"`
	CreatedAt  time.Time  `json:"createdAt"`
	LastUsedAt *time.Time `json:"lastUsedAt,omitempty"`
	ExpiresAt  *time.Time `json:"expiresAt,omitempty"`
	Scopes     []string   `json:"scopes"`
	// Token is populated only by CreateAppToken, at the one moment it exists in
	// plaintext. It is never read back.
	Token string `json:"token,omitempty"`
}

// CreateAppToken issues a device credential. The plaintext value is returned
// once and only the hash is stored.
func (s *Service) CreateAppToken(ctx context.Context, userID, name string, ttl time.Duration) (*AppToken, error) {
	return s.CreateAppTokenScoped(ctx, userID, name, ttl, LegacyTokenScopes)
}

func (s *Service) CreateAppTokenScoped(ctx context.Context, userID, name string, ttl time.Duration, scopes []string) (*AppToken, error) {
	name = strings.TrimSpace(name)
	if name == "" {
		name = "Unnamed device"
	}
	if len(name) > 64 {
		name = name[:64]
	}

	raw, err := NewToken()
	if err != nil {
		return nil, err
	}
	token := AppTokenPrefix + raw

	now := db.Now()
	t := &AppToken{
		ID:        NewID(),
		Name:      name,
		CreatedAt: db.ToTime(now),
		Token:     token,
		Scopes:    normalizeScopes(scopes),
	}
	if len(t.Scopes) == 0 {
		return nil, errors.New("app token needs at least one scope")
	}

	var expires any
	if ttl > 0 {
		exp := now + ttl.Milliseconds()
		expires = exp
		e := db.ToTime(exp)
		t.ExpiresAt = &e
	}

	_, err = s.db.ExecContext(ctx, `
		INSERT INTO app_tokens (id, user_id, name, token_hash, created_at, expires_at, scopes)
		VALUES (?, ?, ?, ?, ?, ?, ?)`,
		t.ID, userID, name, HashToken(token), now, expires, strings.Join(t.Scopes, ","))
	if err != nil {
		return nil, fmt.Errorf("create app token: %w", err)
	}
	return t, nil
}

// VerifyAppToken resolves a token to its user.
//
// One indexed lookup on the hash, with no KDF: the token already carries 128
// bits of entropy, so there is nothing to brute force, and a WebDAV client
// issuing dozens of requests per directory cannot afford argon2 on each one.
//
// A disabled account is rejected here, so revoking access takes effect on the
// next request rather than whenever a cache happens to expire.
func (s *Service) VerifyAppToken(ctx context.Context, token string) (*User, error) {
	u, _, err := s.VerifyAppTokenScoped(ctx, token)
	return u, err
}

func (s *Service) VerifyAppTokenScoped(ctx context.Context, token string) (*User, map[string]bool, error) {
	if !strings.HasPrefix(token, AppTokenPrefix) {
		return nil, nil, ErrTokenInvalid
	}

	var (
		tokenID    string
		expiresAt  sql.NullInt64
		lastUsed   sql.NullInt64
		u          User
		isAdmin    int
		disabled   int
		createdAt  int64
		scopeText  string
		mustChange int
	)
	err := s.db.QueryRowContext(ctx, `
		SELECT t.id, t.expires_at, t.last_used_at, t.scopes,
		       u.id, u.email, u.display_name, u.is_admin, u.disabled, u.created_at, u.quota_bytes, u.must_change_password
		FROM app_tokens t JOIN users u ON u.id = t.user_id
		WHERE t.token_hash = ?`, HashToken(token)).
		Scan(&tokenID, &expiresAt, &lastUsed, &scopeText,
			&u.ID, &u.Email, &u.DisplayName, &isAdmin, &disabled, &createdAt, &u.QuotaBytes, &mustChange)

	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil, ErrTokenInvalid
	}
	if err != nil {
		return nil, nil, fmt.Errorf("verify app token: %w", err)
	}

	now := db.Now()
	if expiresAt.Valid && expiresAt.Int64 < now {
		return nil, nil, ErrTokenInvalid
	}
	if disabled == 1 {
		return nil, nil, ErrAccountDisabled
	}

	// Throttled to once a minute: a syncing client would otherwise write on
	// every request and serialize the server behind SQLite's single writer.
	if !lastUsed.Valid || now-lastUsed.Int64 > time.Minute.Milliseconds() {
		s.bestEffortWrite(ctx, `UPDATE app_tokens SET last_used_at = ? WHERE id = ?`, now, tokenID)
	}

	u.IsAdmin = isAdmin == 1
	u.MustChangePassword = mustChange == 1
	u.CreatedAt = db.ToTime(createdAt)
	return &u, scopeSet(strings.Split(scopeText, ",")), nil
}

// LooksLikeAppToken reports whether a credential should be treated as a token
// rather than an account password.
func LooksLikeAppToken(v string) bool { return strings.HasPrefix(v, AppTokenPrefix) }

func (s *Service) ListAppTokens(ctx context.Context, userID string) ([]AppToken, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT id, name, created_at, last_used_at, expires_at, scopes
		FROM app_tokens WHERE user_id = ? ORDER BY created_at DESC`, userID)
	if err != nil {
		return nil, fmt.Errorf("list app tokens: %w", err)
	}
	defer rows.Close()

	var out []AppToken
	for rows.Next() {
		var (
			t         AppToken
			createdAt int64
			lastUsed  sql.NullInt64
			expiresAt sql.NullInt64
			scopeText string
		)
		if err := rows.Scan(&t.ID, &t.Name, &createdAt, &lastUsed, &expiresAt, &scopeText); err != nil {
			return nil, fmt.Errorf("scan app token: %w", err)
		}
		t.CreatedAt = db.ToTime(createdAt)
		t.Scopes = strings.Split(scopeText, ",")
		if lastUsed.Valid {
			v := db.ToTime(lastUsed.Int64)
			t.LastUsedAt = &v
		}
		if expiresAt.Valid {
			v := db.ToTime(expiresAt.Int64)
			t.ExpiresAt = &v
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

func normalizeScopes(in []string) []string {
	allowed := map[string]bool{ScopeFilesRead: true, ScopeFilesWrite: true, ScopeSharesWrite: true, ScopeLegacyFull: true}
	set := map[string]bool{}
	for _, scope := range in {
		if allowed[scope] {
			set[scope] = true
		}
	}
	out := make([]string, 0, len(set))
	for _, scope := range []string{ScopeFilesRead, ScopeFilesWrite, ScopeSharesWrite, ScopeLegacyFull} {
		if set[scope] {
			out = append(out, scope)
		}
	}
	return out
}

func scopeSet(in []string) map[string]bool {
	out := map[string]bool{}
	for _, scope := range in {
		if scope != "" {
			out[scope] = true
		}
	}
	return out
}

// RevokeAppToken deletes one token. Scoped to the owner so knowing an ID is not
// enough to revoke someone else's device.
func (s *Service) RevokeAppToken(ctx context.Context, userID, tokenID string) error {
	res, err := s.db.ExecContext(ctx,
		`DELETE FROM app_tokens WHERE id = ? AND user_id = ?`, tokenID, userID)
	if err != nil {
		return fmt.Errorf("revoke app token: %w", err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrTokenInvalid
	}
	return nil
}

// RevokeAllAppTokens is used when a password changes: a compromise that
// justifies a new password justifies retiring every device credential too.
func (s *Service) RevokeAllAppTokens(ctx context.Context, userID string) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM app_tokens WHERE user_id = ?`, userID)
	return err
}
