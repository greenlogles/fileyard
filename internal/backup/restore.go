package backup

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/greenlogles/fileyard/internal/auth"
	"github.com/greenlogles/fileyard/internal/selfcheck"
	"github.com/greenlogles/fileyard/internal/space"
	"github.com/greenlogles/fileyard/internal/storage"
	"github.com/greenlogles/fileyard/internal/vfs"
)

const (
	runRestore = "restore"
	// maxRestorePaths bounds what is put on restic's command line.
	maxRestorePaths = 500
	restorePrefix   = "restore-"
	restoreMinFree  = 1 << 30
)

var (
	ErrNoSnapshot  = errors.New("no such snapshot of this space")
	ErrRestoreBusy = errors.New("another restore is running; try again when it has finished")
	ErrUnreachable = errors.New("the backup could not be reached")
	ErrNoRoom      = errors.New("there is not enough free disk space for this restore")
)

// RestoreHooks connects a restore to the rest of the server.
type RestoreHooks struct {
	// Quota refuses a restore that the space's owner has no room for.
	Quota func(ctx context.Context, ownerID string, bytes int64) error
	// Scan makes restored files appear without waiting for the next rescan.
	Scan func(ctx context.Context, spaceID string) error
	// Done tells the person who asked how it went.
	Done func(ctx context.Context, userID string, sp space.Space, detail string)
}

func (s *Service) WithRestore(h RestoreHooks) *Service { s.hooks = h; return s }

// RestoreActivity is a restore in progress.
type RestoreActivity struct {
	SpaceID   string  `json:"spaceId"`
	SpaceName string  `json:"spaceName"`
	Percent   float64 `json:"percent"`

	profileID string
}

type restoreState struct {
	act    *RestoreActivity
	cancel context.CancelFunc
	done   chan struct{}
}

// SpaceSnapshot is one restorable state of a space. The profile's name is
// shown to managers; its destination is not.
type SpaceSnapshot struct {
	ID        string    `json:"id"`
	ProfileID string    `json:"profileId"`
	Profile   string    `json:"profile"`
	Time      time.Time `json:"time"`
	Partial   bool      `json:"partial,omitempty"`
	Files     int64     `json:"files"`
	Bytes     int64     `json:"bytes"`
}

// SpaceSnapshots lists what can be restored into a space, newest first, and
// the names of backups that did not answer. Every profile is asked, not only
// those the space is in now: leaving a profile keeps its snapshots.
func (s *Service) SpaceSnapshots(ctx context.Context, spaceID string) ([]SpaceSnapshot, []string, error) {
	profiles, err := s.Profiles(ctx)
	if err != nil {
		return nil, nil, err
	}
	out, unreachable := []SpaceSnapshot{}, []string{}
	for _, p := range profiles {
		if !p.Confirmed {
			continue
		}
		snaps, err := s.Snapshots(ctx, p.ID)
		if err != nil {
			s.log.Warn("could not list snapshots", "profile", p.Name, "error", err)
			unreachable = append(unreachable, p.Name)
			continue
		}
		for _, sn := range snaps {
			if sn.SpaceID == spaceID {
				out = append(out, SpaceSnapshot{ID: sn.ID, ProfileID: p.ID, Profile: p.Name,
					Time: sn.Time, Partial: sn.Partial, Files: sn.Files, Bytes: sn.Bytes})
			}
		}
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].Time.After(out[j].Time) })
	return out, unreachable, nil
}

