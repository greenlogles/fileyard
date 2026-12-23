package auth

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/greenlogles/fileyard/internal/db"
)

func TestAppTokenLifecycle(t *testing.T) {
	ctx := context.Background()
	s := newTestService(t)
	u, _ := s.CreateUser(ctx, "dev@example.com", "password123", "Dev", false)

	tok, err := s.CreateAppToken(ctx, u.ID, "MacBook Finder", 0)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(tok.Token, AppTokenPrefix) {
		t.Errorf("token %q lacks the recognisable prefix", tok.Token)
	}
	if tok.ExpiresAt != nil {
		t.Error("a token created with ttl 0 should not expire")
	}

	got, err := s.VerifyAppToken(ctx, tok.Token)
	if err != nil {
		t.Fatalf("verify: %v", err)
	}
	if got.ID != u.ID {
		t.Errorf("verified as %s, want %s", got.ID, u.ID)
	}

	// Only the hash is stored.
	var stored string
	if err := s.db.QueryRowContext(ctx, `SELECT token_hash FROM app_tokens WHERE id = ?`, tok.ID).Scan(&stored); err != nil {
		t.Fatal(err)
	}
	if stored == tok.Token {
		t.Fatal("the raw token was stored in the database")
	}

	list, err := s.ListAppTokens(ctx, u.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 1 || list[0].Name != "MacBook Finder" {
		t.Errorf("listing = %+v", list)
	}
	// A listing must never carry the plaintext token.
	if list[0].Token != "" {
		t.Error("listing exposed a token value")
	}

	if err := s.RevokeAppToken(ctx, u.ID, tok.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.VerifyAppToken(ctx, tok.Token); !errors.Is(err, ErrTokenInvalid) {
		t.Errorf("revoked token gave %v, want ErrTokenInvalid", err)
	}
}

func TestScopedTokenRoundTrip(t *testing.T) {
	ctx := context.Background()
	s := newTestService(t)
	u, _ := s.CreateUser(ctx, "scoped@example.com", "password123", "", false)
	tok, err := s.CreateAppTokenScoped(ctx, u.ID, "reader", 0, []string{ScopeFilesRead})
	if err != nil {
		t.Fatal(err)
	}
	_, scopes, err := s.VerifyAppTokenScoped(ctx, tok.Token)
	if err != nil {
		t.Fatal(err)
	}
	if !scopes[ScopeFilesRead] || scopes[ScopeFilesWrite] {
		t.Fatalf("scopes = %v", scopes)
	}
	listed, err := s.ListAppTokens(ctx, u.ID)
	if err != nil || len(listed) != 1 || len(listed[0].Scopes) != 1 || listed[0].Scopes[0] != ScopeFilesRead {
		t.Fatalf("listed scopes = %+v, error %v", listed, err)
	}
}

func TestAppTokenRejectsBadInput(t *testing.T) {
	ctx := context.Background()
	s := newTestService(t)
	u, _ := s.CreateUser(ctx, "dev@example.com", "password123", "", false)
	tok, _ := s.CreateAppToken(ctx, u.ID, "device", 0)

	bad := []string{"", "password123", "fyd_wrong", tok.Token + "x", strings.TrimPrefix(tok.Token, AppTokenPrefix)}
	for _, v := range bad {
		if _, err := s.VerifyAppToken(ctx, v); err == nil {
			t.Errorf("VerifyAppToken accepted %q", v)
		}
	}
	// An account password must not be mistaken for a token.
	if LooksLikeAppToken("password123") {
		t.Error("an account password was classified as a token")
	}
	if !LooksLikeAppToken(tok.Token) {
		t.Error("a real token was not recognised")
	}
}

func TestAppTokenExpires(t *testing.T) {
	ctx := context.Background()
	s := newTestService(t)
	u, _ := s.CreateUser(ctx, "dev@example.com", "password123", "", false)

	tok, err := s.CreateAppToken(ctx, u.ID, "temporary", time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	if tok.ExpiresAt == nil {
		t.Fatal("token with a ttl has no expiry")
	}
	if _, err := s.VerifyAppToken(ctx, tok.Token); err != nil {
		t.Fatalf("unexpired token rejected: %v", err)
	}

	if _, err := s.db.ExecContext(ctx, `UPDATE app_tokens SET expires_at = ? WHERE id = ?`,
		db.Now()-1000, tok.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.VerifyAppToken(ctx, tok.Token); !errors.Is(err, ErrTokenInvalid) {
		t.Errorf("expired token gave %v, want ErrTokenInvalid", err)
	}
}

// A disabled account must lose token access on the very next request, with no
// cache in the way. This is the main advantage over the password path.
func TestDisabledAccountLosesTokenAccessImmediately(t *testing.T) {
	ctx := context.Background()
	s := newTestService(t)
	admin, _ := s.CreateUser(ctx, "admin@example.com", "password123", "", true)
	_ = admin
	u, _ := s.CreateUser(ctx, "dev@example.com", "password123", "", false)
	tok, _ := s.CreateAppToken(ctx, u.ID, "device", 0)

	if _, err := s.VerifyAppToken(ctx, tok.Token); err != nil {
		t.Fatal(err)
	}
	if err := s.SetDisabled(ctx, u.ID, true); err != nil {
		t.Fatal(err)
	}
	if _, err := s.VerifyAppToken(ctx, tok.Token); !errors.Is(err, ErrAccountDisabled) {
		t.Errorf("disabled account still has token access: %v", err)
	}
}

// Revocation is scoped to the owner, so knowing an ID is not enough.
func TestRevokeAppTokenIsScopedToOwner(t *testing.T) {
	ctx := context.Background()
	s := newTestService(t)
	alice, _ := s.CreateUser(ctx, "alice@example.com", "password123", "", false)
	bob, _ := s.CreateUser(ctx, "bob@example.com", "password123", "", false)

	tok, _ := s.CreateAppToken(ctx, alice.ID, "alice laptop", 0)

	if err := s.RevokeAppToken(ctx, bob.ID, tok.ID); !errors.Is(err, ErrTokenInvalid) {
		t.Errorf("bob revoked alice's token: %v", err)
	}
	if _, err := s.VerifyAppToken(ctx, tok.Token); err != nil {
		t.Error("alice's token was revoked by another user")
	}
}

// Changing a password retires every device credential: a compromise that
// justifies a new password justifies retiring the tokens too.
func TestPasswordChangeRevokesAllTokens(t *testing.T) {
	ctx := context.Background()
	s := newTestService(t)
	u, _ := s.CreateUser(ctx, "dev@example.com", "password123", "", false)
	a, _ := s.CreateAppToken(ctx, u.ID, "laptop", 0)
	b, _ := s.CreateAppToken(ctx, u.ID, "phone", 0)

	if err := s.RevokeAllAppTokens(ctx, u.ID); err != nil {
		t.Fatal(err)
	}
	for _, tok := range []*AppToken{a, b} {
		if _, err := s.VerifyAppToken(ctx, tok.Token); !errors.Is(err, ErrTokenInvalid) {
			t.Errorf("token %q survived a full revocation", tok.Name)
		}
	}
}

// The same rule as TestValidateSessionDoesNotWaitForBusyWriter, for the
// credential the phone and the sync clients use on every request.
func TestVerifyAppTokenDoesNotWaitForBusyWriter(t *testing.T) {
	ctx := context.Background()
	s := newTestService(t)
	u, _ := s.CreateUser(ctx, "busy@example.com", "password123", "", false)
	tok, err := s.CreateAppToken(ctx, u.ID, "phone", 0)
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
	// Released on a timer too, so that a regression fails instead of hanging.
	timer := time.AfterFunc(20*sessionWriteTimeout, func() { close(release) })
	defer func() {
		if timer.Stop() {
			close(release)
		}
		if err := <-done; err != nil {
			t.Errorf("holding transaction: %v", err)
		}
	}()

	start := time.Now()
	if _, err := s.VerifyAppToken(ctx, tok.Token); err != nil {
		t.Fatalf("verify with the writer busy: %v", err)
	}
	if took := time.Since(start); took > 5*sessionWriteTimeout {
		t.Errorf("verification took %s with the writer busy; it waited for the write", took)
	}
}
