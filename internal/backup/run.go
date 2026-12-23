package backup

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/greenlogles/fileyard/internal/db"
	"github.com/greenlogles/fileyard/internal/space"
	"github.com/greenlogles/fileyard/internal/storage"
	"github.com/greenlogles/fileyard/internal/vfs"
)

const (
	snapshotHost = "fileyard"
	tagPartial   = "partial"
	tagServer    = "fileyard-server"

	retryAfter   = time.Hour
	purgeEvery   = 20 * time.Hour
	checkEvery   = 7 * 24 * time.Hour
	alertEvery   = 7 * 24 * time.Hour
	keepRunsFor  = 90 * 24 * time.Hour
	shrinkFactor = 2
	shrinkFloor  = 20
)

// lastSlot is the latest scheduled moment at or before now. Slots are counted
// from local midnight, so a daily backup stays at its hour across a clock
// change; a weekly one runs on Sunday.
func (p *Profile) lastSlot(now time.Time) time.Time {
	day := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, now.Location())
	if p.EveryHours == 168 {
		day = day.AddDate(0, 0, -int(day.Weekday()))
		t := time.Date(day.Year(), day.Month(), day.Day(), 0, p.AtMinute, 0, 0, now.Location())
		if t.After(now) {
			t = t.AddDate(0, 0, -7)
		}
		return t
	}
	step := p.EveryHours * 60
	var last time.Time
	for m := p.AtMinute%step - step; m < 24*60; m += step {
		t := time.Date(day.Year(), day.Month(), day.Day(), 0, m, 0, 0, now.Location())
		if t.After(now) {
			break
		}
		last = t
	}
	return last
}

// due reports whether a scheduled run should start. A server that was off at
// the scheduled time catches up when it is back, and a failed run is retried
// hourly, because the usual cause is a destination that was switched off.
func (p *Profile) due(now time.Time) bool {
	if !p.Enabled || !p.Confirmed {
		return false
	}
	if p.LastStartAt == nil {
		return true
	}
	if p.LastStartAt.Before(p.lastSlot(now)) {
		return true
	}
	return p.LastStatus == StatusFailed && now.Sub(*p.LastStartAt) >= retryAfter
}

func (p *Profile) nextRun(now time.Time) time.Time {
	if p.due(now) {
		return now
	}
	if p.LastStatus == StatusFailed {
		return p.LastStartAt.Add(retryAfter)
	}
	// Walk forward in steps shorter than any slot distance.
	last := p.lastSlot(now)
	for t := now.Add(time.Hour); ; t = t.Add(time.Hour) {
		if s := p.lastSlot(t); s.After(last) {
			return s
		}
	}
}

// Run is the scheduler. It returns when ctx ends.
func (s *Service) Run(ctx context.Context) {
	s.mu.Lock()
	s.base = ctx
	s.mu.Unlock()
	if err := s.closeInterrupted(ctx); err != nil {
		s.log.Warn("could not close interrupted backup runs", "error", err)
	}
	s.sweepRestores(ctx)
	// Not at once: a restart should not add an upload to the startup scan.
	wait := 2 * time.Minute
	for {
		select {
		case <-ctx.Done():
			return
		case <-time.After(wait):
		}
		wait = time.Minute
		profiles, err := s.Profiles(ctx)
		if err != nil {
			s.log.Error("could not read backup profiles", "error", err)
			continue
		}
		for _, p := range profiles {
			if !p.due(s.now()) {
				continue
			}
			if done, err := s.start(p.ID, jobScheduled); err == nil {
				<-done
			}
			if ctx.Err() != nil {
				return
			}
		}
		if _, err := s.db.ExecContext(ctx, `DELETE FROM backup_runs WHERE started_at < ?`,
			s.now().Add(-keepRunsFor).UnixMilli()); err != nil && ctx.Err() == nil {
			s.log.Warn("could not prune backup history", "error", err)
		}
	}
}

const interrupted = "interrupted because the server stopped"

