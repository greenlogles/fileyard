// Package version keeps previous copies of a file when it is overwritten.
//
// # How a version is made, and why it costs nothing
//
// Every write in this tree already stages into .yf/tmp and finishes with
// rename(2) (CLAUDE.md). That leaves a moment where the old content is still
// intact at its real path and the new content is a complete file elsewhere. A
// version is captured in that moment, in preference order:
//
//	link(2)   the old file gains a second name under .yf/versions. Instant, no
//	          data copied. The rename then repoints the live path at the NEW
//	          inode, so the version and the live file are separate files from
//	          that instant on -- a later in-place write from rsync or SMB
//	          reaches only the live one.
//	FICLONE   a copy-on-write clone, for filesystems that refuse hard links.
//	          Shares blocks until one side changes.
//	copy      read and write the bytes. Correct everywhere, and the only option
//	          that costs real I/O.
//
// Hard links are tried first rather than reflinks because they work on every
// POSIX filesystem and never duplicate a block, where a reflink diverges as the
// file changes. Neither is available on exFAT or a few network mounts, which is
// what the plain copy is for.
//
// # What is not versioned
//
// A file modified outside the application -- rsync writing in place, an SMB
// client saving over it -- has no version, because the previous content is gone
// before anything here learns of the change. The scanner reports the new size
// and mtime; it cannot invent the bytes that were there before. This is stated
// in the UI rather than hidden, because a versioning feature that silently
// misses the case a user cares about is worse than none.
package version

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/greenlogles/dormer/internal/auth"
	"github.com/greenlogles/dormer/internal/db"
	"github.com/greenlogles/dormer/internal/vfs"
)

// DirName is the sidecar subdirectory holding versions.
const DirName = "versions"

var (
	ErrNotFound = errors.New("no such version")
	ErrDisabled = errors.New("versioning is off for this space")
)

// Method records how a version was stored, for the admin panel and for
// diagnosing why a space is using more disk than expected.
type Method string

const (
	MethodLink  Method = "link"
	MethodClone Method = "clone"
	MethodCopy  Method = "copy"
)

// Version is one previous copy of a file.
type Version struct {
	ID        string    `json:"id"`
	SpaceID   string    `json:"spaceId"`
	Path      string    `json:"path"`
	Size      int64     `json:"size"`
	Hash      string    `json:"hash,omitempty"`
	Method    Method    `json:"method"`
	CreatedAt time.Time `json:"createdAt"`
	CreatedBy string    `json:"createdBy,omitempty"`
	// ReplacedBy names the user whose write displaced this content, which is
	// the question actually asked when someone finds a file changed.
	ReplacedBy string `json:"replacedBy,omitempty"`
}

// Policy bounds how much history is kept.
type Policy struct {
	// Keep is the maximum number of versions per file. 0 means unlimited.
	Keep int
	// MaxAge discards versions older than this. 0 means never by age.
	MaxAge time.Duration
}

type Service struct {
	db     *db.DB
	policy Policy

	// capability caches whether a space's filesystem supports linking and
	// cloning, so a fallback is discovered once rather than on every write.
	mu   sync.Mutex
	caps map[string]Method
}

func NewService(database *db.DB, policy Policy) *Service {
	return &Service{db: database, policy: policy, caps: map[string]Method{}}
}

// Capture stores the current contents of realPath as a version.
//
// It is called with the live file still in place and the replacement staged, so
// it must be quick and must not fail the write: a version that cannot be made
// is logged by the caller, never a reason to refuse the user's upload.
func (s *Service) Capture(ctx context.Context, spaceID, spaceRoot, filePath, realPath, userID string) (*Version, error) {
	fi, err := os.Stat(realPath)
	if err != nil {
		if os.IsNotExist(err) {
			// A new file, not an overwrite. Nothing to keep.
			return nil, nil
		}
		return nil, fmt.Errorf("stat %s: %w", filePath, err)
	}
	if fi.IsDir() {
		return nil, nil
	}

	dest, rel, err := s.versionPath(spaceRoot, filePath)
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(filepath.Dir(dest), 0o750); err != nil {
		return nil, fmt.Errorf("create version directory: %w", err)
	}

	method, err := s.store(spaceID, realPath, dest)
	if err != nil {
		return nil, err
	}

	v := &Version{
		ID:        auth.NewID(),
		SpaceID:   spaceID,
		Path:      filePath,
		Size:      fi.Size(),
		Method:    method,
		CreatedAt: fi.ModTime(),
		CreatedBy: userID,
	}
	if err := s.record(ctx, v, rel); err != nil {
		os.Remove(dest)
		return nil, err
	}
	return v, nil
}

