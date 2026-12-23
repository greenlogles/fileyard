package auth

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"net/mail"
	"net/netip"
	"strings"
	"time"

	"github.com/greenlogles/fileyard/internal/db"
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
	ErrResetInvalid    = errors.New("this reset link is invalid, expired, or already used")
	// ErrAccountLocked is the account-wide lock, as opposed to the caller's
	// address being throttled. It wraps ErrRateLimited so existing checks hold;
	// the distinction lets the UI point at the way out (a password reset).
	ErrAccountLocked = fmt.Errorf("this account is temporarily locked after too many failed sign-ins: %w", ErrRateLimited)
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

	// An address that keeps exhausting its budget is locked for longer each
	// time: lockoutTime, then double, up to maxLockout. strikeDecay is how long
	// it must stay quiet before that history is forgotten.
	maxLockout  = 24 * time.Hour
	strikeDecay = 24 * time.Hour

	ipKeyPrefix = "ip:"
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
	// MustChangePassword is set when someone else chose the password. The
	// session works only for replacing it until it is cleared.
	MustChangePassword bool
	// EmailVerifyPending marks an account whose address is unproven (created
	// through an open invite while email is configured). It cannot sign in and
	// is invisible to lookups by email until confirmed.
	EmailVerifyPending bool
}

type Session struct {
	ID        string
	UserID    string
	CSRFToken string
	ExpiresAt time.Time
	// ReauthAt is when this session last proved its credentials: at sign-in,
	// or by re-entering them for the admin section.
	ReauthAt time.Time
}

// AdminReauthWindow is how long a proof of credentials covers the admin
// section. A session cookie lives for weeks; a cookie lifted from a browser
// should not carry admin rights for all of them.
const AdminReauthWindow = 15 * time.Minute

// RecentlyAuthenticated reports whether the session proved its credentials
// within AdminReauthWindow of now.
func (s *Session) RecentlyAuthenticated(now time.Time) bool {
	return now.Sub(s.ReauthAt) < AdminReauthWindow
}

type Service struct {
	db     *db.DB
	params Params
	log    *slog.Logger

	// Set once at startup from configuration, before the service is shared.
	allowEnv     []netip.Prefix
	allowPrivate bool
}

