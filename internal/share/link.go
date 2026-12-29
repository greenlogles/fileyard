// Package share implements public links: unlisted URLs that grant access to a
// file or folder without an account.
package share

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/greenlogles/fileyard/internal/auth"
	"github.com/greenlogles/fileyard/internal/db"
	"github.com/greenlogles/fileyard/internal/space"
	"github.com/greenlogles/fileyard/internal/vfs"
)

// shareThrottle bounds password guesses against one link. A share password is
// often short and memorable -- it gets read aloud or texted -- so without a cap
// an unlisted URL with a password is only as strong as that password against an
// unlimited attacker.
const (
	maxSharePasswordAttempts = 10
	sharePasswordLockout     = 15 * time.Minute
)

var (
	ErrNotFound     = errors.New("link not found")
	ErrExpired      = errors.New("link has expired")
	ErrRevoked      = errors.New("link has been revoked")
	ErrExhausted    = errors.New("link has reached its download limit")
	ErrNeedPassword = errors.New("link requires a password")
	ErrBadPassword  = errors.New("incorrect password")
	ErrNotDropbox   = errors.New("link does not accept uploads")
	ErrIsDropbox    = errors.New("link does not permit listing or download")
	ErrRateLimited  = errors.New("too many incorrect passwords; try again later")
)

// Mode distinguishes a read link from a file drop.
type Mode string

const (
	// ModeRead serves the file or folder behind the link.
	ModeRead Mode = "read"
	// ModeDrop accepts uploads and grants no listing at all, so a contributor
	// cannot enumerate what others have submitted.
	ModeDrop Mode = "drop"
)

func (m Mode) Valid() bool { return m == ModeRead || m == ModeDrop }

type Link struct {
	ID            string     `json:"id"`
	SpaceID       string     `json:"spaceId"`
	Path          string     `json:"path"`
	Mode          Mode       `json:"mode"`
	HasPassword   bool       `json:"hasPassword"`
	ExpiresAt     *time.Time `json:"expiresAt,omitempty"`
	MaxDownloads  *int       `json:"maxDownloads,omitempty"`
	DownloadCount int        `json:"downloadCount"`
	CreatedBy     string     `json:"createdBy"`
	CreatedAt     time.Time  `json:"createdAt"`
	RevokedAt     *time.Time `json:"revokedAt,omitempty"`
	// Token is set only by Create, the one moment it exists in plaintext.
	Token string `json:"token,omitempty"`
}

// Options configures a new link.
type Options struct {
	Mode         Mode
	Password     string
	ExpiresAt    *time.Time
	MaxDownloads *int
}

type Service struct {
	db     *db.DB
	access AccessChecker
	log    *slog.Logger
}

// AccessChecker is the slice of space.Service a link needs: whether its
// creator still manages what it points at.
type AccessChecker interface {
	Require(ctx context.Context, userID, spaceID, filePath string, need space.Role) (space.Role, error)
}

// NewService requires access so the creator check cannot be left unwired: a
// link is the creator's authority lent to anyone holding the URL, and it must
// lapse when that authority does.
func NewService(database *db.DB, access AccessChecker) *Service {
	if access == nil {
		panic("share.NewService: access checker is required")
	}
	return &Service{db: database, access: access, log: slog.Default()}
}

// WithLogger replaces the logger so best-effort failures stay visible.
func (s *Service) WithLogger(l *slog.Logger) *Service {
	s.log = l
	return s
}