// store puts the old content at dest, cheapest mechanism first.
func (s *Service) store(spaceID, src, dest string) (Method, error) {
	s.mu.Lock()
	known := s.caps[spaceID]
	s.mu.Unlock()

	// A previously discovered fallback is reused rather than re-probing: the
	// answer is a property of the filesystem and does not change under us.
	if known == MethodCopy {
		return MethodCopy, copyFile(src, dest)
	}
	if known != MethodClone {
		if err := os.Link(src, dest); err == nil {
			return MethodLink, nil
		}
	}

	if err := cloneFile(src, dest); err == nil {
		s.remember(spaceID, MethodClone)
		return MethodClone, nil
	}

	if err := copyFile(src, dest); err != nil {
		return "", err
	}
	s.remember(spaceID, MethodCopy)
	return MethodCopy, nil
}

func (s *Service) remember(spaceID string, m Method) {
	s.mu.Lock()
	s.caps[spaceID] = m
	s.mu.Unlock()
}

// versionPath mirrors the file's own path under the sidecar, so the history of
// docs/report.pdf lives in .yf/versions/docs/report.pdf/. Keeping it browsable
// matters: the disk has to make sense without the application.
func (s *Service) versionPath(spaceRoot, filePath string) (full, rel string, err error) {
	clean, err := vfs.CleanPath(filePath)
	if err != nil {
		return "", "", err
	}
	if clean == "" {
		return "", "", fmt.Errorf("cannot version the space root")
	}
	stamp := time.Now().UTC().Format("20060102T150405.000Z")
	rel = path.Join(DirName, clean, stamp)
	return filepath.Join(spaceRoot, vfs.SidecarDir, filepath.FromSlash(rel)), rel, nil
}

func (s *Service) record(ctx context.Context, v *Version, rel string) error {
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO file_versions
			(id, space_id, path, rel_path, size, hash, method, created_at, created_by)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		v.ID, v.SpaceID, v.Path, rel, v.Size, v.Hash, string(v.Method),
		v.CreatedAt.UnixMilli(), nullable(v.CreatedBy))
	if err != nil {
		return fmt.Errorf("record version: %w", err)
	}
	return nil
}

// List returns the versions of one file, newest first.
func (s *Service) List(ctx context.Context, spaceID, filePath string) ([]Version, error) {
	clean, err := vfs.CleanPath(filePath)
	if err != nil {
		return nil, err
	}
	rows, err := s.db.QueryContext(ctx, `
		SELECT id, space_id, path, size, hash, method, created_at, created_by
		FROM file_versions
		WHERE space_id = ? AND path = ?
		ORDER BY created_at DESC, id DESC`, spaceID, clean)
	if err != nil {
		return nil, fmt.Errorf("list versions: %w", err)
	}
	defer rows.Close()
	return scanVersions(rows)
}

// Open returns the content of a version.
func (s *Service) Open(ctx context.Context, spaceID, spaceRoot, versionID string) (*os.File, *Version, error) {
	v, rel, err := s.get(ctx, spaceID, versionID)
	if err != nil {
		return nil, nil, err
	}
	f, err := os.Open(filepath.Join(spaceRoot, vfs.SidecarDir, filepath.FromSlash(rel)))
	if err != nil {
		// The row outlived its file: report it as missing rather than as a
		// server error, in keeping with how a broken share link behaves.
		return nil, nil, ErrNotFound
	}
	return f, v, nil
}

// Delete removes one version.
func (s *Service) Delete(ctx context.Context, spaceID, spaceRoot, versionID string) error {
	_, rel, err := s.get(ctx, spaceID, versionID)
	if err != nil {
		return err
	}
	// File first: a row without a file is a broken listing, while a file
	// without a row is invisible clutter the pruner will not find. Neither is
	// good, but the second loses no user-visible history.
	os.Remove(filepath.Join(spaceRoot, vfs.SidecarDir, filepath.FromSlash(rel)))
	_, err = s.db.ExecContext(ctx, `DELETE FROM file_versions WHERE id = ?`, versionID)
	if err != nil {
		return fmt.Errorf("delete version: %w", err)
	}
	return nil
}

// DeleteForPath drops every version of a file, used when the file itself is
// purged from the trash for good.
func (s *Service) DeleteForPath(ctx context.Context, spaceID, spaceRoot, filePath string) error {
	versions, err := s.List(ctx, spaceID, filePath)
	if err != nil {
		return err
	}
	for _, v := range versions {
		if err := s.Delete(ctx, spaceID, spaceRoot, v.ID); err != nil {
			return err
		}
	}
	return nil
}

func (s *Service) get(ctx context.Context, spaceID, versionID string) (*Version, string, error) {
	var (
		v         Version
		rel       string
		createdAt int64
		createdBy nullString
		method    string
	)
	err := s.db.QueryRowContext(ctx, `
		SELECT id, space_id, path, rel_path, size, hash, method, created_at, created_by
		FROM file_versions WHERE id = ? AND space_id = ?`, versionID, spaceID).
		Scan(&v.ID, &v.SpaceID, &v.Path, &rel, &v.Size, &v.Hash, &method, &createdAt, &createdBy)
	if err != nil {
		return nil, "", ErrNotFound
	}
	v.Method = Method(method)
	v.CreatedAt = db.ToTime(createdAt)
	v.CreatedBy = createdBy.String
	return &v, rel, nil
}

