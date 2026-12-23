package backup

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/greenlogles/fileyard/internal/auth"
	"github.com/greenlogles/fileyard/internal/db"
	"github.com/greenlogles/fileyard/internal/dbtest"
	"github.com/greenlogles/fileyard/internal/index"
	"github.com/greenlogles/fileyard/internal/maint"
	"github.com/greenlogles/fileyard/internal/s3"
	"github.com/greenlogles/fileyard/internal/secret"
	"github.com/greenlogles/fileyard/internal/space"
)

// These run the real restic against a real server, because the contract under
// test is restic's: its exit codes, its JSON and what it does when a
// destination refuses. They skip without the binaries.
//
//	FILEYARD_TEST_RESTIC=/path/restic FILEYARD_TEST_REST_SERVER=/path/rest-server \
//	  go test ./internal/backup/
//
// The S3 test also needs FILEYARD_TEST_S3_ENDPOINT, as in internal/s3.
type fixture struct {
	t      *testing.T
	ctx    context.Context
	db     *db.DB
	svc    *Service
	spaces *space.Service
	idx    *index.Scanner
	owner  string
	dir    string
	alerts []string
	emails int
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	bin := os.Getenv("FILEYARD_TEST_RESTIC")
	if bin == "" {
		t.Skip("set FILEYARD_TEST_RESTIC to run restic integration tests")
	}
	f := newFixtureWith(t, bin)
	return f
}

func newFixtureWith(t *testing.T, bin string) *fixture {
	t.Helper()
	f := &fixture{t: t, ctx: context.Background(), db: dbtest.Open(t), dir: t.TempDir()}
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	box, err := secret.Load(f.dir, "")
	if err != nil {
		t.Fatal(err)
	}
	u, err := auth.NewService(f.db).CreateUser(f.ctx, "owner@example.com", "password123", "Owner", true)
	if err != nil {
		t.Fatal(err)
	}
	f.owner = u.ID
	// Characters restic would read as a pattern in the exclude it is given.
	f.spaces = space.NewService(f.db, filepath.Join(f.dir, "sp[a]ces*"))
	f.idx = index.NewScanner(f.db, f.spaces, log)
	f.svc = New(f.db, f.spaces, box, Config{Restic: bin, CacheDir: filepath.Join(f.dir, "cache")}, log).
		WithAlert(func(_ context.Context, d string, email bool) {
			f.alerts = append(f.alerts, d)
			if email {
				f.emails++
			}
		})
	return f
}

func (f *fixture) space(name string) *space.Space {
	f.t.Helper()
	sp, err := f.spaces.Create(f.ctx, name, f.owner, false)
	if err != nil {
		f.t.Fatal(err)
	}
	return sp
}

func (f *fixture) root(sp *space.Space) string {
	return filepath.Join(f.dir, "sp[a]ces*", sp.Slug)
}

func (f *fixture) write(sp *space.Space, name, body string) {
	f.t.Helper()
	p := filepath.Join(f.root(sp), name)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		f.t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
		f.t.Fatal(err)
	}
}

func (f *fixture) scan() {
	f.t.Helper()
	if _, err := f.idx.ScanAll(f.ctx); err != nil {
		f.t.Fatal(err)
	}
}

func settings(name string) Settings {
	return Settings{Name: name, Enabled: true, EveryHours: 24, AtMinute: 120, Purge: true,
		KeepDaily: 7, KeepWeekly: 4, KeepMonthly: 12, CheckPercent: 100}
}

func (f *fixture) create(set Settings, d Destination) (*Profile, string) {
	f.t.Helper()
	c, err := f.svc.Create(f.ctx, set, d, "")
	if err != nil {
		f.t.Fatal(err)
	}
	if err := f.svc.Confirm(f.ctx, c.Profile.ID, c.Key[len(c.Key)-9:]); err != nil {
		f.t.Fatal(err)
	}
	return c.Profile, c.Key
}

