// Package dbtest opens databases for tests against whichever backend is being
// exercised.
//
// With FILEYARD_TEST_POSTGRES_DSN set, every test in the suite runs against a real
// Postgres in its own schema; otherwise it runs against a temporary SQLite file.
// The same tests then cover both backends, which is the only way a
// dual-dialect schema stays honest — a Postgres-only test file would drift the
// moment someone adds a query.
package dbtest

import (
	"context"
	"database/sql"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/greenlogles/fileyard/internal/db"
	_ "github.com/jackc/pgx/v5/stdlib"
)

// EnvDSN names the environment variable that switches the suite to Postgres.
const EnvDSN = "FILEYARD_TEST_POSTGRES_DSN"

var schemaSeq atomic.Int64

// Open returns a migrated database and registers its cleanup.
func Open(t *testing.T) *db.DB {
	t.Helper()
	ctx := context.Background()

	dsn := os.Getenv(EnvDSN)
	if dsn == "" {
		d, err := db.Open(ctx, "sqlite", filepath.Join(t.TempDir(), "test.db"))
		if err != nil {
			t.Fatalf("open sqlite: %v", err)
		}
		t.Cleanup(func() { d.Close() })
		return d
	}

	// Each test gets its own schema so tests can run in parallel and one
	// leaving rows behind cannot affect another.
	schema := fmt.Sprintf("fileyard_test_%d_%d", os.Getpid(), schemaSeq.Add(1))

	// A raw connection, not db.Open: db.Open runs migrations, and doing that in
	// the public schema from every parallel test is both pointless and a race
	// (Postgres CREATE TABLE IF NOT EXISTS is not concurrency-safe).
	admin, err := sql.Open("pgx", dsn)
	if err != nil {
		t.Fatalf("connect to postgres at %s: %v", redact(dsn), err)
	}
	if _, err := admin.ExecContext(ctx, "CREATE SCHEMA "+schema); err != nil {
		admin.Close()
		t.Fatalf("create schema: %v", err)
	}
	// pg_trgm lives in public and is shared by every test schema; creating it
	// concurrently races the same way, so it is serialized behind an advisory
	// lock rather than left to chance.
	if _, err := admin.ExecContext(ctx, `SELECT pg_advisory_lock(4242)`); err == nil {
		admin.ExecContext(ctx, `CREATE EXTENSION IF NOT EXISTS pg_trgm`)
		admin.ExecContext(ctx, `SELECT pg_advisory_unlock(4242)`)
	}
	admin.Close()

	scoped, err := withSearchPath(dsn, schema)
	if err != nil {
		t.Fatalf("build dsn: %v", err)
	}
	d, err := db.Open(ctx, "postgres", scoped)
	if err != nil {
		t.Fatalf("open postgres schema %s: %v", schema, err)
	}
	t.Cleanup(func() {
		d.Close()
		if cleaner, err := sql.Open("pgx", dsn); err == nil {
			cleaner.ExecContext(context.Background(), "DROP SCHEMA "+schema+" CASCADE")
			cleaner.Close()
		}
	})
	return d
}

// IsPostgres reports which backend the suite is running against, for the rare
// assertion that legitimately differs.
func IsPostgres() bool { return os.Getenv(EnvDSN) != "" }

func withSearchPath(dsn, schema string) (string, error) {
	u, err := url.Parse(dsn)
	if err != nil {
		return "", err
	}
	q := u.Query()
	// public stays on the path so the pg_trgm extension, created once in the
	// default schema, remains resolvable from the test schema.
	q.Set("search_path", schema+",public")
	u.RawQuery = q.Encode()
	return u.String(), nil
}

func redact(dsn string) string {
	if i := strings.Index(dsn, "@"); i > 0 {
		if j := strings.Index(dsn, "://"); j >= 0 && j+3 < i {
			return dsn[:j+3] + "***" + dsn[i:]
		}
	}
	return dsn
}
