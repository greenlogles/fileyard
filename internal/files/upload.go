package files

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"time"

	"github.com/greenlogles/fileyard/internal/auth"
	"github.com/greenlogles/fileyard/internal/db"
	"github.com/greenlogles/fileyard/internal/space"
	"github.com/greenlogles/fileyard/internal/storage"
	"github.com/greenlogles/fileyard/internal/vfs"
)

var (
	ErrUploadNotFound = errors.New("upload session not found")
	ErrOffsetMismatch = errors.New("chunk offset does not match what the server has")
)

// UploadTTL bounds how long an abandoned upload occupies disk before the
// janitor reclaims it.
const UploadTTL = 24 * time.Hour

// Upload is a resumable upload session.
//
// The design is deliberately close to tus: create a session declaring the total
// size, then PATCH successive byte ranges at a known offset. A client that
// reconnects asks for the current offset and continues, so a 20 GB transfer
// survives flaky Wi-Fi and a server restart.
type Upload struct {
	ID       string    `json:"id"`
	SpaceID  string    `json:"spaceId"`
	Path     string    `json:"path"`
	Size     int64     `json:"size"`
	Received int64     `json:"received"`
	Created  time.Time `json:"created"`
}

type UploadService struct {
	files       *Service
	db          *db.DB
	uploadLocks keyedLocker
}

func NewUploadService(files *Service, database *db.DB) *UploadService {
	return &UploadService{files: files, db: database}
}

// Create starts a session. The destination is validated now so a client does
// not discover a bad path only after transferring gigabytes.
func (u *UploadService) Create(ctx context.Context, spaceID, filePath, userID string, size int64) (*Upload, error) {
	clean, err := vfs.CleanPath(filePath)
	if err != nil {
		return nil, err
	}
	if clean == "" {
		return nil, fmt.Errorf("%w: cannot upload to the space root", ErrIsDir)
	}
	if size < 0 {
		return nil, errors.New("declared size must not be negative")
	}
	if u.files.maxUpload > 0 && size > u.files.maxUpload {
		return nil, fmt.Errorf("%w: declared %d bytes", ErrTooLarge, size)
	}
	if _, err := u.files.spaces.Require(ctx, userID, spaceID, clean, space.RoleEditor); err != nil {
		return nil, err
	}

	backend, err := u.files.spaces.Backend(ctx, spaceID)
	if err != nil {
		return nil, err
	}

	if u.files.quota != nil {
		// Failing here, before any staging file exists, means a client over
		// quota finds out from the very first request rather than after
		// transferring gigabytes it would only have to discard.
		var existingSize int64
		if fi, err := backend.Stat(ctx, clean); err == nil {
			existingSize = fi.Size
		} else if !errors.Is(err, storage.ErrNotFound) {
			return nil, mapStorageErr(err)
		}
		if err := u.files.checkQuota(ctx, spaceID, size-existingSize); err != nil {
			return nil, err
		}
	}

	if err := u.files.disk.Check(backend.LocalScratch(), size); err != nil {
		return nil, err
	}

	id := auth.NewID()
	tempName := "upload-" + id
	f, err := createStage(backend, tempName)
	if err != nil {
		return nil, fmt.Errorf("create staging file: %w", err)
	}
	f.Close()

	now := db.Now()
	_, err = u.db.ExecContext(ctx, `
		INSERT INTO uploads (id, space_id, path, size, received, temp_name, created_by, created_at, updated_at, expires_at)
		VALUES (?, ?, ?, ?, 0, ?, ?, ?, ?, ?)`,
		id, spaceID, clean, size, tempName, userID, now, now, now+UploadTTL.Milliseconds())
	if err != nil {
		removeStage(backend, tempName)
		return nil, fmt.Errorf("record upload session: %w", err)
	}

	return &Upload{ID: id, SpaceID: spaceID, Path: clean, Size: size, Created: db.ToTime(now)}, nil
}

