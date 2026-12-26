// Package files implements user-facing file operations on top of a space's
// storage backend, keeping the index in step as it goes.
package files

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"path"
	"strings"
	"time"

	"github.com/greenlogles/fileyard/internal/disk"
	"github.com/greenlogles/fileyard/internal/index"
	"github.com/greenlogles/fileyard/internal/space"
	"github.com/greenlogles/fileyard/internal/storage"
	"github.com/greenlogles/fileyard/internal/version"
	"github.com/greenlogles/fileyard/internal/vfs"
)

var (
	ErrNotFound = errors.New("not found")
	ErrExists   = errors.New("already exists")
	ErrIsDir    = errors.New("is a directory")
	ErrConflict = errors.New("the file changed since it was read")
	ErrTooLarge = errors.New("file exceeds the configured limit")
)

type Service struct {
	spaces *space.Service
	idx    *index.Scanner

	maxUpload int64

	// pathLocks serializes writes to one path so two concurrent uploads to the
	// same destination cannot interleave their rename and index updates.
	pathLocks keyedLocker

	// versions is optional; nil means the feature is off entirely.
	versions *version.Service
	// versioningFor reports whether a space keeps history, resolving the
	// per-space override against the server default.
	versioningFor func(ctx context.Context, spaceID string) bool
	log           *slog.Logger

	// quota is optional; nil means no limit is enforced.
	quota QuotaChecker

	// disk refuses writes that would fill the disk they are staged on.
	disk disk.Guard
}

// QuotaChecker reports whether a space owner has room for more bytes.
// Defined here, at the consumer, rather than imported from internal/quota
// directly -- Service does not otherwise need to know that package exists,
// only that something can answer this one question.
type QuotaChecker interface {
	CheckAdd(ctx context.Context, ownerID string, addBytes int64) error
}

// WithQuota enables enforcement on writes and copies. Resumable uploads use
// the same checker from their own service before publication.
func (s *Service) WithQuota(q QuotaChecker) *Service {
	s.quota = q
	return s
}

func NewService(spaces *space.Service, idx *index.Scanner, maxUpload int64) *Service {
	return &Service{spaces: spaces, idx: idx, maxUpload: maxUpload, log: slog.Default()}
}

// WithVersioning enables version capture on overwrite.
func (s *Service) WithVersioning(v *version.Service, enabled func(context.Context, string) bool, log *slog.Logger) *Service {
	s.versions = v
	s.versioningFor = enabled
	if log != nil {
		s.log = log
	}
	return s
}

// captureVersion registers the pre-publish hook when this space keeps history.
//
// A failure here is logged and otherwise ignored: refusing someone's upload
// because the history copy did not work would trade the file they have for the
// one they used to have.
func (s *Service) captureVersion(ctx context.Context, w storage.AtomicWriter, backend storage.Backend, spaceID, clean string) {
	if s.versions == nil || s.versioningFor == nil || !s.versioningFor(ctx, spaceID) {
		return
	}
	// The backend's own declaration, checked before the writer's. A backend
	// that cannot keep history says so here; PrePublisher below is only the
	// mechanical half, and an absent hook must not be read as "unsupported"
	// when the real reason is that this writer happens not to implement it.
	if !backend.Capabilities().Has(storage.CapVersioning) {
		return
	}
	pp, ok := w.(storage.PrePublisher)
	if !ok {
		return
	}
	// Version storage is a filesystem tree under .yf/versions. A backend that
	// declared CapVersioning above is necessarily a local one, so this assertion
	// cannot fail -- but it is checked rather than forced, because a future
	// backend that gets the capability wrong should not panic a user's upload.
	tree, ok := backend.(storage.RootedLocalTree)
	if !ok {
		return
	}
	pp.PrePublish(func() error {
		root, err := tree.OpenRoot()
		if err != nil {
			s.log.Warn("could not open the space to keep a version",
				"space", spaceID, "path", clean, "error", err)
			return nil
		}
		defer root.Close()
		if _, err := s.versions.Capture(ctx, spaceID, root, clean, version.ActorFrom(ctx)); err != nil {
			s.log.Warn("could not keep a version of the previous file",
				"space", spaceID, "path", clean, "error", err)
		}
		return nil
	})
}

