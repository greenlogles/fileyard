package oidc

import (
	"context"
	"errors"
	"testing"

	"github.com/greenlogles/fileyard/internal/auth"
	"github.com/greenlogles/fileyard/internal/dbtest"
)

// SSO sign-in skips the local second factor, so attaching an identity to an
// existing account by email alone is an account takeover whenever the
// provider gets the address wrong. Ordinary accounts accept that; accounts
// protected by more than a password must opt in while signed in.
func TestResolveLinksOnlyUnprotectedAccountsByEmail(t *testing.T) {
	ctx := context.Background()
	d := dbtest.Open(t)
	as := auth.NewService(d)
	plain, err := as.CreateUser(ctx, "plain@example.com", "password123", "Plain", false)
	if err != nil {
		t.Fatal(err)
	}
	admin, err := as.CreateUser(ctx, "admin@example.com", "password123", "Admin", true)
	if err != nil {
		t.Fatal(err)
	}
	twoFA, err := as.CreateUser(ctx, "2fa@example.com", "password123", "TwoFA", false)
	if err != nil {
		t.Fatal(err)
	}
	l := NewLinker(d, as, func(_ context.Context, userID string) (bool, error) {
		return userID == twoFA.ID, nil
	})
	identity := func(email string) *Identity {
		return &Identity{Issuer: "https://idp.example.com", Subject: "sub-" + email, Email: email, EmailVerified: true}
	}

	u, _, err := l.Resolve(ctx, identity("plain@example.com"), false)
	if err != nil || u.ID != plain.ID {
		t.Fatalf("plain account: user %v err %v, want linked", u, err)
	}
	for _, email := range []string{"admin@example.com", "2fa@example.com"} {
		if _, _, err := l.Resolve(ctx, identity(email), false); !errors.Is(err, ErrLinkNeedsSignIn) {
			t.Errorf("%s: err %v, want ErrLinkNeedsSignIn", email, err)
		}
	}

	// Connected from Settings, the same identity then signs in.
	if err := l.LinkTo(ctx, identity("admin@example.com"), admin.ID); err != nil {
		t.Fatal(err)
	}
	if u, _, err := l.Resolve(ctx, identity("admin@example.com"), false); err != nil || u.ID != admin.ID {
		t.Fatalf("after explicit link: user %v err %v", u, err)
	}
	// One identity cannot be moved onto a second account.
	if err := l.LinkTo(ctx, identity("admin@example.com"), twoFA.ID); !errors.Is(err, ErrIdentityTaken) {
		t.Errorf("relink to another account: err %v, want ErrIdentityTaken", err)
	}
}
