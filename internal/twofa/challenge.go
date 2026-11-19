package twofa

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/greenlogles/fileyard/internal/auth"
	"github.com/greenlogles/fileyard/internal/db"
)

// Challenge is a login that has passed the password but not the second factor.
type Challenge struct {
	// Token is the opaque value handed to the client; only its hash is stored.
	Token  string `json:"token"`
	Method Method `json:"method"`
	// SentTo is a masked address, for the email method, so the user knows where
	// to look without the page disclosing the full address to a shoulder-surfer.
	SentTo string `json:"sentTo,omitempty"`
}

// Required reports whether a user must pass a second factor, and by which
// method. Callers use it right after a password check.
func (s *Service) Required(ctx context.Context, userID string) (Method, bool, error) {
	var (
		method      string
		confirmedAt sql.NullInt64
	)
	err := s.db.QueryRowContext(ctx,
		`SELECT method, confirmed_at FROM user_2fa WHERE user_id = ?`, userID).
		Scan(&method, &confirmedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return "", false, nil
	}
	if err != nil {
		return "", false, fmt.Errorf("check 2fa requirement: %w", err)
	}
	if !confirmedAt.Valid {
		return "", false, nil
	}
	return Method(method), true, nil
}

// StartChallenge issues a short-lived challenge after a correct password.
//
// The half-authenticated state lives on the server, not in a client-held claim,
// so it cannot be forged or extended, and it disappears on its own.
func (s *Service) StartChallenge(ctx context.Context, userID, email string, method Method) (*Challenge, error) {
	return s.startChallenge(ctx, userID, email, method,
		"Your "+s.issuer+" sign-in code",
		"Your sign-in code is %s\n\nIt expires in 10 minutes.\n"+
			"If you did not try to sign in, change your password.\n")
}

// StartConfirmation issues a challenge for a signed-in user to prove the
// second factor again before a sensitive change. It is the same challenge as
// at sign-in, with the same lockouts; only the email wording differs, so a
// code that arrives unasked reads as what it is.
func (s *Service) StartConfirmation(ctx context.Context, userID, email string) (*Challenge, error) {
	method, required, err := s.Required(ctx, userID)
	if err != nil {
		return nil, err
	}
	if !required {
		return nil, ErrNotEnrolled
	}
	return s.startChallenge(ctx, userID, email, method,
		"Your "+s.issuer+" confirmation code",
		"Your confirmation code is %s\n\nIt expires in 10 minutes.\n"+
			"Someone signed in to your account asked to change its security settings. "+
			"If that was not you, change your password.\n")
}

func (s *Service) startChallenge(ctx context.Context, userID, email string, method Method, subject, bodyFormat string) (*Challenge, error) {
	locked, err := s.accountChallengeLocked(ctx, userID)
	if err != nil {
		return nil, err
	}
	if locked {
		return nil, ErrTooManyAttempts
	}

	token, err := auth.NewToken()
	if err != nil {
		return nil, err
	}

	now := db.Now()
	ch := &Challenge{Token: token, Method: method}

	var emailHash string
	if method == MethodEmail {
		if s.mailer == nil || !s.mailer.Enabled() {
			// The factor was enrolled while SMTP worked and it no longer does.
			// Failing closed is correct: silently skipping the second factor
			// would be worse than a login the admin has to repair.
			return nil, ErrEmailUnavailable
		}
		code, err := NumericCode(emailCodeDigits)
		if err != nil {
			return nil, err
		}
		emailHash = auth.HashToken(code)
		if err := s.mailer.Send(ctx, email, subject, fmt.Sprintf(bodyFormat, code)); err != nil {
			return nil, fmt.Errorf("send sign-in code: %w", err)
		}
		ch.SentTo = maskEmail(email)
	}

	if _, err := s.db.ExecContext(ctx, `
		INSERT INTO login_challenges (id, user_id, method, email_code_hash, created_at, expires_at)
		VALUES (?, ?, ?, ?, ?, ?)`,
		auth.HashToken(token), userID, string(method), emailHash,
		now, now+challengeTTL.Milliseconds()); err != nil {
		return nil, fmt.Errorf("store challenge: %w", err)
	}
	return ch, nil
}

