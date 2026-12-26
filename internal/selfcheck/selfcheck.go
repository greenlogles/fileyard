// Package selfcheck verifies that the server can actually reach and write the
// files it is responsible for.
//
// This exists because the failure it detects is quiet. FileYard runs as one uid;
// the files arrive from rsync, SMB, a restored backup, or another container
// running as a different one. Nothing announces the mismatch. A folder simply
// appears empty, an upload fails with a permission error the user cannot act
// on, or a scan silently skips a subtree it could not read.
//
// The checks answer the operator's real question -- "is my install healthy" --
// in terms they can fix, naming the uid, the path, and the mode.
package selfcheck

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/user"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/greenlogles/fileyard/internal/disk"
	"github.com/greenlogles/fileyard/internal/space"
	"github.com/greenlogles/fileyard/internal/storage"
	"github.com/greenlogles/fileyard/internal/vfs"
)

// Status grades a check.
type Status string

const (
	StatusOK    Status = "ok"
	StatusWarn  Status = "warning"
	StatusError Status = "error"
)

// Check is one verified property of the install.
type Check struct {
	Name   string `json:"name"`
	Status Status `json:"status"`
	Detail string `json:"detail"`
	// Fix is what the operator should do, present only when something is wrong.
	Fix string `json:"fix,omitempty"`
}

// Report is the whole run.
type Report struct {
	Status   Status        `json:"status"`
	RanAt    time.Time     `json:"ranAt"`
	Duration time.Duration `json:"durationNs"`
	UID      int           `json:"uid"`
	GID      int           `json:"gid"`
	Username string        `json:"username,omitempty"`
	Checks   []Check       `json:"checks"`
}

// maxUnreadableListed bounds how many offending paths are named. A tree with a
// systematic ownership problem has thousands, and a report that lists them all
// is unreadable and slow to produce.
const maxUnreadableListed = 10

// Runner performs the checks.
type Runner struct {
	dataDir string
	spaces  *space.Service

	// usageMu is held for a whole measurement, so that requests arriving
	// during one wait for its result instead of walking the disk again.
	usageMu   sync.Mutex
	usageLast *MeasuredStorage
}

// StorageBreakdown reports FileYard's on-disk overhead that is not represented
// by the live-file index. User data totals come from the database; walking only
// sidecars keeps the measurement proportional to generated/history data rather
// than every file in a large library.
type StorageBreakdown struct {
	TrashBytes     int64 `json:"trashBytes"`
	VersionBytes   int64 `json:"versionBytes"`
	PreviewBytes   int64 `json:"previewBytes"`
	TemporaryBytes int64 `json:"temporaryBytes"`
	DatabaseBytes  int64 `json:"databaseBytes"`
}

// MeasuredStorage is a StorageBreakdown and when it was taken.
type MeasuredStorage struct {
	StorageBreakdown
	MeasuredAt time.Time `json:"measuredAt"`
}

func New(dataDir string, spaces *space.Service) *Runner {
	return &Runner{dataDir: dataDir, spaces: spaces}
}

// Capacity reports the filesystem containing the data directory. It is kept
// on Runner so API consumers use the same Bavail-based definition as the
// health check: reserved blocks that this process cannot write are not free.
func (r *Runner) Capacity() (free, total int64, err error) {
	return disk.Free(r.dataDir)
}

// MeasuredUsage returns the last measurement, taking one if there is none or
// refresh asks for it. Statting every preview and version took over half a
// minute on spinning disks, so the result is kept and shown with its age. A
// measurement outlives the request that started it: whoever left the page
// finds it done on their return.
func (r *Runner) MeasuredUsage(ctx context.Context, refresh bool) (MeasuredStorage, error) {
	asked := time.Now()
	r.usageMu.Lock()
	defer r.usageMu.Unlock()
	if last := r.usageLast; last != nil && (!refresh || last.MeasuredAt.After(asked)) {
		return *last, nil
	}
	usage, err := r.StorageUsage(context.WithoutCancel(ctx))
	if err != nil {
		return MeasuredStorage{}, err
	}
	r.usageLast = &MeasuredStorage{StorageBreakdown: usage, MeasuredAt: time.Now()}
	return *r.usageLast, nil
}

