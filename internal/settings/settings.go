// Package settings stores the configuration an admin may change at runtime.
//
// Precedence is deliberate and one-directional: a value the operator pinned with
// a flag or an environment variable always wins, and the admin panel shows it
// read-only. Letting the UI override a pinned value would produce the worst
// possible behaviour -- the change appears to work, and then silently reverts at
// the next restart when the compose file is read again.
//
// Only settings that are safe to change without a restart belong here. Anything
// read once at startup (the listen address, the database DSN) would need the
// process restarted to take effect, so offering it in a web form would be a lie.
package settings

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strconv"
	"time"

	"github.com/greenlogles/fileyard/internal/db"
)

// Keys of the settings this package understands.
const (
	KeyRescanInterval = "rescan-interval"
	// KeyOIDC holds the single sign-on provider as JSON; see oidc.Manager.
	KeyOIDC = "oidc"
	// KeyDiskAlert holds which full disks admins were already told about, so a
	// restart does not tell them again. Not something to edit.
	KeyDiskAlert   = "disk-alert"
	KeyUpdateCheck = "update-check"
	// KeyUpdateState is what the last check found; see the update package.
	KeyUpdateState = "update-state"
)

// Bounds on what an admin may set, mirroring the flag validation. A rescan more
// often than once a minute would keep a large tree permanently busy walking
// itself, which costs more than the staleness it removes.
const (
	MinRescanInterval = time.Minute
	MaxRescanInterval = 30 * 24 * time.Hour
)

type Store struct {
	db *db.DB
}

func New(database *db.DB) *Store { return &Store{db: database} }

// Get returns a stored value, or "" when nothing has been stored.
func (s *Store) Get(ctx context.Context, key string) (string, error) {
	var v string
	err := s.db.QueryRowContext(ctx, `SELECT value FROM settings WHERE key = ?`, key).Scan(&v)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("read setting %s: %w", key, err)
	}
	return v, nil
}

// Set stores a value, recording who changed it for the audit trail.
func (s *Store) Set(ctx context.Context, key, value, userID string) error {
	var by any
	if userID != "" {
		by = userID
	}
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO settings (key, value, updated_at, updated_by)
		VALUES (?, ?, ?, ?)
		ON CONFLICT (key) DO UPDATE SET
			value = excluded.value,
			updated_at = excluded.updated_at,
			updated_by = excluded.updated_by`,
		key, value, db.Now(), by)
	if err != nil {
		return fmt.Errorf("write setting %s: %w", key, err)
	}
	return nil
}

// RescanInterval resolves the effective interval.
//
// fallback is the configured value, which is either the operator's pinned
// choice or the built-in default; the stored value is consulted only when the
// caller says the setting is editable. A malformed or out-of-range stored value
// falls back rather than failing: the scan is the correctness guarantee, so it
// must keep running whatever the settings table contains.
func (s *Store) RescanInterval(ctx context.Context, fallback time.Duration, editable bool) time.Duration {
	if !editable {
		return fallback
	}
	raw, err := s.Get(ctx, KeyRescanInterval)
	if err != nil || raw == "" {
		return fallback
	}
	d, err := time.ParseDuration(raw)
	if err != nil || d < MinRescanInterval || d > MaxRescanInterval {
		return fallback
	}
	return d
}

// UpdateCheck resolves whether to look for new versions, like RescanInterval.
func (s *Store) UpdateCheck(ctx context.Context, fallback, editable bool) bool {
	if !editable {
		return fallback
	}
	raw, err := s.Get(ctx, KeyUpdateCheck)
	if err != nil {
		// The answer may have been no.
		return false
	}
	if on, err := strconv.ParseBool(raw); err == nil {
		return on
	}
	return fallback
}

// ValidateRescanInterval checks a value from the admin panel.
func ValidateRescanInterval(raw string) (time.Duration, error) {
	d, err := time.ParseDuration(raw)
	if err != nil {
		return 0, fmt.Errorf("not a duration: %q -- use a form like 15m, 1h, or 6h", raw)
	}
	if d < MinRescanInterval {
		return 0, fmt.Errorf("too frequent: %s is below the %s minimum", d, MinRescanInterval)
	}
	if d > MaxRescanInterval {
		return 0, fmt.Errorf("too rare: %s is above the %s maximum", d, MaxRescanInterval)
	}
	return d, nil
}