// VerifyChallenge checks a code against a challenge and returns the user it
// belongs to. A recovery code is accepted in place of the normal one.
//
// The challenge is consumed on success, and destroyed after too many failures:
// a 6-digit code has a million possibilities, and an attacker who already has
// the password would otherwise simply try them.
func (s *Service) VerifyChallenge(ctx context.Context, token, code string) (userID string, err error) {
	id := auth.HashToken(token)

	var (
		method    string
		emailHash string
		expiresAt int64
	)
	err = s.db.QueryRowContext(ctx, `
		SELECT user_id, method, email_code_hash, expires_at
		FROM login_challenges WHERE id = ?`, id).
		Scan(&userID, &method, &emailHash, &expiresAt)
	if errors.Is(err, sql.ErrNoRows) {
		return "", ErrChallengeExpired
	}
	if err != nil {
		return "", fmt.Errorf("read challenge: %w", err)
	}

	if expiresAt < db.Now() {
		s.db.ExecContext(ctx, `DELETE FROM login_challenges WHERE id = ?`, id)
		return "", ErrChallengeExpired
	}

	// Claim both guess budgets before checking the code. The conditional
	// updates are the synchronization: parallel submissions cannot all observe
	// one old counter and turn a five-attempt challenge into unlimited guesses.
	if err := s.reserveAccountChallengeAttempt(ctx, userID); err != nil {
		return "", err
	}
	if err := s.reserveChallengeAttempt(ctx, id); err != nil {
		return "", err
	}

	code = strings.TrimSpace(code)

	// A recovery code is always accepted, whichever method is enrolled: it
	// exists precisely for when the normal method is unavailable.
	if ok, rerr := s.consumeRecoveryCode(ctx, userID, code); rerr != nil {
		return "", rerr
	} else if ok {
		if err := s.consumeChallenge(ctx, id); err != nil {
			return "", err
		}
		s.clearAccountChallengeAttempts(ctx, userID)
		return userID, nil
	}

	var verified bool
	switch Method(method) {
	case MethodTOTP:
		verified, err = s.verifyTOTP(ctx, userID, code)
		if err != nil {
			return "", err
		}
	case MethodEmail:
		verified = emailHash != "" && auth.TokenMatches(code, emailHash)
	default:
		return "", ErrUnknownMethod
	}

	if !verified {
		return "", ErrBadCode
	}

	if err := s.consumeChallenge(ctx, id); err != nil {
		return "", err
	}
	s.clearAccountChallengeAttempts(ctx, userID)
	return userID, nil
}

// reserveChallengeAttempt atomically claims one try on a single challenge.
func (s *Service) reserveChallengeAttempt(ctx context.Context, id string) error {
	now := db.Now()
	res, err := s.db.ExecContext(ctx, `
		UPDATE login_challenges SET attempts = attempts + 1
		WHERE id = ? AND expires_at >= ? AND attempts < ?`,
		id, now, maxChallengeAttempts)
	if err != nil {
		return fmt.Errorf("reserve challenge attempt: %w", err)
	}
	if n, _ := res.RowsAffected(); n != 0 {
		return nil
	}

	var expiresAt int64
	err = s.db.QueryRowContext(ctx,
		`SELECT expires_at FROM login_challenges WHERE id = ?`, id).Scan(&expiresAt)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrChallengeExpired
	}
	if err != nil {
		return fmt.Errorf("read exhausted challenge: %w", err)
	}
	if expiresAt < now {
		_, _ = s.db.ExecContext(ctx, `DELETE FROM login_challenges WHERE id = ?`, id)
		return ErrChallengeExpired
	}
	return ErrTooManyAttempts
}

// consumeChallenge makes a successful code single-use under concurrency. This
// is especially important for emailed codes, which have no monotonic counter.
func (s *Service) consumeChallenge(ctx context.Context, id string) error {
	res, err := s.db.ExecContext(ctx, `DELETE FROM login_challenges WHERE id = ?`, id)
	if err != nil {
		return fmt.Errorf("consume challenge: %w", err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrChallengeExpired
	}
	return nil
}

func accountChallengeKey(userID string) string { return "2fa:" + userID }

func (s *Service) accountChallengeLocked(ctx context.Context, userID string) (bool, error) {
	var lockedUntil sql.NullInt64
	err := s.db.QueryRowContext(ctx,
		`SELECT locked_until FROM login_attempts WHERE key = ?`, accountChallengeKey(userID)).Scan(&lockedUntil)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("check 2fa lockout: %w", err)
	}
	return lockedUntil.Valid && lockedUntil.Int64 > db.Now(), nil
}

