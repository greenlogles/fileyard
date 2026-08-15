// Package db opens the database, applies migrations, and hides the differences
// between SQLite and Postgres from every caller.
//
// Queries are written once, in SQLite's `?` placeholder style; the Postgres
// driver rewrites them on the way through (see rebind.go). Callers use *db.DB
// and *db.Tx rather than *sql.DB and *sql.Tx so that rewriting cannot be
// bypassed by accident.
package db

import (
	"context"
	"database/sql"
	"fmt"
	"path/filepath"
	"runtime"
	"time"

	_ "github.com/jackc/pgx/v5/stdlib"
	_ "modernc.org/sqlite"
)

type Driver string

const (
	SQLite   Driver = "sqlite"
	Postgres Driver = "postgres"
)

type DB struct {
	*sql.DB
	driver Driver
}

func (d *DB) Driver() Driver   { return d.driver }
func (d *DB) IsPostgres() bool { return d.driver == Postgres }
func (d *DB) rewrite(q string) string {
	if d.driver == Postgres {
		return rebind(q)
	}
	return q
}

// These shadow the embedded *sql.DB methods so every query is rewritten. Do not
// reach for d.DB directly unless the statement has no placeholders.
func (d *DB) ExecContext(ctx context.Context, q string, args ...any) (sql.Result, error) {
	return d.DB.ExecContext(ctx, d.rewrite(q), args...)
}

func (d *DB) QueryContext(ctx context.Context, q string, args ...any) (*sql.Rows, error) {
	return d.DB.QueryContext(ctx, d.rewrite(q), args...)
}

func (d *DB) QueryRowContext(ctx context.Context, q string, args ...any) *sql.Row {
	return d.DB.QueryRowContext(ctx, d.rewrite(q), args...)
}

// Tx is a transaction that rewrites placeholders the same way DB does.
type Tx struct {
	tx *sql.Tx
	db *DB
}

func (t *Tx) ExecContext(ctx context.Context, q string, args ...any) (sql.Result, error) {
	return t.tx.ExecContext(ctx, t.db.rewrite(q), args...)
}

func (t *Tx) QueryContext(ctx context.Context, q string, args ...any) (*sql.Rows, error) {
	return t.tx.QueryContext(ctx, t.db.rewrite(q), args...)
}

func (t *Tx) QueryRowContext(ctx context.Context, q string, args ...any) *sql.Row {
	return t.tx.QueryRowContext(ctx, t.db.rewrite(q), args...)
}

// PrepareContext rewrites once, at prepare time, so the returned statement can
// be executed in a loop without paying for it again.
func (t *Tx) PrepareContext(ctx context.Context, q string) (*sql.Stmt, error) {
	return t.tx.PrepareContext(ctx, t.db.rewrite(q))
}

// Open connects, applies pragmas or session settings, and migrates.
func Open(ctx context.Context, driver, dsn string) (*DB, error) {
	switch Driver(driver) {
	case SQLite:
		return openSQLite(ctx, dsn)
	case Postgres:
		return openPostgres(ctx, dsn)
	default:
		return nil, fmt.Errorf("unknown database driver %q: want sqlite or postgres", driver)
	}
}

