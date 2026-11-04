package index

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"hash"
	"io"

	"github.com/greenlogles/fileyard/internal/vfs"
)

// Content hashing, for the one question the etag cannot answer.
//
// The etag is size+mtime. It answers "has this file changed?" cheaply, which is
// what an HTTP cache and a scan need. It cannot answer "are these the same
// bytes?", which is what a sync client needs before it uploads: the same file
// copied between machines has a different mtime, and so does one restored from
// a backup. Deciding with the etag means re-uploading files that are already
// there.
//
// SHA-256 from the standard library. Not BLAKE3, which is faster but is a
// dependency, and this is not the bottleneck -- reading the bytes off disk is.
//
// Hashes are never computed while scanning. A scan touches every file in the
// space and must stay a metadata-only walk; hashing there would make a large
// tree unscannable, which is the whole reason the etag is size+mtime. They are
// computed when the bytes are already in hand (an interactive write hashes with
// a TeeReader, for free) or on demand, and cached against the etag they were
// taken from so an out-of-band write invalidates them with nothing to clear.

// HashAlgorithm names what Hash returns, so a client knows what to compute
// locally without guessing from the length.
const HashAlgorithm = "sha256"

// NewHasher returns a hasher for the content hash, for callers already
// streaming a file's bytes somewhere else.
func NewHasher() hash.Hash { return sha256.New() }

// FormatHash renders a finished hasher's sum the way it is stored.
func FormatHash(h hash.Hash) string { return hex.EncodeToString(h.Sum(nil)) }

// SetHash caches a hash computed by a caller that had the bytes anyway.
//
// etag pins what was hashed. Passing the etag the file had *after* the write is
// what makes the cache valid; passing a stale one silently poisons it, so the
// caller must read it back from the entry it just indexed rather than compute
// it from what it thinks it wrote.
// It reports whether the hash was actually stored. A false without an error
// means the file changed between being read and being recorded, so the hash
// describes bytes that are no longer there and was discarded. Callers that loop
// over pending files must treat that as "no progress" -- counting it as success
// while the row stays pending is how a backfill spins forever on one file.
func (s *Scanner) SetHash(ctx context.Context, spaceID, filePath, sum, etag string) (bool, error) {
	if sum == "" || etag == "" {
		return false, nil
	}
	res, err := s.db.ExecContext(ctx, `
		UPDATE files SET content_hash = ?, hash_etag = ?
		WHERE space_id = ? AND path = ? AND etag = ?`,
		sum, etag, spaceID, filePath, etag)
	if err != nil {
		return false, fmt.Errorf("cache hash for %q: %w", filePath, err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		// The driver cannot say. Report stored rather than invent a failure:
		// the worst case is one wasted retry, and both supported drivers do
		// implement this.
		return true, nil
	}
	return n > 0, nil
}

// CachedHash returns a stored hash, or "" when there is none or it is stale.
func (s *Scanner) CachedHash(ctx context.Context, spaceID, filePath string) (string, error) {
	var sum, hashETag, etag string
	err := s.db.QueryRowContext(ctx,
		`SELECT content_hash, hash_etag, etag FROM files WHERE space_id = ? AND path = ?`,
		spaceID, filePath).Scan(&sum, &hashETag, &etag)
	if errors.Is(err, sql.ErrNoRows) {
		return "", ErrNotFound
	}
	if err != nil {
		return "", fmt.Errorf("read hash for %q: %w", filePath, err)
	}
	if sum == "" || hashETag != etag {
		return "", nil
	}
	return sum, nil
}

// HashOpener reads a file's bytes. The index does not know how to open a file
// -- that is storage's job, and it differs between a local tree and a bucket --
// so the caller supplies it.
type HashOpener func(ctx context.Context, spaceID, filePath string) (io.ReadCloser, error)

// Hash returns a file's content hash, computing and caching it if needed.
//
// The cached value is returned without touching storage when it is still valid
// for the current etag. Otherwise the file is read once, in full.
func (s *Scanner) Hash(ctx context.Context, spaceID, filePath string, open HashOpener) (string, error) {
	clean, err := vfs.CleanPath(filePath)
	if err != nil {
		return "", err
	}

	sum, err := s.CachedHash(ctx, spaceID, clean)
	if err != nil {
		return "", err
	}
	if sum != "" {
		return sum, nil
	}

	// Read the etag first, and store it with the hash below. Reading it after
	// would let a write that lands mid-read be recorded as though it had been
	// hashed, caching a sum for bytes that were never together on disk.
	var etag string
	var isDir int
	err = s.db.QueryRowContext(ctx,
		`SELECT etag, is_dir FROM files WHERE space_id = ? AND path = ?`,
		spaceID, clean).Scan(&etag, &isDir)
	if errors.Is(err, sql.ErrNoRows) {
		return "", ErrNotFound
	}
	if err != nil {
		return "", fmt.Errorf("read %q: %w", clean, err)
	}
	if isDir == 1 {
		// A directory has no content to hash. Empty rather than an error: a
		// client asking about a mixed batch should not have the whole request
		// fail because one entry was a folder.
		return "", nil
	}

	rc, err := open(ctx, spaceID, clean)
	if err != nil {
		return "", err
	}
	defer rc.Close()

	h := NewHasher()
	if _, err := io.Copy(h, rc); err != nil {
		return "", fmt.Errorf("hash %q: %w", clean, err)
	}
	sum = FormatHash(h)

	if _, err := s.SetHash(ctx, spaceID, clean, sum, etag); err != nil {
		return "", err
	}
	return sum, nil
}

// HashesFor returns cached hashes for a set of paths, without computing any.
//
// This is the batch a sync client leads with: it asks what is already known,
// and follows up on the gaps only for files it actually intends to transfer.
// Computing here instead would let one request read every byte in the space.
func (s *Scanner) HashesFor(ctx context.Context, spaceID string, paths []string) (map[string]string, error) {
	out := map[string]string{}
	if len(paths) == 0 {
		return out, nil
	}
	// Chunked to stay under SQLite's default variable limit.
	const chunk = 400
	for start := 0; start < len(paths); start += chunk {
		end := min(start+chunk, len(paths))
		batch := paths[start:end]

		args := make([]any, 0, len(batch)+1)
		args = append(args, spaceID)
		ph := ""
		for i, p := range batch {
			if i > 0 {
				ph += ","
			}
			ph += "?"
			args = append(args, p)
		}
		rows, err := s.db.QueryContext(ctx, `
			SELECT path, content_hash FROM files
			WHERE space_id = ? AND path IN (`+ph+`)
			  AND content_hash <> '' AND hash_etag = etag`, args...)
		if err != nil {
			return nil, fmt.Errorf("read hashes: %w", err)
		}
		for rows.Next() {
			var p, sum string
			if err := rows.Scan(&p, &sum); err != nil {
				rows.Close()
				return nil, fmt.Errorf("scan hash row: %w", err)
			}
			out[p] = sum
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return nil, fmt.Errorf("read hashes: %w", err)
		}
	}
	return out, nil
}

// ClearHash drops a cached hash. Used when a file is written by a path that
// cannot hash as it goes, so a stale value is never served.
func (s *Scanner) ClearHash(ctx context.Context, spaceID, filePath string) error {
	_, err := s.db.ExecContext(ctx,
		`UPDATE files SET content_hash = '', hash_etag = '' WHERE space_id = ? AND path = ?`,
		spaceID, filePath)
	if err != nil {
		return fmt.Errorf("clear hash for %q: %w", filePath, err)
	}
	return nil
}
