// Package index maintains the searchable file index and reconciles it with disk.
//
// The index is a cache, not the record of truth: users drop files in over rsync,
// SMB, and mv, and the app must notice. A full scan is the correctness
// guarantee; the fsnotify watcher is only an optimization (CLAUDE.md).
package index

import (
	"context"
	"fmt"
	"log/slog"
	"path"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/greenlogles/fileyard/internal/auth"
	"github.com/greenlogles/fileyard/internal/db"
	"github.com/greenlogles/fileyard/internal/space"
	"github.com/greenlogles/fileyard/internal/storage"
)

// Entry is one indexed file or directory.
type Entry struct {
	ID      string    `json:"id"`
	SpaceID string    `json:"spaceId"`
	Path    string    `json:"path"`
	Parent  string    `json:"parent"`
	Name    string    `json:"name"`
	Ext     string    `json:"ext,omitempty"`
	Size    int64     `json:"size"`
	ModTime time.Time `json:"modTime"`
	IsDir   bool      `json:"isDir"`
	ETag    string    `json:"etag"`
}

type Scanner struct {
	db     *db.DB
	spaces *space.Service
	log    *slog.Logger

	// running guards against two concurrent scans of one space, which would
	// each delete rows the other just wrote. backfilling guards the hash sweep
	// the same way, for the same reason: two of them read every file twice.
	mu          sync.Mutex
	running     map[string]*scanProgress
	backfilling bool
	lastFullAt  time.Time
}

// scanProgress is what the admin panel shows of a scan in flight. The walk
// updates it once per file, so it uses atomics rather than s.mu: a mutex
// there would serialize every walk against every status poll.
type scanProgress struct {
	startedAt time.Time
	current   atomic.Pointer[string]
	items     atomic.Int64
}

// ScanProgress is a snapshot of one running scan.
type ScanProgress struct {
	SpaceID   string    `json:"spaceId"`
	StartedAt time.Time `json:"startedAt"`
	Current   string    `json:"current"`
	Items     int64     `json:"items"`
}

// Progress reports the scans running right now and when the last full pass
// over every space finished. The time is zero until one has finished since
// the process started; per-space scan times are stored on the spaces rows.
func (s *Scanner) Progress() (running []ScanProgress, lastFull time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for id, p := range s.running {
		sp := ScanProgress{SpaceID: id, StartedAt: p.startedAt, Items: p.items.Load()}
		if c := p.current.Load(); c != nil {
			sp.Current = *c
		}
		running = append(running, sp)
	}
	return running, s.lastFullAt
}

func NewScanner(database *db.DB, spaces *space.Service, log *slog.Logger) *Scanner {
	return &Scanner{
		db:      database,
		spaces:  spaces,
		log:     log,
		running: map[string]*scanProgress{},
	}
}

// ScanResult summarizes what a pass changed, for the admin panel and logs.
type ScanResult struct {
	SpaceID  string        `json:"spaceId"`
	Added    int           `json:"added"`
	Updated  int           `json:"updated"`
	Removed  int           `json:"removed"`
	Renamed  int           `json:"renamed"`
	Duration time.Duration `json:"durationNs"`
}

// ScanAll reconciles every space.
func (s *Scanner) ScanAll(ctx context.Context) ([]ScanResult, error) {
	spaces, err := s.spaces.ListAll(ctx)
	if err != nil {
		return nil, fmt.Errorf("list spaces: %w", err)
	}
	var out []ScanResult
	for _, sp := range spaces {
		if ctx.Err() != nil {
			return out, ctx.Err()
		}
		res, err := s.ScanSpace(ctx, sp.ID)
		if err != nil {
			// One broken space must not stop the others: a single unreadable
			// mount would otherwise leave the whole install unindexed.
			s.log.Error("scan space failed", "space", sp.ID, "slug", sp.Slug, "error", err)
			continue
		}
		out = append(out, *res)
	}
	s.mu.Lock()
	s.lastFullAt = time.Now()
	s.mu.Unlock()
	return out, nil
}

// scanBatchSize is how many rows one scan transaction writes before handing
// the writer back. A var so tests can exercise the batch boundaries.
var scanBatchSize = 1000

