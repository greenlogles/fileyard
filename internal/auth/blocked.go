package auth

import (
	"context"
	"fmt"
	"net"
	"strings"
	"time"

	"github.com/greenlogles/fileyard/internal/db"
)

// BlockedIP is an address the login throttle is holding or remembers.
type BlockedIP struct {
	IP          string     `json:"ip"`
	Failures    int        `json:"failures"`
	Strikes     int        `json:"strikes"`
	LastFailed  time.Time  `json:"lastFailed"`
	LockedUntil *time.Time `json:"lockedUntil,omitempty"`
	// Blocked is false for an address that was locked before and has served its
	// time: still remembered, so its next lock will be longer, but not shut out.
	Blocked bool `json:"blocked"`
}

// ListBlockedIPs returns addresses that are locked now or carry strikes.
func (s *Service) ListBlockedIPs(ctx context.Context) ([]BlockedIP, error) {
	now := db.Now()
	rows, err := s.db.QueryContext(ctx, `
		SELECT key, failures, strikes, last_failed, locked_until
		FROM login_attempts
		WHERE key LIKE 'ip:%' AND (strikes > 0 OR locked_until > ?)
		ORDER BY last_failed DESC`, now)
	if err != nil {
		return nil, fmt.Errorf("list blocked addresses: %w", err)
	}
	defer rows.Close()

	var out []BlockedIP
	for rows.Next() {
		var (
			key         string
			b           BlockedIP
			last        int64
			lockedUntil *int64
		)
		if err := rows.Scan(&key, &b.Failures, &b.Strikes, &last, &lockedUntil); err != nil {
			return nil, fmt.Errorf("scan blocked address: %w", err)
		}
		b.IP = strings.TrimPrefix(key, ipKeyPrefix)
		b.LastFailed = db.ToTime(last)
		if lockedUntil != nil {
			t := db.ToTime(*lockedUntil)
			b.LockedUntil = &t
			b.Blocked = *lockedUntil > now
		}
		out = append(out, b)
	}
	return out, rows.Err()
}

// UnblockIP forgets an address entirely: its lock, its failures and its
// strikes, so it starts again from the shortest lockout. It does not touch the
// per-account lock, which belongs to the account rather than the address.
func (s *Service) UnblockIP(ctx context.Context, ip string) error {
	parsed := net.ParseIP(strings.TrimSpace(ip))
	if parsed == nil {
		return fmt.Errorf("%w: not an IP address", ErrNotFound)
	}
	res, err := s.db.ExecContext(ctx, `DELETE FROM login_attempts WHERE key = ?`, ipKeyPrefix+parsed.String())
	if err != nil {
		return fmt.Errorf("unblock %s: %w", parsed, err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}
