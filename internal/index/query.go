package index

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"unicode"

	"github.com/greenlogles/dormer/internal/auth"
	"github.com/greenlogles/dormer/internal/db"
	"github.com/greenlogles/dormer/internal/vfs"
	"golang.org/x/text/unicode/norm"
)

var ErrNotFound = errors.New("file not found in index")

// SearchHit is one search result, carrying the space so the UI can show where a
// match lives when searching across several spaces.
type SearchHit struct {
	Entry
	SpaceName string `json:"spaceName"`
}

// Get returns one indexed entry.
func (s *Scanner) Get(ctx context.Context, spaceID, filePath string) (*Entry, error) {
	clean, err := vfs.CleanPath(filePath)
	if err != nil {
		return nil, err
	}
	row := s.db.QueryRowContext(ctx, selectEntry+` WHERE space_id = ? AND path = ?`, spaceID, clean)
	return scanEntry(row)
}

// List returns the indexed children of a directory, directories first.
func (s *Scanner) List(ctx context.Context, spaceID, dir string) ([]Entry, error) {
	clean, err := vfs.CleanPath(dir)
	if err != nil {
		return nil, err
	}
	rows, err := s.db.QueryContext(ctx,
		selectEntry+` WHERE space_id = ? AND parent = ? ORDER BY is_dir DESC, name_lower`,
		spaceID, clean)
	if err != nil {
		return nil, fmt.Errorf("list %q: %w", clean, err)
	}
	defer rows.Close()
	return scanEntries(rows)
}

// FoldSearchText produces the accent-folded, lowercased text the Postgres
// trigram index searches.
//
// Folding in Go rather than with Postgres's unaccent extension is deliberate:
// CREATE EXTENSION needs privileges a managed or locked-down server may not
// grant, and this keeps behaviour identical to SQLite's FTS5 tokenizer, which
// already strips diacritics (remove_diacritics 2).
func FoldSearchText(name, path string) string {
	return foldAccents(strings.ToLower(name + " " + path))
}

// foldAccents decomposes to NFD and drops combining marks, so "café" and "cafe"
// compare equal.
func foldAccents(s string) string {
	decomposed := norm.NFD.String(s)
	var b strings.Builder
	b.Grow(len(decomposed))
	for _, r := range decomposed {
		if unicode.Is(unicode.Mn, r) { // Mn = nonspacing combining mark
			continue
		}
		b.WriteRune(r)
	}
	return b.String()
}

// Search finds files by name and path across the given spaces.
//
// Restricted to spaces the caller can already see: the space list is computed
// from the caller's memberships and grants before this is called, so a search
// can never surface a filename from a space the user has no access to. Passing
// an empty list returns nothing rather than everything, which is the safe
// direction to fail.
func (s *Scanner) Search(ctx context.Context, spaceIDs []string, query string, limit int) ([]SearchHit, error) {
	if len(spaceIDs) == 0 || strings.TrimSpace(query) == "" {
		return nil, nil
	}
	if limit <= 0 || limit > 500 {
		limit = 200
	}

	placeholders := strings.TrimSuffix(strings.Repeat("?,", len(spaceIDs)), ",")

	var (
		sqlText string
		args    []any
	)
	if s.db.IsPostgres() {
		// Trigram index over the folded text. An unanchored ILIKE would be a
		// sequential scan without gin_trgm_ops; with it, this is the closest
		// practical equivalent to FTS5 for filename search.
		//
		// Ranking puts name matches first, mirroring the bm25 weighting on the
		// SQLite side: someone searching "invoice" wants the file called
		// invoice, not everything inside a folder named Invoices.
		terms := searchTerms(query)
		if len(terms) == 0 {
			return nil, nil
		}
		var where strings.Builder
		args = make([]any, 0, len(spaceIDs)+len(terms)+2)
		for _, id := range spaceIDs {
			args = append(args, id)
		}
		for _, t := range terms {
			where.WriteString(" AND f.search_text LIKE ?")
			args = append(args, "%"+t+"%")
		}
		// Rank rows whose *name* contains the first term above those matching
		// only on path.
		args = append(args, "%"+terms[0]+"%")
		args = append(args, limit)

		sqlText = `
			SELECT f.id, f.space_id, f.path, f.parent, f.name, f.ext, f.size, f.mtime, f.is_dir, f.etag, sp.name
			FROM files f
			JOIN spaces sp ON sp.id = f.space_id
			WHERE f.space_id IN (` + placeholders + `)` + where.String() + `
			ORDER BY (CASE WHEN lower(f.name) LIKE ? THEN 0 ELSE 1 END), f.name_lower
			LIMIT ?`
	} else {
		match := toFTSQuery(query)
		if match == "" {
			return nil, nil
		}
		args = make([]any, 0, len(spaceIDs)+2)
		args = append(args, match)
		for _, id := range spaceIDs {
			args = append(args, id)
		}
		args = append(args, limit)

		// bm25 ranks name matches above path matches.
		sqlText = `
			SELECT f.id, f.space_id, f.path, f.parent, f.name, f.ext, f.size, f.mtime, f.is_dir, f.etag, sp.name
			FROM files_fts
			JOIN files f ON f.rowid = files_fts.rowid
			JOIN spaces sp ON sp.id = f.space_id
			WHERE files_fts MATCH ?
			  AND f.space_id IN (` + placeholders + `)
			ORDER BY bm25(files_fts, 10.0, 1.0)
			LIMIT ?`
	}

	rows, err := s.db.QueryContext(ctx, sqlText, args...)
	if err != nil {
		return nil, fmt.Errorf("search: %w", err)
	}
	defer rows.Close()

	var out []SearchHit
	for rows.Next() {
		var (
			h     SearchHit
			isDir int
			mtime int64
		)
		if err := rows.Scan(&h.ID, &h.SpaceID, &h.Path, &h.Parent, &h.Name, &h.Ext,
			&h.Size, &mtime, &isDir, &h.ETag, &h.SpaceName); err != nil {
			return nil, fmt.Errorf("scan hit: %w", err)
		}
		h.IsDir = isDir == 1
		h.ModTime = db.ToTime(mtime)
		out = append(out, h)
	}
	return out, rows.Err()
}

