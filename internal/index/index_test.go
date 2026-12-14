package index

import (
	"context"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/greenlogles/fileyard/internal/auth"
	"github.com/greenlogles/fileyard/internal/dbtest"
	"github.com/greenlogles/fileyard/internal/space"
	"github.com/greenlogles/fileyard/internal/storage"
)

type fixture struct {
	scanner *Scanner
	spaces  *space.Service
	backend *storage.Local
	spaceID string
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	ctx := context.Background()
	dir := t.TempDir()

	d := dbtest.Open(t)

	as := auth.NewService(d)
	user, err := as.CreateUser(ctx, "alice@example.com", "password123", "Alice", false)
	if err != nil {
		t.Fatal(err)
	}

	spaces := space.NewService(d, filepath.Join(dir, "spaces"))
	sp, err := spaces.Create(ctx, "Alice", user.ID, true)
	if err != nil {
		t.Fatal(err)
	}
	backend, err := spaces.Backend(ctx, sp.ID)
	if err != nil {
		t.Fatal(err)
	}

	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	// These tests scan a real tree on purpose, so the fixture keeps the
	// concrete backend rather than the interface.
	local, ok := backend.(*storage.Local)
	if !ok {
		t.Fatalf("expected a filesystem-backed space, got %T", backend)
	}
	return &fixture{
		scanner: NewScanner(d, spaces, log),
		spaces:  spaces,
		backend: local,
		spaceID: sp.ID,
	}
}

func (f *fixture) write(t *testing.T, path, body string) {
	t.Helper()
	w, err := f.backend.Create(context.Background(), path)
	if err != nil {
		t.Fatalf("create %q: %v", path, err)
	}
	if _, err := io.WriteString(w, body); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
}

func (f *fixture) paths(t *testing.T) map[string]bool {
	t.Helper()
	rows, err := f.scanner.db.QueryContext(context.Background(),
		`SELECT path FROM files WHERE space_id = ?`, f.spaceID)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	out := map[string]bool{}
	for rows.Next() {
		var p string
		rows.Scan(&p)
		out[p] = true
	}
	return out
}

// The scan is what makes "disk is the source of truth" real: files arriving by
// rsync or mv, with the app never told, must show up.
func TestScanPicksUpOutOfBandFiles(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t)

	// Write directly to disk, bypassing the app entirely.
	root := f.backend.Root()
	if err := os.MkdirAll(filepath.Join(root, "Photos", "2026"), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "Photos", "2026", "img.jpg"), []byte("jpeg"), 0o640); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "notes.txt"), []byte("hello"), 0o640); err != nil {
		t.Fatal(err)
	}

	res, err := f.scanner.ScanSpace(ctx, f.spaceID)
	if err != nil {
		t.Fatal(err)
	}
	if res.Added != 4 { // Photos, Photos/2026, the jpg, notes.txt
		t.Errorf("scan added %d entries, want 4", res.Added)
	}

	got := f.paths(t)
	for _, want := range []string{"Photos", "Photos/2026", "Photos/2026/img.jpg", "notes.txt"} {
		if !got[want] {
			t.Errorf("scan missed %q", want)
		}
	}
}

func TestScanRemovesDeletedFiles(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t)

	f.write(t, "keep.txt", "x")
	f.write(t, "gone.txt", "y")
	if _, err := f.scanner.ScanSpace(ctx, f.spaceID); err != nil {
		t.Fatal(err)
	}

	// Delete behind the app's back.
	if err := os.Remove(filepath.Join(f.backend.Root(), "gone.txt")); err != nil {
		t.Fatal(err)
	}

	res, err := f.scanner.ScanSpace(ctx, f.spaceID)
	if err != nil {
		t.Fatal(err)
	}
	if res.Removed != 1 {
		t.Errorf("scan removed %d entries, want 1", res.Removed)
	}
	got := f.paths(t)
	if got["gone.txt"] {
		t.Error("deleted file is still indexed")
	}
	if !got["keep.txt"] {
		t.Error("scan removed a file that still exists")
	}
}