func (f *fixture) assign(p *Profile, sps ...*space.Space) {
	f.t.Helper()
	ids := []string{}
	for _, sp := range sps {
		ids = append(ids, sp.ID)
	}
	if err := f.svc.SetSpaces(f.ctx, p.ID, ids); err != nil {
		f.t.Fatal(err)
	}
}

func (f *fixture) run(p *Profile) *Profile {
	f.t.Helper()
	if err := f.svc.backup(f.ctx, p.ID, true); err != nil {
		f.t.Fatal(err)
	}
	return f.reload(p)
}

func (f *fixture) reload(p *Profile) *Profile {
	f.t.Helper()
	got, err := f.svc.Profile(f.ctx, p.ID)
	if err != nil {
		f.t.Fatal(err)
	}
	return got
}

// restore uses restic directly, the way someone with only the recovery kit
// would, and returns the restored files.
func (f *fixture) restore(d Destination, key, snapshot string) map[string]string {
	f.t.Helper()
	out := f.t.TempDir()
	d, err := d.normalize()
	if err != nil {
		f.t.Fatal(err)
	}
	if err := f.svc.bin.run(f.ctx, repo{dest: d, key: key}, "", nil, "restore", snapshot, "--target", out); err != nil {
		f.t.Fatalf("restore: %v", err)
	}
	files := map[string]string{}
	filepath.WalkDir(out, func(p string, e os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if e.Type().IsRegular() {
			b, _ := os.ReadFile(p)
			rel, _ := filepath.Rel(out, p)
			files[rel] = string(b)
		}
		return nil
	})
	return files
}

func restServer(t *testing.T, args ...string) Destination {
	t.Helper()
	bin := os.Getenv("FILEYARD_TEST_REST_SERVER")
	if bin == "" {
		t.Skip("set FILEYARD_TEST_REST_SERVER to run rest-server tests")
	}
	return startREST(t, bin, t.TempDir(), args...)
}

