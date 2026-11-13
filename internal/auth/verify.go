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

// VerifyTTL bounds an emailed confirmation link, and with it how long an
// unconfirmed account may hold an address before the janitor frees it.
const VerifyTTL = 24 * time.Hour

var (
	// ErrEmailUnverified is returned by Authenticate for a correct password on
	// an account still waiting for its address to be confirmed.
	ErrEmailUnverified = errors.New("confirm your email address before signing in")
	ErrVerifyInvalid   = errors.New("this confirmation link is invalid or has expired")
	ErrVerifyThrottled = errors.New("a confirmation email was sent moments ago")
)

type execer interface {
	ExecContext(ctx context.Context, q string, args ...any) (sql.Result, error)
}

// supersedeUnverified removes an unconfirmed account holding this address so a
// trusted creation can take it. Safe because a pending account owns nothing: no
// personal space, no shares, no sessions.
func supersedeUnverified(ctx context.Context, x execer, email string) error {
	if _, err := x.ExecContext(ctx,
		`DELETE FROM users WHERE email_lower = ? AND email_verify_pending = 1`,
		strings.ToLower(strings.TrimSpace(email))); err != nil {
		return fmt.Errorf("replace unconfirmed account: %w", err)
	}
	return nil
}

func insertVerification(ctx context.Context, x execer, userID, inviteID, token string, now int64) error {
	var invite any
	if inviteID != "" {
		invite = inviteID
	}
	if _, err := x.ExecContext(ctx, `
		INSERT INTO email_verifications (id, user_id, invite_id, token_hash, created_at, expires_at)
		VALUES (?, ?, ?, ?, ?, ?)`,
		NewID(), userID, invite, HashToken(token), now, now+VerifyTTL.Milliseconds()); err != nil {
		return fmt.Errorf("create email verification: %w", err)
	}
	return nil
}

// VerifyEmail consumes a confirmation token and activates the account. It
// returns the invite the account was created from, if any, so the caller can
// apply the shares that were waiting on it -- now that the address is proved.
func (s *Service) VerifyEmail(ctx context.Context, token string) (*User, string, error) {
	var (
		userID    string
		inviteID  sql.NullString
		expiresAt int64
	)
	err := s.db.QueryRowContext(ctx,
		`SELECT user_id, invite_id, expires_at FROM email_verifications WHERE token_hash = ?`,
		HashToken(token)).Scan(&userID, &inviteID, &expiresAt)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, "", ErrVerifyInvalid
	}
	if err != nil {
		return nil, "", fmt.Errorf("look up email verification: %w", err)
	}
	if expiresAt < db.Now() {
		return nil, "", ErrVerifyInvalid
	}

	err = s.db.Tx(ctx, func(tx *db.Tx) error {
		// Guarded on the flag: two clicks of one link cannot both activate.
		res, err := tx.ExecContext(ctx, `
			UPDATE users SET email_verify_pending = 0, updated_at = ?
			WHERE id = ? AND email_verify_pending = 1 AND disabled = 0`, db.Now(), userID)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return ErrVerifyInvalid
		}
		_, err = tx.ExecContext(ctx, `DELETE FROM email_verifications WHERE user_id = ?`, userID)
		return err
	})
	if err != nil {
		if errors.Is(err, ErrVerifyInvalid) {
			return nil, "", err
		}
		return nil, "", fmt.Errorf("confirm email: %w", err)
	}
	u, err := s.GetUser(ctx, userID)
	if err != nil {
		return nil, "", err
	}
	return u, inviteID.String, nil
}

// ResendVerification issues a fresh confirmation token for an unconfirmed
// account. Only reachable after a correct password (see Authenticate), so the
// only person who can trigger it is the one who created the account; the
// cooldown still keeps a script from flooding a mailbox.
func (s *Service) ResendVerification(ctx context.Context, email string) (*User, string, error) {
	var userID string
	err := s.db.QueryRowContext(ctx,
		`SELECT id FROM users WHERE email_lower = ? AND email_verify_pending = 1 AND disabled = 0`,
		strings.ToLower(strings.TrimSpace(email))).Scan(&userID)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, "", ErrNotFound
	}
	if err != nil {
		return nil, "", fmt.Errorf("look up unconfirmed account: %w", err)
	}

	now := db.Now()
	var (
		latest   sql.NullInt64
		inviteID sql.NullString
	)
	if err := s.db.QueryRowContext(ctx, `
		SELECT created_at, invite_id FROM email_verifications
		WHERE user_id = ? ORDER BY created_at DESC LIMIT 1`, userID).Scan(&latest, &inviteID); err != nil &&
		!errors.Is(err, sql.ErrNoRows) {
		return nil, "", fmt.Errorf("check verification cooldown: %w", err)
	}
	if latest.Valid && now-latest.Int64 < resetCooldown.Milliseconds() {
		return nil, "", ErrVerifyThrottled
	}

	token, err := NewToken()
	if err != nil {
		return nil, "", err
	}
	err = s.db.Tx(ctx, func(tx *db.Tx) error {
		if _, err := tx.ExecContext(ctx, `DELETE FROM email_verifications WHERE user_id = ?`, userID); err != nil {
			return err
		}
		return insertVerification(ctx, tx, userID, inviteID.String, token, now)
	})
	if err != nil {
		return nil, "", fmt.Errorf("reissue email verification: %w", err)
	}
	u, err := s.GetUser(ctx, userID)
	if err != nil {
		return nil, "", err
	}
	return u, token, nil
}
