package maint

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"testing"

	"github.com/greenlogles/fileyard/internal/db"
	"github.com/greenlogles/fileyard/internal/dbtest"
)

func seed(t *testing.T, d *db.DB) {
	t.Helper()
	ctx := context.Background()
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := d.ExecContext(ctx, q, args...); err != nil {
			t.Fatalf("seed: %v", err)
		}
	}
	exec(`INSERT INTO users (id, email, email_lower, display_name, password_hash, is_admin, created_at, updated_at)
	      VALUES (?, ?, ?, ?, ?, 1, ?, ?)`, "u1", "A@b.com", "a@b.com", "Alice", "$argon2id$fake", 1700000000000, 1700000000000)
	exec(`INSERT INTO spaces (id, slug, name, owner_id, is_personal, created_at, updated_at)
	      VALUES (?, ?, ?, ?, 1, ?, ?)`, "sp1", "alice", "Alice", "u1", 1700000000000, 1700000000000)
	exec(`INSERT INTO space_members (space_id, user_id, role, created_at) VALUES (?, ?, ?, ?)`,
		"sp1", "u1", "manager", 1700000000000)
	exec(`INSERT INTO grants (id, space_id, path, user_id, role, created_by, created_at)
	      VALUES (?, ?, ?, ?, ?, ?, ?)`, "g1", "sp1", "Docs", "u1", "viewer", "u1", 1700000000000)
	exec(`INSERT INTO public_links (id, token_hash, space_id, path, mode, created_by, created_at)
	      VALUES (?, ?, ?, ?, ?, ?, ?)`, "l1", "hash1", "sp1", "Docs/a.txt", "read", "u1", 1700000000000)
	exec(`INSERT INTO app_tokens (id, user_id, name, token_hash, created_at)
	      VALUES (?, ?, ?, ?, ?)`, "t1", "u1", "laptop", "hash2", 1700000000000)
	// A file row, to prove the index is deliberately not carried.
	exec(`INSERT INTO files (id, space_id, path, parent, name, name_lower, mtime, indexed_at)
	      VALUES (?, ?, ?, '', ?, ?, 0, 0)`, "f1", "sp1", "Docs/a.txt", "a.txt", "a.txt")
}

func TestExportImportRoundTrip(t *testing.T) {
	ctx := context.Background()
	src := dbtest.Open(t)
	seed(t, src)
	// Losing the backup key in a move would make the old backups unreadable
	// to the new install.
	if _, err := src.ExecContext(ctx, `INSERT INTO backup_profiles (id, name, kind, endpoint, key_enc, confirmed, created_at)
		VALUES ('b1', 'Offsite', 'rest', 'http://h', 'sealed-key', 1, 1700000000000)`); err != nil {
		t.Fatal(err)
	}
	if _, err := src.ExecContext(ctx, `INSERT INTO space_backups (space_id, profile_id, created_at)
		SELECT id, 'b1', 1 FROM spaces`); err != nil {
		t.Fatal(err)
	}

	var buf bytes.Buffer
	dump, err := Export(ctx, src, &buf)
	if err != nil {
		t.Fatal(err)
	}
	if len(dump.Users) != 1 || len(dump.Spaces) != 1 || len(dump.Grants) != 1 {
		t.Fatalf("dump is missing rows: %+v", dump)
	}

	// The file index is rebuildable from disk and is by far the largest table,
	// so carrying it would bloat a dump for no benefit.
	if strings.Contains(buf.String(), `"files"`) {
		t.Error("dump carries the file index, which should be rebuilt by a scan")
	}

	dst := dbtest.Open(t)
	res, err := Import(ctx, dst, bytes.NewReader(buf.Bytes()))
	if err != nil {
		t.Fatalf("import: %v", err)
	}
	if res.Counts["users"] != 1 || res.Counts["grants"] != 1 {
		t.Errorf("import counts wrong: %+v", res.Counts)
	}

	// Values must survive exactly. JSON has one number type, so an integer
	// timestamp arriving as float64 and going back as a float would corrupt
	// every date silently.
	var (
		email     string
		isAdmin   int
		createdAt int64
	)
	if err := dst.QueryRowContext(ctx,
		`SELECT email, is_admin, created_at FROM users WHERE id = ?`, "u1").
		Scan(&email, &isAdmin, &createdAt); err != nil {
		t.Fatal(err)
	}
	if email != "A@b.com" {
		t.Errorf("email = %q, want the original casing preserved", email)
	}
	if isAdmin != 1 {
		t.Error("admin flag was lost")
	}
	if createdAt != 1700000000000 {
		t.Errorf("created_at = %d, want 1700000000000 (integer precision lost?)", createdAt)
	}

	// Hashes must survive verbatim, or every password and token breaks.
	var hash string
	dst.QueryRowContext(ctx, `SELECT password_hash FROM users WHERE id = ?`, "u1").Scan(&hash)
	if hash != "$argon2id$fake" {
		t.Errorf("password hash = %q, want it byte-identical", hash)
	}
	var key string
	if err := dst.QueryRowContext(ctx, `SELECT key_enc FROM backup_profiles p
		JOIN space_backups b ON b.profile_id = p.id`).Scan(&key); err != nil || key != "sealed-key" {
		t.Errorf("backup key = %q (%v), want it carried over with its spaces", key, err)
	}
}

