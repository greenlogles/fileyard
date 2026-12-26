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
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
	_ "github.com/jackc/pgx/v5/stdlib"
	"modernc.org/sqlite"
	sqlitelib "modernc.org/sqlite/lib"
)

type Driver string

const (
	SQLite   Driver = "sqlite"
	Postgres Driver = "postgres"
)

type DB struct {
	*sql.DB
	driver Driver

	// read is a second SQLite pool, opened read-only, that reads go to.
	//
	// SQLite allows one writer, so the write handle is capped at a single
	// connection -- but that cap applied to reads as well, and a read shares
	// the connection a write transaction is holding. A scan's commit therefore
	// blocked every query in the process, session validation included, so the
	// whole application stalled for as long as the transaction ran. Measured at
	// 2.0s against 6ms on Postgres for the same test.
	//
	// WAL is what makes the split safe: readers see the last committed snapshot
	// and never block on the writer, so read-your-own-writes still holds across
	// the two handles as long as the read starts after the commit -- which it
	// does, since the writing call has returned by then.
	//
	// Nil on Postgres, whose pool already serves concurrent readers.
	read *sql.DB

	// path is the SQLite file, empty for anything else.
	path    string
	updated *Update
}

func (d *DB) Driver() Driver   { return d.driver }
func (d *DB) IsPostgres() bool { return d.driver == Postgres }
func (d *DB) rewrite(q string) string {
	if d.driver == Postgres {
		return rebind(q)
	}
	return q
}

// reader returns the handle queries should use.
func (d *DB) reader() *sql.DB {
	if d.read != nil {
		return d.read
	}
	return d.DB
}

// These shadow the embedded *sql.DB methods so every query is rewritten. Do not
// reach for d.DB directly unless the statement has no placeholders.
//
// Exec goes to the write handle; Query and QueryRow go to the read pool. A
// statement that writes must therefore never be sent through Query -- on SQLite
// the read pool is opened read-only and will refuse it, which is the point:
// the mistake fails loudly rather than deadlocking.
func (d *DB) ExecContext(ctx context.Context, q string, args ...any) (sql.Result, error) {
	return d.DB.ExecContext(ctx, d.rewrite(q), args...)
}

func (d *DB) QueryContext(ctx context.Context, q string, args ...any) (*sql.Rows, error) {
	return d.reader().QueryContext(ctx, d.rewrite(q), args...)
}

func (d *DB) QueryRowContext(ctx context.Context, q string, args ...any) *sql.Row {
	return d.reader().QueryRowContext(ctx, d.rewrite(q), args...)
}

