package db

import (
	"context"
	"database/sql"
	"path/filepath"
	"testing"
)

func openTest(t *testing.T) *DB {
	t.Helper()
	d, err := Open(context.Background(), "sqlite", filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() { d.Close() })
	return d
}

func TestMigrateCreatesSchema(t *testing.T) {
	ctx := context.Background()
	d := openTest(t)

	want := []string{
		"users", "sessions", "invites", "spaces", "space_members", "grants",
		"public_links", "files", "files_fts", "trash", "uploads",
		"login_attempts", "audit_log", "notifications", "schema_migrations",
	}
	for _, table := range want {
		var name string
		err := d.QueryRowContext(ctx,
			`SELECT name FROM sqlite_master WHERE name = ?`, table).Scan(&name)
		if err != nil {
			t.Errorf("table %q missing after migrate: %v", table, err)
		}
	}
}

func TestMigrateIsIdempotent(t *testing.T) {
	ctx := context.Background()
	d := openTest(t)

	// Count what the first Open applied rather than hardcoding a number, so
	// adding a migration does not break this test.
	var before int
	if err := d.QueryRowContext(ctx, `SELECT count(*) FROM schema_migrations`).Scan(&before); err != nil {
		t.Fatal(err)
	}
	if before == 0 {
		t.Fatal("no migrations were applied at all")
	}

	// Running again must be a no-op, not a duplicate-table error.
	if err := d.Migrate(ctx); err != nil {
		t.Fatalf("second Migrate: %v", err)
	}
	var after int
	if err := d.QueryRowContext(ctx, `SELECT count(*) FROM schema_migrations`).Scan(&after); err != nil {
		t.Fatal(err)
	}
	if after != before {
		t.Errorf("re-running migrations changed the applied count from %d to %d", before, after)
	}
}

// The FTS triggers are the part most likely to break silently: an external
// content FTS5 table does not update itself, and a missed trigger means search
// quietly returns stale or empty results.
func TestFTSTriggersTrackFiles(t *testing.T) {
	ctx := context.Background()
	d := openTest(t)
	seedSpace(t, d)

	insert := func(id, path, name string) {
		t.Helper()
		_, err := d.ExecContext(ctx, `
			INSERT INTO files (id, space_id, path, parent, name, name_lower, mtime, indexed_at)
			VALUES (?, 'sp1', ?, '', ?, lower(?), 0, 0)`, id, path, name, name)
		if err != nil {
			t.Fatalf("insert %s: %v", path, err)
		}
	}
	search := func(q string) []string {
		t.Helper()
		rows, err := d.QueryContext(ctx,
			`SELECT f.path FROM files_fts JOIN files f ON f.rowid = files_fts.rowid
			 WHERE files_fts MATCH ? ORDER BY f.path`, q)
		if err != nil {
			t.Fatalf("search %q: %v", q, err)
		}
		defer rows.Close()
		var out []string
		for rows.Next() {
			var p string
			if err := rows.Scan(&p); err != nil {
				t.Fatal(err)
			}
			out = append(out, p)
		}
		return out
	}

	insert("f1", "Docs/tax return 2026.pdf", "tax return 2026.pdf")
	insert("f2", "Photos/café menu.jpg", "café menu.jpg")

	if got := search("tax"); len(got) != 1 || got[0] != "Docs/tax return 2026.pdf" {
		t.Errorf("after insert, search(tax) = %v", got)
	}
	// remove_diacritics 2 is why an unaccented query finds an accented name.
	if got := search("cafe"); len(got) != 1 {
		t.Errorf("search(cafe) = %v, want the café file", got)
	}
	// Prefix search is what the UI's type-ahead will issue.
	if got := search("ret*"); len(got) != 1 {
		t.Errorf("search(ret*) = %v, want 1 hit", got)
	}

	// Update must reindex, not leave the old term searchable.
	if _, err := d.ExecContext(ctx,
		`UPDATE files SET path = 'Docs/invoice.pdf', name = 'invoice.pdf', name_lower = 'invoice.pdf' WHERE id = 'f1'`); err != nil {
		t.Fatal(err)
	}
	if got := search("tax"); len(got) != 0 {
		t.Errorf("after rename, search(tax) = %v, want no hits", got)
	}
	if got := search("invoice"); len(got) != 1 {
		t.Errorf("after rename, search(invoice) = %v, want 1 hit", got)
	}

	// Delete must remove it from the index.
	if _, err := d.ExecContext(ctx, `DELETE FROM files WHERE id = 'f1'`); err != nil {
		t.Fatal(err)
	}
	if got := search("invoice"); len(got) != 0 {
		t.Errorf("after delete, search(invoice) = %v, want no hits", got)
	}
}

