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
	"github.com/greenlogles/fileyard/internal/mail"
	"github.com/greenlogles/fileyard/internal/secret"
)

var (
	ErrNotEnrolled     = errors.New("two-factor authentication is not set up")
	ErrAlreadyEnrolled = errors.New("two-factor authentication is already enabled")
	ErrBadCode         = errors.New("that code is not correct")
	// Deliberately worded as an instruction: this fires when someone enrolls
	// and signs in inside the same 30-second step, which is a normal thing to
	// do and must not read like a malfunction.
	ErrCodeReused       = errors.New("that code was already used; wait for your app to show the next one")
	ErrChallengeExpired = errors.New("this sign-in attempt expired; start again")
	ErrTooManyAttempts  = errors.New("too many incorrect codes; start again")
	ErrEmailUnavailable = errors.New("email codes need SMTP configured on the server")
	ErrUnknownMethod    = errors.New("unknown two-factor method")
)

// Method is how the second factor is delivered.
type Method string

const (
	// MethodTOTP is an authenticator app. Works offline and does not depend on
	// mail delivery, which is why it is the recommended choice.
	MethodTOTP Method = "totp"
	// MethodEmail sends a one-time code. Weaker — anyone holding the mailbox
	// holds the factor — but it needs no app, which matters for less technical
	// household members.
	MethodEmail Method = "email"
)

func (m Method) Valid() bool { return m == MethodTOTP || m == MethodEmail }

const (
	// challengeTTL bounds a half-finished login.
	challengeTTL = 10 * time.Minute
	// maxChallengeAttempts before the challenge is destroyed. A 6-digit code
	// has a million possibilities; without a cap, an attacker holding a stolen
	// password could simply try them.
	maxChallengeAttempts = 5
	// emailCodeDigits is the length of a mailed code.
	emailCodeDigits = 6
	// recoveryCodeCount issued at enrollment.
	recoveryCodeCount = 10
	// A challenge is short-lived, but someone holding the password can request
	// another. This account-wide budget prevents replacement challenges from
	// resetting the number of guesses indefinitely.
	maxAccountChallengeAttempts = 10
	accountChallengeLockout     = 15 * time.Minute
	accountChallengeWindow      = time.Hour
)

// Mailer is the subset of the mail sender this package needs.
type Mailer interface {
	Send(ctx context.Context, to, subject string, c mail.Content) error
	Enabled() bool
}

type Service struct {
	db     *db.DB
	box    *secret.Box
	mailer Mailer
	issuer string
}

func NewService(database *db.DB, box *secret.Box, mailer Mailer, issuer string) *Service {
	return &Service{db: database, box: box, mailer: mailer, issuer: issuer}
}

// Status describes a user's enrollment, for the settings page.
type Status struct {
	Enabled           bool      `json:"enabled"`
	Method            Method    `json:"method,omitempty"`
	ConfirmedAt       time.Time `json:"confirmedAt,omitzero"`
	RecoveryRemaining int       `json:"recoveryRemaining"`
	EmailAvailable    bool      `json:"emailAvailable"`
}

func (s *Service) Status(ctx context.Context, userID string) (*Status, error) {
	st := &Status{EmailAvailable: s.mailer != nil && s.mailer.Enabled()}

	var (
		method      string
		confirmedAt sql.NullInt64
	)
	err := s.db.QueryRowContext(ctx,
		`SELECT method, confirmed_at FROM user_2fa WHERE user_id = ?`, userID).
		Scan(&method, &confirmedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return st, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read 2fa status: %w", err)
	}
	if !confirmedAt.Valid {
		// Enrollment was begun but never confirmed, so it is not active.
		return st, nil
	}

	st.Enabled = true
	st.Method = Method(method)
	st.ConfirmedAt = db.ToTime(confirmedAt.Int64)

	if err := s.db.QueryRowContext(ctx,
		`SELECT count(*) FROM recovery_codes WHERE user_id = ? AND used_at IS NULL`, userID).
		Scan(&st.RecoveryRemaining); err != nil {
		return nil, fmt.Errorf("count recovery codes: %w", err)
	}
	return st, nil
}

