package space

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/greenlogles/fileyard/internal/auth"
	"github.com/greenlogles/fileyard/internal/db"
	"github.com/greenlogles/fileyard/internal/snapshot"
	"github.com/greenlogles/fileyard/internal/storage"
)

// Space origins.
const (
	OriginCreated    = "created"
	OriginDiscovered = "discovered"
)

// Reasons a space is read-only, as reported in Space.ReadOnly.
const (
	ReadOnlyServer = "server" // the attach entry says readonly=1
	ReadOnlyMount  = "mount"  // the folder is on a read-only mount
	// ReadOnlyPermission is a folder this process may read but not write,
	// typically one created by root on the host. Served read-only rather than
	// refused: opening it writable fails at the first sidecar mkdir.
	ReadOnlyPermission = "permission"
)

// DefaultMissingGrace is how long a discovered folder may be missing before its
// space is deleted. Long enough to cover a reboot, a late ZFS mount or a
// propagation gap, none of which should cost a space its members and shares.
const DefaultMissingGrace = 24 * time.Hour

// discovery is the configuration behind Discover.
type discovery struct {
	entries  []AttachEntry
	cacheDir string
	grace    time.Duration
	log      *slog.Logger
	last     []EntryStatus
}

// attachState is what the last discovery pass learnt about one discovered
// space. It describes the host right now, so it is kept in memory and never
// stored: a stored copy would only go stale.
type attachState struct {
	available bool
	readOnly  string
	noThumbs  bool
	snapshots bool
}

// EntryStatus reports how one attach entry fared in the last pass.
type EntryStatus struct {
	AttachEntry
	Folders int    `json:"folders"`
	Error   string `json:"error,omitempty"`
	// Guarded is set when every space under the entry vanished at once. That
	// is a mount problem far more often than a deletion, so no space under it
	// is counted as missing until the entry comes back.
	Guarded bool `json:"guarded,omitempty"`
}

// PendingSpace is a discovered folder waiting for an admin to give it an owner.
type PendingSpace struct {
	Path      string    `json:"path"`
	Entry     string    `json:"entry"`
	Name      string    `json:"name"`
	FirstSeen time.Time `json:"firstSeen"`
}

// MissingSpace is a discovered space whose folder is not there right now.
type MissingSpace struct {
	ID           string     `json:"id"`
	Name         string     `json:"name"`
	Path         string     `json:"path"`
	MissingSince *time.Time `json:"missingSince,omitempty"`
}

// DiscoveryStatus is the admin view of discovery.
type DiscoveryStatus struct {
	Enabled bool           `json:"enabled"`
	Entries []EntryStatus  `json:"entries"`
	Pending []PendingSpace `json:"pending"`
	Missing []MissingSpace `json:"missing"`
}

// WithDiscovery enables discovered spaces. cacheDir holds the thumbnail caches
// of read-only spaces, which cannot keep them in their own tree.
func (s *Service) WithDiscovery(entries []AttachEntry, cacheDir string, log *slog.Logger) *Service {
	if log == nil {
		log = slog.Default()
	}
	s.disc = &discovery{entries: entries, cacheDir: cacheDir, grace: DefaultMissingGrace, log: log}
	return s
}

// SetMissingGrace overrides DefaultMissingGrace, for tests.
func (s *Service) SetMissingGrace(d time.Duration) {
	if s.disc != nil {
		s.disc.grace = d
	}
}

// ReadOnly says why a space refuses writes, or "" when it does not.
func (s *Service) ReadOnly(spaceID string) string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.attached[spaceID].readOnly
}

// Thumbnails reports whether a space shows thumbnails.
func (s *Service) Thumbnails(spaceID string) bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return !s.attached[spaceID].noThumbs
}

