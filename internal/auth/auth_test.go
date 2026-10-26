package auth

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"

	"github.com/greenlogles/dormer/internal/dbtest"
)

func newTestService(t *testing.T) *Service {
	t.Helper()
	d := dbtest.Open(t)
	s := NewService(d)
	// Tests run the KDF many times; the production cost would make this suite
	// take minutes without changing what is being verified.
	s.params = Params{Memory: 8 * 1024, Iterations: 1, Parallelism: 1, SaltLength: 16, KeyLength: 32}
	return s
}

func TestHashAndVerifyPassword(t *testing.T) {
	p := Params{Memory: 8 * 1024, Iterations: 1, Parallelism: 1, SaltLength: 16, KeyLength: 32}

	hash, err := HashPassword("correct horse battery staple", p)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(hash, "$argon2id$v=19$") {
		t.Errorf("hash is not in PHC format: %q", hash)
	}

	ok, err := VerifyPassword("correct horse battery staple", hash)
	if err != nil || !ok {
		t.Errorf("correct password rejected: ok=%v err=%v", ok, err)
	}
	ok, err = VerifyPassword("wrong password", hash)
	if err != nil {
		t.Fatal(err)
	}
	if ok {
		t.Error("wrong password accepted")
	}

	// The salt must differ per hash, or identical passwords produce identical
	// hashes and a dump becomes a rainbow-table lookup.
	hash2, _ := HashPassword("correct horse battery staple", p)
	if hash == hash2 {
		t.Error("two hashes of the same password are identical; salt is not random")
	}
}

func TestVerifyRejectsMalformedHash(t *testing.T) {
	bad := []string{
		"", "not-a-hash", "$argon2id$", "$bcrypt$v=19$m=1,t=1,p=1$c2FsdA$aGFzaA",
		"$argon2id$v=99$m=1,t=1,p=1$c2FsdA$aGFzaA",
		"$argon2id$v=19$m=1,t=1,p=1$!!!$aGFzaA",
	}
	for _, h := range bad {
		if _, err := VerifyPassword("x", h); err == nil {
			t.Errorf("VerifyPassword accepted malformed hash %q", h)
		}
	}
}

func TestNeedsRehash(t *testing.T) {
	weak := Params{Memory: 1024, Iterations: 1, Parallelism: 1, SaltLength: 16, KeyLength: 32}
	strong := Params{Memory: 19 * 1024, Iterations: 2, Parallelism: 1, SaltLength: 16, KeyLength: 32}

	weakHash, _ := HashPassword("pw", weak)
	if !NeedsRehash(weakHash, strong) {
		t.Error("a hash made with weaker parameters should need a rehash")
	}
	strongHash, _ := HashPassword("pw", strong)
	if NeedsRehash(strongHash, strong) {
		t.Error("a current-parameter hash should not need a rehash")
	}
	if !NeedsRehash("garbage", strong) {
		t.Error("an unparseable hash should be replaced")
	}
}

func TestTokenHashingAndComparison(t *testing.T) {
	tok, err := NewToken()
	if err != nil {
		t.Fatal(err)
	}
	h := HashToken(tok)
	if h == tok {
		t.Fatal("HashToken returned the token unchanged")
	}
	if !TokenMatches(tok, h) {
		t.Error("a token failed to match its own hash")
	}
	if TokenMatches(tok+"x", h) {
		t.Error("a different token matched the hash")
	}

	// Two tokens must never collide.
	seen := map[string]bool{}
	for i := 0; i < 1000; i++ {
		tk, _ := NewToken()
		if seen[tk] {
			t.Fatal("NewToken produced a duplicate")
		}
		seen[tk] = true
	}
}

