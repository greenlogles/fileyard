package content

import (
	"archive/zip"
	"bytes"
	"context"
	"errors"
	"io"
	"log/slog"
	"path/filepath"
	"strings"
	"testing"

	"github.com/greenlogles/fileyard/internal/auth"
	"github.com/greenlogles/fileyard/internal/dbtest"
	"github.com/greenlogles/fileyard/internal/files"
	"github.com/greenlogles/fileyard/internal/index"
	"github.com/greenlogles/fileyard/internal/space"
)

func duplicateZIP(t *testing.T) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for _, body := range []string{"first", "second"} {
		w, err := zw.Create("duplicate.txt")
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write([]byte(body)); err != nil {
			t.Fatal(err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestSearchRootIsAppliedBeforePagination(t *testing.T) {
	ctx := context.Background()
	database := dbtest.Open(t)
	authSvc := auth.NewService(database)
	user, err := authSvc.CreateUser(ctx, "search@example.com", "password123", "Search", false)
	if err != nil {
		t.Fatal(err)
	}
	spaces := space.NewService(database, filepath.Join(t.TempDir(), "spaces"))
	sp, err := spaces.Create(ctx, "Documents", user.ID, false)
	if err != nil {
		t.Fatal(err)
	}
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	idx := index.NewScanner(database, spaces, log)
	fileSvc := files.NewService(spaces, idx, 0)
	for _, p := range []string{"allowed/report.txt", "secret/report.txt"} {
		if _, err := fileSvc.Write(ctx, sp.ID, p, strings.NewReader("quarterly needle"), ""); err != nil {
			t.Fatal(err)
		}
	}
	svc := New(database, fileSvc, idx, Config{Workers: 1, MaxFileBytes: 1 << 20, MaxTextBytes: 1 << 20, IndexContent: true}, log)
	for _, p := range []string{"allowed/report.txt", "secret/report.txt"} {
		if _, err := svc.Ensure(ctx, sp.ID, p); err != nil {
			t.Fatal(err)
		}
	}

	got, err := svc.Search(ctx, SearchOptions{
		Query: "needle", Roots: []SearchRoot{{SpaceID: sp.ID, Path: "allowed"}}, Limit: 1,
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Files) != 1 || got.Files[0].Path != "allowed/report.txt" {
		t.Fatalf("root-scoped search = %+v, want only allowed/report.txt", got.Files)
	}
	if got.NextCursor != "" {
		t.Fatalf("root-scoped search returned a cursor for an inaccessible row: %q", got.NextCursor)
	}
}

func TestDuplicateArchiveNamesDoNotKeepAnalysisPending(t *testing.T) {
	ctx := context.Background()
	database := dbtest.Open(t)
	authSvc := auth.NewService(database)
	user, err := authSvc.CreateUser(ctx, "archive@example.com", "password123", "Archive", false)
	if err != nil {
		t.Fatal(err)
	}
	spaces := space.NewService(database, filepath.Join(t.TempDir(), "spaces"))
	sp, err := spaces.Create(ctx, "Archives", user.ID, false)
	if err != nil {
		t.Fatal(err)
	}
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	idx := index.NewScanner(database, spaces, log)
	fileSvc := files.NewService(spaces, idx, 0)
	if _, err := fileSvc.Write(ctx, sp.ID, "duplicates.zip", bytes.NewReader(duplicateZIP(t)), ""); err != nil {
		t.Fatal(err)
	}
	svc := New(database, fileSvc, idx, Config{Workers: 1, MaxFileBytes: 1 << 20, MaxTextBytes: 1 << 20}, log)
	analysis, err := svc.Ensure(ctx, sp.ID, "duplicates.zip")
	if err != nil {
		t.Fatal(err)
	}
	if analysis.AnalysisPending || analysis.AnalysisError != "" {
		t.Fatalf("duplicate archive names prevented analysis: %+v", analysis)
	}
	entries, err := svc.ArchiveEntries(ctx, sp.ID, "duplicates.zip")
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 || entries[0].Path != "duplicate.txt" {
		t.Fatalf("stored archive entries = %+v, want one de-duplicated name", entries)
	}
}

func TestCachedTextIsNotServedAfterOutOfBandDelete(t *testing.T) {
	ctx := context.Background()
	database := dbtest.Open(t)
	authSvc := auth.NewService(database)
	user, err := authSvc.CreateUser(ctx, "deleted@example.com", "password123", "Deleted", false)
	if err != nil {
		t.Fatal(err)
	}
	spaces := space.NewService(database, filepath.Join(t.TempDir(), "spaces"))
	sp, err := spaces.Create(ctx, "Documents", user.ID, false)
	if err != nil {
		t.Fatal(err)
	}
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	idx := index.NewScanner(database, spaces, log)
	fileSvc := files.NewService(spaces, idx, 0)
	if _, err := fileSvc.Write(ctx, sp.ID, "gone.txt", strings.NewReader("private cached text"), ""); err != nil {
		t.Fatal(err)
	}
	svc := New(database, fileSvc, idx, Config{Workers: 1, MaxFileBytes: 1 << 20, MaxTextBytes: 1 << 20}, log)
	if _, err := svc.Text(ctx, sp.ID, "gone.txt"); err != nil {
		t.Fatal(err)
	}
	backend, err := spaces.Backend(ctx, sp.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := backend.Remove(ctx, "gone.txt"); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Text(ctx, sp.ID, "gone.txt"); !errors.Is(err, files.ErrNotFound) {
		t.Fatalf("Text after out-of-band delete = %v, want not found", err)
	}
}

func TestEnsureReanalyzesWhenExtractionLimitsChange(t *testing.T) {
	ctx := context.Background()
	database := dbtest.Open(t)
	authSvc := auth.NewService(database)
	user, err := authSvc.CreateUser(ctx, "limits@example.com", "password123", "Limits", false)
	if err != nil {
		t.Fatal(err)
	}
	spaces := space.NewService(database, filepath.Join(t.TempDir(), "spaces"))
	sp, err := spaces.Create(ctx, "Documents", user.ID, false)
	if err != nil {
		t.Fatal(err)
	}
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	idx := index.NewScanner(database, spaces, log)
	fileSvc := files.NewService(spaces, idx, 0)
	if _, err := fileSvc.Write(ctx, sp.ID, "notes.txt", strings.NewReader("abcdefghij"), ""); err != nil {
		t.Fatal(err)
	}

	small := New(database, fileSvc, idx, Config{Workers: 1, MaxFileBytes: 1 << 20, MaxTextBytes: 4}, log)
	first, err := small.Text(ctx, sp.ID, "notes.txt")
	if err != nil {
		t.Fatal(err)
	}
	if first.Text != "abcd" || !first.TextTruncated {
		t.Fatalf("small-limit analysis = %q, truncated=%v", first.Text, first.TextTruncated)
	}

	large := New(database, fileSvc, idx, Config{Workers: 1, MaxFileBytes: 1 << 20, MaxTextBytes: 20}, log)
	second, err := large.Text(ctx, sp.ID, "notes.txt")
	if err != nil {
		t.Fatal(err)
	}
	if second.Text != "abcdefghij" || second.TextTruncated {
		t.Fatalf("new extraction limits reused stale analysis: %q, truncated=%v", second.Text, second.TextTruncated)
	}
}