// ScanSpace walks a space and brings the index in line with what is on disk.
//
// The comparison is by size and mtime, not by content hash: hashing every file
// on every scan would make a large tree unscannable. That means a file modified
// in place within the same second and to the same length can be missed, which is
// an acceptable trade for a scan that finishes.
func (s *Scanner) ScanSpace(ctx context.Context, spaceID string) (*ScanResult, error) {
	s.mu.Lock()
	if s.running[spaceID] != nil {
		s.mu.Unlock()
		return nil, fmt.Errorf("a scan of space %s is already running", spaceID)
	}
	progress := &scanProgress{startedAt: time.Now()}
	s.running[spaceID] = progress
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		delete(s.running, spaceID)
		s.mu.Unlock()
	}()

	start := time.Now()
	backend, err := s.spaces.Backend(ctx, spaceID)
	if err != nil {
		return nil, err
	}

	// Load the existing index into memory keyed by path. A homelab tree is
	// large enough to matter but small enough that this beats a query per file
	// by orders of magnitude.
	existing, err := s.loadIndex(ctx, spaceID)
	if err != nil {
		return nil, err
	}

	res := &ScanResult{SpaceID: spaceID}
	seen := make(map[string]bool, len(existing))
	var toInsert, toUpdate []Entry

	err = backend.Walk(ctx, "", func(fi storage.FileInfo) error {
		// Sockets, FIFOs, and devices are not files anyone can download, and
		// indexing them would offer the UI something it cannot serve.
		if !fi.IsDir && !fi.IsRegular() {
			return nil
		}
		seen[fi.Path] = true
		p := fi.Path
		progress.current.Store(&p)
		progress.items.Add(1)

		e := Entry{
			SpaceID: spaceID,
			Path:    fi.Path,
			Parent:  path.Dir(fi.Path),
			Name:    fi.Name,
			Size:    fi.Size,
			ModTime: fi.ModTime,
			IsDir:   fi.IsDir,
		}
		if e.Parent == "." {
			e.Parent = ""
		}
		if !fi.IsDir {
			e.Ext = strings.ToLower(strings.TrimPrefix(path.Ext(fi.Name), "."))
		}
		e.ETag = MakeETag(fi.Size, fi.ModTime)

		prev, ok := existing[fi.Path]
		switch {
		case !ok:
			e.ID = auth.NewID()
			toInsert = append(toInsert, e)
		case prev.ETag != e.ETag || prev.IsDir != e.IsDir:
			e.ID = prev.ID
			toUpdate = append(toUpdate, e)
		}
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("walk space %s: %w", spaceID, err)
	}

	var toDelete []Entry
	for p, e := range existing {
		if !seen[p] {
			toDelete = append(toDelete, e)
		}
	}

	// A file moved outside the app arrives here as a delete and a create. Pair
	// the two back up where that can be done safely, so it reaches a client as
	// a rename it can satisfy locally rather than a re-download.
	renames, toInsert, toDelete := pairRenames(toInsert, toDelete)

	// Applied in bounded transactions, not one. SQLite has a single writer,
	// and a first scan of a 180k-file space held it for minutes, during
	// which every other write -- session bookkeeping, uploads -- queued
	// behind it. Each row and its journal entry still commit together, so a
	// batch boundary only exposes a moment where some of this scan's changes
	// are visible and others are not. That is no different from a scan
	// interrupted by a crash, and the index is never assumed complete anyway:
	// the next scan converges it.
	//
	// Renames go first and in one transaction: they free the old paths, and
	// an insert that collides with a path still held by a row about to move
	// would fail.
	if err := s.db.Tx(ctx, func(tx *db.Tx) error {
		return renameRows(ctx, tx, renames)
	}); err != nil {
		return nil, fmt.Errorf("apply renames for space %s: %w", spaceID, err)
	}
	for _, step := range []struct {
		name    string
		entries []Entry
		apply   func(context.Context, *db.Tx, []Entry) error
	}{
		{"inserts", toInsert, insertEntries},
		{"updates", toUpdate, updateEntries},
		{"deletes", toDelete, deleteEntries},
	} {
		for start := 0; start < len(step.entries); start += scanBatchSize {
			batch := step.entries[start:min(start+scanBatchSize, len(step.entries))]
			if err := s.db.Tx(ctx, func(tx *db.Tx) error {
				return step.apply(ctx, tx, batch)
			}); err != nil {
				return nil, fmt.Errorf("apply %s for space %s: %w", step.name, spaceID, err)
			}
		}
	}

	if err := s.spaces.MarkScanned(ctx, spaceID); err != nil {
		s.log.Warn("could not record scan time", "space", spaceID, "error", err)
	}

	res.Added, res.Updated, res.Removed = len(toInsert), len(toUpdate), len(toDelete)
	res.Renamed = len(renames)
	res.Duration = time.Since(start)
	s.log.Info("scanned space",
		"space", spaceID, "added", res.Added, "updated", res.Updated,
		"removed", res.Removed, "renamed", res.Renamed,
		"took", res.Duration.Round(time.Millisecond))
	return res, nil
}