// searchTerms splits user input into folded terms for the Postgres path. Every
// term must match, which mirrors FTS5's implicit AND between bare terms.
func searchTerms(q string) []string {
	fields := strings.Fields(foldAccents(strings.ToLower(q)))
	out := make([]string, 0, len(fields))
	for _, f := range fields {
		// LIKE wildcards in user input would otherwise widen the search
		// silently: a query of "%" would match everything.
		f = strings.NewReplacer(`\`, `\\`, "%", "", "_", "").Replace(f)
		if f != "" {
			out = append(out, f)
		}
	}
	return out
}

// toFTSQuery turns user input into an FTS5 MATCH expression.
//
// FTS5 has its own syntax where ", *, ^, NOT, AND, OR, and NEAR are operators.
// Passing raw input straight through lets a stray quote produce a syntax error
// on every keystroke, so each term is quoted as a literal and given a prefix
// wildcard for type-ahead.
func toFTSQuery(q string) string {
	fields := strings.Fields(q)
	terms := make([]string, 0, len(fields))
	for _, f := range fields {
		// Strip characters FTS5 treats as syntax; quoting alone does not make
		// a bare "*" or "^" safe in every position.
		cleaned := strings.Map(func(r rune) rune {
			switch r {
			case '"', '*', '^', '(', ')', ':', '-':
				return ' '
			}
			return r
		}, f)
		cleaned = strings.TrimSpace(cleaned)
		if cleaned == "" {
			continue
		}
		// Quote as a literal, then append * outside the quotes for prefix match.
		terms = append(terms, `"`+cleaned+`"*`)
	}
	return strings.Join(terms, " ")
}

// Upsert records a single entry, used after an interactive create or upload so
// the file appears immediately rather than at the next scan.
func (s *Scanner) Upsert(ctx context.Context, e Entry) error {
	if e.ID == "" {
		e.ID = auth.NewID()
	}
	return s.db.Tx(ctx, func(tx *db.Tx) error {
		return insertEntries(ctx, tx, []Entry{e})
	})
}

// Remove drops an entry and everything beneath it, used after an interactive
// delete or move.
func (s *Scanner) Remove(ctx context.Context, spaceID, filePath string) error {
	clean, err := vfs.CleanPath(filePath)
	if err != nil {
		return err
	}
	// Read the affected rows before deleting them: the journal needs their
	// paths, and after the DELETE there is nothing left to ask.
	var doomed []Entry
	rows, err := s.db.QueryContext(ctx,
		`SELECT space_id, path, is_dir FROM files WHERE space_id = ? AND (path = ? OR path LIKE ? ESCAPE '\')`,
		spaceID, clean, escapeLike(clean)+`/%`)
	if err != nil {
		return fmt.Errorf("remove %q from index: %w", clean, err)
	}
	for rows.Next() {
		var e Entry
		var isDir int
		if err := rows.Scan(&e.SpaceID, &e.Path, &isDir); err != nil {
			rows.Close()
			return fmt.Errorf("remove %q from index: %w", clean, err)
		}
		e.IsDir = isDir == 1
		doomed = append(doomed, e)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return fmt.Errorf("remove %q from index: %w", clean, err)
	}

	return s.db.Tx(ctx, func(tx *db.Tx) error {
		if _, err := tx.ExecContext(ctx,
			`DELETE FROM files WHERE space_id = ? AND (path = ? OR path LIKE ? ESCAPE '\')`,
			spaceID, clean, escapeLike(clean)+`/%`); err != nil {
			return fmt.Errorf("remove %q from index: %w", clean, err)
		}
		return recordChanges(ctx, tx, ChangeDelete, doomed)
	})
}

// escapeLike neutralizes LIKE wildcards in a path. A file legitimately named
// "100%_done" would otherwise match far more than itself when its subtree is
// deleted from the index.
func escapeLike(s string) string {
	r := strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`)
	return r.Replace(s)
}

// UsageBySpace totals indexed bytes per space, for the admin storage report.
func (s *Scanner) UsageBySpace(ctx context.Context) (map[string]int64, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT space_id, coalesce(sum(size), 0) FROM files WHERE is_dir = 0 GROUP BY space_id`)
	if err != nil {
		return nil, fmt.Errorf("usage by space: %w", err)
	}
	defer rows.Close()

	out := map[string]int64{}
	for rows.Next() {
		var id string
		var total int64
		if err := rows.Scan(&id, &total); err != nil {
			return nil, err
		}
		out[id] = total
	}
	return out, rows.Err()
}

const selectEntry = `SELECT id, space_id, path, parent, name, ext, size, mtime, is_dir, etag FROM files`

type rowScanner interface{ Scan(dest ...any) error }

func scanEntry(row rowScanner) (*Entry, error) {
	var (
		e     Entry
		isDir int
		mtime int64
	)
	err := row.Scan(&e.ID, &e.SpaceID, &e.Path, &e.Parent, &e.Name, &e.Ext, &e.Size, &mtime, &isDir, &e.ETag)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("scan entry: %w", err)
	}
	e.IsDir = isDir == 1
	e.ModTime = db.ToTime(mtime)
	return &e, nil
}

func scanEntries(rows *sql.Rows) ([]Entry, error) {
	var out []Entry
	for rows.Next() {
		e, err := scanEntry(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *e)
	}
	return out, rows.Err()
}
