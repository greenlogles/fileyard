package content

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"path/filepath"
	"strings"
	"testing"

	"github.com/greenlogles/fileyard/internal/auth"
	"github.com/greenlogles/fileyard/internal/db"
	"github.com/greenlogles/fileyard/internal/dbtest"
	"github.com/greenlogles/fileyard/internal/files"
	"github.com/greenlogles/fileyard/internal/index"
	"github.com/greenlogles/fileyard/internal/space"
)

type contentFixture struct {
	db      *db.DB
	files   *files.Service
	idx     *index.Scanner
	spaceID string
	log     *slog.Logger
}

// newContentFixture writes notes/plan.txt, whose body (not name) contains
// "zebra", and zebra-list.txt, whose name does.
func newContentFixture(t *testing.T) *contentFixture {
	t.Helper()
	ctx := context.Background()
	database := dbtest.Open(t)
	user, err := auth.NewService(database).CreateUser(ctx, "content@example.com", "password123", "C", false)
	if err != nil {
		t.Fatal(err)
	}
	spaces := space.NewService(database, filepath.Join(t.TempDir(), "spaces"))
	sp, err := spaces.Create(ctx, "Docs", user.ID, false)
	if err != nil {
		t.Fatal(err)
	}
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	idx := index.NewScanner(database, spaces, log)
	fileSvc := files.NewService(spaces, idx, 0)
	for p, body := range map[string]string{
		"notes/plan.txt": "the zebra crossing is closed",
		"zebra-list.txt": "nothing relevant",
	} {
		if _, err := fileSvc.Write(ctx, sp.ID, p, strings.NewReader(body), ""); err != nil {
			t.Fatal(err)
		}
	}
	return &contentFixture{db: database, files: fileSvc, idx: idx, spaceID: sp.ID, log: log}
}

func (f *contentFixture) service(t *testing.T, indexContent bool) *Service {
	t.Helper()
	svc := New(f.db, f.files, f.idx, Config{Workers: 1, MaxFileBytes: 1 << 20, MaxTextBytes: 1 << 20,
		IndexContent: indexContent}, f.log)
	for _, p := range []string{"notes/plan.txt", "zebra-list.txt"} {
		if _, err := svc.Ensure(context.Background(), f.spaceID, p); err != nil {
			t.Fatal(err)
		}
	}
	return svc
}

func paths(as []Analysis) []string {
	var out []string
	for _, a := range as {
		out = append(out, a.Path)
	}
	return out
}

func TestSearchMatchesContentOnlyWhenIndexing(t *testing.T) {
	f := newContentFixture(t)
	ctx := context.Background()
	for _, tc := range []struct {
		indexContent bool
		want         []string
	}{
		// Off: the analysis rows Ensure cached must not make plan.txt findable.
		{false, []string{"zebra-list.txt"}},
		{true, []string{"notes/plan.txt", "zebra-list.txt"}},
	} {
		svc := f.service(t, tc.indexContent)
		got, err := svc.Search(ctx, SearchOptions{Query: "zebra", SpaceIDs: []string{f.spaceID}, Sort: "path"})
		if err != nil {
			t.Fatal(err)
		}
		if g := strings.Join(paths(got.Files), ","); g != strings.Join(tc.want, ",") {
			t.Errorf("indexContent=%v: search = %s, want %s", tc.indexContent, g, strings.Join(tc.want, ","))
		}
	}
}

