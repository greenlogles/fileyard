package auth

import (
	"context"
	"database/sql"
	"errors"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/greenlogles/fileyard/internal/db"
	"github.com/greenlogles/fileyard/internal/dbtest"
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
	// The address path reads its strike count before the conditional upsert, so
	// it needs the same guarantee the flat account path has.
	for _, key := range []string{"parallel-login", ipKeyPrefix + "203.0.113.9"} {
		t.Run(key, func(t *testing.T) {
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
					err := s.reserveLoginAttempt(ctx, key)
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
			if got := strikesOf(t, s, key); key[:3] == ipKeyPrefix && got != 1 {
				t.Errorf("one lock under contention recorded %d strikes, want exactly 1", got)
			}
		})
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

// ---------------------------------------------------------------- address lockout

func strikesOf(t *testing.T, s *Service, key string) int {
	t.Helper()
	var n int
	err := s.db.QueryRowContext(context.Background(), `SELECT strikes FROM login_attempts WHERE key = ?`, key).Scan(&n)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		t.Fatal(err)
	}
	return n
}

// exhaust spends a key's whole budget and reports how long the resulting lock
// lasts.
func exhaust(t *testing.T, s *Service, key string) time.Duration {
	t.Helper()
	ctx := context.Background()
	for range maxFailures {
		if err := s.reserveLoginAttempt(ctx, key); err != nil {
			t.Fatalf("attempt within the budget refused: %v", err)
		}
	}
	if err := s.reserveLoginAttempt(ctx, key); !errors.Is(err, ErrRateLimited) {
		t.Fatalf("attempt past the budget gave %v, want ErrRateLimited", err)
	}
	var until int64
	if err := s.db.QueryRowContext(ctx, `SELECT locked_until FROM login_attempts WHERE key = ?`, key).Scan(&until); err != nil {
		t.Fatal(err)
	}
	return time.Until(db.ToTime(until))
}

// age moves a key's history into the past, which is how these tests let a lock
// run out without sleeping through it.
func age(t *testing.T, s *Service, key string, lockedFor, lastFailedAgo time.Duration) {
	t.Helper()
	now := db.Now()
	if _, err := s.db.ExecContext(context.Background(),
		`UPDATE login_attempts SET locked_until = ?, last_failed = ? WHERE key = ?`,
		now-lockedFor.Milliseconds(), now-lastFailedAgo.Milliseconds(), key); err != nil {
		t.Fatal(err)
	}
}

func TestAddressLockoutDoublesUpToACap(t *testing.T) {
	s := newTestService(t)
	key := ipKeyPrefix + "198.51.100.7"

	want := []time.Duration{
		15 * time.Minute, 30 * time.Minute, time.Hour, 2 * time.Hour, 4 * time.Hour,
		8 * time.Hour, 16 * time.Hour, 24 * time.Hour, 24 * time.Hour,
	}
	for i, w := range want {
		got := exhaust(t, s, key)
		if got < w-10*time.Second || got > w+10*time.Second {
			t.Fatalf("lock %d lasts %v, want about %v", i+1, got, w)
		}
		if strikes := strikesOf(t, s, key); strikes != i+1 {
			t.Fatalf("after lock %d strikes = %d", i+1, strikes)
		}
		age(t, s, key, time.Second, w) // the lock has just run out
	}
}

func TestAccountLockoutStaysFlat(t *testing.T) {
	s := newTestService(t)
	key := "user:eve@example.com"

	// Escalating here would let anyone keep the owner out for a day by failing
	// to sign in as them.
	for i := range 3 {
		if got := exhaust(t, s, key); got > lockoutTime+10*time.Second {
			t.Fatalf("account lock %d lasts %v, want a flat %v", i+1, got, lockoutTime)
		}
		age(t, s, key, time.Second, lockoutTime)
	}
	if got := strikesOf(t, s, key); got != 0 {
		t.Errorf("account key accumulated %d strikes", got)
	}
}

func TestStrikesSurviveAnExpiredLockButNotALongSilence(t *testing.T) {
	ctx := context.Background()
	s := newTestService(t)
	key := ipKeyPrefix + "198.51.100.8"

	exhaust(t, s, key)
	age(t, s, key, time.Second, lockoutTime)

	// The lock is over, so a guess is allowed, but the address is not forgiven.
	if err := s.reserveLoginAttempt(ctx, key); err != nil {
		t.Fatalf("attempt after the lock expired refused: %v", err)
	}
	if got := strikesOf(t, s, key); got != 1 {
		t.Fatalf("strikes after the lock expired = %d, want 1 kept", got)
	}

	age(t, s, key, strikeDecay+time.Hour, strikeDecay+time.Hour)
	if got := exhaust(t, s, key); got > lockoutTime+10*time.Second {
		t.Errorf("after a long silence the lock lasts %v, want the first-offence %v", got, lockoutTime)
	}
}

func TestSuccessfulLoginDoesNotWipeStrikes(t *testing.T) {
	ctx := context.Background()
	s := newTestService(t)
	if _, err := s.CreateUser(ctx, "eve@example.com", "password123", "", false); err != nil {
		t.Fatal(err)
	}
	key := ipKeyPrefix + "198.51.100.9"

	exhaust(t, s, key)
	age(t, s, key, time.Second, lockoutTime)

	if _, err := s.Authenticate(ctx, "eve@example.com", "password123", "198.51.100.9"); err != nil {
		t.Fatalf("correct password refused once the lock expired: %v", err)
	}
	if got := strikesOf(t, s, key); got != 1 {
		t.Errorf("strikes after a successful sign-in = %d, want 1: a valid account must not reset an attacker", got)
	}
}

func TestTenthAttemptSucceedingCostsNoStrike(t *testing.T) {
	ctx := context.Background()
	s := newTestService(t)
	if _, err := s.CreateUser(ctx, "eve@example.com", "password123", "", false); err != nil {
		t.Fatal(err)
	}

	for range maxFailures - 1 {
		s.Authenticate(ctx, "eve@example.com", "wrong", "198.51.100.10")
	}
	if _, err := s.Authenticate(ctx, "eve@example.com", "password123", "198.51.100.10"); err != nil {
		t.Fatalf("correct password on the last allowed attempt refused: %v", err)
	}
	if got := strikesOf(t, s, ipKeyPrefix+"198.51.100.10"); got != 0 {
		t.Errorf("a person who got in on attempt %d carries %d strikes", maxFailures, got)
	}
}

func TestPurgeKeepsAnAddressThatIsStillLocked(t *testing.T) {
	ctx := context.Background()
	s := newTestService(t)
	locked := ipKeyPrefix + "198.51.100.11"
	done := ipKeyPrefix + "198.51.100.12"

	for range 7 {
		exhaust(t, s, locked)
		age(t, s, locked, time.Second, time.Hour)
	}
	exhaust(t, s, locked) // the 24h lock
	exhaust(t, s, done)

	// Two hours on, the long lock is far from over; the short one is.
	age(t, s, locked, -22*time.Hour, 2*time.Hour)
	age(t, s, done, strikeDecay+time.Hour, strikeDecay+2*time.Hour)
	if err := s.PurgeExpired(ctx); err != nil {
		t.Fatal(err)
	}
	if got := strikesOf(t, s, locked); got == 0 {
		t.Error("purge deleted an address that is still locked, which unblocks it")
	}
	if got := strikesOf(t, s, done); got != 0 {
		t.Error("purge kept an address that has been quiet past the decay window")
	}
}

func TestListAndUnblockIPs(t *testing.T) {
	ctx := context.Background()
	s := newTestService(t)
	exhaust(t, s, ipKeyPrefix+"198.51.100.13")
	exhaust(t, s, "user:eve@example.com") // accounts are not addresses

	ips, err := s.ListBlockedIPs(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(ips) != 1 || ips[0].IP != "198.51.100.13" || !ips[0].Blocked || ips[0].Strikes != 1 || ips[0].LockedUntil == nil {
		t.Fatalf("listing = %+v, want the one blocked address", ips)
	}

	if err := s.UnblockIP(ctx, "198.51.100.13"); err != nil {
		t.Fatal(err)
	}
	if err := s.reserveLoginAttempt(ctx, ipKeyPrefix+"198.51.100.13"); err != nil {
		t.Errorf("unblocked address still refused: %v", err)
	}
	if got := strikesOf(t, s, ipKeyPrefix+"198.51.100.13"); got != 0 {
		t.Errorf("unblock left %d strikes", got)
	}
	for _, bad := range []string{"198.51.100.13x", "", "not-an-ip"} {
		if err := s.UnblockIP(ctx, bad); !errors.Is(err, ErrNotFound) {
			t.Errorf("UnblockIP(%q) = %v, want ErrNotFound", bad, err)
		}
	}
}

// ---------------------------------------------------------------- allowlist

func TestLocalNetworksAreAllowlistedByDefault(t *testing.T) {
	ctx := context.Background()
	s := newTestService(t)
	for ip, want := range map[string]bool{
		"192.168.1.20": true, "10.1.2.3": true, "172.16.5.5": true, "172.31.255.1": true,
		"127.0.0.1": true, "::1": true, "fd12:3456::1": true, "::ffff:192.168.1.5": true,
		"172.32.0.1": false, "8.8.8.8": false, "2001:db8::1": false, "": false, "garbage": false,
	} {
		if got := s.loginExempt(ctx, ip); got != want {
			t.Errorf("loginExempt(%q) = %v, want %v", ip, got, want)
		}
	}
}

func TestAllowlistedAddressIsNeverLockedOut(t *testing.T) {
	ctx := context.Background()
	s := newTestService(t)
	if _, err := s.AddAllowlist(ctx, "203.0.113.0/24", "office"); err != nil {
		t.Fatal(err)
	}

	// A spray across accounts from an allowlisted address never trips the
	// address lock, and records nothing about it.
	for i := range maxFailures * 3 {
		_, err := s.Authenticate(ctx, "nobody"+strconv.Itoa(i)+"@example.com", "wrong", "203.0.113.5")
		if errors.Is(err, ErrRateLimited) {
			t.Fatalf("allowlisted address was rate limited on attempt %d", i+1)
		}
	}
	if ips, _ := s.ListBlockedIPs(ctx); len(ips) != 0 {
		t.Errorf("allowlisted address was recorded: %+v", ips)
	}

	// The same spray from an address that is not on the list is stopped.
	var limited bool
	for i := range maxFailures * 2 {
		_, err := s.Authenticate(ctx, "nobody"+strconv.Itoa(i)+"@example.com", "wrong", "203.0.114.5")
		limited = limited || errors.Is(err, ErrRateLimited)
	}
	if !limited {
		t.Error("an address outside the allowlist was never limited")
	}
}

func TestAllowlistDoesNotExemptTheAccount(t *testing.T) {
	ctx := context.Background()
	s := newTestService(t)
	if _, err := s.CreateUser(ctx, "eve@example.com", "password123", "", false); err != nil {
		t.Fatal(err)
	}

	// 192.168.0.0/16 is allowlisted out of the box, yet guessing one person's
	// password from it is still capped.
	for range maxFailures {
		s.Authenticate(ctx, "eve@example.com", "wrong", "192.168.1.9")
	}
	if _, err := s.Authenticate(ctx, "eve@example.com", "password123", "192.168.1.9"); !errors.Is(err, ErrRateLimited) {
		t.Errorf("account guessed from the LAN gave %v, want ErrRateLimited", err)
	}
}

func TestAllowlistEntriesAreNormalisedAndBounded(t *testing.T) {
	ctx := context.Background()
	s := newTestService(t)

	tests := []struct {
		in      string
		want    string
		invalid bool
	}{
		{in: "203.0.113.7", want: "203.0.113.7/32"},
		{in: " 203.0.113.0/24 ", want: "203.0.113.0/24"},
		{in: "203.0.113.9/24", want: "203.0.113.0/24"},
		{in: "2001:db8::1", want: "2001:db8::1/128"},
		{in: "::ffff:203.0.113.7", want: "203.0.113.7/32"},
		{in: "0.0.0.0/0", invalid: true},
		{in: "::/0", invalid: true},
		{in: "8.0.0.0/7", invalid: true},
		{in: "garbage", invalid: true},
		{in: "", invalid: true},
		{in: "10.0.0.0/33", invalid: true},
	}
	for _, tt := range tests {
		got, err := s.AddAllowlist(ctx, tt.in, "")
		if tt.invalid {
			if !errors.Is(err, ErrInvalidCIDR) {
				t.Errorf("AddAllowlist(%q) = %q, %v; want ErrInvalidCIDR", tt.in, got, err)
			}
			continue
		}
		if err != nil || got != tt.want {
			t.Errorf("AddAllowlist(%q) = %q, %v; want %q", tt.in, got, err, tt.want)
		}
	}

	// Adding twice is not an error and does not duplicate.
	s.AddAllowlist(ctx, "203.0.113.7", "again")
	list, _ := s.ListAllowlist(ctx)
	n := 0
	for _, e := range list {
		if e.CIDR == "203.0.113.7/32" {
			n++
			if e.Note != "again" || e.Builtin {
				t.Errorf("entry = %+v, want the updated note and not builtin", e)
			}
		}
	}
	if n != 1 {
		t.Errorf("%d copies of one entry", n)
	}
}

func TestAllowlistRemoval(t *testing.T) {
	ctx := context.Background()
	s := newTestService(t)
	s.AddAllowlist(ctx, "203.0.113.0/24", "")

	if err := s.RemoveAllowlist(ctx, "203.0.113.9/24"); err != nil { // any spelling
		t.Fatal(err)
	}
	if s.loginExempt(ctx, "203.0.113.5") {
		t.Error("a removed network still exempts")
	}
	if err := s.RemoveAllowlist(ctx, "203.0.113.0/24"); !errors.Is(err, ErrNotFound) {
		t.Errorf("removing twice gave %v, want ErrNotFound", err)
	}

	// The seeded ranges are rows like any other, so an admin who does not want
	// them can drop them.
	if err := s.RemoveAllowlist(ctx, "192.168.0.0/16"); err != nil {
		t.Fatal(err)
	}
	if s.loginExempt(ctx, "192.168.1.1") {
		t.Error("a removed built-in range still exempts")
	}
}

func TestConfiguredAllowlist(t *testing.T) {
	ctx := context.Background()
	s := newTestService(t)

	if err := s.ConfigureLoginAllowlist(" 203.0.113.0/24, 198.51.100.7 ,,203.0.113.9/24", true); err != nil {
		t.Fatal(err)
	}
	for ip, want := range map[string]bool{
		"203.0.113.50": true, "198.51.100.7": true, "198.51.100.8": false, "192.168.1.1": true,
	} {
		if got := s.loginExempt(ctx, ip); got != want {
			t.Errorf("loginExempt(%q) = %v, want %v", ip, got, want)
		}
	}

	list, err := s.ListAllowlist(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var fromConfig []string
	for _, e := range list {
		if e.Source != "" {
			fromConfig = append(fromConfig, e.CIDR)
		}
	}
	if strings.Join(fromConfig, ",") != "203.0.113.0/24,198.51.100.7/32" {
		t.Errorf("configured entries = %v, want the two, deduplicated and normalised", fromConfig)
	}
}

func TestConfiguredAllowlistRejectsBadInputAndKeepsTheOldList(t *testing.T) {
	ctx := context.Background()
	s := newTestService(t)
	if err := s.ConfigureLoginAllowlist("203.0.113.0/24", true); err != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{"203.0.113.0/24,bogus", "0.0.0.0/0", "10.0.0.0/33"} {
		if err := s.ConfigureLoginAllowlist(bad, true); !errors.Is(err, ErrInvalidCIDR) {
			t.Errorf("ConfigureLoginAllowlist(%q) = %v, want ErrInvalidCIDR so startup fails", bad, err)
		}
	}
	if !s.loginExempt(ctx, "203.0.113.5") {
		t.Error("a rejected configuration replaced the working one")
	}
}

func TestPrivateRangesCanBeSwitchedOff(t *testing.T) {
	ctx := context.Background()
	s := newTestService(t)
	if err := s.ConfigureLoginAllowlist("198.51.100.7", false); err != nil {
		t.Fatal(err)
	}
	if s.loginExempt(ctx, "192.168.1.1") || s.loginExempt(ctx, "127.0.0.1") {
		t.Error("a built-in private range still exempts with the switch off")
	}
	if !s.loginExempt(ctx, "198.51.100.7") {
		t.Error("an explicitly listed address lost its exemption with the private switch off")
	}

	// A range an admin added themselves is a deliberate choice, not a built-in.
	if _, err := s.AddAllowlist(ctx, "192.168.50.0/24", "lab"); err != nil {
		t.Fatal(err)
	}
	if !s.loginExempt(ctx, "192.168.50.4") {
		t.Error("an admin-added private range was switched off with the built-ins")
	}
	if s.loginExempt(ctx, "192.168.1.1") {
		t.Error("adding a narrower range revived the built-in one")
	}

	list, _ := s.ListAllowlist(ctx)
	var off int
	for _, e := range list {
		if e.OffBy != "" {
			off++
			if !e.Builtin {
				t.Errorf("%s is marked off but is not built in", e.CIDR)
			}
		}
	}
	if off != 6 {
		t.Errorf("%d built-in ranges reported as off, want all 6", off)
	}
}

func TestConfiguredEntryCannotBeRemovedFromTheDatabase(t *testing.T) {
	ctx := context.Background()
	s := newTestService(t)
	if err := s.ConfigureLoginAllowlist("203.0.113.0/24", true); err != nil {
		t.Fatal(err)
	}

	if err := s.RemoveAllowlist(ctx, "203.0.113.0/24"); !errors.Is(err, ErrAllowlistPinned) {
		t.Errorf("removing a configured network = %v, want ErrAllowlistPinned", err)
	}

	// If an admin also added it in the panel, only their copy goes; the
	// configured one keeps working.
	s.AddAllowlist(ctx, "203.0.113.0/24", "also here")
	if err := s.RemoveAllowlist(ctx, "203.0.113.0/24"); err != nil {
		t.Fatalf("removing the admin's copy: %v", err)
	}
	if !s.loginExempt(ctx, "203.0.113.5") {
		t.Error("removing the database copy dropped the configured exemption")
	}
}

func TestSessionRecordsLastAddress(t *testing.T) {
	ctx := context.Background()
	s := newTestService(t)
	u, _ := s.CreateUser(ctx, "erin@example.com", "password123", "", false)
	token, sess, err := s.CreateSession(ctx, u.ID, "agent", "10.0.0.1")
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.ValidateSessionFrom(ctx, token, "203.0.113.9"); err != nil {
		t.Fatal(err)
	}
	list, err := s.ListSessions(ctx, u.ID, sess.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 1 || list[0].IP != "10.0.0.1" || list[0].LastIP != "203.0.113.9" || !list[0].Current {
		t.Errorf("sessions = %+v; want login ip kept and last ip updated at once", list)
	}
	if _, _, err := s.ValidateSession(ctx, token); err != nil {
		t.Fatal(err)
	}
	list, _ = s.ListSessions(ctx, u.ID, "")
	if list[0].LastIP != "203.0.113.9" || list[0].Current {
		t.Errorf("a validation without an address must not blank it: %+v", list[0])
	}
}

// An open invite lets its bearer pick any address, so accepting one must not
// collect shares waiting on other invites for that address -- the bearer has
// not proved they own it. An addressed invite still collects them.
func TestPendingSharesFollowOnlyAnAddressedInvite(t *testing.T) {
	cases := []struct {
		name       string
		inviteTo   string
		wantShares int
	}{
		{"open invite claims nothing", "", 0},
		{"addressed invite collects", "carol@example.com", 1},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			ctx := context.Background()
			s := newTestService(t)
			admin, _ := s.CreateUser(ctx, "admin@example.com", "password123", "", true)
			if _, err := s.db.ExecContext(ctx, `
				INSERT INTO spaces (id, slug, name, owner_id, created_at, updated_at)
				VALUES ('sp1', 'sp1', 'Space', ?, 0, 0)`, admin.ID); err != nil {
				t.Fatal(err)
			}
			pending, err := s.CreateInvite(ctx, admin.ID, "carol@example.com", false)
			if err != nil {
				t.Fatal(err)
			}
			if err := s.AddInviteShare(ctx, pending.ID, "sp1", "Private", "viewer", admin.ID); err != nil {
				t.Fatal(err)
			}

			inv, err := s.CreateInvite(ctx, admin.ID, c.inviteTo, false)
			if err != nil {
				t.Fatal(err)
			}
			u, err := s.AcceptInvite(ctx, inv.Token, "carol@example.com", "password123", "")
			if err != nil {
				t.Fatal(err)
			}
			got, err := s.TakePendingShares(ctx, inv.ID, u.Email, false)
			if err != nil {
				t.Fatal(err)
			}
			if len(got) != c.wantShares {
				t.Errorf("took %d pending shares, want %d", len(got), c.wantShares)
			}
		})
	}
}

// A long write elsewhere -- a scan committing a batch, a backup -- holds
// SQLite's only writer. Validating a session must not queue behind it for
// the sake of a last-seen timestamp: it once stalled every request for
// minutes during a large first scan.
func TestValidateSessionDoesNotWaitForBusyWriter(t *testing.T) {
	ctx := context.Background()
	s := newTestService(t)
	u, _ := s.CreateUser(ctx, "busy@example.com", "password123", "", false)
	token, _, err := s.CreateSession(ctx, u.ID, "agent", "10.0.0.1")
	if err != nil {
		t.Fatal(err)
	}

	holding := make(chan struct{})
	release := make(chan struct{})
	done := make(chan error, 1)
	go func() {
		done <- s.db.Tx(ctx, func(tx *db.Tx) error {
			close(holding)
			<-release
			return nil
		})
	}()
	<-holding
	defer func() {
		close(release)
		if err := <-done; err != nil {
			t.Errorf("holding transaction: %v", err)
		}
	}()

	start := time.Now()
	// A changed address forces the bookkeeping write.
	if _, _, err := s.ValidateSessionFrom(ctx, token, "203.0.113.7"); err != nil {
		t.Fatalf("validate with the writer busy: %v", err)
	}
	if took := time.Since(start); took > 5*sessionWriteTimeout {
		t.Errorf("validation took %s with the writer busy; it waited for the write", took)
	}
}
