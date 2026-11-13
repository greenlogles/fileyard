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

type Invite struct {
	ID         string
	Email      string
	IsAdmin    bool
	CreatedBy  string
	CreatedAt  time.Time
	ExpiresAt  time.Time
	AcceptedAt *time.Time
	// Token is populated only by CreateInvite, at the single moment it exists in
	// plaintext. It is never read back from the database.
	Token string
}

// CreateInvite issues a single-use invite. Only the token hash is stored, so the
// admin must copy the link now; it cannot be recovered later.
//
// email is advisory: it prefills the signup form and is shown in the admin list,
// but the invite is bearer-authenticated. Anyone holding the link can use it,
// which is the tradeoff that makes copy-paste invites work without SMTP.
func (s *Service) CreateInvite(ctx context.Context, createdBy, email string, isAdmin bool) (*Invite, error) {
	email = strings.TrimSpace(email)
	if email != "" {
		if err := validateEmail(email); err != nil {
			return nil, err
		}
		// Fail early rather than letting the invitee discover it at signup.
		if _, err := s.GetUserByEmail(ctx, email); err == nil {
			return nil, ErrEmailTaken
		} else if !errors.Is(err, ErrNotFound) {
			return nil, err
		}
	}

	token, err := NewToken()
	if err != nil {
		return nil, err
	}
	now := db.Now()
	expires := now + InviteTTL.Milliseconds()

	inv := &Invite{
		ID:        NewID(),
		Email:     email,
		IsAdmin:   isAdmin,
		CreatedBy: createdBy,
		CreatedAt: db.ToTime(now),
		ExpiresAt: db.ToTime(expires),
		Token:     token,
	}
	_, err = s.db.ExecContext(ctx, `
		INSERT INTO invites (id, token_hash, email, is_admin, created_by, created_at, expires_at)
		VALUES (?, ?, ?, ?, ?, ?, ?)`,
		inv.ID, HashToken(token), email, boolInt(isAdmin), createdBy, now, expires)
	if err != nil {
		return nil, fmt.Errorf("create invite: %w", err)
	}
	return inv, nil
}

// LookupInvite resolves a token for the signup form, without consuming it, so
// the page can prefill the email and show a useful error before the user types
// a password.
func (s *Service) LookupInvite(ctx context.Context, token string) (*Invite, error) {
	var (
		inv        Invite
		isAdmin    int
		createdAt  int64
		expiresAt  int64
		acceptedAt sql.NullInt64
	)
	err := s.db.QueryRowContext(ctx, `
		SELECT id, email, is_admin, created_by, created_at, expires_at, accepted_at
		FROM invites WHERE token_hash = ?`, HashToken(token)).
		Scan(&inv.ID, &inv.Email, &isAdmin, &inv.CreatedBy, &createdAt, &expiresAt, &acceptedAt)

	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrInviteInvalid
	}
	if err != nil {
		return nil, fmt.Errorf("look up invite: %w", err)
	}
	if acceptedAt.Valid {
		return nil, ErrInviteInvalid
	}
	if expiresAt < db.Now() {
		return nil, ErrInviteInvalid
	}

	inv.IsAdmin = isAdmin == 1
	inv.CreatedAt = db.ToTime(createdAt)
	inv.ExpiresAt = db.ToTime(expiresAt)
	return &inv, nil
}

// AcceptInvite consumes a token and creates the account in one transaction.
//
// The UPDATE that marks the invite accepted is guarded by "accepted_at IS NULL"
// and its affected-row count is checked, so two people racing the same link
// cannot both get an account: the loser's update matches zero rows and the whole
// transaction rolls back.
func (s *Service) AcceptInvite(ctx context.Context, token, email, password, displayName string) (*User, error) {
	u, _, err := s.acceptInvite(ctx, token, email, password, displayName, false)
	return u, err
}

// AcceptInviteUnverified is AcceptInvite for when the server can send email.
// For an open invite -- no address named, so the bearer typed one -- the
// account is created pending and a confirmation token is returned to mail.
// For an addressed invite the address is the inviter's statement and no
// confirmation is needed, so the token is empty and the account is ready.
func (s *Service) AcceptInviteUnverified(ctx context.Context, token, email, password, displayName string) (*User, string, error) {
	return s.acceptInvite(ctx, token, email, password, displayName, true)
}

