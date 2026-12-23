package receiver

import (
	"context"
	"crypto/rand"
	"errors"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/greenlogles/fileyard/internal/auth"
	"github.com/greenlogles/fileyard/internal/backup"
	"github.com/greenlogles/fileyard/internal/dbtest"
	"github.com/greenlogles/fileyard/internal/index"
	"github.com/greenlogles/fileyard/internal/secret"
	"github.com/greenlogles/fileyard/internal/space"
)

// One FileYard backing up to another, as two people would set it up.
func TestPairedServers(t *testing.T) {
	bin := os.Getenv("FILEYARD_TEST_RESTIC")
	if bin == "" {
		t.Skip("set FILEYARD_TEST_RESTIC to run restic integration tests")
	}
	ctx := context.Background()
	buddy := newRig(t, 3_000_000)
	address := strings.TrimSuffix(buddy.url, Prefix+"/"+buddy.slot.ID)
	code := buddy.s.Pairing(address, buddy.slot.ID, buddy.pass).Code()

	dir := t.TempDir()
	d := dbtest.Open(t)
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	u, err := auth.NewService(d).CreateUser(ctx, "a@example.com", "password123", "A", true)
	if err != nil {
		t.Fatal(err)
	}
	spaces := space.NewService(d, filepath.Join(dir, "spaces"))
	idx := index.NewScanner(d, spaces, log)
	box, err := secret.Load(dir, "")
	if err != nil {
		t.Fatal(err)
	}
	svc := backup.New(d, spaces, box, backup.Config{Restic: bin, CacheDir: filepath.Join(dir, "cache")}, log)
	sp, err := spaces.Create(ctx, "Family", u.ID, false)
	if err != nil {
		t.Fatal(err)
	}
	fill := func(name string, n int) {
		t.Helper()
		b := make([]byte, n)
		rand.Read(b)
		if err := os.WriteFile(filepath.Join(dir, "spaces", sp.Slug, name), b, 0o644); err != nil {
			t.Fatal(err)
		}
		if _, err := idx.ScanAll(ctx); err != nil {
			t.Fatal(err)
		}
	}
	fill("a.bin", 1_000_000)

	set := backup.Settings{Name: "Buddy", Enabled: true, EveryHours: 24, KeepDaily: 1, Purge: true}
	// Wrapped the way a chat program would.
	c, err := svc.Create(ctx, set, backup.Destination{Kind: backup.KindFileYard, Code: code[:20] + "\n " + code[20:]}, "")
	if err != nil {
		t.Fatal(err)
	}
	if c.Profile.Destination.Code != "" || c.Profile.Destination.Secret != "" {
		t.Error("the profile returns its credentials")
	}
	if !strings.Contains(c.Kit, buddy.pass) || !strings.Contains(c.Kit, c.Key) {
		t.Error("the recovery kit alone would not open the backup")
	}
	if err := svc.Confirm(ctx, c.Profile.ID, c.Key); err != nil {
		t.Fatal(err)
	}
	if err := svc.SetSpaces(ctx, c.Profile.ID, []string{sp.ID}); err != nil {
		t.Fatal(err)
	}
	run := func() *backup.Profile {
		t.Helper()
		if err := svc.StartBackup(ctx, c.Profile.ID); err != nil {
			t.Fatal(err)
		}
		start := time.Now()
		svc.Wait(3 * time.Minute)
		if took := time.Since(start); took > time.Minute {
			t.Errorf("the run took %v", took)
		}
		p, err := svc.Profile(ctx, c.Profile.ID)
		if err != nil {
			t.Fatal(err)
		}
		return p
	}
	if p := run(); p.LastStatus != backup.StatusOK {
		t.Fatalf("status = %q (%s)", p.LastStatus, p.LastError)
	}
	fill("a.bin", 1_000_000)
	// Purging happens at most daily, and the first run just did it.
	if _, err := d.ExecContext(ctx, `UPDATE backup_profiles SET last_purge_at = NULL`); err != nil {
		t.Fatal(err)
	}
	if p := run(); p.LastStatus != backup.StatusOK || p.Snapshots != 1 {
		t.Fatalf("status = %q (%s), %d snapshots; want ok with the old one purged", p.LastStatus, p.LastError, p.Snapshots)
	}
	if sl := buddy.state(); sl.Snapshots != 1 || sl.HeldBytes < 1_000_000 {
		t.Errorf("the other side shows %d snapshots and %d held bytes", sl.Snapshots, sl.HeldBytes)
	}

	fill("big.bin", 2_000_000)
	if p := run(); p.LastStatus != backup.StatusFailed || !strings.Contains(p.LastError, "full") {
		t.Errorf("a full slot: status %q (%s), want failed saying it is full", p.LastStatus, p.LastError)
	}
	if err := buddy.s.Update(ctx, buddy.slot.ID, "Buddy", 1<<30, 30, 7, true); err != nil {
		t.Fatal(err)
	}
	if p := run(); p.LastStatus != backup.StatusOK {
		t.Errorf("after raising the limit: %q (%s)", p.LastStatus, p.LastError)
	}

	// Both sides see an upload while it runs, and agree on its size.
	fill("slow.bin", 6_000_000)
	set.LimitKiB = 1500
	buddy.s.uploads = map[string]*upload{} // the runs above were seconds ago
	buddy.s.now = time.Now
	if err := svc.Update(ctx, c.Profile.ID, set); err != nil {
		t.Fatal(err)
	}
	if err := svc.StartBackup(ctx, c.Profile.ID); err != nil {
		t.Fatal(err)
	}
	var sent, speed, got, gotSpeed int64
	for a := svc.Activity(); a != nil; a = svc.Activity() {
		sent, speed = max(sent, a.SentBytes), max(speed, a.Speed)
		if rc := buddy.s.receiving(buddy.slot.ID); rc != nil {
			got, gotSpeed = max(got, rc.Bytes), max(gotSpeed, rc.Speed)
		}
		time.Sleep(100 * time.Millisecond)
	}
	if got < 6_000_000 || gotSpeed < 500_000 || gotSpeed > 4_000_000 {
		t.Errorf("the receiver saw %d bytes at up to %d B/s, want 6 MB at about 1.5 MB/s", got, gotSpeed)
	}
	if runtime.GOOS == "linux" && (sent < 4_500_000 || sent > 7_000_000 || speed < 500_000 || speed > 4_000_000) {
		t.Errorf("the sender saw %d bytes at up to %d B/s, want 6 MB at about 1.5 MB/s", sent, speed)
	}
	t.Logf("sent %d at %d B/s, received %d at %d B/s", sent, speed, got, gotSpeed)

	// A new code cuts the old one off, and is accepted for the same slot only.
	fresh, err := buddy.s.Renew(ctx, buddy.slot.ID)
	if err != nil {
		t.Fatal(err)
	}
	if p := run(); p.LastStatus != backup.StatusFailed || !strings.Contains(p.LastError, "pairing code") {
		t.Errorf("an old code: status %q (%s)", p.LastStatus, p.LastError)
	}
	other, pass, err := buddy.s.Create(ctx, "Other", 1<<20, 30, 7)
	if err != nil {
		t.Fatal(err)
	}
	if err := svc.SetCredentials(ctx, c.Profile.ID, "", "", buddy.s.Pairing(address, other.ID, pass).Code()); !errors.Is(err, backup.ErrInvalid) {
		t.Errorf("a code for another slot: %v", err)
	}
	if err := svc.SetCredentials(ctx, c.Profile.ID, "", "", buddy.s.Pairing(address, buddy.slot.ID, fresh).Code()); err != nil {
		t.Fatal(err)
	}
	if p := run(); p.LastStatus != backup.StatusOK {
		t.Errorf("with the new code: %q (%s)", p.LastStatus, p.LastError)
	}
}
