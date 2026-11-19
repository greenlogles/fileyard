// Package diskfs materializes a mount as an ordinary directory of real files.
//
// This is Mode Sync: everything in the space (or in the mounted subfolder) is
// downloaded and kept, and the folder is a plain folder. No filesystem driver,
// no placeholders, no OS mechanism -- which is why it is the backend that
// exists first and works on every platform. Uninstall the client and the files
// are still there.
//
// # Why it polls instead of watching
//
// Local edits are found by walking the tree and comparing it against what this
// backend last wrote, not by watching for filesystem events. That is a
// deliberate trade and worth stating, because a watcher looks strictly better:
//
//   - It needs no dependency and no platform code. fsnotify would be a third
//     way of doing the same thing on each OS, with each OS's failure modes.
//   - A watcher is not a correctness mechanism anyway. inotify drops events
//     under load, and on a network share -- exactly where a homelab user points
//     a sync folder -- it reports this machine's writes and stays silent about
//     everyone else's. The server's own indexer makes the same call for the
//     same reason.
//   - The scan is stat-only. A tree of a few tens of thousands of files costs
//     milliseconds, and the cost is paid once per poll interval rather than per
//     change.
//
// The cost is latency: an edit is noticed on the next cycle rather than
// instantly. A watcher can be added later purely to shorten that, without this
// file having to become the thing that is trusted.
//
// # What it deliberately does not do
//
// A rename is reported as a delete and a create, because a scan of a before and
// an after cannot tell a move from a coincidence. The server's own scanner
// guesses at that and is deliberately timid about it; guessing here would be
// worse, because being wrong means telling the server to move a file the user
// still has. The cost of not guessing is a re-upload; the cost of guessing
// wrong is a file in the wrong place.
package diskfs

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/greenlogles/fileyard/clients/vfs"
)

// tmpDir is where downloads are assembled before being renamed into place. It
// lives inside the root so the rename is on one filesystem and therefore
// atomic, which is the same reason the server stages into .yf on the space's
// own disk. It is excluded from every scan, so it never syncs.
const tmpDir = ".fileyard-tmp"

// settledScans is deliberately three rather than one. A normal local save
// waits at most two polling intervals, while a file whose size or timestamp
// continues to move never becomes an upload candidate. This is the fallback
// for downloaders and editors that do not use a recognized temporary suffix.
const settledScans = 3

// stateSaveInterval bounds how often recording a newly synced item rewrites
// the state file, which is one JSON document of every tracked path. Rewriting
// it per item made a first sync quadratic: 10,000 files spent 36s in state
// writes alone, a 30,000-file space several minutes.
const stateSaveInterval = 2 * time.Second

// The engine only pushes through vfs.LocalTree. A missing method here would
// not fail to compile anywhere else -- it would leave a client that downloads
// and never uploads, quietly.
var (
	_ vfs.Volume    = (*Volume)(nil)
	_ vfs.LocalTree = (*Volume)(nil)
	_ vfs.Notifier  = (*Volume)(nil)
)

// Volume is one mount as a real directory.
type Volume struct {
	root  string
	state string // path of the state file, kept outside the synced tree
	fetch vfs.Fetcher
	log   *slog.Logger

	mu sync.Mutex
	// known is what this backend last wrote or accepted, keyed by mount-relative
	// slash path. It is the difference between "the user changed this" and "we
	// put it there", and it is the whole basis of the scan.
	known map[string]record
	// pending holds newly discovered regular files until they have the same
	// metadata in settledScans consecutive scans. It is intentionally in-memory:
	// restarting while a file is being written merely restarts the short safety
	// delay; persisting it would make stale pending state a correctness concern.
	pending map[string]pendingRecord
	// notify passes notices to the engine; see vfs.Notifier.
	notify func(vfs.Notice)
	// dirty is set when known holds additions the state file does not; see
	// saveSoonLocked.
	dirty   bool
	savedAt time.Time
}

