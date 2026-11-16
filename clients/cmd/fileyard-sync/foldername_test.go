package main

import "testing"

func TestSafeFolderName(t *testing.T) {
	tests := []struct{ in, want string }{
		{"Photos", "Photos"},
		{"Work: 2026/Q4", "Work_ 2026_Q4"},
		{"  Notes.  ", "Notes"},
		{"CON", "Space CON"},
		{"", "Space"},
		{"...", "Space"},
		{"Café", "Café"},
	}
	for _, tt := range tests {
		if got := safeFolderName(tt.in); got != tt.want {
			t.Errorf("safeFolderName(%q) = %q, want %q", tt.in, got, tt.want)
		}
	}
}
