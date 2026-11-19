package oidc

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"github.com/greenlogles/fileyard/internal/auth"
	"github.com/greenlogles/fileyard/internal/db"
)

var (
	// ErrNoAccount is returned when signup is disabled and the identity has no
	// local account yet.
	ErrNoAccount = errors.New("no account here matches that sign-in, and this server does not create accounts automatically")
	// ErrAccountDisabled mirrors the password path: a disabled account must not
	// become reachable through a second door.
	ErrAccountDisabled = errors.New("this account is disabled")
	// ErrLinkNeedsSignIn refuses to attach a new identity by email alone to an
	// account that is protected by more than its password.
	ErrLinkNeedsSignIn = errors.New("an account with this address already exists and is protected by " +
		"administrator rights or two-factor authentication. Sign in with your password, " +
		"then connect single sign-on from Settings")
	// ErrIdentityTaken is returned when an explicit link names an identity that
	// already belongs to another account.
	ErrIdentityTaken = errors.New("that single sign-on identity is already connected to another account")
)

// Users is the subset of the auth service this package needs.
type Users interface {
	GetUser(ctx context.Context, id string) (*auth.User, error)
	GetUserByEmail(ctx context.Context, email string) (*auth.User, error)
	CreateUser(ctx context.Context, email, password, displayName string, isAdmin bool) (*auth.User, error)
	SetAdmin(ctx context.Context, userID string, isAdmin bool) error
}

// SecondFactor reports whether an account has a confirmed second factor.
type SecondFactor func(ctx context.Context, userID string) (bool, error)

// Linker resolves a provider identity to a local account.
type Linker struct {
	db           *db.DB
	users        Users
	secondFactor SecondFactor
}

func NewLinker(database *db.DB, users Users, secondFactor SecondFactor) *Linker {
	return &Linker{db: database, users: users, secondFactor: secondFactor}
}

// Resolve maps an identity to a local user, creating the account when the
// provider is trusted to do so.
//
// Three cases, in order:
//
//  1. The (issuer, subject) pair is already linked. This is the normal path and
//     the only one that does not depend on the email address at all.
//  2. An account exists with that email. It is linked, but *only* when the
//     provider says the email is verified -- otherwise anyone who can set their
//     own email at the provider could claim someone else's account here -- and
//     never for an admin or an account with a second factor (see below).
//  3. No account. Created when signup is allowed.
//
// created reports whether a new account was made, so the caller can set up a
// personal space for it.
func (l *Linker) Resolve(ctx context.Context, id *Identity, allowSignup bool) (user *auth.User, created bool, err error) {
	// 1. Known identity.
	var userID string
	err = l.db.QueryRowContext(ctx,
		`SELECT user_id FROM oidc_identities WHERE issuer = ? AND subject = ?`,
		id.Issuer, id.Subject).Scan(&userID)
	switch {
	case err == nil:
		u, err := l.users.GetUser(ctx, userID)
		if err != nil {
			return nil, false, fmt.Errorf("load linked account: %w", err)
		}
		if u.Disabled {
			return nil, false, ErrAccountDisabled
		}
		if err := l.touch(ctx, id, u.ID); err != nil {
			return nil, false, err
		}
		return u, false, nil
	case !errors.Is(err, sql.ErrNoRows):
		return nil, false, fmt.Errorf("look up linked identity: %w", err)
	}

	// 2. Existing local account with the same address.
	existing, err := l.users.GetUserByEmail(ctx, id.Email)
	if err == nil && existing != nil {
		// This is the account-takeover path if the provider is careless, so it
		// requires an explicitly verified address. A provider that does not
		// report verification cannot claim an existing account.
		if !id.EmailVerified {
			return nil, false, ErrEmailUnverified
		}
		if existing.Disabled {
			return nil, false, ErrAccountDisabled
		}
		// SSO sign-in skips the local second factor, so linking by email would
		// replace "password and code" with "whoever the provider says owns
		// this address". For an admin or a 2FA account that is a downgrade the
		// owner must choose, by connecting from Settings while signed in.
		protected := existing.IsAdmin
		if !protected && l.secondFactor != nil {
			if protected, err = l.secondFactor(ctx, existing.ID); err != nil {
				return nil, false, fmt.Errorf("check second factor: %w", err)
			}
		}
		if protected {
			return nil, false, ErrLinkNeedsSignIn
		}
		if err := l.link(ctx, id, existing.ID); err != nil {
			return nil, false, err
		}
		return existing, false, nil
	}
	if err != nil && !errors.Is(err, auth.ErrNotFound) && !errors.Is(err, sql.ErrNoRows) {
		return nil, false, fmt.Errorf("look up account by email: %w", err)
	}

	// 3. New account.
	if !allowSignup {
		return nil, false, ErrNoAccount
	}
	if !id.EmailVerified {
		return nil, false, ErrEmailUnverified
	}

	// No password is set: this account has no password to guess, and the
	// password field holds an unusable hash rather than an empty string so that
	// nothing can authenticate against it by accident.
	pw, err := RandomString()
	if err != nil {
		return nil, false, err
	}
	u, err := l.users.CreateUser(ctx, id.Email, pw, id.Name, false)
	if err != nil {
		return nil, false, fmt.Errorf("create account for %s: %w", id.Email, err)
	}
	if err := l.link(ctx, id, u.ID); err != nil {
		return nil, false, err
	}
	return u, true, nil
}