func startREST(t *testing.T, bin, dir string, args ...string) Destination {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := l.Addr().String()
	l.Close()
	cmd := exec.Command(bin, append([]string{"--no-auth", "--path", dir, "--listen", addr}, args...)...)
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { cmd.Process.Kill(); cmd.Wait() })
	for range 100 {
		if c, err := net.Dial("tcp", addr); err == nil {
			c.Close()
			return Destination{Kind: KindREST, Endpoint: "http://" + addr + "/repo"}
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatal("rest-server did not start")
	return Destination{}
}

func TestBackupAndRestoreWithStockRestic(t *testing.T) {
	f := newFixture(t)
	d := restServer(t)
	f.roundTrip(d)
}

func TestS3BackupAndRestore(t *testing.T) {
	f := newFixture(t)
	endpoint := os.Getenv("FILEYARD_TEST_S3_ENDPOINT")
	if endpoint == "" {
		t.Skip("set FILEYARD_TEST_S3_ENDPOINT to run S3 integration tests")
	}
	d := Destination{Kind: KindS3, Endpoint: endpoint, Bucket: fmt.Sprintf("fileyard-backup-%d", time.Now().UnixNano()),
		Prefix: "home/server", PathStyle: true, Region: "us-east-1",
		Username: os.Getenv("FILEYARD_TEST_S3_KEY"), Secret: os.Getenv("FILEYARD_TEST_S3_SECRET")}

	bad := d
	bad.Secret = "not-the-secret-key"
	_, err := f.svc.Create(f.ctx, settings("bad"), bad, "")
	if err == nil {
		t.Fatal("a wrong S3 secret was accepted")
	}
	if strings.Contains(err.Error(), bad.Secret) {
		t.Errorf("the error shows the secret: %v", err)
	}
	f.roundTrip(d)

	// The repository sits under the prefix, so a bucket can be shared.
	c, err := s3.New(s3.Config{Endpoint: endpoint, Bucket: d.Bucket, AccessKey: d.Username, SecretKey: d.Secret, PathStyle: true}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := c.List(f.ctx, "", "", func(p s3.Page) error {
		for _, o := range p.Objects {
			if !strings.HasPrefix(o.Key, "home/server/") {
				t.Errorf("object outside the prefix: %s", o.Key)
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func (f *fixture) roundTrip(d Destination) {
	t := f.t
	t.Helper()
	a, b := f.space("Alpha"), f.space("Beta")
	f.write(a, "docs/naïve *file[1].txt", "hello")
	f.write(a, "notes.txt", "one")
	f.write(a, ".yf/trash/x/old.txt", "trashed")
	f.write(a, "sub/.yfx/keep.txt", "not a sidecar")
	f.write(b, "b.txt", "beta")
	f.scan()

	p, key := f.create(settings("Offsite"), d)
	f.assign(p, a, b)
	got := f.run(p)
	if got.LastStatus != StatusOK || got.LastOKAt == nil {
		t.Fatalf("status = %q (%s), want ok", got.LastStatus, got.LastError)
	}
	if got.Snapshots != 2 || got.RemoteBytes == 0 {
		t.Errorf("snapshots = %d, remote bytes = %d; want 2 and more than 0", got.Snapshots, got.RemoteBytes)
	}
	if got.LastPurgeAt == nil || got.LastCheckAt == nil {
		t.Error("the first run did not purge and check")
	}

	snaps, err := f.svc.Snapshots(f.ctx, p.ID)
	if err != nil {
		t.Fatal(err)
	}
	var first string
	for _, sn := range snaps {
		if sn.SpaceID == a.ID {
			first = sn.ID
			if sn.Slug != a.Slug || sn.Files != 3 {
				t.Errorf("snapshot = %+v, want slug %s with 3 files", sn, a.Slug)
			}
		}
	}

	f.write(a, "notes.txt", "two, longer")
	f.scan()
	f.run(p)

	old := f.restore(d, key, first)
	want := map[string]string{"docs/naïve *file[1].txt": "hello", "notes.txt": "one", "sub/.yfx/keep.txt": "not a sidecar"}
	if fmt.Sprint(old) != fmt.Sprint(want) {
		t.Errorf("restored %v, want %v", old, want)
	}
}

func TestUnreadableFileIsPartialAndPausesPurging(t *testing.T) {
	if os.Getuid() == 0 {
		t.Skip("root can read everything")
	}
	f := newFixture(t)
	d := restServer(t)
	sp := f.space("Alpha")
	f.write(sp, "good.txt", "good")
	f.write(sp, "locked.txt", "locked")
	f.scan()
	p, _ := f.create(settings("Offsite"), d)
	f.assign(p, sp)
	f.run(p)

	locked := filepath.Join(f.root(sp), "locked.txt")
	os.Chmod(locked, 0)
	got := f.run(p)
	if got.LastStatus != StatusPartial {
		t.Fatalf("status = %q, want partial", got.LastStatus)
	}
	if len(f.alerts) != 1 {
		t.Errorf("alerts = %v, want one", f.alerts)
	}
	f.run(p)
	if len(f.alerts) != 1 {
		t.Errorf("a repeated failure alerted again: %v", f.alerts)
	}
	prev, err := f.svc.PreviewPurge(f.ctx, p.ID, settings("Offsite"))
	if err != nil {
		t.Fatal(err)
	}
	if len(prev) != 1 || prev[0].Paused == "" {
		t.Errorf("purging is not paused after a partial backup: %+v", prev)
	}

	// Once complete again, purging to one daily snapshot must judge complete
	// and partial snapshots apart: the good one may not be displaced.
	os.Chmod(locked, 0o644)
	got = f.run(p)
	if got.LastStatus != StatusOK {
		t.Fatalf("status = %q (%s), want ok", got.LastStatus, got.LastError)
	}
	snaps, err := f.svc.Snapshots(f.ctx, p.ID)
	if err != nil {
		t.Fatal(err)
	}
	partial := 0
	for _, sn := range snaps {
		if sn.Partial {
			partial++
		}
	}
	if partial != 2 {
		t.Errorf("%d snapshots are marked partial, want 2", partial)
	}
}

func TestPurgeKeepsOnePerDayAndLeavesOtherSpaces(t *testing.T) {
	f := newFixture(t)
	d := restServer(t)
	a, b := f.space("Alpha"), f.space("Beta")
	f.write(a, "a.txt", "a")
	f.write(b, "b.txt", "b")
	f.scan()
	set := settings("Offsite")
	// One daily snapshot only: with a longer policy restic also keeps the
	// oldest one until there is enough history to fill it.
	set.Purge, set.KeepDaily, set.KeepWeekly, set.KeepMonthly = false, 1, 0, 0
	p, _ := f.create(set, d)
	f.assign(p, a, b)
	f.run(p)
	f.run(p)
	// Beta leaves the profile. Its snapshots may be the only copy.
	f.assign(p, a)
	set.Purge = true
	if err := f.svc.Update(f.ctx, p.ID, set); err != nil {
		t.Fatal(err)
	}
	if got := f.run(p); got.LastStatus != StatusOK {
		t.Fatalf("status = %q (%s)", got.LastStatus, got.LastError)
	}
	count := map[string]int{}
	snaps, err := f.svc.Snapshots(f.ctx, p.ID)
	if err != nil {
		t.Fatal(err)
	}
	for _, sn := range snaps {
		count[sn.SpaceID]++
	}
	if count[a.ID] != 1 || count[b.ID] != 2 {
		t.Errorf("alpha has %d snapshots and beta %d, want 1 and 2", count[a.ID], count[b.ID])
	}
}

func TestAppendOnlyDestinationKeepsBackingUp(t *testing.T) {
	f := newFixture(t)
	d := restServer(t, "--append-only")
	sp := f.space("Alpha")
	f.write(sp, "a.txt", "a")
	f.scan()
	set := settings("Offsite")
	set.Purge = false
	p, _ := f.create(set, d)
	f.assign(p, sp)
	if got := f.run(p); got.LastStatus != StatusOK {
		t.Fatalf("status = %q (%s), want ok", got.LastStatus, got.LastError)
	}
	f.run(p)
	set.Purge = true
	f.svc.Update(f.ctx, p.ID, set)
	got := f.run(p)
	if got.LastStatus != StatusPartial || !strings.Contains(got.LastError, "purged") {
		t.Errorf("status = %q (%s), want partial naming the purge", got.LastStatus, got.LastError)
	}
	if got.Spaces[0].LastStatus != StatusOK {
		t.Errorf("the space itself is %q, want ok", got.Spaces[0].LastStatus)
	}
}

func TestEmptiedFolderIsNotBackedUp(t *testing.T) {
	f := newFixture(t)
	d := restServer(t)
	sp := f.space("Alpha")
	f.write(sp, "a.txt", "a")
	f.scan()
	p, _ := f.create(settings("Offsite"), d)
	f.assign(p, sp)
	f.run(p)
	// The index still knows a file; the folder shows none.
	os.Remove(filepath.Join(f.root(sp), "a.txt"))
	got := f.run(p)
	if got.LastStatus != StatusPartial || got.Spaces[0].LastStatus != StatusSkipped {
		t.Errorf("profile %q, space %q; want partial and skipped", got.LastStatus, got.Spaces[0].LastStatus)
	}
	if got.Snapshots != 1 {
		t.Errorf("%d snapshots, want 1: an empty folder was backed up", got.Snapshots)
	}
}

func TestNewEmptySpaceDoesNotFailTheBackup(t *testing.T) {
	f := newFixture(t)
	d := restServer(t)
	sp, empty := f.space("Alpha"), f.space("My Files")
	f.write(sp, "a.txt", "a")
	f.scan()
	p, _ := f.create(settings("Offsite"), d)
	f.assign(p, sp, empty)
	if got := f.run(p); got.LastStatus != StatusOK || got.Snapshots != 1 {
		t.Errorf("status = %q (%s) with %d snapshots, want ok with 1", got.LastStatus, got.LastError, got.Snapshots)
	}
}

func TestShrinkingSpaceHoldsPurging(t *testing.T) {
	f := newFixture(t)
	d := restServer(t)
	sp := f.space("Alpha")
	for i := range 30 {
		f.write(sp, fmt.Sprintf("f%d.txt", i), fmt.Sprint(i))
	}
	f.scan()
	p, _ := f.create(settings("Offsite"), d)
	f.assign(p, sp)
	f.run(p)
	for i := range 20 {
		os.Remove(filepath.Join(f.root(sp), fmt.Sprintf("f%d.txt", i)))
	}
	f.scan()
	got := f.run(p)
	if got.Spaces[0].Hold == "" {
		t.Fatal("losing two thirds of a space did not pause purging")
	}
	// Stays until an admin has looked, whatever the next runs say.
	if got = f.run(p); got.Spaces[0].Hold == "" {
		t.Error("the hold was cleared by the next run")
	}
	f.svc.ReleaseHold(f.ctx, p.ID, sp.ID)
	if got = f.reload(p); got.Spaces[0].Hold != "" {
		t.Error("the hold was not released")
	}
}

func TestMissingFilesAreNoticed(t *testing.T) {
	f := newFixture(t)
	d := restServer(t)
	sp := f.space("Alpha")
	f.write(sp, "a.txt", "a")
	f.scan()
	p, _ := f.create(settings("Offsite"), d)
	f.assign(p, sp)
	f.run(p)
	snaps, err := f.svc.Snapshots(f.ctx, p.ID)
	if err != nil {
		t.Fatal(err)
	}
	f.write(sp, "later.txt", "not in the snapshot")
	rp, _ := f.svc.openRepo(p)
	want := map[string]int64{"a.txt": 1, "later.txt": 19, "gone.txt": 5}
	n, err := f.svc.missing(f.ctx, rp, f.root(sp), snaps[0].ID, want, time.Now().Add(time.Minute))
	if err != nil || n != 1 {
		t.Errorf("missing = %d (%v), want 1: later.txt exists and is absent, gone.txt no longer exists", n, err)
	}
	want = map[string]int64{"later.txt": 19}
	n, err = f.svc.missing(f.ctx, rp, f.root(sp), snaps[0].ID, want, time.Now().Add(-time.Hour))
	if err != nil || n != 0 {
		t.Errorf("missing = %d (%v), want 0: the file is newer than the backup", n, err)
	}
}

func TestKeysAndExistingRepositories(t *testing.T) {
	f := newFixture(t)
	d := restServer(t)
	c, err := f.svc.Create(f.ctx, settings("Offsite"), d, "")
	if err != nil {
		t.Fatal(err)
	}
	if err := f.svc.StartBackup(f.ctx, c.Profile.ID); !errors.Is(err, ErrUnconfirmed) {
		t.Errorf("a backup started before the key was confirmed: %v", err)
	}
	for _, wrong := range []string{"", "AAAA-AAAA", c.Key[:9]} {
		if err := f.svc.Confirm(f.ctx, c.Profile.ID, wrong); !errors.Is(err, ErrKeyMismatch) {
			t.Errorf("Confirm(%q) = %v, want a mismatch", wrong, err)
		}
	}
	if err := f.svc.Confirm(f.ctx, c.Profile.ID, strings.ToLower(c.Key[len(c.Key)-9:])); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(c.Kit, c.Key) {
		t.Error("the recovery kit lacks the key")
	}

	if _, err := f.svc.Create(f.ctx, settings("Twice"), d, ""); !errors.Is(err, ErrInvalid) {
		t.Errorf("a second profile on one repository: %v", err)
	}
	if err := f.svc.Delete(f.ctx, c.Profile.ID); err != nil {
		t.Fatal(err)
	}
	// What a rebuilt server sees: a repository it has no profile for.
	if _, err := f.svc.Create(f.ctx, settings("Again"), d, ""); !errors.Is(err, ErrWrongKey) {
		t.Errorf("a new key on an existing repository: %v", err)
	}
	again, err := f.svc.Create(f.ctx, settings("Again"), d, c.Key)
	if err != nil {
		t.Fatal(err)
	}
	if !again.Profile.Confirmed || again.Key != "" {
		t.Error("reconnecting with a known key should be ready and not show it again")
	}
}

func TestUnreachableDestinationIsReportedSoon(t *testing.T) {
	f := newFixture(t)
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := l.Addr().String()
	l.Close()
	start := time.Now()
	_, err = f.svc.Test(f.ctx, Destination{Kind: KindREST, Endpoint: "http://" + addr})
	if err == nil || !strings.Contains(err.Error(), "refused") {
		t.Errorf("err = %v, want the reason", err)
	}
	if d := time.Since(start); d > 40*time.Second {
		t.Errorf("took %v", d)
	}
}

func TestServerSnapshotHoldsDatabaseAndKey(t *testing.T) {
	f := newFixture(t)
	if dbtest.IsPostgres() {
		t.Skip("stages the SQLite file")
	}
	d := restServer(t)
	dsn := filepath.Join(f.dir, "own.db")
	own, err := db.Open(f.ctx, "sqlite", dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer own.Close()
	f.svc.WithServerSnapshot(func(ctx context.Context, dir string) error {
		return maint.StageServer(ctx, own, dsn, f.dir, dir)
	})
	set := settings("Offsite")
	set.IncludeServer = true
	p, key := f.create(set, d)
	if got := f.run(p); got.LastStatus != StatusOK {
		t.Fatalf("status = %q (%s)", got.LastStatus, got.LastError)
	}
	if _, err := os.Stat(f.svc.stage); !os.IsNotExist(err) {
		t.Error("the staged database and key were left on disk")
	}
	files := f.restore(d, key, "latest")
	if len(files["fileyard.db"]) == 0 || len(files["secret.key"]) == 0 {
		t.Errorf("restored %d files without the database and key", len(files))
	}
}

func TestStopInterruptsAndReleasesTheRepository(t *testing.T) {
	f := newFixture(t)
	d := restServer(t)
	sp := f.space("Alpha")
	f.write(sp, "big.bin", strings.Repeat("0123456789abcdef", 1<<20))
	f.scan()
	set := settings("Offsite")
	set.LimitKiB = 1
	p, _ := f.create(set, d)
	f.assign(p, sp)
	if err := f.svc.StartBackup(f.ctx, p.ID); err != nil {
		t.Fatal(err)
	}
	if err := f.svc.StartBackup(f.ctx, p.ID); !errors.Is(err, ErrBusy) {
		t.Errorf("a second backup started: %v", err)
	}
	for range 200 {
		if a := f.svc.Activity(); a != nil && a.Step == "backing up" {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	time.Sleep(500 * time.Millisecond)
	f.svc.Stop()
	f.svc.Wait(30 * time.Second)
	if f.svc.Activity() != nil {
		t.Fatal("still running after Stop")
	}
	if got := f.reload(p); got.LastStatus != StatusSkipped {
		t.Errorf("status = %q (%s), want skipped", got.LastStatus, got.LastError)
	}
	set.LimitKiB = 0
	f.svc.Update(f.ctx, p.ID, set)
	if got := f.run(p); got.LastStatus != StatusOK {
		t.Errorf("after a stop: status = %q (%s), want ok", got.LastStatus, got.LastError)
	}
}

// ---------------------------------------------------- without restic

func TestAlertsAreForScheduledRuns(t *testing.T) {
	f := newFixtureWith(t, "no-such-restic")
	for _, tc := range []struct {
		id    string
		email bool
	}{{"mailed", true}, {"quiet", false}} {
		f.alerts, f.emails = nil, 0
		if _, err := f.db.ExecContext(f.ctx, `INSERT INTO backup_profiles
			(id, name, kind, endpoint, key_enc, confirmed, created_at) VALUES (?, ?, 'rest', ?, 'x', 1, 1)`,
			tc.id, tc.id, "http://"+tc.id); err != nil {
			t.Fatal(err)
		}
		p, err := f.svc.Profile(f.ctx, tc.id)
		if err != nil {
			t.Fatal(err)
		}
		if !p.EmailAlerts {
			t.Error("a profile from before the setting existed lost its emails")
		}
		set := settings(tc.id)
		set.EmailAlerts = tc.email
		if err := f.svc.Update(f.ctx, tc.id, set); err != nil {
			t.Fatal(err)
		}

		if err := f.svc.StartBackup(f.ctx, tc.id); err != nil {
			t.Fatal(err)
		}
		f.svc.Wait(10 * time.Second)
		if got := f.reload(p); got.LastStatus != StatusFailed || len(f.alerts) != 0 {
			t.Errorf("%s: run by hand: status %q, alerts %v; want failed and none", tc.id, got.LastStatus, f.alerts)
		}
		done, err := f.svc.start(tc.id, jobScheduled)
		if err != nil {
			t.Fatal(err)
		}
		<-done
		if len(f.alerts) != 1 || (f.emails == 1) != tc.email {
			t.Errorf("%s: scheduled run: alerts %v, emails %d; want one alert, email %v", tc.id, f.alerts, f.emails, tc.email)
		}
	}
}

func TestNewSpacesAndExclusions(t *testing.T) {
	f := newFixtureWith(t, "no-such-restic")
	ins := func(id string, includeNew int) {
		if _, err := f.db.ExecContext(f.ctx, `INSERT INTO backup_profiles
			(id, name, kind, endpoint, key_enc, include_new, created_at) VALUES (?, ?, 'rest', ?, 'x', ?, 1)`,
			id, id, "http://"+id, includeNew); err != nil {
			t.Fatal(err)
		}
	}
	ins("yes", 1)
	ins("no", 0)
	sp := f.space("Alpha")
	yes, _ := f.svc.Profile(f.ctx, "yes")
	no, _ := f.svc.Profile(f.ctx, "no")
	if len(yes.Spaces) != 1 || len(no.Spaces) != 0 {
		t.Fatalf("a new space joined %d and %d profiles, want 1 and 0", len(yes.Spaces), len(no.Spaces))
	}
	if err := f.svc.SetExcluded(f.ctx, sp.ID, true); err != nil {
		t.Fatal(err)
	}
	if yes = f.reload(yes); len(yes.Spaces) != 0 {
		t.Error("an excluded space is still in a profile")
	}
	if err := f.svc.SetSpaces(f.ctx, "yes", []string{sp.ID}); !errors.Is(err, ErrInvalid) {
		t.Errorf("an excluded space was added back: %v", err)
	}
	if err := f.svc.SetSpaces(f.ctx, "no", []string{"nope"}); !errors.Is(err, ErrInvalid) {
		t.Errorf("an unknown space was accepted: %v", err)
	}
	if got := f.run(yes); got.LastStatus != StatusFailed || len(f.alerts) != 1 {
		t.Errorf("without restic: status %q, alerts %v; want failed and one alert", got.LastStatus, f.alerts)
	}
}

func TestSchedule(t *testing.T) {
	loc, err := time.LoadLocation("Europe/Berlin")
	if err != nil {
		t.Skip("no time zone data")
	}
	at := func(s string) time.Time {
		v, err := time.ParseInLocation("2006-01-02 15:04", s, loc)
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
	ptr := func(v time.Time) *time.Time { return &v }
	for _, tc := range []struct {
		name        string
		every, min  int
		last        *time.Time
		status, now string
		due         bool
		next        string
	}{
		{"never run", 24, 120, nil, "", "2026-12-21 12:00", true, ""},
		{"done today", 24, 120, ptr(at("2026-12-21 02:00")), StatusOK, "2026-12-21 12:00", false, "2026-12-22 02:00"},
		{"server was off", 24, 120, ptr(at("2026-12-20 02:00")), StatusOK, "2026-12-21 12:00", true, ""},
		{"before today's slot", 24, 23 * 60, ptr(at("2026-12-20 23:00")), StatusOK, "2026-12-21 12:00", false, "2026-12-21 23:00"},
		{"six-hourly", 6, 120, ptr(at("2026-12-21 08:01")), StatusOK, "2026-12-21 12:00", false, "2026-12-21 14:00"},
		{"six-hourly just after midnight", 6, 120, ptr(at("2026-12-20 20:01")), StatusOK, "2026-12-21 00:30", false, "2026-12-21 02:00"},
		{"weekly is sunday", 168, 120, ptr(at("2026-12-20 02:00")), StatusOK, "2026-12-26 12:00", false, "2026-12-27 02:00"},
		{"failed, too soon", 24, 120, ptr(at("2026-12-21 02:00")), StatusFailed, "2026-12-21 02:30", false, "2026-12-21 03:00"},
		{"failed, retry", 24, 120, ptr(at("2026-12-21 02:00")), StatusFailed, "2026-12-21 03:00", true, ""},
		{"same hour across a clock change", 24, 300, ptr(at("2026-10-24 05:00")), StatusOK, "2026-10-24 12:00", false, "2026-10-25 05:00"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := &Profile{Confirmed: true, LastStartAt: tc.last, LastStatus: tc.status}
			p.Enabled, p.EveryHours, p.AtMinute = true, tc.every, tc.min
			now := at(tc.now)
			if got := p.due(now); got != tc.due {
				t.Errorf("due = %v, want %v", got, tc.due)
			}
			if tc.next != "" {
				if got := p.nextRun(now); !got.Equal(at(tc.next)) {
					t.Errorf("next = %v, want %s", got, tc.next)
				}
			}
		})
	}
}

func TestDestinationRules(t *testing.T) {
	ok := []struct {
		d    Destination
		repo string
	}{
		{Destination{Kind: KindREST, Endpoint: "rest:http://buddy:8000/me/"}, "rest:http://buddy:8000/me/"},
		{Destination{Kind: KindS3, Endpoint: "s3.us-west-004.backblazeb2.com", Bucket: "my-bucket", Prefix: "/a/b/", Username: "k", Secret: "s"},
			"s3:https://s3.us-west-004.backblazeb2.com/my-bucket/a/b"},
		{Destination{Kind: KindS3, Bucket: "my-bucket", Username: "k", Secret: "s"}, "s3:https://s3.amazonaws.com/my-bucket"},
	}
	for _, tc := range ok {
		d, err := tc.d.normalize()
		if err != nil || d.repository() != tc.repo {
			t.Errorf("%+v -> %q (%v), want %q", tc.d, d.repository(), err, tc.repo)
		}
	}
	for _, d := range []Destination{
		{Kind: "local", Endpoint: "/etc"},
		{Kind: KindREST, Endpoint: "/srv/backup"},
		{Kind: KindREST, Endpoint: "sftp:user@host:/x"},
		{Kind: KindREST, Endpoint: "http://user:pass@host/"},
		{Kind: KindREST, Endpoint: "http://host/", Username: "a\nRESTIC_PASSWORD_COMMAND=x"},
		{Kind: KindS3, Bucket: "a/../b", Username: "k", Secret: "s"},
		{Kind: KindS3, Bucket: "my-bucket"},
	} {
		if _, err := d.normalize(); !errors.Is(err, ErrInvalid) {
			t.Errorf("%+v was accepted (%v)", d, err)
		}
	}
}

// The child must not inherit the server's own credentials.
func TestChildEnvironmentIsMinimal(t *testing.T) {
	t.Setenv("FILEYARD_DB_DSN", "postgres://user:hunter2@db/x")
	t.Setenv("AWS_SESSION_TOKEN", "leaked")
	r := &restic{bin: "restic", cacheDir: "/c"}
	for _, kv := range r.env(repo{dest: Destination{Kind: KindREST, Endpoint: "http://h"}, key: "k"}) {
		if strings.Contains(kv, "hunter2") || strings.Contains(kv, "leaked") {
			t.Errorf("inherited %s", kv)
		}
	}
}

func TestErrorTextPicksTheMessage(t *testing.T) {
	in := `{"message_type":"exit_error","code":1,"message":"Fatal: unable to open repository: 403"}` + "\nruntime.main\n\t/usr/local/go/src/runtime/proc.go:269\n"
	if got := errorText(in, "backup"); got != "unable to open repository: 403" {
		t.Errorf("got %q", got)
	}
}