// checkQuota resolves the space's owner and asks whether they have room for
// delta more bytes. delta may be negative, which is always allowed.
func (s *Service) checkQuota(ctx context.Context, spaceID string, delta int64) error {
	if s.quota == nil {
		return nil
	}
	sp, err := s.spaces.Get(ctx, spaceID)
	if err != nil {
		return err
	}
	return s.quota.CheckAdd(ctx, sp.OwnerID, delta)
}

// lock serializes operations on one (space, path) pair.
func (s *Service) lock(spaceID, p string) func() {
	key := spaceID + "\x00" + p
	return s.pathLocks.lock(key)
}

// lockPair takes path locks in lexical order. Two concurrent moves in opposite
// directions must not deadlock by each taking its source before the other's.
func (s *Service) lockPair(spaceID, a, b string) func() {
	if a == b {
		return s.lock(spaceID, a)
	}
	if a > b {
		a, b = b, a
	}
	unlockA := s.lock(spaceID, a)
	unlockB := s.lock(spaceID, b)
	return func() {
		unlockB()
		unlockA()
	}
}

// Entry is what the API returns for a file or folder.
type Entry struct {
	Path     string    `json:"path"`
	Name     string    `json:"name"`
	Size     int64     `json:"size"`
	ModTime  time.Time `json:"modTime"`
	IsDir    bool      `json:"isDir"`
	ETag     string    `json:"etag"`
	Ext      string    `json:"ext,omitempty"`
	MimeType string    `json:"mimeType,omitempty"`
	Preview  string    `json:"preview,omitempty"` // image, derived, video, audio, pdf, text, or ""
	// Thumb reports that the server can produce a thumbnail for this file.
	//
	// Sent rather than inferred from the extension because a client that keeps
	// its own list of thumbnailable formats has a second copy of a decision
	// this server owns, and the two drift the moment a format is added here --
	// which is exactly what happened to HEIC and RAW.
	Thumb   bool   `json:"thumb,omitempty"`
	Warning string `json:"warning,omitempty"` // portability warning, never blocking
}

// DefaultPageSize bounds a single listing response. A directory with 50k
// entries would otherwise produce a very large JSON body and a page that
// renders every row.
const DefaultPageSize = 500

// MaxPageSize caps what a client may ask for.
const MaxPageSize = 2000

// Page is one slice of a directory listing.
type Page struct {
	Entries []Entry `json:"entries"`
	// Total is the number of entries in the directory, so the UI can say
	// "showing 500 of 12,438" rather than leaving the user guessing.
	Total int `json:"total"`
	// NextCursor is empty when this is the last page.
	NextCursor string `json:"nextCursor,omitempty"`
}

// List returns a directory's contents, read from disk rather than the index.
//
// Reading from disk keeps a listing correct even when the index is stale, which
// it always is for a moment after an out-of-band change. The index exists for
// search, not for listing.
func (s *Service) List(ctx context.Context, spaceID, dir string) ([]Entry, error) {
	page, err := s.ListPage(ctx, spaceID, dir, "", MaxPageSize)
	if err != nil {
		return nil, err
	}
	return page.Entries, nil
}

// ListPage returns one page of a directory.
//
// The cursor is the last entry seen, encoded as "d|name" or "f|name", rather
// than a numeric offset. Offsets shift when a file is added or removed
// mid-scroll and silently skip or repeat entries; a name cursor resumes at the
// right place because the sort order is stable (directories first, then
// case-insensitive name).
func (s *Service) ListPage(ctx context.Context, spaceID, dir, cursor string, limit int) (*Page, error) {
	if limit <= 0 {
		limit = DefaultPageSize
	}
	if limit > MaxPageSize {
		limit = MaxPageSize
	}

	backend, err := s.spaces.Backend(ctx, spaceID)
	if err != nil {
		return nil, err
	}
	// One ReadDir for the whole directory: the syscall is not the expensive
	// part, and the backend already returns entries in the sorted order the
	// cursor depends on.
	infos, err := backend.List(ctx, dir)
	if err != nil {
		return nil, mapStorageErr(err)
	}

	all := make([]Entry, 0, len(infos))
	for _, fi := range infos {
		if !fi.IsDir && !fi.IsRegular() {
			continue // sockets, FIFOs, devices are not downloadable
		}
		all = append(all, toEntry(fi))
	}
	if !s.spaces.Thumbnails(spaceID) {
		for i := range all {
			all[i].Thumb = false
		}
	}

	start := 0
	if cursor != "" {
		// Resume just past the cursor. If the entry it names has since been
		// deleted, fall back to the first entry that sorts after it rather than
		// restarting the listing from the top.
		for i, e := range all {
			if entryCursor(e) == cursor {
				start = i + 1
				break
			}
			if sortsAfter(e, cursor) {
				start = i
				break
			}
		}
	}

	end := min(start+limit, len(all))
	if start > len(all) {
		start = len(all)
	}
	page := &Page{Entries: all[start:end], Total: len(all)}
	if end < len(all) {
		page.NextCursor = entryCursor(all[end-1])
	}
	return page, nil
}