func TestRescanIsIdempotent(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t)
	f.write(t, "a/b/c.txt", "x")

	if _, err := f.scanner.ScanSpace(ctx, f.spaceID); err != nil {
		t.Fatal(err)
	}
	res, err := f.scanner.ScanSpace(ctx, f.spaceID)
	if err != nil {
		t.Fatal(err)
	}
	if res.Added != 0 || res.Updated != 0 || res.Removed != 0 {
		t.Errorf("unchanged rescan reported +%d ~%d -%d, want all zero",
			res.Added, res.Updated, res.Removed)
	}
}

func TestScanNoticesModification(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t)
	f.write(t, "doc.txt", "short")
	if _, err := f.scanner.ScanSpace(ctx, f.spaceID); err != nil {
		t.Fatal(err)
	}

	f.write(t, "doc.txt", "much longer content than before")
	res, err := f.scanner.ScanSpace(ctx, f.spaceID)
	if err != nil {
		t.Fatal(err)
	}
	if res.Updated != 1 {
		t.Errorf("scan updated %d entries, want 1", res.Updated)
	}

	e, err := f.scanner.Get(ctx, f.spaceID, "doc.txt")
	if err != nil {
		t.Fatal(err)
	}
	if e.Size != int64(len("much longer content than before")) {
		t.Errorf("indexed size = %d, stale", e.Size)
	}
}

func TestScanSkipsSidecar(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t)
	f.write(t, "real.txt", "x")

	// Plant files where trash and thumbnails will live.
	sidecar := filepath.Join(f.backend.Root(), ".yf", "trash")
	os.MkdirAll(sidecar, 0o750)
	os.WriteFile(filepath.Join(sidecar, "deleted.txt"), []byte("x"), 0o640)

	if _, err := f.scanner.ScanSpace(ctx, f.spaceID); err != nil {
		t.Fatal(err)
	}
	for p := range f.paths(t) {
		if len(p) >= 3 && p[:3] == ".yf" {
			t.Errorf("scan indexed a sidecar path: %q", p)
		}
	}
}

// A dataset with snapdir=visible lists .zfs like any folder, at its own root
// and at the root of every dataset nested beneath it.
func TestScanSkipsSnapshotDirs(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t)
	f.write(t, "real.txt", "x")
	f.write(t, "nested/b.txt", "x")
	// Planted directly: the backend refuses these paths, as it should.
	for _, rel := range []string{".zfs/snapshot/daily/real.txt", "nested/.zfs/snapshot/daily/b.txt"} {
		full := filepath.Join(f.backend.Root(), filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(full), 0o750); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte("old"), 0o640); err != nil {
			t.Fatal(err)
		}
	}

	if _, err := f.scanner.ScanSpace(ctx, f.spaceID); err != nil {
		t.Fatal(err)
	}
	got := f.paths(t)
	for p := range got {
		if strings.Contains("/"+p+"/", "/.zfs/") {
			t.Errorf("scan indexed a snapshot path: %q", p)
		}
	}
	for _, want := range []string{"real.txt", "nested", "nested/b.txt"} {
		if _, ok := got[want]; !ok {
			t.Errorf("scan missed %q", want)
		}
	}
}

func TestSearch(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t)

	f.write(t, "Documents/tax return 2026.pdf", "x")
	f.write(t, "Photos/café menu.jpg", "x")
	f.write(t, "Photos/holiday.jpg", "x")
	if _, err := f.scanner.ScanSpace(ctx, f.spaceID); err != nil {
		t.Fatal(err)
	}

	spaces := []string{f.spaceID}
	tests := []struct {
		query   string
		wantMin int
		desc    string
	}{
		{"tax", 1, "plain term"},
		{"ret", 1, "prefix match for type-ahead"},
		{"cafe", 1, "unaccented query finds accented name"},
		{"café", 1, "accented query"},
		{"jpg", 2, "extension via the path column"},
		{"nonexistentterm", 0, "no match"},
	}
	for _, tt := range tests {
		hits, err := f.scanner.Search(ctx, spaces, tt.query, 50)
		if err != nil {
			t.Errorf("%s: search(%q) errored: %v", tt.desc, tt.query, err)
			continue
		}
		if len(hits) < tt.wantMin {
			t.Errorf("%s: search(%q) returned %d hits, want at least %d",
				tt.desc, tt.query, len(hits), tt.wantMin)
		}
		if tt.wantMin == 0 && len(hits) != 0 {
			t.Errorf("%s: search(%q) returned %d hits, want none", tt.desc, tt.query, len(hits))
		}
	}
}

