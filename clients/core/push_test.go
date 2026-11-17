package core

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/greenlogles/fileyard/clients/vfs"
)

// The upload direction, against a server that behaves like the real one on the
// parts that matter: If-Match is honoured, a refused write carries the server's
// current state and content hash, and a fork writes beside rather than over.

// --- a local tree the engine can push from ----------------------------------

type fakeTree struct {
	fakeVolume

	mu      sync.Mutex
	files   map[string]string
	changes []vfs.LocalChange
	scanned int
	marked  map[string]vfs.Item
	forgot  []string
	// scanErr makes the scan itself fail, as an unplugged drive does.
	scanErr error
	// failWith is what a download of a given path refuses with, standing in for
	// a file the user has edited underneath the client.
	failWith map[string]error
}

func newTree() *fakeTree {
	return &fakeTree{files: map[string]string{}, marked: map[string]vfs.Item{}}
}

// UpdatePlaceholder refuses the paths in failWith, the way the disk backend
// refuses to overwrite a file with local edits. Overwrite ignores failWith,
// because that is the whole point of it being a separate call.
func (f *fakeTree) UpdatePlaceholder(ctx context.Context, i vfs.Item) error {
	f.mu.Lock()
	err := f.failWith[i.Path]
	f.mu.Unlock()
	if err != nil {
		return err
	}
	return f.fakeVolume.UpdatePlaceholder(ctx, i)
}

func (f *fakeTree) CreatePlaceholder(ctx context.Context, i vfs.Item) error {
	f.mu.Lock()
	err := f.failWith[i.Path]
	f.mu.Unlock()
	if err != nil {
		return err
	}
	return f.fakeVolume.CreatePlaceholder(ctx, i)
}

func (f *fakeTree) ScanLocal(context.Context) ([]vfs.LocalChange, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.scanned++
	if f.scanErr != nil {
		return nil, f.scanErr
	}
	if f.scanned > 1 {
		// One report only: the engine marks what it uploaded, and a second scan
		// of a settled tree finds nothing.
		return nil, nil
	}
	return f.changes, nil
}

func (f *fakeTree) OpenLocal(_ context.Context, p string) (io.ReadCloser, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	body, ok := f.files[p]
	if !ok {
		return nil, vfs.ErrNotFound
	}
	return io.NopCloser(strings.NewReader(body)), nil
}

func (f *fakeTree) MarkSynced(_ context.Context, item vfs.Item) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.marked[item.Path] = item
	return nil
}

func (f *fakeTree) Forget(_ context.Context, p string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.forgot = append(f.forgot, p)
	return nil
}

// Overwrite records the same op an ordinary download would, since the tests
// care that the server's copy came down, not by which door.
func (f *fakeTree) Overwrite(ctx context.Context, item vfs.Item) error {
	return f.fakeVolume.UpdatePlaceholder(ctx, item)
}

// The engine reaches the upload path only through this interface, so a missing
// method is a client that silently syncs nothing. Checked here and in diskfs.
var _ vfs.LocalTree = (*fakeTree)(nil)

func (f *fakeTree) markedItem(p string) (vfs.Item, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	i, ok := f.marked[p]
	return i, ok
}

// --- a server with files in it ----------------------------------------------

type spaceServer struct {
	mu    sync.Mutex
	files map[string]string // path -> content
	dirs  map[string]bool
	// writes records every accepted upload, with the If-Match it carried.
	writes []write
	// deleted records paths sent to the trash.
	deleted []string
	// unauthorized makes every call fail the way a revoked token does.
	unauthorized bool
	// downloads counts file downloads; peak is the most served at once, each
	// held for downloadDelay so that overlapping ones can be seen.
	downloads     atomic.Int32
	inflight      atomic.Int32
	peak          atomic.Int32
	downloadDelay time.Duration
	// gone lists files that are listed but whose download is refused.
	gone map[string]bool
}