// entryCursor encodes an entry's position in the sort order. The directory flag
// leads because directories sort before files.
func entryCursor(e Entry) string {
	if e.IsDir {
		return "d|" + e.Name
	}
	return "f|" + e.Name
}

// sortsAfter reports whether e comes after the position a cursor names.
func sortsAfter(e Entry, cursor string) bool {
	kind, name, ok := strings.Cut(cursor, "|")
	if !ok {
		return false
	}
	cursorIsDir := kind == "d"
	if e.IsDir != cursorIsDir {
		// Files sort after directories.
		return !e.IsDir
	}
	return strings.ToLower(e.Name) > strings.ToLower(name)
}

func (s *Service) Stat(ctx context.Context, spaceID, filePath string) (*Entry, error) {
	backend, err := s.spaces.Backend(ctx, spaceID)
	if err != nil {
		return nil, err
	}
	fi, err := backend.Stat(ctx, filePath)
	if err != nil {
		return nil, mapStorageErr(err)
	}
	e := toEntry(fi)
	e.Thumb = e.Thumb && s.spaces.Thumbnails(spaceID)
	return &e, nil
}

// Open returns a reader for a byte range, for downloads and range requests.
func (s *Service) Open(ctx context.Context, spaceID, filePath string, offset, length int64) (io.ReadCloser, *Entry, error) {
	backend, err := s.spaces.Backend(ctx, spaceID)
	if err != nil {
		return nil, nil, err
	}
	fi, err := backend.Stat(ctx, filePath)
	if err != nil {
		return nil, nil, mapStorageErr(err)
	}
	if fi.IsDir {
		return nil, nil, fmt.Errorf("%w: %q", ErrIsDir, filePath)
	}
	rc, err := backend.Open(ctx, filePath, offset, length)
	if err != nil {
		return nil, nil, mapStorageErr(err)
	}
	e := toEntry(fi)
	return rc, &e, nil
}

// Write stores a file, replacing any existing one atomically.
//
// expectedETag implements optimistic concurrency: pass the etag the client last
// saw and the write is refused if the file changed underneath. Pass "" to
// overwrite unconditionally.
func (s *Service) Write(ctx context.Context, spaceID, filePath string, r io.Reader, expectedETag string) (*Entry, error) {
	return s.write(ctx, spaceID, filePath, r, expectedETag, false, false)
}

// WriteNew stores a new file and refuses to replace anything already at the
// destination. It exists for automation surfaces such as MCP, where an absent
// If-Match must never silently mean "overwrite whatever is there".
func (s *Service) WriteNew(ctx context.Context, spaceID, filePath string, r io.Reader) (*Entry, error) {
	return s.write(ctx, spaceID, filePath, r, "", true, false)
}

// WriteInExistingParent requires an explicit create or replace precondition
// and an existing destination directory. Unlike ordinary uploads, it never
// creates intervening directories on behalf of an automation client.
func (s *Service) WriteInExistingParent(ctx context.Context, spaceID, filePath string, r io.Reader, expectedETag string, requireAbsent bool) (*Entry, error) {
	if requireAbsent == (expectedETag != "") {
		return nil, ErrConflict
	}
	return s.write(ctx, spaceID, filePath, r, expectedETag, requireAbsent, true)
}