// Get returns a session so a reconnecting client can learn the current offset.
func (u *UploadService) Get(ctx context.Context, uploadID, userID string) (*Upload, error) {
	var (
		up      Upload
		owner   string
		created int64
	)
	err := u.db.QueryRowContext(ctx, `
		SELECT id, space_id, path, size, received, created_by, created_at
		FROM uploads WHERE id = ?`, uploadID).
		Scan(&up.ID, &up.SpaceID, &up.Path, &up.Size, &up.Received, &owner, &created)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrUploadNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("look up upload: %w", err)
	}
	// A session belongs to whoever created it. Without this check, knowing an
	// upload ID would let one user append to another's transfer.
	if owner != userID {
		return nil, ErrUploadNotFound
	}
	up.Created = db.ToTime(created)
	return &up, nil
}

// WriteChunk appends bytes at offset. The offset must match what the server
// already holds, so a duplicated or out-of-order chunk is rejected rather than
// silently corrupting the file.
func (u *UploadService) WriteChunk(ctx context.Context, uploadID, userID string, offset int64, r io.Reader) (*Upload, error) {
	unlock := u.uploadLocks.lock(uploadID)
	defer unlock()

	up, err := u.Get(ctx, uploadID, userID)
	if err != nil {
		return nil, err
	}
	if offset != up.Received {
		return nil, fmt.Errorf("%w: client says %d, server has %d", ErrOffsetMismatch, offset, up.Received)
	}

	backend, err := u.files.spaces.Backend(ctx, up.SpaceID)
	if err != nil {
		return nil, err
	}
	if _, err := u.files.spaces.Require(ctx, userID, up.SpaceID, up.Path, space.RoleEditor); err != nil {
		return nil, err
	}

	// Again on every chunk: other uploads have been filling the same disk.
	if err := u.files.disk.Check(backend.LocalScratch(), 0); err != nil {
		return nil, err
	}

	f, err := openStage(backend, "upload-"+up.ID, os.O_WRONLY)
	if err != nil {
		if os.IsNotExist(err) {
			u.db.ExecContext(ctx, `DELETE FROM uploads WHERE id = ?`, uploadID)
			return nil, fmt.Errorf("%w: staged data is gone", ErrUploadNotFound)
		}
		return nil, fmt.Errorf("open staged upload: %w", err)
	}
	defer f.Close()

	// The database offset is authoritative after a crash or a failed progress
	// update. Discard any bytes that were written but never committed there.
	if err := f.Truncate(offset); err != nil {
		return nil, fmt.Errorf("reset staged upload: %w", err)
	}
	if _, err := f.Seek(offset, io.SeekStart); err != nil {
		return nil, fmt.Errorf("seek staged upload: %w", err)
	}

	// Always enforce the declared size, including zero. A zero-byte upload is
	// valid, but it is not an unspecified-length upload.
	remaining := up.Size - offset
	if remaining < 0 {
		return nil, fmt.Errorf("%w: server offset exceeds the declared size", ErrTooLarge)
	}
	n, err := io.Copy(f, u.files.disk.Reader(backend.LocalScratch(), io.LimitReader(r, remaining+1)))
	if err != nil {
		_ = f.Truncate(offset)
		return nil, fmt.Errorf("write chunk: %w", err)
	}
	if n > remaining {
		// io.Copy had to write one probe byte to detect the overflow. Roll it
		// back so a later completion can never publish bytes absent from the DB.
		if err := f.Truncate(offset); err != nil {
			return nil, fmt.Errorf("discard oversized chunk: %w", err)
		}
		return nil, fmt.Errorf("%w: exceeds the declared size", ErrTooLarge)
	}

	newReceived := offset + n
	if _, err := u.db.ExecContext(ctx,
		`UPDATE uploads SET received = ?, updated_at = ? WHERE id = ?`,
		newReceived, db.Now(), uploadID); err != nil {
		return nil, fmt.Errorf("update upload progress: %w", err)
	}
	up.Received = newReceived
	return up, nil
}

