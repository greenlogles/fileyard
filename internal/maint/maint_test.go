package maint

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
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
	delete(old, "loginAllowlist")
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

// Every table and column is either dumped or excluded with a reason. Second
// factors, single sign-on links and S3 settings were once simply missing.
func TestDumpAccountsForTheWholeSchema(t *testing.T) {
	ctx := context.Background()
	d := dbtest.Open(t)
	query := `SELECT name FROM sqlite_master WHERE type = 'table'`
	if dbtest.IsPostgres() {
		query = `SELECT table_name FROM information_schema.tables WHERE table_schema = current_schema()`
	}
	rows, err := d.QueryContext(ctx, query)
	if err != nil {
		t.Fatal(err)
	}
	tables := map[string]bool{}
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			t.Fatal(err)
		}
		if !strings.HasPrefix(name, "sqlite_") && !strings.Contains(name, "_fts") {
			tables[name] = true
		}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if !tables["users"] {
		t.Fatal("the schema query found no users table")
	}

	dumped := map[string][]string{}
	for _, spec := range tableSpecs() {
		dumped[spec.name] = spec.columns
	}
	for table := range tables {
		columns, ok := dumped[table]
		if !ok {
			if notDumped[table] == "" {
				t.Errorf("table %s is neither dumped nor listed in notDumped", table)
			}
			continue
		}
		r, err := d.QueryContext(ctx, `SELECT * FROM `+table+` LIMIT 0`)
		if err != nil {
			t.Fatal(err)
		}
		actual, err := r.Columns()
		r.Close()
		if err != nil {
			t.Fatal(err)
		}
		for _, c := range actual {
			if !slices.Contains(columns, c) && notDumped[table+"."+c] == "" {
				t.Errorf("column %s.%s is neither dumped nor listed in notDumped", table, c)
			}
		}
	}
	for name := range notDumped {
		if table, _, _ := strings.Cut(name, "."); !tables[table] {
			t.Errorf("notDumped names %s, which does not exist", name)
		}
	}
}

