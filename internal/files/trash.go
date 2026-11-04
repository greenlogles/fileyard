package files

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"path"
	"time"

	"github.com/greenlogles/fileyard/internal/auth"
	"github.com/greenlogles/fileyard/internal/db"
	"github.com/greenlogles/fileyard/internal/storage"
	"github.com/greenlogles/fileyard/internal/vfs"
)

var ErrTrashNotFound = errors.New("trash item not found")

type TrashItem struct {
	ID        string    `json:"id"`
	SpaceID   string    `json:"spaceId"`
	OrigPath  string    `json:"origPath"`
	Name      string    `json:"name"`
	Size      int64     `json:"size"`
	IsDir     bool      `json:"isDir"`
	DeletedAt time.Time `json:"deletedAt"`
	PurgeAt   time.Time `json:"purgeAt"`
}

// TrashService moves deletions into a per-space sidecar instead of unlinking
// them, and puts them back on request.
type TrashService struct {
	files     *Service
	db        *db.DB
	retention time.Duration
}

func NewTrashService(files *Service, database *db.DB, retention time.Duration) *TrashService {
	return &TrashService{files: files, db: database, retention: retention}
}

// Delete moves a path into the space's trash.
//
// The bytes move by rename(2) within the same filesystem, so deleting a 50 GB
// folder is instant and costs no extra space -- which is why the trash lives
// inside the space rather than in one global location that might be a different
// mount.
func (t *TrashService) Delete(ctx context.Context, spaceID, filePath, userID string) (*TrashItem, error) {
	return t.DeleteIfMatch(ctx, spaceID, filePath, userID, "")
}

// DeleteIfMatch moves a path to trash only when it is still the version the
// caller observed. An empty expectedETag keeps interactive/browser deletion
// unconditional for backwards compatibility.
func (t *TrashService) DeleteIfMatch(ctx context.Context, spaceID, filePath, userID, expectedETag string) (*TrashItem, error) {
	clean, err := vfs.CleanPath(filePath)
	if err != nil {
		return nil, err
	}
	if clean == "" {
		return nil, fmt.Errorf("%w: cannot delete the space root", ErrIsDir)
	}
	defer t.files.lock(spaceID, clean)()

	backend, err := t.files.spaces.Backend(ctx, spaceID)
	if err != nil {
		return nil, err
	}
	fi, err := backend.Stat(ctx, clean)
	if err != nil {
		if expectedETag != "" && errors.Is(err, storage.ErrNotFound) {
			return nil, t.files.newConflict(ctx, spaceID, clean, storage.FileInfo{}, false)
		}
		return nil, mapStorageErr(err)
	}
	if expectedETag != "" && makeETag(fi) != expectedETag {
		return nil, t.files.newConflict(ctx, spaceID, clean, fi, true)
	}

	size := fi.Size
	if fi.IsDir {
		// A directory's own size is meaningless; sum the tree so the trash view
		// can show how much space a restore or purge would move.
		size = t.treeSize(ctx, spaceID, clean)
	}

	id := auth.NewID()
	now := db.Now()
	purgeAt := now + t.retention.Milliseconds()

	sc, ok := backend.(storage.SidecarStore)
	if !ok {
		return nil, fmt.Errorf("this space's storage cannot hold a trash")
	}

	// Each item gets its own directory so two files deleted from different
	// folders with the same name cannot collide in the trash.
	rel := trashRel(id, path.Base(clean))
	if err := sc.SidecarMoveIn(ctx, clean, rel); err != nil {
		return nil, fmt.Errorf("move %q to trash: %w", clean, err)
	}

	item := &TrashItem{
		ID:        id,
		SpaceID:   spaceID,
		OrigPath:  clean,
		Name:      path.Base(clean),
		Size:      size,
		IsDir:     fi.IsDir,
		DeletedAt: db.ToTime(now),
		PurgeAt:   db.ToTime(purgeAt),
	}
	_, err = t.db.ExecContext(ctx, `
		INSERT INTO trash (id, space_id, orig_path, name, size, is_dir, deleted_by, deleted_at, purge_after)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		id, spaceID, clean, item.Name, size, boolInt(fi.IsDir), userID, now, purgeAt)
	if err != nil {
		// Put it back rather than orphaning the bytes in a directory nothing
		// references: an unreferenced trash dir is invisible and never purged.
		_ = sc.SidecarMoveOut(ctx, rel, clean)
		return nil, fmt.Errorf("record trash item: %w", err)
	}

	if err := t.files.idx.Remove(ctx, spaceID, clean); err != nil {
		return nil, err
	}
	return item, nil
}

func (t *TrashService) treeSize(ctx context.Context, spaceID, root string) int64 {
	var total int64
	err := t.db.QueryRowContext(ctx, `
		SELECT coalesce(sum(size), 0) FROM files
		WHERE space_id = ? AND is_dir = 0 AND (path = ? OR path LIKE ? ESCAPE '\')`,
		spaceID, root, escapeLike(root)+`/%`).Scan(&total)
	if err != nil {
		return 0
	}
	return total
}

// Restore puts an item back at its original path.
func (t *TrashService) Restore(ctx context.Context, spaceID, itemID string) (*Entry, error) {
	var (
		origPath string
		name     string
	)
	err := t.db.QueryRowContext(ctx,
		`SELECT orig_path, name FROM trash WHERE id = ? AND space_id = ?`, itemID, spaceID).
		Scan(&origPath, &name)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrTrashNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("look up trash item: %w", err)
	}

	backend, err := t.files.spaces.Backend(ctx, spaceID)
	if err != nil {
		return nil, err
	}

	sc, ok := backend.(storage.SidecarStore)
	if !ok {
		return nil, fmt.Errorf("this space's storage cannot hold a trash")
	}
	rel := trashRel(itemID, name)

	// Something else may occupy the original path now. Overwriting it would
	// destroy a file the user never asked to replace, so restore alongside.
	target := origPath
	if _, err := backend.Stat(ctx, origPath); err == nil {
		target = uniqueName(ctx, backend, origPath)
	}

	if err := sc.SidecarMoveOut(ctx, rel, target); err != nil {
		if errors.Is(err, storage.ErrNotFound) {
			// The row outlived its bytes; drop the row so the UI stops showing
			// an item that cannot be restored.
			t.db.ExecContext(ctx, `DELETE FROM trash WHERE id = ?`, itemID)
			return nil, fmt.Errorf("%w: contents are gone", ErrTrashNotFound)
		}
		return nil, fmt.Errorf("restore %q: %w", origPath, err)
	}

	_ = sc.SidecarRemoveAll(ctx, trashItemRel(itemID))
	if _, err := t.db.ExecContext(ctx, `DELETE FROM trash WHERE id = ?`, itemID); err != nil {
		return nil, fmt.Errorf("clear trash row: %w", err)
	}

	if err := t.files.reindexTree(ctx, spaceID, target); err != nil {
		return nil, err
	}
	return t.files.Stat(ctx, spaceID, target)
}

