// Package quota tracks and enforces per-user storage limits.
//
// A quota is charged to a space's owner, never to whoever happens to write a
// file. files carries no per-file uploader column -- spaces already have an
// owner, and a shared space's storage cost belongs to whoever created it and
// decided to share it, the same person already accountable for its members
// and grants.
package quota

import (
	"context"
	"errors"
	"fmt"

	"github.com/greenlogles/fileyard/internal/auth"
	"github.com/greenlogles/fileyard/internal/db"
)

// ErrExceeded is returned by CheckAdd when the addition would not fit.
var ErrExceeded = errors.New("quota exceeded")

// Service computes usage and enforces the limit set on auth.User.QuotaBytes.
type Service struct {
	db   *db.DB
	auth *auth.Service
}

// UsageBreakdown separates bytes that are currently visible from recoverable
// history. Total is the amount charged to quota; rebuildable caches are not
// included because they are server overhead rather than user data.
type UsageBreakdown struct {
	LiveBytes    int64 `json:"liveBytes"`
	TrashBytes   int64 `json:"trashBytes"`
	VersionBytes int64 `json:"versionBytes"`
}

func (u UsageBreakdown) Total() int64 {
	return u.LiveBytes + u.TrashBytes + u.VersionBytes
}

func New(database *db.DB, authSvc *auth.Service) *Service {
	return &Service{db: database, auth: authSvc}
}

// Usage sums the bytes ownerID is charged for: current files in spaces they
// own, trashed items (a soft delete is still disk until it purges), and kept
// file versions. Thumbnails, upload staging, and every other rebuildable
// cache under .yf/ are deliberately excluded -- they are not user data, and
// counting them would make deleting a photo look like it freed nothing until
// its thumbnail happened to be evicted.
func (s *Service) Usage(ctx context.Context, ownerID string) (int64, error) {
	usage, err := s.Breakdown(ctx, ownerID)
	return usage.Total(), err
}

// usageQuery reads file and version sizes from idx_files_usage and
// idx_file_versions_usage alone. The web UI asks once a minute per open tab, so
// a change that sends it back to the table rows is felt on every large library.
const usageQuery = `
	SELECT
		COALESCE((SELECT SUM(f.size) FROM files f
			JOIN spaces sp ON sp.id = f.space_id
			WHERE sp.owner_id = ? AND f.is_dir = 0), 0),
		COALESCE((SELECT SUM(t.size) FROM trash t
			JOIN spaces sp ON sp.id = t.space_id
			WHERE sp.owner_id = ? AND t.is_dir = 0), 0),
		COALESCE((SELECT SUM(v.size) FROM file_versions v
			JOIN spaces sp ON sp.id = v.space_id
			WHERE sp.owner_id = ?), 0)
`

// Breakdown returns the components charged to an owner's quota.
func (s *Service) Breakdown(ctx context.Context, ownerID string) (UsageBreakdown, error) {
	var usage UsageBreakdown
	err := s.db.QueryRowContext(ctx, usageQuery, ownerID, ownerID, ownerID).Scan(&usage.LiveBytes, &usage.TrashBytes, &usage.VersionBytes)
	if err != nil {
		return UsageBreakdown{}, fmt.Errorf("compute usage for %s: %w", ownerID, err)
	}
	return usage, nil
}

// CheckAdd reports whether ownerID has room for addBytes more.
//
// addBytes may be zero or negative -- a shrink, an overwrite with a smaller
// file, or a delete -- and that is never refused; only a net increase can run
// into a limit. A user whose QuotaBytes is 0 always has room, the same
// "0 means unlimited" convention --max-upload-bytes already uses.
func (s *Service) CheckAdd(ctx context.Context, ownerID string, addBytes int64) error {
	if addBytes <= 0 {
		return nil
	}
	owner, err := s.auth.GetUser(ctx, ownerID)
	if err != nil {
		return fmt.Errorf("resolve quota owner: %w", err)
	}
	if owner.QuotaBytes <= 0 {
		return nil
	}
	used, err := s.Usage(ctx, ownerID)
	if err != nil {
		return err
	}
	if used+addBytes > owner.QuotaBytes {
		return fmt.Errorf("%w: %s used of %s, %s more would not fit",
			ErrExceeded, humanBytes(used), humanBytes(owner.QuotaBytes), humanBytes(addBytes))
	}
	return nil
}

func humanBytes(n int64) string {
	const unit = 1024
	if n < unit {
		return fmt.Sprintf("%d B", n)
	}
	div, exp := int64(unit), 0
	for v := n / unit; v >= unit; v /= unit {
		div *= unit
		exp++
	}
	return fmt.Sprintf("%.1f %ciB", float64(n)/float64(div), "KMGTPE"[exp])
}