// record is one tracked item. The local size and mtime are read back from the
// file after writing rather than from what we asked for: filesystems round
// timestamps (FAT to two seconds, some network shares worse), and comparing
// against a value the filesystem never actually stored would report every file
// as edited on every scan.
type record struct {
	ID      string    `json:"id,omitempty"`
	ETag    string    `json:"etag,omitempty"`
	IsDir   bool      `json:"isDir,omitempty"`
	Size    int64     `json:"size"`
	ModTime time.Time `json:"modTime"`
}

type pendingRecord struct {
	Size        int64
	ModTime     time.Time
	StableScans int
}

// New builds a volume rooted at dir.
//
// statePath is deliberately not inside dir: it is this client's bookkeeping,
// and a file written into the user's synced folder would be uploaded to the
// server and appear on their other machines.
func New(dir, statePath string, fetch vfs.Fetcher, log *slog.Logger) (*Volume, error) {
	if dir == "" {
		return nil, errors.New("diskfs: no root directory")
	}
	if !filepath.IsAbs(dir) {
		return nil, fmt.Errorf("diskfs: root %q is not an absolute path", dir)
	}
	if log == nil {
		log = slog.Default()
	}
	return &Volume{
		root:    filepath.Clean(dir),
		state:   statePath,
		fetch:   fetch,
		log:     log,
		known:   map[string]record{},
		pending: map[string]pendingRecord{},
	}, nil
}

// Name identifies the mechanism in logs and in the UI.
func (v *Volume) Name() string { return "diskfs" }

// Capabilities: real files, always local. No placeholders, so this must never
// be offered as a virtual drive; nothing to dehydrate, because there is no
// placeholder to leave behind.
func (v *Volume) Capabilities() vfs.Capabilities {
	return vfs.Capabilities{Placeholders: false, PartialHydration: false, Dehydration: false}
}

// Root is the directory this volume materializes.
func (v *Volume) Root() string { return v.root }

func (v *Volume) Start(ctx context.Context) error {
	if err := os.MkdirAll(v.root, 0o700); err != nil {
		return fmt.Errorf("create %s: %w", v.root, err)
	}
	if err := os.MkdirAll(filepath.Join(v.root, tmpDir), 0o700); err != nil {
		return fmt.Errorf("create the staging directory: %w", err)
	}
	// Left-over staging files from a crash mid-download. Nothing references
	// them; clearing them here keeps the folder from growing forever.
	v.clearStaging()
	return v.loadState()
}

// Stop persists what is known. Nothing is unmounted -- the files are ordinary
// files and stay exactly where they are.
func (v *Volume) Stop(ctx context.Context) error {
	v.mu.Lock()
	defer v.mu.Unlock()
	return v.saveStateLocked()
}

// --- the pull direction ------------------------------------------------------

func (v *Volume) CreatePlaceholder(ctx context.Context, item vfs.Item) error {
	return v.materialize(ctx, item, false)
}

// UpdatePlaceholder re-downloads when the validator has moved. Same code path
// as a create: on this backend "placeholder" and "file" are the same thing.
func (v *Volume) UpdatePlaceholder(ctx context.Context, item vfs.Item) error {
	return v.materialize(ctx, item, false)
}

// Overwrite downloads over a file the user has edited. Only the engine calls
// it, and only once the user's version is safe on the server.
func (v *Volume) Overwrite(ctx context.Context, item vfs.Item) error {
	return v.materialize(ctx, item, true)
}

