package storage

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"

	"github.com/greenlogles/fileyard/internal/s3"
	"github.com/greenlogles/fileyard/internal/vfs"
)

// S3 is a Backend over an object store.
//
// # Keys mirror paths
//
// An object's key is the space-relative path, optionally under a prefix so
// several spaces can share one bucket. docs/report.pdf is the key
// "<prefix>docs/report.pdf" and nothing else -- no content addressing, no
// metadata sidecar. The bucket stays legible in another tool, which is the same
// promise the local backend makes with its mirrored tree, as much of it as an
// object store can keep.
//
// # Directories do not exist
//
// S3 has a flat keyspace. A "directory" is either implied by some key sharing
// its prefix, or, when empty, represented by a zero-byte marker object whose
// key ends in "/". Both forms are recognised on read; only Mkdir writes a
// marker. This is the same convention the AWS console and every S3 browser
// uses, so a folder made here appears as a folder there.
//
// # What this costs
//
// Renaming a folder copies every object beneath it, because the store has no
// rename. Copies are server-side, so the bytes do not travel through this
// process, but the operation is O(objects) and not atomic: an interrupted move
// leaves both halves present. The local backend has neither problem, which is
// why it remains the default and the recommended one.
type S3 struct {
	client *s3.Client
	prefix string // "" or "something/"
	// stage is a local directory for buffering writes before they are PUT.
	// An object cannot be streamed without knowing its length up front, so the
	// bytes land here first.
	stage string
}

var _ Backend = (*S3)(nil)

// S3Config configures an S3-backed space.
type S3Config struct {
	Client *s3.Client
	// Prefix scopes this space within the bucket. Empty means the bucket root.
	Prefix string
	// StageDir is where writes are buffered. It must be on local disk with room
	// for the largest file a user will upload.
	StageDir string
}

func NewS3(cfg S3Config) (*S3, error) {
	if cfg.Client == nil {
		return nil, errors.New("s3 backend: client is required")
	}
	if cfg.StageDir == "" {
		return nil, errors.New("s3 backend: a staging directory is required")
	}
	if err := os.MkdirAll(cfg.StageDir, 0o750); err != nil {
		return nil, fmt.Errorf("s3 backend: create staging dir: %w", err)
	}
	prefix := cfg.Prefix
	if prefix != "" && !strings.HasSuffix(prefix, "/") {
		prefix += "/"
	}
	b := &S3{client: cfg.Client, prefix: prefix, stage: cfg.StageDir}
	// A crash mid-upload leaves a buffered file that nothing will ever
	// reference again; without this it accumulates until the disk fills.
	if err := b.cleanStage(); err != nil {
		return nil, fmt.Errorf("s3 backend: clean staging dir: %w", err)
	}
	return b, nil
}

// Describe names the bucket and prefix, for the admin panel and error messages.
func (s *S3) Describe() string {
	if s.prefix == "" {
		return s.client.Bucket()
	}
	return s.client.Bucket() + "/" + strings.TrimSuffix(s.prefix, "/")
}

// Capabilities: no versioning. See ObjectStoreVersioningNote for why, and what
// an operator should do instead.
func (s *S3) Capabilities() Caps { return 0 }

func (s *S3) Unsupported(c Caps) string {
	if c.Has(CapVersioning) {
		return ObjectStoreVersioningNote
	}
	return ""
}

// key maps a virtual path to an object key. Every path is validated first, so
// a key can never escape the configured prefix.
func (s *S3) key(p string) (string, string, error) {
	clean, err := vfs.CleanPath(p)
	if err != nil {
		return "", "", err
	}
	return s.prefix + clean, clean, nil
}

// dirKey is the marker key for a directory: the prefix with its trailing slash.
func (s *S3) dirKey(clean string) string {
	if clean == "" {
		return s.prefix
	}
	return s.prefix + clean + "/"
}