func (s *Service) write(ctx context.Context, spaceID, filePath string, r io.Reader, expectedETag string, requireAbsent, existingParent bool) (*Entry, error) {
	clean, err := vfs.CleanPath(filePath)
	if err != nil {
		return nil, err
	}
	if clean == "" {
		return nil, fmt.Errorf("%w: cannot write to the space root", ErrIsDir)
	}
	defer s.lock(spaceID, clean)()

	backend, err := s.spaces.Backend(ctx, spaceID)
	if err != nil {
		return nil, err
	}

	// Stat unconditionally, not only under expectedETag: quota enforcement
	// below needs the file's current size regardless of whether the caller
	// asked for optimistic concurrency, and this is the one moment before
	// Create where the destination is still the old file.
	existingFI, statErr := backend.Stat(ctx, clean)
	exists := statErr == nil
	if statErr != nil && !errors.Is(statErr, storage.ErrNotFound) {
		return nil, mapStorageErr(statErr)
	}
	var existingSize int64
	if exists {
		existingSize = existingFI.Size
	}
	if requireAbsent && exists {
		return nil, fmt.Errorf("%w: %q", ErrExists, clean)
	}

	if existingParent && exists && existingFI.IsDir {
		return nil, ErrIsDir
	}
	if expectedETag != "" {
		// A file that has since been deleted is a conflict too, not a free
		// create: the client based its edit on a version someone has removed,
		// and silently recreating it would undo their delete without telling
		// anyone. The refusal carries a nil Current to say exactly that.
		if !exists || makeETag(existingFI) != expectedETag {
			return nil, s.newConflict(ctx, spaceID, clean, existingFI, exists)
		}
	}

	scratch := backend.LocalScratch()
	if err := s.disk.Check(scratch, 0); err != nil {
		return nil, err
	}
	var w storage.AtomicWriter
	if existingParent {
		// Fail closed for any future backend that does not explicitly support
		// this operation; falling back to Create could implicitly create a parent.
		strict, ok := backend.(interface {
			CreateInExistingParent(context.Context, string) (storage.AtomicWriter, error)
		})
		if !ok {
			return nil, fmt.Errorf("storage does not support uploads into an existing directory")
		}
		w, err = strict.CreateInExistingParent(ctx, clean)
	} else {
		w, err = backend.Create(ctx, clean)
	}
	if err != nil {
		return nil, mapStorageErr(err)
	}
	s.captureVersion(ctx, w, backend, spaceID, clean)

	var src io.Reader = r
	if s.maxUpload > 0 {
		// +1 so exceeding the limit is detectable rather than silently truncated.
		src = io.LimitReader(r, s.maxUpload+1)
	}
	// The bytes are passing through anyway, so hashing them costs a memcpy
	// against a disk write. Doing it here is what keeps hashing off the scanning
	// path, where it would be unaffordable.
	hasher := index.NewHasher()
	src = s.disk.Reader(scratch, io.TeeReader(src, hasher))

	n, err := io.Copy(w, src)
	if err != nil {
		w.Abort()
		return nil, fmt.Errorf("write %q: %w", clean, err)
	}
	if s.maxUpload > 0 && n > s.maxUpload {
		w.Abort()
		return nil, fmt.Errorf("%w: %d bytes", ErrTooLarge, n)
	}
	if s.quota != nil {
		if err := s.checkQuota(ctx, spaceID, n-existingSize); err != nil {
			w.Abort()
			return nil, err
		}
	}
	// A binary upload can take time. Recheck the observed destination
	// immediately before publication to catch changes from external storage
	// writers during streaming (the path lock serializes FileYard writers).
	if existingParent {
		current, statErr := backend.Stat(ctx, clean)
		if statErr != nil && !errors.Is(statErr, storage.ErrNotFound) {
			w.Abort()
			return nil, mapStorageErr(statErr)
		}
		if (requireAbsent && statErr == nil) ||
			(!requireAbsent && (statErr != nil || current.IsDir || makeETag(current) != expectedETag)) {
			w.Abort()
			return nil, ErrConflict
		}
	}
	if err := w.Close(); err != nil {
		return nil, err
	}

	e, err := s.reindex(ctx, spaceID, clean)
	if err != nil {
		return nil, err
	}
	// Cache against the etag as indexed, not one computed from what we think we
	// wrote: if the file changed again in between, SetHash matches nothing and
	// the hash is simply left uncached, which is correct.
	if _, err := s.idx.SetHash(ctx, spaceID, clean, index.FormatHash(hasher), e.ETag); err != nil {
		// A missing cache entry costs a later read, never correctness.
		s.log.Warn("could not cache the content hash", "space", spaceID, "path", clean, "error", err)
	}
	return e, nil
}

