package files

import (
	"context"
	"io"
	"sort"
	"strings"

	"github.com/greenlogles/fileyard/internal/storage"
	"github.com/greenlogles/fileyard/internal/vfs"
)

// A view is a read-only tree shaped like a space -- today, a ZFS snapshot of
// one. These read it the way the live space is read, with two differences:
// nothing is indexed, so listings come from the directory itself, and there
// are no thumbnails, because generating them would write a cache for a tree
// that is visited rarely and never changes.

// ListView lists one folder of a view, folders first, then by name.
func ListView(ctx context.Context, b storage.Backend, dir string) ([]Entry, error) {
	clean, err := vfs.CleanPath(dir)
	if err != nil {
		return nil, err
	}
	infos, err := b.List(ctx, clean)
	if err != nil {
		return nil, mapStorageErr(err)
	}
	out := make([]Entry, 0, len(infos))
	for _, fi := range infos {
		if !fi.IsDir && !fi.IsRegular() {
			continue
		}
		out = append(out, viewEntry(fi))
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].IsDir != out[j].IsDir {
			return out[i].IsDir
		}
		return strings.ToLower(out[i].Name) < strings.ToLower(out[j].Name)
	})
	return out, nil
}

// StatView describes one path of a view.
func StatView(ctx context.Context, b storage.Backend, p string) (*Entry, error) {
	clean, err := vfs.CleanPath(p)
	if err != nil {
		return nil, err
	}
	fi, err := b.Stat(ctx, clean)
	if err != nil {
		return nil, mapStorageErr(err)
	}
	if !fi.IsDir && !fi.IsRegular() {
		return nil, ErrNotFound
	}
	e := viewEntry(fi)
	return &e, nil
}

// OpenView opens a regular file of a view for reading.
func OpenView(ctx context.Context, b storage.Backend, p string) (io.ReadCloser, *Entry, error) {
	e, err := StatView(ctx, b, p)
	if err != nil {
		return nil, nil, err
	}
	if e.IsDir {
		return nil, nil, ErrIsDir
	}
	rc, err := b.Open(ctx, e.Path, 0, -1)
	if err != nil {
		return nil, nil, mapStorageErr(err)
	}
	return rc, e, nil
}

func viewEntry(fi storage.FileInfo) Entry {
	e := toEntry(fi)
	e.Thumb = false
	return e
}
