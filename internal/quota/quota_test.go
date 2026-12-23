package quota

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"github.com/greenlogles/fileyard/internal/auth"
	"github.com/greenlogles/fileyard/internal/db"
	"github.com/greenlogles/fileyard/internal/dbtest"
	"github.com/greenlogles/fileyard/internal/space"
)

type fixture struct {
	svc     *Service
	auth    *auth.Service
	spaces  *space.Service
	db      *db.DB
	ownerID string
	spaceID string
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	ctx := context.Background()
	d := dbtest.Open(t)

	as := auth.NewService(d)
	owner, err := as.CreateUser(ctx, "alice@example.com", "password123", "Alice", false)
	if err != nil {
		t.Fatal(err)
	}
	spaces := space.NewService(d, filepath.Join(t.TempDir(), "spaces"))
	sp, err := spaces.Create(ctx, "Alice", owner.ID, true)
	if err != nil {
		t.Fatal(err)
	}
	return &fixture{
		svc: New(d, as), auth: as, spaces: spaces, db: d,
		ownerID: owner.ID, spaceID: sp.ID,
	}
}

func (f *fixture) insertFile(t *testing.T, path string, size int64) {
	t.Helper()
	_, err := f.db.ExecContext(context.Background(), `
		INSERT INTO files (id, space_id, path, parent, name, name_lower, size, mtime, is_dir, etag, indexed_at)
		VALUES (?, ?, ?, '', ?, ?, ?, 0, 0, 'etag', 0)`,
		"f-"+path, f.spaceID, path, path, path, size)
	if err != nil {
		t.Fatal(err)
	}
}

func (f *fixture) insertTrash(t *testing.T, id string, size int64) {
	t.Helper()
	_, err := f.db.ExecContext(context.Background(), `
		INSERT INTO trash (id, space_id, orig_path, name, size, is_dir, deleted_at, purge_after)
		VALUES (?, ?, 'x', 'x', ?, 0, 0, 0)`,
		id, f.spaceID, size)
	if err != nil {
		t.Fatal(err)
	}
}

func (f *fixture) insertVersion(t *testing.T, id string, size int64) {
	t.Helper()
	_, err := f.db.ExecContext(context.Background(), `
		INSERT INTO file_versions (id, space_id, path, rel_path, size, created_at)
		VALUES (?, ?, 'x', 'x', ?, 0)`,
		id, f.spaceID, size)
	if err != nil {
		t.Fatal(err)
	}
}

func TestUsageSumsFilesTrashAndVersions(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()

	f.insertFile(t, "a.txt", 100)
	f.insertFile(t, "b.txt", 200)
	f.insertTrash(t, "t1", 50)
	f.insertVersion(t, "v1", 25)

	got, err := f.svc.Usage(ctx, f.ownerID)
	if err != nil {
		t.Fatal(err)
	}
	if want := int64(375); got != want {
		t.Fatalf("usage = %d, want %d", got, want)
	}
}

func TestUsageExcludesDirectories(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()

	_, err := f.db.ExecContext(ctx, `
		INSERT INTO files (id, space_id, path, parent, name, name_lower, size, mtime, is_dir, etag, indexed_at)
		VALUES ('dir1', ?, 'sub', '', 'sub', 'sub', 999999, 0, 1, 'etag', 0)`, f.spaceID)
	if err != nil {
		t.Fatal(err)
	}
	f.insertFile(t, "a.txt", 10)

	got, err := f.svc.Usage(ctx, f.ownerID)
	if err != nil {
		t.Fatal(err)
	}
	if got != 10 {
		t.Fatalf("usage = %d, want 10 (directory size must not count)", got)
	}
}

func TestUsageIgnoresOtherOwners(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()

	bob, err := f.auth.CreateUser(ctx, "bob@example.com", "password123", "Bob", false)
	if err != nil {
		t.Fatal(err)
	}
	bobSpace, err := f.spaces.Create(ctx, "Bob", bob.ID, true)
	if err != nil {
		t.Fatal(err)
	}
	_, err = f.db.ExecContext(ctx, `
		INSERT INTO files (id, space_id, path, parent, name, name_lower, size, mtime, is_dir, etag, indexed_at)
		VALUES ('bobfile', ?, 'x.txt', '', 'x.txt', 'x.txt', 5000, 0, 0, 'etag', 0)`, bobSpace.ID)
	if err != nil {
		t.Fatal(err)
	}
	f.insertFile(t, "a.txt", 10)

	got, err := f.svc.Usage(ctx, f.ownerID)
	if err != nil {
		t.Fatal(err)
	}
	if got != 10 {
		t.Fatalf("usage = %d, want 10 (bob's file must not count against alice)", got)
	}
}

func TestCheckAddUnlimitedByDefault(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	f.insertFile(t, "a.txt", 1<<40) // a terabyte, still fine with no quota set

	if err := f.svc.CheckAdd(ctx, f.ownerID, 1<<40); err != nil {
		t.Fatalf("CheckAdd with no quota set: %v", err)
	}
}

func TestCheckAddRefusesOverQuota(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()

	if err := f.auth.SetQuota(ctx, f.ownerID, 100); err != nil {
		t.Fatal(err)
	}
	f.insertFile(t, "a.txt", 80)

	if err := f.svc.CheckAdd(ctx, f.ownerID, 10); err != nil {
		t.Fatalf("CheckAdd(10) with 80/100 used: %v", err)
	}
	err := f.svc.CheckAdd(ctx, f.ownerID, 30)
	if !errors.Is(err, ErrExceeded) {
		t.Fatalf("CheckAdd(30) with 80/100 used: got %v, want ErrExceeded", err)
	}
}

func TestCheckAddNeverRefusesAShrink(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()

	if err := f.auth.SetQuota(ctx, f.ownerID, 100); err != nil {
		t.Fatal(err)
	}
	f.insertFile(t, "a.txt", 100)

	if err := f.svc.CheckAdd(ctx, f.ownerID, 0); err != nil {
		t.Fatalf("CheckAdd(0) at full quota: %v", err)
	}
	if err := f.svc.CheckAdd(ctx, f.ownerID, -50); err != nil {
		t.Fatalf("CheckAdd(-50) at full quota: %v", err)
	}
}

func TestUsageIsReadFromIndexesAlone(t *testing.T) {
	if dbtest.IsPostgres() {
		t.Skip("the plan text is SQLite's")
	}
	f := newFixture(t)
	rows, err := f.db.QueryContext(context.Background(), "EXPLAIN QUERY PLAN "+usageQuery, f.ownerID, f.ownerID, f.ownerID)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var plan strings.Builder
	for rows.Next() {
		var id, parent, unused int
		var detail string
		if err := rows.Scan(&id, &parent, &unused, &detail); err != nil {
			t.Fatal(err)
		}
		plan.WriteString(detail + "\n")
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	for _, index := range []string{"idx_files_usage", "idx_file_versions_usage"} {
		if !strings.Contains(plan.String(), "COVERING INDEX "+index) {
			t.Errorf("usage does not read %s alone:\n%s", index, plan.String())
		}
	}
}
