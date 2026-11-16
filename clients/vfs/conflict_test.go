package vfs

import (
	"testing"
	"time"
)

func TestLocalConflictName(t *testing.T) {
	when := time.Date(2026, 11, 16, 13, 0, 0, 0, time.UTC)
	tests := []struct {
		rel   string
		taken []string
		want  string
	}{
		{"report.pdf", nil, "report (conflicted copy 2026-11-16).pdf"},
		{"a/b/notes", nil, "a/b/notes (conflicted copy 2026-11-16)"},
		{".env", nil, ".env (conflicted copy 2026-11-16)"},
		{"x.tar.gz", nil, "x.tar (conflicted copy 2026-11-16).gz"},
		{"report.pdf", []string{"report (conflicted copy 2026-11-16).pdf"}, "report (conflicted copy 2026-11-16 2).pdf"},
	}
	for _, tt := range tests {
		taken := map[string]bool{}
		for _, p := range tt.taken {
			taken[p] = true
		}
		got := LocalConflictName(tt.rel, when, func(p string) bool { return taken[p] })
		if got != tt.want {
			t.Errorf("LocalConflictName(%q) = %q, want %q", tt.rel, got, tt.want)
		}
	}
}