// pairRenames matches files that vanished from one path against files that
// appeared at another, and reports the confident matches as renames.
//
// The scanner sees only before and after, so this is a guess where the
// interactive path (Scanner.Rename) has certainty. It is deliberately timid,
// because the two ways of being wrong are not equally bad: failing to spot a
// rename costs a client one re-download, while pairing two unrelated files
// tells it to move a file it should have kept, and it loses data it still
// wanted. So a pair is only accepted when the evidence is unambiguous:
//
//   - Regular files only. A directory's own size and mtime say nothing about
//     which directory it is, and its children carry the identity anyway.
//   - Matched on the etag, which is exactly size plus modification time -- what
//     rename(2) and mv preserve and a genuinely new file is unlikely to share.
//   - Exactly one candidate on each side. Copying a tree produces many files
//     with identical size and mtime, and there is then no way to tell which
//     moved where, so none of them are paired.
//   - Non-empty. Every empty file has the same size, so size carries no
//     evidence at all for them -- and re-downloading nothing costs nothing.
func pairRenames(created, deleted []Entry) (renames []Rename, restCreated, restDeleted []Entry) {
	if len(created) == 0 || len(deleted) == 0 {
		return nil, created, deleted
	}

	// Index both sides by etag, dropping any key that is not unique on its side.
	byKey := func(entries []Entry) map[string]int {
		idx := map[string]int{}
		for i, e := range entries {
			if e.IsDir || e.Size == 0 {
				continue
			}
			if _, dup := idx[e.ETag]; dup {
				idx[e.ETag] = -1 // ambiguous; never pair this key
				continue
			}
			idx[e.ETag] = i
		}
		return idx
	}
	newByKey, oldByKey := byKey(created), byKey(deleted)

	pairedNew := map[int]bool{}
	pairedOld := map[int]bool{}
	for key, ni := range newByKey {
		oi, ok := oldByKey[key]
		if !ok || ni < 0 || oi < 0 {
			continue
		}
		to, from := created[ni], deleted[oi]
		// Keep the identity from the old row and the metadata from the new one.
		e := to
		e.ID = from.ID
		renames = append(renames, Rename{Entry: e, OldPath: from.Path})
		pairedNew[ni], pairedOld[oi] = true, true
	}
	if len(renames) == 0 {
		return nil, created, deleted
	}

	for i, e := range created {
		if !pairedNew[i] {
			restCreated = append(restCreated, e)
		}
	}
	for i, e := range deleted {
		if !pairedOld[i] {
			restDeleted = append(restDeleted, e)
		}
	}
	return renames, restCreated, restDeleted
}

func (s *Scanner) loadIndex(ctx context.Context, spaceID string) (map[string]Entry, error) {
	// size and is_dir are loaded for pairRenames, which needs them to tell a
	// candidate rename from a directory or an empty file.
	rows, err := s.db.QueryContext(ctx,
		`SELECT id, path, etag, size, is_dir FROM files WHERE space_id = ?`, spaceID)
	if err != nil {
		return nil, fmt.Errorf("load index: %w", err)
	}
	defer rows.Close()

	out := map[string]Entry{}
	for rows.Next() {
		var (
			e     Entry
			isDir int
		)
		if err := rows.Scan(&e.ID, &e.Path, &e.ETag, &e.Size, &isDir); err != nil {
			return nil, fmt.Errorf("scan index row: %w", err)
		}
		e.IsDir = isDir == 1
		// Carried explicitly: these entries are handed to deleteEntries, which
		// journals them, and a change row without a space fails its foreign key.
		e.SpaceID = spaceID
		out[e.Path] = e
	}
	return out, rows.Err()
}