// StorageUsage measures local sidecars and database files. Object-store data
// is accounted by the index/quota services and has no meaningful size on this
// server's filesystem.
func (r *Runner) StorageUsage(ctx context.Context) (StorageBreakdown, error) {
	var out StorageBreakdown
	spaces, err := r.spaces.ListAll(ctx)
	if err != nil {
		return out, fmt.Errorf("list spaces for storage usage: %w", err)
	}
	for _, sp := range spaces {
		backend, err := r.spaces.Backend(ctx, sp.ID)
		if err != nil {
			return out, fmt.Errorf("open storage for %s: %w", sp.Name, err)
		}
		tree, ok := backend.(storage.LocalTree)
		if !ok {
			continue
		}
		for name, target := range map[string]*int64{
			"trash": &out.TrashBytes, "versions": &out.VersionBytes,
			"thumbs": &out.PreviewBytes, "tmp": &out.TemporaryBytes,
		} {
			size, err := directoryBytes(filepath.Join(tree.Root(), vfs.SidecarDir, name))
			if err != nil {
				return out, fmt.Errorf("measure %s sidecar for %s: %w", name, sp.Name, err)
			}
			*target += size
		}
	}
	entries, err := os.ReadDir(r.dataDir)
	if err != nil {
		return out, fmt.Errorf("list data directory: %w", err)
	}
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasPrefix(entry.Name(), "fileyard.db") {
			continue
		}
		info, err := entry.Info()
		if err != nil {
			return out, fmt.Errorf("stat database file %s: %w", entry.Name(), err)
		}
		out.DatabaseBytes += info.Size()
	}
	return out, nil
}

func directoryBytes(root string) (int64, error) {
	var total int64
	err := filepath.WalkDir(root, func(_ string, entry fs.DirEntry, err error) error {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		if err != nil {
			return err
		}
		if entry.Type().IsRegular() {
			info, err := entry.Info()
			if err != nil {
				return err
			}
			total += info.Size()
		}
		return nil
	})
	return total, err
}

// Run executes every check. It never returns an error: a check that cannot be
// performed is itself a finding worth reporting.
func (r *Runner) Run(ctx context.Context) *Report {
	start := time.Now()
	rep := &Report{
		RanAt:    start,
		UID:      os.Getuid(),
		GID:      os.Getgid(),
		Status:   StatusOK,
		Username: currentUsername(),
	}

	rep.add(r.checkDataDir())
	rep.add(r.checkAtomicWrite())
	rep.add(r.checkFreeSpace())
	for _, c := range r.checkSpaces(ctx) {
		rep.add(c)
	}

	rep.Duration = time.Since(start)
	return rep
}

func (rep *Report) add(c Check) {
	rep.Checks = append(rep.Checks, c)
	// The worst individual result becomes the overall one; a single unreadable
	// space is not an install that "mostly works".
	if c.Status == StatusError || (c.Status == StatusWarn && rep.Status == StatusOK) {
		rep.Status = c.Status
	}
}

func (r *Runner) checkDataDir() Check {
	fi, err := os.Stat(r.dataDir)
	if err != nil {
		return Check{
			Name: "Data directory", Status: StatusError,
			Detail: fmt.Sprintf("%s cannot be read: %v", r.dataDir, err),
			Fix:    "Check that the volume is mounted and that the path exists.",
		}
	}
	if !fi.IsDir() {
		return Check{
			Name: "Data directory", Status: StatusError,
			Detail: r.dataDir + " is not a directory",
		}
	}
	if err := writable(r.dataDir); err != nil {
		return Check{
			Name: "Data directory", Status: StatusError,
			Detail: fmt.Sprintf("%s is not writable by uid %d: %v", r.dataDir, os.Getuid(), err),
			Fix:    fmt.Sprintf("chown -R %d:%d %s on the host, or set PUID/PGID to the owning uid.", os.Getuid(), os.Getgid(), r.dataDir),
		}
	}
	return Check{
		Name: "Data directory", Status: StatusOK,
		Detail: fmt.Sprintf("%s is readable and writable (mode %s)", r.dataDir, fi.Mode().Perm()),
	}
}

// checkAtomicWrite proves the invariant every write depends on: staging in the
// sidecar and renaming into place. A cross-device rename fails, which is what
// happens when someone mounts a second volume inside a space.
func (r *Runner) checkAtomicWrite() Check {
	dir := filepath.Join(r.dataDir, "spaces")
	if err := os.MkdirAll(dir, 0o750); err != nil {
		return Check{
			Name: "Atomic writes", Status: StatusError,
			Detail: fmt.Sprintf("cannot create %s: %v", dir, err),
		}
	}

	tmp, err := os.CreateTemp(dir, ".selfcheck-*")
	if err != nil {
		return Check{
			Name: "Atomic writes", Status: StatusError,
			Detail: fmt.Sprintf("cannot stage a temporary file in %s: %v", dir, err),
			Fix:    "The server needs write access to the data directory.",
		}
	}
	name := tmp.Name()
	tmp.Close()

	dest := name + ".renamed"
	if err := os.Rename(name, dest); err != nil {
		os.Remove(name)
		return Check{
			Name: "Atomic writes", Status: StatusError,
			Detail: fmt.Sprintf("rename failed in %s: %v", dir, err),
			Fix:    "Every write finishes with rename(2). If a space spans two filesystems, uploads will fail.",
		}
	}
	os.Remove(dest)

	return Check{
		Name: "Atomic writes", Status: StatusOK,
		Detail: "staging and rename both work, so uploads publish atomically",
	}
}

