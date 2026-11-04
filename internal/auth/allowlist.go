package auth

import (
	"context"
	"errors"
	"fmt"
	"net/netip"
	"slices"
	"strings"
	"time"

	"github.com/greenlogles/fileyard/internal/db"
)

var (
	ErrInvalidCIDR = errors.New("not a valid IP address or network")
	// ErrAllowlistPinned is returned when asked to remove a network that only
	// the server's configuration lists.
	ErrAllowlistPinned = errors.New("that network is set in the server configuration")
)

const (
	// AllowCIDRsEnv and AllowPrivateEnv name the settings, for messages.
	AllowCIDRsEnv   = "FILEYARD_LOGIN_ALLOW_CIDRS"
	AllowPrivateEnv = "FILEYARD_LOGIN_ALLOW_PRIVATE"
)

// Prefixes shorter than this would exempt a large part of the internet. The
// seeded private ranges (/8 and fc00::/7) are the widest that make sense.
const (
	minAllowBits4 = 8
	minAllowBits6 = 7
)

// AllowedNetwork is an address range exempt from the per-address lockout.
type AllowedNetwork struct {
	CIDR      string    `json:"cidr"`
	Note      string    `json:"note"`
	CreatedAt time.Time `json:"createdAt"`
	// Builtin marks the ranges seeded at install, which were not added by anyone.
	Builtin bool `json:"builtin"`
	// Source names the setting that lists this network when it comes from the
	// server's configuration rather than the database. Such an entry is read-only.
	Source string `json:"source,omitempty"`
	// OffBy names the setting that is currently ignoring a built-in range.
	OffBy string `json:"offBy,omitempty"`
}

// ConfigureLoginAllowlist applies the startup settings: a comma-separated list
// of addresses and networks that are always exempt, and whether the built-in
// private ranges count. An entry that does not parse is an error rather than
// skipped -- a typo that silently left an address throttled, or worse widened
// the list, is not something to discover later.
func (s *Service) ConfigureLoginAllowlist(csv string, allowPrivate bool) error {
	var prefixes []netip.Prefix
	seen := map[netip.Prefix]bool{}
	for _, raw := range strings.Split(csv, ",") {
		if strings.TrimSpace(raw) == "" {
			continue
		}
		p, err := parseAllowCIDR(raw)
		if err != nil {
			return fmt.Errorf("%s: %w", AllowCIDRsEnv, err)
		}
		if !seen[p] {
			seen[p] = true
			prefixes = append(prefixes, p)
		}
	}
	s.allowEnv = prefixes
	s.allowPrivate = allowPrivate
	return nil
}

func parseAllowCIDR(raw string) (netip.Prefix, error) {
	raw = strings.TrimSpace(raw)
	var p netip.Prefix
	if strings.Contains(raw, "/") {
		var err error
		if p, err = netip.ParsePrefix(raw); err != nil {
			return p, fmt.Errorf("%w: %q", ErrInvalidCIDR, raw)
		}
	} else {
		a, err := netip.ParseAddr(raw)
		if err != nil {
			return p, fmt.Errorf("%w: %q", ErrInvalidCIDR, raw)
		}
		a = a.Unmap()
		p = netip.PrefixFrom(a, a.BitLen())
	}
	p = netip.PrefixFrom(p.Addr().Unmap(), p.Bits()).Masked()
	if p.Addr().Is4In6() || !p.IsValid() {
		return p, fmt.Errorf("%w: %q", ErrInvalidCIDR, raw)
	}
	min := minAllowBits6
	if p.Addr().Is4() {
		min = minAllowBits4
	}
	if p.Bits() < min {
		return p, fmt.Errorf("%w: %s is too broad; use /%d or narrower", ErrInvalidCIDR, p, min)
	}
	return p, nil
}

// ListAllowlist returns the exempt networks, built-in ones first.
func (s *Service) ListAllowlist(ctx context.Context) ([]AllowedNetwork, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT cidr, note, created_at FROM login_allowlist ORDER BY created_at, cidr`)
	if err != nil {
		return nil, fmt.Errorf("list login allowlist: %w", err)
	}
	defer rows.Close()
	var out []AllowedNetwork
	for rows.Next() {
		var (
			n  AllowedNetwork
			at int64
		)
		if err := rows.Scan(&n.CIDR, &n.Note, &at); err != nil {
			return nil, fmt.Errorf("scan login allowlist: %w", err)
		}
		n.Builtin = at == 0
		n.CreatedAt = db.ToTime(at)
		if n.Builtin && !s.allowPrivate {
			n.OffBy = AllowPrivateEnv + "=false"
		}
		out = append(out, n)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	for _, p := range s.allowEnv {
		out = append(out, AllowedNetwork{CIDR: p.String(), Source: AllowCIDRsEnv})
	}
	return out, nil
}

// AddAllowlist exempts an address or network. Adding one that is already listed
// just updates its note. It returns the normalised form that was stored.
func (s *Service) AddAllowlist(ctx context.Context, raw, note string) (string, error) {
	p, err := parseAllowCIDR(raw)
	if err != nil {
		return "", err
	}
	if len(note) > 200 {
		note = note[:200]
	}
	if _, err := s.db.ExecContext(ctx, `
		INSERT INTO login_allowlist (cidr, note, created_at) VALUES (?, ?, ?)
		ON CONFLICT (cidr) DO UPDATE SET note = excluded.note`,
		p.String(), strings.TrimSpace(note), db.Now()); err != nil {
		return "", fmt.Errorf("add to login allowlist: %w", err)
	}
	return p.String(), nil
}

// RemoveAllowlist stops exempting a network. Entries are stored in normalised
// form, so the caller may pass any spelling of it.
func (s *Service) RemoveAllowlist(ctx context.Context, raw string) error {
	p, err := parseAllowCIDR(raw)
	if err != nil {
		return err
	}
	res, err := s.db.ExecContext(ctx, `DELETE FROM login_allowlist WHERE cidr = ?`, p.String())
	if err != nil {
		return fmt.Errorf("remove from login allowlist: %w", err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		if slices.Contains(s.allowEnv, p) {
			return fmt.Errorf("%w (%s); change it there", ErrAllowlistPinned, AllowCIDRsEnv)
		}
		return ErrNotFound
	}
	return nil
}

// loginExempt reports whether ip is on the allowlist. A failure to read the
// list counts as "not exempt": the safe direction for a security control.
func (s *Service) loginExempt(ctx context.Context, ip string) bool {
	addr, err := netip.ParseAddr(ip)
	if err != nil {
		return false
	}
	addr = addr.Unmap()
	for _, p := range s.allowEnv {
		if p.Contains(addr) {
			return true
		}
	}
	rows, err := s.db.QueryContext(ctx, `SELECT cidr, created_at FROM login_allowlist`)
	if err != nil {
		return false
	}
	defer rows.Close()
	for rows.Next() {
		var (
			c  string
			at int64
		)
		if rows.Scan(&c, &at) != nil {
			continue
		}
		if at == 0 && !s.allowPrivate {
			continue
		}
		if p, err := netip.ParsePrefix(c); err == nil && p.Contains(addr) {
			return true
		}
	}
	return false
}