// download is served without holding mu for the whole request, unlike every
// other route, so concurrent downloads actually overlap.
func (s *spaceServer) download(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	p := r.URL.Query().Get("path")
	body, ok := s.files[p]
	ok = ok && !s.gone[p]
	s.mu.Unlock()
	if !ok {
		w.WriteHeader(http.StatusNotFound)
		json.NewEncoder(w).Encode(map[string]string{"error": "not found"})
		return
	}
	s.downloads.Add(1)
	n := s.inflight.Add(1)
	defer s.inflight.Add(-1)
	for {
		old := s.peak.Load()
		if n <= old || s.peak.CompareAndSwap(old, n) {
			break
		}
	}
	time.Sleep(s.downloadDelay)
	io.WriteString(w, body)
}

type write struct {
	path    string
	ifMatch string
	fork    bool
	body    string
}

func hashOf(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}

func etagOf(s string) string { return "etag-" + hashOf(s)[:8] }

func (s *spaceServer) entry(p string) Entry {
	return Entry{Path: p, Name: p, Size: int64(len(s.files[p])), ETag: etagOf(s.files[p])}
}

func (s *spaceServer) start(t *testing.T) *Client {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/file") {
			s.download(w, r)
			return
		}
		s.mu.Lock()
		defer s.mu.Unlock()
		if s.unauthorized {
			w.WriteHeader(http.StatusUnauthorized)
			json.NewEncoder(w).Encode(map[string]string{"error": "token revoked"})
			return
		}
		p := r.URL.Query().Get("path")

		switch {
		case strings.HasSuffix(r.URL.Path, "/changes"):
			json.NewEncoder(w).Encode(ChangeFeed{Cursor: 1, Changes: []Change{}})

		case strings.HasSuffix(r.URL.Path, "/files"):
			out := Page{Entries: []Entry{}}
			for path := range s.files {
				if parentOf(path) == p {
					out.Entries = append(out.Entries, s.entry(path))
				}
			}
			json.NewEncoder(w).Encode(out)

		case strings.HasSuffix(r.URL.Path, "/hash"):
			body, ok := s.files[p]
			if !ok {
				w.WriteHeader(http.StatusNotFound)
				json.NewEncoder(w).Encode(map[string]string{"error": "not found"})
				return
			}
			json.NewEncoder(w).Encode(map[string]string{"hash": hashOf(body)})

		case strings.HasSuffix(r.URL.Path, "/folder"):
			dir := r.URL.Query().Get("path")
			if dir == "" {
				w.WriteHeader(http.StatusBadRequest)
				json.NewEncoder(w).Encode(map[string]string{"error": "folder path is required"})
				return
			}
			if s.dirs[dir] {
				w.WriteHeader(http.StatusConflict)
				json.NewEncoder(w).Encode(map[string]string{"error": "already exists"})
				return
			}
			s.dirs[dir] = true
			json.NewEncoder(w).Encode(Entry{Path: dir, IsDir: true})

		case r.Method == http.MethodPut && strings.HasSuffix(r.URL.Path, "/file"):
			body, _ := io.ReadAll(r.Body)
			ifMatch := strings.Trim(r.Header.Get("If-Match"), `"`)
			fork := r.URL.Query().Get("onConflict") == "fork"

			if fork {
				forked := p + " (conflicted copy)"
				s.files[forked] = string(body)
				s.writes = append(s.writes, write{path: forked, fork: true, body: string(body)})
				json.NewEncoder(w).Encode(s.entry(forked))
				return
			}
			if ifMatch != "" {
				current, exists := s.files[p]
				if !exists || etagOf(current) != ifMatch {
					// The shape the real server sends: what it holds now, and
					// the hash of it, so one round trip is enough to decide.
					w.WriteHeader(http.StatusPreconditionFailed)
					out := map[string]any{"error": "the file changed", "path": p}
					if exists {
						out["current"] = s.entry(p)
						out["currentHash"] = hashOf(current)
					} else {
						out["deleted"] = true
					}
					json.NewEncoder(w).Encode(out)
					return
				}
			}
			s.files[p] = string(body)
			s.writes = append(s.writes, write{path: p, ifMatch: ifMatch, body: string(body)})
			json.NewEncoder(w).Encode(s.entry(p))

		case r.Method == http.MethodDelete && strings.HasSuffix(r.URL.Path, "/file"):
			current, ok := s.files[p]
			if !ok {
				w.WriteHeader(http.StatusNotFound)
				json.NewEncoder(w).Encode(map[string]string{"error": "not found"})
				return
			}
			ifMatch := strings.Trim(r.Header.Get("If-Match"), `"`)
			if ifMatch != "" && ifMatch != etagOf(current) {
				w.WriteHeader(http.StatusPreconditionFailed)
				json.NewEncoder(w).Encode(map[string]any{
					"error": "the file changed", "path": p, "current": s.entry(p),
				})
				return
			}
			delete(s.files, p)
			s.deleted = append(s.deleted, p)
			json.NewEncoder(w).Encode(map[string]bool{"ok": true})

		default:
			w.WriteHeader(http.StatusNotFound)
			json.NewEncoder(w).Encode(map[string]string{"error": "no route: " + r.URL.Path})
		}
	}))
	t.Cleanup(srv.Close)

	c, err := New(srv.URL, "fyd_test", WithDevice("laptop"))
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func pushEngine(t *testing.T, s *spaceServer, tree *fakeTree, m Mount) *Engine {
	t.Helper()
	if s.files == nil {
		s.files = map[string]string{}
	}
	if s.dirs == nil {
		s.dirs = map[string]bool{}
	}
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
		m.Mode = ModeSync
	}
	m.Synced = true
	e, err := NewEngine(s.start(t), m, tree, &memStore{}, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	return e
}