// Prune enforces the policy across every space.
//
// Runs from the janitor. Both limits apply: the count bounds a file saved every
// few minutes by an editor, and the age bounds one edited once a year.
func (s *Service) Prune(ctx context.Context, roots func(spaceID string) (string, bool)) (int, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT id, space_id, path, rel_path, created_at
		FROM file_versions ORDER BY space_id, path, created_at DESC`)
	if err != nil {
		return 0, fmt.Errorf("read versions to prune: %w", err)
	}

	type doomed struct{ id, spaceID, rel string }
	var (
		drop    []doomed
		lastKey string
		seen    int
		cutoff  = time.Now().Add(-s.policy.MaxAge).UnixMilli()
	)
	for rows.Next() {
		var id, spaceID, p, rel string
		var createdAt int64
		if err := rows.Scan(&id, &spaceID, &p, &rel, &createdAt); err != nil {
			rows.Close()
			return 0, fmt.Errorf("scan version: %w", err)
		}
		key := spaceID + "\x00" + p
		if key != lastKey {
			lastKey, seen = key, 0
		}
		seen++

		tooMany := s.policy.Keep > 0 && seen > s.policy.Keep
		tooOld := s.policy.MaxAge > 0 && createdAt < cutoff
		if tooMany || tooOld {
			drop = append(drop, doomed{id: id, spaceID: spaceID, rel: rel})
		}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return 0, fmt.Errorf("read versions to prune: %w", err)
	}

	removed := 0
	for _, d := range drop {
		if root, ok := roots(d.spaceID); ok {
			os.Remove(filepath.Join(root, vfs.SidecarDir, filepath.FromSlash(d.rel)))
		}
		if _, err := s.db.ExecContext(ctx, `DELETE FROM file_versions WHERE id = ?`, d.id); err != nil {
			return removed, fmt.Errorf("prune version: %w", err)
		}
		removed++
	}
	return removed, nil
}

// UsageBySpace totals the bytes attributed to version history.
//
// Approximate on purpose: a hard-linked or cloned version shares blocks with
// something else, so the sum is what the history would cost if every copy were
// independent, not what df would report. The admin panel says so.
func (s *Service) UsageBySpace(ctx context.Context) (map[string]int64, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT space_id, COALESCE(SUM(size), 0) FROM file_versions GROUP BY space_id`)
	if err != nil {
		return nil, fmt.Errorf("sum version usage: %w", err)
	}
	defer rows.Close()

	out := map[string]int64{}
	for rows.Next() {
		var id string
		var bytes int64
		if err := rows.Scan(&id, &bytes); err != nil {
			return nil, err
		}
		out[id] = bytes
	}
	return out, rows.Err()
}

func copyFile(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return fmt.Errorf("open %s: %w", src, err)
	}
	defer in.Close()

	fi, err := in.Stat()
	if err != nil {
		return err
	}
	out, err := os.OpenFile(dst, os.O_WRONLY|os.O_CREATE|os.O_EXCL, fi.Mode().Perm())
	if err != nil {
		return fmt.Errorf("create %s: %w", dst, err)
	}
	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		os.Remove(dst)
		return fmt.Errorf("copy to %s: %w", dst, err)
	}
	// Synced because the live file is about to be replaced: losing both to a
	// crash would defeat the point of keeping history at all.
	if err := out.Sync(); err != nil {
		out.Close()
		os.Remove(dst)
		return fmt.Errorf("sync %s: %w", dst, err)
	}
	return out.Close()
}

// HashFile returns the SHA-256 of a file, used to skip a version when the
// content did not actually change.
func HashFile(p string) (string, error) {
	f, err := os.Open(p)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// IsVersionPath reports whether a sidecar-relative path belongs to this
// package, so the scanner and listings can keep ignoring it.
func IsVersionPath(rel string) bool {
	return rel == DirName || strings.HasPrefix(rel, DirName+"/")
}

func nullable(s string) any {
	if s == "" {
		return nil
	}
	return s
}

// Actor carries the user responsible for a write down to the point where a
// version is captured.
//
// It travels in the context rather than through every signature because the
// storage write path is deliberately ignorant of who is calling: the file
// service takes a reader and a path, not a session. Only versioning needs the
// answer, and only to label history in the UI.
type actorKey struct{}

func WithActor(ctx context.Context, userID string) context.Context {
	if userID == "" {
		return ctx
	}
	return context.WithValue(ctx, actorKey{}, userID)
}

func ActorFrom(ctx context.Context) string {
	s, _ := ctx.Value(actorKey{}).(string)
	return s
}
