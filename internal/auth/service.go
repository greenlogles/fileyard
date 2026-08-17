package auth

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"net/mail"
	"strings"
	"time"

	"github.com/greenlogles/dormer/internal/db"
)

var (
	ErrNotFound        = errors.New("user not found")
	ErrEmailTaken      = errors.New("email already registered")
	ErrBadCredentials  = errors.New("incorrect email or password")
	ErrAccountDisabled = errors.New("account is disabled")
	ErrRateLimited     = errors.New("too many failed attempts, try again later")
	ErrSessionInvalid  = errors.New("session is invalid or expired")
	ErrInviteInvalid   = errors.New("invite is invalid, expired, or already used")
	ErrWeakPassword    = errors.New("password must be at least 8 characters")
	ErrLastAdmin       = errors.New("cannot remove the last admin")
	ErrInvalidEmail    = errors.New("email address is not valid")
)

const (
	// SessionTTL is how long a session survives without activity. Long enough
	// that a home user is not re-authenticating daily.
	SessionTTL = 30 * 24 * time.Hour
	// InviteTTL bounds how long an unaccepted invite link stays usable.
	InviteTTL = 7 * 24 * time.Hour

	// maxFailures before an account or IP is locked out, and how long for.
	maxFailures = 10
	lockoutTime = 15 * time.Minute
	// failureWindow resets the counter after a quiet period, so a user who
	// mistypes twice a month is never locked out.
	failureWindow = time.Hour
)

type User struct {
	ID          string
	Email       string
	DisplayName string
	IsAdmin     bool
	Disabled    bool
	CreatedAt   time.Time
	// QuotaBytes caps how much this user's spaces may store; 0 is unlimited,
	// matching the convention --max-upload-bytes already uses.
	QuotaBytes int64
}

type Session struct {
	ID        string
	UserID    string
	CSRFToken string
	ExpiresAt time.Time
}

type Service struct {
	db     *db.DB
	params Params
	log    *slog.Logger
}

func NewService(database *db.DB) *Service {
	return &Service{db: database, params: DefaultParams(), log: slog.Default()}
}

// WithLogger replaces the logger, so a failure on a best-effort path is not
// invisible.
func (s *Service) WithLogger(l *slog.Logger) *Service {
	s.log = l
	return s
}

// ---------------------------------------------------------------- users

// CreateUser registers an account. The caller is responsible for authorization;
// this only enforces data rules.
func (s *Service) CreateUser(ctx context.Context, email, password, displayName string, isAdmin bool) (*User, error) {
	email = strings.TrimSpace(email)
	if err := validateEmail(email); err != nil {
		return nil, err
	}
	if len([]rune(password)) < 8 {
		return nil, ErrWeakPassword
	}

	hash, err := HashPassword(password, s.params)
	if err != nil {
		return nil, err
	}
	if displayName == "" {
		displayName, _, _ = strings.Cut(email, "@")
	}

	now := db.Now()
	u := &User{
		ID:          NewID(),
		Email:       email,
		DisplayName: displayName,
		IsAdmin:     isAdmin,
		CreatedAt:   db.ToTime(now),
	}
	_, err = s.db.ExecContext(ctx, `
		INSERT INTO users (id, email, email_lower, display_name, password_hash, is_admin, disabled, created_at, updated_at)
		VALUES (?, ?, ?, ?, ?, ?, 0, ?, ?)`,
		u.ID, email, strings.ToLower(email), displayName, hash, boolInt(isAdmin), now, now)
	if err != nil {
		if isUniqueViolation(err) {
			return nil, ErrEmailTaken
		}
		return nil, fmt.Errorf("insert user: %w", err)
	}
	return u, nil
}

func (s *Service) GetUser(ctx context.Context, id string) (*User, error) {
	return s.scanUser(s.db.QueryRowContext(ctx, selectUser+` WHERE id = ?`, id))
}