// closeInterrupted settles what a crash left as running. The profile counts as
// failed so that it is retried within the hour rather than at its next slot.
func (s *Service) closeInterrupted(ctx context.Context) error {
	return s.db.Tx(ctx, func(tx *db.Tx) error {
		if _, err := tx.ExecContext(ctx, `
			UPDATE backup_profiles SET last_status = ?, last_error = ?
			WHERE id IN (SELECT profile_id FROM backup_runs WHERE status = ? AND kind <> ?)`,
			StatusFailed, interrupted, StatusRunning, runRestore); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, `
			UPDATE backup_runs SET status = ?, finished_at = ?, error = ? WHERE status = ?`,
			StatusFailed, s.now().UnixMilli(), interrupted, StatusRunning)
		return err
	})
}

// Wait blocks until running jobs have stopped, or for at most d.
func (s *Service) Wait(d time.Duration) {
	s.mu.Lock()
	waitFor := []chan struct{}{s.done, s.restore.done}
	s.mu.Unlock()
	timeout := time.After(d)
	for _, done := range waitFor {
		if done == nil {
			continue
		}
		select {
		case <-done:
		case <-timeout:
			return
		}
	}
}

type job int

const (
	jobBackup job = iota
	jobScheduled
	jobCheck
)

// StartBackup and StartCheck run in the background; Activity follows them.
func (s *Service) StartBackup(ctx context.Context, id string) error {
	return s.launch(ctx, id, jobBackup)
}
func (s *Service) StartCheck(ctx context.Context, id string) error {
	return s.launch(ctx, id, jobCheck)
}

func (s *Service) launch(ctx context.Context, id string, j job) error {
	p, err := s.Profile(ctx, id)
	if err != nil {
		return err
	}
	if !p.Confirmed {
		return ErrUnconfirmed
	}
	_, err = s.start(id, j)
	return err
}

func (s *Service) start(id string, j job) (<-chan struct{}, error) {
	if !s.busy.TryLock() {
		return nil, ErrBusy
	}
	done := make(chan struct{})
	s.mu.Lock()
	ctx, cancel := context.WithCancel(s.base)
	s.cancel = cancel
	s.activity = &Activity{ProfileID: id, Step: "starting", StartedAt: s.now(), meter: &Meter{}}
	s.done = done
	s.mu.Unlock()
	go func() {
		defer func() {
			cancel()
			s.mu.Lock()
			s.activity, s.cancel = nil, nil
			s.mu.Unlock()
			s.busy.Unlock()
			close(done)
		}()
		var err error
		if j == jobCheck {
			err = s.checkOnly(ctx, id)
		} else {
			err = s.backup(ctx, id, j == jobScheduled)
		}
		if err != nil && ctx.Err() == nil {
			s.log.Error("backup job failed", "profile", id, "error", err)
		}
	}()
	return done, nil
}

// Stop interrupts the running job. What was uploaded stays and is reused.
func (s *Service) Stop() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.cancel != nil {
		s.cancel()
	}
}

// exclusive runs fn while no job is running, for short reads that would
// otherwise compete with one for the repository.
func (s *Service) exclusive(fn func() error) error {
	if !s.busy.TryLock() {
		return ErrBusy
	}
	defer s.busy.Unlock()
	return fn()
}

// ---------------------------------------------------------------- one run

