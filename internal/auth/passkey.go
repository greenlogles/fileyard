package auth

import (
	"context"
	"database/sql"
	"encoding/base64"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/greenlogles/fileyard/internal/db"
)

var (
	ErrPasskeyUnknown  = errors.New("this passkey is not known here")
	ErrPasskeyExists   = errors.New("this passkey is already registered")
	ErrTooManyPasskeys = errors.New("this account has the maximum number of passkeys; remove one first")
	// ErrPasskeyCloned means the signature counter went backwards, which on a
	// device that counts is what a copied key looks like.
	ErrPasskeyCloned = errors.New("this passkey was refused because it may have been copied")
)

const maxPasskeys = 20

// Passkey is one registered passkey.
type Passkey struct {
	ID           string    `json:"id"`
	Name         string    `json:"name"`
	RPID         string    `json:"rpId"`
	CredentialID string    `json:"credentialId"`
	CreatedAt    time.Time `json:"createdAt"`
	// LastUsedAt is null until the first sign-in with it.
	LastUsedAt *time.Time `json:"lastUsedAt"`

	UserID    string `json:"-"`
	PublicKey []byte `json:"-"`
}

const selectPasskey = `SELECT id, user_id, credential_id, public_key, rp_id, name, created_at, last_used_at FROM passkeys`

func scanPasskey(row rowScanner) (*Passkey, error) {
	var (
		p             Passkey
		key           string
		created, used int64
	)
	if err := row.Scan(&p.ID, &p.UserID, &p.CredentialID, &key, &p.RPID, &p.Name, &created, &used); err != nil {
		return nil, err
	}
	var err error
	if p.PublicKey, err = base64.StdEncoding.DecodeString(key); err != nil {
		return nil, fmt.Errorf("decode passkey: %w", err)
	}
	p.CreatedAt = db.ToTime(created)
	if used > 0 {
		t := db.ToTime(used)
		p.LastUsedAt = &t
	}
	return &p, nil
}

// ListPasskeys returns a user's passkeys, oldest first.
func (s *Service) ListPasskeys(ctx context.Context, userID string) ([]Passkey, error) {
	rows, err := s.db.QueryContext(ctx, selectPasskey+` WHERE user_id = ? ORDER BY created_at, id`, userID)
	if err != nil {
		return nil, fmt.Errorf("list passkeys: %w", err)
	}
	defer rows.Close()
	out := []Passkey{}
	for rows.Next() {
		p, err := scanPasskey(rows)
		if err != nil {
			return nil, fmt.Errorf("scan passkey: %w", err)
		}
		out = append(out, *p)
	}
	return out, rows.Err()
}

// PasskeyByCredential finds a passkey by the ID the device gave it, among
// those made for this address.
func (s *Service) PasskeyByCredential(ctx context.Context, credentialID, rpID string) (*Passkey, error) {
	p, err := scanPasskey(s.db.QueryRowContext(ctx,
		selectPasskey+` WHERE credential_id = ? AND rp_id = ?`, credentialID, rpID))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrPasskeyUnknown
	}
	if err != nil {
		return nil, fmt.Errorf("look up passkey: %w", err)
	}
	return p, nil
}

// AddPasskey stores a verified registration.
func (s *Service) AddPasskey(ctx context.Context, p Passkey, signCount uint32) (*Passkey, error) {
	p.Name = strings.TrimSpace(p.Name)
	if p.Name == "" {
		p.Name = "Passkey"
	}
	if r := []rune(p.Name); len(r) > 80 {
		p.Name = string(r[:80])
	}
	now := db.Now()
	p.ID, p.CreatedAt, p.LastUsedAt = NewID(), db.ToTime(now), nil
	err := s.db.Tx(ctx, func(tx *db.Tx) error {
		var n int
		if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM passkeys WHERE user_id = ?`, p.UserID).Scan(&n); err != nil {
			return err
		}
		if n >= maxPasskeys {
			return ErrTooManyPasskeys
		}
		_, err := tx.ExecContext(ctx, `
			INSERT INTO passkeys (id, user_id, credential_id, public_key, rp_id, name, sign_count, created_at)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
			p.ID, p.UserID, p.CredentialID, base64.StdEncoding.EncodeToString(p.PublicKey),
			p.RPID, p.Name, int64(signCount), now)
		return err
	})
	switch {
	case errors.Is(err, ErrTooManyPasskeys):
		return nil, err
	case isUniqueViolation(err):
		return nil, ErrPasskeyExists
	case err != nil:
		return nil, fmt.Errorf("add passkey: %w", err)
	}
	return &p, nil
}

// UsePasskey records a verified use. Synced passkeys always report zero; a
// device that does count must have counted up since last time. The comparison
// is in the statement so that two simultaneous uses cannot both pass.
func (s *Service) UsePasskey(ctx context.Context, id string, signCount uint32) error {
	res, err := s.db.ExecContext(ctx, `
		UPDATE passkeys SET sign_count = ?, last_used_at = ?
		WHERE id = ? AND (sign_count < ? OR (sign_count = 0 AND ? = 0))`,
		int64(signCount), db.Now(), id, int64(signCount), int64(signCount))
	if err != nil {
		return fmt.Errorf("record passkey use: %w", err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrPasskeyCloned
	}
	return nil
}

// RemovePasskey deletes one of a user's passkeys. Scoped to the owner, so
// knowing an ID is not enough to remove someone else's.
func (s *Service) RemovePasskey(ctx context.Context, userID, id string) error {
	res, err := s.db.ExecContext(ctx, `DELETE FROM passkeys WHERE id = ? AND user_id = ?`, id, userID)
	if err != nil {
		return fmt.Errorf("remove passkey: %w", err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrPasskeyUnknown
	}
	return nil
}

// ShouldOfferPasskey reports whether to offer a passkey after signing in: once
// per account, and never to someone who has one.
func (s *Service) ShouldOfferPasskey(ctx context.Context, userID string) (bool, error) {
	var n int
	err := s.db.QueryRowContext(ctx, `
		SELECT count(*) FROM users WHERE id = ? AND passkey_offer_declined = 0
		  AND NOT EXISTS (SELECT 1 FROM passkeys WHERE user_id = users.id)`, userID).Scan(&n)
	if err != nil {
		return false, fmt.Errorf("check passkey offer: %w", err)
	}
	return n == 1, nil
}

// DeclinePasskeyOffer stops the offer. Passkeys stay available in Settings.
func (s *Service) DeclinePasskeyOffer(ctx context.Context, userID string) error {
	if _, err := s.db.ExecContext(ctx,
		`UPDATE users SET passkey_offer_declined = 1 WHERE id = ?`, userID); err != nil {
		return fmt.Errorf("decline passkey offer: %w", err)
	}
	return nil
}

// RevokeCredentials retires everything that signs in without the password:
// app tokens and passkeys. Used whenever a password changes, because a
// compromise that justifies a new password may have added either one.
func (s *Service) RevokeCredentials(ctx context.Context, userID string) error {
	if _, err := s.db.ExecContext(ctx, `DELETE FROM passkeys WHERE user_id = ?`, userID); err != nil {
		return fmt.Errorf("remove passkeys: %w", err)
	}
	if err := s.RevokeAllAppTokens(ctx, userID); err != nil {
		return fmt.Errorf("revoke app tokens: %w", err)
	}
	return nil
}
