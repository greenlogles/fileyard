package index

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/greenlogles/fileyard/internal/db"
)

// The change journal answers a sync client's only interesting question: what
// has changed since I last looked?
//
// Without it a client must list every directory on every poll, which is
// unaffordable on a large space over a phone connection. It is written here,
// in the index, rather than in each handler -- every path that alters files
// funnels through insertEntries, updateEntries, or deleteEntries, so hooking
// those three catches web writes, uploads, moves, the trash, WebDAV, *and* the
// changes the scanner discovers that no handler ever saw, such as a file
// dropped in over rsync.
//
// Entries are pruned by age. A client whose cursor has fallen off the end is
// told to resync rather than silently handed an incomplete history, which
// would leave it quietly missing files forever.

// Change kinds.
const (
	ChangeCreate = "create"
	ChangeUpdate = "update"
	ChangeDelete = "delete"
	// ChangeRename carries OldPath. The file's contents did not change, so a
	// client moves its local copy instead of downloading it again.
	ChangeRename = "rename"
)

// Change is one journal entry.
type Change struct {
	Seq int64 `json:"seq"`
	// FileID is stable for the life of a file, across renames and across moves
	// between folders. It is what lets a client recognise a rename as the same
	// object rather than as an unrelated file that happens to look similar.
	FileID  string    `json:"fileId"`
	Path    string    `json:"path"`
	Kind    string    `json:"kind"`
	IsDir   bool      `json:"isDir"`
	Size    int64     `json:"size"`
	ModTime time.Time `json:"modTime"`
	ETag    string    `json:"etag"`
	At      time.Time `json:"at"`
	// OldPath is set only on a rename, and is where the file was before it.
	OldPath string `json:"oldPath,omitempty"`
}

// recordChanges appends journal entries inside the caller's transaction, so the
// log and the index it describes commit together. A journal that could advance
// without the index would hand clients changes that had not happened.
func recordChanges(ctx context.Context, tx *db.Tx, kind string, entries []Entry) error {
	if len(entries) == 0 {
		return nil
	}
	now := db.Now()
	for _, e := range entries {
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO changes (space_id, file_id, path, old_path, kind, is_dir, size, mtime, etag, at)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			e.SpaceID, e.ID, e.Path, "", kind, boolInt(e.IsDir), e.Size,
			e.ModTime.UnixMilli(), e.ETag, now); err != nil {
			return fmt.Errorf("record %s of %q: %w", kind, e.Path, err)
		}
	}
	return nil
}

// Rename is one path that moved, carrying the identity it kept.
type Rename struct {
	Entry
	OldPath string
}

// renameRows moves index rows to their new paths and journals the moves. The
// row keeps its id, which is the whole point: the id is the file's identity to
// a client, and re-creating the row would issue a new one.
func renameRows(ctx context.Context, tx *db.Tx, renames []Rename) error {
	if len(renames) == 0 {
		return nil
	}
	stmt, err := tx.PrepareContext(ctx, `
		UPDATE files SET path = ?, parent = ?, name = ?, name_lower = ?, ext = ?,
		                 search_text = ?, indexed_at = ?
		WHERE id = ?`)
	if err != nil {
		return fmt.Errorf("prepare rename: %w", err)
	}
	defer stmt.Close()

	now := db.Now()
	for _, r := range renames {
		if _, err := stmt.ExecContext(ctx, r.Path, r.Parent, r.Name,
			strings.ToLower(r.Name), r.Ext, FoldSearchText(r.Name, r.Path),
			now, r.ID); err != nil {
			return fmt.Errorf("rename %q -> %q: %w", r.OldPath, r.Path, err)
		}
	}
	return recordRenames(ctx, tx, renames)
}

// recordRenames journals moves that preserved a file's identity.
func recordRenames(ctx context.Context, tx *db.Tx, renames []Rename) error {
	if len(renames) == 0 {
		return nil
	}
	now := db.Now()
	for _, r := range renames {
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO changes (space_id, file_id, path, old_path, kind, is_dir, size, mtime, etag, at)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			r.SpaceID, r.ID, r.Path, r.OldPath, ChangeRename, boolInt(r.IsDir), r.Size,
			r.ModTime.UnixMilli(), r.ETag, now); err != nil {
			return fmt.Errorf("record rename %q -> %q: %w", r.OldPath, r.Path, err)
		}
	}
	return nil
}

// ChangeFeed is one page of the journal.
type ChangeFeed struct {
	Changes []Change `json:"changes"`
	// Cursor is what to pass as `since` next time. It advances even when the
	// page is empty, so an idle client does not re-read the same tail.
	Cursor int64 `json:"cursor"`
	// More reports that the page was truncated and another read will return
	// further changes immediately.
	More bool `json:"more"`
	// ResyncRequired means the cursor is older than the retained history, so
	// the client has to walk the tree once and start again from Cursor. Silently
	// returning a partial history instead would leave it missing files with no
	// way to notice.
	ResyncRequired bool `json:"resyncRequired"`
}