// LinkTo connects an identity to an account whose owner is signed in and
// asked for it. The email need not match: the owner proved who they are here,
// and the provider proved who they are there.
func (l *Linker) LinkTo(ctx context.Context, id *Identity, userID string) error {
	var current string
	err := l.db.QueryRowContext(ctx,
		`SELECT user_id FROM oidc_identities WHERE issuer = ? AND subject = ?`,
		id.Issuer, id.Subject).Scan(&current)
	switch {
	case err == nil && current != userID:
		return ErrIdentityTaken
	case err != nil && !errors.Is(err, sql.ErrNoRows):
		return fmt.Errorf("look up linked identity: %w", err)
	}
	return l.link(ctx, id, userID)
}

// LinkedUser returns the account an identity is already linked to, or "" if
// none. Unlike Resolve it never links or creates anything.
func (l *Linker) LinkedUser(ctx context.Context, id *Identity) (string, error) {
	var userID string
	err := l.db.QueryRowContext(ctx,
		`SELECT user_id FROM oidc_identities WHERE issuer = ? AND subject = ?`,
		id.Issuer, id.Subject).Scan(&userID)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("look up linked identity: %w", err)
	}
	return userID, nil
}

// SyncAdmin applies group-derived admin rights.
//
// Only ever called when the provider is configured with admin groups, so an
// install that does not use them keeps admin entirely local. Rights are removed
// as well as granted: leaving someone admin after they were taken out of the
// group would make the group meaningless.
func (l *Linker) SyncAdmin(ctx context.Context, u *auth.User, shouldBeAdmin bool) error {
	if u.IsAdmin == shouldBeAdmin {
		return nil
	}
	return l.users.SetAdmin(ctx, u.ID, shouldBeAdmin)
}

func (l *Linker) link(ctx context.Context, id *Identity, userID string) error {
	now := db.Now()
	_, err := l.db.ExecContext(ctx, `
		INSERT INTO oidc_identities (issuer, subject, user_id, email, created_at, last_login)
		VALUES (?, ?, ?, ?, ?, ?)
		ON CONFLICT (issuer, subject) DO UPDATE SET
			user_id = excluded.user_id,
			email = excluded.email,
			last_login = excluded.last_login`,
		id.Issuer, id.Subject, userID, id.Email, now, now)
	if err != nil {
		return fmt.Errorf("link identity: %w", err)
	}
	return nil
}

func (l *Linker) touch(ctx context.Context, id *Identity, userID string) error {
	_, err := l.db.ExecContext(ctx,
		`UPDATE oidc_identities SET last_login = ?, email = ? WHERE issuer = ? AND subject = ?`,
		db.Now(), id.Email, id.Issuer, id.Subject)
	if err != nil {
		return fmt.Errorf("record sso login: %w", err)
	}
	return nil
}