func (s *S3) Stat(ctx context.Context, p string) (FileInfo, error) {
	k, clean, err := s.key(p)
	if err != nil {
		return FileInfo{}, err
	}
	if clean == "" {
		return FileInfo{Path: "", Name: "", IsDir: true, Mode: fs.ModeDir | 0o755}, nil
	}

	obj, err := s.client.Head(ctx, k)
	if err == nil {
		return FileInfo{
			Path: clean, Name: path.Base(clean),
			Size: obj.Size, ModTime: obj.LastModified, Mode: 0o644,
		}, nil
	}
	if !s3.IsNotFound(err) {
		return FileInfo{}, fmt.Errorf("stat %q: %w", clean, err)
	}

	// Not a file. It may still be a directory, either as a marker object or
	// implied by something beneath it.
	isDir, derr := s.dirExists(ctx, clean)
	if derr != nil {
		return FileInfo{}, fmt.Errorf("stat %q: %w", clean, derr)
	}
	if isDir {
		return FileInfo{Path: clean, Name: path.Base(clean), IsDir: true, Mode: fs.ModeDir | 0o755}, nil
	}
	return FileInfo{}, fmt.Errorf("%w: %q", ErrNotFound, clean)
}

// dirExists reports whether anything makes this path a directory: a marker
// object, or any key beneath it.
func (s *S3) dirExists(ctx context.Context, clean string) (bool, error) {
	if clean == "" {
		return true, nil
	}
	found := false
	err := s.client.List(ctx, s.dirKey(clean), "", func(p s3.Page) error {
		if len(p.Objects) > 0 {
			found = true
			return errStopList
		}
		return nil
	})
	if err != nil && !errors.Is(err, errStopList) {
		return false, err
	}
	return found, nil
}

// errStopList ends a listing early. List has no limit parameter of its own, so
// existence checks stop at the first page rather than enumerating a whole tree.
var errStopList = errors.New("stop")

