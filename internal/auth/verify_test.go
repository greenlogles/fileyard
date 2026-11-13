package auth

import (
	"context"
	"errors"
	"testing"

	"github.com/greenlogles/fileyard/internal/db"
)

func TestOpenInviteAccountWaitsForConfirmation(t *testing.T) {
	ctx := context.Background()
	s := newTestService(t)
	admin, _ := s.CreateUser(ctx, "admin@example.com", "password123", "", true)
	inv, _ := s.CreateInvite(ctx, admin.ID, "", false)

	u, token, err := s.AcceptInviteUnverified(ctx, inv.Token, "carol@example.com", "password123", "")
	if err != nil {
		t.Fatal(err)
	}
	if token == "" || !u.EmailVerifyPending {
		t.Fatalf("open invite: token %q pending %v, want a token and a pending account", token, u.EmailVerifyPending)
	}
	if _, err := s.Authenticate(ctx, "carol@example.com", "password123", "203.0.113.1"); !errors.Is(err, ErrEmailUnverified) {
		t.Errorf("sign-in before confirming: %v, want ErrEmailUnverified", err)
	}
	if _, err := s.GetUserByEmail(ctx, "carol@example.com"); !errors.Is(err, ErrNotFound) {
		t.Errorf("unconfirmed account visible by email: %v", err)
	}

	got, inviteID, err := s.VerifyEmail(ctx, token)
	if err != nil {
		t.Fatal(err)
	}
	if got.EmailVerifyPending || inviteID != inv.ID {
		t.Errorf("after confirming: pending %v invite %q, want active and %q", got.EmailVerifyPending, inviteID, inv.ID)
	}
	if _, _, err := s.VerifyEmail(ctx, token); !errors.Is(err, ErrVerifyInvalid) {
		t.Errorf("second use of the link: %v, want ErrVerifyInvalid", err)
	}
	if _, err := s.Authenticate(ctx, "carol@example.com", "password123", "203.0.113.1"); err != nil {
		t.Errorf("sign-in after confirming: %v", err)
	}
}

func TestAddressedInviteNeedsNoConfirmation(t *testing.T) {
	ctx := context.Background()
	s := newTestService(t)
	admin, _ := s.CreateUser(ctx, "admin@example.com", "password123", "", true)
	inv, _ := s.CreateInvite(ctx, admin.ID, "carol@example.com", false)

	u, token, err := s.AcceptInviteUnverified(ctx, inv.Token, "carol@example.com", "password123", "")
	if err != nil {
		t.Fatal(err)
	}
	if token != "" || u.EmailVerifyPending {
		t.Errorf("addressed invite: token %q pending %v, want neither", token, u.EmailVerifyPending)
	}
}

// Someone who typed an address they do not own must not block its owner. Any
// trusted creation replaces the claim; another unproven claim does not.
func TestTrustedCreationReplacesUnconfirmedClaim(t *testing.T) {
	cases := []struct {
		name    string
		create  func(ctx context.Context, s *Service, adminID string) error
		wantErr error
	}{
		{"admin creates user", func(ctx context.Context, s *Service, adminID string) error {
			_, err := s.CreateUser(ctx, "carol@example.com", "password123", "", false)
			return err
		}, nil},
		{"addressed invite", func(ctx context.Context, s *Service, adminID string) error {
			inv, err := s.CreateInvite(ctx, adminID, "carol@example.com", false)
			if err != nil {
				return err
			}
			_, err = s.AcceptInvite(ctx, inv.Token, "carol@example.com", "password123", "")
			return err
		}, nil},
		{"second open invite", func(ctx context.Context, s *Service, adminID string) error {
			inv, _ := s.CreateInvite(ctx, adminID, "", false)
			_, _, err := s.AcceptInviteUnverified(ctx, inv.Token, "carol@example.com", "password123", "")
			return err
		}, ErrEmailTaken},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			ctx := context.Background()
			s := newTestService(t)
			admin, _ := s.CreateUser(ctx, "admin@example.com", "password123", "", true)
			open, _ := s.CreateInvite(ctx, admin.ID, "", false)
			squatter, _, err := s.AcceptInviteUnverified(ctx, open.Token, "carol@example.com", "password123", "")
			if err != nil {
				t.Fatal(err)
			}

			err = c.create(ctx, s, admin.ID)
			if !errors.Is(err, c.wantErr) {
				t.Fatalf("err = %v, want %v", err, c.wantErr)
			}
			_, getErr := s.GetUser(ctx, squatter.ID)
			if c.wantErr == nil && !errors.Is(getErr, ErrNotFound) {
				t.Errorf("unconfirmed account survived a trusted creation: %v", getErr)
			}
			if c.wantErr != nil && getErr != nil {
				t.Errorf("unconfirmed account removed by an untrusted claim: %v", getErr)
			}
		})
	}
}

func TestJanitorFreesAddressesNeverConfirmed(t *testing.T) {
	ctx := context.Background()
	s := newTestService(t)
	admin, _ := s.CreateUser(ctx, "admin@example.com", "password123", "", true)
	expired := func(email string) *User {
		inv, _ := s.CreateInvite(ctx, admin.ID, "", false)
		u, _, err := s.AcceptInviteUnverified(ctx, inv.Token, email, "password123", "")
		if err != nil {
			t.Fatal(err)
		}
		return u
	}
	stale := expired("stale@example.com")
	fresh := expired("fresh@example.com")
	past := db.Now() - 2*VerifyTTL.Milliseconds()
	if _, err := s.db.ExecContext(ctx, `UPDATE users SET created_at = ? WHERE id = ?`, past, stale.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.ExecContext(ctx, `UPDATE email_verifications SET expires_at = ? WHERE user_id = ?`, past, stale.ID); err != nil {
		t.Fatal(err)
	}

	if err := s.PurgeExpired(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := s.GetUser(ctx, stale.ID); !errors.Is(err, ErrNotFound) {
		t.Errorf("expired unconfirmed account kept: %v", err)
	}
	if _, err := s.GetUser(ctx, fresh.ID); err != nil {
		t.Errorf("unexpired unconfirmed account purged: %v", err)
	}
	if _, err := s.GetUser(ctx, admin.ID); err != nil {
		t.Errorf("confirmed account purged: %v", err)
	}
}

func TestResendVerificationIsThrottled(t *testing.T) {
	ctx := context.Background()
	s := newTestService(t)
	admin, _ := s.CreateUser(ctx, "admin@example.com", "password123", "", true)
	inv, _ := s.CreateInvite(ctx, admin.ID, "", false)
	_, first, err := s.AcceptInviteUnverified(ctx, inv.Token, "carol@example.com", "password123", "")
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.ResendVerification(ctx, "carol@example.com"); !errors.Is(err, ErrVerifyThrottled) {
		t.Fatalf("immediate resend: %v, want ErrVerifyThrottled", err)
	}
	if _, err := s.db.ExecContext(ctx, `UPDATE email_verifications SET created_at = created_at - ?`,
		2*resetCooldown.Milliseconds()); err != nil {
		t.Fatal(err)
	}
	_, second, err := s.ResendVerification(ctx, "carol@example.com")
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.VerifyEmail(ctx, first); !errors.Is(err, ErrVerifyInvalid) {
		t.Errorf("superseded link still works: %v", err)
	}
	if _, inviteID, err := s.VerifyEmail(ctx, second); err != nil || inviteID != inv.ID {
		t.Errorf("reissued link: invite %q err %v, want %q and no error", inviteID, err, inv.ID)
	}
}