// reserveAccountChallengeAttempt claims one try across every challenge for an
// account. The existing login-attempt janitor owns the lifecycle of this row.
func (s *Service) reserveAccountChallengeAttempt(ctx context.Context, userID string) error {
	key := accountChallengeKey(userID)
	now := db.Now()
	_, err := s.db.ExecContext(ctx, `
		DELETE FROM login_attempts
		WHERE key = ? AND (last_failed < ? OR (locked_until IS NOT NULL AND locked_until <= ?))`,
		key, now-accountChallengeWindow.Milliseconds(), now)
	if err != nil {
		return fmt.Errorf("reset 2fa attempt budget: %w", err)
	}

	res, err := s.db.ExecContext(ctx, `
		INSERT INTO login_attempts (key, failures, first_failed, last_failed, locked_until)
		VALUES (?, 1, ?, ?, NULL)
		ON CONFLICT (key) DO UPDATE SET
			failures = login_attempts.failures + 1,
			last_failed = excluded.last_failed,
			locked_until = CASE
				WHEN login_attempts.failures + 1 >= ? THEN ?
				ELSE login_attempts.locked_until
			END
		WHERE login_attempts.failures < ?
		  AND (login_attempts.locked_until IS NULL OR login_attempts.locked_until <= ?)`,
		key, now, now, maxAccountChallengeAttempts,
		now+accountChallengeLockout.Milliseconds(), maxAccountChallengeAttempts, now)
	if err != nil {
		return fmt.Errorf("reserve 2fa attempt budget: %w", err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrTooManyAttempts
	}
	return nil
}

func (s *Service) clearAccountChallengeAttempts(ctx context.Context, userID string) {
	_, _ = s.db.ExecContext(ctx,
		`DELETE FROM login_attempts WHERE key = ?`, accountChallengeKey(userID))
}

// verifyTOTP checks the code and enforces single use of each time step.
func (s *Service) verifyTOTP(ctx context.Context, userID, code string) (bool, error) {
	var (
		encSecret string
		lastUsed  uint64
	)
	err := s.db.QueryRowContext(ctx,
		`SELECT totp_secret, last_counter FROM user_2fa WHERE user_id = ?`, userID).
		Scan(&encSecret, &lastUsed)
	if err != nil {
		return false, fmt.Errorf("read totp secret: %w", err)
	}

	raw, err := s.box.Decrypt(encSecret)
	if err != nil {
		return false, fmt.Errorf("decrypt totp secret: %w", err)
	}

	counter, ok := Validate(raw, code, time.Now())
	if !ok {
		return false, nil
	}
	// Refuse a counter already used. Without this the same code works for the
	// whole 30-second step, so anyone who observed it can replay it.
	if counter <= lastUsed {
		return false, ErrCodeReused
	}
	res, err := s.db.ExecContext(ctx, `
		UPDATE user_2fa SET last_counter = ?
		WHERE user_id = ? AND last_counter < ?`, counter, userID, counter)
	if err != nil {
		return false, fmt.Errorf("record counter: %w", err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return false, ErrCodeReused
	}
	return true, nil
}

// consumeRecoveryCode marks a code used, guarded so one code cannot be spent
// twice by two concurrent attempts.
func (s *Service) consumeRecoveryCode(ctx context.Context, userID, code string) (bool, error) {
	normalized := strings.ToLower(strings.TrimSpace(code))
	if normalized == "" {
		return false, nil
	}
	res, err := s.db.ExecContext(ctx, `
		UPDATE recovery_codes SET used_at = ?
		WHERE user_id = ? AND code_hash = ? AND used_at IS NULL`,
		db.Now(), userID, auth.HashToken(normalized))
	if err != nil {
		return false, fmt.Errorf("consume recovery code: %w", err)
	}
	n, _ := res.RowsAffected()
	return n > 0, nil
}

// consumeEmailCode verifies and clears a stored mailed code, used during
// enrollment.
func (s *Service) consumeEmailCode(ctx context.Context, id, code string) error {
	if err := s.reserveChallengeAttempt(ctx, id); err != nil {
		return err
	}
	var (
		hash      string
		expiresAt int64
	)
	err := s.db.QueryRowContext(ctx,
		`SELECT email_code_hash, expires_at FROM login_challenges WHERE id = ?`, id).
		Scan(&hash, &expiresAt)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrChallengeExpired
	}
	if err != nil {
		return fmt.Errorf("read enrollment code: %w", err)
	}
	if expiresAt < db.Now() {
		s.db.ExecContext(ctx, `DELETE FROM login_challenges WHERE id = ?`, id)
		return ErrChallengeExpired
	}
	if !auth.TokenMatches(strings.TrimSpace(code), hash) {
		return ErrBadCode
	}
	return s.consumeChallenge(ctx, id)
}

// PurgeExpired clears dead challenges, called by the janitor.
func (s *Service) PurgeExpired(ctx context.Context) error {
	_, err := s.db.ExecContext(ctx,
		`DELETE FROM login_challenges WHERE expires_at < ?`, db.Now())
	return err
}

// maskEmail shows enough to identify the mailbox without printing it in full
// on a page someone else may be looking at.
func maskEmail(email string) string {
	local, domain, ok := strings.Cut(email, "@")
	if !ok || local == "" {
		return "your email address"
	}
	if len(local) <= 2 {
		return local[:1] + "***@" + domain
	}
	return local[:2] + strings.Repeat("*", min(len(local)-2, 6)) + "@" + domain
}