func (r *Runner) checkFreeSpace() Check {
	free, total, err := disk.Free(r.dataDir)
	if err != nil {
		return Check{
			Name: "Free space", Status: StatusWarn,
			Detail: fmt.Sprintf("could not measure free space: %v", err),
		}
	}
	if total == 0 {
		return Check{Name: "Free space", Status: StatusWarn, Detail: "could not measure free space"}
	}
	pct := float64(free) / float64(total) * 100

	c := Check{
		Name:   "Free space",
		Detail: fmt.Sprintf("%s free of %s (%.0f%%)", humanBytes(free), humanBytes(total), pct),
	}
	switch disk.LevelOf(free, total) {
	case disk.LevelFull:
		c.Status = StatusError
		c.Fix = "Uploads are refused until there is more room: the rest is kept so that people can sign in and delete files."
	case disk.LevelLow:
		c.Status = StatusWarn
		c.Fix = fmt.Sprintf("Uploads stop at %s free. Thumbnails, versions, and the trash all grow into this.", humanBytes(disk.Reserve(total)))
	default:
		c.Status = StatusOK
	}
	return c
}

// checkSpaces walks every space looking for entries the server cannot read.
//
// This is the check that matters most: a file owned by another uid without
// group read is invisible to a listing and skipped by the scanner, and nothing
// anywhere else says so.
func (r *Runner) checkSpaces(ctx context.Context) []Check {
	spaces, err := r.spaces.ListAll(ctx)
	if err != nil {
		return []Check{{
			Name: "Spaces", Status: StatusError,
			Detail: "could not list spaces: " + err.Error(),
		}}
	}
	if len(spaces) == 0 {
		return []Check{{Name: "Spaces", Status: StatusOK, Detail: "no spaces yet"}}
	}

	var out []Check
	for _, sp := range spaces {
		backend, err := r.spaces.Backend(ctx, sp.ID)
		if err != nil {
			out = append(out, Check{
				Name: "Space: " + sp.Name, Status: StatusError,
				Detail: "cannot open its storage: " + err.Error(),
			})
			continue
		}
		// A remote store has no tree to walk and no uid to compare against;
		// what matters there is whether the bucket answers at all.
		tree, ok := backend.(storage.LocalTree)
		if !ok {
			out = append(out, r.checkRemoteSpace(ctx, sp.Name, backend))
			continue
		}
		out = append(out, r.checkSpaceTree(ctx, sp.Name, tree.Root()))
	}
	return out
}

// checkRemoteSpace verifies a non-filesystem backend end to end: list, write,
// read back, delete. Credentials that are merely wrong produce a space that
// looks empty rather than an error, which is the same silent failure the
// ownership check exists to catch on local disk.
func (r *Runner) checkRemoteSpace(ctx context.Context, name string, backend storage.Backend) Check {
	label := "Space: " + name
	if d, ok := backend.(interface{ Describe() string }); ok {
		label += " (" + d.Describe() + ")"
	}

	if _, err := backend.List(ctx, ""); err != nil {
		return Check{
			Name: label, Status: StatusError,
			Detail: "cannot list the bucket: " + err.Error(),
			Fix: "Check the endpoint, the bucket name, and that the access key may " +
				"list and read it. Until this works the space will look empty.",
		}
	}

	probe := ".fileyard-selfcheck"
	w, err := backend.Create(ctx, probe)
	if err == nil {
		_, werr := w.Write([]byte("ok"))
		cerr := w.Close()
		err = errors.Join(werr, cerr)
	}
	if err != nil {
		return Check{
			Name: label, Status: StatusError,
			Detail: "reads work but writing failed: " + err.Error(),
			Fix:    "The access key needs s3:PutObject on this bucket. Uploads will fail until it does.",
		}
	}
	defer func() { _ = backend.Remove(ctx, probe) }()

	rc, err := backend.Open(ctx, probe, 0, -1)
	if err != nil {
		return Check{
			Name: label, Status: StatusError,
			Detail: "wrote an object but could not read it back: " + err.Error(),
			Fix:    "The access key needs s3:GetObject on this bucket.",
		}
	}
	got, _ := io.ReadAll(rc)
	rc.Close()
	if string(got) != "ok" {
		return Check{
			Name: label, Status: StatusError,
			Detail: fmt.Sprintf("read back %q after writing %q", got, "ok"),
		}
	}

	return Check{
		Name: label, Status: StatusOK,
		Detail: "the bucket is reachable and the key can list, write, read, and delete",
	}
}

