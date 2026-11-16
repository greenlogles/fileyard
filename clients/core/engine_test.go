package core

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/greenlogles/fileyard/clients/vfs"
)

// These cover the engine on its own: a fake server on one side and a recording
// volume on the other, so the loop that decides what happens to a user's files
// is tested without a filesystem driver, a signing certificate, or an operating
// system that supports any of this.

// --- a volume that records what it was told ---------------------------------

type op struct {
	kind string // create, update, rename, remove
	path string
	from string
	id   string
}

type fakeVolume struct {
	mu  sync.Mutex
	ops []op
	// failOn makes one path fail, to check that a failure stops the cursor.
	failOn string
	// failWith is the error failOn produces; nil means a generic local one.
	failWith error
}

func (f *fakeVolume) record(o op) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.failOn != "" && o.path == f.failOn {
		if f.failWith != nil {
			return f.failWith
		}
		return errors.New("simulated volume failure")
	}
	f.ops = append(f.ops, o)
	return nil
}

func (f *fakeVolume) snapshot() []op {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]op(nil), f.ops...)
}

func (f *fakeVolume) Start(context.Context) error { return nil }
func (f *fakeVolume) Stop(context.Context) error  { return nil }
func (f *fakeVolume) CreatePlaceholder(_ context.Context, i vfs.Item) error {
	return f.record(op{kind: "create", path: i.Path, id: i.ID})
}
func (f *fakeVolume) UpdatePlaceholder(_ context.Context, i vfs.Item) error {
	return f.record(op{kind: "update", path: i.Path, id: i.ID})
}
func (f *fakeVolume) RenamePlaceholder(_ context.Context, id, from, to string) error {
	return f.record(op{kind: "rename", path: to, from: from, id: id})
}
func (f *fakeVolume) RemovePlaceholder(_ context.Context, p string) error {
	return f.record(op{kind: "remove", path: p})
}
func (f *fakeVolume) SetPin(context.Context, string, vfs.PinState) error { return nil }
func (f *fakeVolume) Dehydrate(context.Context, string) error            { return nil }
func (f *fakeVolume) LocalChanges(context.Context) (<-chan vfs.LocalChange, error) {
	return nil, vfs.ErrUnsupported
}

type memStore struct {
	mu    sync.Mutex
	saved []Mount
}

func (m *memStore) Save(_ context.Context, mt Mount) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.saved = append(m.saved, mt)
	return nil
}

func (m *memStore) last() (Mount, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if len(m.saved) == 0 {
		return Mount{}, false
	}
	return m.saved[len(m.saved)-1], true
}

// --- a server that serves scripted responses --------------------------------

type fakeServer struct {
	entries []Entry
	// feeds are returned in order, one per Changes call.
	feeds []ChangeFeed
	mu    sync.Mutex
	calls int
}

func (s *fakeServer) start(t *testing.T) *Client {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer fyd_test" {
			w.WriteHeader(http.StatusUnauthorized)
			json.NewEncoder(w).Encode(map[string]string{"error": "bad token"})
			return
		}
		switch {
		case strings.HasSuffix(r.URL.Path, "/changes"):
			s.mu.Lock()
			i := s.calls
			s.calls++
			s.mu.Unlock()
			var feed ChangeFeed
			if i < len(s.feeds) {
				feed = s.feeds[i]
			} else if len(s.feeds) > 0 {
				// Steady state: nothing new, cursor holds.
				feed = ChangeFeed{Cursor: s.feeds[len(s.feeds)-1].Cursor}
			}
			if feed.Changes == nil {
				feed.Changes = []Change{}
			}
			json.NewEncoder(w).Encode(feed)
		case strings.HasSuffix(r.URL.Path, "/files"):
			dir := r.URL.Query().Get("path")
			out := Page{Entries: []Entry{}}
			for _, e := range s.entries {
				if parentOf(e.Path) == dir {
					out.Entries = append(out.Entries, e)
				}
			}
			out.Total = len(out.Entries)
			json.NewEncoder(w).Encode(out)
		default:
			w.WriteHeader(http.StatusNotFound)
			json.NewEncoder(w).Encode(map[string]string{"error": "no route"})
		}
	}))
	t.Cleanup(srv.Close)

	c, err := New(srv.URL, "fyd_test")
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func parentOf(p string) string {
	i := strings.LastIndex(p, "/")
	if i < 0 {
		return ""
	}
	return p[:i]
}