// A search must never reach into a space the caller cannot see. Passing no
// spaces returns nothing rather than everything.
func TestSearchIsScopedToGivenSpaces(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t)
	f.write(t, "secret.txt", "x")
	if _, err := f.scanner.ScanSpace(ctx, f.spaceID); err != nil {
		t.Fatal(err)
	}

	hits, err := f.scanner.Search(ctx, nil, "secret", 50)
	if err != nil {
		t.Fatal(err)
	}
	if len(hits) != 0 {
		t.Errorf("search with no accessible spaces returned %d hits, want 0", len(hits))
	}

	hits, err = f.scanner.Search(ctx, []string{"some-other-space"}, "secret", 50)
	if err != nil {
		t.Fatal(err)
	}
	if len(hits) != 0 {
		t.Errorf("search scoped to another space returned %d hits", len(hits))
	}
}

// FTS5 treats several punctuation characters as syntax. Raw input would raise a
// syntax error on every keystroke as someone types a quote or a hyphen.
func TestSearchSurvivesFTSSyntaxInInput(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t)
	f.write(t, "report.txt", "x")
	if _, err := f.scanner.ScanSpace(ctx, f.spaceID); err != nil {
		t.Fatal(err)
	}

	nasty := []string{
		`"`, `*`, `^`, `NOT`, `AND`, `OR`, `a OR b`, `NEAR(a b)`,
		`report"`, `-report`, `(((`, `:::`, `""`, `* * *`,
	}
	for _, q := range nasty {
		if _, err := f.scanner.Search(ctx, []string{f.spaceID}, q, 50); err != nil {
			t.Errorf("search(%q) errored: %v", q, err)
		}
	}
}

func TestListReturnsDirectChildrenOnly(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t)
	f.write(t, "top.txt", "x")
	f.write(t, "dir/inner.txt", "x")
	f.write(t, "dir/deeper/deep.txt", "x")
	if _, err := f.scanner.ScanSpace(ctx, f.spaceID); err != nil {
		t.Fatal(err)
	}

	root, err := f.scanner.List(ctx, f.spaceID, "")
	if err != nil {
		t.Fatal(err)
	}
	names := map[string]bool{}
	for _, e := range root {
		names[e.Name] = true
	}
	if !names["top.txt"] || !names["dir"] {
		t.Errorf("root listing = %v, want top.txt and dir", names)
	}
	if names["inner.txt"] || names["deep.txt"] {
		t.Error("root listing included grandchildren")
	}

	// Directories sort before files.
	if len(root) == 2 && !root[0].IsDir {
		t.Error("listing did not put directories first")
	}
}

// A file legitimately named with a LIKE wildcard must not take its siblings with
// it when its subtree is removed from the index.
func TestRemoveEscapesLikeWildcards(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t)
	f.write(t, "100%_done/inside.txt", "x")
	f.write(t, "100Xdone/other.txt", "x")
	f.write(t, "1002done/another.txt", "x")
	if _, err := f.scanner.ScanSpace(ctx, f.spaceID); err != nil {
		t.Fatal(err)
	}

	if err := f.scanner.Remove(ctx, f.spaceID, "100%_done"); err != nil {
		t.Fatal(err)
	}

	got := f.paths(t)
	if got["100%_done"] || got["100%_done/inside.txt"] {
		t.Error("the target subtree was not removed")
	}
	// "100%_done" as a LIKE pattern would match both of these.
	if !got["100Xdone/other.txt"] {
		t.Error("an unrelated sibling was removed: % was treated as a wildcard")
	}
	if !got["1002done/another.txt"] {
		t.Error("an unrelated sibling was removed: _ was treated as a wildcard")
	}
}

func TestConcurrentScansOfOneSpaceAreRefused(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t)

	f.scanner.mu.Lock()
	f.scanner.running[f.spaceID] = &scanProgress{}
	f.scanner.mu.Unlock()

	// Two concurrent scans would each delete rows the other just wrote.
	if _, err := f.scanner.ScanSpace(ctx, f.spaceID); err == nil {
		t.Error("a second concurrent scan was allowed")
	}
}