func (s *Service) GetUserByEmail(ctx context.Context, email string) (*User, error) {
	return s.scanUser(s.db.QueryRowContext(ctx, selectUser+` WHERE email_lower = ?`, strings.ToLower(strings.TrimSpace(email))))
}

func (s *Service) ListUsers(ctx context.Context) ([]User, error) {
	rows, err := s.db.QueryContext(ctx, selectUser+` ORDER BY created_at`)
	if err != nil {
		return nil, fmt.Errorf("list users: %w", err)
	}
	defer rows.Close()

	var out []User
	for rows.Next() {
		u, err := scanUserRow(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *u)
	}
	return out, rows.Err()
}

// SetDisabled blocks or restores login. Existing sessions are dropped so the
// change takes effect immediately rather than at the next expiry.
func (s *Service) SetDisabled(ctx context.Context, userID string, disabled bool) error {
	if disabled {
		if err := s.guardLastAdmin(ctx, userID); err != nil {
			return err
		}
	}
	return s.db.Tx(ctx, func(tx *db.Tx) error {
		res, err := tx.ExecContext(ctx,
			`UPDATE users SET disabled = ?, updated_at = ? WHERE id = ?`,
			boolInt(disabled), db.Now(), userID)
		if err != nil {
			return fmt.Errorf("update user: %w", err)
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return ErrNotFound
		}
		if disabled {
			if _, err := tx.ExecContext(ctx, `DELETE FROM sessions WHERE user_id = ?`, userID); err != nil {
				return fmt.Errorf("revoke sessions: %w", err)
			}
		}
		return nil
	})
}