func (v *Volume) materialize(ctx context.Context, item vfs.Item, force bool) error {
	rel, err := v.clean(item.Path)
	if err != nil {
		return err
	}
	if rel == "" {
		return nil // the mount root itself
	}
	root, err := v.openRoot()
	if err != nil {
		return err
	}
	defer root.Close()
	full := filepath.FromSlash(rel)

	if item.IsDir {
		if err := root.MkdirAll(full, 0o700); err != nil {
			return fmt.Errorf("create folder %s: %w", rel, err)
		}
		return v.remember(rel, item, nil)
	}

	v.mu.Lock()
	rec, tracked := v.known[rel]
	v.mu.Unlock()
	local, statErr := root.Stat(full)
	onDisk := statErr == nil

	// Already the same bytes as far as the server's validator goes. Skipping is
	// not just an optimization: the journal is replayed after a resync, and
	// re-downloading a tree the user already has would make every reconnect cost
	// the whole space.
	if tracked && onDisk && item.ETag != "" && rec.ETag == item.ETag &&
		local.Size() == rec.Size && local.ModTime().Equal(rec.ModTime) {
		return nil
	}

	// The file on disk is not the one this backend put there. Overwriting it
	// would destroy an edit the user has not had a chance to upload yet, and
	// the pull direction has no way of knowing that on its own -- so it refuses
	// and lets the engine resolve it, which means keeping both copies.
	if !force && onDisk && local.Mode().IsRegular() {
		changed := !tracked ||
			local.Size() != rec.Size || !local.ModTime().Equal(rec.ModTime)
		if changed {
			return fmt.Errorf("%w: %s", vfs.ErrLocallyModified, rel)
		}
	}

	if err := v.ensureParents(rel); err != nil {
		return err
	}
	if v.fetch == nil {
		return fmt.Errorf("diskfs: no fetcher configured; cannot download %q", rel)
	}

	// Staged and renamed, never written in place. A crash or a lost connection
	// halfway through must leave the previous copy intact rather than a
	// truncated file that looks complete.
	staged, err := os.CreateTemp(filepath.Join(v.root, tmpDir), "dl-")
	if err != nil {
		return fmt.Errorf("stage %s: %w", rel, err)
	}
	stagedName := staged.Name()
	defer os.Remove(stagedName)

	// By path, not by item.ID: the server's download endpoint is keyed by path,
	// and this backend's "identity blob" is the path it keeps in known.
	if err := v.fetch.Fetch(ctx, rel, 0, -1, staged); err != nil {
		staged.Close()
		return fmt.Errorf("download %s: %w", rel, err)
	}
	if err := staged.Sync(); err != nil {
		staged.Close()
		return fmt.Errorf("flush %s: %w", rel, err)
	}
	if err := staged.Close(); err != nil {
		return fmt.Errorf("close %s: %w", rel, err)
	}
	if !item.ModTime.IsZero() {
		// Before the rename, so the file is never visible with the wrong time.
		if err := os.Chtimes(stagedName, item.ModTime, item.ModTime); err != nil {
			v.log.Debug("could not set the modification time", "path", rel, "error", err)
		}
	}
	if err := root.Rename(filepath.Join(tmpDir, filepath.Base(stagedName)), full); err != nil {
		return fmt.Errorf("publish %s: %w", rel, err)
	}

	info, err := root.Stat(full)
	if err != nil {
		return fmt.Errorf("stat %s: %w", rel, err)
	}
	return v.remember(rel, item, info)
}

