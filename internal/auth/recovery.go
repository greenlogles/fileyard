package auth

import (
	"context"
	"crypto/rand"
	"database/sql"
	"errors"
	"fmt"
	"math/big"
	"strings"
	"time"

	"github.com/greenlogles/fileyard/internal/db"
)

const (
	// ResetTTL bounds how long an emailed reset link works. Short, because the
	// link is a password in all but name.
	ResetTTL = time.Hour
	// resetCooldown is the shortest gap between two emails to one account
	// (also used for verification links).
	resetCooldown = time.Minute
	// maxResetEmailsPerDay caps reset emails to one account. With the
	// escalating gaps below, a script requesting non-stop gets five emails a
	// day through, and each extra link only adds to the live ones.
	maxResetEmailsPerDay = 5
	// liveResetLinks is how many unexpired links an account may hold. More
	// than one, so a request made by someone else does not void the link the
	// owner is about to click.
	liveResetLinks = 3
	// ResetIPHourlyLimit bounds reset requests from one address, across all
	// accounts, so the form cannot be used to mail every user on the server.
	ResetIPHourlyLimit = 10
)

// ErrResetThrottled is returned when a reset was requested for the account
// moments ago. Callers answer it exactly like an unknown address.
var ErrResetThrottled = errors.New("a reset was requested recently")

// resetGaps is the wait before the next reset email to one account once n
// have been sent today: 1m, 5m, 15m, then an hour each.
var resetGaps = []time.Duration{time.Minute, 5 * time.Minute, 15 * time.Minute, time.Hour}

// ErrResetIPThrottled refuses forgot-password from an address that has made
// too many requests. Unlike ErrResetThrottled it says nothing about any
// account, so the handler may report it.
var ErrResetIPThrottled = errors.New("too many password reset requests from this address, try again later")

// tempAlphabet leaves out look-alikes (0/O, 1/l/I) because an admin reads this
// aloud or types it into a chat.
const tempAlphabet = "abcdefghijkmnpqrstuvwxyzABCDEFGHJKLMNPQRSTUVWXYZ23456789"

// GenerateTemporaryPassword returns a random password for an admin to hand over.
func GenerateTemporaryPassword() (string, error) {
	const n = 14
	out := make([]byte, n)
	max := big.NewInt(int64(len(tempAlphabet)))
	for i := range out {
		v, err := rand.Int(rand.Reader, max)
		if err != nil {
			return "", fmt.Errorf("generate password: %w", err)
		}
		out[i] = tempAlphabet[v.Int64()]
	}
	return string(out), nil
}