func NewService(database *db.DB) *Service {
	return &Service{db: database, params: DefaultParams(), log: slog.Default(), allowPrivate: true}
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

	hash, err := HashPasswordContext(ctx, password, s.params)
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
	// Every caller of CreateUser vouches for the address (admin, setup, SSO
	// with a verified email), so it outranks an unconfirmed claim on it.
	if err := supersedeUnverified(ctx, s.db, email); err != nil {
		return nil, err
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
	// An unconfirmed account does not own its address yet. Hiding it here makes
	// every caller -- sharing, password reset, invites, SSO linking -- treat
	// the address as unclaimed, which is what it is.
	return s.scanUser(s.db.QueryRowContext(ctx, selectUser+` WHERE email_lower = ? AND email_verify_pending = 0`,
		strings.ToLower(strings.TrimSpace(email))))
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

// SearchUsers suggests share recipients: active, confirmed accounts whose
// email or display name contains q. Disabled and unconfirmed accounts are left
// out for the same reason GetUserByEmail hides the latter -- sharing with them
// would not reach anyone who can sign in.
func (s *Service) SearchUsers(ctx context.Context, q string, limit int) ([]User, error) {
	pat := "%" + strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`).Replace(strings.ToLower(strings.TrimSpace(q))) + "%"
	rows, err := s.db.QueryContext(ctx, selectUser+`
		WHERE disabled = 0 AND email_verify_pending = 0
		  AND (email_lower LIKE ? ESCAPE '\' OR LOWER(display_name) LIKE ? ESCAPE '\')
		ORDER BY email_lower LIMIT ?`, pat, pat, limit)
	if err != nil {
		return nil, fmt.Errorf("search users: %w", err)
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
	hash, err := HashPasswordContext(ctx, newPassword, s.params)
	if err != nil {
		return err
	}
	res, err := s.db.ExecContext(ctx,
		`UPDATE users SET password_hash = ?, must_change_password = 0, updated_at = ? WHERE id = ?`,
		hash, db.Now(), userID)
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
	return s.AuthenticateFrom(ctx, email, password, rateKey, "")
}

// AuthenticateFrom is Authenticate for a sign-in that may come from a browser
// already recognised for this account (deviceToken, from TrustDevice).
//
// A recognised device is throttled on its own budget instead of the account's
// and the address's. That is the point of it: anyone who knows an email can
// exhaust the account budget and lock it, and without this the owner would be
// locked out with them. Guessing from a recognised device is still capped --
// at that device's budget, and only for the account it was recognised for,
// which someone obtains only by having signed in to that account before.
func (s *Service) AuthenticateFrom(ctx context.Context, email, password, rateKey, deviceToken string) (*User, error) {
	emailLower := strings.ToLower(strings.TrimSpace(email))

	// Reserve attempts before spending Argon2 work. The conditional upsert is
	// the synchronization: parallel requests cannot all observe an unlocked row
	// and turn a ten-guess budget into hundreds of guesses.
	// An allowlisted address skips only its own lockout. The account lockout
	// still applies, so guessing one person's password from the LAN is as
	// limited as from anywhere else.
	keys := []string{"user:" + emailLower}
	if deviceKey, ok := s.deviceBudgetKey(ctx, deviceToken, emailLower); ok {
		keys = []string{deviceKey}
	} else if !s.loginExempt(ctx, rateKey) {
		keys = []string{ipKeyPrefix + rateKey, "user:" + emailLower}
	}
	for _, key := range keys {
		if err := s.reserveLoginAttempt(ctx, key); err != nil {
			if errors.Is(err, ErrRateLimited) && isAccountKey(key) {
				return nil, ErrAccountLocked
			}
			return nil, err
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
		mustChange  int
		pending     int
	)
	err := s.db.QueryRowContext(ctx, `
		SELECT id, email, display_name, password_hash, is_admin, disabled, created_at, quota_bytes,
		       must_change_password, email_verify_pending
		FROM users WHERE email_lower = ?`, emailLower).
		Scan(&id, &emailStored, &displayName, &hash, &isAdmin, &disabled, &createdAt, &quotaBytes, &mustChange, &pending)

	if errors.Is(err, sql.ErrNoRows) {
		// Hash a dummy password anyway. Returning immediately makes an unknown
		// email measurably faster than a known one, which enumerates accounts.
		_, _ = HashPasswordContext(ctx, "dummy-password-for-constant-time", s.params)
		return nil, ErrBadCredentials
	}
	if err != nil {
		return nil, fmt.Errorf("look up user: %w", err)
	}

	ok, err := VerifyPasswordContext(ctx, password, hash)
	if err != nil {
		return nil, fmt.Errorf("verify password: %w", err)
	}
	if !ok {
		return nil, ErrBadCredentials
	}

	// Check disabled only after the password verifies, so the error does not
	// reveal that an account exists to someone who guessed wrong.
	if disabled == 1 {
		return nil, ErrAccountDisabled
	}

	for _, key := range keys {
		if strings.HasPrefix(key, ipKeyPrefix) {
			s.clearIPFailures(ctx, key)
		} else {
			s.clearFailures(ctx, key)
		}
	}
	// The right password lifts the account-wide lock however it arrived: the
	// lock exists to stop guessing, and this was not a guess.
	s.clearFailures(ctx, "user:"+emailLower)

	// After the password, like disabled: only the holder of the password
	// learns the account is waiting for confirmation.
	if pending == 1 {
		return nil, ErrEmailUnverified
	}

	// Transparently upgrade a hash made with weaker parameters.
	if NeedsRehash(hash, s.params) {
		if newHash, herr := HashPasswordContext(ctx, password, s.params); herr == nil {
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

		MustChangePassword: mustChange == 1,
	}, nil
}

// ipLockout is how long the next lock lasts for an address that has already
// been locked `strikes` times.
func ipLockout(strikes int) time.Duration {
	if strikes < 0 {
		strikes = 0
	}
	if strikes >= 7 {
		return maxLockout
	}
	if d := lockoutTime << strikes; d < maxLockout {
		return d
	}
	return maxLockout
}

func (s *Service) reserveLoginAttempt(ctx context.Context, key string) error {
	now := db.Now()
	escalate := strings.HasPrefix(key, ipKeyPrefix)

	if err := s.resetAttemptBudget(ctx, key, now, escalate); err != nil {
		return err
	}

	lock, escalation := lockoutTime, 0
	if escalate {
		var strikes int
		err := s.db.QueryRowContext(ctx, `SELECT strikes FROM login_attempts WHERE key = ?`, key).Scan(&strikes)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return fmt.Errorf("read login strikes: %w", err)
		}
		lock, escalation = ipLockout(strikes), 1
	}

	// Columns on the right-hand side are qualified with the table name.
	// Postgres rejects a bare `failures` here as ambiguous between the existing
	// row and the proposed one; SQLite accepts either form. Leaving it
	// unqualified silently disabled throttling on Postgres.
	res, err := s.db.ExecContext(ctx, `
		INSERT INTO login_attempts (key, failures, first_failed, last_failed, locked_until, strikes)
		VALUES (?, 1, ?, ?, NULL, 0)
		ON CONFLICT (key) DO UPDATE SET
			failures = login_attempts.failures + 1,
			last_failed = excluded.last_failed,
			locked_until = CASE
				WHEN login_attempts.failures + 1 >= ? THEN ?
				ELSE login_attempts.locked_until
			END,
			strikes = login_attempts.strikes + CASE
				WHEN login_attempts.failures + 1 >= ? THEN ?
				ELSE 0
			END
		WHERE login_attempts.failures < ?
		  AND (login_attempts.locked_until IS NULL OR login_attempts.locked_until <= ?)`,
		key, now, now, maxFailures, now+lock.Milliseconds(), maxFailures, escalation, maxFailures, now)
	if err != nil {
		return fmt.Errorf("reserve login attempt: %w", err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrRateLimited
	}
	return nil
}

// resetAttemptBudget gives a key a fresh budget once its lock has run out or it
// has gone quiet. For an address the strike count survives that, which is the
// whole point: otherwise every expiry hands an attacker a new set of guesses at
// the same short lockout. It is forgotten only after strikeDecay of silence.
func (s *Service) resetAttemptBudget(ctx context.Context, key string, now int64, escalate bool) error {
	if !escalate {
		// Once the lock expires, a person gets a fresh budget rather than one
		// guess followed immediately by another lock.
		if _, err := s.db.ExecContext(ctx, `
			DELETE FROM login_attempts
			WHERE key = ? AND (last_failed < ? OR (locked_until IS NOT NULL AND locked_until <= ?))`,
			key, now-failureWindow.Milliseconds(), now); err != nil {
			return fmt.Errorf("reset login attempt budget: %w", err)
		}
		return nil
	}
	forget := now - strikeDecay.Milliseconds()
	if _, err := s.db.ExecContext(ctx, `
		DELETE FROM login_attempts
		WHERE key = ? AND last_failed < ? AND (locked_until IS NULL OR locked_until < ?)`,
		key, forget, forget); err != nil {
		return fmt.Errorf("forget quiet address: %w", err)
	}
	if _, err := s.db.ExecContext(ctx, `
		UPDATE login_attempts SET failures = 0, first_failed = ?, locked_until = NULL
		WHERE key = ? AND ((locked_until IS NOT NULL AND locked_until <= ?)
		                OR (locked_until IS NULL AND last_failed < ?))`,
		now, key, now, now-failureWindow.Milliseconds()); err != nil {
		return fmt.Errorf("reset address attempt budget: %w", err)
	}
	return nil
}

func (s *Service) clearFailures(ctx context.Context, key string) {
	s.db.ExecContext(ctx, `DELETE FROM login_attempts WHERE key = ?`, key)
}

// clearIPFailures runs after a correct password. It resets the budget but keeps
// the strikes: otherwise an attacker holding one valid account of their own
// could sign in between bursts and start from nothing every time. If a lock is
// set at this point, the correct password was the tenth attempt of the run and
// is what tripped it, so that one strike is not the person's fault and is
// taken back.
func (s *Service) clearIPFailures(ctx context.Context, key string) {
	s.db.ExecContext(ctx, `
		UPDATE login_attempts SET failures = 0,
			strikes = CASE WHEN locked_until IS NOT NULL AND strikes > 0 THEN strikes - 1 ELSE strikes END,
			locked_until = NULL
		WHERE key = ?`, key)
	s.db.ExecContext(ctx, `DELETE FROM login_attempts WHERE key = ? AND strikes = 0`, key)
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
		INSERT INTO sessions (id, user_id, csrf_token, user_agent, ip, last_ip, created_at, expires_at, last_seen_at, reauth_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		id, userID, csrf, truncate(userAgent, 255), ip, ip, now, expires, now, now)
	if err != nil {
		return "", nil, fmt.Errorf("create session: %w", err)
	}
	return token, &Session{ID: id, UserID: userID, CSRFToken: csrf, ExpiresAt: db.ToTime(expires), ReauthAt: db.ToTime(now)}, nil
}

// ValidateSession resolves a cookie value to its user, rejecting expired
// sessions and disabled accounts. The disabled check happens here, on every
// request, so an admin disabling an account takes effect immediately.
// sessionWriteTimeout bounds the bookkeeping writes made while validating a
// session or an app token. SQLite has one writer, and a scan committing a large batch or a
// backup holds it for seconds; without a bound every authenticated request
// queues behind that for a timestamp nobody is waiting on. Skipping it costs
// nothing: the next request a minute later tries again.
const sessionWriteTimeout = 250 * time.Millisecond

func (s *Service) bestEffortWrite(ctx context.Context, q string, args ...any) {
	ctx, cancel := context.WithTimeout(ctx, sessionWriteTimeout)
	defer cancel()
	if _, err := s.db.ExecContext(ctx, q, args...); err != nil && s.log != nil {
		s.log.Debug("skipped sign-in bookkeeping write", "error", err)
	}
}

func (s *Service) ValidateSession(ctx context.Context, token string) (*User, *Session, error) {
	return s.ValidateSessionFrom(ctx, token, "")
}

// ValidateSessionFrom is ValidateSession that also records the address the
// request came from, so the account page can show where a session was last used.
func (s *Service) ValidateSessionFrom(ctx context.Context, token, ip string) (*User, *Session, error) {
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
		lastIP       string
		mustChange   int
		reauthAt     int64
	)
	err := s.db.QueryRowContext(ctx, `
		SELECT s.user_id, s.csrf_token, s.expires_at, s.last_seen_at, s.last_ip, s.reauth_at,
		       u.email, u.display_name, u.is_admin, u.disabled, u.created_at, u.quota_bytes, u.must_change_password
		FROM sessions s JOIN users u ON u.id = s.user_id
		WHERE s.id = ?`, id).
		Scan(&userID, &csrf, &expiresAt, &lastSeenAt, &lastIP, &reauthAt, &email, &name, &isAdmin, &disabled, &createdAt, &quotaBytes, &mustChange)

	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil, ErrSessionInvalid
	}
	if err != nil {
		return nil, nil, fmt.Errorf("look up session: %w", err)
	}
	if expiresAt < db.Now() {
		s.bestEffortWrite(ctx, `DELETE FROM sessions WHERE id = ?`, id)
		return nil, nil, ErrSessionInvalid
	}
	if disabled == 1 {
		return nil, nil, ErrAccountDisabled
	}

	// Touch last_seen_at at most once a minute: writing on every request would
	// serialize the whole server behind SQLite's single writer.
	// A changed address is written at once, so a stolen cookie replayed from
	// elsewhere shows up on the next page load rather than a minute later.
	now := db.Now()
	moved := ip != "" && ip != lastIP
	if moved || now-lastSeenAt > time.Minute.Milliseconds() {
		if ip == "" {
			ip = lastIP
		}
		s.bestEffortWrite(ctx, `UPDATE sessions SET last_seen_at = ?, last_ip = ? WHERE id = ?`, now, ip, id)
	}

	return &User{
			ID:          userID,
			Email:       email,
			DisplayName: name,
			IsAdmin:     isAdmin == 1,
			CreatedAt:   db.ToTime(createdAt),
			QuotaBytes:  quotaBytes,

			MustChangePassword: mustChange == 1,
		}, &Session{
			ID:        id,
			UserID:    userID,
			CSRFToken: csrf,
			ExpiresAt: db.ToTime(expiresAt),
			ReauthAt:  db.ToTime(reauthAt),
		}, nil
}

// MarkReauthenticated records that a session has just proved its credentials
// again. A plain write, not best effort: the caller is waiting on it.
func (s *Service) MarkReauthenticated(ctx context.Context, sessionID string) error {
	if _, err := s.db.ExecContext(ctx,
		`UPDATE sessions SET reauth_at = ? WHERE id = ?`, db.Now(), sessionID); err != nil {
		return fmt.Errorf("mark session reauthenticated: %w", err)
	}
	return nil
}

func (s *Service) DeleteSession(ctx context.Context, token string) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM sessions WHERE id = ?`, HashToken(token))
	return err
}

// RevokeSession ends one of a user's sessions by its listed ID. Scoped to the
// user, so an ID from someone else's list deletes nothing.
func (s *Service) RevokeSession(ctx context.Context, userID, sessionID string) error {
	res, err := s.db.ExecContext(ctx,
		`DELETE FROM sessions WHERE id = ? AND user_id = ?`, sessionID, userID)
	if err != nil {
		return fmt.Errorf("revoke session: %w", err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrSessionInvalid
	}
	return nil
}

// RevokeOtherSessions ends every session of a user except keep.
func (s *Service) RevokeOtherSessions(ctx context.Context, userID, keep string) (int64, error) {
	res, err := s.db.ExecContext(ctx,
		`DELETE FROM sessions WHERE user_id = ? AND id <> ?`, userID, keep)
	if err != nil {
		return 0, fmt.Errorf("revoke other sessions: %w", err)
	}
	n, _ := res.RowsAffected()
	return n, nil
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
		args []any
	}{
		{"sessions", `DELETE FROM sessions WHERE expires_at < ?`, []any{now}},
		{"invites", `DELETE FROM invites WHERE accepted_at IS NULL AND expires_at < ?`, []any{now}},
		// A row with strikes is an address being remembered, and may still be
		// locked for far longer than failureWindow. Only strikeDecay of silence
		// after the lock ends lets it go -- purging it sooner would unblock it.
		{"login attempts", `DELETE FROM login_attempts WHERE last_failed < ? AND strikes = 0`,
			[]any{now - failureWindow.Milliseconds()}},
		// An unconfirmed account whose every link has expired: the address was
		// never proved, so the claim on it lapses and frees it for its owner.
		// Pending accounts have no personal space or shares, so nothing else
		// is left behind.
		{"unconfirmed accounts", `DELETE FROM users WHERE email_verify_pending = 1 AND created_at < ?
			AND NOT EXISTS (SELECT 1 FROM email_verifications v WHERE v.user_id = users.id AND v.expires_at >= ?)`,
			[]any{now - VerifyTTL.Milliseconds(), now}},
		{"email verifications", `DELETE FROM email_verifications WHERE expires_at < ?`, []any{now}},
		{"trusted devices", `DELETE FROM trusted_devices WHERE expires_at < ?`, []any{now}},
		// The longest budget window is a day; past that a row decides nothing.
		{"request budgets", `DELETE FROM request_budgets WHERE window_start < ?`,
			[]any{now - 24*time.Hour.Milliseconds()}},
		{"login strikes", `DELETE FROM login_attempts WHERE last_failed < ? AND (locked_until IS NULL OR locked_until < ?)`,
			[]any{now - strikeDecay.Milliseconds(), now - strikeDecay.Milliseconds()}},
	}
	for _, st := range stmts {
		if _, err := s.db.ExecContext(ctx, st.sql, st.args...); err != nil {
			return fmt.Errorf("purge %s: %w", st.what, err)
		}
	}
	return nil
}

// ---------------------------------------------------------------- helpers

const selectUser = `SELECT id, email, display_name, is_admin, disabled, created_at, quota_bytes, must_change_password, email_verify_pending FROM users`

type rowScanner interface{ Scan(dest ...any) error }

func (s *Service) scanUser(row rowScanner) (*User, error) {
	return scanUserRow(row)
}

func scanUserRow(row rowScanner) (*User, error) {
	var (
		u                                   User
		isAdmin, disabled, mustChg, pending int
		createdAt                           int64
	)
	err := row.Scan(&u.ID, &u.Email, &u.DisplayName, &isAdmin, &disabled, &createdAt, &u.QuotaBytes, &mustChg, &pending)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("scan user: %w", err)
	}
	u.IsAdmin = isAdmin == 1
	u.Disabled = disabled == 1
	u.MustChangePassword = mustChg == 1
	u.EmailVerifyPending = pending == 1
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

// SessionInfo is one signed-in browser, for the account page.
type SessionInfo struct {
	ID         string    `json:"id"`
	UserAgent  string    `json:"userAgent"`
	IP         string    `json:"ip"`
	LastIP     string    `json:"lastIp"`
	CreatedAt  time.Time `json:"createdAt"`
	LastSeenAt time.Time `json:"lastSeenAt"`
	Current    bool      `json:"current"`
}

// ListSessions returns a user's live sessions, most recently used first.
// current is the caller's own session id, flagged so the UI can say "this one".
func (s *Service) ListSessions(ctx context.Context, userID, current string) ([]SessionInfo, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT id, user_agent, ip, last_ip, created_at, last_seen_at
		FROM sessions WHERE user_id = ? AND expires_at > ?
		ORDER BY last_seen_at DESC`, userID, db.Now())
	if err != nil {
		return nil, fmt.Errorf("list sessions: %w", err)
	}
	defer rows.Close()
	var out []SessionInfo
	for rows.Next() {
		var si SessionInfo
		var created, seen int64
		if err := rows.Scan(&si.ID, &si.UserAgent, &si.IP, &si.LastIP, &created, &seen); err != nil {
			return nil, fmt.Errorf("scan session: %w", err)
		}
		si.CreatedAt, si.LastSeenAt = db.ToTime(created), db.ToTime(seen)
		si.Current = si.ID == current
		out = append(out, si)
	}
	return out, rows.Err()
}