// decorate fills the runtime fields of sp and reports whether it should be
// visible at all. A discovered space is hidden while its folder is missing,
// and also before the first discovery pass has looked -- failing closed, so a
// space is never served writable before anyone has checked that it may be.
func (s *Service) decorate(sp *Space) bool {
	if sp.Origin != OriginDiscovered {
		if s.zfsAll {
			sp.Snapshots = s.createdOnDataset(sp)
		}
		return true
	}
	s.mu.RLock()
	st, ok := s.attached[sp.ID]
	s.mu.RUnlock()
	if !ok || !st.available {
		return false
	}
	sp.ReadOnly = st.readOnly
	sp.NoThumbs = st.noThumbs
	sp.Snapshots = st.snapshots
	return true
}

// WithSnapshots applies FILEYARD_SNAPSHOTS. "zfs" offers snapshot history on
// every local space whose folder turns out to be on a ZFS dataset with a
// snapshot directory, created spaces included; anything else leaves it to
// the attach entries.
func (s *Service) WithSnapshots(source string) *Service {
	s.zfsAll = source == "zfs"
	return s
}

// zfsProbeTTL bounds how stale "this created space is on a dataset" may be.
// A probe is a statfs and a few stats -- never a snapshot mount -- but it
// runs while listing spaces, so it is not repeated on every request.
const zfsProbeTTL = time.Minute

type zfsProbe struct {
	found bool
	at    time.Time
}

// createdOnDataset reports whether a created space's folder is on a dataset
// with snapshots. An S3 space has no folder there, so it never is.
func (s *Service) createdOnDataset(sp *Space) bool {
	s.zfsMu.Lock()
	defer s.zfsMu.Unlock()
	if p, ok := s.zfsSeen[sp.ID]; ok && time.Since(p.at) < zfsProbeTTL {
		return p.found
	}
	_, err := snapshot.Find(filepath.Join(s.rootDir, sp.Slug))
	if s.zfsSeen == nil {
		s.zfsSeen = map[string]zfsProbe{}
	}
	s.zfsSeen[sp.ID] = zfsProbe{found: err == nil, at: time.Now()}
	return err == nil
}

func (s *Service) visible(in []Space) []Space {
	out := in[:0]
	for i := range in {
		if s.decorate(&in[i]) {
			out = append(out, in[i])
		}
	}
	return out
}

func (s *Service) discoveredBackend(spaceID, diskPath string) (storage.Backend, error) {
	s.mu.RLock()
	st, ok := s.attached[spaceID]
	s.mu.RUnlock()
	if !ok || !st.available || s.disc == nil {
		return nil, ErrNotFound
	}
	opt := storage.LocalOptions{}
	if st.readOnly != "" {
		// Nothing is written into a read-only tree, thumbnails included: on a
		// read-only mount it would fail, and on a backup target marked
		// read-only it would be the next sync's job to delete it again.
		opt = storage.LocalOptions{ReadOnly: true, Scratch: filepath.Join(s.disc.cacheDir, spaceID)}
	}
	b, err := storage.NewLocalAt(diskPath, opt)
	if err != nil {
		return nil, fmt.Errorf("open discovered space: %w", err)
	}
	return b, nil
}

// knownSpace is a discovered space as stored.
type knownSpace struct {
	id, name, path, entry string
	missingSince          sql.NullInt64
}

// Discover reconciles discovered spaces with disk: new folders become pending
// (or are given to the only user), folders that returned become visible
// again, and folders missing past the grace period lose their space.
//
// It is cheap -- one directory listing per entry -- and runs before every
// rescan. Nothing here reads file contents.
func (s *Service) Discover(ctx context.Context) ([]EntryStatus, error) {
	if s.disc == nil {
		return nil, nil
	}
	s.discMu.Lock()
	defer s.discMu.Unlock()
	return s.discoverLocked(ctx)
}

// candidate is a folder an entry currently yields.
type candidate struct {
	entry int // index into disc.entries
}