func TestCreateUserAndAuthenticate(t *testing.T) {
	ctx := context.Background()
	s := newTestService(t)

	u, err := s.CreateUser(ctx, "alice@example.com", "hunter2hunter2", "Alice", false)
	if err != nil {
		t.Fatal(err)
	}

	got, err := s.Authenticate(ctx, "alice@example.com", "hunter2hunter2", "1.2.3.4")
	if err != nil {
		t.Fatalf("authenticate: %v", err)
	}
	if got.ID != u.ID {
		t.Errorf("authenticated as %s, want %s", got.ID, u.ID)
	}

	// Email lookup is case-insensitive; the stored spelling is preserved.
	if _, err := s.Authenticate(ctx, "ALICE@EXAMPLE.COM", "hunter2hunter2", "1.2.3.4"); err != nil {
		t.Errorf("case-insensitive login failed: %v", err)
	}

	if _, err := s.Authenticate(ctx, "alice@example.com", "wrong", "1.2.3.4"); !errors.Is(err, ErrBadCredentials) {
		t.Errorf("wrong password gave %v, want ErrBadCredentials", err)
	}

	// An unknown account must be indistinguishable from a wrong password.
	if _, err := s.Authenticate(ctx, "nobody@example.com", "whatever", "1.2.3.4"); !errors.Is(err, ErrBadCredentials) {
		t.Errorf("unknown email gave %v, want ErrBadCredentials", err)
	}
}

func TestDuplicateEmailIsRejectedCaseInsensitively(t *testing.T) {
	ctx := context.Background()
	s := newTestService(t)

	if _, err := s.CreateUser(ctx, "bob@example.com", "password123", "", false); err != nil {
		t.Fatal(err)
	}
	if _, err := s.CreateUser(ctx, "BOB@example.com", "password123", "", false); !errors.Is(err, ErrEmailTaken) {
		t.Errorf("duplicate email differing in case gave %v, want ErrEmailTaken", err)
	}
}

func TestWeakPasswordAndBadEmailRejected(t *testing.T) {
	ctx := context.Background()
	s := newTestService(t)

	if _, err := s.CreateUser(ctx, "a@example.com", "short", "", false); !errors.Is(err, ErrWeakPassword) {
		t.Errorf("short password gave %v, want ErrWeakPassword", err)
	}
	for _, email := range []string{"", "not-an-email", "Name <a@b.com>", "a@", "@b.com"} {
		if _, err := s.CreateUser(ctx, email, "password123", "", false); !errors.Is(err, ErrInvalidEmail) {
			t.Errorf("email %q gave %v, want ErrInvalidEmail", email, err)
		}
	}
}

func TestDisabledAccountCannotLogInAndSessionsDie(t *testing.T) {
	ctx := context.Background()
	s := newTestService(t)

	u, _ := s.CreateUser(ctx, "carol@example.com", "password123", "", false)
	token, _, err := s.CreateSession(ctx, u.ID, "test-agent", "1.2.3.4")
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.ValidateSession(ctx, token); err != nil {
		t.Fatalf("fresh session invalid: %v", err)
	}

	if err := s.SetDisabled(ctx, u.ID, true); err != nil {
		t.Fatal(err)
	}

	// Disabling must take effect immediately, not at session expiry.
	if _, _, err := s.ValidateSession(ctx, token); err == nil {
		t.Error("session still valid after the account was disabled")
	}
	if _, err := s.Authenticate(ctx, "carol@example.com", "password123", "1.2.3.4"); !errors.Is(err, ErrAccountDisabled) {
		t.Errorf("disabled login gave %v, want ErrAccountDisabled", err)
	}
}