func (s *Service) Mkdir(ctx context.Context, spaceID, dirPath string) (*Entry, error) {
	clean, err := vfs.CleanPath(dirPath)
	if err != nil {
		return nil, err
	}
	if clean == "" {
		return nil, fmt.Errorf("%w: cannot create the space root", ErrIsDir)
	}
	backend, err := s.spaces.Backend(ctx, spaceID)
	if err != nil {
		return nil, err
	}
	if err := backend.Mkdir(ctx, clean); err != nil {
		return nil, mapStorageErr(err)
	}
	return s.reindex(ctx, spaceID, clean)
}

// Move renames or relocates a file or folder within one space.
func (s *Service) Move(ctx context.Context, spaceID, from, to string) (*Entry, error) {
	return s.move(ctx, spaceID, from, to, "", false)
}

// MoveIfMatch moves a path only if the source still has expectedETag and the
// destination is absent. This prevents an agent acting on stale search output
// from overwriting a newer file.
func (s *Service) MoveIfMatch(ctx context.Context, spaceID, from, to, expectedETag string) (*Entry, error) {
	if expectedETag == "" {
		return nil, fmt.Errorf("%w: source etag is required", ErrConflict)
	}
	return s.move(ctx, spaceID, from, to, expectedETag, true)
}

func (s *Service) move(ctx context.Context, spaceID, from, to, expectedETag string, requireAbsent bool) (*Entry, error) {
	cleanFrom, err := vfs.CleanPath(from)
	if err != nil {
		return nil, err
	}
	cleanTo, err := vfs.CleanPath(to)
	if err != nil {
		return nil, err
	}
	defer s.lockPair(spaceID, cleanFrom, cleanTo)()

	backend, err := s.spaces.Backend(ctx, spaceID)
	if err != nil {
		return nil, err
	}
	source, err := backend.Stat(ctx, cleanFrom)
	if err != nil {
		return nil, mapStorageErr(err)
	}
	if expectedETag != "" && makeETag(source) != expectedETag {
		return nil, s.newConflict(ctx, spaceID, cleanFrom, source, true)
	}
	if requireAbsent {
		if _, err := backend.Stat(ctx, cleanTo); err == nil {
			return nil, fmt.Errorf("%w: %q", ErrExists, cleanTo)
		} else if !errors.Is(err, storage.ErrNotFound) {
			return nil, mapStorageErr(err)
		}
	}
	if err := backend.Rename(ctx, cleanFrom, cleanTo); err != nil {
		return nil, mapStorageErr(err)
	}

	// Move the index rows rather than deleting and re-adding them, so each file
	// keeps its identity and the journal reports one rename instead of a delete
	// plus a create. A client answering delete-plus-create re-downloads the
	// whole file; answering a rename, it moves its local copy.
	if err := s.idx.Rename(ctx, spaceID, cleanFrom, cleanTo); err != nil {
		return nil, err
	}
	// Still reindex the destination: the rename covered whatever was already
	// indexed, and this picks up anything that was not -- a subtree written out
	// of band and not yet scanned, most likely.
	if err := s.reindexTree(ctx, spaceID, cleanTo); err != nil {
		return nil, err
	}
	return s.Stat(ctx, spaceID, cleanTo)
}

// Copy duplicates a file. Directories are copied recursively.
func (s *Service) Copy(ctx context.Context, spaceID, from, to string) (*Entry, error) {
	return s.copy(ctx, spaceID, from, to, "", false)
}

