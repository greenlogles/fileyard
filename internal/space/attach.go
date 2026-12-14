package space

import (
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"
)

// AttachEntry is one item of FILEYARD_ATTACH: a folder to serve as a space, or
// a folder whose every subfolder is one.
type AttachEntry struct {
	// Raw is the entry as the operator wrote it. It is what a discovered space
	// records as its origin, so the admin panel can name the line responsible.
	Raw string `json:"entry"`
	// Dir is absolute and, once CheckAttach has run, symlink-resolved.
	Dir string `json:"dir"`
	// Split makes each immediate subfolder of Dir its own space ("dir/*").
	Split bool `json:"split"`
	// ReadOnly refuses writes to every space from this entry ("?readonly=1").
	ReadOnly bool `json:"readOnly"`
	// NoThumbs turns thumbnails off ("?thumbs=0"), for folders an app already
	// makes its own previews for -- and which may import .yf/thumbs as photos.
	NoThumbs bool `json:"noThumbs"`
	// Snapshots shows the ZFS snapshots of each space's dataset as file
	// history ("?snapshots=1"). Opt-in because it reads .zfs/snapshot, which
	// inside a container works only with rslave bind propagation.
	Snapshots bool `json:"snapshots"`
}

// ParseAttach reads FILEYARD_ATTACH. Entries are separated like PATH -- by ':'
// on Unix -- because that is the separator an operator already knows paths
// cannot be split on safely.
//
// Options are deliberately few and unknown ones are refused: a typo such as
// "readonyl=1" must not leave a backup target writable.
func ParseAttach(v string) ([]AttachEntry, error) {
	var out []AttachEntry
	for _, raw := range filepath.SplitList(v) {
		raw = strings.TrimSpace(raw)
		if raw == "" {
			continue
		}
		e := AttachEntry{Raw: raw}
		dir, query, hasQuery := strings.Cut(raw, "?")
		if hasQuery {
			opts, err := url.ParseQuery(query)
			if err != nil {
				return nil, fmt.Errorf("attach entry %q: options: %w", raw, err)
			}
			for key, vals := range opts {
				val := vals[len(vals)-1]
				on, ok := parseFlag(val)
				if !ok {
					return nil, fmt.Errorf("attach entry %q: %s=%q is not 0 or 1", raw, key, val)
				}
				switch key {
				case "readonly":
					e.ReadOnly = on
				case "thumbs":
					e.NoThumbs = !on
				case "snapshots":
					e.Snapshots = on
				default:
					return nil, fmt.Errorf("attach entry %q: unknown option %q (known: readonly, thumbs, snapshots)", raw, key)
				}
			}
		}
		if rest, ok := strings.CutSuffix(dir, "/*"); ok {
			e.Split = true
			dir = rest
		} else if strings.Contains(dir, "*") {
			return nil, fmt.Errorf("attach entry %q: only a trailing /* is supported", raw)
		}
		if !filepath.IsAbs(dir) {
			return nil, fmt.Errorf("attach entry %q: the path must be absolute", raw)
		}
		e.Dir = filepath.Clean(dir)
		if e.Dir == string(filepath.Separator) {
			return nil, fmt.Errorf("attach entry %q: refusing to serve the filesystem root", raw)
		}
		out = append(out, e)
	}
	return out, nil
}

func parseFlag(v string) (bool, bool) {
	switch strings.ToLower(strings.TrimSpace(v)) {
	case "1", "true", "yes", "on":
		return true, true
	case "0", "false", "no", "off":
		return false, true
	}
	return false, false
}

// CheckAttach resolves every entry's folder and refuses overlaps, among the
// entries and with the data directory.
//
// Two spaces over the same files would mean two index rows, two journals and
// two thumbnails per file, with a share link pointing at only one of them. The
// comparison is between resolved paths, so a symlink cannot smuggle an
// overlap past it. A folder that does not exist yet is compared as written:
// discovery tolerates it (the dataset may mount later), and so does this.
func CheckAttach(entries []AttachEntry, dataDir string) error {
	data, err := resolveDir(dataDir)
	if err != nil {
		return err
	}
	for i := range entries {
		dir, err := resolveDir(entries[i].Dir)
		if err != nil {
			return fmt.Errorf("attach entry %q: %w", entries[i].Raw, err)
		}
		entries[i].Dir = dir
		if within(dir, data) || within(data, dir) {
			return fmt.Errorf("attach entry %q overlaps the data directory %s; "+
				"a folder can be served by only one space", entries[i].Raw, data)
		}
		for j := range i {
			if within(dir, entries[j].Dir) || within(entries[j].Dir, dir) {
				return fmt.Errorf("attach entries %q and %q overlap; "+
					"a folder can be served by only one space", entries[j].Raw, entries[i].Raw)
			}
		}
	}
	return nil
}

func resolveDir(p string) (string, error) {
	abs, err := filepath.Abs(p)
	if err != nil {
		return "", err
	}
	real, err := filepath.EvalSymlinks(abs)
	if errors.Is(err, os.ErrNotExist) {
		return abs, nil
	}
	return real, err
}

// within reports whether p is base or below it.
func within(p, base string) bool {
	if p == base {
		return true
	}
	rel, err := filepath.Rel(base, p)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}
