// Package backup sends spaces to a restic repository on a schedule.
//
// FileYard does not have a backup format and must not grow one: the bytes are
// written by the restic binary, so a backup is readable with stock restic when
// nothing of this server is left. What this package adds is what a cron job
// cannot know -- which spaces go where, whether a snapshot really holds every
// file in the index, and when it would be a mistake to purge.
package backup

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/greenlogles/fileyard/internal/auth"
	"github.com/greenlogles/fileyard/internal/db"
	"github.com/greenlogles/fileyard/internal/secret"
	"github.com/greenlogles/fileyard/internal/space"
)

var (
	ErrNotFound    = errors.New("no such backup profile")
	ErrBusy        = errors.New("a backup is already running")
	ErrUnconfirmed = errors.New("confirm that the backup key is saved first")
	ErrKeyMismatch = errors.New("that does not match the end of the backup key")
)

// Statuses of a run. Partial is not a kind of success: a snapshot exists, but
// files are missing from it.
const (
	StatusRunning = "running"
	StatusOK      = "ok"
	StatusPartial = "partial"
	StatusFailed  = "failed"
	StatusSkipped = "skipped"
)

const (
	runBackup = "backup"
	runPurge  = "purge"
	runCheck  = "check"
)

// Settings are the parts of a profile an admin can change at any time.
type Settings struct {
	Name          string `json:"name"`
	Enabled       bool   `json:"enabled"`
	IncludeNew    bool   `json:"includeNew"`
	IncludeServer bool   `json:"includeServer"`
	EveryHours    int    `json:"everyHours"`
	AtMinute      int    `json:"atMinute"`
	Purge         bool   `json:"purge"`
	KeepDaily     int    `json:"keepDaily"`
	KeepWeekly    int    `json:"keepWeekly"`
	KeepMonthly   int    `json:"keepMonthly"`
	CheckPercent  int    `json:"checkPercent"`
	LimitKiB      int    `json:"limitKiB"`
	// EmailAlerts adds an email to the in-app notice of a failed scheduled run.
	EmailAlerts bool `json:"emailAlerts"`
}

func (s *Settings) validate() error {
	s.Name = strings.TrimSpace(s.Name)
	if s.Name == "" || len(s.Name) > 100 {
		return invalid("enter a name of up to 100 characters")
	}
	switch s.EveryHours {
	case 6, 12, 24, 168:
	default:
		return invalid("the schedule must be every 6 or 12 hours, daily or weekly")
	}
	if s.AtMinute < 0 || s.AtMinute >= 24*60 {
		return invalid("the time of day is out of range")
	}
	for _, n := range []int{s.KeepDaily, s.KeepWeekly, s.KeepMonthly} {
		if n < 0 || n > 1000 {
			return invalid("the number of snapshots to keep must be between 0 and 1000")
		}
	}
	if s.Purge && s.KeepDaily+s.KeepWeekly+s.KeepMonthly == 0 {
		return invalid("keep at least one snapshot")
	}
	if s.CheckPercent < 0 || s.CheckPercent > 100 {
		return invalid("the share of data to check must be between 0 and 100 percent")
	}
	if s.LimitKiB < 0 {
		return invalid("the upload limit cannot be negative")
	}
	return nil
}

type Profile struct {
	ID string `json:"id"`
	Settings
	// Destination never carries the secret.
	Destination Destination `json:"destination"`
	Confirmed   bool        `json:"confirmed"`
	CreatedAt   time.Time   `json:"createdAt"`
	LastStartAt *time.Time  `json:"lastStartAt,omitempty"`
	LastOKAt    *time.Time  `json:"lastOkAt,omitempty"`
	LastStatus  string      `json:"lastStatus"`
	LastError   string      `json:"lastError,omitempty"`
	LastPurgeAt *time.Time  `json:"lastPurgeAt,omitempty"`
	LastCheckAt *time.Time  `json:"lastCheckAt,omitempty"`
	NextRunAt   *time.Time  `json:"nextRunAt,omitempty"`
	RemoteBytes int64       `json:"remoteBytes"`
	RawBytes    int64       `json:"rawBytes"`
	Snapshots   int64       `json:"snapshots"`

	Spaces []Assignment `json:"spaces"`

	secretEnc, keyEnc string
	lastAlertAt       *time.Time
}

