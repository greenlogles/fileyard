package files

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/greenlogles/fileyard/internal/disk"
)

func TestFullDiskRefusesWritesButNotDeletes(t *testing.T) {
	ctx := context.Background()
	uploads, svc, spaceID, userID := newUploadFixture(t, 0)
	if _, err := svc.Write(ctx, spaceID, "a.txt", strings.NewReader("a"), ""); err != nil {
		t.Fatal(err)
	}
	svc.disk = disk.Guard{Measure: func(string) (int64, int64, error) { return 1 << 20, 100 << 30, nil }}

	if _, err := svc.Write(ctx, spaceID, "a.txt", strings.NewReader("b"), ""); !errors.Is(err, disk.ErrFull) {
		t.Errorf("Write = %v, want ErrFull", err)
	}
	if _, err := svc.Copy(ctx, spaceID, "a.txt", "b.txt"); !errors.Is(err, disk.ErrFull) {
		t.Errorf("Copy = %v, want ErrFull", err)
	}
	if _, err := uploads.Create(ctx, spaceID, "c.txt", userID, 10); !errors.Is(err, disk.ErrFull) {
		t.Errorf("Create upload = %v, want ErrFull", err)
	}
	if _, err := NewTrashService(svc, uploads.db, time.Hour).Delete(ctx, spaceID, "a.txt", userID); err != nil {
		t.Errorf("Delete = %v, want nil: deleting is how room is made", err)
	}
}
