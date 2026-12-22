// Package receiver lets other people store their backups on this server.
//
// It serves restic's REST protocol, so the other side is a FileYard backup
// profile or plain restic, and what is on disk is a stock restic repository.
// Contents are encrypted before they arrive: this server sees sizes and times
// and nothing else.
//
// Two properties go beyond what the protocol asks for. Nothing stored is ever
// replaced, and a deleted file is held for some days before its space is
// freed. The sender purges old snapshots with the same credentials an intruder
// on the sending server would use to destroy the backup, and this server
// cannot tell the two apart; time is what lets a person do so.
package receiver

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/greenlogles/fileyard/internal/auth"
	"github.com/greenlogles/fileyard/internal/backup"
	"github.com/greenlogles/fileyard/internal/db"
)

var (
	ErrNotFound = errors.New("no such backup slot")
	ErrInvalid  = errors.New("invalid backup slot")
)

// minFree is what an upload must leave free on the disk. Running it full would
// stop this server's own database.
const minFree = 1 << 30

const (
	repoDir = "repo"
	heldDir = "held"
	tmpDir  = "tmp"
)

// Slot is room for one repository.
type Slot struct {
	ID         string `json:"id"`
	Name       string `json:"name"`
	LimitBytes int64  `json:"limitBytes"`
	HoldDays   int    `json:"holdDays"`
	// WarnDays without anything received are worth a warning; 0 is never.
	WarnDays  int       `json:"warnDays"`
	Enabled   bool      `json:"enabled"`
	CreatedAt time.Time `json:"createdAt"`

	// Read from disk. HeldBytes counts towards the limit.
	StoredBytes    int64      `json:"storedBytes"`
	HeldBytes      int64      `json:"heldBytes"`
	Snapshots      int        `json:"snapshots"`
	LastSnapshotAt *time.Time `json:"lastSnapshotAt,omitempty"`
	// LastReceivedAt is when anything last arrived. A first upload takes days
	// to become a snapshot, and is not silence.
	LastReceivedAt *time.Time `json:"lastReceivedAt,omitempty"`
	Silent         bool       `json:"silent"`
	// Receiving is nil while nothing is arriving.
	Receiving *Receiving `json:"receiving"`

	secretHash string
	warnedAt   sql.NullInt64
}

// Receiving is an upload in progress. How much is still to come only the
// sender knows.
type Receiving struct {
	StartedAt time.Time `json:"startedAt"`
	Bytes     int64     `json:"bytes"`
	Speed     int64     `json:"speed"`
}

const (
	// arriving is how long after the last byte an upload still counts as
	// running: restic pauses while it reads files that have not changed.
	arriving = 30 * time.Second
	// uploadGap separates one backup's total from the next.
	uploadGap = 5 * time.Minute
)

// upload is a run of data arriving without a long pause.
type upload struct {
	started, last time.Time
	meter         *backup.Meter
}

// usage tracks a slot's size between walks of its directory.
type usage struct {
	mu           sync.Mutex
	loaded       bool
	stored, held int64
	// last is when the newest file still in the repository arrived.
	last time.Time
}

type Service struct {
	db   *db.DB
	dir  string
	free func() (int64, error)
	log  *slog.Logger
	now  func() time.Time
	warn func(ctx context.Context, detail string)

	mu      sync.Mutex
	usage   map[string]*usage
	uploads map[string]*upload
}

// New serves slots under dir. free reports the bytes available there.
func New(database *db.DB, dir string, free func() (int64, error), log *slog.Logger) *Service {
	return &Service{db: database, dir: dir, free: free, log: log, now: time.Now,
		usage: map[string]*usage{}, uploads: map[string]*upload{}}
}

// WithWarning sets who hears that a sender has gone quiet.
func (s *Service) WithWarning(fn func(ctx context.Context, detail string)) *Service {
	s.warn = fn
	return s
}