// Assignment is one space in one profile.
type Assignment struct {
	SpaceID    string     `json:"spaceId"`
	ProfileID  string     `json:"-"`
	LastOKAt   *time.Time `json:"lastOkAt,omitempty"`
	LastStatus string     `json:"lastStatus"`
	LastError  string     `json:"lastError,omitempty"`
	LastFiles  int64      `json:"lastFiles"`
	Hold       string     `json:"hold,omitempty"`
}

// Run is one line of history.
type Run struct {
	ID         string     `json:"id"`
	Kind       string     `json:"kind"`
	SpaceID    string     `json:"spaceId,omitempty"`
	SpaceName  string     `json:"spaceName,omitempty"`
	Status     string     `json:"status"`
	StartedAt  time.Time  `json:"startedAt"`
	FinishedAt *time.Time `json:"finishedAt,omitempty"`
	Files      int64      `json:"files"`
	Changed    int64      `json:"changed"`
	AddedBytes int64      `json:"addedBytes"`
	Problems   int64      `json:"problems"`
	SnapshotID string     `json:"snapshotId,omitempty"`
	Error      string     `json:"error,omitempty"`
	// Detail is the folder a restore created.
	Detail string `json:"detail,omitempty"`
}

// Activity is what is happening right now.
type Activity struct {
	ProfileID string    `json:"profileId"`
	Step      string    `json:"step"`
	SpaceName string    `json:"spaceName,omitempty"`
	Percent   float64   `json:"percent"`
	StartedAt time.Time `json:"startedAt"`
	// What has reached the destination in this run, and bytes per second now.
	// Both stay zero where the system cannot measure it.
	SentBytes int64 `json:"sentBytes"`
	Speed     int64 `json:"speed"`

	meter *Meter
}

// ServerSnapshot writes what a rebuilt server needs beyond the files into dir.
type ServerSnapshot func(ctx context.Context, dir string) error

type Config struct {
	// Restic is the binary, by name or path.
	Restic string
	// CacheDir holds restic's cache and the staged server snapshot.
	CacheDir string
}

type Service struct {
	db     *db.DB
	spaces *space.Service
	box    *secret.Box
	log    *slog.Logger
	bin    *restic
	stage  string

	server ServerSnapshot
	alert  func(ctx context.Context, detail string, email bool)
	now    func() time.Time

	// busy is held for the whole of any restic job. One at a time: two would
	// compete for the same disk and uplink, and purging needs the repository
	// to itself.
	busy sync.Mutex

	mu       sync.Mutex
	activity *Activity
	cancel   context.CancelFunc
	// done is closed when the current job has stopped.
	done chan struct{}
	base context.Context

	// A restore runs beside a backup: someone who lost files should not have
	// to wait for a first upload that takes days.
	restore restoreState
	hooks   RestoreHooks
	// known caches snapshots by profile and ID.
	known map[string]Snapshot
}

func New(database *db.DB, spaces *space.Service, box *secret.Box, cfg Config, log *slog.Logger) *Service {
	s := &Service{
		db: database, spaces: spaces, box: box, log: log,
		bin:   &restic{bin: cfg.Restic, cacheDir: filepath.Join(cfg.CacheDir, "restic")},
		stage: filepath.Join(cfg.CacheDir, "backup-server"),
		now:   time.Now,
		base:  context.Background(),
		known: map[string]Snapshot{},
	}
	spaces.OnCreate(s.assignNew)
	return s
}

// WithServerSnapshot sets how the database and secret key are staged.
func (s *Service) WithServerSnapshot(fn ServerSnapshot) *Service { s.server = fn; return s }

// WithAlert sets who hears about a failing scheduled backup, and whether by
// email too.
func (s *Service) WithAlert(fn func(ctx context.Context, detail string, email bool)) *Service {
	s.alert = fn
	return s
}

// Version reports the restic version, or why backups cannot run.
func (s *Service) Version(ctx context.Context) (string, error) { return s.bin.version(ctx) }

func (s *Service) Activity() *Activity {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.activity == nil {
		return nil
	}
	a := *s.activity
	a.SentBytes, a.Speed = a.meter.Read(s.now())
	return &a
}

func (s *Service) setActivity(fn func(a *Activity)) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.activity != nil {
		fn(s.activity)
	}
}

// ---------------------------------------------------------------- profiles

