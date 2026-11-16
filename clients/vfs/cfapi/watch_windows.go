//go:build windows

package cfapi

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

// The Cloud Filter notifications only ever describe placeholders. A file the
// user creates in the folder is an ordinary NTFS file until MarkSynced turns
// it into one, so nothing reports it: observed on real Windows, where a new
// file waited for the ten-minute Reconcile. ReadDirectoryChangesW reports
// every name in the tree, placeholder or not, and feeds the settler; the
// settler decides when a file has stopped changing.
//
// Only appearances and modifications are taken from it. Deletes and renames
// stay with NOTIFY_DELETE_COMPLETION / NOTIFY_RENAME_COMPLETION and
// Reconcile: a watcher reporting the old half of a placeholder rename as a
// delete would remove the server's copy before the rename could move it.
//
// Unverified: never run on real Windows. See doc.go.

const watchMask = windows.FILE_NOTIFY_CHANGE_FILE_NAME | windows.FILE_NOTIFY_CHANGE_DIR_NAME |
	windows.FILE_NOTIFY_CHANGE_SIZE | windows.FILE_NOTIFY_CHANGE_LAST_WRITE

// startWatcher begins watching the root and settling what it reports. Both
// goroutines end with ctx. A watcher that cannot start is logged, not fatal:
// Reconcile still finds everything, only later.
func (v *Volume) startWatcher(ctx context.Context) {
	p, err := windows.UTF16PtrFromString(v.root)
	if err != nil {
		v.log.Warn("cannot watch the folder; local changes wait for the periodic check", "error", err)
		return
	}
	h, err := windows.CreateFile(p, windows.FILE_LIST_DIRECTORY,
		windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE, nil,
		windows.OPEN_EXISTING, windows.FILE_FLAG_BACKUP_SEMANTICS|windows.FILE_FLAG_OVERLAPPED, 0)
	if err != nil {
		v.log.Warn("cannot watch the folder; local changes wait for the periodic check",
			"root", v.root, "error", err)
		return
	}
	go v.watchLoop(ctx, h)
	go v.settleLoop(ctx)
}

func (v *Volume) watchLoop(ctx context.Context, h windows.Handle) {
	defer windows.CloseHandle(h)
	ev, err := windows.CreateEvent(nil, 1, 0, nil)
	if err != nil {
		v.log.Warn("cannot watch the folder; local changes wait for the periodic check", "error", err)
		return
	}
	defer windows.CloseHandle(ev)

	// CancelIoEx is retried until the loop has exited: a cancel that lands
	// between two reads cancels nothing, and the next read would then block
	// forever.
	done := make(chan struct{})
	defer close(done)
	go func() {
		select {
		case <-done:
			return
		case <-ctx.Done():
		}
		for {
			_ = windows.CancelIoEx(h, nil)
			select {
			case <-done:
				return
			case <-time.After(100 * time.Millisecond):
			}
		}
	}()

	buf := make([]byte, 64*1024)
	ov := &windows.Overlapped{HEvent: ev}
	v.log.Info("watching the folder for local changes", "root", v.root)
	for ctx.Err() == nil {
		_ = windows.ResetEvent(ev)
		err := windows.ReadDirectoryChanges(h, &buf[0], uint32(len(buf)), true, watchMask, nil, ov, 0)
		if err != nil && !errors.Is(err, windows.ERROR_IO_PENDING) {
			v.log.Warn("stopped watching the folder; local changes wait for the periodic check", "error", err)
			return
		}
		var n uint32
		err = windows.GetOverlappedResult(h, ov, &n, true)
		switch {
		case ctx.Err() != nil, errors.Is(err, windows.ERROR_OPERATION_ABORTED):
			return
		case errors.Is(err, windows.ERROR_NOTIFY_ENUM_DIR), err == nil && n == 0:
			// The kernel buffer overflowed and the events are gone. Look at
			// the whole tree instead; the settler drops whatever is unchanged.
			v.log.Info("too many changes at once to list; checking the whole folder")
			v.observeTree("")
		case err != nil:
			v.log.Warn("stopped watching the folder; local changes wait for the periodic check", "error", err)
			return
		default:
			v.handleNotifications(buf[:n])
		}
	}
}