func (s *Service) backup(ctx context.Context, id string, scheduled bool) error {
	p, err := s.Profile(ctx, id)
	if err != nil {
		return err
	}
	if _, err := s.db.ExecContext(ctx, `UPDATE backup_profiles SET last_start_at = ? WHERE id = ?`,
		s.now().UnixMilli(), id); err != nil {
		return fmt.Errorf("record backup start: %w", err)
	}
	status, detail := s.backupAll(ctx, p)

	// Recorded even when the run was stopped, so a context that is already
	// cancelled must not lose the outcome.
	fin := context.WithoutCancel(ctx)
	stopping := s.stopping()
	switch {
	case stopping && status != StatusOK:
		status, detail = StatusFailed, interrupted
	case ctx.Err() != nil && status != StatusOK:
		status, detail = StatusSkipped, "stopped before it finished"
	}
	if status == StatusOK {
		_, err = s.db.ExecContext(fin, `
			UPDATE backup_profiles SET last_status = ?, last_error = '', last_ok_at = ?, last_alert_at = NULL
			WHERE id = ?`, status, s.now().UnixMilli(), id)
	} else {
		_, err = s.db.ExecContext(fin, `UPDATE backup_profiles SET last_status = ?, last_error = ? WHERE id = ?`,
			status, detail, id)
	}
	if err != nil {
		return fmt.Errorf("record backup result: %w", err)
	}
	s.log.Info("backup finished", "profile", p.Name, "status", status, "detail", detail)

	// Whoever started a run by hand sees how it ended. Alerting for it would
	// also use up the week's alert before the schedule has failed once.
	if scheduled && !stopping && (status == StatusFailed || status == StatusPartial) {
		if p.lastAlertAt == nil || s.now().Sub(*p.lastAlertAt) >= alertEvery {
			if s.alert != nil {
				s.alert(fin, fmt.Sprintf("Backup %q did not complete: %s", p.Name, detail), p.EmailAlerts)
			}
			if _, err := s.db.ExecContext(fin, `UPDATE backup_profiles SET last_alert_at = ? WHERE id = ?`,
				s.now().UnixMilli(), id); err != nil {
				return fmt.Errorf("record backup alert: %w", err)
			}
		}
	}
	return nil
}

// stopping reports whether the server itself is shutting down.
func (s *Service) stopping() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.base.Err() != nil
}

func (s *Service) backupAll(ctx context.Context, p *Profile) (status, detail string) {
	if _, err := s.Version(ctx); err != nil {
		return StatusFailed, err.Error()
	}
	rp, err := s.openRepo(p)
	if err != nil {
		return StatusFailed, err.Error()
	}
	if a := s.Activity(); a != nil {
		rp.sent = func(n int64) { a.meter.Add(s.now(), n) }
	}
	// Removes only locks restic itself considers stale, left by a crash.
	if err := s.bin.run(ctx, rp, "", nil, "unlock"); err != nil {
		return StatusFailed, err.Error()
	}
	// A folder that has gone missing is hidden by this pass, so it is not
	// backed up as an empty space.
	if _, err := s.spaces.Discover(ctx); err != nil {
		return StatusFailed, "could not check the attached folders"
	}
	visible, err := s.spaces.ListAll(ctx)
	if err != nil {
		return StatusFailed, "could not list spaces"
	}
	byID := map[string]space.Space{}
	for _, sp := range visible {
		byID[sp.ID] = sp
	}

	var failed, partial []string
	note := func(name, st string) {
		switch st {
		case StatusFailed:
			failed = append(failed, name)
		case StatusPartial, StatusSkipped:
			partial = append(partial, name)
		}
	}
	var lastErr string
	for _, a := range p.Spaces {
		if ctx.Err() != nil {
			return StatusFailed, "stopped"
		}
		sp, ok := byID[a.SpaceID]
		if !ok {
			s.recordSpace(ctx, p.ID, a, &Run{Status: StatusSkipped, Error: "its folder is missing on the server"})
			note("a space whose folder is missing", StatusSkipped)
			continue
		}
		r := s.backupSpace(ctx, p, rp, sp, a)
		if r.Error != "" {
			lastErr = r.Error
		}
		if r.Status == StatusSkipped && errors.Is(s.supported(ctx, sp.ID), errUnsupported) {
			continue
		}
		note(sp.Name, r.Status)
	}
	if p.IncludeServer && s.server != nil && ctx.Err() == nil {
		r := s.backupServer(ctx, p, rp)
		if r.Error != "" {
			lastErr = r.Error
		}
		note("server settings", r.Status)
	}
	if ctx.Err() != nil {
		return StatusFailed, "stopped"
	}

	var housekeeping string
	// Purging needs the repository to itself; with a restore reading from it,
	// the next run will do.
	if p.Purge && !s.restoringFrom(p.ID) && (p.LastPurgeAt == nil || s.now().Sub(*p.LastPurgeAt) >= purgeEvery) {
		if err := s.purge(ctx, p, rp); err != nil {
			housekeeping = "old snapshots could not be purged: " + err.Error()
		}
	}
	if ctx.Err() == nil && (p.LastCheckAt == nil || s.now().Sub(*p.LastCheckAt) >= checkEvery) {
		if err := s.check(ctx, p, rp); err != nil {
			housekeeping = "the integrity check failed: " + err.Error()
		}
	}
	if err := s.refreshStats(ctx, p.ID, rp); err != nil && ctx.Err() == nil {
		s.log.Warn("could not read backup size", "profile", p.Name, "error", err)
	}

	switch {
	case len(failed) > 0:
		return StatusFailed, summarize(failed, "not backed up", lastErr)
	case len(partial) > 0:
		return StatusPartial, summarize(partial, "incomplete", lastErr)
	case housekeeping != "":
		return StatusPartial, housekeeping
	}
	return StatusOK, ""
}

