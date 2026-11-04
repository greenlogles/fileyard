package audit

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/greenlogles/fileyard/internal/db"
)

// Audit history has two homes, because the database and a file are good at
// different things.
//
// The database holds the recent window: it is indexed, so the admin page can
// filter by user or action instantly. Keeping years there makes every query
// slower and the backup larger for data nobody filters on.
//
// A file holds everything older: append-only JSONL, one file per month. That is
// cheap to keep indefinitely, trivial to grep, and already the shape every log
// shipper expects, so an operator running Loki or Vector can ingest it without
// FileYard knowing anything about them.
//
// Rotation moves rows from the first to the second. Nothing is destroyed until
// it has been written to the archive and that write has been synced.

// ArchiveDirName is the directory under the data dir holding rotated entries.
const ArchiveDirName = "audit"

// SetArchiveDir enables rotation to files. Empty disables it, in which case
// expired entries are deleted outright.
func (l *Logger) SetArchiveDir(dir string) { l.archiveDir = dir }

// ArchiveFile describes one rotated file, for the admin page.
type ArchiveFile struct {
	Name    string    `json:"name"`
	Bytes   int64     `json:"bytes"`
	ModTime time.Time `json:"modTime"`
}

// Rotate moves entries older than keep out of the database.
//
// When an archive directory is configured, rows are appended to it first and
// only deleted once that file is written and synced — a crash mid-rotation
// therefore duplicates entries rather than losing them, which is the right way
// round for an audit trail.
func (l *Logger) Rotate(ctx context.Context, keep time.Duration) (archived, deleted int, err error) {
	if l == nil {
		return 0, 0, nil
	}
	cutoff := db.Now() - keep.Milliseconds()

	if l.archiveDir == "" {
		n, err := l.Purge(ctx, keep)
		return 0, n, err
	}

	rows, err := l.db.QueryContext(ctx, `
		SELECT id, at, user_id, action, space_id, path, detail, ip
		FROM audit_log WHERE at < ? ORDER BY at`, cutoff)
	if err != nil {
		return 0, 0, fmt.Errorf("read entries to archive: %w", err)
	}

	// Group by month so the archive is navigable and an operator can drop or
	// ship a period without parsing anything.
	byMonth := map[string][]Entry{}
	var maxID int64
	for rows.Next() {
		e, err := scanEntry(rows)
		if err != nil {
			rows.Close()
			return 0, 0, err
		}
		byMonth[e.At.UTC().Format("2006-01")] = append(byMonth[e.At.UTC().Format("2006-01")], e)
		if e.ID > maxID {
			maxID = e.ID
		}
		archived++
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return 0, 0, fmt.Errorf("scan entries to archive: %w", err)
	}
	if archived == 0 {
		return 0, 0, nil
	}

	if err := os.MkdirAll(l.archiveDir, 0o750); err != nil {
		return 0, 0, fmt.Errorf("create archive directory: %w", err)
	}
	for month, entries := range byMonth {
		if err := appendJSONL(filepath.Join(l.archiveDir, "audit-"+month+".jsonl"), entries); err != nil {
			return 0, 0, err
		}
	}

	// Only now, with the archive durable, remove them. Bounded by the highest
	// id seen so an entry written during rotation is not deleted unarchived.
	res, err := l.db.ExecContext(ctx,
		`DELETE FROM audit_log WHERE at < ? AND id <= ?`, cutoff, maxID)
	if err != nil {
		return archived, 0, fmt.Errorf("delete archived entries: %w", err)
	}
	n, _ := res.RowsAffected()
	return archived, int(n), nil
}

func appendJSONL(path string, entries []Entry) error {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o640)
	if err != nil {
		return fmt.Errorf("open archive %s: %w", path, err)
	}
	defer f.Close()

	enc := json.NewEncoder(f)
	for _, e := range entries {
		if err := enc.Encode(e); err != nil {
			return fmt.Errorf("write archive entry: %w", err)
		}
	}
	// Sync before the caller deletes the rows these lines replace.
	if err := f.Sync(); err != nil {
		return fmt.Errorf("sync archive %s: %w", path, err)
	}
	return nil
}

// Archives lists the rotated files, newest first.
func (l *Logger) Archives() ([]ArchiveFile, error) {
	if l == nil || l.archiveDir == "" {
		return nil, nil
	}
	entries, err := os.ReadDir(l.archiveDir)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, fmt.Errorf("list archives: %w", err)
	}

	var out []ArchiveFile
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".jsonl") {
			continue
		}
		fi, err := e.Info()
		if err != nil {
			continue
		}
		out = append(out, ArchiveFile{Name: e.Name(), Bytes: fi.Size(), ModTime: fi.ModTime()})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name > out[j].Name })
	return out, nil
}

// OpenArchive returns a rotated file for download. The name is validated rather
// than joined blindly: it arrives from a URL.
func (l *Logger) OpenArchive(name string) (*os.File, error) {
	if l == nil || l.archiveDir == "" {
		return nil, fmt.Errorf("archiving is not enabled")
	}
	if name != filepath.Base(name) || !strings.HasPrefix(name, "audit-") || !strings.HasSuffix(name, ".jsonl") {
		return nil, fmt.Errorf("not an archive file name")
	}
	return os.Open(filepath.Join(l.archiveDir, name))
}