func (s *Service) SetAdmin(ctx context.Context, userID string, isAdmin bool) error {
	if !isAdmin {
		if err := s.guardLastAdmin(ctx, userID); err != nil {
			return err
		}
	}
	res, err := s.db.ExecContext(ctx,
		`UPDATE users SET is_admin = ?, updated_at = ? WHERE id = ?`,
		boolInt(isAdmin), db.Now(), userID)
	if err != nil {
		return fmt.Errorf("update admin flag: %w", err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

// SetQuota caps how many bytes userID's spaces may store; 0 means unlimited.
// Admin-only by convention of every other caller of this package -- a user
// raising their own limit would make the setting decorative.
func (s *Service) SetQuota(ctx context.Context, userID string, bytes int64) error {
	if bytes < 0 {
		return errors.New("quota must not be negative")
	}
	res, err := s.db.ExecContext(ctx,
		`UPDATE users SET quota_bytes = ?, updated_at = ? WHERE id = ?`,
		bytes, db.Now(), userID)
	if err != nil {
		return fmt.Errorf("update quota: %w", err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

func (s *Service) DeleteUser(ctx context.Context, userID string) error {
	if err := s.guardLastAdmin(ctx, userID); err != nil {
		return err
	}
	res, err := s.db.ExecContext(ctx, `DELETE FROM users WHERE id = ?`, userID)
	if err != nil {
		return fmt.Errorf("delete user: %w", err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

// guardLastAdmin refuses an operation that would leave the install with no
// enabled admin, which is unrecoverable through the UI.
func (s *Service) guardLastAdmin(ctx context.Context, userID string) error {
	var isAdmin, disabled int
	err := s.db.QueryRowContext(ctx, `SELECT is_admin, disabled FROM users WHERE id = ?`, userID).Scan(&isAdmin, &disabled)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrNotFound
	}
	if err != nil {
		return fmt.Errorf("check admin: %w", err)
	}
	if isAdmin == 0 || disabled == 1 {
		return nil
	}
	var others int
	if err := s.db.QueryRowContext(ctx,
		`SELECT count(*) FROM users WHERE is_admin = 1 AND disabled = 0 AND id != ?`, userID).Scan(&others); err != nil {
		return fmt.Errorf("count admins: %w", err)
	}
	if others == 0 {
		return ErrLastAdmin
	}
	return nil
}

func (s *Service) ChangePassword(ctx context.Context, userID, newPassword string) error {
	if len([]rune(newPassword)) < 8 {
		return ErrWeakPassword
	}
	hash, err := HashPassword(newPassword, s.params)
	if err != nil {
		return err
	}
	res, err := s.db.ExecContext(ctx,
		`UPDATE users SET password_hash = ?, updated_at = ? WHERE id = ?`, hash, db.Now(), userID)
	if err != nil {
		return fmt.Errorf("update password: %w", err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

func (s *Service) CountUsers(ctx context.Context) (int, error) {
	var n int
	err := s.db.QueryRowContext(ctx, `SELECT count(*) FROM users`).Scan(&n)
	return n, err
}

// ---------------------------------------------------------------- login

// Authenticate verifies credentials and returns the user. rateKey identifies the
// caller (normally the client IP) so a password spray across many accounts is
// throttled as well as a focused attack on one.
func (s *Service) Authenticate(ctx context.Context, email, password, rateKey string) (*User, error) {
	emailLower := strings.ToLower(strings.TrimSpace(email))

	for _, key := range []string{"ip:" + rateKey, "user:" + emailLower} {
		locked, err := s.isLocked(ctx, key)
		if err != nil {
			return nil, err
		}
		if locked {
			return nil, ErrRateLimited
		}
	}

	var (
		id, hash    string
		isAdmin     int
		disabled    int
		displayName string
		emailStored string
		createdAt   int64
		quotaBytes  int64
	)
	err := s.db.QueryRowContext(ctx, `
		SELECT id, email, display_name, password_hash, is_admin, disabled, created_at, quota_bytes
		FROM users WHERE email_lower = ?`, emailLower).
		Scan(&id, &emailStored, &displayName, &hash, &isAdmin, &disabled, &createdAt, &quotaBytes)

	if errors.Is(err, sql.ErrNoRows) {
		// Hash a dummy password anyway. Returning immediately makes an unknown
		// email measurably faster than a known one, which enumerates accounts.
		_, _ = HashPassword("dummy-password-for-constant-time", s.params)
		s.recordFailure(ctx, "ip:"+rateKey)
		s.recordFailure(ctx, "user:"+emailLower)
		return nil, ErrBadCredentials
	}
	if err != nil {
		return nil, fmt.Errorf("look up user: %w", err)
	}

	ok, err := VerifyPassword(password, hash)
	if err != nil {
		return nil, fmt.Errorf("verify password: %w", err)
	}
	if !ok {
		s.recordFailure(ctx, "ip:"+rateKey)
		s.recordFailure(ctx, "user:"+emailLower)
		return nil, ErrBadCredentials
	}

	// Check disabled only after the password verifies, so the error does not
	// reveal that an account exists to someone who guessed wrong.
	if disabled == 1 {
		return nil, ErrAccountDisabled
	}

	s.clearFailures(ctx, "ip:"+rateKey)
	s.clearFailures(ctx, "user:"+emailLower)

	// Transparently upgrade a hash made with weaker parameters.
	if NeedsRehash(hash, s.params) {
		if newHash, herr := HashPassword(password, s.params); herr == nil {
			s.db.ExecContext(ctx, `UPDATE users SET password_hash = ?, updated_at = ? WHERE id = ?`,
				newHash, db.Now(), id)
		}
	}

	return &User{
		ID:          id,
		Email:       emailStored,
		DisplayName: displayName,
		IsAdmin:     isAdmin == 1,
		CreatedAt:   db.ToTime(createdAt),
		QuotaBytes:  quotaBytes,
	}, nil
}

func (s *Service) isLocked(ctx context.Context, key string) (bool, error) {
	var lockedUntil sql.NullInt64
	err := s.db.QueryRowContext(ctx, `SELECT locked_until FROM login_attempts WHERE key = ?`, key).Scan(&lockedUntil)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("check lockout: %w", err)
	}
	return lockedUntil.Valid && lockedUntil.Int64 > db.Now(), nil
}

func (s *Service) recordFailure(ctx context.Context, key string) {
	now := db.Now()
	windowStart := now - failureWindow.Milliseconds()

	// Reset a stale counter first so old failures never accumulate into a
	// lockout for someone who simply mistypes occasionally.
	s.db.ExecContext(ctx, `DELETE FROM login_attempts WHERE key = ? AND last_failed < ?`, key, windowStart)

	// Columns on the right-hand side are qualified with the table name.
	// Postgres rejects a bare `failures` here as ambiguous between the existing
	// row and the proposed one; SQLite accepts either form. Leaving it
	// unqualified silently disabled throttling on Postgres.
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO login_attempts (key, failures, first_failed, last_failed)
		VALUES (?, 1, ?, ?)
		ON CONFLICT (key) DO UPDATE SET
			failures = login_attempts.failures + 1,
			last_failed = excluded.last_failed,
			locked_until = CASE
				WHEN login_attempts.failures + 1 >= ? THEN ?
				ELSE login_attempts.locked_until
			END`,
		key, now, now, maxFailures, now+lockoutTime.Milliseconds())
	if err != nil {
		// Throttling is best-effort and must not fail the login, but it must be
		// visible: swallowing this is how a silently disabled throttle went
		// unnoticed until the suite ran against Postgres.
		s.log.Error("could not record login failure; throttling may be inactive",
			"key", key, "error", err)
	}
}

func (s *Service) clearFailures(ctx context.Context, key string) {
	s.db.ExecContext(ctx, `DELETE FROM login_attempts WHERE key = ?`, key)
}

// ---------------------------------------------------------------- sessions

// CreateSession issues a session and returns the opaque cookie value. Only the
// hash is stored, so a database dump does not yield live sessions.
func (s *Service) CreateSession(ctx context.Context, userID, userAgent, ip string) (token string, sess *Session, err error) {
	token, err = NewToken()
	if err != nil {
		return "", nil, err
	}
	csrf, err := NewToken()
	if err != nil {
		return "", nil, err
	}

	now := db.Now()
	expires := now + SessionTTL.Milliseconds()
	id := HashToken(token)

	_, err = s.db.ExecContext(ctx, `
		INSERT INTO sessions (id, user_id, csrf_token, user_agent, ip, created_at, expires_at, last_seen_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
		id, userID, csrf, truncate(userAgent, 255), ip, now, expires, now)
	if err != nil {
		return "", nil, fmt.Errorf("create session: %w", err)
	}
	return token, &Session{ID: id, UserID: userID, CSRFToken: csrf, ExpiresAt: db.ToTime(expires)}, nil
}

// ValidateSession resolves a cookie value to its user, rejecting expired
// sessions and disabled accounts. The disabled check happens here, on every
// request, so an admin disabling an account takes effect immediately.
func (s *Service) ValidateSession(ctx context.Context, token string) (*User, *Session, error) {
	id := HashToken(token)

	var (
		userID, csrf string
		expiresAt    int64
		lastSeenAt   int64
		email, name  string
		isAdmin      int
		disabled     int
		createdAt    int64
		quotaBytes   int64
	)
	err := s.db.QueryRowContext(ctx, `
		SELECT s.user_id, s.csrf_token, s.expires_at, s.last_seen_at,
		       u.email, u.display_name, u.is_admin, u.disabled, u.created_at, u.quota_bytes
		FROM sessions s JOIN users u ON u.id = s.user_id
		WHERE s.id = ?`, id).
		Scan(&userID, &csrf, &expiresAt, &lastSeenAt, &email, &name, &isAdmin, &disabled, &createdAt, &quotaBytes)

	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil, ErrSessionInvalid
	}
	if err != nil {
		return nil, nil, fmt.Errorf("look up session: %w", err)
	}
	if expiresAt < db.Now() {
		s.db.ExecContext(ctx, `DELETE FROM sessions WHERE id = ?`, id)
		return nil, nil, ErrSessionInvalid
	}
	if disabled == 1 {
		return nil, nil, ErrAccountDisabled
	}

	// Touch last_seen_at at most once a minute: writing on every request would
	// serialize the whole server behind SQLite's single writer.
	if now := db.Now(); now-lastSeenAt > time.Minute.Milliseconds() {
		s.db.ExecContext(ctx, `UPDATE sessions SET last_seen_at = ? WHERE id = ?`, now, id)
	}

	return &User{
			ID:          userID,
			Email:       email,
			DisplayName: name,
			IsAdmin:     isAdmin == 1,
			CreatedAt:   db.ToTime(createdAt),
			QuotaBytes:  quotaBytes,
		}, &Session{
			ID:        id,
			UserID:    userID,
			CSRFToken: csrf,
			ExpiresAt: db.ToTime(expiresAt),
		}, nil
}

func (s *Service) DeleteSession(ctx context.Context, token string) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM sessions WHERE id = ?`, HashToken(token))
	return err
}

func (s *Service) DeleteUserSessions(ctx context.Context, userID string) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM sessions WHERE user_id = ?`, userID)
	return err
}

// PurgeExpired removes dead sessions, invites, and throttle entries. Called
// periodically by the server's janitor.
func (s *Service) PurgeExpired(ctx context.Context) error {
	now := db.Now()
	stmts := []struct {
		what string
		sql  string
	}{
		{"sessions", `DELETE FROM sessions WHERE expires_at < ?`},
		{"invites", `DELETE FROM invites WHERE accepted_at IS NULL AND expires_at < ?`},
		{"login attempts", `DELETE FROM login_attempts WHERE last_failed < ?`},
	}
	for _, st := range stmts {
		cutoff := now
		if st.what == "login attempts" {
			cutoff = now - failureWindow.Milliseconds()
		}
		if _, err := s.db.ExecContext(ctx, st.sql, cutoff); err != nil {
			return fmt.Errorf("purge %s: %w", st.what, err)
		}
	}
	return nil
}

// ---------------------------------------------------------------- helpers

const selectUser = `SELECT id, email, display_name, is_admin, disabled, created_at, quota_bytes FROM users`

type rowScanner interface{ Scan(dest ...any) error }

func (s *Service) scanUser(row rowScanner) (*User, error) {
	return scanUserRow(row)
}

func scanUserRow(row rowScanner) (*User, error) {
	var (
		u                 User
		isAdmin, disabled int
		createdAt         int64
	)
	err := row.Scan(&u.ID, &u.Email, &u.DisplayName, &isAdmin, &disabled, &createdAt, &u.QuotaBytes)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("scan user: %w", err)
	}
	u.IsAdmin = isAdmin == 1
	u.Disabled = disabled == 1
	u.CreatedAt = db.ToTime(createdAt)
	return &u, nil
}

func validateEmail(email string) error {
	if email == "" {
		return fmt.Errorf("%w: empty", ErrInvalidEmail)
	}
	if len(email) > 320 {
		return fmt.Errorf("%w: too long", ErrInvalidEmail)
	}
	addr, err := mail.ParseAddress(email)
	if err != nil {
		return fmt.Errorf("%w: %q", ErrInvalidEmail, email)
	}
	// ParseAddress accepts "Name <a@b>"; only the bare address is acceptable
	// here or the display name would end up in the stored email.
	if addr.Address != email {
		return fmt.Errorf("%w: %q", ErrInvalidEmail, email)
	}
	return nil
}

func isUniqueViolation(err error) bool {
	if err == nil {
		return false
	}
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "unique constraint") || strings.Contains(msg, "duplicate key")
}

func boolInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n]
}