func (s *Service) discoverLocked(ctx context.Context) ([]EntryStatus, error) {
	d := s.disc
	status := make([]EntryStatus, len(d.entries))
	found := map[string]candidate{}
	for i, e := range d.entries {
		status[i].AttachEntry = e
		paths, err := entryFolders(e)
		if err != nil {
			status[i].Error = err.Error()
			continue
		}
		status[i].Folders = len(paths)
		for _, p := range paths {
			found[p] = candidate{entry: i}
		}
	}

	known, err := s.knownDiscovered(ctx)
	if err != nil {
		return nil, err
	}

	// An empty mountpoint is not the folder; it counts as missing everywhere
	// below, the guard included, so a pool whose datasets all failed to mount
	// is recognised as one mount problem rather than N deletions.
	for _, k := range known {
		if _, ok := found[k.path]; ok && s.looksUnmounted(ctx, k) {
			delete(found, k.path)
		}
	}

	// The guard: an entry that failed, or under which every known space
	// vanished at once, is treated as unmounted rather than emptied.
	knownPer := make([]int, len(d.entries))
	foundPer := make([]int, len(d.entries))
	for _, k := range known {
		if i := entryOf(d.entries, k.path); i >= 0 {
			knownPer[i]++
			if _, ok := found[k.path]; ok {
				foundPer[i]++
			}
		}
	}
	for i := range status {
		if status[i].Error != "" || (knownPer[i] > 0 && foundPer[i] == 0) {
			status[i].Guarded = true
		}
	}
	guarded := func(path string) bool {
		i := entryOf(d.entries, path)
		return i >= 0 && status[i].Guarded
	}

	if err := s.syncPending(ctx, found, known, guarded); err != nil {
		return nil, err
	}
	if err := s.autoAssign(ctx); err != nil {
		return nil, err
	}
	// Reload: auto-assignment may have just created spaces.
	if known, err = s.knownDiscovered(ctx); err != nil {
		return nil, err
	}

	now := db.Now()
	states := map[string]attachState{}
	for _, k := range known {
		c, present := found[k.path]
		if !present {
			states[k.id] = attachState{}
			if guarded(k.path) {
				continue
			}
			if !k.missingSince.Valid {
				if _, err := s.db.ExecContext(ctx,
					`UPDATE spaces SET missing_since = ? WHERE id = ?`, now, k.id); err != nil {
					return nil, fmt.Errorf("mark space missing: %w", err)
				}
				d.log.Warn("discovered space is missing; hidden until it returns",
					"space", k.name, "path", k.path, "grace", d.grace)
				continue
			}
			if time.Duration(now-k.missingSince.Int64)*time.Millisecond >= d.grace {
				if err := s.Delete(ctx, k.id); err != nil && !errors.Is(err, ErrNotFound) {
					return nil, err
				}
				delete(states, k.id)
				d.log.Warn("discovered space removed after its folder stayed missing",
					"space", k.name, "path", k.path, "grace", d.grace)
			}
			continue
		}

		e := d.entries[c.entry]
		if k.missingSince.Valid || k.entry != e.Raw {
			if _, err := s.db.ExecContext(ctx,
				`UPDATE spaces SET missing_since = NULL, attach_entry = ? WHERE id = ?`, e.Raw, k.id); err != nil {
				return nil, fmt.Errorf("mark space present: %w", err)
			}
			if k.missingSince.Valid {
				d.log.Info("discovered space is back", "space", k.name, "path", k.path)
			}
		}
		st := attachState{available: true, noThumbs: e.NoThumbs, snapshots: e.Snapshots}
		if !st.snapshots && s.zfsAll {
			_, err := snapshot.Find(k.path)
			st.snapshots = err == nil
		}
		switch {
		case e.ReadOnly:
			st.readOnly = ReadOnlyServer
		case mountReadOnly(k.path):
			st.readOnly = ReadOnlyMount
		case !treeWritable(k.path):
			st.readOnly = ReadOnlyPermission
		}
		states[k.id] = st
	}

	s.mu.Lock()
	for id, st := range states {
		if old, ok := s.attached[id]; !ok || old != st {
			// The backend is built from this state; a stale one would keep
			// writing to a space that has just become read-only.
			delete(s.backends, id)
		}
	}
	for id := range s.attached {
		if _, ok := states[id]; !ok {
			delete(s.backends, id)
		}
	}
	s.attached = states
	s.mu.Unlock()

	d.last = status
	return status, nil
}