// --- tests ------------------------------------------------------------------

func TestANewLocalFileIsUploaded(t *testing.T) {
	s := &spaceServer{}
	tree := newTree()
	tree.files["notes.txt"] = "mine"
	tree.changes = []vfs.LocalChange{{Kind: vfs.LocalCreate, Path: "notes.txt"}}

	e := pushEngine(t, s, tree, Mount{})
	if err := e.pushOnce(context.Background()); err != nil {
		t.Fatal(err)
	}

	if got := s.files["notes.txt"]; got != "mine" {
		t.Errorf("the server holds %q, want %q", got, "mine")
	}
	item, ok := tree.markedItem("notes.txt")
	if !ok {
		t.Fatal("the upload was not recorded; the next scan would upload it again")
	}
	if item.ETag == "" {
		t.Error("nothing was recorded to make the next write conditional on")
	}
}

// A mount rooted at a subfolder writes inside it, not at the top of the space.
func TestAnUploadHonoursTheMountPrefix(t *testing.T) {
	s := &spaceServer{}
	tree := newTree()
	tree.files["a.txt"] = "mine"
	tree.changes = []vfs.LocalChange{{Kind: vfs.LocalCreate, Path: "a.txt"}}

	e := pushEngine(t, s, tree, Mount{Prefix: "Work/Reports"})
	if err := e.pushOnce(context.Background()); err != nil {
		t.Fatal(err)
	}
	if _, ok := s.files["Work/Reports/a.txt"]; !ok {
		t.Errorf("uploaded to the wrong place: %v", s.files)
	}
}