func TestSessionLifecycle(t *testing.T) {
	ctx := context.Background()
	s := newTestService(t)
	u, _ := s.CreateUser(ctx, "dave@example.com", "password123", "", false)

	token, sess, err := s.CreateSession(ctx, u.ID, "agent", "10.0.0.1")
	if err != nil {
		t.Fatal(err)
	}
	if sess.CSRFToken == "" {
		t.Error("session has no CSRF token")
	}
	if sess.ID == token {
		t.Error("session id equals the cookie value; only the hash may be stored")
	}

	gotUser, gotSess, err := s.ValidateSession(ctx, token)
	if err != nil {
		t.Fatal(err)
	}
	if gotUser.ID != u.ID || gotSess.CSRFToken != sess.CSRFToken {
		t.Error("ValidateSession returned the wrong user or CSRF token")
	}

	if err := s.DeleteSession(ctx, token); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.ValidateSession(ctx, token); !errors.Is(err, ErrSessionInvalid) {
		t.Errorf("deleted session gave %v, want ErrSessionInvalid", err)
	}
	if _, _, err := s.ValidateSession(ctx, "never-issued"); !errors.Is(err, ErrSessionInvalid) {
		t.Errorf("bogus token gave %v, want ErrSessionInvalid", err)
	}
}

func TestLoginThrottling(t *testing.T) {
	ctx := context.Background()
	s := newTestService(t)
	s.CreateUser(ctx, "eve@example.com", "password123", "", false)

	for i := 0; i < maxFailures; i++ {
		s.Authenticate(ctx, "eve@example.com", "wrong", "9.9.9.9")
	}

	// Even the correct password must be refused once locked out, or the
	// throttle accomplishes nothing against an online guessing attack.
	if _, err := s.Authenticate(ctx, "eve@example.com", "password123", "9.9.9.9"); !errors.Is(err, ErrRateLimited) {
		t.Errorf("after %d failures, login gave %v, want ErrRateLimited", maxFailures, err)
	}
}

func TestLoginAttemptBudgetIsAtomic(t *testing.T) {
	ctx := context.Background()
	s := newTestService(t)
	var (
		wg       sync.WaitGroup
		mu       sync.Mutex
		admitted int
		limited  int
	)
	for range maxFailures * 3 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			err := s.reserveLoginAttempt(ctx, "parallel-login")
			mu.Lock()
			defer mu.Unlock()
			switch {
			case err == nil:
				admitted++
			case errors.Is(err, ErrRateLimited):
				limited++
			default:
				t.Errorf("reserveLoginAttempt: %v", err)
			}
		}()
	}
	wg.Wait()
	if admitted != maxFailures || limited != maxFailures*2 {
		t.Fatalf("parallel budget admitted %d and limited %d, want %d and %d",
			admitted, limited, maxFailures, maxFailures*2)
	}
}

func TestLastAdminIsProtected(t *testing.T) {
	ctx := context.Background()
	s := newTestService(t)

	admin, _ := s.CreateUser(ctx, "admin@example.com", "password123", "", true)
	s.CreateUser(ctx, "user@example.com", "password123", "", false)

	// Every route to zero admins must be blocked: an install with no admin
	// cannot be recovered from the UI.
	if err := s.SetAdmin(ctx, admin.ID, false); !errors.Is(err, ErrLastAdmin) {
		t.Errorf("demoting the last admin gave %v, want ErrLastAdmin", err)
	}
	if err := s.SetDisabled(ctx, admin.ID, true); !errors.Is(err, ErrLastAdmin) {
		t.Errorf("disabling the last admin gave %v, want ErrLastAdmin", err)
	}
	if err := s.DeleteUser(ctx, admin.ID); !errors.Is(err, ErrLastAdmin) {
		t.Errorf("deleting the last admin gave %v, want ErrLastAdmin", err)
	}

	// With a second admin present, the first may be removed.
	second, _ := s.CreateUser(ctx, "admin2@example.com", "password123", "", true)
	if err := s.DeleteUser(ctx, admin.ID); err != nil {
		t.Errorf("deleting an admin with another present failed: %v", err)
	}
	if err := s.SetAdmin(ctx, second.ID, false); !errors.Is(err, ErrLastAdmin) {
		t.Errorf("the remaining admin should now be protected, got %v", err)
	}
}