// snapshot resolves an ID from a client by finding it in the repository's own
// list. spaceID, when given, must be the space it was taken of: it is what
// keeps a manager of one space out of the backups of another.
func (s *Service) snapshot(ctx context.Context, profileID, spaceID, id string) (*Profile, repo, *Snapshot, error) {
	p, err := s.Profile(ctx, profileID)
	if err != nil {
		return nil, repo{}, nil, err
	}
	rp, err := s.openRepo(p)
	if err != nil {
		return nil, repo{}, nil, err
	}
	rp.interactive = true

	key := profileID + "/" + id
	s.mu.Lock()
	sn, ok := s.known[key]
	s.mu.Unlock()
	if !ok {
		snaps, err := s.Snapshots(ctx, profileID)
		if errors.Is(err, ErrUnconfirmed) {
			return nil, repo{}, nil, ErrNoSnapshot
		}
		if err != nil {
			s.log.Warn("could not list snapshots", "profile", p.Name, "error", err)
			return nil, repo{}, nil, ErrUnreachable
		}
		// An ID is the hash of the snapshot, so what it names never changes.
		s.mu.Lock()
		if len(s.known) > 10_000 {
			clear(s.known)
		}
		for _, x := range snaps {
			s.known[profileID+"/"+x.ID] = x
		}
		sn, ok = s.known[key]
		s.mu.Unlock()
	}
	if !ok || sn.Server || (spaceID != "" && sn.SpaceID != spaceID) {
		return nil, repo{}, nil, ErrNoSnapshot
	}
	return p, rp, &sn, nil
}

// Entry is one file or folder in a snapshot.
type Entry struct {
	Name    string    `json:"name"`
	Path    string    `json:"path"`
	IsDir   bool      `json:"isDir"`
	Size    int64     `json:"size"`
	ModTime time.Time `json:"modTime"`
}

// Browse lists one folder of a space's snapshot.
func (s *Service) Browse(ctx context.Context, spaceID, profileID, id, dir string) ([]Entry, error) {
	dir, err := vfs.CleanPath(dir)
	if err != nil {
		return nil, err
	}
	p, rp, sn, err := s.snapshot(ctx, profileID, spaceID, id)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	out := []Entry{}
	err = s.bin.run(ctx, rp, "", func(line []byte) {
		var m struct {
			Name  string    `json:"name"`
			Type  string    `json:"type"`
			Path  string    `json:"path"`
			Size  int64     `json:"size"`
			MTime time.Time `json:"mtime"`
		}
		if json.Unmarshal(line, &m) != nil || (m.Type != "file" && m.Type != "dir") {
			return
		}
		rel := strings.TrimPrefix(m.Path, "/")
		// The folder itself is part of the listing.
		if rel == "" || rel == dir || (path.Dir(rel) != dir && !(dir == "" && path.Dir(rel) == ".")) {
			return
		}
		out = append(out, Entry{Name: m.Name, Path: rel, IsDir: m.Type == "dir", Size: m.Size, ModTime: m.MTime})
	}, "ls", "--no-lock", sn.ID, "/"+dir)
	if err != nil {
		s.log.Warn("could not browse a snapshot", "profile", p.Name, "error", err)
		return nil, ErrUnreachable
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].IsDir != out[j].IsDir {
			return out[i].IsDir
		}
		return strings.ToLower(out[i].Name) < strings.ToLower(out[j].Name)
	})
	return out, nil
}

// StartRestore copies a snapshot, or the given paths of it, into a new folder
// of its own space. Nothing that exists is touched.
func (s *Service) StartRestore(ctx context.Context, userID, spaceID, profileID, id string, paths []string) error {
	if len(paths) > maxRestorePaths {
		return invalid("choose at most %d items, or a folder that contains them", maxRestorePaths)
	}
	clean := make([]string, 0, len(paths))
	for _, p := range paths {
		c, err := vfs.CleanPath(p)
		if err != nil {
			return err
		}
		if c == "" {
			clean = nil
			break
		}
		clean = append(clean, c)
	}
	sp, err := s.spaces.Get(ctx, spaceID)
	if err != nil {
		return err
	}
	if sp.ReadOnly != "" {
		return space.ErrReadOnly
	}
	p, rp, sn, err := s.snapshot(ctx, profileID, spaceID, id)
	if err != nil {
		return err
	}
	return s.startRestore(ctx, restoreJob{userID: userID, sp: *sp, profile: p, repo: rp, snap: *sn, paths: clean})
}

