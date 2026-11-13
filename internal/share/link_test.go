package share

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/greenlogles/fileyard/internal/db"
	"github.com/greenlogles/fileyard/internal/dbtest"
	"github.com/greenlogles/fileyard/internal/space"
)

func newTestService(t *testing.T) *Service {
	s, _ := newTestServiceDB(t)
	return s
}

func newTestServiceDB(t *testing.T) (*Service, *db.DB) {
	t.Helper()
	ctx := context.Background()
	d := dbtest.Open(t)

	// Minimal rows to satisfy the foreign keys.
	if _, err := d.ExecContext(ctx, `
		INSERT INTO users (id, email, email_lower, password_hash, created_at, updated_at)
		VALUES ('u1', 'a@b.com', 'a@b.com', 'x', 0, 0)`); err != nil {
		t.Fatal(err)
	}
	if _, err := d.ExecContext(ctx, `
		INSERT INTO spaces (id, slug, name, owner_id, created_at, updated_at)
		VALUES ('sp1', 'sp1', 'Space', 'u1', 0, 0)`); err != nil {
		t.Fatal(err)
	}
	// A link is valid only while its creator manages the target, so the
	// creator has to be what space creation makes the owner: a manager.
	if _, err := d.ExecContext(ctx, `
		INSERT INTO space_members (space_id, user_id, role, created_at)
		VALUES ('sp1', 'u1', 'manager', 0)`); err != nil {
		t.Fatal(err)
	}
	return NewService(d, space.NewService(d, t.TempDir())), d
}

// A link lends its creator's authority to anyone holding the URL, so it must
// stop working when that authority ends -- not only when the account is
// deleted.
func TestLinkLapsesWithCreatorAccess(t *testing.T) {
	cases := []struct {
		name   string
		revoke string
	}{
		{"removed from space", `DELETE FROM space_members WHERE user_id = 'u2'`},
		{"demoted to editor", `UPDATE space_members SET role = 'editor' WHERE user_id = 'u2'`},
		{"account disabled", `UPDATE users SET disabled = 1 WHERE id = 'u2'`},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			ctx := context.Background()
			s, d := newTestServiceDB(t)
			if _, err := d.ExecContext(ctx, `
				INSERT INTO users (id, email, email_lower, password_hash, created_at, updated_at)
				VALUES ('u2', 'm@b.com', 'm@b.com', 'x', 0, 0)`); err != nil {
				t.Fatal(err)
			}
			if _, err := d.ExecContext(ctx, `
				INSERT INTO space_members (space_id, user_id, role, created_at)
				VALUES ('sp1', 'u2', 'manager', 0)`); err != nil {
				t.Fatal(err)
			}
			l, err := s.Create(ctx, "sp1", "Photos", "u2", Options{})
			if err != nil {
				t.Fatal(err)
			}
			if _, err := s.Resolve(ctx, l.Token, ""); err != nil {
				t.Fatalf("fresh link: %v", err)
			}
			if _, err := d.ExecContext(ctx, c.revoke); err != nil {
				t.Fatal(err)
			}
			if _, err := s.Resolve(ctx, l.Token, ""); !errors.Is(err, ErrNotFound) {
				t.Fatalf("after creator %s: err = %v, want ErrNotFound", c.name, err)
			}
		})
	}
}

func TestCreateAndResolve(t *testing.T) {
	ctx := context.Background()
	s := newTestService(t)

	l, err := s.Create(ctx, "sp1", "Photos/img.jpg", "u1", Options{})
	if err != nil {
		t.Fatal(err)
	}
	if l.Token == "" {
		t.Fatal("no token issued")
	}
	if l.Mode != ModeRead {
		t.Errorf("default mode = %q, want read", l.Mode)
	}

	got, err := s.Resolve(ctx, l.Token, "")
	if err != nil {
		t.Fatal(err)
	}
	if got.Path != "Photos/img.jpg" {
		t.Errorf("resolved path = %q", got.Path)
	}
	// The token must never be echoed back on resolve.
	if got.Token != "" {
		t.Error("Resolve returned the token")
	}

	if _, err := s.Resolve(ctx, "not-a-real-token", ""); !errors.Is(err, ErrNotFound) {
		t.Errorf("unknown token = %v, want ErrNotFound", err)
	}
}