func summarize(names []string, what, last string) string {
	shown := names
	if len(shown) > 3 {
		shown = shown[:3]
	}
	out := strings.Join(shown, ", ")
	if n := len(names) - len(shown); n > 0 {
		out += fmt.Sprintf(" and %d more", n)
	}
	out += " " + what
	if last != "" {
		out += ": " + last
	}
	return out
}

var errUnsupported = errors.New("backing up a space on object storage is not supported yet")

// supported reports whether restic can read a space: it needs a real folder.
func (s *Service) supported(ctx context.Context, spaceID string) error {
	b, err := s.spaces.Backend(ctx, spaceID)
	if err != nil {
		return err
	}
	if _, ok := b.(storage.LocalTree); !ok {
		return errUnsupported
	}
	return nil
}

// Supported is supported for the admin panel: "" or the reason.
func (s *Service) Supported(ctx context.Context, spaceID string) string {
	if err := s.supported(ctx, spaceID); err != nil {
		if errors.Is(err, errUnsupported) {
			return err.Error()
		}
		return "its storage cannot be opened"
	}
	return ""
}

func (s *Service) backupSpace(ctx context.Context, p *Profile, rp repo, sp space.Space, a Assignment) *Run {
	s.setActivity(func(act *Activity) { act.Step, act.SpaceName, act.Percent = "backing up", sp.Name, 0 })
	fin := context.WithoutCancel(ctx)
	r, err := s.startRun(ctx, p.ID, runBackup, sp.ID, sp.Name)
	if err != nil {
		return &Run{Status: StatusFailed, Error: err.Error()}
	}
	defer func() {
		if ctx.Err() != nil && r.Status == StatusFailed {
			r.Status, r.Error = StatusSkipped, "stopped before it finished"
		}
		s.finishRun(fin, r)
		s.recordSpace(fin, p.ID, a, r)
	}()

	b, err := s.spaces.Backend(ctx, sp.ID)
	if err != nil {
		r.Status, r.Error = StatusFailed, "its storage could not be opened"
		return r
	}
	tree, ok := b.(storage.LocalTree)
	if !ok {
		r.Status, r.Error = StatusSkipped, errUnsupported.Error()
		return r
	}
	root := tree.Root()
	want, err := s.indexed(ctx, sp.ID)
	if err != nil {
		r.Status, r.Error = StatusFailed, err.Error()
		return r
	}
	// An unmounted disk leaves an empty folder. A snapshot of it would look
	// like a successful backup of nothing.
	if empty, err := looksEmpty(root); err != nil {
		r.Status, r.Error = StatusFailed, "its folder could not be read"
		return r
	} else if empty && len(want) > 0 {
		r.Status, r.Error = StatusSkipped, "its folder is empty although files are expected; the disk may not be mounted"
		return r
	} else if empty {
		// A new account's space. restic refuses an empty snapshot, and there
		// is nothing in it that could be lost.
		r.Status = StatusOK
		return r
	}

	started := s.now()
	args := []string{
		"--tag", "space:" + sp.ID, "--tag", "slug:" + sp.Slug,
		"--exclude", globEscape(filepath.Join(root, vfs.SidecarDir)),
		"--exclude", vfs.SnapshotDir,
	}
	s.snapshotDir(ctx, rp, root, args, r)
	if r.SnapshotID == "" || r.Status == StatusFailed {
		return r
	}
	missing, err := s.missing(ctx, rp, root, r.SnapshotID, want, started)
	switch {
	case err != nil:
		r.Status, r.Error = StatusPartial, "the snapshot was made but could not be compared with the space: "+err.Error()
	case missing > 0 && missing > r.Problems:
		r.Problems, r.Status = missing, StatusPartial
		r.Error = fmt.Sprintf("%d files are missing from the snapshot", missing)
	}
	if r.Status == StatusPartial {
		s.markPartial(ctx, rp, r)
	}
	return r
}