// Enrollment is what the user needs to finish setup.
type Enrollment struct {
	Method Method `json:"method"`
	// Secret and URI are set for TOTP only, and only during enrollment.
	Secret          string `json:"secret,omitempty"`
	SecretFormatted string `json:"secretFormatted,omitempty"`
	URI             string `json:"uri,omitempty"`
	// SentTo is set for the email method.
	SentTo string `json:"sentTo,omitempty"`
}

// BeginEnrollment starts setup but does not enable anything: the factor becomes
// active only once ConfirmEnrollment proves the user can produce a code.
// Enabling before that would lock people out of their own accounts.
func (s *Service) BeginEnrollment(ctx context.Context, userID, email string, method Method) (*Enrollment, error) {
	if !method.Valid() {
		return nil, fmt.Errorf("%w: %q", ErrUnknownMethod, method)
	}
	if method == MethodEmail && (s.mailer == nil || !s.mailer.Enabled()) {
		return nil, ErrEmailUnavailable
	}

	st, err := s.Status(ctx, userID)
	if err != nil {
		return nil, err
	}
	if st.Enabled {
		return nil, ErrAlreadyEnrolled
	}

	now := db.Now()
	out := &Enrollment{Method: method}

	var stored string
	if method == MethodTOTP {
		raw, err := GenerateSecret()
		if err != nil {
			return nil, err
		}
		enc, err := s.box.Encrypt(raw)
		if err != nil {
			return nil, fmt.Errorf("encrypt totp secret: %w", err)
		}
		stored = enc
		out.Secret = raw
		out.SecretFormatted = FormatSecret(raw)
		out.URI = ProvisioningURI(s.issuer, email, raw)
	}

	// Replace any unconfirmed attempt rather than accumulating rows.
	_, err = s.db.ExecContext(ctx, `
		INSERT INTO user_2fa (user_id, method, totp_secret, last_counter, confirmed_at, created_at)
		VALUES (?, ?, ?, 0, NULL, ?)
		ON CONFLICT (user_id) DO UPDATE SET
			method = excluded.method,
			totp_secret = excluded.totp_secret,
			last_counter = 0,
			confirmed_at = NULL,
			created_at = excluded.created_at`,
		userID, string(method), stored, now)
	if err != nil {
		return nil, fmt.Errorf("begin enrollment: %w", err)
	}

	if method == MethodEmail {
		code, err := NumericCode(emailCodeDigits)
		if err != nil {
			return nil, err
		}
		// The enrollment code rides in the challenge table so there is one
		// place that knows how to check a mailed code.
		if err := s.storeEnrollmentCode(ctx, userID, code); err != nil {
			return nil, err
		}
		if err := s.mailer.Send(ctx, email,
			"Your "+s.issuer+" verification code",
			codeEmail(code, "Enter this code to turn on emailed sign-in codes.", "")); err != nil {
			return nil, fmt.Errorf("send verification email: %w", err)
		}
		out.SentTo = email
	}
	return out, nil
}

// codeEmail lays out every emailed code the same way.
func codeEmail(code, intro, note string) mail.Content {
	return mail.Content{
		Paragraphs: []string{intro},
		Code:       code,
		Rows:       []mail.Row{{Label: "Code expires", Value: "In 10 minutes"}},
		Note:       note,
	}
}