// looksUnmounted reports a folder that is completely empty while the index
// still holds files for it. That is what an unmounted dataset looks like: its
// mountpoint is an ordinary empty directory. Scanning it would journal every
// file as deleted, and sync clients would carry that out faithfully -- the
// same reasoning as the desktop client's ErrRootMissing.
//
// A writable space always holds .yf while mounted, so it is never empty; a
// read-only one that someone really emptied is hidden until a file returns,
// which is the cheaper of the two mistakes.
func (s *Service) looksUnmounted(ctx context.Context, k knownSpace) bool {
	f, err := os.Open(k.path)
	if err != nil {
		return false
	}
	names, _ := f.Readdirnames(1)
	f.Close()
	if len(names) > 0 {
		return false
	}
	var one int
	err = s.db.QueryRowContext(ctx, `SELECT 1 FROM files WHERE space_id = ? LIMIT 1`, k.id).Scan(&one)
	return err == nil
}

// entryFolders lists the folders an entry yields right now.
//
// Hidden folders and lost+found are skipped, and so are symlinks: a link
// inside a split entry could point anywhere, including into another space,
// and the overlap check only ever saw the entry itself.
func entryFolders(e AttachEntry) ([]string, error) {
	fi, err := os.Stat(e.Dir)
	if err != nil {
		return nil, err
	}
	if !fi.IsDir() {
		return nil, fmt.Errorf("%s is not a directory", e.Dir)
	}
	if !e.Split {
		return []string{e.Dir}, nil
	}
	ents, err := os.ReadDir(e.Dir)
	if err != nil {
		return nil, err
	}
	var out []string
	for _, ent := range ents {
		name := ent.Name()
		if !ent.IsDir() || strings.HasPrefix(name, ".") || name == "lost+found" {
			continue
		}
		out = append(out, filepath.Join(e.Dir, name))
	}
	return out, nil
}

// entryOf returns the index of the entry that yields path, or -1 when none
// does any more -- the entry was removed from the configuration.
func entryOf(entries []AttachEntry, path string) int {
	for i, e := range entries {
		if (e.Split && filepath.Dir(path) == e.Dir) || (!e.Split && path == e.Dir) {
			return i
		}
	}
	return -1
}

func (s *Service) knownDiscovered(ctx context.Context) ([]knownSpace, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT id, name, disk_path, COALESCE(attach_entry, ''), missing_since
		FROM spaces WHERE origin = ?`, OriginDiscovered)
	if err != nil {
		return nil, fmt.Errorf("list discovered spaces: %w", err)
	}
	defer rows.Close()
	var out []knownSpace
	for rows.Next() {
		var k knownSpace
		if err := rows.Scan(&k.id, &k.name, &k.path, &k.entry, &k.missingSince); err != nil {
			return nil, fmt.Errorf("scan discovered space: %w", err)
		}
		out = append(out, k)
	}
	return out, rows.Err()
}

// syncPending makes pending_spaces match the folders found that have no space.
func (s *Service) syncPending(ctx context.Context, found map[string]candidate,
	known []knownSpace, guarded func(string) bool) error {

	isKnown := map[string]bool{}
	for _, k := range known {
		isKnown[k.path] = true
	}
	pending, err := s.listPending(ctx)
	if err != nil {
		return err
	}
	isPending := map[string]bool{}
	for _, p := range pending {
		isPending[p.Path] = true
		if _, ok := found[p.Path]; !ok && !guarded(p.Path) {
			if _, err := s.db.ExecContext(ctx, `DELETE FROM pending_spaces WHERE disk_path = ?`, p.Path); err != nil {
				return fmt.Errorf("drop pending folder: %w", err)
			}
		}
	}

	// Names are chosen against every folder found, assigned or not, so a new
	// "laptop" is told apart from the one that already has a space.
	all := make([]string, 0, len(found))
	for p := range found {
		all = append(all, p)
	}
	names := displayNames(all)

	now := db.Now()
	for p, c := range found {
		if isKnown[p] || isPending[p] {
			continue
		}
		if _, err := s.db.ExecContext(ctx, `
			INSERT INTO pending_spaces (disk_path, attach_entry, name, first_seen)
			VALUES (?, ?, ?, ?)`, p, s.disc.entries[c.entry].Raw, names[p], now); err != nil {
			return fmt.Errorf("record pending folder: %w", err)
		}
		s.disc.log.Info("found a folder to serve; waiting for an owner", "path", p)
	}
	return nil
}

// autoAssign gives every pending folder to the only user, when there is
// exactly one: asking "who should own this?" on a single-user install has one
// possible answer.
func (s *Service) autoAssign(ctx context.Context) error {
	var n int
	if err := s.db.QueryRowContext(ctx, `SELECT count(*) FROM users WHERE disabled = 0`).Scan(&n); err != nil {
		return fmt.Errorf("count users: %w", err)
	}
	if n != 1 {
		return nil
	}
	var owner string
	if err := s.db.QueryRowContext(ctx, `SELECT id FROM users WHERE disabled = 0`).Scan(&owner); err != nil {
		return fmt.Errorf("find the only user: %w", err)
	}
	pending, err := s.listPending(ctx)
	if err != nil {
		return err
	}
	for _, p := range pending {
		if _, err := s.assignOne(ctx, p, owner); err != nil {
			return err
		}
	}
	return nil
}

func (s *Service) listPending(ctx context.Context) ([]PendingSpace, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT disk_path, attach_entry, name, first_seen FROM pending_spaces ORDER BY name, disk_path`)
	if err != nil {
		return nil, fmt.Errorf("list pending folders: %w", err)
	}
	defer rows.Close()
	var out []PendingSpace
	for rows.Next() {
		var p PendingSpace
		var first int64
		if err := rows.Scan(&p.Path, &p.Entry, &p.Name, &first); err != nil {
			return nil, fmt.Errorf("scan pending folder: %w", err)
		}
		p.FirstSeen = db.ToTime(first)
		out = append(out, p)
	}
	return out, rows.Err()
}