// CopyIfMatch copies a source version to an unused destination. Like
// MoveIfMatch, both conditions are mandatory for MCP's safe-write contract.
func (s *Service) CopyIfMatch(ctx context.Context, spaceID, from, to, expectedETag string) (*Entry, error) {
	if expectedETag == "" {
		return nil, fmt.Errorf("%w: source etag is required", ErrConflict)
	}
	return s.copy(ctx, spaceID, from, to, expectedETag, true)
}

func (s *Service) copy(ctx context.Context, spaceID, from, to, expectedETag string, requireAbsent bool) (*Entry, error) {
	backend, err := s.spaces.Backend(ctx, spaceID)
	if err != nil {
		return nil, err
	}
	cleanFrom, err := vfs.CleanPath(from)
	if err != nil {
		return nil, err
	}
	cleanTo, err := vfs.CleanPath(to)
	if err != nil {
		return nil, err
	}
	// Copying a directory into itself would recurse until the disk fills.
	if cleanTo == cleanFrom || strings.HasPrefix(cleanTo, cleanFrom+"/") {
		return nil, fmt.Errorf("cannot copy %q into itself", cleanFrom)
	}
	defer s.lockPair(spaceID, cleanFrom, cleanTo)()

	fi, err := backend.Stat(ctx, cleanFrom)
	if err != nil {
		return nil, mapStorageErr(err)
	}
	if expectedETag != "" && makeETag(fi) != expectedETag {
		return nil, s.newConflict(ctx, spaceID, cleanFrom, fi, true)
	}
	if requireAbsent {
		if _, err := backend.Stat(ctx, cleanTo); err == nil {
			return nil, fmt.Errorf("%w: %q", ErrExists, cleanTo)
		} else if !errors.Is(err, storage.ErrNotFound) {
			return nil, mapStorageErr(err)
		}
	}
	copyBytes := fi.Size
	if fi.IsDir {
		copyBytes = 0
		if err := backend.Walk(ctx, cleanFrom, func(entry storage.FileInfo) error {
			if entry.IsRegular() {
				copyBytes += entry.Size
			}
			return nil
		}); err != nil {
			return nil, fmt.Errorf("size copy tree %q: %w", cleanFrom, err)
		}
	}
	if err := s.checkQuota(ctx, spaceID, copyBytes); err != nil {
		return nil, err
	}
	// An object store copies through the local disk one file at a time.
	if _, local := backend.(storage.LocalTree); !local {
		copyBytes = 0
	}
	if err := s.disk.Check(backend.LocalScratch(), copyBytes); err != nil {
		return nil, err
	}

	if !fi.IsDir {
		if err := s.copyFile(ctx, backend, cleanFrom, cleanTo); err != nil {
			return nil, err
		}
		return s.reindex(ctx, spaceID, cleanTo)
	}

	if err := backend.Mkdir(ctx, cleanTo); err != nil {
		// Ordinary interactive copies retain their historical merge behavior.
		// The conditional automation path promised an unused destination, so a
		// directory that appeared after the preflight check is a conflict rather
		// than somewhere to begin copying children into.
		if requireAbsent || !errors.Is(err, storage.ErrExists) {
			return nil, mapStorageErr(err)
		}
	}
	err = backend.Walk(ctx, cleanFrom, func(entry storage.FileInfo) error {
		rel := strings.TrimPrefix(entry.Path, cleanFrom+"/")
		dst := cleanTo + "/" + rel
		if entry.IsDir {
			if err := backend.Mkdir(ctx, dst); err != nil && !errors.Is(err, storage.ErrExists) {
				return err
			}
			return nil
		}
		if !entry.IsRegular() {
			return nil
		}
		return s.copyFile(ctx, backend, entry.Path, dst)
	})
	if err != nil {
		return nil, fmt.Errorf("copy tree %q: %w", cleanFrom, err)
	}

	if err := s.reindexTree(ctx, spaceID, cleanTo); err != nil {
		return nil, err
	}
	return s.Stat(ctx, spaceID, cleanTo)
}

func (s *Service) copyFile(ctx context.Context, backend storage.Backend, from, to string) error {
	src, err := backend.Open(ctx, from, 0, -1)
	if err != nil {
		return mapStorageErr(err)
	}
	defer src.Close()

	dst, err := backend.Create(ctx, to)
	if err != nil {
		return mapStorageErr(err)
	}
	if _, err := io.Copy(dst, src); err != nil {
		dst.Abort()
		return fmt.Errorf("copy %q to %q: %w", from, to, err)
	}
	return dst.Close()
}

