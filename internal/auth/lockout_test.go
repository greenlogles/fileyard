package auth

import (
	"context"
	"errors"
	"testing"
	"time"
)

func lockAccount(t *testing.T, s *Service, email string) {
	t.Helper()
	ctx := context.Background()
	// Different addresses each time, so it is the account lock that trips, as
	// it would for a distributed attacker.
	for i := 0; i < maxFailures; i++ {
		ip := "198.51.100." + string(rune('0'+i%10))
		if _, err := s.Authenticate(ctx, email, "wrong-password", ip); !errors.Is(err, ErrBadCredentials) {
			t.Fatalf("guess %d: %v", i, err)
		}
	}
	if _, err := s.Authenticate(ctx, email, "password123", "198.51.100.200"); !errors.Is(err, ErrAccountLocked) {
		t.Fatalf("after %d failures: %v, want ErrAccountLocked", maxFailures, err)
	}
}

// Someone who knows only an email can lock the account against new browsers,
// but not against one the owner has signed in from before.
func TestRecognisedDeviceIsNotHeldByAccountLock(t *testing.T) {
	ctx := context.Background()
	s := newTestService(t)
	alice, _ := s.CreateUser(ctx, "alice@example.com", "password123", "", false)
	bob, _ := s.CreateUser(ctx, "bob@example.com", "password123", "", false)
	device, _, err := s.TrustDevice(ctx, alice.ID, "")
	if err != nil {
		t.Fatal(err)
	}

	lockAccount(t, s, "alice@example.com")
	if !errors.Is(ErrAccountLocked, ErrRateLimited) {
		t.Fatal("ErrAccountLocked must still read as ErrRateLimited")
	}
	if _, err := s.AuthenticateFrom(ctx, "alice@example.com", "password123", "203.0.113.5", device); err != nil {
		t.Fatalf("recognised device during account lock: %v", err)
	}
	// The correct password lifted the lock for everyone.
	if _, err := s.Authenticate(ctx, "alice@example.com", "password123", "203.0.113.6"); err != nil {
		t.Errorf("account still locked after a correct sign-in: %v", err)
	}

	// A device recognised for alice is no help guessing at bob.
	lockAccount(t, s, "bob@example.com")
	if _, err := s.AuthenticateFrom(ctx, "bob@example.com", "password123", "203.0.113.5", device); !errors.Is(err, ErrAccountLocked) {
		t.Errorf("alice's device bypassed bob's lock: %v", err)
	}
	_ = bob
}

// Guessing from a recognised device is capped at that device's own budget.
func TestRecognisedDeviceHasItsOwnBudget(t *testing.T) {
	ctx := context.Background()
	s := newTestService(t)
	alice, _ := s.CreateUser(ctx, "alice@example.com", "password123", "", false)
	device, _, _ := s.TrustDevice(ctx, alice.ID, "")
	for i := 0; i < maxFailures; i++ {
		if _, err := s.AuthenticateFrom(ctx, "alice@example.com", "nope-nope", "203.0.113.5", device); !errors.Is(err, ErrBadCredentials) {
			t.Fatalf("guess %d: %v", i, err)
		}
	}
	_, err := s.AuthenticateFrom(ctx, "alice@example.com", "password123", "203.0.113.5", device)
	if !errors.Is(err, ErrRateLimited) || errors.Is(err, ErrAccountLocked) {
		t.Fatalf("device past its budget: %v, want a device (not account) lock", err)
	}
	if _, err := s.Authenticate(ctx, "alice@example.com", "password123", "203.0.113.9"); err != nil {
		t.Errorf("device guesses locked the account for everyone: %v", err)
	}
}

func TestTrustDeviceExtendsKnownToken(t *testing.T) {
	ctx := context.Background()
	s := newTestService(t)
	alice, _ := s.CreateUser(ctx, "alice@example.com", "password123", "", false)
	bob, _ := s.CreateUser(ctx, "bob@example.com", "password123", "", false)
	first, _, _ := s.TrustDevice(ctx, alice.ID, "")
	if again, _, _ := s.TrustDevice(ctx, alice.ID, first); again != first {
		t.Error("a recognised device got a new token")
	}
	if other, _, _ := s.TrustDevice(ctx, bob.ID, first); other == first {
		t.Error("alice's device token was adopted for bob")
	}
}