func openSQLite(ctx context.Context, dsn string) (*DB, error) {
	if dsn == "" {
		return nil, fmt.Errorf("sqlite dsn must not be empty")
	}
	if dir := filepath.Dir(dsn); dir != "" && dir != "." {
		if err := mkdirAll(dir); err != nil {
			return nil, fmt.Errorf("create database directory %q: %w", dir, err)
		}
	}

	sqlDB, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, fmt.Errorf("open sqlite %q: %w", dsn, err)
	}

	// SQLite permits one writer at a time. More than one open write connection
	// produces SQLITE_BUSY under load no matter how generous the timeout, so the
	// pool is capped at a single connection and writes serialize in Go instead
	// of in the driver.
	sqlDB.SetMaxOpenConns(1)
	sqlDB.SetMaxIdleConns(1)
	sqlDB.SetConnMaxLifetime(0)

	pragmas := []string{
		// WAL lets readers proceed during a write and survives crashes better
		// than the rollback journal.
		"PRAGMA journal_mode = WAL",
		// NORMAL fsyncs at checkpoints rather than every commit. The durability
		// that matters here is for file bytes, which storage.Local fsyncs
		// directly; losing the last few index rows is recoverable by a rescan.
		"PRAGMA synchronous = NORMAL",
		"PRAGMA foreign_keys = ON",
		"PRAGMA busy_timeout = 5000",
		"PRAGMA temp_store = MEMORY",
		// ~64 MB of page cache. Enough to keep the file index hot on a homelab
		// tree without competing with everything else on a shared box.
		"PRAGMA cache_size = -64000",
	}
	for _, p := range pragmas {
		if _, err := sqlDB.ExecContext(ctx, p); err != nil {
			sqlDB.Close()
			return nil, fmt.Errorf("apply %q: %w", p, err)
		}
	}

	d := &DB{DB: sqlDB, driver: SQLite}
	if err := d.Migrate(ctx); err != nil {
		sqlDB.Close()
		return nil, err
	}
	return d, nil
}

func openPostgres(ctx context.Context, dsn string) (*DB, error) {
	if dsn == "" {
		return nil, fmt.Errorf("db-dsn is required when db-driver is postgres")
	}

	sqlDB, err := sql.Open("pgx", dsn)
	if err != nil {
		return nil, fmt.Errorf("open postgres: %w", err)
	}

	// Sized for a homelab box running many other things, not an enterprise
	// server. Each Postgres connection costs a backend process and several MB;
	// an unbounded pool is a good way to exhaust a small machine's memory or
	// hit max_connections and take the whole database down. A file server is
	// not query-bound, so a modest pool is ample.
	maxConns := runtime.GOMAXPROCS(0) * 2
	if maxConns < 4 {
		maxConns = 4
	}
	if maxConns > 16 {
		maxConns = 16
	}
	sqlDB.SetMaxOpenConns(maxConns)
	sqlDB.SetMaxIdleConns(maxConns / 2)
	// Recycled hourly so a connection cannot sit behind a stale server-side
	// state or a silently dropped NAT mapping forever.
	sqlDB.SetConnMaxLifetime(time.Hour)
	sqlDB.SetConnMaxIdleTime(10 * time.Minute)

	pingCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	if err := sqlDB.PingContext(pingCtx); err != nil {
		sqlDB.Close()
		return nil, fmt.Errorf("connect to postgres: %w", err)
	}

	d := &DB{DB: sqlDB, driver: Postgres}
	if err := d.Migrate(ctx); err != nil {
		sqlDB.Close()
		return nil, err
	}
	return d, nil
}

// Tx runs fn inside a transaction, rolling back on error or panic.
func (d *DB) Tx(ctx context.Context, fn func(*Tx) error) error {
	tx, err := d.DB.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin transaction: %w", err)
	}
	defer func() {
		if p := recover(); p != nil {
			tx.Rollback()
			panic(p)
		}
	}()
	if err := fn(&Tx{tx: tx, db: d}); err != nil {
		if rbErr := tx.Rollback(); rbErr != nil && rbErr != sql.ErrTxDone {
			return fmt.Errorf("%w (rollback also failed: %v)", err, rbErr)
		}
		return err
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit: %w", err)
	}
	return nil
}

// Now returns the current time in the integer form every timestamp column uses:
// Unix milliseconds. Stored as an integer rather than a timestamp type so range
// scans, ordering, and Go scanning behave identically on both backends.
func Now() int64 { return time.Now().UnixMilli() }

// ToTime converts a stored timestamp back to a time.Time.
func ToTime(ms int64) time.Time { return time.UnixMilli(ms) }
