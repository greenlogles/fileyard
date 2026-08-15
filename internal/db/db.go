// Package db opens the database and applies migrations.
//
// SQLite is the default and the only backend implemented today. The Postgres
// driver is wired up but has no migrations yet, so Open rejects it rather than
// failing later with a confusing SQL error.
package db

import (
	"context"
	"database/sql"
	"fmt"
	"path/filepath"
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

func (d *DB) Driver() Driver { return d.driver }

// Open connects, applies pragmas, and migrates to the latest schema.
func Open(ctx context.Context, driver, dsn string) (*DB, error) {
	switch Driver(driver) {
	case SQLite:
		return openSQLite(ctx, dsn)
	case Postgres:
		// Refuse early and explicitly. The compose file advertises a postgres
		// profile, but no postgres migrations exist yet, so connecting would
		// succeed and then every query would fail on a missing table.
		return nil, fmt.Errorf("postgres is not implemented yet: only the sqlite driver has migrations (see SCOPE.md)")
	default:
		return nil, fmt.Errorf("unknown database driver %q", driver)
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
	// of in the driver. Reads are cheap enough that this is not the bottleneck
	// for a homelab-sized install.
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

// Tx runs fn inside a transaction, rolling back on error or panic.
func (d *DB) Tx(ctx context.Context, fn func(*sql.Tx) error) error {
	tx, err := d.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin transaction: %w", err)
	}
	defer func() {
		if p := recover(); p != nil {
			tx.Rollback()
			panic(p)
		}
	}()
	if err := fn(tx); err != nil {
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
// Unix milliseconds. Stored as an integer rather than a string so range scans
// and index ordering behave the same on SQLite and Postgres.
func Now() int64 { return time.Now().UnixMilli() }

// ToTime converts a stored timestamp back to a time.Time.
func ToTime(ms int64) time.Time { return time.UnixMilli(ms) }