// Assign gives pending folders an owner, creating their spaces.
func (s *Service) Assign(ctx context.Context, paths []string, ownerID string) ([]Space, error) {
	if s.disc == nil {
		return nil, ErrNotFound
	}
	s.discMu.Lock()
	defer s.discMu.Unlock()

	pending, err := s.listPending(ctx)
	if err != nil {
		return nil, err
	}
	byPath := map[string]PendingSpace{}
	for _, p := range pending {
		byPath[p.Path] = p
	}
	var out []Space
	for _, path := range paths {
		p, ok := byPath[path]
		if !ok {
			return out, fmt.Errorf("%w: %s is not waiting for an owner", ErrNotFound, path)
		}
		sp, err := s.assignOne(ctx, p, ownerID)
		if err != nil {
			return out, err
		}
		out = append(out, *sp)
	}
	// Learn the new spaces' state now rather than at the next rescan, so the
	// owner can open them straight away.
	if _, err := s.discoverLocked(ctx); err != nil {
		return out, err
	}
	for i := range out {
		s.decorate(&out[i])
	}
	return out, nil
}

func (s *Service) assignOne(ctx context.Context, p PendingSpace, ownerID string) (*Space, error) {
	slug, err := s.uniqueSlug(ctx, filepath.Base(p.Path))
	if err != nil {
		return nil, err
	}
	now := db.Now()
	sp := &Space{
		ID: auth.NewID(), Slug: slug, Name: p.Name, OwnerID: ownerID,
		CreatedAt: db.ToTime(now), Origin: OriginDiscovered, Role: RoleManager,
	}
	err = s.db.Tx(ctx, func(tx *db.Tx) error {
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO spaces (id, slug, name, owner_id, is_personal, created_at, updated_at,
			                    origin, disk_path, attach_entry)
			VALUES (?, ?, ?, ?, 0, ?, ?, ?, ?, ?)`,
			sp.ID, slug, p.Name, ownerID, now, now, OriginDiscovered, p.Path, p.Entry); err != nil {
			return fmt.Errorf("insert discovered space: %w", err)
		}
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO space_members (space_id, user_id, role, created_at)
			VALUES (?, ?, ?, ?)`, sp.ID, ownerID, string(RoleManager), now); err != nil {
			return fmt.Errorf("add owner: %w", err)
		}
		if err := s.created(ctx, tx, sp.ID); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, `DELETE FROM pending_spaces WHERE disk_path = ?`, p.Path)
		return err
	})
	if err != nil {
		return nil, err
	}
	s.disc.log.Info("discovered folder assigned", "path", p.Path, "space", sp.Name, "owner", ownerID)
	return sp, nil
}