// maxChangePage bounds one response. A client catching up after a large import
// pages through rather than receiving a single enormous body.
const maxChangePage = 1000

// FromNow is the `since` value meaning "do not replay history, just tell me
// where the log is now".
//
// It is negative rather than zero because zero is a legitimate cursor: a client
// that starts against an empty space is handed cursor 0, and if that then meant
// "from now" it would poll forever and never be told about anything. Absence of
// a cursor and a cursor of zero are different questions and get different
// answers.
const FromNow int64 = -1

// Changes returns journal entries for a space after since.
//
// A new client asks with FromNow, walks the tree once for its initial state,
// and follows the journal from the cursor it gets back; replaying every change
// since the space was created would tell it nothing the walk did not.
func (s *Scanner) Changes(ctx context.Context, spaceID string, since int64, limit int) (*ChangeFeed, error) {
	if limit <= 0 || limit > maxChangePage {
		limit = maxChangePage
	}

	latest, err := s.latestSeq(ctx, spaceID)
	if err != nil {
		return nil, err
	}
	if since < 0 {
		return &ChangeFeed{Changes: []Change{}, Cursor: latest}, nil
	}

	feed := &ChangeFeed{Changes: []Change{}, Cursor: since}

	// A cursor ahead of the log is a cursor from a log that no longer exists:
	// the journal was truncated by a migration, or restored from a backup taken
	// earlier than the client. Serving it would silently rewind the client to
	// the new tail and skip whatever it had not yet seen.
	if since > latest {
		feed.ResyncRequired = true
		feed.Cursor = latest
		return feed, nil
	}

	// A cursor below the oldest retained entry cannot be served honestly.
	oldest, err := s.oldestSeq(ctx, spaceID)
	if err != nil {
		return nil, err
	}
	if oldest > 0 && since < oldest-1 {
		feed.ResyncRequired = true
		feed.Cursor = latest
		return feed, nil
	}

	// One more than asked for, to detect truncation without a second query.
	rows, err := s.db.QueryContext(ctx, `
		SELECT seq, file_id, path, old_path, kind, is_dir, size, mtime, etag, at
		FROM changes WHERE space_id = ? AND seq > ?
		ORDER BY seq LIMIT ?`, spaceID, since, limit+1)
	if err != nil {
		return nil, fmt.Errorf("read changes: %w", err)
	}
	defer rows.Close()

	for rows.Next() {
		var (
			c         Change
			isDir     int
			mtime, at int64
		)
		if err := rows.Scan(&c.Seq, &c.FileID, &c.Path, &c.OldPath, &c.Kind, &isDir,
			&c.Size, &mtime, &c.ETag, &at); err != nil {
			return nil, fmt.Errorf("scan change: %w", err)
		}
		c.IsDir = isDir == 1
		c.ModTime = db.ToTime(mtime)
		c.At = db.ToTime(at)
		feed.Changes = append(feed.Changes, c)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read changes: %w", err)
	}

	if len(feed.Changes) > limit {
		feed.Changes = feed.Changes[:limit]
		feed.More = true
	}
	if n := len(feed.Changes); n > 0 {
		feed.Cursor = feed.Changes[n-1].Seq
	} else {
		// Nothing for this space, but the global counter may have moved on.
		feed.Cursor = latest
	}
	return feed, nil
}

func (s *Scanner) latestSeq(ctx context.Context, spaceID string) (int64, error) {
	var seq *int64
	if err := s.db.QueryRowContext(ctx,
		`SELECT max(seq) FROM changes WHERE space_id = ?`, spaceID).Scan(&seq); err != nil {
		return 0, fmt.Errorf("latest change: %w", err)
	}
	if seq == nil {
		return 0, nil
	}
	return *seq, nil
}

func (s *Scanner) oldestSeq(ctx context.Context, spaceID string) (int64, error) {
	var seq *int64
	if err := s.db.QueryRowContext(ctx,
		`SELECT min(seq) FROM changes WHERE space_id = ?`, spaceID).Scan(&seq); err != nil {
		return 0, fmt.Errorf("oldest change: %w", err)
	}
	if seq == nil {
		return 0, nil
	}
	return *seq, nil
}

// PruneChanges drops journal entries older than maxAge and reports how many
// went. The journal is a catch-up aid, not a history: a client offline longer
// than this resyncs, which is correct and cheap compared with keeping every
// change forever.
func (s *Scanner) PruneChanges(ctx context.Context, maxAge time.Duration) (int64, error) {
	if maxAge <= 0 {
		return 0, nil
	}
	cutoff := time.Now().Add(-maxAge).UnixMilli()
	res, err := s.db.ExecContext(ctx, `DELETE FROM changes WHERE at < ?`, cutoff)
	if err != nil {
		return 0, fmt.Errorf("prune changes: %w", err)
	}
	n, _ := res.RowsAffected()
	return n, nil
}
