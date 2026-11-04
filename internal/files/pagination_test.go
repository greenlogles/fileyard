package files

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"path/filepath"
	"testing"

	"github.com/greenlogles/fileyard/internal/auth"
	"github.com/greenlogles/fileyard/internal/dbtest"
	"github.com/greenlogles/fileyard/internal/index"
	"github.com/greenlogles/fileyard/internal/space"
)

func newPageFixture(t *testing.T) (*Service, string) {
	t.Helper()
	ctx := context.Background()
	dir := t.TempDir()

	d := dbtest.Open(t)

	as := auth.NewService(d)
	u, err := as.CreateUser(ctx, "a@example.com", "password123", "A", false)
	if err != nil {
		t.Fatal(err)
	}
	spaces := space.NewService(d, filepath.Join(dir, "spaces"))
	sp, err := spaces.Create(ctx, "S", u.ID, true)
	if err != nil {
		t.Fatal(err)
	}
	idx := index.NewScanner(d, spaces, slog.New(slog.NewTextHandler(io.Discard, nil)))
	return NewService(spaces, idx, 0), sp.ID
}

func seed(t *testing.T, s *Service, spaceID string, dirs, files int) {
	t.Helper()
	ctx := context.Background()
	for i := 0; i < dirs; i++ {
		if _, err := s.Mkdir(ctx, spaceID, fmt.Sprintf("dir%03d", i)); err != nil {
			t.Fatal(err)
		}
	}
	for i := 0; i < files; i++ {
		if _, err := s.Write(ctx, spaceID, fmt.Sprintf("file%03d.txt", i), nopReader(), ""); err != nil {
			t.Fatal(err)
		}
	}
}

type nopR struct{ done bool }

func (n *nopR) Read(p []byte) (int, error) {
	if n.done {
		return 0, io.EOF
	}
	n.done = true
	p[0] = 'x'
	return 1, nil
}
func nopReader() io.Reader { return &nopR{} }

func TestMkdirRefusesTheSpaceRoot(t *testing.T) {
	s, spaceID := newPageFixture(t)
	if _, err := s.Mkdir(context.Background(), spaceID, ""); !errors.Is(err, ErrIsDir) {
		t.Fatalf("Mkdir(root) error = %v, want ErrIsDir", err)
	}
}

// Walking every page must yield each entry exactly once, in the same order a
// single unpaginated listing gives.
func TestPaginationCoversEveryEntryExactlyOnce(t *testing.T) {
	ctx := context.Background()
	s, spaceID := newPageFixture(t)
	seed(t, s, spaceID, 7, 23) // 30 entries

	full, err := s.List(ctx, spaceID, "")
	if err != nil {
		t.Fatal(err)
	}
	if len(full) != 30 {
		t.Fatalf("unpaginated listing has %d entries, want 30", len(full))
	}

	var walked []Entry
	cursor := ""
	for pages := 0; ; pages++ {
		if pages > 20 {
			t.Fatal("pagination did not terminate")
		}
		page, err := s.ListPage(ctx, spaceID, "", cursor, 7)
		if err != nil {
			t.Fatal(err)
		}
		if page.Total != 30 {
			t.Errorf("page reported total %d, want 30", page.Total)
		}
		walked = append(walked, page.Entries...)
		if page.NextCursor == "" {
			break
		}
		cursor = page.NextCursor
	}

	if len(walked) != len(full) {
		t.Fatalf("paged walk yielded %d entries, want %d", len(walked), len(full))
	}
	for i := range full {
		if walked[i].Path != full[i].Path {
			t.Fatalf("order diverged at %d: paged %q, full %q", i, walked[i].Path, full[i].Path)
		}
	}
}

// Directories lead, so a cursor must carry the directory flag or paging would
// jump back into the directory block when it reaches the files.
func TestCursorRespectsDirsFirstOrdering(t *testing.T) {
	ctx := context.Background()
	s, spaceID := newPageFixture(t)
	seed(t, s, spaceID, 3, 3)

	page, err := s.ListPage(ctx, spaceID, "", "", 3)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range page.Entries {
		if !e.IsDir {
			t.Fatalf("first page contains a file (%q) before all directories", e.Name)
		}
	}

	next, err := s.ListPage(ctx, spaceID, "", page.NextCursor, 3)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range next.Entries {
		if e.IsDir {
			t.Fatalf("second page repeated a directory (%q)", e.Name)
		}
	}
}

// A cursor naming an entry that has since been deleted must resume at the next
// entry rather than restarting from the top, which would repeat everything.
func TestCursorSurvivesDeletedAnchor(t *testing.T) {
	ctx := context.Background()
	s, spaceID := newPageFixture(t)
	seed(t, s, spaceID, 0, 10)

	page, err := s.ListPage(ctx, spaceID, "", "", 4)
	if err != nil {
		t.Fatal(err)
	}
	anchor := page.NextCursor

	// Remove the entry the cursor names.
	backend, err := s.spaces.Backend(ctx, spaceID)
	if err != nil {
		t.Fatal(err)
	}
	if err := backend.Remove(ctx, page.Entries[len(page.Entries)-1].Path); err != nil {
		t.Fatal(err)
	}

	next, err := s.ListPage(ctx, spaceID, "", anchor, 4)
	if err != nil {
		t.Fatal(err)
	}
	if len(next.Entries) == 0 {
		t.Fatal("resuming from a deleted anchor returned nothing")
	}
	// It must not have restarted: the first entry of the first page must not
	// reappear.
	if next.Entries[0].Path == page.Entries[0].Path {
		t.Error("pagination restarted from the beginning after the anchor was deleted")
	}
}

func TestPageLimitIsClamped(t *testing.T) {
	ctx := context.Background()
	s, spaceID := newPageFixture(t)
	seed(t, s, spaceID, 0, 5)

	page, err := s.ListPage(ctx, spaceID, "", "", 999999)
	if err != nil {
		t.Fatal(err)
	}
	if len(page.Entries) != 5 {
		t.Errorf("got %d entries, want all 5", len(page.Entries))
	}
	// A zero limit falls back to the default rather than returning nothing.
	page, err = s.ListPage(ctx, spaceID, "", "", 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(page.Entries) != 5 {
		t.Errorf("limit 0 returned %d entries, want the default page", len(page.Entries))
	}
}
