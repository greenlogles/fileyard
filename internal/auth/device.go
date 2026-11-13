package auth

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/greenlogles/fileyard/internal/db"
)

const (
	// DeviceTTL is how long a browser stays recognised without signing in
	// again. Each successful sign-in from it extends this.
	DeviceTTL = 180 * 24 * time.Hour
	// maxDevicesPerUser bounds rows per account; the least recently used go
	// first, which is the browser least likely to need the separate budget.
	maxDevicesPerUser = 20

	deviceKeyPrefix = "device:"
)

// deviceBudgetKey returns the throttle key for a recognised device presenting
// a sign-in for this address, or false when the token is absent, expired, or
// belongs to a different account. A device recognised for one account gives
// no separate budget for guessing at another.
func (s *Service) deviceBudgetKey(ctx context.Context, token, emailLower string) (string, bool) {
	if token == "" {
		return "", false
	}
	var id string
	err := s.db.QueryRowContext(ctx, `
		SELECT d.id FROM trusted_devices d JOIN users u ON u.id = d.user_id
		WHERE d.token_hash = ? AND u.email_lower = ? AND d.expires_at > ?`,
		HashToken(token), emailLower, db.Now()).Scan(&id)
	if err != nil {
		return "", false
	}
	return deviceKeyPrefix + id, true
}

// TrustDevice records that this browser completed a sign-in for userID and
// returns the token for its cookie. A token already recognised for this
// account is extended rather than replaced, so the cookie stays stable.
func (s *Service) TrustDevice(ctx context.Context, userID, presented string) (string, time.Time, error) {
	now := db.Now()
	expires := now + DeviceTTL.Milliseconds()
	if presented != "" {
		res, err := s.db.ExecContext(ctx, `
			UPDATE trusted_devices SET last_used_at = ?, expires_at = ?
			WHERE token_hash = ? AND user_id = ? AND expires_at > ?`,
			now, expires, HashToken(presented), userID, now)
		if err != nil {
			return "", time.Time{}, fmt.Errorf("extend trusted device: %w", err)
		}
		if n, _ := res.RowsAffected(); n == 1 {
			return presented, db.ToTime(expires), nil
		}
	}

	token, err := NewToken()
	if err != nil {
		return "", time.Time{}, err
	}
	err = s.db.Tx(ctx, func(tx *db.Tx) error {
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO trusted_devices (id, user_id, token_hash, created_at, last_used_at, expires_at)
			VALUES (?, ?, ?, ?, ?, ?)`, NewID(), userID, HashToken(token), now, now, expires); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, `
			DELETE FROM trusted_devices WHERE user_id = ? AND id NOT IN (
				SELECT id FROM trusted_devices WHERE user_id = ?
				ORDER BY last_used_at DESC LIMIT ?)`, userID, userID, maxDevicesPerUser)
		return err
	})
	if err != nil {
		return "", time.Time{}, fmt.Errorf("trust device: %w", err)
	}
	return token, db.ToTime(expires), nil
}

// clearAccountLock lifts the account-wide sign-in lock, used once the person
// has proved control of the mailbox by completing a password reset.
func clearAccountLock(ctx context.Context, x execer, email string) error {
	_, err := x.ExecContext(ctx, `DELETE FROM login_attempts WHERE key = ?`,
		"user:"+strings.ToLower(strings.TrimSpace(email)))
	return err
}

// isAccountKey reports whether a throttle key is the account-wide one, so a
// refusal on it can be reported as a locked account rather than a busy address.
func isAccountKey(key string) bool { return strings.HasPrefix(key, "user:") }