// SetTemporaryPassword replaces a user's password with one chosen by an admin
// and forces them to pick their own at the next sign-in. Existing sessions and
// device tokens are dropped: whoever held them was authenticated by the old
// password, which the admin is replacing precisely because it is not trusted.
func (s *Service) SetTemporaryPassword(ctx context.Context, userID, password string) error {
	if len([]rune(password)) < 8 {
		return ErrWeakPassword
	}
	hash, err := HashPasswordContext(ctx, password, s.params)
	if err != nil {
		return err
	}
	res, err := s.db.ExecContext(ctx,
		`UPDATE users SET password_hash = ?, must_change_password = 1, updated_at = ? WHERE id = ?`,
		hash, db.Now(), userID)
	if err != nil {
		return fmt.Errorf("set temporary password: %w", err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	if err := s.DeleteUserSessions(ctx, userID); err != nil {
		return fmt.Errorf("revoke sessions: %w", err)
	}
	return s.RevokeAllAppTokens(ctx, userID)
}

// MarkMustChangePassword flags an account whose password someone else chose.
func (s *Service) MarkMustChangePassword(ctx context.Context, userID string) error {
	_, err := s.db.ExecContext(ctx,
		`UPDATE users SET must_change_password = 1 WHERE id = ?`, userID)
	return err
}

// RequestPasswordReset issues a single-use reset token for the account with
// this address. ErrNotFound (no such account, or disabled) and
// ErrResetThrottled must be indistinguishable to the caller's client, or the
// form becomes a way to list who has an account here.
func (s *Service) RequestPasswordReset(ctx context.Context, email string) (*User, string, error) {
	u, err := s.GetUserByEmail(ctx, email)
	if err != nil {
		return nil, "", err
	}
	if u.Disabled {
		return nil, "", ErrNotFound
	}

	now := db.Now()
	if err := s.reserveBudget(ctx, "reset-user:"+u.ID, 24*time.Hour, maxResetEmailsPerDay, resetGaps); err != nil {
		if errors.Is(err, errBudgetSpent) {
			return nil, "", ErrResetThrottled
		}
		return nil, "", err
	}

	token, err := NewToken()
	if err != nil {
		return nil, "", err
	}
	err = s.db.Tx(ctx, func(tx *db.Tx) error {
		// Keep the newest live links, dropping used and expired ones. Voiding
		// every earlier link would let anyone who knows the address cancel the
		// owner's reset by requesting another; using any one link voids the
		// rest (see ResetPassword).
		if _, err := tx.ExecContext(ctx, `
			DELETE FROM password_resets WHERE user_id = ? AND id NOT IN (
				SELECT id FROM password_resets
				WHERE user_id = ? AND used_at IS NULL AND expires_at > ?
				ORDER BY created_at DESC LIMIT ?)`,
			u.ID, u.ID, now, liveResetLinks-1); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, `
			INSERT INTO password_resets (id, user_id, token_hash, created_at, expires_at)
			VALUES (?, ?, ?, ?, ?)`,
			NewID(), u.ID, HashToken(token), now, now+ResetTTL.Milliseconds())
		return err
	})
	if err != nil {
		return nil, "", fmt.Errorf("create password reset: %w", err)
	}
	return u, token, nil
}

// ReserveResetRequest spends one forgot-password request from this address.
// Checked before the account is looked up, so it behaves the same whether or
// not the address being asked about has an account.
func (s *Service) ReserveResetRequest(ctx context.Context, ip string) error {
	err := s.reserveBudget(ctx, "reset-ip:"+ip, time.Hour, ResetIPHourlyLimit, nil)
	if errors.Is(err, errBudgetSpent) {
		return ErrResetIPThrottled
	}
	return err
}

// ResetPassword consumes a reset token and sets the new password. Sessions and
// device tokens are revoked for the same reason a password change revokes them.
func (s *Service) ResetPassword(ctx context.Context, token, newPassword string) (*User, error) {
	if len([]rune(newPassword)) < 8 {
		return nil, ErrWeakPassword
	}
	var (
		id, userID string
		expiresAt  int64
		usedAt     sql.NullInt64
	)
	err := s.db.QueryRowContext(ctx,
		`SELECT id, user_id, expires_at, used_at FROM password_resets WHERE token_hash = ?`,
		HashToken(token)).Scan(&id, &userID, &expiresAt, &usedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrResetInvalid
	}
	if err != nil {
		return nil, fmt.Errorf("look up password reset: %w", err)
	}
	if usedAt.Valid || expiresAt < db.Now() {
		return nil, ErrResetInvalid
	}
	u, err := s.GetUser(ctx, userID)
	if err != nil {
		return nil, err
	}
	if u.Disabled {
		return nil, ErrResetInvalid
	}

	hash, err := HashPasswordContext(ctx, newPassword, s.params)
	if err != nil {
		return nil, err
	}
	now := db.Now()
	err = s.db.Tx(ctx, func(tx *db.Tx) error {
		// Guarded by used_at IS NULL: two submissions of one link cannot both win.
		res, err := tx.ExecContext(ctx,
			`UPDATE password_resets SET used_at = ? WHERE id = ? AND used_at IS NULL`, now, id)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return ErrResetInvalid
		}
		if _, err := tx.ExecContext(ctx, `
			UPDATE users SET password_hash = ?, must_change_password = 0, updated_at = ? WHERE id = ?`,
			hash, now, userID); err != nil {
			return err
		}
		// One reset settles it: the other live links are void.
		if _, err := tx.ExecContext(ctx,
			`DELETE FROM password_resets WHERE user_id = ? AND id <> ?`, userID, id); err != nil {
			return err
		}
		// Completing a reset proves control of the mailbox, which is the way
		// back in when someone has been tripping the account lock.
		if err := clearAccountLock(ctx, tx, u.Email); err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, `DELETE FROM sessions WHERE user_id = ?`, userID)
		return err
	})
	if err != nil {
		if errors.Is(err, ErrResetInvalid) {
			return nil, err
		}
		return nil, fmt.Errorf("reset password: %w", err)
	}
	if err := s.RevokeAllAppTokens(ctx, userID); err != nil {
		return u, fmt.Errorf("revoke app tokens: %w", err)
	}
	return u, nil
}

