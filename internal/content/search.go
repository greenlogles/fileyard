package content

import (
	"context"
	"encoding/base64"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/greenlogles/fileyard/internal/db"
)

type SearchOptions struct {
	Query          string
	SpaceIDs       []string
	Roots          []SearchRoot
	Extensions     []string
	FilenameRegex  string
	CreatedAfter   *time.Time
	CreatedBefore  *time.Time
	ModifiedAfter  *time.Time
	ModifiedBefore *time.Time
	Sort           string
	Descending     bool
	Limit          int
	Cursor         string
}

// SearchRoot is an already-authorized space/path boundary. An empty path
// means the whole space. Supplying roots instead of only space IDs keeps
// folder-scoped grants inside the SQL query, so filtering cannot distort
// pagination or make reachable results disappear behind inaccessible rows.
type SearchRoot struct {
	SpaceID string
	Path    string
}

type SearchResult struct {
	Files      []Analysis `json:"files"`
	NextCursor string     `json:"nextCursor,omitempty"`
}

func (s *Service) Search(ctx context.Context, o SearchOptions) (*SearchResult, error) {
	if len(o.Roots) == 0 {
		for _, id := range o.SpaceIDs {
			o.Roots = append(o.Roots, SearchRoot{SpaceID: id})
		}
	}
	if len(o.Roots) == 0 {
		return &SearchResult{}, nil
	}
	if len(o.Query) > 2000 {
		return nil, fmt.Errorf("search query is too long")
	}
	if len(o.Extensions) > 100 {
		return nil, fmt.Errorf("at most 100 extensions may be filtered at once")
	}
	if o.Sort != "" && o.Sort != "name" && o.Sort != "path" && o.Sort != "size" && o.Sort != "created" && o.Sort != "modified" {
		return nil, fmt.Errorf("unknown sort %q", o.Sort)
	}
	var nameRE *regexp.Regexp
	if o.FilenameRegex != "" {
		if len(o.FilenameRegex) > 1000 {
			return nil, fmt.Errorf("filename regex is too long")
		}
		var err error
		nameRE, err = regexp.Compile(o.FilenameRegex)
		if err != nil {
			return nil, fmt.Errorf("invalid filename regex: %w", err)
		}
	}
	if o.Limit <= 0 || o.Limit > 200 {
		o.Limit = 50
	}

	query := `
		SELECT f.id, f.space_id, f.path, f.name, f.ext, f.size, f.mtime,
		       f.first_indexed_at, f.etag,
		       coalesce(a.mime_type, ''), a.width, a.height, a.duration_ms,
		       coalesce(a.video_codec, ''), coalesce(a.audio_codec, ''),
		       a.captured_at, a.document_created_at, a.analyzed_at,
		       coalesce(a.text, ''), coalesce(a.text_truncated, 0), coalesce(a.error, '')
		FROM files f LEFT JOIN file_analysis a
		  ON a.file_id = f.id AND a.etag = f.etag AND a.analysis_key = ?
		WHERE f.is_dir = 0 AND (`
	args := make([]any, 0, 32)
	args = append(args, s.analysisKey)
	for i, root := range o.Roots {
		if i > 0 {
			query += ` OR `
		}
		if root.Path == "" {
			query += `f.space_id = ?`
			args = append(args, root.SpaceID)
			continue
		}
		prefix := root.Path + "/"
		query += `(f.space_id = ? AND (f.path = ? OR substr(f.path, 1, ?) = ?))`
		args = append(args, root.SpaceID, root.Path, len([]rune(prefix)), prefix)
	}
	query += `)`

	if len(o.Extensions) > 0 {
		marks := strings.TrimSuffix(strings.Repeat("?,", len(o.Extensions)), ",")
		query += ` AND f.ext IN (` + marks + `)`
		for _, ext := range o.Extensions {
			args = append(args, strings.TrimPrefix(strings.ToLower(ext), "."))
		}
	}
	if q := strings.TrimSpace(o.Query); q != "" && !s.cfg.IndexContent {
		// Names and paths only. Rows that Ensure cached on demand must not
		// match either, or a search would find exactly the files someone
		// happened to open and nothing else.
		if s.db.IsPostgres() {
			query += ` AND f.search_text LIKE ? ESCAPE '\'`
			args = append(args, "%"+escapeLike(strings.ToLower(q))+"%")
		} else {
			fts := literalFTS(q)
			if fts == "" {
				return &SearchResult{}, nil
			}
			query += ` AND f.rowid IN (SELECT rowid FROM files_fts WHERE files_fts MATCH ?)`
			args = append(args, fts)
		}
	} else if q != "" {
		if s.db.IsPostgres() {
			query += ` AND (to_tsvector('simple', coalesce(a.text, '')) @@ plainto_tsquery('simple', ?) OR f.search_text LIKE ? ESCAPE '\')`
			args = append(args, q, "%"+escapeLike(strings.ToLower(q))+"%")
		} else {
			fts := literalFTS(q)
			if fts == "" {
				return &SearchResult{}, nil
			}
			query += ` AND ((a.file_id IS NOT NULL AND f.id IN (SELECT file_id FROM file_content_fts WHERE file_content_fts MATCH ?))
			                 OR f.rowid IN (SELECT rowid FROM files_fts WHERE files_fts MATCH ?))`
			args = append(args, fts, fts)
		}
	}
	createdExpr := `coalesce(a.captured_at, a.document_created_at, f.first_indexed_at)`
	if o.CreatedAfter != nil {
		query += ` AND ` + createdExpr + ` >= ?`
		args = append(args, o.CreatedAfter.UnixMilli())
	}
	if o.CreatedBefore != nil {
		query += ` AND ` + createdExpr + ` <= ?`
		args = append(args, o.CreatedBefore.UnixMilli())
	}
	if o.ModifiedAfter != nil {
		query += ` AND f.mtime >= ?`
		args = append(args, o.ModifiedAfter.UnixMilli())
	}
	if o.ModifiedBefore != nil {
		query += ` AND f.mtime <= ?`
		args = append(args, o.ModifiedBefore.UnixMilli())
	}

	sortExpr := "f.name_lower"
	switch o.Sort {
	case "modified":
		sortExpr = "f.mtime"
	case "created":
		sortExpr = createdExpr
	case "size":
		sortExpr = "f.size"
	case "path":
		sortExpr = "f.path"
	}
	direction := " ASC"
	if o.Descending {
		direction = " DESC"
	}
	query += ` ORDER BY ` + sortExpr + direction + `, f.id` + direction

	start := decodeCursor(o.Cursor)
	if nameRE == nil {
		hits, _, err := s.searchPage(ctx, query, args, start, o.Limit+1, nil)
		if err != nil {
			return nil, err
		}
		result := &SearchResult{}
		for i, hit := range hits {
			if i == o.Limit {
				result.NextCursor = encodeCursor(hit.rawOffset)
				break
			}
			result.Files = append(result.Files, hit.Analysis)
		}
		return result, nil
	}

	// Regex is evaluated in Go because neither database has the same portable
	// regular-expression dialect. Scan bounded chunks and make the cursor refer
	// to the raw SQL position, not the number of matches; a selective expression
	// can therefore continue beyond the first chunk without skipping a match.
	const maxRegexScanPerPage = 10_000
	rawOffset, scanned, exhausted := start, 0, false
	var hits []positionedAnalysis
	for scanned < maxRegexScanPerPage && len(hits) <= o.Limit {
		batch := min(1000, maxRegexScanPerPage-scanned)
		page, read, err := s.searchPage(ctx, query, args, rawOffset, batch, nameRE)
		if err != nil {
			return nil, err
		}
		hits = append(hits, page...)
		rawOffset += read
		scanned += read
		if read < batch {
			exhausted = true
			break
		}
	}
	result := &SearchResult{}
	for i, hit := range hits {
		if i == o.Limit {
			// Replay this first unreturned match on the next call.
			result.NextCursor = encodeCursor(hit.rawOffset)
			break
		}
		result.Files = append(result.Files, hit.Analysis)
	}
	if result.NextCursor == "" && !exhausted && scanned == maxRegexScanPerPage {
		result.NextCursor = encodeCursor(rawOffset)
	}
	return result, nil
}

