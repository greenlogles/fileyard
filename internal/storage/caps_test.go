package storage

import (
	"context"
	"io"
	"os"
	"strings"
	"testing"
)

func TestCapsHas(t *testing.T) {
	tests := []struct {
		name string
		have Caps
		want Caps
		ok   bool
	}{
		{"present", CapVersioning, CapVersioning, true},
		{"absent", 0, CapVersioning, false},
		{"nothing is always satisfied", 0, 0, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := tt.have.Has(tt.want); got != tt.ok {
				t.Errorf("Caps(%d).Has(%d) = %v, want %v", tt.have, tt.want, got, tt.ok)
			}
		})
	}
}

func TestLocalSupportsVersioning(t *testing.T) {
	l, err := NewLocal(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if !l.Capabilities().Has(CapVersioning) {
		t.Error("the local backend must support versioning; rename(2) leaves the old inode linkable")
	}
	if note := l.Unsupported(CapVersioning); note != "" {
		t.Errorf("Unsupported for a supported capability = %q, want empty", note)
	}
}

// objectStore is the shape an S3 backend will have: every Backend method, and
// no versioning. It exists to prove two things that are otherwise unverifiable
// until that backend is written -- that Backend is implementable without
// CapVersioning at all, and that the advice reaches a caller that asks.
type objectStore struct{}

var _ Backend = (*objectStore)(nil)

func (o *objectStore) Stat(context.Context, string) (FileInfo, error) { return FileInfo{}, ErrNotFound }
func (o *objectStore) List(context.Context, string) ([]FileInfo, error) {
	return nil, ErrNotFound
}
func (o *objectStore) Open(context.Context, string, int64, int64) (io.ReadCloser, error) {
	return nil, ErrNotFound
}
func (o *objectStore) Create(context.Context, string) (AtomicWriter, error) {
	return nil, ErrNotFound
}
func (o *objectStore) Mkdir(context.Context, string) error          { return nil }
func (o *objectStore) Rename(context.Context, string, string) error { return nil }
func (o *objectStore) Remove(context.Context, string) error         { return nil }
func (o *objectStore) RemoveAll(context.Context, string) error      { return nil }
func (o *objectStore) Walk(context.Context, string, func(FileInfo) error) error {
	return nil
}
func (o *objectStore) LocalScratch() string { return os.TempDir() }
func (o *objectStore) Capabilities() Caps   { return 0 }
func (o *objectStore) Unsupported(c Caps) string {
	if c.Has(CapVersioning) {
		return ObjectStoreVersioningNote
	}
	return ""
}

func TestObjectStoreDeclinesVersioningWithAdvice(t *testing.T) {
	var b Backend = &objectStore{}

	if b.Capabilities().Has(CapVersioning) {
		t.Fatal("an object store cannot keep history; it must not claim to")
	}

	note := b.Unsupported(CapVersioning)
	if note == "" {
		t.Fatal("a missing capability must explain itself, not refuse silently")
	}
	// The point of the message is the alternative, not the refusal.
	for _, want := range []string{"bucket", "versioning", "lifecycle"} {
		if !strings.Contains(strings.ToLower(note), want) {
			t.Errorf("the advice does not mention %q: %s", want, note)
		}
	}
}