func insertEntries(ctx context.Context, tx *db.Tx, entries []Entry) error {
	if len(entries) == 0 {
		return nil
	}
	stmt, err := tx.PrepareContext(ctx, `
		INSERT INTO files (id, space_id, path, parent, name, name_lower, ext, size, mtime, is_dir, etag, indexed_at, search_text, first_indexed_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT (space_id, path) DO UPDATE SET
			size = excluded.size, mtime = excluded.mtime, etag = excluded.etag,
			indexed_at = excluded.indexed_at, search_text = excluded.search_text`)
	if err != nil {
		return fmt.Errorf("prepare insert: %w", err)
	}
	defer stmt.Close()

	now := db.Now()
	for _, e := range entries {
		if _, err := stmt.ExecContext(ctx, e.ID, e.SpaceID, e.Path, e.Parent, e.Name,
			strings.ToLower(e.Name), e.Ext, e.Size, e.ModTime.UnixMilli(),
			boolInt(e.IsDir), e.ETag, now, FoldSearchText(e.Name, e.Path), now); err != nil {
			return fmt.Errorf("insert %q: %w", e.Path, err)
		}
	}
	return recordChanges(ctx, tx, ChangeCreate, entries)
}

func updateEntries(ctx context.Context, tx *db.Tx, entries []Entry) error {
	if len(entries) == 0 {
		return nil
	}
	stmt, err := tx.PrepareContext(ctx, `
		UPDATE files SET parent = ?, name = ?, name_lower = ?, ext = ?, size = ?,
		                 mtime = ?, is_dir = ?, etag = ?, indexed_at = ?, search_text = ?
		WHERE id = ?`)
	if err != nil {
		return fmt.Errorf("prepare update: %w", err)
	}
	defer stmt.Close()

	now := db.Now()
	for _, e := range entries {
		if _, err := stmt.ExecContext(ctx, e.Parent, e.Name, strings.ToLower(e.Name), e.Ext,
			e.Size, e.ModTime.UnixMilli(), boolInt(e.IsDir), e.ETag, now,
			FoldSearchText(e.Name, e.Path), e.ID); err != nil {
			return fmt.Errorf("update %q: %w", e.Path, err)
		}
	}
	return recordChanges(ctx, tx, ChangeUpdate, entries)
}

func deleteEntries(ctx context.Context, tx *db.Tx, entries []Entry) error {
	if len(entries) == 0 {
		return nil
	}
	ids := make([]string, len(entries))
	for i, e := range entries {
		ids[i] = e.ID
	}
	// Chunked to stay under SQLite's variable limit (999 by default) on a large
	// deletion, which a removed subtree easily exceeds.
	const chunk = 500
	for start := 0; start < len(ids); start += chunk {
		end := min(start+chunk, len(ids))
		batch := ids[start:end]

		placeholders := strings.TrimSuffix(strings.Repeat("?,", len(batch)), ",")
		args := make([]any, len(batch))
		for i, id := range batch {
			args[i] = id
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM files WHERE id IN (`+placeholders+`)`, args...); err != nil {
			return fmt.Errorf("delete indexed entries: %w", err)
		}
	}
	return recordChanges(ctx, tx, ChangeDelete, entries)
}

// makeETag derives a cache validator from size and mtime rather than content.
// Hashing every file on every scan is not affordable; this is good enough for
// HTTP cache validation and for a future sync client's change detection.
// MakeETag is exported because the interactive write path must produce byte
// identical values. Two implementations that merely look equivalent -- one
// base 16, one base 36 -- meant every scan reported a change to every file
// written through the app, which a sync client would answer by re-downloading
// the whole space on a timer.
func MakeETag(size int64, mod time.Time) string {
	return strconv.FormatInt(mod.UnixMilli(), 36) + "-" + strconv.FormatInt(size, 36)
}

func boolInt(b bool) int {
	if b {
		return 1
	}
	return 0
}