type positionedAnalysis struct {
	Analysis
	rawOffset int
}

func (s *Service) searchPage(ctx context.Context, query string, args []any, offset, limit int, nameRE *regexp.Regexp) ([]positionedAnalysis, int, error) {
	pageArgs := append(append([]any(nil), args...), limit, offset)
	rows, err := s.db.QueryContext(ctx, query+` LIMIT ? OFFSET ?`, pageArgs...)
	if err != nil {
		return nil, 0, fmt.Errorf("search analyzed files: %w", err)
	}
	defer rows.Close()
	var out []positionedAnalysis
	read := 0
	for rows.Next() {
		var a Analysis
		var mtime, first int64
		var width, height, duration, captured, created, analyzed dbNullInt64
		var truncated int
		if err := rows.Scan(&a.FileID, &a.SpaceID, &a.Path, &a.Name, &a.Extension, &a.Size, &mtime,
			&first, &a.ETag, &a.MIMEType, &width, &height, &duration, &a.VideoCodec, &a.AudioCodec,
			&captured, &created, &analyzed, &a.Text, &truncated, &a.AnalysisError); err != nil {
			return nil, read, err
		}
		position := offset + read
		read++
		if nameRE != nil && !nameRE.MatchString(a.Name) {
			continue
		}
		a.ModifiedAt, a.FirstIndexedAt = db.ToTime(mtime), db.ToTime(first)
		a.Width, a.Height, a.DurationMS = width.ptrInt(), height.ptrInt(), duration.ptrInt()
		a.CapturedAt, a.DocumentCreatedAt, a.AnalyzedAt = captured.ptrTime(), created.ptrTime(), analyzed.ptrTime()
		a.TextAvailable, a.TextTruncated = a.Text != "", truncated == 1
		a.AnalysisPending = !analyzed.valid
		out = append(out, positionedAnalysis{Analysis: a, rawOffset: position})
	}
	if err := rows.Err(); err != nil {
		return nil, read, err
	}
	return out, read, nil
}

