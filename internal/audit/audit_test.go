package audit

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/greenlogles/fileyard/internal/db"
	"github.com/greenlogles/fileyard/internal/dbtest"
)

func newLogger(t *testing.T, archive string) (*Logger, *db.DB) {
	t.Helper()
	d := dbtest.Open(t)
	if _, err := d.ExecContext(context.Background(), `
		INSERT INTO users (id, email, email_lower, password_hash, created_at, updated_at)
		VALUES ('u1','a@b.com','a@b.com','x',0,0)`); err != nil {
		t.Fatal(err)
	}
	l := New(d, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if archive != "" {
		l.SetArchiveDir(archive)
	}
	return l, d
}

func TestRecordAndList(t *testing.T) {
	ctx := context.Background()
	l, _ := newLogger(t, "")

	l.Record(ctx, Entry{UserID: "u1", Action: ActionLoginSuccess, IP: "10.0.0.1"})
	l.Record(ctx, Entry{UserID: "u1", Action: ActionGrantAdded, Path: "Docs", Detail: "viewer"})
	l.Record(ctx, Entry{Action: ActionLoginFailed, IP: "10.0.0.2", Detail: "nobody@example.com"})

	all, err := l.List(ctx, Query{})
	if err != nil {
		t.Fatal(err)
	}
	if len(all) != 3 {
		t.Fatalf("got %d entries, want 3", len(all))
	}
	// Newest first.
	if all[0].Action != ActionLoginFailed {
		t.Errorf("entries are not newest-first: %v", all[0].Action)
	}

	byUser, _ := l.List(ctx, Query{UserID: "u1"})
	if len(byUser) != 2 {
		t.Errorf("filter by user gave %d, want 2", len(byUser))
	}
	byAction, _ := l.List(ctx, Query{Action: ActionGrantAdded})
	if len(byAction) != 1 || byAction[0].Path != "Docs" {
		t.Errorf("filter by action gave %+v", byAction)
	}
}

// An audit write failing must not break the action being audited: a full disk
// would otherwise lock everyone out.
func TestRecordNeverPanicsOnBadInput(t *testing.T) {
	ctx := context.Background()
	l, _ := newLogger(t, "")
	// A user that does not exist violates no constraint (user_id is nullable
	// and unconstrained here), but the call must be safe regardless.
	l.Record(ctx, Entry{UserID: "nope", Action: ActionLoginSuccess})
	var nilLogger *Logger
	nilLogger.Record(ctx, Entry{Action: ActionLogout}) // must not panic
}

// Rotation is the long-term-storage path: entries leave the database only after
// they are safely in a file.
func TestRotateArchivesBeforeDeleting(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	l, d := newLogger(t, dir)

	l.Record(ctx, Entry{UserID: "u1", Action: ActionLoginSuccess, IP: "10.0.0.1"})
	l.Record(ctx, Entry{UserID: "u1", Action: ActionPasswordChange})
	l.Record(ctx, Entry{UserID: "u1", Action: ActionLogout})

	// Age two of the three.
	old := db.Now() - (200 * 24 * time.Hour).Milliseconds()
	if _, err := d.ExecContext(ctx,
		`UPDATE audit_log SET at = ? WHERE action IN (?, ?)`,
		old, string(ActionLoginSuccess), string(ActionPasswordChange)); err != nil {
		t.Fatal(err)
	}

	archived, deleted, err := l.Rotate(ctx, 90*24*time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	if archived != 2 || deleted != 2 {
		t.Errorf("archived=%d deleted=%d, want 2 and 2", archived, deleted)
	}

	// The recent one stays queryable.
	left, _ := l.List(ctx, Query{})
	if len(left) != 1 || left[0].Action != ActionLogout {
		t.Errorf("wrong entries left in the database: %+v", left)
	}

	// The archive is JSONL, one object per line, greppable and shippable.
	files, err := l.Archives()
	if err != nil {
		t.Fatal(err)
	}
	if len(files) != 1 {
		t.Fatalf("got %d archive files, want 1", len(files))
	}
	if !strings.HasPrefix(files[0].Name, "audit-") || !strings.HasSuffix(files[0].Name, ".jsonl") {
		t.Errorf("unexpected archive name %q", files[0].Name)
	}

	raw, err := os.ReadFile(filepath.Join(dir, files[0].Name))
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(string(raw)), "\n")
	if len(lines) != 2 {
		t.Fatalf("archive has %d lines, want 2", len(lines))
	}
	var e Entry
	if err := json.Unmarshal([]byte(lines[0]), &e); err != nil {
		t.Fatalf("archive line is not valid JSON: %v", err)
	}
	if e.UserID != "u1" || e.Action == "" {
		t.Errorf("archived entry lost fields: %+v", e)
	}

	// Rotating again with nothing expired is a no-op, not a duplicate append.
	a2, d2, err := l.Rotate(ctx, 90*24*time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	if a2 != 0 || d2 != 0 {
		t.Errorf("second rotate moved %d/%d entries, want none", a2, d2)
	}
}

// With archiving off, expiry deletes outright — the operator has opted out of
// keeping history, and it should not silently accumulate files anyway.
func TestRotateWithoutArchiveDeletes(t *testing.T) {
	ctx := context.Background()
	l, d := newLogger(t, "")
	l.Record(ctx, Entry{UserID: "u1", Action: ActionLoginSuccess})
	d.ExecContext(ctx, `UPDATE audit_log SET at = ?`, db.Now()-(200*24*time.Hour).Milliseconds())

	archived, deleted, err := l.Rotate(ctx, 90*24*time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	if archived != 0 || deleted != 1 {
		t.Errorf("archived=%d deleted=%d, want 0 and 1", archived, deleted)
	}
	if files, _ := l.Archives(); len(files) != 0 {
		t.Error("files were written despite archiving being disabled")
	}
}

// The archive name comes from a URL, so it must not be joined blindly.
func TestOpenArchiveRejectsTraversal(t *testing.T) {
	l, _ := newLogger(t, t.TempDir())
	for _, name := range []string{
		"../../etc/passwd", "audit-../../x.jsonl", "/etc/passwd",
		"fileyard.db", "audit.txt", "",
	} {
		if f, err := l.OpenArchive(name); err == nil {
			f.Close()
			t.Errorf("OpenArchive accepted %q", name)
		}
	}
}