func newEngineFor(t *testing.T, s *fakeServer, m Mount) (*Engine, *fakeVolume, *memStore) {
	t.Helper()
	c := s.start(t)
	vol := &fakeVolume{}
	store := &memStore{}
	if m.ID == "" {
		m.ID = "m1"
	}
	if m.SpaceID == "" {
		m.SpaceID = "sp1"
	}
	if m.LocalPath == "" {
		m.LocalPath = "/tmp/mount"
	}
	if m.Mode == "" {
		m.Mode = ModeVirtual
	}
	e, err := NewEngine(c, m, vol, store, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	return e, vol, store
}

// --- tests ------------------------------------------------------------------

// A fresh mount must walk before it follows the journal. Resuming from a cursor
// without initial state would leave it permanently missing everything that
// existed before it first connected -- while looking like it worked.
func TestAFreshMountWalksBeforeFollowingTheJournal(t *testing.T) {
	s := &fakeServer{
		entries: []Entry{
			{Path: "a.txt", Name: "a.txt", Size: 3, ETag: "e1"},
			{Path: "docs", Name: "docs", IsDir: true},
			{Path: "docs/b.txt", Name: "b.txt", Size: 5, ETag: "e2"},
		},
		feeds: []ChangeFeed{{Cursor: 42}},
	}
	e, vol, store := newEngineFor(t, s, Mount{})

	if err := e.syncOnce(context.Background()); err != nil {
		t.Fatal(err)
	}

	got := map[string]bool{}
	for _, o := range vol.snapshot() {
		if o.kind == "create" {
			got[o.path] = true
		}
	}
	for _, want := range []string{"a.txt", "docs", "docs/b.txt"} {
		if !got[want] {
			t.Errorf("the walk did not create a placeholder for %q; got %+v", want, vol.snapshot())
		}
	}

	if !e.Mount().Synced {
		t.Error("the mount is not marked synced after a successful walk")
	}
	if e.Mount().Cursor != 42 {
		t.Errorf("cursor = %d, want the position read before the walk (42)", e.Mount().Cursor)
	}
	if saved, ok := store.last(); !ok || !saved.Synced {
		t.Error("the synced state was not persisted; a restart would walk again")
	}
}

func TestInitialWalkReportsItemProgress(t *testing.T) {
	s := &fakeServer{
		entries: []Entry{
			{Path: "a.txt", Name: "a.txt"},
			{Path: "b.txt", Name: "b.txt"},
		},
		feeds: []ChangeFeed{{Cursor: 1}},
	}
	e, _, _ := newEngineFor(t, s, Mount{})
	var progress []Progress
	e.OnProgress = func(p Progress) { progress = append(progress, p) }

	if err := e.syncOnce(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(progress) == 0 {
		t.Fatal("initial walk reported no progress")
	}
	last := progress[len(progress)-1]
	if last.Phase != "walking" || last.ItemsDone != 2 {
		t.Fatalf("last progress = %+v, want two walked items", last)
	}
}

// The whole point of the server reporting renames. Applying one as a delete
// plus a create would re-download a file that only moved.
func TestARenameIsAppliedAsARename(t *testing.T) {
	s := &fakeServer{
		feeds: []ChangeFeed{
			{Cursor: 1},
			{Cursor: 2, Changes: []Change{{
				Seq: 2, Kind: ChangeRename, FileID: "f1",
				OldPath: "old.txt", Path: "new.txt", Size: 10, ETag: "e",
			}}},
		},
	}
	e, vol, _ := newEngineFor(t, s, Mount{})

	if err := e.syncOnce(context.Background()); err != nil {
		t.Fatal(err)
	}

	var renames int
	for _, o := range vol.snapshot() {
		switch o.kind {
		case "rename":
			renames++
			if o.from != "old.txt" || o.path != "new.txt" {
				t.Errorf("rename recorded %q -> %q", o.from, o.path)
			}
			if o.id != "f1" {
				t.Errorf("rename lost the file identity: %q", o.id)
			}
		case "remove":
			t.Errorf("a rename produced a delete of %q; the file would be "+
				"downloaded again instead of moved", o.path)
		}
	}
	if renames != 1 {
		t.Errorf("got %d renames, want 1: %+v", renames, vol.snapshot())
	}
}

// The cursor must not advance past a change that failed to apply. Saving it
// anyway loses that change permanently, and nothing would ever look for it.
func TestTheCursorDoesNotAdvancePastAFailedApply(t *testing.T) {
	s := &fakeServer{
		feeds: []ChangeFeed{
			{Cursor: 5},
			{Cursor: 9, Changes: []Change{
				{Seq: 6, Kind: ChangeCreate, FileID: "f1", Path: "ok.txt"},
				{Seq: 7, Kind: ChangeCreate, FileID: "f2", Path: "boom.txt"},
			}},
		},
	}
	e, vol, store := newEngineFor(t, s, Mount{})
	vol.failOn = "boom.txt"

	err := e.syncOnce(context.Background())
	if err == nil {
		t.Fatal("a failing volume operation was reported as success")
	}

	if got := e.Mount().Cursor; got != 5 {
		t.Errorf("cursor advanced to %d despite a failed apply; those changes "+
			"would never be seen again", got)
	}
	if saved, ok := store.last(); ok && saved.Cursor == 9 {
		t.Error("the unadvanced cursor was persisted as advanced")
	}
}

// A cursor outside the retained journal cannot be served honestly, and applying
// the page anyway would leave the client silently missing whatever was pruned.
// A colon in a name is legal on the server (which may run on Linux) and is
// exactly what a Windows os.Rename refuses with "the parameter is
// incorrect" -- every retry after that fails the same way, forever, and
// nothing after that one entry in the walk order ever syncs. This is a real
// bug report, not a hypothetical.
func TestWalkSkipsAnUnsyncableNameRatherThanStoppingTheWalk(t *testing.T) {
	restore := vfs.LocalNamingRestricted
	vfs.LocalNamingRestricted = func() bool { return true }
	defer func() { vfs.LocalNamingRestricted = restore }()

	s := &fakeServer{
		entries: []Entry{
			{Path: "Report: Q1.pdf", Name: "Report: Q1.pdf", Size: 3, ETag: "e1"},
			{Path: "ok.txt", Name: "ok.txt", Size: 3, ETag: "e2"},
		},
		feeds: []ChangeFeed{{Cursor: 1}},
	}
	e, vol, _ := newEngineFor(t, s, Mount{})

	if err := e.syncOnce(context.Background()); err != nil {
		t.Fatalf("syncOnce: %v", err)
	}

	got := map[string]bool{}
	for _, o := range vol.snapshot() {
		got[o.path] = true
	}
	if got["Report: Q1.pdf"] {
		t.Error("an unsyncable name was materialized instead of skipped")
	}
	if !got["ok.txt"] {
		t.Error("the entry after the unsyncable one was never synced -- the walk stopped instead of skipping")
	}
	if !e.Mount().Synced {
		t.Error("the walk did not complete; a permanently unsyncable name must not block it forever")
	}
}

// The same skip, taken from the ongoing journal rather than the initial
// walk -- and the cursor must still advance past it, or every poll retries
// the same doomed change forever.
func TestApplySkipsAnUnsyncableNameAndAdvancesTheCursor(t *testing.T) {
	restore := vfs.LocalNamingRestricted
	vfs.LocalNamingRestricted = func() bool { return true }
	defer func() { vfs.LocalNamingRestricted = restore }()

	s := &fakeServer{
		feeds: []ChangeFeed{
			{Cursor: 1},
			{Cursor: 2, Changes: []Change{
				{Seq: 2, Kind: ChangeCreate, FileID: "f1", Path: `bad*name.txt`, Size: 3, ETag: "e"},
				{Seq: 3, Kind: ChangeCreate, FileID: "f2", Path: "fine.txt", Size: 3, ETag: "e"},
			}},
		},
	}
	e, vol, _ := newEngineFor(t, s, Mount{})

	if err := e.syncOnce(context.Background()); err != nil {
		t.Fatalf("syncOnce: %v", err)
	}

	got := map[string]bool{}
	for _, o := range vol.snapshot() {
		got[o.path] = true
	}
	if got[`bad*name.txt`] {
		t.Error("an unsyncable name was materialized instead of skipped")
	}
	if !got["fine.txt"] {
		t.Error("the change after the unsyncable one was never applied")
	}
	if e.Mount().Cursor != 2 {
		t.Errorf("cursor = %d, want 2; a skipped-but-handled change must still advance it, "+
			"or the client retries it forever", e.Mount().Cursor)
	}
}

func TestResyncTriggersAFreshWalk(t *testing.T) {
	s := &fakeServer{
		entries: []Entry{{Path: "only.txt", Name: "only.txt", Size: 1, ETag: "e"}},
		feeds: []ChangeFeed{
			{Cursor: 100, ResyncRequired: true},
			{Cursor: 200},
		},
	}
	// Already synced, holding a stale cursor.
	e, vol, _ := newEngineFor(t, s, Mount{Synced: true, Cursor: 7})

	if err := e.syncOnce(context.Background()); err != nil {
		t.Fatal(err)
	}

	var walked bool
	for _, o := range vol.snapshot() {
		if o.kind == "create" && o.path == "only.txt" {
			walked = true
		}
	}
	if !walked {
		t.Error("a resync did not re-walk the tree")
	}
	if e.Mount().Cursor == 7 {
		t.Error("the cursor was left at the stale value after a resync")
	}
}

// A mount rooted at a subfolder must ignore the rest of the space. The journal
// carries every change in the space, not just this mount's subtree.
func TestAPrefixedMountIgnoresChangesOutsideIt(t *testing.T) {
	s := &fakeServer{
		feeds: []ChangeFeed{
			{Cursor: 4, Changes: []Change{
				{Seq: 2, Kind: ChangeCreate, FileID: "f1", Path: "Docs/inside.txt"},
				{Seq: 3, Kind: ChangeCreate, FileID: "f2", Path: "Photos/outside.txt"},
				// The separator case: Docs2 must not be swallowed by a Docs mount.
				{Seq: 4, Kind: ChangeCreate, FileID: "f3", Path: "Docs2/nope.txt"},
			}},
		},
	}
	e, vol, _ := newEngineFor(t, s, Mount{Prefix: "Docs", Synced: true, Cursor: 1})

	if err := e.syncOnce(context.Background()); err != nil {
		t.Fatal(err)
	}

	ops := vol.snapshot()
	if len(ops) != 1 {
		t.Fatalf("applied %d changes, want only the one inside the prefix: %+v", len(ops), ops)
	}
	if ops[0].path != "inside.txt" {
		t.Errorf("applied %q; the path should be relative to the mount root", ops[0].path)
	}
}

// The mount directory is a client-owned container, not a placeholder. A
// malformed historical root row, or deletion of a mounted subfolder, must not
// make a backend delete (or reject deletion of) that container. Descendants are
// journalled separately and still have to be removed.
func TestADeleteOfTheMountContainerIsConsumedWithoutDeletingTheRoot(t *testing.T) {
	s := &fakeServer{
		feeds: []ChangeFeed{{Cursor: 3, Changes: []Change{
			{Seq: 2, Kind: ChangeDelete, Path: "Docs"},
			{Seq: 3, Kind: ChangeDelete, Path: "Docs/file.txt"},
		}}},
	}
	e, vol, _ := newEngineFor(t, s, Mount{Prefix: "Docs", Synced: true, Cursor: 1})

	if err := e.syncOnce(context.Background()); err != nil {
		t.Fatal(err)
	}

	ops := vol.snapshot()
	if len(ops) != 1 || ops[0].kind != "remove" || ops[0].path != "file.txt" {
		t.Fatalf("operations = %+v, want only removal of the descendant", ops)
	}
	if e.Mount().Cursor != 3 {
		t.Errorf("cursor = %d, want 3", e.Mount().Cursor)
	}
}

func TestALegacyEmptyPathDeleteDoesNotWedgeTheJournal(t *testing.T) {
	s := &fakeServer{
		feeds: []ChangeFeed{{Cursor: 2, Changes: []Change{
			{Seq: 2, Kind: ChangeDelete, Path: ""},
		}}},
	}
	e, vol, _ := newEngineFor(t, s, Mount{Synced: true, Cursor: 1})

	if err := e.syncOnce(context.Background()); err != nil {
		t.Fatal(err)
	}
	if ops := vol.snapshot(); len(ops) != 0 {
		t.Fatalf("operations = %+v, want none", ops)
	}
	if e.Mount().Cursor != 2 {
		t.Errorf("cursor = %d, want 2", e.Mount().Cursor)
	}
}

// A newer server may journal a kind this client has never heard of. Guessing
// would diverge silently; the mount must notice instead.
func TestAnUnknownChangeKindIsRefusedRatherThanGuessed(t *testing.T) {
	s := &fakeServer{
		feeds: []ChangeFeed{
			{Cursor: 2, Changes: []Change{{Seq: 2, Kind: "teleport", Path: "x.txt"}}},
		},
	}
	e, _, _ := newEngineFor(t, s, Mount{Synced: true, Cursor: 1})

	err := e.syncOnce(context.Background())
	if !errors.Is(err, ErrUnknownChangeKind) {
		t.Errorf("err = %v, want ErrUnknownChangeKind", err)
	}
	if e.Mount().Cursor != 1 {
		t.Error("the cursor advanced past a change that was not understood")
	}
}

// A revoked token is not a transient failure. Retrying forever hammers the
// server while the user is never told what is wrong.
func TestARejectedCredentialStopsTheLoop(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
		json.NewEncoder(w).Encode(map[string]string{"error": "invalid or expired token"})
	}))
	defer srv.Close()

	c, err := New(srv.URL, "fyd_revoked")
	if err != nil {
		t.Fatal(err)
	}
	e, err := NewEngine(c, Mount{ID: "m", SpaceID: "s", LocalPath: "/tmp/x", Mode: ModeVirtual},
		&fakeVolume{}, &memStore{}, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	e.PollInterval = time.Millisecond

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	runErr := e.Run(ctx)

	if errors.Is(runErr, context.DeadlineExceeded) {
		t.Fatal("the engine retried a rejected credential instead of stopping")
	}
	if !IsUnauthorized(runErr) {
		t.Errorf("err = %v, want an unauthorized error", runErr)
	}
}

