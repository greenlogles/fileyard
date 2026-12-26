package db

import (
	"context"
	"embed"
	"fmt"
	"io/fs"
	"os"
	"path"
	"sort"
	"strconv"
	"strings"
)

//go:embed migrations
var migrationFS embed.FS

type migration struct {
	version int
	name    string
	sql     string
}

// Migrate applies every migration newer than the recorded schema version.
// Migrations are append-only and never edited once committed, so the version
// number alone determines what has run.
func (d *DB) Migrate(ctx context.Context) error {
	// INTEGER is 32-bit in Postgres, and timestamps here are Unix milliseconds,
	// which passed 2^31 in 1970+24 days. SQLite's INTEGER is 64-bit so it never
	// noticed; Postgres rejects the insert outright.
	appliedAtType := "INTEGER"
	if d.driver == Postgres {
		appliedAtType = "BIGINT"
	}
	if _, err := d.ExecContext(ctx, `
		CREATE TABLE IF NOT EXISTS schema_migrations (
			version    INTEGER PRIMARY KEY,
			name       TEXT NOT NULL,
			applied_at `+appliedAtType+` NOT NULL
		)`); err != nil {
		return fmt.Errorf("create schema_migrations: %w", err)
	}

	applied, err := d.appliedVersions(ctx)
	if err != nil {
		return err
	}

	migrations, err := loadMigrations(string(d.driver))
	if err != nil {
		return err
	}

	has, known := 0, 0
	for v := range applied {
		has = max(has, v)
	}
	for _, m := range migrations {
		known = max(known, m.version)
	}
	if has > known {
		return d.newerSchemaError(has, known)
	}
	if has > 0 && has < known {
		saved, err := d.copyBeforeUpdate(ctx, has)
		if err != nil {
			return err
		}
		d.updated = &Update{From: has, To: known, Copy: saved}
	}

	for _, m := range migrations {
		if applied[m.version] {
			continue
		}
		// Each migration is its own transaction: a failure leaves the database
		// at the last good version rather than half-migrated.
		err := d.Tx(ctx, func(tx *Tx) error {
			for _, stmt := range splitStatements(m.sql) {
				if _, err := tx.ExecContext(ctx, stmt); err != nil {
					return fmt.Errorf("statement %q: %w", firstLine(stmt), err)
				}
			}
			_, err := tx.ExecContext(ctx,
				`INSERT INTO schema_migrations (version, name, applied_at) VALUES (?, ?, ?)`,
				m.version, m.name, Now())
			return err
		})
		if err != nil {
			return fmt.Errorf("migration %03d_%s: %w", m.version, m.name, err)
		}
	}
	return nil
}

func (d *DB) appliedVersions(ctx context.Context) (map[int]bool, error) {
	rows, err := d.QueryContext(ctx, `SELECT version FROM schema_migrations`)
	if err != nil {
		return nil, fmt.Errorf("read schema_migrations: %w", err)
	}
	defer rows.Close()

	applied := map[int]bool{}
	for rows.Next() {
		var v int
		if err := rows.Scan(&v); err != nil {
			return nil, fmt.Errorf("scan schema version: %w", err)
		}
		applied[v] = true
	}
	return applied, rows.Err()
}

// loadMigrations is a variable so tests can pose as another version.
var loadMigrations = embeddedMigrations

func embeddedMigrations(driver string) ([]migration, error) {
	dir := path.Join("migrations", driver)
	entries, err := fs.ReadDir(migrationFS, dir)
	if err != nil {
		return nil, fmt.Errorf("no migrations for driver %q: %w", driver, err)
	}

	var out []migration
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".sql") {
			continue
		}
		// Files are named NNN_description.sql.
		base := strings.TrimSuffix(e.Name(), ".sql")
		numStr, name, ok := strings.Cut(base, "_")
		if !ok {
			return nil, fmt.Errorf("migration %q is not named NNN_description.sql", e.Name())
		}
		version, err := strconv.Atoi(numStr)
		if err != nil {
			return nil, fmt.Errorf("migration %q has a non-numeric version: %w", e.Name(), err)
		}
		body, err := fs.ReadFile(migrationFS, path.Join(dir, e.Name()))
		if err != nil {
			return nil, fmt.Errorf("read migration %q: %w", e.Name(), err)
		}
		out = append(out, migration{version: version, name: name, sql: string(body)})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].version < out[j].version })

	for i := 1; i < len(out); i++ {
		if out[i].version == out[i-1].version {
			return nil, fmt.Errorf("duplicate migration version %d", out[i].version)
		}
	}
	return out, nil
}

// splitStatements breaks a migration file into individual statements.
//
// database/sql executes one statement per call, and CREATE TRIGGER bodies
// contain their own semicolons, so a naive Split(";") would cut them in half.
// Statements inside a BEGIN...END block are held together until the END.
func splitStatements(src string) []string {
	var (
		out       []string
		cur       strings.Builder
		inTrigger bool
	)
	flush := func() {
		if s := strings.TrimSpace(cur.String()); s != "" {
			out = append(out, s)
		}
		cur.Reset()
	}

	for _, line := range strings.Split(src, "\n") {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || strings.HasPrefix(trimmed, "--") {
			continue
		}
		cur.WriteString(line)
		cur.WriteString("\n")

		upper := strings.ToUpper(trimmed)
		switch {
		case strings.HasPrefix(upper, "CREATE TRIGGER"):
			inTrigger = true
		case inTrigger && strings.HasPrefix(upper, "END;"):
			inTrigger = false
			flush()
		case !inTrigger && strings.HasSuffix(trimmed, ";"):
			flush()
		}
	}
	flush()
	return out
}

func firstLine(s string) string {
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		s = s[:i]
	}
	if len(s) > 60 {
		s = s[:60] + "..."
	}
	return strings.TrimSpace(s)
}

func mkdirAll(dir string) error { return os.MkdirAll(dir, 0o750) }