func (v *Volume) RenamePlaceholder(ctx context.Context, id, from, to string) error {
	fromRel, err := v.clean(from)
	if err != nil {
		return err
	}
	toRel, err := v.clean(to)
	if err != nil {
		return err
	}
	if fromRel == "" || toRel == "" || fromRel == toRel {
		return nil
	}

	root, err := v.openRoot()
	if err != nil {
		return err
	}
	defer root.Close()
	fromInfo, fromErr := root.Lstat(filepath.FromSlash(fromRel))
	toInfo, toErr := root.Lstat(filepath.FromSlash(toRel))
	switch {
	case fromErr != nil && toErr == nil:
		// Already where the server says it is -- moved outside the client
		// first, or this change applied once before. Applying a change twice
		// must be harmless, so only the tracking follows; otherwise the scan
		// reports the old path as a deletion and carries that up.
		v.log.Debug("rename already applied locally", "from", fromRel, "to", toRel)
	case fromErr != nil:
		// Nothing local under either name. The engine downloads it fresh,
		// rather than leaving it missing until something else touches it.
		v.mu.Lock()
		delete(v.known, fromRel)
		v.mu.Unlock()
		return fmt.Errorf("%w: %s", vfs.ErrNotFound, fromRel)
	default:
		if toErr == nil && !os.SameFile(fromInfo, toInfo) {
			// os.Rename would silently replace whatever is there. It moves
			// aside instead, under a conflicted-copy name, and the next scan
			// uploads it as a new file: both copies survive.
			if err := v.moveAside(toRel); err != nil {
				return err
			}
		}
		if err := v.ensureParents(toRel); err != nil {
			return err
		}
		if err := root.Rename(filepath.FromSlash(fromRel), filepath.FromSlash(toRel)); err != nil {
			return fmt.Errorf("move %s to %s: %w", fromRel, toRel, err)
		}
	}

	v.mu.Lock()
	defer v.mu.Unlock()
	// A directory rename moves everything beneath it, and the records have to
	// move with it or every descendant reads as deleted-and-created.
	for p, rec := range v.known {
		moved, ok := descend(p, fromRel, toRel)
		if !ok {
			continue
		}
		delete(v.known, p)
		if id != "" && p == fromRel {
			rec.ID = id
		}
		v.known[moved] = rec
	}
	return v.saveStateLocked()
}

// moveAside renames an untracked local item out of the way of an incoming
// server rename. A tracked one is refused: its server copy would have to move
// too, and guessing at that is how files are lost.
func (v *Volume) moveAside(rel string) error {
	v.mu.Lock()
	_, tracked := v.known[rel]
	notify := v.notify
	v.mu.Unlock()
	if tracked {
		return fmt.Errorf("%s already exists on this computer and is synced; rename or move it, then sync again", rel)
	}
	root, err := v.openRoot()
	if err != nil {
		return err
	}
	defer root.Close()
	aside := vfs.LocalConflictName(rel, time.Now(), func(p string) bool {
		_, err := root.Lstat(filepath.FromSlash(p))
		return err == nil
	})
	if err := root.Rename(filepath.FromSlash(rel), filepath.FromSlash(aside)); err != nil {
		return fmt.Errorf("move %s aside: %w", rel, err)
	}
	v.log.Warn("a local file had the name the server gave another file; kept both",
		"path", rel, "local copy now at", aside)
	if notify != nil {
		notify(vfs.Notice{Kind: "conflict", Path: aside,
			Message: fmt.Sprintf("%s on this computer was renamed to %s, because the server gave its name to another file. Both are kept; compare them and delete the one you do not need.", rel, aside)})
	}
	return nil
}

// SetNotify implements vfs.Notifier.
func (v *Volume) SetNotify(f func(vfs.Notice)) {
	v.mu.Lock()
	v.notify = f
	v.mu.Unlock()
}

// descend maps a path under from to the same position under to. It reports
// false for a path that is not under from at all -- and the separator check is
// what stops a rename of "Docs" from swallowing "Docs2".
func descend(p, from, to string) (string, bool) {
	if p == from {
		return to, true
	}
	if rest, ok := strings.CutPrefix(p, from+"/"); ok {
		return to + "/" + rest, true
	}
	return "", false
}

func (v *Volume) RemovePlaceholder(ctx context.Context, p string) error {
	rel, err := v.clean(p)
	if err != nil {
		return err
	}
	if rel == "" {
		// A delete of the mount root would take the user's whole folder. The
		// server does not journal such a thing, so arriving here means something
		// is wrong; refusing is the only safe reading.
		return errors.New("diskfs: refusing to delete the mount root")
	}
	root, err := v.openRoot()
	if err != nil {
		return err
	}
	defer root.Close()
	if err := root.RemoveAll(filepath.FromSlash(rel)); err != nil {
		return fmt.Errorf("delete %s: %w", rel, err)
	}

	v.mu.Lock()
	defer v.mu.Unlock()
	v.forgetSubtreeLocked(rel)
	return v.saveStateLocked()
}