// Paging must not sleep between pages. A client catching up after a large
// import would otherwise take one poll interval per thousand changes.
func TestPagingDrainsWithoutWaiting(t *testing.T) {
	s := &fakeServer{
		feeds: []ChangeFeed{
			{Cursor: 0},
			{Cursor: 1, More: true, Changes: []Change{{Seq: 1, Kind: ChangeCreate, Path: "a.txt"}}},
			{Cursor: 2, More: true, Changes: []Change{{Seq: 2, Kind: ChangeCreate, Path: "b.txt"}}},
			{Cursor: 3, Changes: []Change{{Seq: 3, Kind: ChangeCreate, Path: "c.txt"}}},
		},
	}
	e, vol, _ := newEngineFor(t, s, Mount{})
	e.PollInterval = time.Hour // would hang if paging waited

	done := make(chan error, 1)
	go func() { done <- e.syncOnce(context.Background()) }()

	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("syncOnce did not drain the pages; it is waiting between them")
	}

	if n := len(vol.snapshot()); n != 3 {
		t.Errorf("applied %d changes across the pages, want 3", n)
	}
	if e.Mount().Cursor != 3 {
		t.Errorf("cursor = %d, want 3", e.Mount().Cursor)
	}
}

func TestMountPathMapping(t *testing.T) {
	m := Mount{Prefix: "Docs"}
	for _, tt := range []struct {
		remote string
		local  string
		ok     bool
	}{
		{"Docs/a.txt", "a.txt", true},
		{"Docs", "", true},
		{"Docs2/a.txt", "", false},
		{"Photos/a.txt", "", false},
	} {
		got, ok := m.Local(tt.remote)
		if got != tt.local || ok != tt.ok {
			t.Errorf("Local(%q) = %q,%v want %q,%v", tt.remote, got, ok, tt.local, tt.ok)
		}
	}
	if got := m.Remote("a.txt"); got != "Docs/a.txt" {
		t.Errorf("Remote(a.txt) = %q", got)
	}
}