// Close shuts both handles.
func (d *DB) Close() error {
	var firstErr error
	if d.read != nil {
		if err := d.read.Close(); err != nil {
			firstErr = err
		}
	}
	if err := d.DB.Close(); err != nil && firstErr == nil {
		firstErr = err
	}
	return firstErr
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
	databasePath, onDisk, err := sqliteFilePath(dsn)
	if err != nil {
		return nil, err
	}
	if onDisk {
		if dir := filepath.Dir(databasePath); dir != "" && dir != "." {
			if err := mkdirAll(dir); err != nil {
				return nil, fmt.Errorf("create database directory %q: %w", dir, err)
			}
		}
		// SQLite otherwise creates the database according to the process umask,
		// commonly 0644. It contains password/token hashes and encrypted identity
		// secrets, so create it privately and tighten an existing installation too.
		f, err := os.OpenFile(databasePath, os.O_CREATE|os.O_RDWR, 0o600)
		if err != nil {
			return nil, fmt.Errorf("prepare sqlite database %q: %w", databasePath, err)
		}
		if err := f.Close(); err != nil {
			return nil, fmt.Errorf("close sqlite database %q: %w", databasePath, err)
		}
		if err := os.Chmod(databasePath, 0o600); err != nil {
			return nil, fmt.Errorf("secure sqlite database %q: %w", databasePath, err)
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

	d := &DB{DB: sqlDB, driver: SQLite, path: databasePath}
	// Migrate on the write handle before the read pool exists: a reader opened
	// against a database with no tables would be useless, and read-only mode
	// cannot create them.
	if err := d.Migrate(ctx); err != nil {
		sqlDB.Close()
		return nil, err
	}
	if onDisk {
		for _, file := range []string{databasePath, databasePath + "-wal", databasePath + "-shm"} {
			if err := os.Chmod(file, 0o600); err != nil && !errors.Is(err, os.ErrNotExist) {
				sqlDB.Close()
				return nil, fmt.Errorf("secure sqlite file %q: %w", file, err)
			}
		}
	}

	// Failing here is a startup error rather than a silent fall back to the
	// write handle. Nothing about correctness depends on the read pool, but the
	// writer has just opened the same file successfully, so a failure means
	// something real -- and degrading quietly would hide the stall this exists
	// to remove until someone measured it again.
	readDB, err := openSQLiteReadPool(ctx, dsn)
	if err != nil {
		sqlDB.Close()
		return nil, err
	}
	d.read = readDB
	return d, nil
}

// sqliteFilePath resolves the filesystem path represented by the SQLite DSN.
// In-memory databases have no permissions to tighten.
func sqliteFilePath(dsn string) (string, bool, error) {
	if dsn == ":memory:" {
		return "", false, nil
	}
	if !strings.HasPrefix(dsn, "file:") {
		return dsn, true, nil
	}
	u, err := url.Parse(dsn)
	if err != nil {
		return "", false, fmt.Errorf("parse sqlite dsn: %w", err)
	}
	if strings.EqualFold(u.Query().Get("mode"), "memory") {
		return "", false, nil
	}
	p := u.Path
	if p == "" {
		p, err = url.PathUnescape(u.Opaque)
		if err != nil {
			return "", false, fmt.Errorf("parse sqlite path: %w", err)
		}
	}
	if p == "" || p == ":memory:" {
		return "", false, nil
	}
	return filepath.FromSlash(p), true, nil
}

// openSQLiteReadPool opens the read-only companion handle.
//
// Pragmas go in the DSN rather than through ExecContext, because a pragma
// applies to the connection that executed it and a pool opens connections
// lazily. Setting them with a statement here would configure whichever
// connection happened to serve it and silently leave the rest at their
// defaults -- which is survivable for cache_size and not for busy_timeout.
func openSQLiteReadPool(ctx context.Context, dsn string) (*sql.DB, error) {
	readDSN := readOnlyDSN(dsn)
	readDB, err := sql.Open("sqlite", readDSN)
	if err != nil {
		return nil, fmt.Errorf("open sqlite read pool: %w", err)
	}

	// Modest: these are reads against a memory-mapped file on a homelab box,
	// and each connection carries its own page cache.
	maxConns := runtime.GOMAXPROCS(0)
	if maxConns < 2 {
		maxConns = 2
	}
	if maxConns > 8 {
		maxConns = 8
	}
	readDB.SetMaxOpenConns(maxConns)
	readDB.SetMaxIdleConns(maxConns)
	readDB.SetConnMaxLifetime(0)

	if err := readDB.PingContext(ctx); err != nil {
		readDB.Close()
		return nil, fmt.Errorf("open sqlite read pool: %w", err)
	}
	return readDB, nil
}

// readOnlyDSN turns a SQLite DSN into a read-only one carrying the pragmas each
// connection needs.
//
// mode=ro is not only an optimization: it makes the read pool structurally
// incapable of taking the write lock, so a write accidentally routed through
// Query fails with a clear error instead of contending with the real writer.
func readOnlyDSN(dsn string) string {
	params := "mode=ro" +
		"&_pragma=busy_timeout(5000)" +
		"&_pragma=foreign_keys(1)" +
		"&_pragma=temp_store(2)" +
		"&_pragma=cache_size(-16000)"

	if strings.HasPrefix(dsn, "file:") {
		if strings.Contains(dsn, "?") {
			return dsn + "&" + params
		}
		return dsn + "?" + params
	}
	// A bare path. Percent-encode it into a file: URI so a path containing a
	// '?' or '#' cannot be read as the start of the query string.
	return "file:" + (&url.URL{Path: dsn}).EscapedPath() + "?" + params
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

// IsFull reports whether the database could not grow because its disk is full.
func IsFull(err error) bool {
	var lite *sqlite.Error
	if errors.As(err, &lite) {
		return lite.Code()&0xff == sqlitelib.SQLITE_FULL
	}
	var pg *pgconn.PgError
	return errors.As(err, &pg) && pg.Code == "53100"
}

// Now returns the current time in the integer form every timestamp column uses:
// Unix milliseconds. Stored as an integer rather than a timestamp type so range
// scans, ordering, and Go scanning behave identically on both backends.
func Now() int64 { return time.Now().UnixMilli() }

// ToTime converts a stored timestamp back to a time.Time.
func ToTime(ms int64) time.Time { return time.UnixMilli(ms) }