const selectProfile = `
	SELECT id, name, kind, endpoint, region, bucket, prefix, path_style, username,
	       secret_enc, key_enc, confirmed, enabled, include_new, include_server,
	       every_hours, at_minute, purge, keep_daily, keep_weekly, keep_monthly,
	       check_percent, limit_kib, email_alerts, created_at, last_start_at, last_ok_at,
	       last_status, last_error, last_purge_at, last_check_at, last_alert_at,
	       remote_bytes, raw_bytes, snapshots
	FROM backup_profiles`

func (s *Service) scanProfile(row interface{ Scan(...any) error }) (*Profile, error) {
	var (
		p                                            Profile
		pathStyle, confirmed, enabled, incNew        int
		incServer, purge, email                      int
		created                                      int64
		lastStart, lastOK, lastPurge, lastCheck, alt sql.NullInt64
	)
	d := &p.Destination
	if err := row.Scan(&p.ID, &p.Name, &d.Kind, &d.Endpoint, &d.Region, &d.Bucket, &d.Prefix,
		&pathStyle, &d.Username, &p.secretEnc, &p.keyEnc, &confirmed, &enabled, &incNew, &incServer,
		&p.EveryHours, &p.AtMinute, &purge, &p.KeepDaily, &p.KeepWeekly, &p.KeepMonthly,
		&p.CheckPercent, &p.LimitKiB, &email, &created, &lastStart, &lastOK,
		&p.LastStatus, &p.LastError, &lastPurge, &lastCheck, &alt,
		&p.RemoteBytes, &p.RawBytes, &p.Snapshots); err != nil {
		return nil, err
	}
	d.PathStyle, p.Confirmed, p.Enabled = pathStyle == 1, confirmed == 1, enabled == 1
	p.IncludeNew, p.IncludeServer, p.Purge = incNew == 1, incServer == 1, purge == 1
	p.EmailAlerts = email == 1
	p.CreatedAt = db.ToTime(created)
	p.LastStartAt, p.LastOKAt = timePtr(lastStart), timePtr(lastOK)
	p.LastPurgeAt, p.LastCheckAt, p.lastAlertAt = timePtr(lastPurge), timePtr(lastCheck), timePtr(alt)
	p.Spaces = []Assignment{}
	if p.Confirmed && p.Enabled {
		next := p.nextRun(s.now())
		p.NextRunAt = &next
	}
	return &p, nil
}

func timePtr(v sql.NullInt64) *time.Time {
	if !v.Valid {
		return nil
	}
	t := db.ToTime(v.Int64)
	return &t
}

func (s *Service) Profiles(ctx context.Context) ([]*Profile, error) {
	rows, err := s.db.QueryContext(ctx, selectProfile+` ORDER BY created_at`)
	if err != nil {
		return nil, fmt.Errorf("list backup profiles: %w", err)
	}
	defer rows.Close()
	out := []*Profile{}
	byID := map[string]*Profile{}
	for rows.Next() {
		p, err := s.scanProfile(rows)
		if err != nil {
			return nil, fmt.Errorf("read backup profile: %w", err)
		}
		out = append(out, p)
		byID[p.ID] = p
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list backup profiles: %w", err)
	}
	all, err := s.assignments(ctx, "", "")
	if err != nil {
		return nil, err
	}
	for _, a := range all {
		if p := byID[a.ProfileID]; p != nil {
			p.Spaces = append(p.Spaces, a)
		}
	}
	return out, nil
}