// StartRestoreAsSpace brings a whole snapshot back as a new space with the
// given owner. It is how a deleted space returns.
func (s *Service) StartRestoreAsSpace(ctx context.Context, userID, profileID, id, name, ownerID string) (*space.Space, error) {
	p, rp, sn, err := s.snapshot(ctx, profileID, "", id)
	if err != nil {
		return nil, err
	}
	s.mu.Lock()
	busy := s.restore.act != nil
	s.mu.Unlock()
	if busy {
		return nil, ErrRestoreBusy
	}
	sp, err := s.spaces.Create(ctx, name, ownerID, false)
	if err != nil {
		return nil, err
	}
	if err := s.startRestore(ctx, restoreJob{userID: userID, sp: *sp, profile: p, repo: rp, snap: *sn, asSpace: true}); err != nil {
		s.dropSpace(ctx, *sp)
		return nil, err
	}
	return sp, nil
}

// dropSpace undoes the creation of a space whose restore failed.
func (s *Service) dropSpace(ctx context.Context, sp space.Space) {
	if err := s.spaces.Delete(ctx, sp.ID); err != nil {
		s.log.Error("could not remove the space of a failed restore", "space", sp.Name, "error", err)
	}
}

type restoreJob struct {
	userID  string
	sp      space.Space
	profile *Profile
	repo    repo
	snap    Snapshot
	paths   []string
	asSpace bool
}

func (j restoreJob) args() []string {
	args := []string{"restore", j.snap.ID}
	for _, p := range j.paths {
		// The leading slash ties the pattern to the top of the snapshot.
		args = append(args, "--include", "/"+globEscape(p))
	}
	return args
}

func (s *Service) startRestore(ctx context.Context, j restoreJob) error {
	b, err := s.spaces.Backend(ctx, j.sp.ID)
	if err != nil {
		return err
	}
	tree, ok := b.(storage.RootedLocalTree)
	if !ok {
		return errUnsupported
	}

	s.mu.Lock()
	if s.restore.act != nil {
		s.mu.Unlock()
		return ErrRestoreBusy
	}
	run, cancel := context.WithCancel(s.base)
	done := make(chan struct{})
	s.restore = restoreState{cancel: cancel, done: done,
		act: &RestoreActivity{SpaceID: j.sp.ID, SpaceName: j.sp.Name, profileID: j.profile.ID}}
	s.mu.Unlock()
	finish := func() {
		cancel()
		s.mu.Lock()
		s.restore = restoreState{}
		s.mu.Unlock()
		close(done)
	}

	// Asked before answering the request, so "does not fit" is an answer and
	// not a failure to be discovered later.
	if err := s.fits(ctx, j, tree.Root()); err != nil {
		finish()
		return err
	}
	r, err := s.startRun(ctx, j.profile.ID, runRestore, j.sp.ID, j.sp.Name)
	if err != nil {
		finish()
		return err
	}
	go func() {
		defer finish()
		s.runRestore(run, j, tree, r)
	}()
	return nil
}

// fits measures a restore without doing it and checks quota and disk.
func (s *Service) fits(ctx context.Context, j restoreJob, root string) error {
	var sum struct {
		Files int64 `json:"total_files"`
		Bytes int64 `json:"total_bytes"`
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Minute)
	defer cancel()
	err := s.bin.run(ctx, j.repo, "", func(l []byte) {
		_ = json.Unmarshal(l, &sum)
	}, append(j.args(), "--dry-run", "--no-lock", "--target", filepath.Join(root, vfs.SidecarDir, "tmp", "unused"))...)
	if err != nil {
		s.log.Warn("could not measure a restore", "profile", j.profile.Name, "error", err)
		return ErrUnreachable
	}
	if sum.Files == 0 {
		return invalid("nothing in the snapshot matches")
	}
	if s.hooks.Quota != nil {
		if err := s.hooks.Quota(ctx, j.sp.OwnerID, sum.Bytes); err != nil {
			return err
		}
	}
	if free, total, err := selfcheck.DiskFree(root); err == nil && total > 0 && free-sum.Bytes < restoreMinFree {
		return ErrNoRoom
	}
	return nil
}