func TestForeignKeysCascade(t *testing.T) {
	ctx := context.Background()
	d := openTest(t)
	seedSpace(t, d)

	_, err := d.ExecContext(ctx, `
		INSERT INTO files (id, space_id, path, parent, name, name_lower, mtime, indexed_at)
		VALUES ('f1', 'sp1', 'a.txt', '', 'a.txt', 'a.txt', 0, 0)`)
	if err != nil {
		t.Fatal(err)
	}

	// Deleting a space must take its indexed files with it, or a rescan would
	// resurrect entries for a space that no longer exists.
	if _, err := d.ExecContext(ctx, `DELETE FROM spaces WHERE id = 'sp1'`); err != nil {
		t.Fatal(err)
	}
	var n int
	if err := d.QueryRowContext(ctx, `SELECT count(*) FROM files WHERE space_id = 'sp1'`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 0 {
		t.Errorf("%d files survived their space being deleted; foreign_keys is not enforcing", n)
	}
}

func TestUniqueConstraints(t *testing.T) {
	ctx := context.Background()
	d := openTest(t)
	seedSpace(t, d)

	// Two files at the same path in one space would make (space_id, path) an
	// ambiguous identity, which every share and grant depends on.
	ins := `INSERT INTO files (id, space_id, path, parent, name, name_lower, mtime, indexed_at)
	        VALUES (?, 'sp1', 'dup.txt', '', 'dup.txt', 'dup.txt', 0, 0)`
	if _, err := d.ExecContext(ctx, ins, "f1"); err != nil {
		t.Fatal(err)
	}
	if _, err := d.ExecContext(ctx, ins, "f2"); err == nil {
		t.Error("duplicate (space_id, path) was accepted, want a unique violation")
	}

	// Email uniqueness is case-insensitive via email_lower.
	insUser := `INSERT INTO users (id, email, email_lower, password_hash, created_at, updated_at)
	            VALUES (?, ?, lower(?), 'x', 0, 0)`
	if _, err := d.ExecContext(ctx, insUser, "u2", "Alice@Example.com", "Alice@Example.com"); err == nil {
		t.Error("duplicate email differing only in case was accepted")
	}
}

func TestTxRollsBack(t *testing.T) {
	ctx := context.Background()
	d := openTest(t)
	seedSpace(t, d)

	wantErr := sql.ErrNoRows
	err := d.Tx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `UPDATE spaces SET name = 'changed' WHERE id = 'sp1'`); err != nil {
			return err
		}
		return wantErr
	})
	if err != wantErr {
		t.Fatalf("Tx returned %v, want the callback's error", err)
	}

	var name string
	if err := d.QueryRowContext(ctx, `SELECT name FROM spaces WHERE id = 'sp1'`).Scan(&name); err != nil {
		t.Fatal(err)
	}
	if name == "changed" {
		t.Error("Tx committed despite the callback returning an error")
	}
}

func TestSplitStatementsKeepsTriggersIntact(t *testing.T) {
	src := `
CREATE TABLE t (a INTEGER);
-- a comment with a ; semicolon in it
CREATE TRIGGER trg AFTER INSERT ON t BEGIN
    INSERT INTO other (x) VALUES (new.a);
    INSERT INTO other (x) VALUES (new.a);
END;
CREATE INDEX i ON t (a);
`
	got := splitStatements(src)
	if len(got) != 3 {
		t.Fatalf("split into %d statements, want 3:\n%q", len(got), got)
	}
	// The trigger body must arrive whole; splitting on ";" would cut it in two
	// and every migration containing a trigger would fail.
	if !contains(got[1], "END;") || !contains(got[1], "CREATE TRIGGER") {
		t.Errorf("trigger statement was split apart:\n%s", got[1])
	}
}

func contains(s, sub string) bool {
	return len(s) >= len(sub) && (func() bool {
		for i := 0; i+len(sub) <= len(s); i++ {
			if s[i:i+len(sub)] == sub {
				return true
			}
		}
		return false
	})()
}

func seedSpace(t *testing.T, d *DB) {
	t.Helper()
	ctx := context.Background()
	if _, err := d.ExecContext(ctx, `
		INSERT INTO users (id, email, email_lower, password_hash, created_at, updated_at)
		VALUES ('u1', 'alice@example.com', 'alice@example.com', 'x', 0, 0)`); err != nil {
		t.Fatal(err)
	}
	if _, err := d.ExecContext(ctx, `
		INSERT INTO spaces (id, slug, name, owner_id, is_personal, created_at, updated_at)
		VALUES ('sp1', 'alice-a7f3', 'Alice', 'u1', 1, 0, 0)`); err != nil {
		t.Fatal(err)
	}
}

func TestPostgresIsRejectedClearly(t *testing.T) {
	// The compose file advertises a postgres profile but no postgres migrations
	// exist. Failing at Open with an explicit message beats connecting fine and
	// then erroring on every query with "no such table".
	_, err := Open(context.Background(), "postgres", "postgres://x/y")
	if err == nil {
		t.Fatal("postgres Open succeeded, but no postgres migrations exist")
	}
	if !contains(err.Error(), "not implemented") {
		t.Errorf("error should say postgres is unimplemented, got: %v", err)
	}
}