func (s *Service) acceptInvite(ctx context.Context, token, email, password, displayName string, verifyOpen bool) (*User, string, error) {
	inv, err := s.LookupInvite(ctx, token)
	if err != nil {
		return nil, "", err
	}
	pending := verifyOpen && inv.Email == ""

	email = strings.TrimSpace(email)
	if inv.Email != "" && !strings.EqualFold(inv.Email, email) {
		// The invite named an address; honour it rather than letting the bearer
		// pick any address, which would let one leaked link claim an arbitrary
		// identity.
		email = inv.Email
	}
	if err := validateEmail(email); err != nil {
		return nil, "", err
	}
	if len([]rune(password)) < 8 {
		return nil, "", ErrWeakPassword
	}

	hash, err := HashPasswordContext(ctx, password, s.params)
	if err != nil {
		return nil, "", err
	}
	var verifyToken string
	if pending {
		if verifyToken, err = NewToken(); err != nil {
			return nil, "", err
		}
	}
	if displayName == "" {
		displayName, _, _ = strings.Cut(email, "@")
	}

	now := db.Now()
	u := &User{
		ID:          NewID(),
		Email:       email,
		DisplayName: displayName,
		IsAdmin:     inv.IsAdmin,
		CreatedAt:   db.ToTime(now),

		EmailVerifyPending: pending,
	}

	err = s.db.Tx(ctx, func(tx *db.Tx) error {
		// An addressed invite is the inviter vouching for the address, which
		// outranks someone else's unconfirmed claim on it.
		if inv.Email != "" {
			if err := supersedeUnverified(ctx, tx, email); err != nil {
				return err
			}
		}
		// The user must exist before the invite can point at it: accepted_by is
		// a foreign key into users.
		_, err := tx.ExecContext(ctx, `
			INSERT INTO users (id, email, email_lower, display_name, password_hash, is_admin, disabled,
			                   email_verify_pending, created_at, updated_at)
			VALUES (?, ?, ?, ?, ?, ?, 0, ?, ?, ?)`,
			u.ID, email, strings.ToLower(email), displayName, hash, boolInt(inv.IsAdmin), boolInt(pending), now, now)
		if err != nil {
			if isUniqueViolation(err) {
				return ErrEmailTaken
			}
			return fmt.Errorf("insert user: %w", err)
		}

		// Guarded by accepted_at IS NULL and checked for zero rows: whoever
		// loses a race between two people opening the same link matches nothing
		// here, and the rollback undoes the user inserted above.
		res, err := tx.ExecContext(ctx, `
			UPDATE invites SET accepted_at = ?, accepted_by = ?
			WHERE id = ? AND accepted_at IS NULL`, now, u.ID, inv.ID)
		if err != nil {
			return fmt.Errorf("consume invite: %w", err)
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return ErrInviteInvalid
		}
		if pending {
			return insertVerification(ctx, tx, u.ID, inv.ID, verifyToken, now)
		}
		return nil
	})
	if err != nil {
		return nil, "", err
	}
	return u, verifyToken, nil
}

func (s *Service) ListInvites(ctx context.Context) ([]Invite, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT id, email, is_admin, created_by, created_at, expires_at, accepted_at
		FROM invites ORDER BY created_at DESC`)
	if err != nil {
		return nil, fmt.Errorf("list invites: %w", err)
	}
	defer rows.Close()

	var out []Invite
	for rows.Next() {
		var (
			inv                  Invite
			isAdmin              int
			createdAt, expiresAt int64
			acceptedAt           sql.NullInt64
		)
		if err := rows.Scan(&inv.ID, &inv.Email, &isAdmin, &inv.CreatedBy, &createdAt, &expiresAt, &acceptedAt); err != nil {
			return nil, fmt.Errorf("scan invite: %w", err)
		}
		inv.IsAdmin = isAdmin == 1
		inv.CreatedAt = db.ToTime(createdAt)
		inv.ExpiresAt = db.ToTime(expiresAt)
		if acceptedAt.Valid {
			t := db.ToTime(acceptedAt.Int64)
			inv.AcceptedAt = &t
		}
		out = append(out, inv)
	}
	return out, rows.Err()
}

func (s *Service) RevokeInvite(ctx context.Context, id string) error {
	res, err := s.db.ExecContext(ctx, `DELETE FROM invites WHERE id = ? AND accepted_at IS NULL`, id)
	if err != nil {
		return fmt.Errorf("revoke invite: %w", err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrInviteInvalid
	}
	return nil
}