func validate(name string, limit int64, holdDays, warnDays int) (string, error) {
	name = strings.TrimSpace(name)
	switch {
	case name == "" || len(name) > 100:
		return "", fmt.Errorf("%w: enter a name of up to 100 characters", ErrInvalid)
	case limit <= 0:
		return "", fmt.Errorf("%w: enter how much space may be used", ErrInvalid)
	case holdDays < 0 || holdDays > 365:
		return "", fmt.Errorf("%w: deleted data can be kept for up to 365 days", ErrInvalid)
	case warnDays < 0 || warnDays > 365:
		return "", fmt.Errorf("%w: a warning can wait for up to 365 days", ErrInvalid)
	}
	return name, nil
}

func newSecret() (string, error) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", fmt.Errorf("generate slot secret: %w", err)
	}
	return hex.EncodeToString(b), nil
}

// Create makes a slot. The secret is returned once and stored hashed.
func (s *Service) Create(ctx context.Context, name string, limit int64, holdDays, warnDays int) (*Slot, string, error) {
	name, err := validate(name, limit, holdDays, warnDays)
	if err != nil {
		return nil, "", err
	}
	secret, err := newSecret()
	if err != nil {
		return nil, "", err
	}
	id := auth.NewID()
	if _, err := s.db.ExecContext(ctx, `
		INSERT INTO backup_slots (id, name, secret_hash, limit_bytes, hold_days, warn_days, created_at)
		VALUES (?, ?, ?, ?, ?, ?, ?)`, id, name, auth.HashToken(secret), limit, holdDays, warnDays, db.Now()); err != nil {
		return nil, "", fmt.Errorf("store backup slot: %w", err)
	}
	sl, err := s.Get(ctx, id)
	return sl, secret, err
}

// Renew replaces a slot's secret, which cuts off whoever holds the old one.
func (s *Service) Renew(ctx context.Context, id string) (string, error) {
	secret, err := newSecret()
	if err != nil {
		return "", err
	}
	return secret, s.update(ctx, `UPDATE backup_slots SET secret_hash = ? WHERE id = ?`, auth.HashToken(secret), id)
}

func (s *Service) Update(ctx context.Context, id, name string, limit int64, holdDays, warnDays int, enabled bool) error {
	name, err := validate(name, limit, holdDays, warnDays)
	if err != nil {
		return err
	}
	on := 0
	if enabled {
		on = 1
	}
	return s.update(ctx, `UPDATE backup_slots SET name = ?, limit_bytes = ?, hold_days = ?, warn_days = ?, enabled = ? WHERE id = ?`,
		name, limit, holdDays, warnDays, on, id)
}