// Complete publishes the staged bytes to their destination.
func (u *UploadService) Complete(ctx context.Context, uploadID, userID string) (*Entry, error) {
	unlockUpload := u.uploadLocks.lock(uploadID)
	defer unlockUpload()

	up, err := u.Get(ctx, uploadID, userID)
	if err != nil {
		return nil, err
	}
	if up.Received != up.Size {
		return nil, fmt.Errorf("upload is incomplete: %d of %d bytes", up.Received, up.Size)
	}

	backend, err := u.files.spaces.Backend(ctx, up.SpaceID)
	if err != nil {
		return nil, err
	}
	if _, err := u.files.spaces.Require(ctx, userID, up.SpaceID, up.Path, space.RoleEditor); err != nil {
		return nil, err
	}

	defer u.files.lock(up.SpaceID, up.Path)()

	f, err := openStage(backend, "upload-"+up.ID, os.O_RDONLY)
	if err != nil {
		return nil, fmt.Errorf("open completed upload: %w", err)
	}
	fi, err := f.Stat()
	if err != nil {
		f.Close()
		return nil, fmt.Errorf("stat completed upload: %w", err)
	}
	if fi.Size() != up.Size {
		f.Close()
		return nil, fmt.Errorf("staged upload size is %d, expected %d", fi.Size(), up.Size)
	}
	// Sync before publishing: the same durability requirement as any other
	// write, since the rename below makes these bytes the user's file.
	if err := f.Sync(); err != nil {
		f.Close()
		return nil, fmt.Errorf("sync completed upload: %w", err)
	}
	f.Close()

	// Recheck at publish time: another upload may have consumed the available
	// quota since this session was created.
	if u.files.quota != nil {
		var existingSize int64
		if current, err := backend.Stat(ctx, up.Path); err == nil {
			existingSize = current.Size
		} else if !errors.Is(err, storage.ErrNotFound) {
			return nil, mapStorageErr(err)
		}
		if err := u.files.checkQuota(ctx, up.SpaceID, up.Size-existingSize); err != nil {
			return nil, err
		}
	}

	if err := publishStaged(ctx, backend, "upload-"+up.ID, up.Path); err != nil {
		return nil, fmt.Errorf("publish upload to %q: %w", up.Path, err)
	}

	if _, err := u.db.ExecContext(ctx, `DELETE FROM uploads WHERE id = ?`, uploadID); err != nil {
		return nil, fmt.Errorf("clear upload session: %w", err)
	}
	return u.files.reindex(ctx, up.SpaceID, up.Path)
}

// Abort discards a session and its staged bytes.
func (u *UploadService) Abort(ctx context.Context, uploadID, userID string) error {
	unlock := u.uploadLocks.lock(uploadID)
	defer unlock()

	up, err := u.Get(ctx, uploadID, userID)
	if err != nil {
		return err
	}
	backend, err := u.files.spaces.Backend(ctx, up.SpaceID)
	if err != nil {
		return err
	}
	removeStage(backend, "upload-"+up.ID)
	_, err = u.db.ExecContext(ctx, `DELETE FROM uploads WHERE id = ?`, uploadID)
	return err
}

// PurgeExpired reclaims disk from abandoned uploads. Without this, every
// cancelled transfer would occupy its full staged size forever.
func (u *UploadService) PurgeExpired(ctx context.Context) (int, error) {
	rows, err := u.db.QueryContext(ctx,
		`SELECT id, space_id FROM uploads WHERE expires_at < ?`, db.Now())
	if err != nil {
		return 0, fmt.Errorf("find expired uploads: %w", err)
	}
	type target struct{ id, spaceID string }
	var targets []target
	for rows.Next() {
		var t target
		if err := rows.Scan(&t.id, &t.spaceID); err != nil {
			rows.Close()
			return 0, err
		}
		targets = append(targets, t)
	}
	rows.Close()

	purged := 0
	for _, t := range targets {
		unlock := u.uploadLocks.lock(t.id)
		if backend, err := u.files.spaces.Backend(ctx, t.spaceID); err == nil {
			removeStage(backend, "upload-"+t.id)
		}
		if _, err := u.db.ExecContext(ctx, `DELETE FROM uploads WHERE id = ?`, t.id); err == nil {
			purged++
		}
		unlock()
	}
	return purged, nil
}