func TestETagChangesWithContent(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()

	f.write(t, "f.txt", "one")
	f.scanner.ScanSpace(ctx, f.spaceID)
	first, err := f.scanner.Get(ctx, f.spaceID, "f.txt")
	if err != nil {
		t.Fatal(err)
	}

	f.write(t, "f.txt", "a different length entirely")
	f.scanner.ScanSpace(ctx, f.spaceID)
	second, err := f.scanner.Get(ctx, f.spaceID, "f.txt")
	if err != nil {
		t.Fatal(err)
	}

	if first.ETag == second.ETag {
		t.Error("etag did not change after the file changed")
	}
	if first.ETag == "" || second.ETag == "" {
		t.Error("etag is empty; HTTP cache validation would be broken")
	}
}

// The reconcile commits in batches so a large first scan does not hold
// SQLite's only writer for minutes. Every row must still land, with exactly
// one journal entry each, whichever side of a batch boundary it falls on.
func TestScanAppliesAcrossBatchBoundaries(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t)
	old := scanBatchSize
	scanBatchSize = 2
	t.Cleanup(func() { scanBatchSize = old })

	names := []string{"a.txt", "b.txt", "c.txt", "d.txt", "e.txt"}
	for _, n := range names {
		f.write(t, n, "one")
	}
	countChanges := func(kind string) int {
		t.Helper()
		var n int
		if err := f.scanner.db.QueryRowContext(ctx,
			`SELECT COUNT(*) FROM changes WHERE space_id = ? AND kind = ?`, f.spaceID, kind).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}

	res, err := f.scanner.ScanSpace(ctx, f.spaceID)
	if err != nil {
		t.Fatal(err)
	}
	if res.Added != 5 || len(f.paths(t)) != 5 || countChanges(ChangeCreate) != 5 {
		t.Fatalf("first scan: added=%d indexed=%d creates=%d, want 5 each",
			res.Added, len(f.paths(t)), countChanges(ChangeCreate))
	}

	for _, n := range names[:3] {
		f.write(t, n, "a longer body")
	}
	if res, err = f.scanner.ScanSpace(ctx, f.spaceID); err != nil {
		t.Fatal(err)
	}
	if res.Updated != 3 || countChanges(ChangeUpdate) != 3 {
		t.Fatalf("second scan: updated=%d journalled=%d, want 3", res.Updated, countChanges(ChangeUpdate))
	}

	for _, n := range names {
		if err := os.Remove(filepath.Join(f.backend.Root(), n)); err != nil {
			t.Fatal(err)
		}
	}
	if res, err = f.scanner.ScanSpace(ctx, f.spaceID); err != nil {
		t.Fatal(err)
	}
	if res.Removed != 5 || len(f.paths(t)) != 0 || countChanges(ChangeDelete) != 5 {
		t.Fatalf("third scan: removed=%d left=%d journalled=%d, want 5, 0, 5",
			res.Removed, len(f.paths(t)), countChanges(ChangeDelete))
	}
}

func TestProgressReportsTheLastFullScan(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t)
	f.write(t, "a/b.txt", "x")

	if running, last := f.scanner.Progress(); len(running) != 0 || !last.IsZero() {
		t.Fatalf("before any scan: running=%v last=%v", running, last)
	}
	// A single-space scan (the watcher's kind) is not a full pass.
	if _, err := f.scanner.ScanSpace(ctx, f.spaceID); err != nil {
		t.Fatal(err)
	}
	if _, last := f.scanner.Progress(); !last.IsZero() {
		t.Errorf("a single-space scan set the full-scan time: %v", last)
	}

	before := time.Now()
	if _, err := f.scanner.ScanAll(ctx); err != nil {
		t.Fatal(err)
	}
	running, last := f.scanner.Progress()
	if len(running) != 0 {
		t.Errorf("a finished scan is still reported running: %v", running)
	}
	if last.Before(before) {
		t.Errorf("last full scan = %v, want after %v", last, before)
	}
}

func TestProgressShowsTheFileBeingScanned(t *testing.T) {
	f := newFixture(t)
	p := &scanProgress{startedAt: time.Now()}
	cur := "photos/2024/img.jpg"
	p.current.Store(&cur)
	p.items.Store(42)
	f.scanner.mu.Lock()
	f.scanner.running[f.spaceID] = p
	f.scanner.mu.Unlock()

	running, _ := f.scanner.Progress()
	if len(running) != 1 || running[0].Current != cur || running[0].Items != 42 || running[0].SpaceID != f.spaceID {
		t.Errorf("progress = %+v", running)
	}
}