func (s *Service) update(ctx context.Context, q string, args ...any) error {
	res, err := s.db.ExecContext(ctx, q, args...)
	if err != nil {
		return fmt.Errorf("update backup slot: %w", err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

const selectSlot = `SELECT id, name, secret_hash, limit_bytes, hold_days, warn_days, warned_at, enabled, created_at FROM backup_slots`

func scanSlot(row interface{ Scan(...any) error }) (*Slot, error) {
	var sl Slot
	var enabled int
	var created int64
	if err := row.Scan(&sl.ID, &sl.Name, &sl.secretHash, &sl.LimitBytes, &sl.HoldDays, &sl.WarnDays, &sl.warnedAt, &enabled, &created); err != nil {
		return nil, err
	}
	sl.Enabled, sl.CreatedAt = enabled == 1, db.ToTime(created)
	return &sl, nil
}

// row reads a slot without looking at the disk.
func (s *Service) row(ctx context.Context, id string) (*Slot, error) {
	sl, err := scanSlot(s.db.QueryRowContext(ctx, selectSlot+` WHERE id = ?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("read backup slot: %w", err)
	}
	return sl, nil
}

func (s *Service) Get(ctx context.Context, id string) (*Slot, error) {
	sl, err := s.row(ctx, id)
	if err != nil {
		return nil, err
	}
	return sl, s.measure(sl)
}

func (s *Service) rows(ctx context.Context) ([]*Slot, error) {
	rows, err := s.db.QueryContext(ctx, selectSlot+` ORDER BY created_at`)
	if err != nil {
		return nil, fmt.Errorf("list backup slots: %w", err)
	}
	defer rows.Close()
	out := []*Slot{}
	for rows.Next() {
		sl, err := scanSlot(rows)
		if err != nil {
			return nil, fmt.Errorf("read backup slot: %w", err)
		}
		out = append(out, sl)
	}
	return out, rows.Err()
}

func (s *Service) List(ctx context.Context) ([]*Slot, error) {
	out, err := s.rows(ctx)
	if err != nil {
		return nil, err
	}
	for _, sl := range out {
		if err := s.measure(sl); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// authenticate resolves HTTP Basic credentials to a slot. An unknown slot, a
// wrong secret and a paused slot look the same from outside.
func (s *Service) authenticate(ctx context.Context, id, secret string) (*Slot, bool) {
	sl, err := s.row(ctx, id)
	if err != nil {
		if !errors.Is(err, ErrNotFound) {
			s.log.Error("could not check backup slot", "error", err)
		}
		return nil, false
	}
	ok := subtle.ConstantTimeCompare([]byte(auth.HashToken(secret)), []byte(sl.secretHash)) == 1
	return sl, ok && sl.Enabled
}

// Pairing builds the code for the other side.
func (s *Service) Pairing(address, id, secret string) backup.Pairing {
	return backup.Pairing{URL: address, Slot: id, Secret: secret}
}

// ---------------------------------------------------------------- disk

// open confines every access of a slot to its directory.
func (s *Service) open(id string) (*os.Root, error) {
	dir := filepath.Join(s.dir, id)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, fmt.Errorf("create slot directory: %w", err)
	}
	r, err := os.OpenRoot(dir)
	if err != nil {
		return nil, fmt.Errorf("open slot directory: %w", err)
	}
	return r, nil
}

func (s *Service) usageOf(id string) *usage {
	s.mu.Lock()
	defer s.mu.Unlock()
	u := s.usage[id]
	if u == nil {
		u = &usage{}
		s.usage[id] = u
	}
	return u
}

// load walks the directory once per process. Callers hold u.mu.
func (u *usage) load(r *os.Root) error {
	if u.loaded {
		return nil
	}
	var err error
	if u.stored, u.last, err = dirSize(r, repoDir); err != nil {
		return err
	}
	if u.held, _, err = dirSize(r, heldDir); err != nil {
		return err
	}
	u.loaded = true
	return nil
}

// dirSize also returns the time of the newest file. Files keep the time they
// arrived, whatever is renamed or deleted around them.
func dirSize(r *os.Root, dir string) (n int64, newest time.Time, _ error) {
	err := fs.WalkDir(r.FS(), dir, func(_ string, e fs.DirEntry, err error) error {
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		if err != nil || !e.Type().IsRegular() {
			return err
		}
		if fi, err := e.Info(); err == nil {
			n += fi.Size()
			if fi.ModTime().After(newest) {
				newest = fi.ModTime()
			}
		}
		return nil
	})
	if err != nil {
		return 0, newest, fmt.Errorf("measure backup slot: %w", err)
	}
	return n, newest, nil
}

func (s *Service) measure(sl *Slot) error {
	r, err := s.open(sl.ID)
	if err != nil {
		return err
	}
	defer r.Close()
	u := s.usageOf(sl.ID)
	u.mu.Lock()
	err = u.load(r)
	sl.StoredBytes, sl.HeldBytes = u.stored, u.held
	last := u.last
	u.mu.Unlock()
	if err != nil {
		return err
	}
	if !last.IsZero() {
		sl.LastReceivedAt = &last
	}
	sl.Receiving = s.receiving(sl.ID)
	sl.Silent = sl.Receiving == nil && s.silence(sl) > 0
	entries, err := fs.ReadDir(r.FS(), repoDir+"/snapshots")
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("list snapshots of backup slot: %w", err)
	}
	for _, e := range entries {
		fi, err := e.Info()
		if err != nil {
			continue
		}
		sl.Snapshots++
		if t := fi.ModTime(); sl.LastSnapshotAt == nil || t.After(*sl.LastSnapshotAt) {
			sl.LastSnapshotAt = &t
		}
	}
	return nil
}

// arrived counts bytes as they come in, for showing an upload in progress.
func (s *Service) arrived(id string, n int64) {
	now := s.now()
	s.mu.Lock()
	up := s.uploads[id]
	if up == nil || now.Sub(up.last) > uploadGap {
		up = &upload{started: now, meter: &backup.Meter{}}
		s.uploads[id] = up
	}
	up.last = now
	s.mu.Unlock()
	up.meter.Add(now, n)
}

func (s *Service) receiving(id string) *Receiving {
	now := s.now()
	s.mu.Lock()
	defer s.mu.Unlock()
	up := s.uploads[id]
	if up == nil || now.Sub(up.last) > arriving {
		return nil
	}
	r := &Receiving{StartedAt: up.started}
	r.Bytes, r.Speed = up.meter.Read(now)
	return r
}

// silence is how long nothing has arrived, or 0 while that is not remarkable.
func (s *Service) silence(sl *Slot) time.Duration {
	last := sl.CreatedAt
	if sl.LastReceivedAt != nil {
		last = *sl.LastReceivedAt
	}
	quiet := s.now().Sub(last)
	if !sl.Enabled || sl.WarnDays == 0 || quiet < time.Duration(sl.WarnDays)*24*time.Hour {
		return 0
	}
	return quiet
}

const warnEvery = 7 * 24 * time.Hour

// WarnSilent reports senders that have gone quiet, once and then weekly. A
// server that has died cannot say so itself, and its owner may be away.
func (s *Service) WarnSilent(ctx context.Context) error {
	slots, err := s.List(ctx)
	if err != nil {
		return err
	}
	for _, sl := range slots {
		var warned sql.NullInt64
		switch {
		case !sl.Silent && sl.warnedAt.Valid:
		case sl.Silent && (!sl.warnedAt.Valid || s.now().Sub(db.ToTime(sl.warnedAt.Int64)) >= warnEvery):
			if s.warn != nil {
				s.warn(ctx, fmt.Sprintf("Nothing has been received from %q for %d days. Their backup may have stopped.",
					sl.Name, int(s.silence(sl).Hours()/24)))
			}
			warned = sql.NullInt64{Int64: s.now().UnixMilli(), Valid: true}
		default:
			continue
		}
		if err := s.update(ctx, `UPDATE backup_slots SET warned_at = ? WHERE id = ?`, warned, sl.ID); err != nil && !errors.Is(err, ErrNotFound) {
			return err
		}
	}
	return nil
}

// heldName records when and what was deleted, so a hold needs no database row
// that could be lost separately from the file.
func heldName(at time.Time, kind, name string) string {
	return fmt.Sprintf("%s/%d-%s-%s", heldDir, at.Unix(), kind, name)
}

func parseHeld(name string) (at time.Time, kind, file string, ok bool) {
	parts := strings.SplitN(name, "-", 3)
	if len(parts) != 3 {
		return at, "", "", false
	}
	sec, err := strconv.ParseInt(parts[0], 10, 64)
	if err != nil || !validType(parts[1]) || !nameRE.MatchString(parts[2]) {
		return at, "", "", false
	}
	return time.Unix(sec, 0), parts[1], parts[2], true
}

// hold takes a file out of the repository and keeps it aside.
func (s *Service) hold(sl *Slot, r *os.Root, kind, name string) error {
	p := blobPath(kind, name)
	fi, err := r.Lstat(p)
	if err != nil {
		return err
	}
	u := s.usageOf(sl.ID)
	u.mu.Lock()
	defer u.mu.Unlock()
	if err := u.load(r); err != nil {
		return err
	}
	// A lock says only that a restic is at work; keeping it would mean nothing.
	if kind == "locks" || sl.HoldDays == 0 {
		if err := r.Remove(p); err != nil {
			return err
		}
	} else {
		if err := r.MkdirAll(heldDir, 0o700); err != nil {
			return err
		}
		if err := r.Rename(p, heldName(s.now(), kind, name)); err != nil {
			return err
		}
		u.held += fi.Size()
	}
	u.stored -= fi.Size()
	return nil
}

// Undelete puts every held file back. Restic accepts the result: the files are
// named by their contents, and one that is no longer needed is merely unused.
func (s *Service) Undelete(ctx context.Context, id string) (int, error) {
	if _, err := s.row(ctx, id); err != nil {
		return 0, err
	}
	n := 0
	err := s.eachHeld(id, func(r *os.Root, u *usage, e fs.DirEntry, _ time.Time, kind, name string) error {
		p := blobPath(kind, name)
		fi, err := e.Info()
		if err != nil {
			return err
		}
		if _, err := r.Lstat(p); err == nil {
			// Uploaded again since; the held copy has the same bytes.
			if err := r.Remove(heldDir + "/" + e.Name()); err != nil {
				return err
			}
			u.held -= fi.Size()
			return nil
		}
		if err := r.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			return err
		}
		if err := r.Rename(heldDir+"/"+e.Name(), p); err != nil {
			return err
		}
		u.held -= fi.Size()
		u.stored += fi.Size()
		n++
		return nil
	})
	return n, err
}

func (s *Service) eachHeld(id string, fn func(r *os.Root, u *usage, e fs.DirEntry, at time.Time, kind, name string) error) error {
	r, err := s.open(id)
	if err != nil {
		return err
	}
	defer r.Close()
	u := s.usageOf(id)
	u.mu.Lock()
	defer u.mu.Unlock()
	if err := u.load(r); err != nil {
		return err
	}
	entries, err := fs.ReadDir(r.FS(), heldDir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("list held files: %w", err)
	}
	for _, e := range entries {
		at, kind, name, ok := parseHeld(e.Name())
		if !ok {
			continue
		}
		if err := fn(r, u, e, at, kind, name); err != nil {
			return fmt.Errorf("held file %s: %w", e.Name(), err)
		}
	}
	return nil
}

// Sweep frees held files that are past their time and uploads that a crash
// left behind.
func (s *Service) Sweep(ctx context.Context) error {
	slots, err := s.rows(ctx)
	if err != nil {
		return err
	}
	for _, sl := range slots {
		keep := time.Duration(sl.HoldDays) * 24 * time.Hour
		if err := s.eachHeld(sl.ID, func(r *os.Root, u *usage, e fs.DirEntry, at time.Time, _, _ string) error {
			if s.now().Sub(at) < keep {
				return nil
			}
			fi, err := e.Info()
			if err != nil {
				return err
			}
			if err := r.Remove(heldDir + "/" + e.Name()); err != nil {
				return err
			}
			u.held -= fi.Size()
			return nil
		}); err != nil {
			return err
		}
		if err := s.sweepTmp(sl.ID); err != nil {
			return err
		}
	}
	return nil
}

func (s *Service) sweepTmp(id string) error {
	r, err := s.open(id)
	if err != nil {
		return err
	}
	defer r.Close()
	entries, err := fs.ReadDir(r.FS(), tmpDir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("list slot uploads: %w", err)
	}
	for _, e := range entries {
		if fi, err := e.Info(); err == nil && s.now().Sub(fi.ModTime()) > 24*time.Hour {
			if err := r.Remove(tmpDir + "/" + e.Name()); err != nil {
				return fmt.Errorf("remove abandoned upload: %w", err)
			}
		}
	}
	return nil
}

// Delete removes a slot and the backup in it, for good. The row goes last, so
// a deletion cut short can be repeated.
func (s *Service) Delete(ctx context.Context, id string) error {
	if err := s.update(ctx, `UPDATE backup_slots SET enabled = 0 WHERE id = ?`, id); err != nil {
		return err
	}
	if err := os.RemoveAll(filepath.Join(s.dir, id)); err != nil {
		return fmt.Errorf("delete received backup: %w", err)
	}
	if err := s.update(ctx, `DELETE FROM backup_slots WHERE id = ?`, id); err != nil {
		return err
	}
	s.mu.Lock()
	delete(s.usage, id)
	delete(s.uploads, id)
	s.mu.Unlock()
	return nil
}