func TestContentHits(t *testing.T) {
	f := newContentFixture(t)
	ctx := context.Background()

	hits, err := f.service(t, false).ContentHits(ctx, []string{f.spaceID}, "zebra", 0)
	if err != nil || len(hits) != 0 {
		t.Fatalf("indexing off: hits = %+v, %v; want none", hits, err)
	}

	hits, err = f.service(t, true).ContentHits(ctx, []string{f.spaceID}, "zebra", 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(hits) != 1 || hits[0].Path != "notes/plan.txt" || !hits[0].ContentMatch || hits[0].SpaceName != "Docs" {
		t.Fatalf("indexing on: hits = %+v, want notes/plan.txt marked as a content match", hits)
	}

	hits, err = f.service(t, true).ContentHits(ctx, []string{"some-other-space"}, "zebra", 0)
	if err != nil || len(hits) != 0 {
		t.Fatalf("other space: hits = %+v, %v; want none", hits, err)
	}
}

func TestStatsAndClear(t *testing.T) {
	f := newContentFixture(t)
	ctx := context.Background()
	svc := f.service(t, true)

	st, err := svc.Stats(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if !st.Enabled || st.Files != 2 || st.Bytes <= 0 {
		t.Fatalf("stats = %+v, want enabled, 2 files, positive size", st)
	}
	// Both drivers can report real page usage; falling back to text length
	// would understate the size by the FTS index and the table overhead.
	if !st.BytesExact {
		t.Errorf("stats = %+v, want a page-usage figure, not the text-length fallback", st)
	}

	removed, err := svc.Clear(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if removed != 2 {
		t.Errorf("Clear removed %d, want 2", removed)
	}
	st, err = svc.Stats(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if st.Files != 0 {
		t.Errorf("after Clear: %d files analyzed, want 0", st.Files)
	}
	// The FTS rows go with the analysis rows, or content search would keep
	// matching text whose cache entry is gone.
	if hits, err := svc.ContentHits(ctx, []string{f.spaceID}, "zebra", 0); err != nil || len(hits) != 0 {
		t.Errorf("after Clear: content hits = %+v, %v; want none", hits, err)
	}
	// Rebuildable: the next Ensure analyzes again.
	if a, err := svc.Ensure(ctx, f.spaceID, "notes/plan.txt"); err != nil || !a.TextAvailable {
		t.Errorf("Ensure after Clear = %+v, %v; want text available", a, err)
	}
}

func TestClearCrossesBatchBoundary(t *testing.T) {
	f := newContentFixture(t)
	ctx := context.Background()
	for i := 0; i < clearBatch+3; i++ {
		p := fmt.Sprintf("bulk/%03d.txt", i)
		if _, err := f.files.Write(ctx, f.spaceID, p, strings.NewReader("bulk text"), ""); err != nil {
			t.Fatal(err)
		}
	}
	svc := New(f.db, f.files, f.idx, Config{Workers: 1, MaxFileBytes: 1 << 20, MaxTextBytes: 1 << 20, IndexContent: true}, f.log)
	runCtx, cancel := context.WithCancel(ctx)
	// Drive the sweep synchronously: pending/analyze until nothing is left.
	for {
		batch, err := svc.pending(runCtx, 100)
		if err != nil {
			t.Fatal(err)
		}
		if len(batch) == 0 {
			break
		}
		for _, p := range batch {
			if err := svc.analyze(runCtx, p); err != nil {
				t.Fatal(err)
			}
		}
	}
	cancel()
	removed, err := svc.Clear(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if want := int64(clearBatch + 3 + 2); removed != want {
		t.Errorf("Clear removed %d, want %d", removed, want)
	}
	if f.db.IsPostgres() {
		return
	}
	// Deleting from FTS5 writes tombstones; without a merge the emptied index
	// keeps occupying pages and the admin panel reports a size for no files.
	var data, page int64
	if err := f.db.QueryRowContext(ctx,
		`SELECT coalesce(SUM(pgsize), 0) FROM dbstat WHERE name = 'file_content_fts_data' AND aggregate = 1`).Scan(&data); err != nil {
		t.Fatal(err)
	}
	if err := f.db.QueryRowContext(ctx, `PRAGMA page_size`).Scan(&page); err != nil {
		t.Fatal(err)
	}
	if data > page {
		t.Errorf("after Clear: FTS index occupies %d bytes, want at most one %d-byte page", data, page)
	}
}