// A completed reset proves the mailbox, which is the way back in on a device
// that was never recognised.
func TestResetLiftsAccountLock(t *testing.T) {
	ctx := context.Background()
	s := newTestService(t)
	if _, err := s.CreateUser(ctx, "alice@example.com", "password123", "", false); err != nil {
		t.Fatal(err)
	}
	lockAccount(t, s, "alice@example.com")
	_, token, err := s.RequestPasswordReset(ctx, "alice@example.com")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.ResetPassword(ctx, token, "new-password-1"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Authenticate(ctx, "alice@example.com", "new-password-1", "198.51.100.250"); err != nil {
		t.Errorf("still locked after reset: %v", err)
	}
}

func backdateResetBudget(t *testing.T, s *Service, d time.Duration) {
	t.Helper()
	if _, err := s.db.ExecContext(context.Background(),
		`UPDATE request_budgets SET last_at = last_at - ? WHERE key LIKE 'reset-user:%'`, d.Milliseconds()); err != nil {
		t.Fatal(err)
	}
}

func TestResetEmailsEscalateAndCap(t *testing.T) {
	ctx := context.Background()
	s := newTestService(t)
	if _, err := s.CreateUser(ctx, "alice@example.com", "password123", "", false); err != nil {
		t.Fatal(err)
	}
	request := func() error { _, _, err := s.RequestPasswordReset(ctx, "alice@example.com"); return err }

	// Each step: how far to move the clock, and whether a request then passes.
	steps := []struct {
		wait time.Duration
		ok   bool
	}{
		{0, true},                // 1st
		{0, false},               // too soon
		{2 * time.Minute, true},  // 2nd after 1m gap
		{2 * time.Minute, false}, // now needs 5m
		{4 * time.Minute, true},  // 3rd
		{10 * time.Minute, false},
		{6 * time.Minute, true}, // 4th after 15m
		{61 * time.Minute, true},
		{61 * time.Minute, false}, // 5 a day
	}
	for i, st := range steps {
		backdateResetBudget(t, s, st.wait)
		err := request()
		if st.ok && err != nil {
			t.Fatalf("step %d: %v, want sent", i, err)
		}
		if !st.ok && !errors.Is(err, ErrResetThrottled) {
			t.Fatalf("step %d: %v, want ErrResetThrottled", i, err)
		}
	}
	if _, err := s.db.ExecContext(ctx, `UPDATE request_budgets SET window_start = window_start - ?`,
		(25 * time.Hour).Milliseconds()); err != nil {
		t.Fatal(err)
	}
	if err := request(); err != nil {
		t.Errorf("new day: %v", err)
	}
}

// Someone requesting resets for an address must not void the link its owner
// is about to click. Live links accumulate up to a cap, and using one voids
// the rest.
func TestLaterResetRequestKeepsEarlierLink(t *testing.T) {
	ctx := context.Background()
	s := newTestService(t)
	if _, err := s.CreateUser(ctx, "alice@example.com", "password123", "", false); err != nil {
		t.Fatal(err)
	}
	var tokens []string
	for i := 0; i < liveResetLinks+1; i++ {
		backdateResetBudget(t, s, 2*time.Hour)
		// Age the existing links too, as real time would: the budget's gaps
		// guarantee distinct created_at values in production.
		if _, err := s.db.ExecContext(ctx, `UPDATE password_resets SET created_at = created_at - 1000`); err != nil {
			t.Fatal(err)
		}
		_, tok, err := s.RequestPasswordReset(ctx, "alice@example.com")
		if err != nil {
			t.Fatal(err)
		}
		tokens = append(tokens, tok)
	}
	// The oldest fell off the cap; the next is still good.
	if _, err := s.ResetPassword(ctx, tokens[0], "new-password-1"); !errors.Is(err, ErrResetInvalid) {
		t.Errorf("link beyond the live cap still works: %v", err)
	}
	if _, err := s.ResetPassword(ctx, tokens[1], "new-password-1"); err != nil {
		t.Fatalf("earlier link voided by a later request: %v", err)
	}
	if _, err := s.ResetPassword(ctx, tokens[len(tokens)-1], "new-password-2"); !errors.Is(err, ErrResetInvalid) {
		t.Errorf("other links survive a completed reset: %v", err)
	}
}

func TestResetRequestsPerAddressAreCapped(t *testing.T) {
	ctx := context.Background()
	s := newTestService(t)
	for i := 0; i < ResetIPHourlyLimit; i++ {
		if err := s.ReserveResetRequest(ctx, "203.0.113.7"); err != nil {
			t.Fatalf("request %d: %v", i, err)
		}
	}
	if err := s.ReserveResetRequest(ctx, "203.0.113.7"); !errors.Is(err, ErrResetIPThrottled) {
		t.Errorf("past the hourly cap: %v", err)
	}
	if err := s.ReserveResetRequest(ctx, "203.0.113.8"); err != nil {
		t.Errorf("another address throttled too: %v", err)
	}
}