func (s *Service) runRestore(ctx context.Context, j restoreJob, tree storage.RootedLocalTree, r *Run) {
	fin := context.WithoutCancel(ctx)
	folder, err := s.restoreInto(ctx, j, tree, r)
	var told string
	switch {
	case ctx.Err() != nil:
		r.Status, r.Error = StatusSkipped, "stopped before it finished"
		if s.stopping() {
			r.Status, r.Error = StatusFailed, interrupted
		}
	case err != nil:
		r.Status, r.Error = StatusFailed, err.Error()
		s.log.Error("restore failed", "space", j.sp.Name, "error", err)
		told = fmt.Sprintf("Restoring files into %q failed. Nothing was changed.", j.sp.Name)
	default:
		r.Status, r.Detail = StatusOK, folder
		told = fmt.Sprintf("%s restored into %q, in the folder %q.", count(r.Files), j.sp.Name, folder)
		if j.asSpace {
			told = fmt.Sprintf("%s restored as the space %q.", count(r.Files), j.sp.Name)
		}
	}
	if r.Status == StatusOK {
		if s.hooks.Scan != nil {
			// The periodic rescan finds the files anyway.
			if err := s.hooks.Scan(fin, j.sp.ID); err != nil {
				s.log.Warn("could not index restored files at once", "space", j.sp.Name, "error", err)
			}
		}
	} else if j.asSpace {
		s.dropSpace(fin, j.sp)
	}
	s.finishRun(fin, r)
	if told != "" && s.hooks.Done != nil {
		s.hooks.Done(fin, j.userID, j.sp, told)
	}
}

func count(files int64) string {
	if files == 1 {
		return "1 file was"
	}
	return fmt.Sprintf("%d files were", files)
}

// restoreInto writes aside and then renames, so a restore that is cut short
// leaves nothing half-done where someone would find it.
func (s *Service) restoreInto(ctx context.Context, j restoreJob, tree storage.RootedLocalTree, r *Run) (string, error) {
	root, err := tree.OpenRoot()
	if err != nil {
		return "", fmt.Errorf("open space: %w", err)
	}
	defer root.Close()
	stage := vfs.SidecarDir + "/tmp/" + restorePrefix + auth.NewID()
	if err := root.MkdirAll(stage, 0o750); err != nil {
		return "", fmt.Errorf("create restore folder: %w", err)
	}
	defer root.RemoveAll(stage)

	rp := j.repo
	rp.interactive = false
	r.SnapshotID = j.snap.ID
	if err := s.bin.run(ctx, rp, "", func(line []byte) {
		var m struct {
			Type    string  `json:"message_type"`
			Percent float64 `json:"percent_done"`
			Bytes   int64   `json:"bytes_restored"`
		}
		if json.Unmarshal(line, &m) != nil {
			return
		}
		switch m.Type {
		case "status":
			s.mu.Lock()
			if s.restore.act != nil {
				s.restore.act.Percent = m.Percent
			}
			s.mu.Unlock()
		case "summary":
			r.AddedBytes = m.Bytes
		}
	}, append(j.args(), "--retry-lock", "5m", "--target", filepath.Join(tree.Root(), filepath.FromSlash(stage)))...); err != nil {
		return "", err
	}
	// Counted here because restic's own count includes folders.
	if err := fs.WalkDir(root.FS(), stage, func(_ string, e fs.DirEntry, err error) error {
		if err == nil && e.Type().IsRegular() {
			r.Files++
		}
		return err
	}); err != nil {
		return "", fmt.Errorf("count restored files: %w", err)
	}

	if !j.asSpace {
		return s.placeFolder(root, stage, j.snap.Time)
	}
	entries, err := fs.ReadDir(root.FS(), stage)
	if err != nil {
		return "", fmt.Errorf("read restored files: %w", err)
	}
	for _, e := range entries {
		if vfs.IsHidden(e.Name()) {
			continue
		}
		if err := root.Rename(stage+"/"+e.Name(), e.Name()); err != nil {
			return "", fmt.Errorf("move restored files into place: %w", err)
		}
	}
	return "", nil
}