// An edit to a tracked file carries If-Match. Without it the write is
// unconditional and silently clobbers whatever the server has.
func TestAnEditIsConditional(t *testing.T) {
	s := &spaceServer{files: map[string]string{"notes.txt": "server"}}
	tree := newTree()
	tree.files["notes.txt"] = "edited"
	tree.changes = []vfs.LocalChange{{
		Kind: vfs.LocalModify, Path: "notes.txt", ETag: etagOf("server"),
	}}

	e := pushEngine(t, s, tree, Mount{})
	if err := e.pushOnce(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(s.writes) != 1 {
		t.Fatalf("writes = %+v", s.writes)
	}
	if s.writes[0].ifMatch == "" {
		t.Error("the edit was written unconditionally")
	}
	if s.files["notes.txt"] != "edited" {
		t.Errorf("the server holds %q", s.files["notes.txt"])
	}
}

// Both sides changed to the same bytes. There is nothing to resolve, and the
// point of the 412 carrying a hash is that finding this out costs no transfer.
func TestIdenticalContentIsSettledWithoutAFork(t *testing.T) {
	s := &spaceServer{files: map[string]string{"notes.txt": "same"}}
	tree := newTree()
	tree.files["notes.txt"] = "same"
	tree.changes = []vfs.LocalChange{{
		Kind: vfs.LocalModify, Path: "notes.txt", ETag: "etag-stale",
	}}

	e := pushEngine(t, s, tree, Mount{})
	if err := e.pushOnce(context.Background()); err != nil {
		t.Fatal(err)
	}

	for _, w := range s.writes {
		if w.fork {
			t.Error("forked two copies of a file whose contents are identical")
		}
	}
	if len(s.files) != 1 {
		t.Errorf("the space gained a file: %v", s.files)
	}
	item, ok := tree.markedItem("notes.txt")
	if !ok || item.ETag != etagOf("same") {
		t.Errorf("marked %+v; the stale validator was not replaced", item)
	}
}

// Genuinely divergent content: both versions survive, and the server's copy
// comes down over the local file so every machine ends up the same.
func TestADivergentEditIsForkedAndTheServerCopyIsDownloaded(t *testing.T) {
	s := &spaceServer{files: map[string]string{"notes.txt": "theirs"}}
	tree := newTree()
	tree.files["notes.txt"] = "mine"
	tree.changes = []vfs.LocalChange{{
		Kind: vfs.LocalModify, Path: "notes.txt", ETag: "etag-stale",
	}}

	e := pushEngine(t, s, tree, Mount{})
	if err := e.pushOnce(context.Background()); err != nil {
		t.Fatal(err)
	}

	forked, ok := s.files["notes.txt (conflicted copy)"]
	if !ok {
		t.Fatalf("the local version was not kept: %v", s.files)
	}
	if forked != "mine" {
		t.Errorf("the conflicted copy holds %q, want the local version", forked)
	}
	if s.files["notes.txt"] != "theirs" {
		t.Errorf("the server's version was overwritten: %q", s.files["notes.txt"])
	}

	var updated bool
	for _, o := range tree.snapshot() {
		if o.kind == "update" && o.path == "notes.txt" {
			updated = true
		}
	}
	if !updated {
		t.Error("the server's version was not downloaded over the local file; " +
			"this machine would keep offering its own copy forever")
	}
}

// The server no longer has the file. The user's edit is the thing that would be
// lost forever; the delete is recoverable from the trash by whoever made it.
func TestAnEditToADeletedFileRestoresIt(t *testing.T) {
	s := &spaceServer{}
	tree := newTree()
	tree.files["notes.txt"] = "still mine"
	tree.changes = []vfs.LocalChange{{
		Kind: vfs.LocalModify, Path: "notes.txt", ETag: "etag-stale",
	}}

	e := pushEngine(t, s, tree, Mount{})
	if err := e.pushOnce(context.Background()); err != nil {
		t.Fatal(err)
	}
	if s.files["notes.txt"] != "still mine" {
		t.Errorf("the edit was dropped: %v", s.files)
	}
}

// Re-attaching a folder to the space it came from produces a tree of files that
// are identical on both sides. Forking every one of them would be a disaster
// dressed up as caution.
func TestAnIdenticalUntrackedFileIsAdoptedWithoutUploading(t *testing.T) {
	s := &spaceServer{files: map[string]string{"notes.txt": "same"}}
	tree := newTree()
	tree.files["notes.txt"] = "same"
	tree.changes = []vfs.LocalChange{{Kind: vfs.LocalCreate, Path: "notes.txt"}}

	e := pushEngine(t, s, tree, Mount{})
	if err := e.pushOnce(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(s.writes) != 0 {
		t.Errorf("re-uploaded a file the server already had: %+v", s.writes)
	}
	if item, ok := tree.markedItem("notes.txt"); !ok || item.ETag != etagOf("same") {
		t.Errorf("the file was not adopted: %+v", item)
	}
}

// An untracked local file whose content differs from the server's is a real
// conflict, and both copies are kept.
func TestADifferentUntrackedFileIsForked(t *testing.T) {
	s := &spaceServer{files: map[string]string{"notes.txt": "theirs"}}
	tree := newTree()
	tree.files["notes.txt"] = "mine"
	tree.changes = []vfs.LocalChange{{Kind: vfs.LocalCreate, Path: "notes.txt"}}

	e := pushEngine(t, s, tree, Mount{})
	if err := e.pushOnce(context.Background()); err != nil {
		t.Fatal(err)
	}
	if s.files["notes.txt"] != "theirs" {
		t.Errorf("the server's copy was overwritten: %q", s.files["notes.txt"])
	}
	if _, ok := s.files["notes.txt (conflicted copy)"]; !ok {
		t.Errorf("the local copy was thrown away: %v", s.files)
	}
}

func TestALocalDeleteIsCarriedToTheServer(t *testing.T) {
	s := &spaceServer{files: map[string]string{"gone.txt": "x"}}
	tree := newTree()
	tree.changes = []vfs.LocalChange{{Kind: vfs.LocalDelete, Path: "gone.txt", ETag: etagOf("x")}}

	e := pushEngine(t, s, tree, Mount{})
	if err := e.pushOnce(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(s.deleted) != 1 || s.deleted[0] != "gone.txt" {
		t.Errorf("deleted = %v", s.deleted)
	}
	if len(tree.forgot) != 1 || tree.forgot[0] != "gone.txt" {
		t.Errorf("the path is still tracked: %v", tree.forgot)
	}
}

func TestALocalDeleteDoesNotEraseANewerServerEdit(t *testing.T) {
	s := &spaceServer{files: map[string]string{"notes.txt": "new server contents"}}
	tree := newTree()
	tree.changes = []vfs.LocalChange{{
		Kind: vfs.LocalDelete, Path: "notes.txt", ETag: etagOf("old contents"),
	}}

	e := pushEngine(t, s, tree, Mount{})
	if err := e.pushOnce(context.Background()); err == nil {
		t.Fatal("stale delete was reported as successful")
	}
	if got := s.files["notes.txt"]; got != "new server contents" {
		t.Fatalf("new server edit was deleted: %q", got)
	}
	if len(tree.forgot) != 0 {
		t.Fatalf("stale delete was forgotten locally: %v", tree.forgot)
	}
}

func TestALocalDeleteInAPrefixedMountStaysWithinTheSelectedFolder(t *testing.T) {
	s := &spaceServer{files: map[string]string{
		"Work/Reports/gone.txt": "x",
		"Work/Private/keep.txt": "y",
	}}
	tree := newTree()
	tree.changes = []vfs.LocalChange{{Kind: vfs.LocalDelete, Path: "gone.txt", ETag: etagOf("x")}}

	e := pushEngine(t, s, tree, Mount{Prefix: "Work/Reports"})
	if err := e.pushOnce(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(s.deleted) != 1 || s.deleted[0] != "Work/Reports/gone.txt" {
		t.Errorf("deleted = %v, want only the item under the selected folder", s.deleted)
	}
	if _, exists := s.files["Work/Private/keep.txt"]; !exists {
		t.Error("a delete in the selected folder touched another part of the space")
	}
}

// A folder that already exists on the server is not an error. Two machines
// creating the same tree is the ordinary case.
func TestAFolderThatAlreadyExistsIsNotAFailure(t *testing.T) {
	s := &spaceServer{dirs: map[string]bool{"Photos": true}}
	tree := newTree()
	tree.changes = []vfs.LocalChange{{Kind: vfs.LocalCreate, Path: "Photos", IsDir: true}}

	e := pushEngine(t, s, tree, Mount{})
	if err := e.pushOnce(context.Background()); err != nil {
		t.Fatalf("an existing folder was reported as a failure: %v", err)
	}
	if _, ok := tree.markedItem("Photos"); !ok {
		t.Error("the folder was not recorded, so it would be offered again every cycle")
	}
}

// One file that cannot be uploaded must not stop the others, and must not be
// marked synced -- it has to be tried again.
func TestOneBadFileDoesNotStopTheRest(t *testing.T) {
	s := &spaceServer{}
	tree := newTree()
	tree.files["good.txt"] = "fine"
	tree.changes = []vfs.LocalChange{
		{Kind: vfs.LocalCreate, Path: "missing.txt"}, // not in tree.files: unreadable
		{Kind: vfs.LocalCreate, Path: "good.txt"},
	}

	e := pushEngine(t, s, tree, Mount{})
	err := e.pushOnce(context.Background())
	if err == nil {
		t.Fatal("the failure was swallowed; the UI would show a healthy client")
	}
	if s.files["good.txt"] != "fine" {
		t.Error("the second file was not uploaded")
	}
	if _, ok := tree.markedItem("missing.txt"); ok {
		t.Error("a file that failed was marked synced and would never be retried")
	}
}

// A revoked token is not a per-file problem. Walking the whole tree to collect
// the same rejection helps nobody and hammers the server.
func TestARevokedTokenStopsTheCycleImmediately(t *testing.T) {
	s := &spaceServer{unauthorized: true}
	tree := newTree()
	tree.files["a.txt"] = "a"
	tree.files["b.txt"] = "b"
	tree.changes = []vfs.LocalChange{
		{Kind: vfs.LocalCreate, Path: "a.txt"},
		{Kind: vfs.LocalCreate, Path: "b.txt"},
	}

	e := pushEngine(t, s, tree, Mount{})
	err := e.pushOnce(context.Background())
	if !IsUnauthorized(err) {
		t.Fatalf("err = %v, want an unauthorized error", err)
	}
}

// A backend that cannot scan -- an unplugged drive -- must surface that rather
// than have the engine invent a conclusion from an empty result.
func TestAFailedScanIsReported(t *testing.T) {
	s := &spaceServer{}
	tree := newTree()
	tree.scanErr = errors.New("the sync folder is not there")

	e := pushEngine(t, s, tree, Mount{})
	if err := e.pushOnce(context.Background()); err == nil {
		t.Fatal("a failed scan was reported as a successful cycle")
	}
	if len(s.writes) != 0 || len(s.deleted) != 0 {
		t.Error("a failed scan still changed the server")
	}
}

// A placeholder backend has no ScanLocal, and pushing must simply do nothing
// rather than fail every cycle.
func TestAVolumeWithoutALocalTreeIsSkipped(t *testing.T) {
	s := &spaceServer{}
	e := pushEngine(t, s, nil, Mount{})
	e.volume = &fakeVolume{}
	if err := e.pushOnce(context.Background()); err != nil {
		t.Fatalf("pushing against a placeholder backend failed: %v", err)
	}
}

// The case that only a run against a real server found: the pull direction
// reaches a changed file first, because it runs first. Downloading over the
// user's edit destroys it silently -- nothing anywhere records that there was
// an edit -- which is the exact failure this client exists not to have.
func TestAPulledChangeDoesNotOverwriteALocalEdit(t *testing.T) {
	s := &spaceServer{files: map[string]string{"notes.txt": "theirs"}}
	tree := newTree()
	tree.files["notes.txt"] = "mine"
	// What the backend reports when the file on disk is not the one it wrote.
	tree.failWith = map[string]error{"notes.txt": vfs.ErrLocallyModified}

	e := pushEngine(t, s, tree, Mount{})
	err := e.apply(context.Background(), Change{
		Kind: ChangeUpdate, Path: "notes.txt", ETag: etagOf("theirs"), Size: 6,
	})
	if err != nil {
		t.Fatalf("apply: %v", err)
	}

	forked, ok := s.files["notes.txt (conflicted copy)"]
	if !ok {
		t.Fatalf("the local edit was destroyed by the download: %v", s.files)
	}
	if forked != "mine" {
		t.Errorf("the conflicted copy holds %q, want the local version", forked)
	}
	if s.files["notes.txt"] != "theirs" {
		t.Errorf("the server's copy changed: %q", s.files["notes.txt"])
	}
}

// ...and when both sides ended up with the same bytes there is nothing to
// resolve. Forking here would litter the space with duplicates of files nobody
// edited twice.
func TestAPulledChangeMatchingTheLocalFileIsSettledQuietly(t *testing.T) {
	s := &spaceServer{files: map[string]string{"notes.txt": "same"}}
	tree := newTree()
	tree.files["notes.txt"] = "same"
	tree.failWith = map[string]error{"notes.txt": vfs.ErrLocallyModified}

	e := pushEngine(t, s, tree, Mount{})
	if err := e.apply(context.Background(), Change{
		Kind: ChangeUpdate, Path: "notes.txt", ETag: etagOf("same"),
	}); err != nil {
		t.Fatal(err)
	}
	if len(s.files) != 1 {
		t.Errorf("a conflicted copy was made of an identical file: %v", s.files)
	}
	if _, ok := tree.markedItem("notes.txt"); !ok {
		t.Error("nothing was recorded, so this would repeat every cycle")
	}
}