// snapshotDir backs up dir and fills in r.
func (s *Service) snapshotDir(ctx context.Context, rp repo, dir string, extra []string, r *Run) {
	args := append([]string{"backup", ".", "--host", snapshotHost, "--retry-lock", "5m"}, extra...)
	err := s.bin.run(ctx, rp, dir, func(line []byte) {
		var m struct {
			Type    string  `json:"message_type"`
			Percent float64 `json:"percent_done"`
			New     int64   `json:"files_new"`
			Changed int64   `json:"files_changed"`
			Added   int64   `json:"data_added_packed"`
			Files   int64   `json:"total_files_processed"`
			ID      string  `json:"snapshot_id"`
		}
		if json.Unmarshal(line, &m) != nil {
			return
		}
		switch m.Type {
		case "status":
			s.setActivity(func(a *Activity) { a.Percent = m.Percent })
		case "summary":
			r.Files, r.Changed, r.AddedBytes, r.SnapshotID = m.Files, m.New+m.Changed, m.Added, m.ID
		}
	}, args...)
	switch {
	case err == nil && r.SnapshotID != "":
		r.Status = StatusOK
	case exitCode(err) == exitIncomplete && r.SnapshotID != "":
		r.Status, r.Problems = StatusPartial, 1
		r.Error = "some files could not be read"
	case err == nil:
		r.Status, r.Error = StatusFailed, "restic did not report a snapshot"
	default:
		r.Status, r.Error = StatusFailed, err.Error()
	}
}

// markPartial tags a snapshot that lacks files, which puts it in a retention
// group of its own. Left among the complete ones it would count towards "keep
// the last 7" and push out the last good copy of the very file it is missing.
func (s *Service) markPartial(ctx context.Context, rp repo, r *Run) {
	var newID string
	err := s.bin.run(ctx, rp, "", func(line []byte) {
		var m struct {
			New string `json:"new_snapshot_id"`
		}
		if json.Unmarshal(line, &m) == nil && m.New != "" {
			newID = m.New
		}
	}, "tag", "--add", tagPartial, r.SnapshotID)
	if err != nil {
		// An append-only destination refuses this, and refuses purging too.
		s.log.Info("could not mark an incomplete snapshot", "snapshot", r.SnapshotID, "error", err)
		return
	}
	if newID != "" {
		r.SnapshotID = newID
	}
}

func looksEmpty(root string) (bool, error) {
	entries, err := os.ReadDir(root)
	if err != nil {
		return false, err
	}
	for _, e := range entries {
		if e.Name() != vfs.SidecarDir && e.Name() != vfs.SnapshotDir {
			return false, nil
		}
	}
	return true, nil
}

