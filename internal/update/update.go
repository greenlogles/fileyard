// Package update tells administrators when a newer FileYard is released.
//
// It only tells. The server runs in a container it cannot replace, and
// updating is a decision for whoever runs it.
//
// The request goes to GitHub and carries nothing about this server, not even
// its version. GitHub sees the address it comes from, which is why the check
// can be turned off.
package update

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"regexp"
	"strconv"
	"sync"
	"time"
)

const (
	latestURL  = "https://api.github.com/repos/greenlogles/fileyard/releases/latest"
	releaseURL = "https://github.com/greenlogles/fileyard/releases/tag/v"

	interval   = 24 * time.Hour
	retryAfter = 3 * time.Hour
)

// Store keeps what the last check found, so that a restart neither checks
// again nor tells anyone twice.
type Store interface {
	Get(ctx context.Context, key string) (string, error)
	Set(ctx context.Context, key, value, userID string) error
}

type Config struct {
	Current string
	// Enabled is asked before every check, so the switch works at once.
	Enabled func(ctx context.Context) bool
	// Notify is called once for each new version.
	Notify func(ctx context.Context, text string)
	Store  Store
	// Key is the settings key the state is stored under.
	Key string
	Log *slog.Logger
}

type state struct {
	Latest    string    `json:"latest"`
	CheckedAt time.Time `json:"checkedAt"`
	Failed    bool      `json:"failed"`
	Notified  string    `json:"notified"`
}

// Status is what the admin panel shows.
type Status struct {
	Current string `json:"current"`
	Enabled bool   `json:"enabled"`
	// Release is false for a build that is no release, which is never compared.
	Release   bool       `json:"release"`
	Available string     `json:"available,omitempty"`
	URL       string     `json:"url,omitempty"`
	CheckedAt *time.Time `json:"checkedAt,omitempty"`
	Failed    bool       `json:"failed"`
}

type Checker struct {
	cfg  Config
	url  string
	http *http.Client
	now  func() time.Time
	wake chan struct{}

	mu sync.Mutex
	st state
}

func New(cfg Config) *Checker {
	return &Checker{
		cfg: cfg, url: latestURL, now: time.Now, wake: make(chan struct{}, 1),
		http: &http.Client{Timeout: 20 * time.Second},
	}
}

// Run checks once a day until ctx ends.
func (c *Checker) Run(ctx context.Context) {
	if _, ok := parse(c.cfg.Current); !ok {
		return
	}
	c.load(ctx)
	for {
		wait := c.step(ctx)
		timer := time.NewTimer(wait)
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-c.wake:
			timer.Stop()
		case <-timer.C:
		}
	}
}

// Wake makes Run look at the switch again.
func (c *Checker) Wake() {
	select {
	case c.wake <- struct{}{}:
	default:
	}
}

func (c *Checker) load(ctx context.Context) {
	raw, err := c.cfg.Store.Get(ctx, c.cfg.Key)
	if err != nil {
		c.cfg.Log.Warn("could not read the last update check", "error", err)
		return
	}
	var st state
	if raw != "" && json.Unmarshal([]byte(raw), &st) == nil {
		c.mu.Lock()
		c.st = st
		c.mu.Unlock()
	}
}

// step checks if it is time to, and returns how long to wait.
func (c *Checker) step(ctx context.Context) time.Duration {
	if !c.cfg.Enabled(ctx) {
		return interval
	}
	c.mu.Lock()
	st := c.st
	c.mu.Unlock()
	due := interval
	if st.Failed {
		due = retryAfter
	}
	// A clock that was set back must not postpone the check for years.
	if age := c.now().Sub(st.CheckedAt); age >= 0 && age < due {
		return due - age
	}

	latest, err := c.fetch(ctx)
	if ctx.Err() != nil {
		return interval
	}
	st.CheckedAt, st.Failed = c.now(), err != nil
	if err != nil {
		c.cfg.Log.Info("could not look for a new version", "error", err)
	} else {
		st.Latest = latest
	}
	if newer(st.Latest, c.cfg.Current) && st.Notified != st.Latest {
		st.Notified = st.Latest
		c.cfg.Log.Info("a new version is out", "version", st.Latest, "running", c.cfg.Current)
		c.cfg.Notify(ctx, fmt.Sprintf("FileYard %s is out. This server runs %s.", st.Latest, c.cfg.Current))
	}
	c.mu.Lock()
	c.st = st
	c.mu.Unlock()
	raw, _ := json.Marshal(st)
	if err := c.cfg.Store.Set(ctx, c.cfg.Key, string(raw), ""); err != nil {
		c.cfg.Log.Warn("could not record the update check", "error", err)
	}
	if st.Failed {
		return retryAfter
	}
	return interval
}

func (c *Checker) fetch(ctx context.Context) (string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.url, nil)
	if err != nil {
		return "", err
	}
	// GitHub requires one. It leaves out the version on purpose.
	req.Header.Set("User-Agent", "FileYard")
	req.Header.Set("Accept", "application/vnd.github+json")
	res, err := c.http.Do(req)
	if err != nil {
		return "", err
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return "", fmt.Errorf("GitHub answered %s", res.Status)
	}
	var release struct {
		Tag string `json:"tag_name"`
	}
	if err := json.NewDecoder(io.LimitReader(res.Body, 1<<20)).Decode(&release); err != nil {
		return "", fmt.Errorf("read the release: %w", err)
	}
	v, ok := parse(release.Tag)
	if !ok {
		return "", fmt.Errorf("the latest release has no usable version: %q", release.Tag)
	}
	return fmt.Sprintf("%d.%d.%d", v[0], v[1], v[2]), nil
}

func (c *Checker) Status(ctx context.Context) Status {
	c.mu.Lock()
	st := c.st
	c.mu.Unlock()
	_, release := parse(c.cfg.Current)
	out := Status{Current: c.cfg.Current, Enabled: c.cfg.Enabled(ctx), Release: release, Failed: st.Failed}
	if !st.CheckedAt.IsZero() {
		out.CheckedAt = &st.CheckedAt
	}
	// Not once the check is off: what it found then only gets older.
	if out.Enabled && newer(st.Latest, c.cfg.Current) {
		out.Available = st.Latest
		out.URL = releaseURL + st.Latest
	}
	return out
}

var versionPattern = regexp.MustCompile(`^v?(\d{1,6})\.(\d{1,6})\.(\d{1,6})$`)

// parse reads X.Y.Z. A pre-release or development version is not one.
func parse(s string) (v [3]int, ok bool) {
	m := versionPattern.FindStringSubmatch(s)
	if m == nil {
		return v, false
	}
	for i := range v {
		v[i], _ = strconv.Atoi(m[i+1])
	}
	return v, true
}

func newer(a, b string) bool {
	x, okA := parse(a)
	y, okB := parse(b)
	if !okA || !okB {
		return false
	}
	for i := range x {
		if x[i] != y[i] {
			return x[i] > y[i]
		}
	}
	return false
}
