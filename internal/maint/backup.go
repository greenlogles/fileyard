// Package maint implements the offline maintenance commands: producing a
// consistent database snapshot for backup, and exporting or importing accounts
// and sharing state.
//
// These serve people who back up with their own tools. Files are a plain
// mirrored tree, so restic, borg, kopia, rclone, rsync, and zfs send already
// work on them with no integration at all. Scheduled backups from the admin
// panel are internal/backup, which runs restic rather than reimplementing it.
//
// What those tools *cannot* do correctly is copy a live SQLite database. With
// WAL enabled, fileyard.db on disk is not self-contained: recent commits live in
// fileyard.db-wal, and copying the three files at different instants yields a
// torn database that may not open. That gap is what this package fills.
package maint

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/greenlogles/fileyard/internal/db"
)

// SnapshotResult describes what a backup produced.
type SnapshotResult struct {
	Path  string
	Bytes int64
	Took  time.Duration
}

// SnapshotSQLite writes a standalone, internally consistent copy of the
// database to out, using VACUUM INTO.
//
// VACUUM INTO runs against a live database and produces a fully checkpointed
// file with no WAL sidecar, so the result is a single file safe to hand to any
// backup tool. It is also compacted, which usually makes it smaller than the
// original.
//
// The server can keep serving while this runs; the snapshot reflects a single
// point in time.
func SnapshotSQLite(ctx context.Context, d *db.DB, out string) (*SnapshotResult, error) {
	if d.Driver() != db.SQLite {
		return nil, fmt.Errorf("snapshot is for sqlite; this install uses %s (see BackupAdvice)", d.Driver())
	}

	abs, err := filepath.Abs(out)
	if err != nil {
		return nil, fmt.Errorf("resolve %q: %w", out, err)
	}
	if err := os.MkdirAll(filepath.Dir(abs), 0o750); err != nil {
		return nil, fmt.Errorf("create output directory: %w", err)
	}
	// VACUUM INTO refuses to overwrite, which is the safer behaviour; make the
	// failure legible rather than letting SQLite's message surface raw.
	if _, err := os.Stat(abs); err == nil {
		return nil, fmt.Errorf("%s already exists; VACUUM INTO will not overwrite", abs)
	}

	start := time.Now()
	// The destination is a literal, not a placeholder: SQLite does not accept a
	// bound parameter here. Single quotes are doubled so a path containing one
	// cannot break out of the literal.
	quoted := "'" + strings.ReplaceAll(abs, "'", "''") + "'"
	if _, err := d.DB.ExecContext(ctx, "VACUUM INTO "+quoted); err != nil {
		return nil, fmt.Errorf("vacuum into %q: %w", abs, err)
	}
	if err := os.Chmod(abs, 0o600); err != nil {
		// Do not leave a credential-bearing snapshot with unsafe permissions when
		// the hardening step fails. This call created the file, so removing it is
		// safer than asking the operator to notice and repair it.
		_ = os.Remove(abs)
		return nil, fmt.Errorf("secure snapshot %q: %w", abs, err)
	}

	fi, err := os.Stat(abs)
	if err != nil {
		return nil, fmt.Errorf("stat snapshot: %w", err)
	}
	return &SnapshotResult{Path: abs, Bytes: fi.Size(), Took: time.Since(start)}, nil
}

// CheckpointSQLite folds the write-ahead log back into the main database file.
//
// Use this when you intend to back up /data as a whole with rsync or a
// filesystem snapshot: afterwards fileyard.db contains everything committed so
// far and the -wal file is empty, so copying the directory captures a coherent
// database even if the three files are read at slightly different moments.
//
// It is not a substitute for stopping writes entirely -- a commit landing
// during the copy still lands in the WAL -- which is why SnapshotSQLite is the
// stronger option when you can use it.
func CheckpointSQLite(ctx context.Context, d *db.DB) error {
	if d.Driver() != db.SQLite {
		return fmt.Errorf("checkpoint is for sqlite; this install uses %s", d.Driver())
	}
	// TRUNCATE blocks until it can write every WAL frame back and then resets
	// the WAL to zero length, unlike PASSIVE which gives up on contention.
	var busy, logFrames, checkpointed int
	row := d.DB.QueryRowContext(ctx, `PRAGMA wal_checkpoint(TRUNCATE)`)
	if err := row.Scan(&busy, &logFrames, &checkpointed); err != nil {
		return fmt.Errorf("wal checkpoint: %w", err)
	}
	if busy != 0 {
		return fmt.Errorf("wal checkpoint could not complete: a writer held the database (busy=%d)", busy)
	}
	return nil
}

// BackupAdvice returns the commands appropriate to this install, for the CLI to
// print. Telling someone exactly what to run beats a generic pointer at the
// documentation.
func BackupAdvice(d *db.DB, dataDir, dsn string) string {
	var b strings.Builder

	switch d.Driver() {
	case db.SQLite:
		snap := filepath.Join(dataDir, "backup", "fileyard-YYYYMMDD.db")
		fmt.Fprintf(&b, `Files are plain files; back up %s with whatever you already use.

The one thing an external tool cannot do correctly is copy a live SQLite
database, so take a snapshot first:

  fileyard backup --data %s --out %s

Then back up the tree and the snapshot together, for example:

  restic backup %s
  # or
  rsync -a --delete %s/ backup-host:/srv/fileyard/

If you would rather back up /data as-is, fold the write-ahead log in first so
the directory is self-consistent:

  fileyard checkpoint --data %s
`, dataDir, dataDir, snap, dataDir, dataDir, dataDir)

	case db.Postgres:
		fmt.Fprintf(&b, `Files are plain files; back up %s with whatever you already use:

  restic backup %s
  # or
  rsync -a --delete %s/ backup-host:/srv/fileyard/

The database lives in Postgres, so dump it separately. pg_dump is already
consistent against a running server -- no checkpoint step is needed:

  pg_dump --format=custom --file=fileyard-$(date +%%F).dump 'DSN'

  # restore into an empty database:
  pg_restore --clean --if-exists --dbname 'DSN' fileyard-YYYY-MM-DD.dump

In Docker:

  docker compose exec postgres pg_dump -U fileyard --format=custom fileyard > fileyard.dump
`, dataDir, dataDir, dataDir)
	}

	b.WriteString(`
The file tree and the database are separate halves of one backup. Restoring one
without the other leaves shares and accounts pointing at files that are not
there, or files with no accounts able to reach them. A rescan repairs the file
index, but not users, spaces, grants, or links.
`)
	return b.String()
}