// trashItemRel is a trash item's own directory inside the sidecar, and
// trashRel one entry within it. Both are defined here rather than assembled at
// each call site so the layout on disk has one definition.
func trashItemRel(itemID string) string { return "trash/" + itemID }

func trashRel(itemID, name string) string { return trashItemRel(itemID) + "/" + name }

// uniqueName finds a free "name (2).ext" style path next to the original.
func uniqueName(ctx context.Context, backend storage.Backend, origPath string) string {
	ext := path.Ext(origPath)
	base := origPath[:len(origPath)-len(ext)]
	for i := 2; i < 1000; i++ {
		candidate := fmt.Sprintf("%s (%d)%s", base, i, ext)
		if _, err := backend.Stat(ctx, candidate); errors.Is(err, storage.ErrNotFound) {
			return candidate
		}
	}
	return fmt.Sprintf("%s (%s)%s", base, auth.NewID()[:6], ext)
}

func (t *TrashService) List(ctx context.Context, spaceID string) ([]TrashItem, error) {
	rows, err := t.db.QueryContext(ctx, `
		SELECT id, space_id, orig_path, name, size, is_dir, deleted_at, purge_after
		FROM trash WHERE space_id = ? ORDER BY deleted_at DESC`, spaceID)
	if err != nil {
		return nil, fmt.Errorf("list trash: %w", err)
	}
	defer rows.Close()

	var out []TrashItem
	for rows.Next() {
		var (
			it                 TrashItem
			isDir              int
			deletedAt, purgeAt int64
		)
		if err := rows.Scan(&it.ID, &it.SpaceID, &it.OrigPath, &it.Name, &it.Size,
			&isDir, &deletedAt, &purgeAt); err != nil {
			return nil, fmt.Errorf("scan trash item: %w", err)
		}
		it.IsDir = isDir == 1
		it.DeletedAt = db.ToTime(deletedAt)
		it.PurgeAt = db.ToTime(purgeAt)
		out = append(out, it)
	}
	return out, rows.Err()
}

// Purge permanently removes one item.
func (t *TrashService) Purge(ctx context.Context, spaceID, itemID string) error {
	backend, err := t.files.spaces.Backend(ctx, spaceID)
	if err != nil {
		return err
	}
	sc, ok := backend.(storage.SidecarStore)
	if !ok {
		return fmt.Errorf("this space's storage cannot hold a trash")
	}
	if err := sc.SidecarRemoveAll(ctx, trashItemRel(itemID)); err != nil {
		return fmt.Errorf("purge trash contents: %w", err)
	}
	res, err := t.db.ExecContext(ctx, `DELETE FROM trash WHERE id = ? AND space_id = ?`, itemID, spaceID)
	if err != nil {
		return fmt.Errorf("purge trash row: %w", err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrTrashNotFound
	}
	return nil
}

func (t *TrashService) Empty(ctx context.Context, spaceID string) error {
	items, err := t.List(ctx, spaceID)
	if err != nil {
		return err
	}
	for _, it := range items {
		if err := t.Purge(ctx, spaceID, it.ID); err != nil {
			return err
		}
	}
	return nil
}

// PurgeExpired removes items past their retention window. Run periodically by
// the server's janitor.
func (t *TrashService) PurgeExpired(ctx context.Context) (int, error) {
	rows, err := t.db.QueryContext(ctx,
		`SELECT id, space_id FROM trash WHERE purge_after < ?`, db.Now())
	if err != nil {
		return 0, fmt.Errorf("find expired trash: %w", err)
	}
	type target struct{ id, spaceID string }
	var targets []target
	for rows.Next() {
		var tg target
		if err := rows.Scan(&tg.id, &tg.spaceID); err != nil {
			rows.Close()
			return 0, err
		}
		targets = append(targets, tg)
	}
	rows.Close()

	purged := 0
	for _, tg := range targets {
		if err := t.Purge(ctx, tg.spaceID, tg.id); err != nil {
			// One unreadable item must not stall the whole purge.
			continue
		}
		purged++
	}
	return purged, nil
}

func boolInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

func escapeLike(s string) string {
	r := []rune(s)
	out := make([]rune, 0, len(r))
	for _, c := range r {
		switch c {
		case '\\', '%', '_':
			out = append(out, '\\')
		}
		out = append(out, c)
	}
	return string(out)
}