func seedSecurityAndStorage(t *testing.T, d *db.DB) {
	t.Helper()
	for _, q := range []string{
		`UPDATE users SET must_change_password = 1`,
		`INSERT INTO user_2fa (user_id, method, totp_secret, last_counter, confirmed_at, created_at) VALUES ('u1', 'totp', 'sealed', 59000000, 1, 1)`,
		`INSERT INTO recovery_codes (id, user_id, code_hash, created_at) VALUES ('r1', 'u1', 'h', 1)`,
		`INSERT INTO oidc_identities (issuer, subject, user_id, created_at) VALUES ('https://idp', 's', 'u1', 1)`,
		`INSERT INTO settings (key, value, updated_at, updated_by) VALUES ('rescan-interval', '1h', 1, 'u1')`,
		`DELETE FROM login_allowlist`,
		`INSERT INTO login_allowlist (cidr, created_at) VALUES ('203.0.113.0/24', 1700000000000)`,
		`INSERT INTO invites (id, token_hash, email, created_by, created_at, expires_at) VALUES ('i1', 'h', 'n@b.com', 'u1', 1, 2)`,
		`INSERT INTO invite_shares (id, invite_id, space_id, role, created_by) VALUES ('is1', 'i1', 'sp1', 'viewer', 'u1')`,
		`INSERT INTO email_verifications (id, user_id, token_hash, created_at, expires_at) VALUES ('v1', 'u1', 'h', 1, 2)`,
		`INSERT INTO spaces (id, slug, name, owner_id, created_at, updated_at, versioning, backend, s3_bucket, s3_secret_key, s3_path_style)
			VALUES ('s3', 'bucket', 'Bucket', 'u1', 1, 1, 0, 's3', 'photos', 'sealed-s3', 0)`,
		`INSERT INTO spaces (id, slug, name, owner_id, created_at, updated_at, origin, disk_path, attach_entry, missing_since)
			VALUES ('at', 'nas', 'NAS', 'u1', 1, 1, 'discovered', '/shares/nas', '/shares/*', 5)`,
		`INSERT INTO file_versions (id, space_id, path, rel_path, size, created_at, created_by) VALUES ('fv1', 'sp1', 'a.txt', 'versions/a', 3, 1, 'u1')`,
	} {
		if _, err := d.ExecContext(context.Background(), q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
}

func TestRoundTripKeepsSecurityAndStorage(t *testing.T) {
	ctx := context.Background()
	src, dst := dbtest.Open(t), dbtest.Open(t)
	seed(t, src)
	seedSecurityAndStorage(t, src)

	var first, second bytes.Buffer
	if _, err := Export(ctx, src, &first); err != nil {
		t.Fatal(err)
	}
	res, err := Import(ctx, dst, bytes.NewReader(first.Bytes()))
	if err != nil {
		t.Fatal(err)
	}
	if res.Incomplete {
		t.Error("a current dump is reported as incomplete")
	}
	if _, err := Export(ctx, dst, &second); err != nil {
		t.Fatal(err)
	}
	created := regexp.MustCompile(`"createdAt": "[^"]*"`)
	if a, b := created.ReplaceAllString(first.String(), ""), created.ReplaceAllString(second.String(), ""); a != b {
		t.Errorf("exporting the imported database gives a different dump:\n%s\n---\n%s", a, b)
	}

	for query, want := range map[string]string{
		`SELECT method || totp_secret FROM user_2fa`:                               "totpsealed",
		`SELECT code_hash FROM recovery_codes`:                                     "h",
		`SELECT user_id FROM oidc_identities`:                                      "u1",
		`SELECT value FROM settings`:                                               "1h",
		`SELECT cidr FROM login_allowlist`:                                         "203.0.113.0/24",
		`SELECT must_change_password FROM users`:                                   "1",
		`SELECT backend || s3_bucket || s3_secret_key FROM spaces WHERE id = 's3'`: "s3photossealed-s3",
		`SELECT s3_path_style FROM spaces WHERE id = 's3'`:                         "0",
		`SELECT origin || disk_path || attach_entry FROM spaces WHERE id = 'at'`:   "discovered/shares/nas/shares/*",
		`SELECT COALESCE(missing_since, 0) FROM spaces WHERE id = 'at'`:            "0",
		`SELECT rel_path FROM file_versions`:                                       "versions/a",
		`SELECT role FROM invite_shares`:                                           "viewer",
		`SELECT count(*) FROM email_verifications`:                                 "1",
	} {
		var got string
		if err := dst.QueryRowContext(ctx, query).Scan(&got); err != nil || got != want {
			t.Errorf("%s = %q (%v), want %q", query, got, err, want)
		}
	}
}

// A version 2 dump has none of the newer columns, and they are NOT NULL.
func TestImportAcceptsVersionTwoAndSaysItIsIncomplete(t *testing.T) {
	ctx := context.Background()
	d := dbtest.Open(t)
	dump := `{"version": 2,
		"users": [{"id": "u1", "email": "a@b.com", "email_lower": "a@b.com", "display_name": "A", "password_hash": "h",
			"is_admin": 1, "disabled": 0, "created_at": 1, "updated_at": 1, "quota_bytes": 0, "email_verify_pending": 0}],
		"spaces": [{"id": "s1", "slug": "a", "name": "A", "owner_id": "u1", "is_personal": 1, "created_at": 1, "updated_at": 1, "scanned_at": null}]}`
	res, err := Import(ctx, d, strings.NewReader(dump))
	if err != nil {
		t.Fatal(err)
	}
	if !res.Incomplete {
		t.Error("an old dump is not reported as incomplete")
	}
	var backend, origin string
	if err := d.QueryRowContext(ctx, `SELECT backend, origin FROM spaces`).Scan(&backend, &origin); err != nil {
		t.Fatal(err)
	}
	if backend != "local" || origin != "created" {
		t.Errorf("space imported as %s/%s, want local/created", backend, origin)
	}
}