// SetPin is meaningless here: everything in a synced folder is already local,
// which is what the user chose this mode for.
func (v *Volume) SetPin(context.Context, string, vfs.PinState) error { return nil }

// Dehydrate cannot be done without placeholders -- freeing the contents would
// just be deleting the file.
func (v *Volume) Dehydrate(context.Context, string) error { return vfs.ErrUnsupported }

// LocalChanges is the event-driven path, which this backend does not have. The
// engine uses ScanLocal instead; see the package comment for why.
func (v *Volume) LocalChanges(context.Context) (<-chan vfs.LocalChange, error) {
	return nil, vfs.ErrUnsupported
}

// --- the push direction ------------------------------------------------------

// ErrRootMissing is the mount folder having vanished: unplugged drive,
// unmounted share, or a user who moved it. Reported instead of a scan, because
// the alternative reading -- that every file was deleted -- would be carried
// faithfully to the server.
var ErrRootMissing = errors.New("the sync folder is not there")

func (v *Volume) ScanLocal(ctx context.Context) ([]vfs.LocalChange, error) {
	info, err := os.Stat(v.root)
	if err != nil || !info.IsDir() {
		return nil, fmt.Errorf("%w: %s", ErrRootMissing, v.root)
	}
	v.mu.Lock()
	if v.dirty {
		if err := v.saveStateLocked(); err != nil {
			v.mu.Unlock()
			return nil, err
		}
	}
	v.mu.Unlock()

	found := map[string]os.FileInfo{}
	walkErr := filepath.WalkDir(v.root, func(p string, d os.DirEntry, err error) error {
		if err != nil {
			// One unreadable directory must not abandon the scan and report
			// everything under it as deleted.
			v.log.Warn("skipping an unreadable path during the scan", "path", p, "error", err)
			if d != nil && d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if p == v.root {
			return nil
		}
		rel := filepath.ToSlash(strings.TrimPrefix(p, v.root+string(filepath.Separator)))
		if rel == tmpDir {
			return filepath.SkipDir
		}
		if vfs.IsExcludedName(rel) {
			return nil
		}
		// A symlink is not followed and not uploaded. Following one would let a
		// link inside the folder pull the whole filesystem into the space, and
		// the target is usually outside anything the user meant to sync.
		if d.Type()&os.ModeSymlink != 0 {
			return nil
		}
		fi, statErr := d.Info()
		if statErr != nil {
			v.log.Warn("skipping a file that could not be read", "path", rel, "error", statErr)
			return nil
		}
		if !fi.Mode().IsRegular() && !fi.IsDir() {
			// Sockets, devices, fifos. There is nothing to upload and the server
			// has no way to represent them.
			return nil
		}
		found[rel] = fi
		return nil
	})
	if walkErr != nil {
		return nil, fmt.Errorf("scan %s: %w", v.root, walkErr)
	}

	v.mu.Lock()
	defer v.mu.Unlock()

	var creates, modifies, deletes []vfs.LocalChange
	for rel, fi := range found {
		rec, tracked := v.known[rel]
		if tracked {
			delete(v.pending, rel)
		}
		switch {
		case !tracked:
			if !fi.IsDir() && !v.settledLocked(rel, fi) {
				continue
			}
			delete(v.pending, rel)
			creates = append(creates, vfs.LocalChange{
				Kind: vfs.LocalCreate, Path: rel, IsDir: fi.IsDir(), Size: fi.Size(),
			})
		case fi.IsDir() || rec.IsDir:
			// A directory has no contents of its own to compare, and a path that
			// changed between file and folder is handled by the delete-plus-
			// create the scan already produces for it.
		case fi.Size() != rec.Size || !fi.ModTime().Equal(rec.ModTime):
			modifies = append(modifies, vfs.LocalChange{
				Kind: vfs.LocalModify, Path: rel, ID: rec.ID, ETag: rec.ETag, Size: fi.Size(),
			})
		}
	}
	for rel := range v.pending {
		if _, stillExists := found[rel]; !stillExists {
			delete(v.pending, rel)
		}
	}
	for rel, rec := range v.known {
		// Excluded artifacts are deliberately never synchronized. In particular,
		// do not turn their disappearance into a remote delete if an older
		// client happened to have recorded one before this exclusion existed.
		if vfs.IsExcludedName(rel) {
			continue
		}
		if _, ok := found[rel]; !ok {
			deletes = append(deletes, vfs.LocalChange{
				Kind: vfs.LocalDelete, Path: rel, ID: rec.ID, ETag: rec.ETag, IsDir: rec.IsDir,
			})
		}
	}

	// The whole tree gone, with things tracked, is the case the root check above
	// cannot see: a share that mounted empty, or a folder emptied by something
	// other than the user. Deleting a space because of it is unrecoverable in
	// the way that matters -- the user does not find out until later.
	if len(found) == 0 && len(deletes) > 0 {
		return nil, fmt.Errorf("%w: %s is empty but %d items were synced there",
			ErrRootMissing, v.root, len(deletes))
	}

	// Parents before children, so a new folder exists before what is inside it.
	sort.Slice(creates, func(i, j int) bool { return creates[i].Path < creates[j].Path })
	sort.Slice(modifies, func(i, j int) bool { return modifies[i].Path < modifies[j].Path })
	// Children before parents, so a folder is emptied before it is removed.
	sort.Slice(deletes, func(i, j int) bool { return deletes[i].Path > deletes[j].Path })

	out := make([]vfs.LocalChange, 0, len(creates)+len(modifies)+len(deletes))
	out = append(out, creates...)
	out = append(out, modifies...)
	return append(out, deletes...), nil
}

// settledLocked records a newly found regular file and reports whether it has
// remained unchanged for enough consecutive scans to upload. v.mu is held by
// ScanLocal for the whole call.
func (v *Volume) settledLocked(rel string, fi os.FileInfo) bool {
	p, ok := v.pending[rel]
	if !ok || p.Size != fi.Size() || !p.ModTime.Equal(fi.ModTime()) {
		v.pending[rel] = pendingRecord{Size: fi.Size(), ModTime: fi.ModTime(), StableScans: 1}
		return false
	}
	p.StableScans++
	v.pending[rel] = p
	return p.StableScans >= settledScans
}

// PathStatus compares one path against what this volume last recorded, by the
// same size+mtime test ScanLocal uses, so the answer agrees with what the next
// scan will do.
//
// A directory is synced once it is tracked, regardless of what is inside it.
// Rolling up its children would mean a walk per directory a file manager
// draws, which is the cost StatusReporter forbids.
func (v *Volume) PathStatus(ctx context.Context, p string) (vfs.PathStatus, error) {
	rel, err := v.clean(p)
	if err != nil {
		return "", err
	}
	if rel == "" {
		return vfs.StatusSynced, nil
	}
	if vfs.IsExcludedName(rel) {
		return vfs.StatusExcluded, nil
	}
	root, err := v.openRoot()
	if err != nil {
		return "", err
	}
	defer root.Close()
	fi, err := root.Lstat(filepath.FromSlash(rel))
	if err != nil {
		if os.IsNotExist(err) {
			return "", vfs.ErrNotFound
		}
		return "", err
	}
	if fi.Mode()&os.ModeSymlink != 0 || (!fi.Mode().IsRegular() && !fi.IsDir()) {
		return vfs.StatusExcluded, nil
	}

	v.mu.Lock()
	rec, tracked := v.known[rel]
	v.mu.Unlock()
	switch {
	case !tracked:
		return vfs.StatusPending, nil
	case fi.IsDir() || rec.IsDir:
		return vfs.StatusSynced, nil
	case fi.Size() != rec.Size || !fi.ModTime().Equal(rec.ModTime):
		return vfs.StatusPending, nil
	}
	return vfs.StatusSynced, nil
}

func (v *Volume) OpenLocal(ctx context.Context, p string) (io.ReadCloser, error) {
	rel, err := v.clean(p)
	if err != nil {
		return nil, err
	}
	root, err := v.openRoot()
	if err != nil {
		return nil, err
	}
	defer root.Close()
	f, err := root.Open(filepath.FromSlash(rel))
	if os.IsNotExist(err) {
		return nil, vfs.ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	return f, nil
}

// MarkSynced records that the local file now matches the server.
func (v *Volume) MarkSynced(ctx context.Context, item vfs.Item) error {
	rel, err := v.clean(item.Path)
	if err != nil {
		return err
	}
	var info os.FileInfo
	if root, err := v.openRoot(); err == nil {
		if fi, err := root.Stat(filepath.FromSlash(rel)); err == nil {
			info = fi
		}
		root.Close()
	}
	return v.remember(rel, item, info)
}

func (v *Volume) Forget(ctx context.Context, p string) error {
	rel, err := v.clean(p)
	if err != nil {
		return err
	}
	v.mu.Lock()
	defer v.mu.Unlock()
	v.forgetSubtreeLocked(rel)
	return v.saveStateLocked()
}

// ensureParents creates the folders above a path and records them.
//
// Recording matters as much as creating: a folder this backend made on its own,
// to put a file in, is not something the user created. Left untracked, the next
// scan offers it to the server as a new local folder -- harmless in the end,
// because the server already has it, but it is a request per folder per cycle
// and it makes the log unreadable.
func (v *Volume) ensureParents(rel string) error {
	dir := path.Dir(rel)
	if dir == "." || dir == "/" || dir == "" {
		return nil
	}
	root, err := v.openRoot()
	if err != nil {
		return err
	}
	defer root.Close()
	if err := root.MkdirAll(filepath.FromSlash(dir), 0o700); err != nil {
		return fmt.Errorf("create folder for %s: %w", rel, err)
	}

	v.mu.Lock()
	defer v.mu.Unlock()
	for p := dir; p != "." && p != "/" && p != ""; p = path.Dir(p) {
		if _, tracked := v.known[p]; tracked {
			// Everything above it is tracked too, since they are only ever
			// recorded together.
			break
		}
		v.known[p] = record{IsDir: true}
		v.dirty = true
	}
	if !v.dirty {
		return nil
	}
	return v.saveSoonLocked()
}

// forgetSubtreeLocked drops a path and everything beneath it. Called with mu
// held.
func (v *Volume) forgetSubtreeLocked(rel string) {
	for tracked := range v.known {
		if _, under := descend(tracked, rel, rel); under {
			delete(v.known, tracked)
		}
	}
}

// --- tracking ----------------------------------------------------------------

// remember records an item. info is the file as the filesystem actually stored
// it, and may be nil for a directory.
func (v *Volume) remember(rel string, item vfs.Item, info os.FileInfo) error {
	rec := record{ID: item.ID, ETag: item.ETag, IsDir: item.IsDir}
	if info != nil {
		rec.Size = info.Size()
		rec.ModTime = info.ModTime()
		rec.IsDir = info.IsDir()
	}
	v.mu.Lock()
	defer v.mu.Unlock()
	v.known[rel] = rec
	return v.saveSoonLocked()
}

// saveSoonLocked is for additions and updates only; removals and renames save
// at once. The asymmetry is the point: an addition lost to a crash is a file
// on disk the state does not know, which the scan offers as new and the
// engine settles by hash with no transfer, while a lost removal leaves a
// record of a file that is gone, which the scan reports as the user deleting
// it -- and that delete would reach the server. Called with mu held.
func (v *Volume) saveSoonLocked() error {
	v.dirty = true
	if time.Since(v.savedAt) < stateSaveInterval {
		return nil
	}
	return v.saveStateLocked()
}

func (v *Volume) loadState() error {
	v.mu.Lock()
	defer v.mu.Unlock()
	payload, err := os.ReadFile(v.state)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("read sync state: %w", err)
	}
	var known map[string]record
	if err := json.Unmarshal(payload, &known); err != nil {
		// A corrupt state file is recoverable: an empty one means the next scan
		// treats what is on disk as new, which uploads files the server already
		// has -- wasteful, and settled by the hash comparison -- rather than
		// deleting anything.
		v.log.Warn("the sync state file is unreadable; starting from the tree on disk",
			"path", v.state, "error", err)
		return nil
	}
	if known != nil {
		v.known = known
	}
	return nil
}

// saveStateLocked writes the state atomically. Called with mu held.
//
// Removals and renames write it at once, additions at most every
// stateSaveInterval (see saveSoonLocked), and the scan and Stop flush what is
// left: this file is the only thing standing between a restart and the client
// concluding that everything on disk is a new local file.
func (v *Volume) saveStateLocked() error {
	if v.state == "" {
		return nil
	}
	payload, err := json.Marshal(v.known)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(v.state), 0o700); err != nil {
		return err
	}
	tmp := v.state + ".tmp"
	if err := os.WriteFile(tmp, payload, 0o600); err != nil {
		return fmt.Errorf("write sync state: %w", err)
	}
	if err := os.Rename(tmp, v.state); err != nil {
		os.Remove(tmp)
		return fmt.Errorf("publish sync state: %w", err)
	}
	v.dirty = false
	v.savedAt = time.Now()
	return nil
}