// Discovery reports the state of discovery for the admin panel.
func (s *Service) Discovery(ctx context.Context) (DiscoveryStatus, error) {
	if s.disc == nil {
		return DiscoveryStatus{Entries: []EntryStatus{}, Pending: []PendingSpace{}, Missing: []MissingSpace{}}, nil
	}
	s.discMu.Lock()
	entries := append([]EntryStatus{}, s.disc.last...)
	s.discMu.Unlock()

	pending, err := s.listPending(ctx)
	if err != nil {
		return DiscoveryStatus{}, err
	}
	known, err := s.knownDiscovered(ctx)
	if err != nil {
		return DiscoveryStatus{}, err
	}
	missing := []MissingSpace{}
	s.mu.RLock()
	for _, k := range known {
		if st, ok := s.attached[k.id]; ok && st.available {
			continue
		}
		m := MissingSpace{ID: k.id, Name: k.name, Path: k.path}
		if k.missingSince.Valid {
			t := db.ToTime(k.missingSince.Int64)
			m.MissingSince = &t
		}
		missing = append(missing, m)
	}
	s.mu.RUnlock()
	if pending == nil {
		pending = []PendingSpace{}
	}
	return DiscoveryStatus{Enabled: true, Entries: entries, Pending: pending, Missing: missing}, nil
}

// displayNames names each folder after itself, adding just enough of its
// parents to tell apart folders that share a name: two "laptop" folders become
// "laptop · devices" and "laptop · backups".
func displayNames(paths []string) map[string]string {
	out := make(map[string]string, len(paths))
	sorted := append([]string(nil), paths...)
	sort.Strings(sorted)
	depth := map[string]int{}
	for _, p := range sorted {
		depth[p] = 0
	}
	label := func(p string, n int) string {
		parts := []string{filepath.Base(p)}
		dir := filepath.Dir(p)
		for range n {
			if b := filepath.Base(dir); b != string(filepath.Separator) && b != "." {
				parts = append(parts, b)
			}
			dir = filepath.Dir(dir)
		}
		return strings.Join(parts, " · ")
	}
	for round := 0; round < 32; round++ {
		groups := map[string][]string{}
		for _, p := range sorted {
			groups[label(p, depth[p])] = append(groups[label(p, depth[p])], p)
		}
		clash := false
		for _, g := range groups {
			if len(g) > 1 {
				clash = true
				for _, p := range g {
					depth[p]++
				}
			}
		}
		if !clash {
			break
		}
	}
	for _, p := range sorted {
		out[p] = label(p, depth[p])
	}
	return out
}

// ErrSnapshotsOff means snapshot history is not turned on for the space:
// neither its attach entry nor FILEYARD_SNAPSHOTS asked for it.
var ErrSnapshotsOff = errors.New("snapshot history is not turned on for this space")

// Snapshots returns the ZFS snapshots of a space's dataset. A discovered
// space has them when its entry says snapshots=1 or FILEYARD_SNAPSHOTS=zfs
// found its dataset; a created space only with FILEYARD_SNAPSHOTS=zfs.
func (s *Service) Snapshots(ctx context.Context, spaceID string) (*snapshot.Set, error) {
	s.mu.RLock()
	st, discovered := s.attached[spaceID]
	s.mu.RUnlock()
	on := st.snapshots || (!discovered && s.zfsAll)
	if !on {
		return nil, ErrSnapshotsOff
	}
	b, err := s.Backend(ctx, spaceID)
	if err != nil {
		return nil, err
	}
	tree, ok := b.(storage.LocalTree)
	if !ok {
		return nil, ErrSnapshotsOff
	}
	return snapshot.Find(tree.Root())
}
