package content

import (
	"context"
	"fmt"
	"strings"

	"github.com/greenlogles/fileyard/internal/db"
	"github.com/greenlogles/fileyard/internal/index"
)

// IndexStats describes what the content cache holds, for the admin panel.
type IndexStats struct {
	Enabled bool  `json:"enabled"`
	Files   int64 `json:"files"`
	// Bytes is the database space the cache occupies, tables and indexes
	// together. Approximate is fine; it answers "is this worth clearing".
	Bytes int64 `json:"bytes"`
	// BytesExact is false when the figure is the stored text length only,
	// because the database could not report page usage.
	BytesExact bool `json:"bytesExact"`
}

func (s *Service) Stats(ctx context.Context) (*IndexStats, error) {
	st := &IndexStats{Enabled: s.cfg.IndexContent}
	if err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM file_analysis`).Scan(&st.Files); err != nil {
		return nil, fmt.Errorf("count analyzed files: %w", err)
	}
	if s.db.IsPostgres() {
		err := s.db.QueryRowContext(ctx, `
			SELECT pg_total_relation_size('file_analysis') + pg_total_relation_size('file_archive_entries')`).
			Scan(&st.Bytes)
		if err == nil {
			st.BytesExact = true
			return st, nil
		}
	} else if n, err := s.sqlitePageBytes(ctx); err == nil {
		st.Bytes, st.BytesExact = n, true
		return st, nil
	}
	if err := s.db.QueryRowContext(ctx,
		`SELECT coalesce(SUM(length(text)), 0) FROM file_analysis`).Scan(&st.Bytes); err != nil {
		return nil, fmt.Errorf("measure analyzed text: %w", err)
	}
	return st, nil
}

// sqlitePageBytes sums dbstat over the cache's tables, their indexes, and the
// FTS5 shadow tables. One aggregate query per b-tree: dbstat walks only the
// named tree when given name and aggregate, rather than every page in a file
// that is mostly the files index.
func (s *Service) sqlitePageBytes(ctx context.Context) (int64, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT name FROM sqlite_schema
		WHERE type IN ('table', 'index')
		  AND (tbl_name IN ('file_analysis', 'file_archive_entries') OR name LIKE 'file_content_fts_%')`)
	if err != nil {
		return 0, err
	}
	var names []string
	for rows.Next() {
		var n string
		if err := rows.Scan(&n); err != nil {
			rows.Close()
			return 0, err
		}
		names = append(names, n)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return 0, err
	}
	var total int64
	for _, n := range names {
		var b int64
		if err := s.db.QueryRowContext(ctx,
			`SELECT coalesce(SUM(pgsize), 0) FROM dbstat WHERE name = ? AND aggregate = 1`, n).Scan(&b); err != nil {
			return 0, err
		}
		total += b
	}
	return total, nil
}

// clearBatch bounds each delete transaction for the same reason the scanner
// batches: one statement over a few hundred megabytes holds SQLite's only
// writer long enough to stall every other request.
const clearBatch = 500

// Clear removes every cached analysis and its extracted text. The cache is
// rebuildable by construction: Ensure re-analyzes a file on demand, and with
// indexing on, the sweep starts refilling it within a minute.
//
// SQLite keeps the freed pages for reuse rather than shrinking the file; only
// a VACUUM returns them to the filesystem.
func (s *Service) Clear(ctx context.Context) (int64, error) {
	var removed int64
	for {
		var n int64
		err := s.db.Tx(ctx, func(tx *db.Tx) error {
			const pick = `SELECT file_id FROM file_analysis ORDER BY file_id LIMIT ?`
			if _, err := tx.ExecContext(ctx,
				`DELETE FROM file_archive_entries WHERE file_id IN (`+pick+`)`, clearBatch); err != nil {
				return fmt.Errorf("clear archive entries: %w", err)
			}
			res, err := tx.ExecContext(ctx, `DELETE FROM file_analysis WHERE file_id IN (`+pick+`)`, clearBatch)
			if err != nil {
				return fmt.Errorf("clear analysis: %w", err)
			}
			n, err = res.RowsAffected()
			return err
		})
		if err != nil {
			return removed, err
		}
		removed += n
		if n < clearBatch {
			break
		}
	}
	// Archive entries are written only beside an analysis row, so none should
	// remain; this catches any left by an interrupted earlier write.
	if _, err := s.db.ExecContext(ctx, `DELETE FROM file_archive_entries`); err != nil {
		return removed, fmt.Errorf("clear archive entries: %w", err)
	}
	// An FTS5 delete does not remove index entries; it appends tombstones that
	// cancel them at the next merge. Emptying the table therefore grows the
	// index rather than shrinking it, and leaves it holding pages for no rows.
	// Merging now, while it holds nothing live, is cheap and drops all of it.
	if !s.db.IsPostgres() {
		if _, err := s.db.ExecContext(ctx,
			`INSERT INTO file_content_fts (file_content_fts) VALUES ('optimize')`); err != nil {
			return removed, fmt.Errorf("compact content index: %w", err)
		}
	}
	return removed, nil
}

