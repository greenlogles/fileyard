package index

import (
	"context"
	"errors"
	"fmt"
	"io"
	"time"
)

// Background hash backfill.
//
// Files that arrived over rsync, SMB, or a restore are indexed by a scan, which
// deliberately never hashes -- touching every byte on a schedule is what makes a
// large tree unscannable, and is why the etag is size+mtime. So they sit
// indexed and unhashed, and a sync client meeting a large out-of-band library
// has to force a read per file, one request at a time.
//
// This closes that gap without putting hashing back on the scanning path. It is
// a slow, resumable sweep with three properties that matter more than speed:
//
//   - It never competes with a user. One file at a time by default, with a
//     pause between batches, because the disk it is reading is the same disk
//     someone is streaming a video from.
//   - It is resumable and idempotent. Progress is the `content_hash` column
//     itself, not a cursor, so a restart mid-sweep costs nothing and there is no
//     bookkeeping to get out of step with reality.
//   - It never blocks anything. A file that cannot be read is skipped and
//     retried on a later pass; a permission problem on one file must not stop
//     the sweep for the whole install.
//
// It is a catch-up mechanism, not a guarantee. Nothing depends on it having
// finished: the on-demand path (Scanner.Hash) is what a client falls back to,
// and it is always correct.

// ErrBackfillRunning reports that a sweep is already in progress.
var ErrBackfillRunning = errors.New("a hash backfill is already running")

// BackfillOptions tunes the sweep.
type BackfillOptions struct {
	// Batch is how many files are hashed before pausing. Small on purpose: this
	// is background work, and a long uninterrupted run of reads is exactly what
	// makes a user's streaming stutter.
	Batch int
	// Pause is how long to wait between batches. This is the whole throttle,
	// and it is a crude one -- it bounds how often reads happen, not how much
	// bandwidth they take. A single very large file is still read as fast as
	// the disk allows.
	Pause time.Duration
	// MaxFileSize skips files larger than this, when set. Hashing a 50 GB disk
	// image to service a sync client that may never ask about it is a poor
	// trade; on-demand hashing still covers it if a client does.
	MaxFileSize int64
}

// BackfillResult reports one pass.
type BackfillResult struct {
	Hashed  int
	Skipped int
	Bytes   int64
}

// PendingHashes counts indexed files with no usable hash. Used to report
// progress rather than to drive the sweep, which finds its own work.
func (s *Scanner) PendingHashes(ctx context.Context) (int64, error) {
	var n int64
	err := s.db.QueryRowContext(ctx, `
		SELECT count(*) FROM files
		WHERE is_dir = 0 AND size > 0 AND (content_hash = '' OR hash_etag <> etag)`).Scan(&n)
	if err != nil {
		return 0, fmt.Errorf("count pending hashes: %w", err)
	}
	return n, nil
}

// BackfillHashes hashes indexed files that have none, until the work runs out
// or ctx is cancelled.
//
// open resolves a file's bytes; it is supplied by the caller for the same
// reason Scanner.Hash takes one -- the index has no idea how to read from a
// bucket.
func (s *Scanner) BackfillHashes(ctx context.Context, opts BackfillOptions, open HashOpener) (*BackfillResult, error) {
	if opts.Batch <= 0 {
		opts.Batch = 16
	}
	if opts.Pause <= 0 {
		opts.Pause = 5 * time.Second
	}

	// One sweep at a time. The janitor runs this on a schedule, and a sweep of a
	// large library can outlast the interval; two of them would read the same
	// files twice and double the load this is trying to keep small.
	s.mu.Lock()
	if s.backfilling {
		s.mu.Unlock()
		return nil, ErrBackfillRunning
	}
	s.backfilling = true
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		s.backfilling = false
		s.mu.Unlock()
	}()

	res := &BackfillResult{}
	for {
		if err := ctx.Err(); err != nil {
			return res, err
		}
		batch, err := s.pendingHashBatch(ctx, opts.Batch, opts.MaxFileSize)
		if err != nil {
			return res, err
		}
		if len(batch) == 0 {
			return res, nil
		}

		progressed := 0
		for _, f := range batch {
			if err := ctx.Err(); err != nil {
				return res, err
			}
			hashed, err := s.hashOne(ctx, f, open)
			switch {
			case err != nil:
				// Skipped, not fatal. A file removed since the batch was read,
				// or one the server cannot open, must not stop the sweep for
				// every other file on the install. The next pass tries again.
				res.Skipped++
				s.log.Debug("backfill skipped a file",
					"space", f.SpaceID, "path", f.Path, "error", err)
			case hashed:
				progressed++
				res.Hashed++
				res.Bytes += f.Size
			default:
				// Read fine, but the row had moved on before the hash could be
				// stored. Not progress: the file is still pending.
				res.Skipped++
			}
		}

		// A batch that hashed nothing means every file in it failed, and the
		// query is ordered, so the next batch would be the same files forever.
		// Stop and let the next scheduled sweep try again -- an unreadable file
		// must not turn into an infinite read loop.
		if progressed == 0 {
			s.log.Warn("hash backfill made no progress; stopping this pass",
				"attempted", len(batch))
			return res, nil
		}

		select {
		case <-ctx.Done():
			return res, ctx.Err()
		case <-time.After(opts.Pause):
		}
	}
}

// pendingHashBatch returns the next files needing a hash.
//
// Smallest first. A client asking about a large out-of-band library gets useful
// answers soonest that way, and a single enormous file cannot hold up the head
// of the queue for everything behind it.
func (s *Scanner) pendingHashBatch(ctx context.Context, limit int, maxSize int64) ([]Entry, error) {
	query := `
		SELECT id, space_id, path, size, etag FROM files
		WHERE is_dir = 0 AND size > 0 AND (content_hash = '' OR hash_etag <> etag)`
	args := []any{}
	if maxSize > 0 {
		query += ` AND size <= ?`
		args = append(args, maxSize)
	}
	query += ` ORDER BY size LIMIT ?`
	args = append(args, limit)

	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("find files needing a hash: %w", err)
	}
	defer rows.Close()

	var out []Entry
	for rows.Next() {
		var e Entry
		if err := rows.Scan(&e.ID, &e.SpaceID, &e.Path, &e.Size, &e.ETag); err != nil {
			return nil, fmt.Errorf("scan pending hash row: %w", err)
		}
		out = append(out, e)
	}
	return out, rows.Err()
}

// hashOne hashes a single pending file. It reports false without an error when
// the file changed underneath it, which is not a failure -- the write that
// changed it will have left a new row for a later pass.
func (s *Scanner) hashOne(ctx context.Context, e Entry, open HashOpener) (bool, error) {
	rc, err := open(ctx, e.SpaceID, e.Path)
	if err != nil {
		return false, err
	}
	defer rc.Close()

	h := NewHasher()
	if _, err := io.Copy(h, rc); err != nil {
		return false, fmt.Errorf("hash %q: %w", e.Path, err)
	}
	// Against the etag read with the row, not one taken now: if the file has
	// been rewritten since, SetHash matches nothing and the hash is discarded
	// rather than cached against content it does not describe.
	return s.SetHash(ctx, e.SpaceID, e.Path, FormatHash(h), e.ETag)
}