// Importing over a populated install would need a conflict policy that does not
// exist, so it must refuse rather than silently merge or overwrite.
func TestImportRefusesPopulatedDatabase(t *testing.T) {
	ctx := context.Background()
	src := dbtest.Open(t)
	seed(t, src)

	var buf bytes.Buffer
	if _, err := Export(ctx, src, &buf); err != nil {
		t.Fatal(err)
	}

	if _, err := Import(ctx, src, bytes.NewReader(buf.Bytes())); err == nil {
		t.Fatal("import into a populated database succeeded")
	} else if !strings.Contains(err.Error(), "empty install") {
		t.Errorf("unhelpful refusal: %v", err)
	}
}

func TestImportRejectsWrongVersion(t *testing.T) {
	ctx := context.Background()
	d := dbtest.Open(t)
	bad := `{"version": 999, "users": []}`
	if _, err := Import(ctx, d, strings.NewReader(bad)); err == nil {
		t.Fatal("a future dump version was accepted")
	}
}

func TestImportAcceptsVersionOneAndRestoresLegacyTokenScope(t *testing.T) {
	ctx := context.Background()
	src := dbtest.Open(t)
	seed(t, src)
	var current bytes.Buffer
	if _, err := Export(ctx, src, &current); err != nil {
		t.Fatal(err)
	}
	var old map[string]any
	if err := json.Unmarshal(current.Bytes(), &old); err != nil {
		t.Fatal(err)
	}
	old["version"] = float64(1)
	for _, raw := range old["appTokens"].([]any) {
		delete(raw.(map[string]any), "scopes")
	}
	body, err := json.Marshal(old)
	if err != nil {
		t.Fatal(err)
	}

	dst := dbtest.Open(t)
	if _, err := Import(ctx, dst, bytes.NewReader(body)); err != nil {
		t.Fatalf("import version 1: %v", err)
	}
	var scopes string
	if err := dst.QueryRowContext(ctx, `SELECT scopes FROM app_tokens WHERE id = ?`, "t1").Scan(&scopes); err != nil {
		t.Fatal(err)
	}
	if scopes != "legacy:full" {
		t.Fatalf("restored scope = %q, want legacy:full", scopes)
	}
}

func TestSnapshotSQLite(t *testing.T) {
	if dbtest.IsPostgres() {
		t.Skip("VACUUM INTO is sqlite-only; postgres uses pg_dump")
	}
	ctx := context.Background()
	d := dbtest.Open(t)
	seed(t, d)

	out := filepath.Join(t.TempDir(), "snap.db")
	res, err := SnapshotSQLite(ctx, d, out)
	if err != nil {
		t.Fatal(err)
	}
	if res.Bytes == 0 {
		t.Error("snapshot is empty")
	}
	if runtime.GOOS != "windows" {
		info, err := os.Stat(out)
		if err != nil {
			t.Fatal(err)
		}
		if got := info.Mode().Perm(); got != 0o600 {
			t.Fatalf("snapshot mode = %04o, want 0600", got)
		}
	}

	// The snapshot must be a complete database on its own, with no WAL sidecar
	// -- that is the entire reason this command exists.
	snap, err := db.Open(ctx, "sqlite", out)
	if err != nil {
		t.Fatalf("snapshot does not open as a database: %v", err)
	}
	defer snap.Close()
	var n int
	if err := snap.QueryRowContext(ctx, `SELECT count(*) FROM users`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Errorf("snapshot has %d users, want 1", n)
	}

	// Refusing to overwrite protects an existing backup from a repeated run.
	if _, err := SnapshotSQLite(ctx, d, out); err == nil {
		t.Error("snapshot overwrote an existing file")
	}
}

func TestBackupAdviceMatchesBackend(t *testing.T) {
	d := dbtest.Open(t)
	advice := BackupAdvice(d, "/data", "dsn")
	if advice == "" {
		t.Fatal("no advice produced")
	}
	if dbtest.IsPostgres() {
		if !strings.Contains(advice, "pg_dump") {
			t.Error("postgres advice does not mention pg_dump")
		}
	} else if !strings.Contains(advice, "fileyard backup") {
		t.Error("sqlite advice does not mention the snapshot command")
	}
}

func TestImportAcceptsBackupsFromBeforeTheEmailSetting(t *testing.T) {
	ctx := context.Background()
	src := dbtest.Open(t)
	if _, err := src.ExecContext(ctx, `INSERT INTO backup_profiles (id, name, kind, endpoint, key_enc, email_alerts, created_at)
		VALUES ('p', 'Offsite', 'rest', 'http://x', 'k', 0, 1)`); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if _, err := Export(ctx, src, &out); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		dump string
		want int
	}{
		{out.String(), 0},
		{regexp.MustCompile(`"email_alerts":\s*0,?`).ReplaceAllString(out.String(), ""), 1},
	} {
		dst := dbtest.Open(t)
		if _, err := Import(ctx, dst, strings.NewReader(tc.dump)); err != nil {
			t.Fatal(err)
		}
		var got int
		if err := dst.QueryRowContext(ctx, `SELECT email_alerts FROM backup_profiles`).Scan(&got); err != nil {
			t.Fatal(err)
		}
		if got != tc.want {
			t.Errorf("email_alerts = %d, want %d", got, tc.want)
		}
	}
}