// Create issues a link. Only the token hash is stored, so the URL must be copied
// now; it cannot be recovered later.
func (s *Service) Create(ctx context.Context, spaceID, filePath, createdBy string, opts Options) (*Link, error) {
	clean, err := vfs.CleanPath(filePath)
	if err != nil {
		return nil, err
	}
	if opts.Mode == "" {
		opts.Mode = ModeRead
	}
	if !opts.Mode.Valid() {
		return nil, fmt.Errorf("unknown share mode %q", opts.Mode)
	}
	if opts.MaxDownloads != nil && *opts.MaxDownloads < 1 {
		return nil, errors.New("download limit must be at least 1")
	}
	if opts.ExpiresAt != nil && opts.ExpiresAt.Before(time.Now()) {
		return nil, errors.New("expiry is in the past")
	}

	token, err := auth.NewToken()
	if err != nil {
		return nil, err
	}

	passwordHash := ""
	if opts.Password != "" {
		// A share password is a second factor on an already-unguessable URL, not
		// the only thing standing between an attacker and the data, so the
		// argon2 cost here is the same as for accounts but the entropy
		// requirement is deliberately not enforced.
		passwordHash, err = auth.HashPasswordContext(ctx, opts.Password, auth.DefaultParams())
		if err != nil {
			return nil, err
		}
	}

	now := db.Now()
	l := &Link{
		ID:           auth.NewID(),
		SpaceID:      spaceID,
		Path:         clean,
		Mode:         opts.Mode,
		HasPassword:  passwordHash != "",
		ExpiresAt:    opts.ExpiresAt,
		MaxDownloads: opts.MaxDownloads,
		CreatedBy:    createdBy,
		CreatedAt:    db.ToTime(now),
		Token:        token,
	}

	var expiresMs, maxDl any
	if opts.ExpiresAt != nil {
		expiresMs = opts.ExpiresAt.UnixMilli()
	}
	if opts.MaxDownloads != nil {
		maxDl = *opts.MaxDownloads
	}

	_, err = s.db.ExecContext(ctx, `
		INSERT INTO public_links
			(id, token_hash, space_id, path, mode, password_hash, expires_at, max_downloads, created_by, created_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		l.ID, auth.HashToken(token), spaceID, clean, string(opts.Mode),
		passwordHash, expiresMs, maxDl, createdBy, now)
	if err != nil {
		return nil, fmt.Errorf("create share link: %w", err)
	}
	return l, nil
}

// Resolve validates a token and returns the link.
//
// password may be empty; ErrNeedPassword tells the caller to prompt. Expiry,
// revocation, and the download limit are all checked here so no caller can
// forget one.
func (s *Service) Resolve(ctx context.Context, token, password string) (*Link, error) {
	return s.ResolveFrom(ctx, token, password, "")
}

// ResolveFrom is Resolve with the caller's address, so password guesses against
// a protected link can be throttled per link and per client.
func (s *Service) ResolveFrom(ctx context.Context, token, password, clientIP string) (*Link, error) {
	l, passwordHash, err := s.resolveToken(ctx, token, false)
	if err != nil {
		return nil, err
	}

	if passwordHash != "" {
		if password == "" {
			return nil, ErrNeedPassword
		}

		// Throttle before spending argon2 on the guess: otherwise the check
		// itself is a cheap way to load the server.
		throttleKey := "share:" + l.ID
		if clientIP != "" {
			throttleKey += ":" + clientIP
		}
		if err := s.reservePasswordAttempt(ctx, throttleKey); err != nil {
			return nil, err
		}

		ok, err := auth.VerifyPasswordContext(ctx, password, passwordHash)
		if err != nil {
			return nil, fmt.Errorf("verify share password: %w", err)
		}
		if !ok {
			return nil, ErrBadPassword
		}
		s.clearFailures(ctx, throttleKey)
	}

	l.Token = "" // never echo the token back
	return l, nil
}

// ResolveGranted validates a token after the HTTP layer has independently
// authenticated a short-lived password grant. The expected link ID binds that
// grant to one link, so a cookie issued for one protected URL cannot unlock a
// different one.
func (s *Service) ResolveGranted(ctx context.Context, token, expectedLinkID string) (*Link, error) {
	l, _, err := s.resolveToken(ctx, token, false)
	if err != nil {
		return nil, err
	}
	if l.ID != expectedLinkID {
		return nil, ErrNeedPassword
	}
	l.Token = ""
	return l, nil
}

// ResolvePassed validates a token for a visitor the HTTP layer has already
// counted: every policy except the password and the download limit, both of
// which that first download satisfied.
func (s *Service) ResolvePassed(ctx context.Context, token, expectedLinkID string) (*Link, error) {
	l, _, err := s.resolveToken(ctx, token, true)
	if err != nil {
		return nil, err
	}
	if l.ID != expectedLinkID {
		return nil, ErrNotFound
	}
	l.Token = ""
	return l, nil
}

// resolveToken loads a link and enforces every token-level policy. Password
// authentication is deliberately left to ResolveFrom or ResolveGranted.
func (s *Service) resolveToken(ctx context.Context, token string, counted bool) (*Link, string, error) {
	var (
		l            Link
		mode         string
		passwordHash string
		expiresAt    sql.NullInt64
		maxDownloads sql.NullInt64
		createdAt    int64
		revokedAt    sql.NullInt64
		creatorOff   int
	)
	err := s.db.QueryRowContext(ctx, `
		SELECT l.id, l.space_id, l.path, l.mode, l.password_hash, l.expires_at, l.max_downloads,
		       l.download_count, l.created_by, l.created_at, l.revoked_at, u.disabled
		FROM public_links l JOIN users u ON u.id = l.created_by
		WHERE l.token_hash = ?`, auth.HashToken(token)).
		Scan(&l.ID, &l.SpaceID, &l.Path, &mode, &passwordHash, &expiresAt,
			&maxDownloads, &l.DownloadCount, &l.CreatedBy, &createdAt, &revokedAt, &creatorOff)

	if errors.Is(err, sql.ErrNoRows) {
		return nil, "", ErrNotFound
	}
	if err != nil {
		return nil, "", fmt.Errorf("resolve share link: %w", err)
	}

	l.Mode = Mode(mode)
	l.HasPassword = passwordHash != ""
	l.CreatedAt = db.ToTime(createdAt)
	if expiresAt.Valid {
		t := db.ToTime(expiresAt.Int64)
		l.ExpiresAt = &t
	}
	if maxDownloads.Valid {
		n := int(maxDownloads.Int64)
		l.MaxDownloads = &n
	}
	if revokedAt.Valid {
		t := db.ToTime(revokedAt.Int64)
		l.RevokedAt = &t
		return nil, "", ErrRevoked
	}

	if l.ExpiresAt != nil && l.ExpiresAt.Before(time.Now()) {
		return nil, "", ErrExpired
	}
	if !counted && l.MaxDownloads != nil && l.DownloadCount >= *l.MaxDownloads {
		return nil, "", ErrExhausted
	}
	// The creator must still be able to publish this today. Reported as
	// not-found, like any other unavailable link, so a visitor learns nothing
	// about what happened to the person who shared it.
	if creatorOff == 1 {
		return nil, "", ErrNotFound
	}
	if _, err := s.access.Require(ctx, l.CreatedBy, l.SpaceID, l.Path, space.RoleManager); err != nil {
		if errors.Is(err, space.ErrForbidden) || errors.Is(err, space.ErrNotFound) {
			return nil, "", ErrNotFound
		}
		return nil, "", fmt.Errorf("check share creator access: %w", err)
	}
	return &l, passwordHash, nil
}

// RecordDownload increments the counter, enforcing the limit atomically.
//
// The guard is in the UPDATE rather than a read-then-write, so concurrent
// downloads of a one-shot link cannot both succeed.
func (s *Service) RecordDownload(ctx context.Context, linkID string) error {
	res, err := s.db.ExecContext(ctx, `
		UPDATE public_links SET download_count = download_count + 1
		WHERE id = ? AND revoked_at IS NULL
		  AND (max_downloads IS NULL OR download_count < max_downloads)`, linkID)
	if err != nil {
		return fmt.Errorf("record download: %w", err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrExhausted
	}
	return nil
}

// Get loads one link so a caller can authorize against the space and path it
// points at before acting on it.
func (s *Service) Get(ctx context.Context, linkID string) (*Link, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT id, space_id, path, mode, password_hash, expires_at, max_downloads,
		       download_count, created_by, created_at, revoked_at
		FROM public_links WHERE id = ?`, linkID)
	if err != nil {
		return nil, fmt.Errorf("look up link: %w", err)
	}
	defer rows.Close()

	links, err := scanLinks(rows)
	if err != nil {
		return nil, err
	}
	if len(links) == 0 {
		return nil, ErrNotFound
	}
	return &links[0], nil
}