func (s *S3) List(ctx context.Context, p string) ([]FileInfo, error) {
	_, clean, err := s.key(p)
	if err != nil {
		return nil, err
	}
	dir := s.dirKey(clean)

	var out []FileInfo
	seen := map[string]bool{}
	err = s.client.List(ctx, dir, "/", func(page s3.Page) error {
		for _, o := range page.Objects {
			// The directory's own marker is not a child of itself.
			if o.Key == dir {
				continue
			}
			name := strings.TrimPrefix(o.Key, dir)
			if name == "" || strings.Contains(name, "/") {
				continue
			}
			childPath := name
			if clean != "" {
				childPath = clean + "/" + name
			}
			// Filtered at the lowest level, as on local, so no handler can leak
			// the sidecar.
			if vfs.IsHidden(childPath) {
				continue
			}
			out = append(out, FileInfo{
				Path: childPath, Name: name, Size: o.Size,
				ModTime: o.LastModified, Mode: 0o644,
			})
			seen[name] = true
		}
		for _, pfx := range page.Prefixes {
			name := strings.TrimSuffix(strings.TrimPrefix(pfx, dir), "/")
			if name == "" || seen[name] {
				continue
			}
			childPath := name
			if clean != "" {
				childPath = clean + "/" + name
			}
			if vfs.IsHidden(childPath) {
				continue
			}
			out = append(out, FileInfo{
				Path: childPath, Name: name, IsDir: true, Mode: fs.ModeDir | 0o755,
			})
			seen[name] = true
		}
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("list %q: %w", clean, err)
	}

	// An empty result is ambiguous in a flat keyspace: it means either an empty
	// directory or no directory at all. Only the second is an error.
	if len(out) == 0 && clean != "" {
		ok, derr := s.dirExists(ctx, clean)
		if derr != nil {
			return nil, fmt.Errorf("list %q: %w", clean, derr)
		}
		if !ok {
			return nil, fmt.Errorf("%w: %q", ErrNotFound, clean)
		}
	}

	sort.Slice(out, func(i, j int) bool {
		if out[i].IsDir != out[j].IsDir {
			return out[i].IsDir
		}
		return strings.ToLower(out[i].Name) < strings.ToLower(out[j].Name)
	})
	return out, nil
}

func (s *S3) Open(ctx context.Context, p string, offset, length int64) (io.ReadCloser, error) {
	k, clean, err := s.key(p)
	if err != nil {
		return nil, err
	}
	if clean == "" {
		return nil, fmt.Errorf("%w: %q", ErrIsDir, clean)
	}
	rc, err := s.client.Get(ctx, k, offset, length)
	if err != nil {
		if s3.IsNotFound(err) {
			return nil, fmt.Errorf("%w: %q", ErrNotFound, clean)
		}
		return nil, fmt.Errorf("open %q: %w", clean, err)
	}
	return rc, nil
}

// Create buffers to local disk and PUTs on Close.
//
// This satisfies the atomic-write invariant by a different mechanism than the
// local backend: a PUT replaces a key in one step, and a reader sees either the
// old object or the new one, never a half-written mix. An abandoned write never
// issues the PUT at all.
func (s *S3) CreateInExistingParent(ctx context.Context, p string) (AtomicWriter, error) {
	_, clean, err := s.key(p)
	if err != nil {
		return nil, err
	}
	parent := path.Dir(clean)
	if parent == "." {
		parent = ""
	}
	fi, err := s.Stat(ctx, parent)
	if err != nil {
		return nil, err
	}
	if !fi.IsDir {
		return nil, ErrNotDir
	}
	return s.Create(ctx, clean)
}

func (s *S3) Create(ctx context.Context, p string) (AtomicWriter, error) {
	k, clean, err := s.key(p)
	if err != nil {
		return nil, err
	}
	if clean == "" {
		return nil, fmt.Errorf("%w: cannot write to the space root", ErrIsDir)
	}
	tmp, err := os.CreateTemp(s.stage, "s3-upload-*")
	if err != nil {
		return nil, fmt.Errorf("stage %q: %w", clean, err)
	}
	return &s3File{ctx: ctx, client: s.client, key: k, path: clean, tmp: tmp}, nil
}

type s3File struct {
	ctx     context.Context
	client  *s3.Client
	key     string
	path    string
	tmp     *os.File
	closed  bool
	aborted bool
}

func (f *s3File) Write(b []byte) (int, error) {
	if f.aborted || f.closed {
		return 0, os.ErrClosed
	}
	return f.tmp.Write(b)
}

func (f *s3File) Close() error {
	if f.aborted || f.closed {
		return nil
	}
	f.closed = true
	defer os.Remove(f.tmp.Name())

	size, err := f.tmp.Seek(0, io.SeekEnd)
	if err != nil {
		f.tmp.Close()
		return fmt.Errorf("stage %q: %w", f.path, err)
	}
	if _, err := f.tmp.Seek(0, io.SeekStart); err != nil {
		f.tmp.Close()
		return fmt.Errorf("stage %q: %w", f.path, err)
	}
	defer f.tmp.Close()

	if err := f.client.Put(f.ctx, f.key, f.tmp, size, ""); err != nil {
		return fmt.Errorf("publish %q: %w", f.path, err)
	}
	return nil
}

func (f *s3File) Abort() error {
	if f.closed || f.aborted {
		return nil
	}
	f.aborted = true
	f.tmp.Close()
	return os.Remove(f.tmp.Name())
}

func (s *S3) Mkdir(ctx context.Context, p string) error {
	_, clean, err := s.key(p)
	if err != nil {
		return err
	}
	if clean == "" {
		return nil // the root always exists
	}
	if _, err := s.Stat(ctx, clean); err == nil {
		return fmt.Errorf("%w: %q", ErrExists, clean)
	}
	// A zero-byte marker, so an empty folder survives. Once the folder has
	// contents the marker is redundant but harmless, and removing it would make
	// the folder vanish again when it is emptied.
	if err := s.client.Put(ctx, s.dirKey(clean), strings.NewReader(""), 0, ""); err != nil {
		return fmt.Errorf("mkdir %q: %w", clean, err)
	}
	return nil
}

func (s *S3) Rename(ctx context.Context, oldPath, newPath string) error {
	oldKey, oldClean, err := s.key(oldPath)
	if err != nil {
		return err
	}
	newKey, newClean, err := s.key(newPath)
	if err != nil {
		return err
	}
	if newClean == "" {
		return fmt.Errorf("%w: cannot replace the space root", ErrIsDir)
	}
	if oldClean == newClean {
		return nil
	}
	// Moving a directory beneath itself would copy objects into the set being
	// enumerated and never terminate.
	if strings.HasPrefix(newClean+"/", oldClean+"/") {
		return fmt.Errorf("cannot move %q into its own subtree", oldClean)
	}
	if _, err := s.Stat(ctx, newClean); err == nil {
		return fmt.Errorf("%w: %q", ErrExists, newClean)
	}

	info, err := s.Stat(ctx, oldClean)
	if err != nil {
		return err
	}

	if !info.IsDir {
		if err := s.client.Copy(ctx, oldKey, newKey); err != nil {
			if s3.IsNotFound(err) {
				return fmt.Errorf("%w: %q", ErrNotFound, oldClean)
			}
			return fmt.Errorf("rename %q to %q: %w", oldClean, newClean, err)
		}
		if err := s.client.Delete(ctx, oldKey); err != nil {
			return fmt.Errorf("rename %q: remove original: %w", oldClean, err)
		}
		return nil
	}

	// A directory move is a copy of every object beneath it. Not atomic: an
	// interruption leaves objects in both places, which the scanner reconciles
	// into a visible half-move rather than data loss.
	oldDir, newDir := s.dirKey(oldClean), s.dirKey(newClean)
	var keys []string
	if err := s.client.List(ctx, oldDir, "", func(page s3.Page) error {
		for _, o := range page.Objects {
			keys = append(keys, o.Key)
		}
		return nil
	}); err != nil {
		return fmt.Errorf("rename %q: list: %w", oldClean, err)
	}
	for _, k := range keys {
		dst := newDir + strings.TrimPrefix(k, oldDir)
		if err := s.client.Copy(ctx, k, dst); err != nil {
			return fmt.Errorf("rename %q: copy %q: %w", oldClean, k, err)
		}
	}
	for _, k := range keys {
		if err := s.client.Delete(ctx, k); err != nil {
			return fmt.Errorf("rename %q: remove %q: %w", oldClean, k, err)
		}
	}
	return nil
}

func (s *S3) Remove(ctx context.Context, p string) error {
	k, clean, err := s.key(p)
	if err != nil {
		return err
	}
	if clean == "" {
		return fmt.Errorf("%w: cannot remove the space root", ErrIsDir)
	}

	info, err := s.Stat(ctx, clean)
	if err != nil {
		return err
	}
	if info.IsDir {
		children, err := s.List(ctx, clean)
		if err != nil {
			return err
		}
		if len(children) > 0 {
			return fmt.Errorf("%w: %q", ErrNotEmpty, clean)
		}
		if err := s.client.Delete(ctx, s.dirKey(clean)); err != nil {
			return fmt.Errorf("remove %q: %w", clean, err)
		}
		return nil
	}
	if err := s.client.Delete(ctx, k); err != nil {
		return fmt.Errorf("remove %q: %w", clean, err)
	}
	return nil
}

func (s *S3) RemoveAll(ctx context.Context, p string) error {
	k, clean, err := s.key(p)
	if err != nil {
		return err
	}
	if clean == "" {
		return fmt.Errorf("%w: refusing to delete the space root", ErrIsDir)
	}

	var keys []string
	if err := s.client.List(ctx, s.dirKey(clean), "", func(page s3.Page) error {
		for _, o := range page.Objects {
			keys = append(keys, o.Key)
		}
		return nil
	}); err != nil {
		return fmt.Errorf("remove tree %q: %w", clean, err)
	}
	keys = append(keys, k) // the path itself, when it is a file

	for _, key := range keys {
		if err := s.client.Delete(ctx, key); err != nil {
			return fmt.Errorf("remove tree %q: %w", clean, err)
		}
	}
	return nil
}

func (s *S3) Walk(ctx context.Context, root string, fn func(FileInfo) error) error {
	_, cleanRoot, err := s.key(root)
	if err != nil {
		return err
	}
	dir := s.dirKey(cleanRoot)

	return s.client.List(ctx, dir, "", func(page s3.Page) error {
		for _, o := range page.Objects {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			// Directory markers are not files and must not be indexed.
			if strings.HasSuffix(o.Key, "/") {
				continue
			}
			virt := strings.TrimPrefix(o.Key, s.prefix)
			if vfs.IsHidden(virt) {
				continue
			}
			if err := fn(FileInfo{
				Path: virt, Name: path.Base(virt), Size: o.Size,
				ModTime: o.LastModified, Mode: 0o644,
			}); err != nil {
				return err
			}
		}
		return nil
	})
}

// StageDir exposes the local buffer directory, which the upload and thumbnail
// paths need because neither can work directly against an object store.
func (s *S3) StageDir() string { return s.stage }

// cleanStage removes buffered files left behind by a crash. Called at startup;
// an abandoned stage file is never referenced again, so age is the only test
// that matters.
func (s *S3) cleanStage() error {
	entries, err := os.ReadDir(s.stage)
	if err != nil {
		return err
	}
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), "s3-upload-") {
			os.Remove(filepath.Join(s.stage, e.Name()))
		}
	}
	return nil
}