// globEscape makes a literal path safe as a restic pattern.
func globEscape(p string) string {
	return strings.NewReplacer(`\`, `\\`, `*`, `\*`, `?`, `\?`, `[`, `\[`).Replace(p)
}

// indexed returns the files FileYard knows in a space, with their sizes.
func (s *Service) indexed(ctx context.Context, spaceID string) (map[string]int64, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT path, size FROM files WHERE space_id = ? AND is_dir = 0`, spaceID)
	if err != nil {
		return nil, fmt.Errorf("read file index: %w", err)
	}
	defer rows.Close()
	out := map[string]int64{}
	for rows.Next() {
		var p string
		var size int64
		if err := rows.Scan(&p, &size); err != nil {
			return nil, fmt.Errorf("read file index: %w", err)
		}
		out[p] = size
	}
	return out, rows.Err()
}

// missing counts indexed files the snapshot does not hold. The index may be
// behind the disk, so a file counts only if it is on disk now, unchanged since
// before the backup began.
func (s *Service) missing(ctx context.Context, rp repo, root, snapshot string, want map[string]int64, started time.Time) (int64, error) {
	s.setActivity(func(a *Activity) { a.Step = "verifying" })
	have := map[string]int64{}
	if err := s.bin.run(ctx, rp, "", func(line []byte) {
		var m struct {
			Path string `json:"path"`
			Type string `json:"type"`
			Size int64  `json:"size"`
		}
		if json.Unmarshal(line, &m) == nil && m.Type == "file" {
			p := path.Clean(strings.TrimPrefix(m.Path, "/"))
			if size, ok := want[p]; ok {
				if size == m.Size {
					delete(want, p)
				} else {
					have[p] = m.Size
				}
			}
		}
	}, "ls", "--no-lock", snapshot); err != nil {
		return 0, err
	}
	r, err := os.OpenRoot(root)
	if err != nil {
		return 0, fmt.Errorf("open space: %w", err)
	}
	defer r.Close()
	var n int64
	for p := range want {
		fi, err := r.Lstat(filepath.FromSlash(p))
		if err != nil || !fi.Mode().IsRegular() || !fi.ModTime().Before(started) {
			continue
		}
		if size, ok := have[p]; ok && size == fi.Size() {
			continue
		}
		n++
	}
	return n, nil
}

func (s *Service) recordSpace(ctx context.Context, profileID string, a Assignment, r *Run) {
	var err error
	if r.Status == StatusOK {
		hold := a.Hold
		// Purging is what turns an accident at the source into a permanent
		// loss, so it waits for an admin when a space suddenly halves.
		if hold == "" && a.LastFiles >= shrinkFloor && r.Files*shrinkFactor < a.LastFiles {
			hold = fmt.Sprintf("the space went from %d files to %d", a.LastFiles, r.Files)
		}
		_, err = s.db.ExecContext(ctx, `
			UPDATE space_backups SET last_status = ?, last_error = '', last_ok_at = ?, last_files = ?, hold = ?
			WHERE space_id = ? AND profile_id = ?`,
			r.Status, s.now().UnixMilli(), r.Files, hold, a.SpaceID, profileID)
	} else {
		_, err = s.db.ExecContext(ctx, `
			UPDATE space_backups SET last_status = ?, last_error = ? WHERE space_id = ? AND profile_id = ?`,
			r.Status, r.Error, a.SpaceID, profileID)
	}
	if err != nil {
		s.log.Error("could not record space backup", "space", a.SpaceID, "error", err)
	}
}

func (s *Service) backupServer(ctx context.Context, p *Profile, rp repo) *Run {
	s.setActivity(func(a *Activity) { a.Step, a.SpaceName, a.Percent = "saving server settings", "", 0 })
	fin := context.WithoutCancel(ctx)
	r, err := s.startRun(ctx, p.ID, runBackup, "", "Server settings")
	if err != nil {
		return &Run{Status: StatusFailed, Error: err.Error()}
	}
	defer func() { s.finishRun(fin, r) }()

	// Holds password hashes and the secret key in clear, so it exists only
	// while restic reads it.
	defer os.RemoveAll(s.stage)
	if err = os.RemoveAll(s.stage); err == nil {
		err = os.MkdirAll(s.stage, 0o700)
	}
	if err == nil {
		err = s.server(ctx, s.stage)
	}
	if err != nil {
		r.Status, r.Error = StatusFailed, "the database copy could not be made"
		s.log.Error("could not stage server backup", "error", err)
		return r
	}
	s.snapshotDir(ctx, rp, s.stage, []string{"--tag", tagServer}, r)
	return r
}

// ---------------------------------------------------------------- purge

func (p *Profile) keepArgs() []string {
	var args []string
	for _, k := range []struct {
		flag string
		n    int
	}{{"--keep-daily", p.KeepDaily}, {"--keep-weekly", p.KeepWeekly}, {"--keep-monthly", p.KeepMonthly}} {
		if k.n > 0 {
			args = append(args, k.flag, strconv.Itoa(k.n))
		}
	}
	return args
}

// PurgePreview is what purging would do to one space.
type PurgePreview struct {
	SpaceID string `json:"spaceId"`
	Keep    int    `json:"keep"`
	Remove  int    `json:"remove"`
	Paused  string `json:"paused,omitempty"`
}

// pauseReason says why a space's old snapshots must stay, or "".
func pauseReason(a Assignment) string {
	if a.Hold != "" {
		return a.Hold
	}
	if a.LastStatus != StatusOK {
		return "its last backup was not complete"
	}
	return ""
}

type forgetGroup struct {
	Keep   []json.RawMessage `json:"keep"`
	Remove []json.RawMessage `json:"remove"`
}

func (s *Service) forget(ctx context.Context, p *Profile, rp repo, tag string, dryRun bool) (keep, remove int, err error) {
	args := append([]string{"forget", "--tag", tag, "--group-by", "tags", "--retry-lock", "5m"}, p.keepArgs()...)
	if dryRun {
		args = append(args, "--dry-run", "--no-lock")
	}
	var groups []forgetGroup
	if err := s.bin.output(ctx, rp, &groups, args...); err != nil {
		return 0, 0, err
	}
	for _, g := range groups {
		keep += len(g.Keep)
		remove += len(g.Remove)
	}
	return keep, remove, nil
}

func (s *Service) PreviewPurge(ctx context.Context, id string, set Settings) ([]PurgePreview, error) {
	if err := set.validate(); err != nil {
		return nil, err
	}
	p, err := s.Profile(ctx, id)
	if err != nil {
		return nil, err
	}
	if !p.Confirmed {
		return nil, ErrUnconfirmed
	}
	p.Settings = set
	rp, err := s.openRepo(p)
	if err != nil {
		return nil, err
	}
	out := []PurgePreview{}
	err = s.exclusive(func() error {
		for _, a := range p.Spaces {
			keep, remove, err := s.forget(ctx, p, rp, "space:"+a.SpaceID, true)
			if err != nil {
				return err
			}
			out = append(out, PurgePreview{SpaceID: a.SpaceID, Keep: keep, Remove: remove, Paused: pauseReason(a)})
		}
		return nil
	})
	return out, err
}

// purge applies the retention rules. Only spaces still in the profile are
// touched: the snapshots of a deleted or removed space may be the last copy.
func (s *Service) purge(ctx context.Context, stale *Profile, rp repo) (err error) {
	s.setActivity(func(a *Activity) { a.Step, a.SpaceName, a.Percent = "purging old snapshots", "", 0 })
	// Read again: this run has just decided which spaces are on hold.
	p, err := s.Profile(ctx, stale.ID)
	if err != nil {
		return err
	}
	fin := context.WithoutCancel(ctx)
	r, err := s.startRun(ctx, p.ID, runPurge, "", "")
	if err != nil {
		return err
	}
	defer func() {
		r.Status = StatusOK
		if err != nil {
			r.Status, r.Error = StatusFailed, err.Error()
		}
		s.finishRun(fin, r)
	}()

	tags := []string{}
	for _, a := range p.Spaces {
		if pauseReason(a) == "" {
			tags = append(tags, "space:"+a.SpaceID)
		}
	}
	if p.IncludeServer {
		tags = append(tags, tagServer)
	}
	for _, tag := range tags {
		_, removed, err := s.forget(ctx, p, rp, tag, false)
		if err != nil {
			return err
		}
		r.Changed += int64(removed)
	}
	// Always pruned, not only when something was removed: an earlier prune may
	// have been interrupted after the snapshots were already gone.
	if err := s.bin.run(ctx, rp, "", nil, "prune", "--retry-lock", "5m"); err != nil {
		return err
	}
	_, err = s.db.ExecContext(fin, `UPDATE backup_profiles SET last_purge_at = ? WHERE id = ?`, s.now().UnixMilli(), p.ID)
	if err != nil {
		return fmt.Errorf("record purge: %w", err)
	}
	return nil
}

// ---------------------------------------------------------------- check

func (s *Service) checkOnly(ctx context.Context, id string) error {
	p, err := s.Profile(ctx, id)
	if err != nil {
		return err
	}
	rp, err := s.openRepo(p)
	if err != nil {
		return err
	}
	if err := s.check(ctx, p, rp); err != nil {
		return err
	}
	return s.refreshStats(ctx, id, rp)
}

// check verifies the repository's structure and reads back a random share of
// the stored data.
func (s *Service) check(ctx context.Context, p *Profile, rp repo) error {
	s.setActivity(func(a *Activity) { a.Step, a.SpaceName, a.Percent = "checking stored data", "", 0 })
	fin := context.WithoutCancel(ctx)
	r, err := s.startRun(ctx, p.ID, runCheck, "", "")
	if err != nil {
		return err
	}
	args := []string{"check", "--retry-lock", "5m"}
	if p.CheckPercent > 0 {
		args = append(args, "--read-data-subset", strconv.Itoa(p.CheckPercent)+"%")
	}
	err = s.bin.run(ctx, rp, "", func(line []byte) {
		var m struct {
			Errors int64 `json:"num_errors"`
		}
		if json.Unmarshal(line, &m) == nil {
			r.Problems += m.Errors
		}
	}, args...)
	switch {
	case ctx.Err() != nil:
		r.Status, r.Error = StatusSkipped, "stopped before it finished"
	case err != nil:
		r.Status, r.Error = StatusFailed, err.Error()
	default:
		r.Status = StatusOK
	}
	s.finishRun(fin, r)
	if err != nil {
		return err
	}
	if _, err := s.db.ExecContext(fin, `UPDATE backup_profiles SET last_check_at = ? WHERE id = ?`, s.now().UnixMilli(), p.ID); err != nil {
		return fmt.Errorf("record check: %w", err)
	}
	return nil
}

func (s *Service) refreshStats(ctx context.Context, id string, rp repo) error {
	var st struct {
		Size      int64 `json:"total_size"`
		Raw       int64 `json:"total_uncompressed_size"`
		Snapshots int64 `json:"snapshots_count"`
	}
	if err := s.bin.output(ctx, rp, &st, "stats", "--mode", "raw-data", "--no-lock"); err != nil {
		return err
	}
	_, err := s.db.ExecContext(ctx, `UPDATE backup_profiles SET remote_bytes = ?, raw_bytes = ?, snapshots = ? WHERE id = ?`,
		st.Size, st.Raw, st.Snapshots, id)
	if err != nil {
		return fmt.Errorf("record backup size: %w", err)
	}
	return nil
}

// Snapshot is one entry at the destination.
type Snapshot struct {
	ID      string    `json:"id"`
	Time    time.Time `json:"time"`
	SpaceID string    `json:"spaceId,omitempty"`
	Slug    string    `json:"slug,omitempty"`
	Server  bool      `json:"server,omitempty"`
	Partial bool      `json:"partial,omitempty"`
	Files   int64     `json:"files"`
	Bytes   int64     `json:"bytes"`
}

func (s *Service) Snapshots(ctx context.Context, id string) ([]Snapshot, error) {
	p, err := s.Profile(ctx, id)
	if err != nil {
		return nil, err
	}
	if !p.Confirmed {
		return nil, ErrUnconfirmed
	}
	rp, err := s.openRepo(p)
	if err != nil {
		return nil, err
	}
	var raw []struct {
		ID      string    `json:"id"`
		Time    time.Time `json:"time"`
		Tags    []string  `json:"tags"`
		Summary struct {
			Files int64 `json:"total_files_processed"`
			Bytes int64 `json:"total_bytes_processed"`
		} `json:"summary"`
	}
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	rp.interactive = true
	if err := s.bin.output(ctx, rp, &raw, "snapshots", "--no-lock"); err != nil {
		return nil, err
	}
	out := make([]Snapshot, 0, len(raw))
	for i := len(raw) - 1; i >= 0; i-- {
		sn := Snapshot{ID: raw[i].ID, Time: raw[i].Time, Files: raw[i].Summary.Files, Bytes: raw[i].Summary.Bytes}
		for _, t := range raw[i].Tags {
			switch {
			case t == tagServer:
				sn.Server = true
			case t == tagPartial:
				sn.Partial = true
			case strings.HasPrefix(t, "space:"):
				sn.SpaceID = strings.TrimPrefix(t, "space:")
			case strings.HasPrefix(t, "slug:"):
				sn.Slug = strings.TrimPrefix(t, "slug:")
			}
		}
		out = append(out, sn)
	}
	return out, nil
}