func (s *Service) Profile(ctx context.Context, id string) (*Profile, error) {
	p, err := s.scanProfile(s.db.QueryRowContext(ctx, selectProfile+` WHERE id = ?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("read backup profile: %w", err)
	}
	if p.Spaces, err = s.assignments(ctx, id, ""); err != nil {
		return nil, err
	}
	return p, nil
}

func (s *Service) assignments(ctx context.Context, profileID, spaceID string) ([]Assignment, error) {
	q := `SELECT space_id, profile_id, last_ok_at, last_status, last_error, last_files, hold
	      FROM space_backups`
	var args []any
	switch {
	case profileID != "":
		q, args = q+` WHERE profile_id = ?`, []any{profileID}
	case spaceID != "":
		q, args = q+` WHERE space_id = ?`, []any{spaceID}
	}
	rows, err := s.db.QueryContext(ctx, q+` ORDER BY created_at, space_id`, args...)
	if err != nil {
		return nil, fmt.Errorf("list space backups: %w", err)
	}
	defer rows.Close()
	out := []Assignment{}
	for rows.Next() {
		var a Assignment
		var ok sql.NullInt64
		if err := rows.Scan(&a.SpaceID, &a.ProfileID, &ok, &a.LastStatus, &a.LastError, &a.LastFiles, &a.Hold); err != nil {
			return nil, fmt.Errorf("read space backup: %w", err)
		}
		a.LastOKAt = timePtr(ok)
		out = append(out, a)
	}
	return out, rows.Err()
}

// openRepo decrypts what restic needs to open a profile's repository.
func (s *Service) openRepo(p *Profile) (repo, error) {
	rp := repo{dest: p.Destination, limit: p.LimitKiB}
	var err error
	if rp.key, err = s.box.Decrypt(p.keyEnc); err == nil && p.secretEnc != "" {
		rp.dest.Secret, err = s.box.Decrypt(p.secretEnc)
	}
	if err != nil {
		return rp, fmt.Errorf("cannot decrypt this profile's credentials, which usually means the server's secret key changed: %w", err)
	}
	return rp, nil
}

// probe opens the repository. ErrNoRepo is the good answer for a new one: the
// destination was reached and nothing is there yet.
func (s *Service) probe(ctx context.Context, rp repo) error {
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	rp.interactive = true
	err := s.bin.run(ctx, rp, "", nil, "cat", "config", "--no-lock", "--no-cache")
	if errors.Is(err, context.DeadlineExceeded) {
		return errors.New("the destination did not answer within a minute")
	}
	return err
}

// Test reports what is at a destination without writing to it.
func (s *Service) Test(ctx context.Context, d Destination) (string, error) {
	d, err := d.normalize()
	if err != nil {
		return "", err
	}
	if _, err := s.Version(ctx); err != nil {
		return "", err
	}
	// A throwaway key tells the three cases apart: no repository, someone's
	// repository, or not reachable at all.
	switch err := s.probe(ctx, repo{dest: d, key: "connection-test"}); {
	case errors.Is(err, ErrNoRepo):
		return "Connected. Nothing is stored there yet, so a new backup can be set up. Writing is tested when the backup is created.", nil
	case errors.Is(err, ErrWrongKey):
		return "Connected. A backup already exists there: enter its key to continue it, or choose another folder.", nil
	case err != nil:
		return "", err
	}
	return "Connected.", nil
}

// Created is the answer to Create. Key is shown once.
type Created struct {
	Profile *Profile `json:"profile"`
	Key     string   `json:"key,omitempty"`
	Kit     string   `json:"kit,omitempty"`
}

// Create stores a profile. With no existing key a new one is generated and the
// profile stays inert until Confirm; with one, the repository must already be
// there and open, which is how a rebuilt server picks up its old backups.
func (s *Service) Create(ctx context.Context, set Settings, d Destination, existingKey string) (*Created, error) {
	if err := set.validate(); err != nil {
		return nil, err
	}
	d, err := d.normalize()
	if err != nil {
		return nil, err
	}
	if _, err := s.Version(ctx); err != nil {
		return nil, err
	}
	if err := s.checkDistinct(ctx, d); err != nil {
		return nil, err
	}

	key, isNew := strings.TrimSpace(existingKey), false
	if key == "" {
		isNew = true
		if key, err = newKey(); err != nil {
			return nil, err
		}
	}
	err = s.probe(ctx, repo{dest: d, key: key})
	switch {
	case isNew && errors.Is(err, ErrNoRepo):
	case isNew && err == nil:
		return nil, errors.New("the destination answered unexpectedly; choose another folder")
	case err != nil:
		return nil, err
	}

	keyEnc, err := s.box.Encrypt(key)
	if err != nil {
		return nil, fmt.Errorf("encrypt backup key: %w", err)
	}
	secretEnc := ""
	if d.Secret != "" {
		if secretEnc, err = s.box.Encrypt(d.Secret); err != nil {
			return nil, fmt.Errorf("encrypt backup credentials: %w", err)
		}
	}
	id := auth.NewID()
	if _, err := s.db.ExecContext(ctx, `
		INSERT INTO backup_profiles (id, name, kind, endpoint, region, bucket, prefix, path_style,
			username, secret_enc, key_enc, confirmed, enabled, include_new, include_server,
			every_hours, at_minute, purge, keep_daily, keep_weekly, keep_monthly,
			check_percent, limit_kib, email_alerts, created_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		id, set.Name, d.Kind, d.Endpoint, d.Region, d.Bucket, d.Prefix, flag(d.PathStyle),
		d.Username, secretEnc, keyEnc, flag(!isNew), flag(set.Enabled), flag(set.IncludeNew),
		flag(set.IncludeServer), set.EveryHours, set.AtMinute, flag(set.Purge),
		set.KeepDaily, set.KeepWeekly, set.KeepMonthly, set.CheckPercent, set.LimitKiB, flag(set.EmailAlerts), db.Now()); err != nil {
		return nil, fmt.Errorf("store backup profile: %w", err)
	}
	p, err := s.Profile(ctx, id)
	if err != nil {
		return nil, err
	}
	c := &Created{Profile: p}
	if isNew {
		c.Key, c.Kit = key, RecoveryKit(set.Name, d, key)
	}
	return c, nil
}

// checkDistinct refuses a second profile on the same repository: each would
// purge by its own rules, and the strictest would win.
func (s *Service) checkDistinct(ctx context.Context, d Destination) error {
	all, err := s.Profiles(ctx)
	if err != nil {
		return err
	}
	for _, p := range all {
		if strings.EqualFold(p.Destination.repository(), d.repository()) {
			return invalid("the profile %q already uses this destination", p.Name)
		}
	}
	return nil
}

// Confirm proves the key was saved and creates the repository.
func (s *Service) Confirm(ctx context.Context, id, check string) error {
	p, err := s.Profile(ctx, id)
	if err != nil {
		return err
	}
	if p.Confirmed {
		return nil
	}
	rp, err := s.openRepo(p)
	if err != nil {
		return err
	}
	if c := bare(check); c == "" || (c != keyCheck(rp.key) && c != bare(rp.key)) {
		return ErrKeyMismatch
	}
	// A repository that already opens with this key is a retry after init
	// succeeded and the answer was lost.
	if err := s.probe(ctx, rp); errors.Is(err, ErrNoRepo) {
		ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
		defer cancel()
		if err := s.bin.run(ctx, rp, "", nil, "init"); err != nil {
			return fmt.Errorf("could not create the backup at the destination: %w", err)
		}
	} else if err != nil {
		return err
	}
	if _, err := s.db.ExecContext(ctx, `UPDATE backup_profiles SET confirmed = 1 WHERE id = ?`, id); err != nil {
		return fmt.Errorf("confirm backup profile: %w", err)
	}
	return nil
}

func (s *Service) Update(ctx context.Context, id string, set Settings) error {
	if err := set.validate(); err != nil {
		return err
	}
	res, err := s.db.ExecContext(ctx, `
		UPDATE backup_profiles SET name = ?, enabled = ?, include_new = ?, include_server = ?,
			every_hours = ?, at_minute = ?, purge = ?, keep_daily = ?, keep_weekly = ?,
			keep_monthly = ?, check_percent = ?, limit_kib = ?, email_alerts = ?
		WHERE id = ?`,
		set.Name, flag(set.Enabled), flag(set.IncludeNew), flag(set.IncludeServer),
		set.EveryHours, set.AtMinute, flag(set.Purge), set.KeepDaily, set.KeepWeekly,
		set.KeepMonthly, set.CheckPercent, set.LimitKiB, flag(set.EmailAlerts), id)
	if err != nil {
		return fmt.Errorf("update backup profile: %w", err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

// SetCredentials replaces a rotated user name and secret, or pairing code,
// proving them first.
func (s *Service) SetCredentials(ctx context.Context, id, username, secretValue, code string) error {
	p, err := s.Profile(ctx, id)
	if err != nil {
		return err
	}
	rp, err := s.openRepo(p)
	if err != nil {
		return err
	}
	if p.Destination.Kind == KindFileYard {
		pair, err := ParsePairing(code)
		if err != nil {
			return err
		}
		// Another slot is another repository. The address may change: the
		// other server moved.
		if pair.Slot != p.Destination.Username {
			return invalid("this code is for a different backup slot; set up a new backup for it")
		}
		rp.dest.Code = code
	} else {
		rp.dest.Username, rp.dest.Secret = username, secretValue
	}
	if rp.dest, err = rp.dest.normalize(); err != nil {
		return err
	}
	if err := s.probe(ctx, rp); err != nil && (p.Confirmed || !errors.Is(err, ErrNoRepo)) {
		return err
	}
	enc := ""
	if rp.dest.Secret != "" {
		if enc, err = s.box.Encrypt(rp.dest.Secret); err != nil {
			return fmt.Errorf("encrypt backup credentials: %w", err)
		}
	}
	if _, err := s.db.ExecContext(ctx, `UPDATE backup_profiles SET endpoint = ?, username = ?, secret_enc = ? WHERE id = ?`,
		rp.dest.Endpoint, rp.dest.Username, enc, id); err != nil {
		return fmt.Errorf("update backup credentials: %w", err)
	}
	return nil
}

// Delete forgets a profile. What is stored at the destination stays there.
func (s *Service) Delete(ctx context.Context, id string) error {
	if a := s.Activity(); (a != nil && a.ProfileID == id) || s.restoringFrom(id) {
		return ErrBusy
	}
	res, err := s.db.ExecContext(ctx, `DELETE FROM backup_profiles WHERE id = ?`, id)
	if err != nil {
		return fmt.Errorf("delete backup profile: %w", err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

// ---------------------------------------------------------------- spaces

// assignNew runs inside the transaction that creates a space.
func (s *Service) assignNew(ctx context.Context, tx *db.Tx, spaceID string) error {
	_, err := tx.ExecContext(ctx, `
		INSERT INTO space_backups (space_id, profile_id, created_at)
		SELECT ?, id, ? FROM backup_profiles WHERE include_new = 1`, spaceID, db.Now())
	if err != nil {
		return fmt.Errorf("assign backups to a new space: %w", err)
	}
	return nil
}

// SetSpaces makes a profile cover exactly these spaces. A space that stays
// keeps its state; one that leaves keeps its snapshots at the destination.
func (s *Service) SetSpaces(ctx context.Context, id string, spaceIDs []string) error {
	p, err := s.Profile(ctx, id)
	if err != nil {
		return err
	}
	excluded, err := s.Excluded(ctx)
	if err != nil {
		return err
	}
	want := map[string]bool{}
	for _, sid := range spaceIDs {
		if excluded[sid] {
			return invalid("a space excluded from backups cannot be added; allow it first")
		}
		want[sid] = true
	}
	known, err := s.spaces.ListAll(ctx)
	if err != nil {
		return err
	}
	exists := map[string]bool{}
	for _, sp := range known {
		exists[sp.ID] = true
	}
	return s.db.Tx(ctx, func(tx *db.Tx) error {
		for _, a := range p.Spaces {
			if want[a.SpaceID] {
				delete(want, a.SpaceID)
				continue
			}
			if _, err := tx.ExecContext(ctx, `DELETE FROM space_backups WHERE space_id = ? AND profile_id = ?`,
				a.SpaceID, id); err != nil {
				return fmt.Errorf("remove space from backup: %w", err)
			}
		}
		for sid := range want {
			if !exists[sid] {
				return invalid("one of the chosen spaces no longer exists")
			}
			if _, err := tx.ExecContext(ctx, `
				INSERT INTO space_backups (space_id, profile_id, created_at) VALUES (?, ?, ?)
				ON CONFLICT (space_id, profile_id) DO NOTHING`, sid, id, db.Now()); err != nil {
				return fmt.Errorf("add space to backup: %w", err)
			}
		}
		return nil
	})
}

// Excluded returns the spaces marked never-back-up.
func (s *Service) Excluded(ctx context.Context) (map[string]bool, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT space_id FROM backup_excluded`)
	if err != nil {
		return nil, fmt.Errorf("list excluded spaces: %w", err)
	}
	defer rows.Close()
	out := map[string]bool{}
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, fmt.Errorf("read excluded space: %w", err)
		}
		out[id] = true
	}
	return out, rows.Err()
}

// SetExcluded marks a space never-back-up, taking it out of every profile.
func (s *Service) SetExcluded(ctx context.Context, spaceID string, excluded bool) error {
	if !excluded {
		if _, err := s.db.ExecContext(ctx, `DELETE FROM backup_excluded WHERE space_id = ?`, spaceID); err != nil {
			return fmt.Errorf("clear backup exclusion: %w", err)
		}
		return nil
	}
	if _, err := s.spaces.Get(ctx, spaceID); err != nil {
		return err
	}
	return s.db.Tx(ctx, func(tx *db.Tx) error {
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO backup_excluded (space_id, created_at) VALUES (?, ?)
			ON CONFLICT (space_id) DO NOTHING`, spaceID, db.Now()); err != nil {
			return fmt.Errorf("exclude space from backup: %w", err)
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM space_backups WHERE space_id = ?`, spaceID); err != nil {
			return fmt.Errorf("remove space from backups: %w", err)
		}
		return nil
	})
}

// ReleaseHold lets old snapshots of a space be purged again.
func (s *Service) ReleaseHold(ctx context.Context, profileID, spaceID string) error {
	_, err := s.db.ExecContext(ctx, `UPDATE space_backups SET hold = '' WHERE profile_id = ? AND space_id = ?`,
		profileID, spaceID)
	if err != nil {
		return fmt.Errorf("release backup hold: %w", err)
	}
	return nil
}

// SpaceStatus is what a space's manager may know: that it is backed up, not
// where to.
type SpaceStatus struct {
	Profile    string     `json:"profile"`
	LastOKAt   *time.Time `json:"lastOkAt,omitempty"`
	LastStatus string     `json:"lastStatus"`
	Paused     bool       `json:"paused"`
}

func (s *Service) ForSpace(ctx context.Context, spaceID string) ([]SpaceStatus, error) {
	as, err := s.assignments(ctx, "", spaceID)
	if err != nil {
		return nil, err
	}
	out := []SpaceStatus{}
	for _, a := range as {
		p, err := s.Profile(ctx, a.ProfileID)
		if err != nil {
			return nil, err
		}
		out = append(out, SpaceStatus{Profile: p.Name, LastOKAt: a.LastOKAt, LastStatus: a.LastStatus,
			Paused: !p.Enabled || !p.Confirmed})
	}
	return out, nil
}

// ---------------------------------------------------------------- history

func (s *Service) Runs(ctx context.Context, profileID string, limit int) ([]Run, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT id, kind, space_id, space_name, status, started_at, finished_at, files,
		       changed, added_bytes, problems, snapshot_id, error, detail
		FROM backup_runs WHERE profile_id = ? ORDER BY started_at DESC, id LIMIT ?`, profileID, limit)
	if err != nil {
		return nil, fmt.Errorf("list backup runs: %w", err)
	}
	defer rows.Close()
	out := []Run{}
	for rows.Next() {
		var r Run
		var started int64
		var finished sql.NullInt64
		if err := rows.Scan(&r.ID, &r.Kind, &r.SpaceID, &r.SpaceName, &r.Status, &started, &finished,
			&r.Files, &r.Changed, &r.AddedBytes, &r.Problems, &r.SnapshotID, &r.Error, &r.Detail); err != nil {
			return nil, fmt.Errorf("read backup run: %w", err)
		}
		r.StartedAt, r.FinishedAt = db.ToTime(started), timePtr(finished)
		out = append(out, r)
	}
	return out, rows.Err()
}

func (s *Service) startRun(ctx context.Context, profileID, kind, spaceID, spaceName string) (*Run, error) {
	r := &Run{ID: auth.NewID(), Kind: kind, SpaceID: spaceID, SpaceName: spaceName,
		Status: StatusRunning, StartedAt: s.now()}
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO backup_runs (id, profile_id, kind, space_id, space_name, status, started_at)
		VALUES (?, ?, ?, ?, ?, ?, ?)`,
		r.ID, profileID, kind, spaceID, spaceName, r.Status, r.StartedAt.UnixMilli())
	if err != nil {
		return nil, fmt.Errorf("record backup run: %w", err)
	}
	return r, nil
}

func (s *Service) finishRun(ctx context.Context, r *Run) {
	if _, err := s.db.ExecContext(ctx, `
		UPDATE backup_runs SET status = ?, finished_at = ?, files = ?, changed = ?,
			added_bytes = ?, problems = ?, snapshot_id = ?, error = ?, detail = ? WHERE id = ?`,
		r.Status, s.now().UnixMilli(), r.Files, r.Changed, r.AddedBytes, r.Problems,
		r.SnapshotID, r.Error, r.Detail, r.ID); err != nil {
		s.log.Error("could not record backup run", "error", err)
	}
}

func flag(b bool) int {
	if b {
		return 1
	}
	return 0
}