func (v *Volume) handleNotifications(buf []byte) {
	for off := 0; off+int(unsafe.Sizeof(windows.FileNotifyInformation{})) <= len(buf); {
		info := (*windows.FileNotifyInformation)(unsafe.Pointer(&buf[off]))
		name := windows.UTF16ToString(unsafe.Slice(&info.FileName, info.FileNameLength/2))
		switch info.Action {
		case windows.FILE_ACTION_ADDED, windows.FILE_ACTION_MODIFIED, windows.FILE_ACTION_RENAMED_NEW_NAME:
			if rel, err := v.clean(filepath.ToSlash(name)); err == nil {
				v.settle.observe(rel)
			}
		}
		if info.NextEntryOffset == 0 {
			return
		}
		off += int(info.NextEntryOffset)
	}
}

// observeTree feeds every entry under dir to the settler. Used after a
// buffer overflow and for a folder that appeared with contents already in it
// (moved or renamed in), whose children produce no events of their own.
func (v *Volume) observeTree(dir string) {
	start := v.root
	if dir != "" {
		start = v.native(dir)
	}
	_ = filepath.WalkDir(start, func(native string, d fs.DirEntry, err error) error {
		if err != nil {
			// One unreadable subfolder must not hide the rest of the tree.
			if d != nil && d.IsDir() && native != start {
				return filepath.SkipDir
			}
			return nil
		}
		if native == start {
			return nil
		}
		rel, relErr := filepath.Rel(v.root, native)
		if relErr != nil {
			return nil
		}
		v.settle.observe(filepath.ToSlash(rel))
		return nil
	})
}

func (v *Volume) settleLoop(ctx context.Context) {
	t := time.NewTicker(settleTick)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		for _, s := range v.settle.tick(v.statRel) {
			v.reportSettled(s)
		}
	}
}

func (v *Volume) statRel(rel string) (observation, bool) {
	fi, err := os.Lstat(v.native(rel))
	if err != nil {
		return observation{}, false
	}
	return observation{size: fi.Size(), modTime: fi.ModTime(), isDir: fi.IsDir()}, true
}

func (v *Volume) reportSettled(s settled) {
	v.mu.Lock()
	prev, tracked := v.items[s.rel]
	v.mu.Unlock()

	change, ok := localChangeFor(s.rel, s.obs, prev, tracked)
	if !ok {
		v.settle.settledInItems(s.rel)
		return
	}
	if !s.obs.isDir && v.openForWriting(s.rel) {
		// Size and time can hold still while a writer is mid-copy: Explorer
		// sets the final size first, and NTFS updates a directory entry's
		// write time lazily. A writer holding the file open is the signal
		// that it is not finished.
		v.log.Debug("local file still open for writing; waiting", "path", s.rel)
		v.settle.observe(s.rel)
		return
	}
	if !v.settle.firstReport(s.rel, s.obs) {
		return
	}
	v.log.Info("local edit detected", "path", s.rel, "kind", change.Kind, "tracked", tracked)
	v.emit(change)
	if s.obs.isDir {
		v.observeTree(s.rel)
	}
}

// openForWriting reports whether another process has rel open with write
// access, by asking for read access while refusing to share writing. Any
// other failure reports false and leaves the upload to fail and retry.
func (v *Volume) openForWriting(rel string) bool {
	native := v.native(rel)
	p, err := windows.UTF16PtrFromString(native)
	if err != nil {
		return false
	}
	// Opening a placeholder raises NOTIFY_FILE_CLOSE_COMPLETION on close;
	// marking it keeps that from being read as another edit. An ordinary
	// file raises nothing, so it is not marked -- a stale mark would swallow
	// a real notification once MarkSynced makes it a placeholder.
	if attrs, err := windows.GetFileAttributes(p); err == nil && attrs&windows.FILE_ATTRIBUTE_REPARSE_POINT != 0 {
		v.selfOps.mark(rel)
	}
	h, err := windows.CreateFile(p, windows.GENERIC_READ,
		windows.FILE_SHARE_READ|windows.FILE_SHARE_DELETE, nil, windows.OPEN_EXISTING, 0, 0)
	if errors.Is(err, windows.ERROR_SHARING_VIOLATION) {
		return true
	}
	if err == nil {
		windows.CloseHandle(h)
	}
	return false
}
