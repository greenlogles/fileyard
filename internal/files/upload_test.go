package files

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"path/filepath"
	"strings"
	"testing"

	"github.com/greenlogles/dormer/internal/auth"
	"github.com/greenlogles/dormer/internal/dbtest"
	"github.com/greenlogles/dormer/internal/index"
	"github.com/greenlogles/dormer/internal/space"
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