// ContentHits finds files in the given spaces whose extracted text matches
// query, for the web UI's search. It returns nothing when content indexing is
// off, so the UI cannot surface the arbitrary handful of files that happen to
// have been analyzed on demand.
//
// Like index.Search, the caller supplies the spaces it may see and filters
// grant-only spaces to their granted subtrees afterwards.
func (s *Service) ContentHits(ctx context.Context, spaceIDs []string, query string, limit int) ([]index.SearchHit, error) {
	if !s.cfg.IndexContent || len(spaceIDs) == 0 {
		return nil, nil
	}
	q := strings.TrimSpace(query)
	if q == "" || len(q) > 2000 {
		return nil, nil
	}
	if limit <= 0 || limit > 500 {
		limit = 200
	}
	marks := strings.TrimSuffix(strings.Repeat("?,", len(spaceIDs)), ",")
	args := make([]any, 0, len(spaceIDs)+3)

	const cols = `f.id, f.space_id, f.path, f.parent, f.name, f.ext, f.size, f.mtime, f.is_dir, f.etag, sp.name`
	var sqlText string
	if s.db.IsPostgres() {
		args = append(args, q, s.analysisKey)
		sqlText = `
			SELECT ` + cols + `
			FROM file_analysis a
			JOIN files f ON f.id = a.file_id AND f.etag = a.etag
			JOIN spaces sp ON sp.id = f.space_id
			WHERE to_tsvector('simple', a.text) @@ plainto_tsquery('simple', ?)
			  AND a.analysis_key = ?
			  AND f.space_id IN (` + marks + `)
			ORDER BY f.name_lower
			LIMIT ?`
	} else {
		fts := literalFTS(q)
		if fts == "" {
			return nil, nil
		}
		args = append(args, fts, s.analysisKey)
		sqlText = `
			SELECT ` + cols + `
			FROM file_content_fts c
			JOIN file_analysis a ON a.rowid = c.rowid
			JOIN files f ON f.id = a.file_id AND f.etag = a.etag
			JOIN spaces sp ON sp.id = f.space_id
			WHERE file_content_fts MATCH ?
			  AND a.analysis_key = ?
			  AND f.space_id IN (` + marks + `)
			ORDER BY bm25(file_content_fts)
			LIMIT ?`
	}
	for _, id := range spaceIDs {
		args = append(args, id)
	}
	args = append(args, limit)

	rows, err := s.db.QueryContext(ctx, sqlText, args...)
	if err != nil {
		return nil, fmt.Errorf("search file contents: %w", err)
	}
	defer rows.Close()
	var out []index.SearchHit
	for rows.Next() {
		var (
			h     index.SearchHit
			isDir int
			mtime int64
		)
		if err := rows.Scan(&h.ID, &h.SpaceID, &h.Path, &h.Parent, &h.Name, &h.Ext,
			&h.Size, &mtime, &isDir, &h.ETag, &h.SpaceName); err != nil {
			return nil, fmt.Errorf("scan content hit: %w", err)
		}
		h.IsDir = isDir == 1
		h.ModTime = db.ToTime(mtime)
		h.ContentMatch = true
		out = append(out, h)
	}
	return out, rows.Err()
}