// stagePath is where a resumable upload accumulates before it is published.
//
// LocalScratch is always a real directory, including for an object store: a
// partially received upload cannot live in a bucket, because an object appears
// only once it is complete and there is nothing to append to.
func stagePath(backend storage.Backend, name string) string {
	return filepath.Join(backend.LocalScratch(), "tmp", name)
}

func rootedStagePath(name string) string {
	return filepath.Join(vfs.SidecarDir, "tmp", name)
}

func createStage(backend storage.Backend, name string) (*os.File, error) {
	if tree, ok := backend.(storage.RootedLocalTree); ok {
		root, err := tree.OpenRoot()
		if err != nil {
			return nil, err
		}
		defer root.Close()
		if err := root.MkdirAll(filepath.Join(vfs.SidecarDir, "tmp"), 0o750); err != nil {
			return nil, err
		}
		return root.OpenFile(rootedStagePath(name), os.O_CREATE|os.O_WRONLY|os.O_EXCL, 0o640)
	}
	tempPath := stagePath(backend, name)
	if err := os.MkdirAll(filepath.Dir(tempPath), 0o750); err != nil {
		return nil, err
	}
	return os.OpenFile(tempPath, os.O_CREATE|os.O_WRONLY|os.O_EXCL, 0o640)
}

func openStage(backend storage.Backend, name string, flag int) (*os.File, error) {
	if tree, ok := backend.(storage.RootedLocalTree); ok {
		root, err := tree.OpenRoot()
		if err != nil {
			return nil, err
		}
		f, err := root.OpenFile(rootedStagePath(name), flag, 0o640)
		root.Close()
		return f, err
	}
	return os.OpenFile(stagePath(backend, name), flag, 0o640)
}

func removeStage(backend storage.Backend, name string) {
	if tree, ok := backend.(storage.RootedLocalTree); ok {
		root, err := tree.OpenRoot()
		if err == nil {
			_ = root.Remove(rootedStagePath(name))
			_ = root.Close()
		}
		return
	}
	_ = os.Remove(stagePath(backend, name))
}

// publishStaged moves a completed staging file to its final path.
//
// The two branches are a performance decision, not an accident. On a real tree
// the staging file already sits on the destination filesystem, so rename(2)
// publishes it instantly however large it is; streaming it through the backend
// instead would copy every byte a second time. An object store has no rename,
// so there the bytes genuinely have to be uploaded.
func publishStaged(ctx context.Context, backend storage.Backend, tempName, destPath string) error {
	if tree, ok := backend.(storage.RootedLocalTree); ok {
		clean, err := vfs.CleanPath(destPath)
		if err != nil {
			return err
		}
		root, err := tree.OpenRoot()
		if err != nil {
			return err
		}
		defer root.Close()
		dst := filepath.FromSlash(clean)
		if err := storage.RejectSymlinkPath(root, dst, true); err != nil {
			return err
		}
		if err := root.MkdirAll(filepath.Dir(dst), 0o750); err != nil {
			return fmt.Errorf("create destination directory: %w", err)
		}
		if err := storage.RejectSymlinkPath(root, dst, true); err != nil {
			return err
		}
		_ = storage.StampAfterDest(root, rootedStagePath(tempName), dst)
		return root.Rename(rootedStagePath(tempName), dst)
	}

	tempPath := stagePath(backend, tempName)
	f, err := os.Open(tempPath)
	if err != nil {
		return err
	}
	defer func() {
		f.Close()
		os.Remove(tempPath)
	}()

	w, err := backend.Create(ctx, destPath)
	if err != nil {
		return err
	}
	if _, err := io.Copy(w, f); err != nil {
		w.Abort()
		return err
	}
	return w.Close()
}