func TestPinResolutionPrefersTheDeepestMatch(t *testing.T) {
	m := Mount{Pins: map[string]string{
		"Work":              "offline",
		"Work/Archive":      "online",
		"Work/Archive/2019": "offline",
	}}
	for path, want := range map[string]string{
		"Work/notes.txt":             "offline",
		"Work/Archive/old.txt":       "online",
		"Work/Archive/2019/keep.txt": "offline",
		"Elsewhere/thing.txt":        "",
	} {
		if got := m.PinFor(path); got != want {
			t.Errorf("PinFor(%q) = %q, want %q", path, got, want)
		}
	}
}

func TestAsConflictReadsTheServersState(t *testing.T) {
	body := `{"error":"changed","path":"a.txt","current":{"path":"a.txt","etag":"e2","size":9},"currentHash":"abc"}`
	err := &APIError{Status: http.StatusPreconditionFailed, Body: []byte(body)}

	c, ok := AsConflict(err)
	if !ok {
		t.Fatal("a 412 was not recognised as a conflict")
	}
	if c.Current == nil || c.Current.ETag != "e2" {
		t.Errorf("conflict did not carry the server's current entry: %+v", c)
	}
	if c.CurrentHash != "abc" {
		t.Errorf("conflict hash = %q", c.CurrentHash)
	}

	// A different status must not be mistaken for one.
	if _, ok := AsConflict(&APIError{Status: http.StatusNotFound}); ok {
		t.Error("a 404 was reported as a conflict")
	}
}