// The stored value must be a hash, so a database dump does not hand over every
// live share URL.
func TestTokenIsStoredHashed(t *testing.T) {
	ctx := context.Background()
	s := newTestService(t)

	l, err := s.Create(ctx, "sp1", "f.txt", "u1", Options{})
	if err != nil {
		t.Fatal(err)
	}
	var stored string
	if err := s.db.QueryRowContext(ctx, `SELECT token_hash FROM public_links WHERE id = ?`, l.ID).Scan(&stored); err != nil {
		t.Fatal(err)
	}
	if stored == l.Token {
		t.Fatal("the raw token was stored in the database")
	}
	if len(stored) != 64 {
		t.Errorf("stored hash is %d chars, want a 64-char sha256 hex", len(stored))
	}
}

func TestPasswordProtection(t *testing.T) {
	ctx := context.Background()
	s := newTestService(t)

	l, err := s.Create(ctx, "sp1", "secret.pdf", "u1", Options{Password: "letmein"})
	if err != nil {
		t.Fatal(err)
	}

	if _, err := s.Resolve(ctx, l.Token, ""); !errors.Is(err, ErrNeedPassword) {
		t.Errorf("no password gave %v, want ErrNeedPassword", err)
	}
	if _, err := s.Resolve(ctx, l.Token, "wrong"); !errors.Is(err, ErrBadPassword) {
		t.Errorf("wrong password gave %v, want ErrBadPassword", err)
	}
	if _, err := s.Resolve(ctx, l.Token, "letmein"); err != nil {
		t.Errorf("correct password rejected: %v", err)
	}
	if _, err := s.ResolveGranted(ctx, l.Token, "different-link"); !errors.Is(err, ErrNeedPassword) {
		t.Errorf("grant for another link gave %v, want ErrNeedPassword", err)
	}
	if got, err := s.ResolveGranted(ctx, l.Token, l.ID); err != nil {
		t.Errorf("matching grant rejected: %v", err)
	} else if got.ID != l.ID {
		t.Errorf("resolved grant for link %q, want %q", got.ID, l.ID)
	}
}

func TestSharePasswordAttemptBudgetIsAtomic(t *testing.T) {
	ctx := context.Background()
	s := newTestService(t)
	var (
		wg       sync.WaitGroup
		mu       sync.Mutex
		admitted int
		limited  int
	)
	for range maxSharePasswordAttempts * 3 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			err := s.reservePasswordAttempt(ctx, "parallel-share")
			mu.Lock()
			defer mu.Unlock()
			switch {
			case err == nil:
				admitted++
			case errors.Is(err, ErrRateLimited):
				limited++
			default:
				t.Errorf("reservePasswordAttempt: %v", err)
			}
		}()
	}
	wg.Wait()
	if admitted != maxSharePasswordAttempts || limited != maxSharePasswordAttempts*2 {
		t.Fatalf("parallel budget admitted %d and limited %d, want %d and %d",
			admitted, limited, maxSharePasswordAttempts, maxSharePasswordAttempts*2)
	}
}