func (r *Runner) checkSpaceTree(ctx context.Context, name, root string) Check {
	var (
		problems  []string
		files     int
		dirs      int
		truncated bool
	)
	record := func(p, problem string) {
		rel, err := filepath.Rel(root, p)
		if err != nil {
			rel = p
		}
		if len(problems) < maxUnreadableListed {
			problems = append(problems, rel+": "+problem)
		} else {
			truncated = true
		}
	}

	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if err != nil {
			record(p, "cannot read: "+err.Error())
			if d != nil && d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if d.IsDir() && d.Name() == vfs.SnapshotDir && p != root {
			// Snapshots are read-only by design; probing them for writes
			// would report every folder of every snapshot as a problem.
			return filepath.SkipDir
		}
		if d.IsDir() {
			// Creating a file is the only dependable writability test: mode bits
			// do not account for ACLs, read-only mounts, or a filesystem that ran
			// out of space. Test every directory because writes publish into the
			// destination's parent; a writable space root says nothing about a
			// read-only folder three levels below it.
			if werr := writable(p); werr != nil {
				record(p, "cannot write: "+werr.Error())
			}
			if !insideSidecar(root, p) {
				dirs++
			}
			return nil
		}
		if !insideSidecar(root, p) {
			files++
		}

		// A directory that walks fine can still hold files this uid cannot
		// open, which is exactly the silent case.
		f, oerr := os.Open(p)
		if oerr != nil {
			record(p, "cannot read: "+oerr.Error())
		} else {
			f.Close()
		}
		return nil
	})
	if err != nil && ctx.Err() != nil {
		return Check{
			Name: "Space: " + name, Status: StatusWarn,
			Detail: "the check was cancelled before it finished",
		}
	}

	if len(problems) > 0 {
		detail := fmt.Sprintf("%d files, %d folders; access problems: %v", files, dirs, problems)
		if truncated {
			detail += " and more"
		}
		return Check{
			Name: "Space: " + name, Status: StatusError, Detail: detail,
			Fix: fmt.Sprintf("Those entries are not readable and writable by uid %d. Fix ownership on the host, "+
				"or run FileYard as the uid that owns them (PUID/PGID). Unreadable entries are invisible "+
				"to scans; unwritable directories reject uploads, moves, and deletes.", os.Getuid()),
		}
	}

	return Check{
		Name: "Space: " + name, Status: StatusOK,
		Detail: fmt.Sprintf("%d files and %d folders, all readable and writable", files, dirs),
	}
}

// insideSidecar distinguishes internal bookkeeping from user-visible content
// for the counts in the report. Internal directories are still read and write
// tested: uploads, trash, thumbnails, and versions all depend on them.
func insideSidecar(root, p string) bool {
	rel, err := filepath.Rel(root, p)
	if err != nil || rel == "." {
		return false
	}
	first := rel
	if i := strings.IndexRune(rel, filepath.Separator); i >= 0 {
		first = rel[:i]
	}
	return first == vfs.SidecarDir
}

// writable confirms the process can actually create a file, rather than
// inferring it from the mode bits -- which say nothing about ACLs, a read-only
// mount, or a full disk.
func writable(dir string) error {
	f, err := os.CreateTemp(dir, ".fileyard-write-test-*")
	if err != nil {
		return err
	}
	name := f.Name()
	f.Close()
	return os.Remove(name)
}

func currentUsername() string {
	if u, err := user.Current(); err == nil {
		if u.Username != "" {
			return u.Username
		}
		return u.Uid
	}
	return strconv.Itoa(os.Getuid())
}

func humanBytes(n int64) string {
	const unit = 1024
	if n < unit {
		return fmt.Sprintf("%d B", n)
	}
	div, exp := int64(unit), 0
	for m := n / unit; m >= unit; m /= unit {
		div *= unit
		exp++
	}
	return fmt.Sprintf("%.1f %cB", float64(n)/float64(div), "KMGTPE"[exp])
}