func TestRetryableSeparatesTransientFromPermanent(t *testing.T) {
	for status, want := range map[int]bool{
		http.StatusServiceUnavailable:  true,
		http.StatusTooManyRequests:     true,
		http.StatusInternalServerError: true,
		http.StatusBadRequest:          false,
		http.StatusPreconditionFailed:  false,
		http.StatusNotFound:            false,
	} {
		e := &APIError{Status: status}
		if got := e.Retryable(); got != want {
			t.Errorf("status %d: Retryable() = %v, want %v", status, got, want)
		}
	}
}

func TestNewRejectsAnAccountPassword(t *testing.T) {
	if _, err := New("https://example.com", "hunter2"); err == nil {
		t.Error("a value that is not an app token was accepted")
	}
	if !strings.Contains(mustErr(t, "https://example.com", ""), "app token") {
		t.Error("the error does not say what kind of credential is expected")
	}
}

func mustErr(t *testing.T, base, tok string) string {
	t.Helper()
	_, err := New(base, tok)
	if err == nil {
		t.Fatal("expected an error")
	}
	return err.Error()
}

// The server reports this client's own rename back through the journal. When
// nothing exists locally under either name, the rename becomes a create
// rather than an error that blocks the mount.
func TestARenameWithNothingLocalBecomesACreate(t *testing.T) {
	s := &fakeServer{feeds: []ChangeFeed{
		{Cursor: 1},
		{Cursor: 2, Changes: []Change{{Seq: 2, Kind: ChangeRename, FileID: "f1",
			OldPath: "old.txt", Path: "new.txt", Size: 10, ETag: "e"}}},
	}}
	e, vol, _ := newEngineFor(t, s, Mount{})
	created := false
	e.volume = &renameMissingVolume{fakeVolume: vol, onCreate: func() { created = true }}
	if err := e.syncOnce(context.Background()); err != nil {
		t.Fatal(err)
	}
	if !created {
		t.Fatal("a rename with nothing local was not turned into a create")
	}
	if e.Mount().Cursor != 2 {
		t.Errorf("cursor = %d, want 2", e.Mount().Cursor)
	}
}