// dbNullInt64 is a tiny local sql.Scanner so this file does not expose
// database/sql types through Search's public model.
type dbNullInt64 struct {
	v     int64
	valid bool
}

func (n *dbNullInt64) Scan(src any) error {
	if src == nil {
		n.valid = false
		return nil
	}
	switch v := src.(type) {
	case int64:
		n.v, n.valid = v, true
	case int:
		n.v, n.valid = int64(v), true
	default:
		return fmt.Errorf("scan integer metadata from %T", src)
	}
	return nil
}

func (n dbNullInt64) ptrInt() *int64 {
	if !n.valid {
		return nil
	}
	v := n.v
	return &v
}

func (n dbNullInt64) ptrTime() *time.Time {
	if !n.valid {
		return nil
	}
	t := db.ToTime(n.v)
	return &t
}

func literalFTS(q string) string {
	var terms []string
	for _, term := range strings.Fields(q) {
		term = strings.Map(func(r rune) rune {
			switch r {
			case '"', '*', '^', '(', ')', ':', '-':
				return ' '
			}
			return r
		}, term)
		term = strings.TrimSpace(term)
		if term != "" {
			terms = append(terms, `"`+term+`"*`)
		}
	}
	return strings.Join(terms, " ")
}

func escapeLike(s string) string {
	s = strings.ReplaceAll(s, `\`, `\\`)
	s = strings.ReplaceAll(s, `%`, `\%`)
	return strings.ReplaceAll(s, `_`, `\_`)
}

func encodeCursor(offset int) string {
	return base64.RawURLEncoding.EncodeToString([]byte(strconv.Itoa(offset)))
}

func decodeCursor(raw string) int {
	b, err := base64.RawURLEncoding.DecodeString(raw)
	if err != nil {
		return 0
	}
	n, err := strconv.Atoi(string(b))
	if err != nil || n < 0 || n > 1_000_000 {
		return 0
	}
	return n
}
