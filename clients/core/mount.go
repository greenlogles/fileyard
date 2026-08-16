package core

import (
	"fmt"
	"path"
	"strings"
)

// Mode is how one mount materializes files.
//
// This is a property of each mount rather than of the client, which is the
// central design choice here. A user has one library too large for the laptop
// and one working folder they need on a plane, and any client that makes them
// choose once, globally, is wrong for one of the two. So: a space can be a
// virtual drive, another space a synced folder, and a subfolder inside the
// virtual one pinned for offline use.
type Mode string

const (
	// ModeVirtual shows every file but stores only what has been opened or
	// pinned. Right for a library larger than the disk.
	ModeVirtual Mode = "virtual"
	// ModeSync keeps real files on disk, both directions. Right for a working
	// folder that must be fast and must work offline.
	//
	// Not merely "virtual with everything pinned": a synced folder is a plain
	// directory that works with no filesystem driver at all, so it keeps
	// working if the client is uninstalled, and it survives a machine where the
	// OS mechanism is unavailable.
	ModeSync Mode = "sync"
)

func ParseMode(s string) (Mode, error) {
	switch Mode(strings.ToLower(strings.TrimSpace(s))) {
	case ModeVirtual:
		return ModeVirtual, nil
	case ModeSync:
		return ModeSync, nil
	}
	return "", fmt.Errorf("unknown mode %q: want virtual or sync", s)
}

// Mount is one space, or one folder inside a space, materialized locally.
type Mount struct {
	// ID identifies this mount in the client's own state. Not the server's
	// space id, because the same space may be mounted twice -- a virtual drive
	// over the whole thing and a synced copy of one folder inside it, which is
	// a combination worth supporting rather than forbidding.
	ID string `json:"id"`

	SpaceID string `json:"spaceId"`
	// Prefix restricts the mount to a subtree of the space. Empty is the whole
	// space. Server-relative, forward slashes.
	Prefix string `json:"prefix,omitempty"`

	// LocalPath is where it appears on this machine.
	LocalPath string `json:"localPath"`
	Mode      Mode   `json:"mode"`

	// Cursor is the journal position this mount has applied. Persisted, so a
	// restart resumes rather than re-walking the tree.
	//
	// Zero is a real cursor meaning "from the beginning of retained history",
	// and is different from never having synced -- see Synced.
	Cursor int64 `json:"cursor"`
	// Synced records that the initial tree walk finished. Until it has, the
	// cursor means nothing and a restart must walk again: a client that
	// resumed from a cursor without its initial state would silently miss
	// every file that existed before it first connected.
	Synced bool `json:"synced"`

	// Pins are per-path overrides within this mount, for ModeVirtual. A pinned
	// folder applies to everything beneath it unless overridden deeper.
	Pins map[string]string `json:"pins,omitempty"`

	// MaxCacheBytes bounds hydrated content for ModeVirtual. Zero means no
	// limit, and the disk fills until the OS complains -- which is the correct
	// default only because every platform's own eviction is better informed
	// than ours. Set it when the OS does not evict.
	MaxCacheBytes int64 `json:"maxCacheBytes,omitempty"`
}

// Validate reports whether a mount is usable, before anything touches the disk.
func (m Mount) Validate() error {
	if m.SpaceID == "" {
		return fmt.Errorf("mount %s: no space", m.ID)
	}
	if m.LocalPath == "" {
		return fmt.Errorf("mount %s: no local path", m.ID)
	}
	if _, err := ParseMode(string(m.Mode)); err != nil {
		return fmt.Errorf("mount %s: %w", m.ID, err)
	}
	if strings.HasPrefix(m.Prefix, "/") || strings.Contains(m.Prefix, "..") {
		return fmt.Errorf("mount %s: prefix %q must be relative and must not escape the space",
			m.ID, m.Prefix)
	}
	return nil
}

// Remote turns a path inside this mount into the server path it refers to.
func (m Mount) Remote(local string) string {
	local = strings.TrimPrefix(path.Clean("/"+strings.ReplaceAll(local, "\\", "/")), "/")
	if m.Prefix == "" {
		return local
	}
	if local == "" {
		return m.Prefix
	}
	return m.Prefix + "/" + local
}

// Local turns a server path into a path inside this mount, and reports whether
// it belongs to this mount at all.
//
// The second return is what keeps a prefixed mount honest: the journal carries
// every change in the space, and a mount rooted at a subfolder must ignore the
// rest rather than materialize it somewhere arbitrary.
func (m Mount) Local(remote string) (string, bool) {
	if m.Prefix == "" {
		return remote, true
	}
	if remote == m.Prefix {
		return "", true
	}
	// The separator check matters: a mount of "Docs" must not swallow "Docs2".
	if rest, ok := strings.CutPrefix(remote, m.Prefix+"/"); ok {
		return rest, true
	}
	return "", false
}

// PinFor resolves the pin state for a path, walking up to the nearest ancestor
// that has one. Deeper wins, so a single online-only file inside a pinned
// folder is expressible.
func (m Mount) PinFor(local string) string {
	if len(m.Pins) == 0 {
		return ""
	}
	p := strings.Trim(local, "/")
	for {
		if v, ok := m.Pins[p]; ok {
			return v
		}
		if p == "" {
			return ""
		}
		i := strings.LastIndex(p, "/")
		if i < 0 {
			p = ""
			continue
		}
		p = p[:i]
	}
}