// placeFolder gives the restored tree a name of its own. The date is that of
// the snapshot, which is what tells two restores apart.
func (s *Service) placeFolder(root *os.Root, stage string, at time.Time) (string, error) {
	base := "Restored from " + at.Local().Format("2006-01-02 15.04")
	for i := 1; i < 1000; i++ {
		name := base
		if i > 1 {
			name = fmt.Sprintf("%s (%d)", base, i)
		}
		// Mkdir claims the name, so nothing that appears meanwhile is replaced;
		// renaming a folder onto an empty one is allowed.
		err := root.Mkdir(name, 0o750)
		if errors.Is(err, fs.ErrExist) {
			continue
		}
		if err != nil {
			return "", fmt.Errorf("create %q: %w", name, err)
		}
		err = root.Rename(stage, name)
		if err != nil {
			// Windows does not rename onto a folder, not even an empty one.
			_ = root.Remove(name)
			err = root.Rename(stage, name)
		}
		if err != nil {
			return "", fmt.Errorf("move restored files into place: %w", err)
		}
		return name, nil
	}
	return "", errors.New("too many restored folders already; rename or delete some")
}

// RestoreStatus reports the running restore of a space, or any with "", and
// how the last one of that space went.
func (s *Service) RestoreStatus(ctx context.Context, spaceID string) (*RestoreActivity, *Run, error) {
	s.mu.Lock()
	var act *RestoreActivity
	if a := s.restore.act; a != nil && (spaceID == "" || a.SpaceID == spaceID) {
		c := *a
		act = &c
	}
	s.mu.Unlock()
	if spaceID == "" {
		return act, nil, nil
	}
	var r Run
	var started int64
	var finished sql.NullInt64
	err := s.db.QueryRowContext(ctx, `
		SELECT id, status, started_at, finished_at, files, detail FROM backup_runs
		WHERE kind = ? AND space_id = ? ORDER BY started_at DESC LIMIT 1`, runRestore, spaceID).
		Scan(&r.ID, &r.Status, &started, &finished, &r.Files, &r.Detail)
	if errors.Is(err, sql.ErrNoRows) {
		return act, nil, nil
	}
	if err != nil {
		return nil, nil, fmt.Errorf("read last restore: %w", err)
	}
	r.Kind, r.StartedAt, r.FinishedAt = runRestore, time.UnixMilli(started), timePtr(finished)
	return act, &r, nil
}

// StopRestore interrupts the restore of a space, or any with "".
func (s *Service) StopRestore(spaceID string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if a := s.restore.act; a != nil && (spaceID == "" || a.SpaceID == spaceID) {
		s.restore.cancel()
	}
}

func (s *Service) restoringFrom(profileID string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.restore.act != nil && s.restore.act.profileID == profileID
}

// sweepRestores removes what a crash left of a restore.
func (s *Service) sweepRestores(ctx context.Context) {
	all, err := s.spaces.ListAll(ctx)
	if err != nil {
		s.log.Warn("could not look for interrupted restores", "error", err)
		return
	}
	for _, sp := range all {
		if sp.ReadOnly != "" {
			continue
		}
		b, err := s.spaces.Backend(ctx, sp.ID)
		if err != nil {
			continue
		}
		tree, ok := b.(storage.RootedLocalTree)
		if !ok {
			continue
		}
		root, err := tree.OpenRoot()
		if err != nil {
			continue
		}
		entries, _ := fs.ReadDir(root.FS(), vfs.SidecarDir+"/tmp")
		for _, e := range entries {
			if e.IsDir() && strings.HasPrefix(e.Name(), restorePrefix) {
				if err := root.RemoveAll(vfs.SidecarDir + "/tmp/" + e.Name()); err != nil {
					s.log.Warn("could not remove an interrupted restore", "space", sp.Name, "error", err)
				}
			}
		}
		root.Close()
	}
}