// Tracked reports how many items this volume is following. For the UI and for
// tests; not part of any interface.
func (v *Volume) Tracked() int {
	v.mu.Lock()
	defer v.mu.Unlock()
	return len(v.known)
}

func (v *Volume) clearStaging() {
	entries, err := os.ReadDir(filepath.Join(v.root, tmpDir))
	if err != nil {
		return
	}
	for _, e := range entries {
		os.RemoveAll(filepath.Join(v.root, tmpDir, e.Name()))
	}
}

// clean turns a mount-relative path from the engine into a safe relative path.
//
// The engine's paths come from the server, and a server that sent "../" -- or a
// client bug that produced one -- must not be able to write outside the mount
// folder. This is the same reasoning as the server's own vfs.CleanPath, applied
// at the other end of the wire, because a check made only by the sender is not
// a check.
func (v *Volume) clean(p string) (string, error) {
	p = strings.TrimPrefix(strings.ReplaceAll(p, "\\", "/"), "/")
	if p == "" {
		return "", nil
	}
	if strings.ContainsRune(p, 0) {
		return "", fmt.Errorf("diskfs: path %q contains a NUL", p)
	}
	cleaned := path.Clean(p)
	if cleaned == ".." || strings.HasPrefix(cleaned, "../") || filepath.IsAbs(cleaned) {
		return "", fmt.Errorf("diskfs: path %q escapes the mount folder", p)
	}
	if cleaned == "." {
		return "", nil
	}
	if first, _, _ := strings.Cut(cleaned, "/"); first == tmpDir {
		return "", fmt.Errorf("diskfs: %q is the client's own staging directory", p)
	}
	return cleaned, nil
}

// openRoot confines a path from the engine to the mount folder at the
// filesystem, not just in text. clean() rejects "../", but a directory symlink
// the user keeps in the folder would still carry a server write, delete or
// rename -- or a scan's upload -- to wherever it points, and a co-editor of a
// shared space chooses those paths. Opened per call rather than held, so a
// folder that is moved or unmounted is not followed by an open descriptor.
func (v *Volume) openRoot() (*os.Root, error) {
	root, err := os.OpenRoot(v.root)
	if err != nil {
		return nil, fmt.Errorf("open %s: %w", v.root, err)
	}
	return root, nil
}