// PendingShare is access promised to an address that had no account yet.
type PendingShare struct {
	SpaceID   string
	Path      string // empty means membership of the whole space
	Role      string
	CreatedBy string
}

// AddInviteShare attaches a space membership or folder grant to an invite.
func (s *Service) AddInviteShare(ctx context.Context, inviteID, spaceID, path, role, createdBy string) error {
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO invite_shares (id, invite_id, space_id, path, role, created_by)
		VALUES (?, ?, ?, ?, ?, ?)`, NewID(), inviteID, spaceID, path, role, createdBy)
	if err != nil {
		return fmt.Errorf("add invite share: %w", err)
	}
	return nil
}

// TakePendingShares returns and removes everything waiting for this address:
// the shares on the invite just accepted, plus those on any other unused invite
// to the same address, so a second share sent before signup is not lost.
//
// Shares on other invites are collected only when the accepted invite was
// itself addressed to this email. An open invite (no address) lets its bearer
// choose any email at signup, and nothing proves they own it; following the
// address there would hand them whatever was shared with the real owner.
// proven says the caller has independently confirmed the address (the
// emailed confirmation link was followed), which unlocks the same collection.
func (s *Service) TakePendingShares(ctx context.Context, inviteID, email string, proven bool) ([]PendingShare, error) {
	email = strings.ToLower(strings.TrimSpace(email))
	var invitedEmail string
	if err := s.db.QueryRowContext(ctx,
		`SELECT email FROM invites WHERE id = ?`, inviteID).Scan(&invitedEmail); err != nil &&
		!errors.Is(err, sql.ErrNoRows) {
		return nil, fmt.Errorf("look up accepted invite: %w", err)
	}
	// Left empty for an open or mismatched invite, which switches off the
	// second clause below.
	matchEmail := ""
	if proven || (invitedEmail != "" && strings.ToLower(strings.TrimSpace(invitedEmail)) == email) {
		matchEmail = email
	}
	rows, err := s.db.QueryContext(ctx, `
		SELECT sh.id, sh.space_id, sh.path, sh.role, sh.created_by
		FROM invite_shares sh JOIN invites i ON i.id = sh.invite_id
		WHERE sh.invite_id = ?
		   OR (? <> '' AND lower(i.email) = ? AND i.accepted_at IS NULL AND i.expires_at > ?)`,
		inviteID, matchEmail, matchEmail, db.Now())
	if err != nil {
		return nil, fmt.Errorf("list pending shares: %w", err)
	}
	var (
		out []PendingShare
		ids []string
	)
	for rows.Next() {
		var id string
		var p PendingShare
		if err := rows.Scan(&id, &p.SpaceID, &p.Path, &p.Role, &p.CreatedBy); err != nil {
			rows.Close()
			return nil, fmt.Errorf("scan pending share: %w", err)
		}
		ids = append(ids, id)
		out = append(out, p)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	for _, id := range ids {
		if _, err := s.db.ExecContext(ctx, `DELETE FROM invite_shares WHERE id = ?`, id); err != nil {
			return out, fmt.Errorf("clear pending share: %w", err)
		}
	}
	return out, nil
}