type renameMissingVolume struct {
	*fakeVolume
	onCreate func()
}

func (r *renameMissingVolume) RenamePlaceholder(context.Context, string, string, string) error {
	return fmt.Errorf("%w: old.txt", vfs.ErrNotFound)
}
func (r *renameMissingVolume) CreatePlaceholder(context.Context, vfs.Item) error {
	r.onCreate()
	return nil
}

// A change that keeps failing for a local reason must not hold the mount
// hostage: after maxApplyAttempts cycles it is skipped, the user is told,
// and the changes after it are applied.
func TestAChangeThatKeepsFailingIsSkippedAndReported(t *testing.T) {
	page := ChangeFeed{Cursor: 9, Changes: []Change{
		{Seq: 6, Kind: ChangeCreate, FileID: "f1", Path: "ok.txt"},
		{Seq: 7, Kind: ChangeCreate, FileID: "f2", Path: "boom.txt"},
		{Seq: 8, Kind: ChangeCreate, FileID: "f3", Path: "after.txt"},
	}}
	feeds := []ChangeFeed{{Cursor: 5}}
	for i := 0; i < maxApplyAttempts; i++ {
		feeds = append(feeds, page)
	}
	s := &fakeServer{feeds: feeds}
	e, vol, _ := newEngineFor(t, s, Mount{})
	vol.failOn = "boom.txt"
	var issues []Issue
	e.OnIssue = func(i Issue) { issues = append(issues, i) }

	for i := 1; i < maxApplyAttempts; i++ {
		if err := e.syncOnce(context.Background()); err == nil {
			t.Fatalf("cycle %d: a failing change was reported as success", i)
		}
		if e.Mount().Cursor != 5 || len(issues) != 0 {
			t.Fatalf("cycle %d: skipped too early (cursor %d, issues %v)", i, e.Mount().Cursor, issues)
		}
	}
	if err := e.syncOnce(context.Background()); err != nil {
		t.Fatalf("final cycle: %v", err)
	}
	if e.Mount().Cursor != 9 {
		t.Errorf("cursor = %d, want 9 after skipping", e.Mount().Cursor)
	}
	if len(issues) != 1 || issues[0].Kind != "skipped" || issues[0].Path != "boom.txt" {
		t.Fatalf("issues = %+v, want one skipped boom.txt", issues)
	}
	var after bool
	for _, o := range vol.snapshot() {
		after = after || o.path == "after.txt"
	}
	if !after {
		t.Error("the change after the skipped one was never applied")
	}
}

// A server or network failure is never skipped, however long it lasts:
// skipping a change because the server was down would leave the folder
// quietly different from it.
func TestATransientFailureIsNeverSkipped(t *testing.T) {
	page := ChangeFeed{Cursor: 9, Changes: []Change{{Seq: 6, Kind: ChangeCreate, FileID: "f2", Path: "boom.txt"}}}
	feeds := []ChangeFeed{{Cursor: 5}}
	for i := 0; i < maxApplyAttempts+2; i++ {
		feeds = append(feeds, page)
	}
	s := &fakeServer{feeds: feeds}
	e, vol, _ := newEngineFor(t, s, Mount{})
	vol.failOn = "boom.txt"
	vol.failWith = &APIError{Status: http.StatusServiceUnavailable, Method: "GET", Path: "/x"}
	e.OnIssue = func(i Issue) { t.Errorf("reported %+v for a transient failure", i) }

	for i := 0; i < maxApplyAttempts+2; i++ {
		if err := e.syncOnce(context.Background()); err == nil {
			t.Fatalf("cycle %d: a failing change was reported as success", i)
		}
	}
	if e.Mount().Cursor != 5 {
		t.Errorf("cursor = %d; a transient failure was skipped", e.Mount().Cursor)
	}
}