func TestInviteFlow(t *testing.T) {
	ctx := context.Background()
	s := newTestService(t)
	admin, _ := s.CreateUser(ctx, "admin@example.com", "password123", "", true)

	inv, err := s.CreateInvite(ctx, admin.ID, "newuser@example.com", false)
	if err != nil {
		t.Fatal(err)
	}
	if inv.Token == "" {
		t.Fatal("invite has no token")
	}

	// Looking up must not consume the invite: the signup page reads it first.
	if _, err := s.LookupInvite(ctx, inv.Token); err != nil {
		t.Fatalf("lookup: %v", err)
	}
	if _, err := s.LookupInvite(ctx, inv.Token); err != nil {
		t.Fatalf("second lookup consumed the invite: %v", err)
	}

	u, err := s.AcceptInvite(ctx, inv.Token, "newuser@example.com", "password123", "New User")
	if err != nil {
		t.Fatal(err)
	}
	if u.IsAdmin {
		t.Error("a non-admin invite produced an admin")
	}

	// Single use.
	if _, err := s.AcceptInvite(ctx, inv.Token, "other@example.com", "password123", ""); !errors.Is(err, ErrInviteInvalid) {
		t.Errorf("reusing an invite gave %v, want ErrInviteInvalid", err)
	}
	if _, err := s.LookupInvite(ctx, "bogus-token"); !errors.Is(err, ErrInviteInvalid) {
		t.Errorf("unknown token gave %v, want ErrInviteInvalid", err)
	}
}

// An invite that names an address must produce an account at that address. A
// bearer who could substitute their own email could claim any identity the
// admin intended for someone else.
func TestInviteEmailIsBinding(t *testing.T) {
	ctx := context.Background()
	s := newTestService(t)
	admin, _ := s.CreateUser(ctx, "admin@example.com", "password123", "", true)

	inv, _ := s.CreateInvite(ctx, admin.ID, "intended@example.com", true)
	u, err := s.AcceptInvite(ctx, inv.Token, "attacker@example.com", "password123", "")
	if err != nil {
		t.Fatal(err)
	}
	if u.Email != "intended@example.com" {
		t.Errorf("account created as %q, want the invited address", u.Email)
	}
}

// Two people opening the same invite link must not both get an account.
func TestInviteIsSingleUseUnderRace(t *testing.T) {
	ctx := context.Background()
	s := newTestService(t)
	admin, _ := s.CreateUser(ctx, "admin@example.com", "password123", "", true)
	inv, _ := s.CreateInvite(ctx, admin.ID, "", false)

	const racers = 8
	var (
		wg        sync.WaitGroup
		mu        sync.Mutex
		successes int
	)
	for i := 0; i < racers; i++ {
		wg.Add(1)
		go func(n int) {
			defer wg.Done()
			email := string(rune('a'+n)) + "@example.com"
			if _, err := s.AcceptInvite(ctx, inv.Token, email, "password123", ""); err == nil {
				mu.Lock()
				successes++
				mu.Unlock()
			}
		}(i)
	}
	wg.Wait()

	if successes != 1 {
		t.Errorf("%d racers accepted one invite, want exactly 1", successes)
	}
}

func TestPurgeExpired(t *testing.T) {
	ctx := context.Background()
	s := newTestService(t)
	u, _ := s.CreateUser(ctx, "frank@example.com", "password123", "", false)
	token, _, _ := s.CreateSession(ctx, u.ID, "agent", "1.1.1.1")

	// Force the session into the past.
	if _, err := s.db.ExecContext(ctx, `UPDATE sessions SET expires_at = 1 WHERE user_id = ?`, u.ID); err != nil {
		t.Fatal(err)
	}
	if err := s.PurgeExpired(ctx); err != nil {
		t.Fatal(err)
	}
	var n int
	s.db.QueryRowContext(ctx, `SELECT count(*) FROM sessions WHERE user_id = ?`, u.ID).Scan(&n)
	if n != 0 {
		t.Errorf("%d expired sessions survived the purge", n)
	}
	if _, _, err := s.ValidateSession(ctx, token); !errors.Is(err, ErrSessionInvalid) {
		t.Errorf("purged session gave %v, want ErrSessionInvalid", err)
	}
}