func (s *Service) storeEnrollmentCode(ctx context.Context, userID, code string) error {
	now := db.Now()
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO login_challenges (id, user_id, method, email_code_hash, created_at, expires_at)
		VALUES (?, ?, ?, ?, ?, ?)`,
		"enroll:"+userID, userID, string(MethodEmail), auth.HashToken(code),
		now, now+challengeTTL.Milliseconds())
	if err != nil {
		// A repeat enrollment reuses the same row id.
		_, err = s.db.ExecContext(ctx, `
			UPDATE login_challenges SET email_code_hash = ?, attempts = 0, created_at = ?, expires_at = ?
			WHERE id = ?`, auth.HashToken(code), now, now+challengeTTL.Milliseconds(), "enroll:"+userID)
		if err != nil {
			return fmt.Errorf("store enrollment code: %w", err)
		}
	}
	return nil
}

// ConfirmEnrollment activates the factor and returns the recovery codes, which
// are shown once and stored hashed.
func (s *Service) ConfirmEnrollment(ctx context.Context, userID, code string) ([]string, error) {
	method, encSecret, confirmed, err := s.enrollment(ctx, userID)
	if err != nil {
		return nil, err
	}
	if confirmed {
		return nil, ErrAlreadyEnrolled
	}

	switch method {
	case MethodTOTP:
		raw, err := s.box.Decrypt(encSecret)
		if err != nil {
			return nil, fmt.Errorf("decrypt totp secret: %w", err)
		}
		counter, ok := Validate(raw, code, time.Now())
		if !ok {
			return nil, ErrBadCode
		}
		if _, err := s.db.ExecContext(ctx,
			`UPDATE user_2fa SET last_counter = ? WHERE user_id = ?`, counter, userID); err != nil {
			return nil, fmt.Errorf("record counter: %w", err)
		}
	case MethodEmail:
		if err := s.consumeEmailCode(ctx, "enroll:"+userID, code); err != nil {
			return nil, err
		}
	default:
		return nil, ErrUnknownMethod
	}

	now := db.Now()
	if _, err := s.db.ExecContext(ctx,
		`UPDATE user_2fa SET confirmed_at = ? WHERE user_id = ?`, now, userID); err != nil {
		return nil, fmt.Errorf("confirm enrollment: %w", err)
	}
	return s.regenerateRecoveryCodes(ctx, userID)
}

// Disable turns the factor off and destroys the recovery codes with it.
func (s *Service) Disable(ctx context.Context, userID string) error {
	return s.db.Tx(ctx, func(tx *db.Tx) error {
		if _, err := tx.ExecContext(ctx, `DELETE FROM user_2fa WHERE user_id = ?`, userID); err != nil {
			return fmt.Errorf("disable 2fa: %w", err)
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM recovery_codes WHERE user_id = ?`, userID); err != nil {
			return fmt.Errorf("clear recovery codes: %w", err)
		}
		return nil
	})
}

// RegenerateRecoveryCodes replaces every code, for when a printout is lost or
// most have been used.
func (s *Service) RegenerateRecoveryCodes(ctx context.Context, userID string) ([]string, error) {
	st, err := s.Status(ctx, userID)
	if err != nil {
		return nil, err
	}
	if !st.Enabled {
		return nil, ErrNotEnrolled
	}
	return s.regenerateRecoveryCodes(ctx, userID)
}

func (s *Service) regenerateRecoveryCodes(ctx context.Context, userID string) ([]string, error) {
	codes := make([]string, 0, recoveryCodeCount)
	for i := 0; i < recoveryCodeCount; i++ {
		tok, err := auth.NewToken()
		if err != nil {
			return nil, err
		}
		// Grouped and lowercased: these get written down, and a wall of
		// mixed-case base64 is easy to transcribe wrongly.
		c := strings.ToLower(tok)
		if len(c) > 10 {
			c = c[:10]
		}
		codes = append(codes, c[:5]+"-"+c[5:])
	}

	err := s.db.Tx(ctx, func(tx *db.Tx) error {
		if _, err := tx.ExecContext(ctx, `DELETE FROM recovery_codes WHERE user_id = ?`, userID); err != nil {
			return fmt.Errorf("clear old recovery codes: %w", err)
		}
		now := db.Now()
		for _, c := range codes {
			if _, err := tx.ExecContext(ctx,
				`INSERT INTO recovery_codes (id, user_id, code_hash, created_at) VALUES (?, ?, ?, ?)`,
				auth.NewID(), userID, auth.HashToken(c), now); err != nil {
				return fmt.Errorf("store recovery code: %w", err)
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return codes, nil
}

func (s *Service) enrollment(ctx context.Context, userID string) (method Method, encSecret string, confirmed bool, err error) {
	var (
		m  string
		ca sql.NullInt64
	)
	err = s.db.QueryRowContext(ctx,
		`SELECT method, totp_secret, confirmed_at FROM user_2fa WHERE user_id = ?`, userID).
		Scan(&m, &encSecret, &ca)
	if errors.Is(err, sql.ErrNoRows) {
		return "", "", false, ErrNotEnrolled
	}
	if err != nil {
		return "", "", false, fmt.Errorf("read enrollment: %w", err)
	}
	return Method(m), encSecret, ca.Valid, nil
}
