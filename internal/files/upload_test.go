package files

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/greenlogles/fileyard/internal/auth"
	"github.com/greenlogles/fileyard/internal/dbtest"
	"github.com/greenlogles/fileyard/internal/index"
	"github.com/greenlogles/fileyard/internal/space"
)

func newUploadFixture(t *testing.T, maxBytes int64) (*UploadService, *Service, string, string) {
	t.Helper()
	ctx := context.Background()
	database := dbtest.Open(t)
	authSvc := auth.NewService(database)
	user, err := authSvc.CreateUser(ctx, "upload@example.com", "password123", "Upload", false)
	if err != nil {
		t.Fatal(err)
	}
	spaces := space.NewService(database, filepath.Join(t.TempDir(), "spaces"))
	sp, err := spaces.Create(ctx, "Uploads", user.ID, true)
	if err != nil {
		t.Fatal(err)
	}
	idx := index.NewScanner(database, spaces, slog.New(slog.NewTextHandler(io.Discard, nil)))
	files := NewService(spaces, idx, maxBytes)
	return NewUploadService(files, database), files, sp.ID, user.ID
}

func TestZeroByteUploadCannotGrowPastItsDeclaredSize(t *testing.T) {
	uploads, files, spaceID, userID := newUploadFixture(t, 1)
	ctx := context.Background()
	up, err := uploads.Create(ctx, spaceID, "empty.txt", userID, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := uploads.WriteChunk(ctx, up.ID, userID, 0, strings.NewReader("secret")); !errors.Is(err, ErrTooLarge) {
		t.Fatalf("zero-byte session accepted content: %v", err)
	}
	if _, err := uploads.Complete(ctx, up.ID, userID); err != nil {
		t.Fatalf("overflow bytes were left publishable: %v", err)
	}
	if got := readVia(t, files, spaceID, "empty.txt"); got != "" {
		t.Fatalf("published zero-byte upload contains %q", got)
	}
}

func TestOversizedChunkIsRolledBackBeforeRetry(t *testing.T) {
	uploads, files, spaceID, userID := newUploadFixture(t, 3)
	ctx := context.Background()
	up, err := uploads.Create(ctx, spaceID, "three.txt", userID, 3)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := uploads.WriteChunk(ctx, up.ID, userID, 0, strings.NewReader("four")); !errors.Is(err, ErrTooLarge) {
		t.Fatalf("oversized chunk error = %v", err)
	}
	if _, err := uploads.WriteChunk(ctx, up.ID, userID, 0, strings.NewReader("yes")); err != nil {
		t.Fatalf("retry after oversized chunk: %v", err)
	}
	if _, err := uploads.Complete(ctx, up.ID, userID); err != nil {
		t.Fatal(err)
	}
	if got := readVia(t, files, spaceID, "three.txt"); got != "yes" {
		t.Fatalf("published content = %q, want yes", got)
	}
}

func TestConcurrentChunksAtTheSameOffsetCannotBothWrite(t *testing.T) {
	uploads, files, spaceID, userID := newUploadFixture(t, 6)
	ctx := context.Background()
	up, err := uploads.Create(ctx, spaceID, "six.txt", userID, 6)
	if err != nil {
		t.Fatal(err)
	}

	type result struct {
		body string
		err  error
	}
	results := make(chan result, 2)
	start := make(chan struct{})
	var wg sync.WaitGroup
	for _, body := range []string{"abc", "XYZ"} {
		body := body
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			_, err := uploads.WriteChunk(ctx, up.ID, userID, 0, strings.NewReader(body))
			results <- result{body: body, err: err}
		}()
	}
	close(start)
	wg.Wait()
	close(results)

	winner := ""
	for res := range results {
		if res.err == nil {
			if winner != "" {
				t.Fatalf("both same-offset chunks succeeded (%q and %q)", winner, res.body)
			}
			winner = res.body
		} else if !errors.Is(res.err, ErrOffsetMismatch) {
			t.Fatalf("losing chunk returned %v, want ErrOffsetMismatch", res.err)
		}
	}
	if winner == "" {
		t.Fatal("neither chunk succeeded")
	}
	if _, err := uploads.WriteChunk(ctx, up.ID, userID, 3, strings.NewReader("end")); err != nil {
		t.Fatal(err)
	}
	if _, err := uploads.Complete(ctx, up.ID, userID); err != nil {
		t.Fatal(err)
	}
	if got := readVia(t, files, spaceID, "six.txt"); got != winner+"end" {
		t.Fatalf("published content = %q, want %q", got, winner+"end")
	}
}

// A finished upload publishes by rename, a different path from Write, and must
// keep the same guarantee: replacing a file always yields a new etag.
func TestSameSizeUploadsPublishDistinctETags(t *testing.T) {
	uploads, _, spaceID, userID := newUploadFixture(t, 0)
	ctx := context.Background()
	seen := map[string]bool{}
	for i := 0; i < 30; i++ {
		up, err := uploads.Create(ctx, spaceID, "same.bin", userID, 3)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := uploads.WriteChunk(ctx, up.ID, userID, 0, strings.NewReader("abc")); err != nil {
			t.Fatal(err)
		}
		e, err := uploads.Complete(ctx, up.ID, userID)
		if err != nil {
			t.Fatal(err)
		}
		if seen[e.ETag] {
			t.Fatalf("upload %d republished etag %q", i, e.ETag)
		}
		seen[e.ETag] = true
	}
}