// reindex records one entry immediately so it appears without waiting for a scan.
func (s *Service) reindex(ctx context.Context, spaceID, filePath string) (*Entry, error) {
	e, err := s.Stat(ctx, spaceID, filePath)
	if err != nil {
		return nil, err
	}
	parent := path.Dir(e.Path)
	if parent == "." {
		parent = ""
	}
	err = s.idx.Upsert(ctx, index.Entry{
		SpaceID: spaceID,
		Path:    e.Path,
		Parent:  parent,
		Name:    e.Name,
		Ext:     e.Ext,
		Size:    e.Size,
		ModTime: e.ModTime,
		IsDir:   e.IsDir,
		ETag:    e.ETag,
	})
	if err != nil {
		return nil, err
	}
	return e, nil
}

// reindexTree records a whole subtree, used after a move or a folder copy.
func (s *Service) reindexTree(ctx context.Context, spaceID, root string) error {
	backend, err := s.spaces.Backend(ctx, spaceID)
	if err != nil {
		return err
	}
	if _, err := s.reindex(ctx, spaceID, root); err != nil {
		return err
	}
	return backend.Walk(ctx, root, func(fi storage.FileInfo) error {
		if !fi.IsDir && !fi.IsRegular() {
			return nil
		}
		_, err := s.reindex(ctx, spaceID, fi.Path)
		return err
	})
}

func toEntry(fi storage.FileInfo) Entry {
	e := Entry{
		Path:    fi.Path,
		Name:    fi.Name,
		Size:    fi.Size,
		ModTime: fi.ModTime,
		IsDir:   fi.IsDir,
		ETag:    makeETag(fi),
		Warning: vfs.UnsyncableReason(fi.Name),
	}
	if !fi.IsDir {
		e.Ext = strings.ToLower(strings.TrimPrefix(path.Ext(fi.Name), "."))
		e.MimeType = MimeType(e.Ext)
		e.Preview = PreviewKind(e.Ext)
		e.Thumb = CanThumbnail(e.Ext)
	}
	return e
}

// makeETag delegates rather than reimplementing. It used to format base 16
// while the scanner formatted base 36, so the two never agreed and every scan
// journalled a change to every file written through the application.
func makeETag(fi storage.FileInfo) string {
	return index.MakeETag(fi.Size, fi.ModTime)
}

func mapStorageErr(err error) error {
	switch {
	case errors.Is(err, storage.ErrNotFound), errors.Is(err, storage.ErrEscape),
		errors.Is(err, storage.ErrSymlink):
		return fmt.Errorf("%w: %v", ErrNotFound, err)
	case errors.Is(err, storage.ErrExists):
		return fmt.Errorf("%w: %v", ErrExists, err)
	case errors.Is(err, storage.ErrIsDir):
		return fmt.Errorf("%w: %v", ErrIsDir, err)
	case errors.Is(err, storage.ErrReadOnly):
		return fmt.Errorf("%w: %w", space.ErrForbidden, space.ErrReadOnly)
	default:
		return err
	}
}

// Hash returns a file's content hash, computing it if it is not already cached.
//
// A sync client uses this to decide whether it needs to transfer anything at
// all: size and mtime differ between two copies of identical content, so the
// etag would have it upload files that are already on the server.
func (s *Service) Hash(ctx context.Context, spaceID, filePath string) (string, error) {
	return s.idx.Hash(ctx, spaceID, filePath, func(ctx context.Context, spaceID, p string) (io.ReadCloser, error) {
		rc, _, err := s.Open(ctx, spaceID, p, 0, -1)
		return rc, err
	})
}

// Hashes returns the hashes already known for a set of paths, computing none.
//
// Deliberately cache-only. A client leads with this to find out what it can
// settle for free, then asks for the gaps one at a time for the files it
// actually intends to transfer. Computing here would let one cheap-looking
// request read every byte in the space.
func (s *Service) Hashes(ctx context.Context, spaceID string, paths []string) (map[string]string, error) {
	return s.idx.HashesFor(ctx, spaceID, paths)
}