func TestExpiry(t *testing.T) {
	ctx := context.Background()
	s := newTestService(t)

	past := time.Now().Add(-time.Hour)
	if _, err := s.Create(ctx, "sp1", "f.txt", "u1", Options{ExpiresAt: &past}); err == nil {
		t.Error("creating a link that already expired was allowed")
	}

	future := time.Now().Add(time.Hour)
	l, err := s.Create(ctx, "sp1", "f.txt", "u1", Options{ExpiresAt: &future})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Resolve(ctx, l.Token, ""); err != nil {
		t.Fatalf("unexpired link rejected: %v", err)
	}

	// Move it into the past.
	if _, err := s.db.ExecContext(ctx,
		`UPDATE public_links SET expires_at = ? WHERE id = ?`, db.Now()-1000, l.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Resolve(ctx, l.Token, ""); !errors.Is(err, ErrExpired) {
		t.Errorf("expired link gave %v, want ErrExpired", err)
	}
}

func TestRevocation(t *testing.T) {
	ctx := context.Background()
	s := newTestService(t)

	l, _ := s.Create(ctx, "sp1", "f.txt", "u1", Options{})
	if err := s.Revoke(ctx, l.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Resolve(ctx, l.Token, ""); !errors.Is(err, ErrRevoked) {
		t.Errorf("revoked link gave %v, want ErrRevoked", err)
	}
	// Revoking twice is not an error worth surfacing differently, but it must
	// not report success a second time.
	if err := s.Revoke(ctx, l.ID); !errors.Is(err, ErrNotFound) {
		t.Errorf("second revoke gave %v", err)
	}
}

func TestDownloadLimit(t *testing.T) {
	ctx := context.Background()
	s := newTestService(t)

	limit := 2
	l, err := s.Create(ctx, "sp1", "f.txt", "u1", Options{MaxDownloads: &limit})
	if err != nil {
		t.Fatal(err)
	}

	for i := 0; i < limit; i++ {
		if err := s.RecordDownload(ctx, l.ID); err != nil {
			t.Fatalf("download %d refused: %v", i+1, err)
		}
	}
	if err := s.RecordDownload(ctx, l.ID); !errors.Is(err, ErrExhausted) {
		t.Errorf("download past the limit gave %v, want ErrExhausted", err)
	}
	if _, err := s.Resolve(ctx, l.Token, ""); !errors.Is(err, ErrExhausted) {
		t.Errorf("resolving an exhausted link gave %v, want ErrExhausted", err)
	}
}

// A one-shot link must be usable exactly once even if ten people click at the
// same moment. The guard lives in the UPDATE, not in a read-then-write.
func TestDownloadLimitUnderConcurrency(t *testing.T) {
	ctx := context.Background()
	s := newTestService(t)

	limit := 1
	l, err := s.Create(ctx, "sp1", "f.txt", "u1", Options{MaxDownloads: &limit})
	if err != nil {
		t.Fatal(err)
	}

	var (
		wg        sync.WaitGroup
		mu        sync.Mutex
		succeeded int
	)
	for i := 0; i < 10; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := s.RecordDownload(ctx, l.ID); err == nil {
				mu.Lock()
				succeeded++
				mu.Unlock()
			}
		}()
	}
	wg.Wait()

	if succeeded != 1 {
		t.Errorf("%d concurrent downloads succeeded on a one-shot link, want 1", succeeded)
	}
}

func TestDropModeIsDistinct(t *testing.T) {
	ctx := context.Background()
	s := newTestService(t)

	l, err := s.Create(ctx, "sp1", "Inbox", "u1", Options{Mode: ModeDrop})
	if err != nil {
		t.Fatal(err)
	}
	got, err := s.Resolve(ctx, l.Token, "")
	if err != nil {
		t.Fatal(err)
	}
	if got.Mode != ModeDrop {
		t.Errorf("mode = %q, want drop", got.Mode)
	}

	if _, err := s.Create(ctx, "sp1", "x", "u1", Options{Mode: Mode("wat")}); err == nil {
		t.Error("an unknown mode was accepted")
	}
}

func TestCreateRejectsTraversal(t *testing.T) {
	ctx := context.Background()
	s := newTestService(t)

	if _, err := s.Create(ctx, "sp1", "../../etc/passwd", "u1", Options{}); err == nil {
		t.Error("a traversing path was accepted for a share link")
	}
}

func TestListForSpaceAndUser(t *testing.T) {
	ctx := context.Background()
	s := newTestService(t)

	if _, err := s.Create(ctx, "sp1", "a.txt", "u1", Options{}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Create(ctx, "sp1", "b.txt", "u1", Options{}); err != nil {
		t.Fatal(err)
	}

	bySpace, err := s.ListForSpace(ctx, "sp1")
	if err != nil {
		t.Fatal(err)
	}
	if len(bySpace) != 2 {
		t.Errorf("ListForSpace returned %d links, want 2", len(bySpace))
	}
	// Listing must never leak tokens.
	for _, l := range bySpace {
		if l.Token != "" {
			t.Error("a listing exposed a share token")
		}
	}

	byUser, err := s.ListForUser(ctx, "u1")
	if err != nil {
		t.Fatal(err)
	}
	if len(byUser) != 2 {
		t.Errorf("ListForUser returned %d links, want 2", len(byUser))
	}
}