func (s *Service) Revoke(ctx context.Context, linkID string) error {
	res, err := s.db.ExecContext(ctx,
		`UPDATE public_links SET revoked_at = ? WHERE id = ? AND revoked_at IS NULL`,
		db.Now(), linkID)
	if err != nil {
		return fmt.Errorf("revoke link: %w", err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

func (s *Service) Delete(ctx context.Context, linkID string) error {
	res, err := s.db.ExecContext(ctx, `DELETE FROM public_links WHERE id = ?`, linkID)
	if err != nil {
		return fmt.Errorf("delete link: %w", err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

// ListForSpace returns links in a space, for its sharing panel.
func (s *Service) ListForSpace(ctx context.Context, spaceID string) ([]Link, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT id, space_id, path, mode, password_hash, expires_at, max_downloads,
		       download_count, created_by, created_at, revoked_at
		FROM public_links WHERE space_id = ? ORDER BY created_at DESC`, spaceID)
	if err != nil {
		return nil, fmt.Errorf("list links: %w", err)
	}
	defer rows.Close()
	return scanLinks(rows)
}

// ListForUser returns links a user created, for their "my shares" view.
func (s *Service) ListForUser(ctx context.Context, userID string) ([]Link, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT id, space_id, path, mode, password_hash, expires_at, max_downloads,
		       download_count, created_by, created_at, revoked_at
		FROM public_links WHERE created_by = ? ORDER BY created_at DESC`, userID)
	if err != nil {
		return nil, fmt.Errorf("list links: %w", err)
	}
	defer rows.Close()
	return scanLinks(rows)
}

// PurgeExpired removes links that expired long enough ago to be uninteresting,
// keeping the table from growing without bound.
func (s *Service) PurgeExpired(ctx context.Context, grace time.Duration) (int, error) {
	cutoff := db.Now() - grace.Milliseconds()
	res, err := s.db.ExecContext(ctx,
		`DELETE FROM public_links WHERE expires_at IS NOT NULL AND expires_at < ?`, cutoff)
	if err != nil {
		return 0, fmt.Errorf("purge expired links: %w", err)
	}
	n, _ := res.RowsAffected()
	return int(n), nil
}

func scanLinks(rows *sql.Rows) ([]Link, error) {
	var out []Link
	for rows.Next() {
		var (
			l            Link
			mode         string
			passwordHash string
			expiresAt    sql.NullInt64
			maxDownloads sql.NullInt64
			createdAt    int64
			revokedAt    sql.NullInt64
		)
		if err := rows.Scan(&l.ID, &l.SpaceID, &l.Path, &mode, &passwordHash, &expiresAt,
			&maxDownloads, &l.DownloadCount, &l.CreatedBy, &createdAt, &revokedAt); err != nil {
			return nil, fmt.Errorf("scan link: %w", err)
		}
		l.Mode = Mode(mode)
		l.HasPassword = passwordHash != ""
		l.CreatedAt = db.ToTime(createdAt)
		if expiresAt.Valid {
			t := db.ToTime(expiresAt.Int64)
			l.ExpiresAt = &t
		}
		if maxDownloads.Valid {
			n := int(maxDownloads.Int64)
			l.MaxDownloads = &n
		}
		if revokedAt.Valid {
			t := db.ToTime(revokedAt.Int64)
			l.RevokedAt = &t
		}
		out = append(out, l)
	}
	return out, rows.Err()
}

// The throttle reuses the login_attempts table: it is the same shape of
// problem, and a second table would mean a second purge job and a second set of
// bugs.

func (s *Service) reservePasswordAttempt(ctx context.Context, key string) error {
	now := db.Now()
	if _, err := s.db.ExecContext(ctx, `
		DELETE FROM login_attempts
		WHERE key = ? AND (last_failed < ? OR (locked_until IS NOT NULL AND locked_until <= ?))`,
		key, now-time.Hour.Milliseconds(), now); err != nil {
		return fmt.Errorf("reset share password attempt budget: %w", err)
	}
	// Columns are table-qualified: Postgres rejects a bare reference here as
	// ambiguous.
	res, err := s.db.ExecContext(ctx, `
		INSERT INTO login_attempts (key, failures, first_failed, last_failed, locked_until)
		VALUES (?, 1, ?, ?, NULL)
		ON CONFLICT (key) DO UPDATE SET
			failures = login_attempts.failures + 1,
			last_failed = excluded.last_failed,
			locked_until = CASE
				WHEN login_attempts.failures + 1 >= ? THEN ?
				ELSE login_attempts.locked_until
			END
		WHERE login_attempts.failures < ?
		  AND (login_attempts.locked_until IS NULL OR login_attempts.locked_until <= ?)`,
		key, now, now, maxSharePasswordAttempts, now+sharePasswordLockout.Milliseconds(),
		maxSharePasswordAttempts, now)
	if err != nil {
		return fmt.Errorf("reserve share password attempt: %w", err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrRateLimited
	}
	return nil
}

func (s *Service) clearFailures(ctx context.Context, key string) {
	s.db.ExecContext(ctx, `DELETE FROM login_attempts WHERE key = ?`, key)
}
