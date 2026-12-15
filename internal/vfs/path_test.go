package vfs

import (
	"errors"
	"strings"
	"testing"
)

func TestCleanPath(t *testing.T) {
	tests := []struct {
		name string
		in   string
		want string
		err  error
	}{
		// happy paths
		{"simple", "Photos/img.jpg", "Photos/img.jpg", nil},
		{"leading slash means space root", "/Photos/img.jpg", "Photos/img.jpg", nil},
		{"root", "/", "", nil},
		{"dot is root", ".", "", nil},
		{"empty is root", "", "", nil},
		{"redundant slashes", "a//b///c", "a/b/c", nil},
		{"interior dot segments", "a/./b", "a/b", nil},
		{"interior parent resolves", "a/b/../c", "a/c", nil},
		{"trailing slash", "Photos/", "Photos", nil},
		{"spaces are fine", "My Documents/tax return.pdf", "My Documents/tax return.pdf", nil},

		// traversal
		{"bare parent", "..", "", ErrTraversal},
		{"parent prefix", "../etc/passwd", "", ErrTraversal},
		{"escaping parent", "a/../../etc/passwd", "", ErrTraversal},
		{"absolute escape", "/../etc/passwd", "", ErrTraversal},
		{"deep escape", "a/b/../../../x", "", ErrTraversal},
		{"backslash traversal", `..\..\windows\system32`, "", ErrTraversal},
		{"mixed separator traversal", `a\..\..\b`, "", ErrTraversal},

		// control characters
		{"nul byte", "a\x00b", "", ErrControlChar},
		{"newline", "a\nb", "", ErrControlChar},
		{"tab", "a\tb", "", ErrControlChar},
		{"escape char", "a\x1bb", "", ErrControlChar},

		// sidecar
		{"sidecar root", ".yf", "", ErrReservedName},
		{"sidecar nested", ".yf/trash/x", "", ErrReservedName},
		{"sidecar deeper", "Photos/.yf/thumb.jpg", "", ErrReservedName},
		{"sidecar lookalike is allowed", ".yfx", ".yfx", nil},

		// zfs snapshot directory
		{"snapshot dir", ".zfs", "", ErrReservedName},
		{"snapshot contents", ".zfs/snapshot/daily/a.txt", "", ErrReservedName},
		{"nested dataset snapshot dir", "Photos/.zfs/snapshot", "", ErrReservedName},
		{"snapshot lookalike is allowed", ".zfsx/a", ".zfsx/a", nil},

		// windows portability
		{"trailing space", "report ", "", ErrTrailingSpace},
		{"trailing dot", "report.", "", ErrTrailingSpace},
		{"trailing space midpath", "a/b /c", "", ErrTrailingSpace},

		// dotfiles are ordinary files, not hidden from the API
		{"dotfile", ".bashrc", ".bashrc", nil},
		{"nested dotfile", "config/.env.example", "config/.env.example", nil},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := CleanPath(tt.in)
			if tt.err != nil {
				if !errors.Is(err, tt.err) {
					t.Fatalf("CleanPath(%q) error = %v, want %v", tt.in, err, tt.err)
				}
				return
			}
			if err != nil {
				t.Fatalf("CleanPath(%q) unexpected error: %v", tt.in, err)
			}
			if got != tt.want {
				t.Errorf("CleanPath(%q) = %q, want %q", tt.in, got, tt.want)
			}
		})
	}
}

// A cleaned path must never escape its root when joined onto one. This is the
// property that actually matters; the table above is a proxy for it.
func TestCleanPathNeverEscapes(t *testing.T) {
	inputs := []string{
		"..", "../..", "a/../..", "/../..", `..\..`,
		"....//....//", "a/b/c/../../../../..", "./../.", "/..",
		"%2e%2e/", "..;/", "a/..%2f..", strings.Repeat("../", 64) + "etc/passwd",
	}
	for _, in := range inputs {
		got, err := CleanPath(in)
		if err != nil {
			continue // rejected outright, which is fine
		}
		if got == ".." || strings.HasPrefix(got, "../") || strings.HasPrefix(got, "/") {
			t.Errorf("CleanPath(%q) = %q, which escapes the root", in, got)
		}
	}
}

// macOS transmits decomposed Unicode; the server stores composed. Both spellings
// of the same name must land on one path or clients create invisible duplicates.
func TestCleanPathNormalizesUnicode(t *testing.T) {
	composed := "café/résumé.pdf"      // é as one rune
	decomposed := "café/résumé.pdf" // e + combining acute

	gotC, err := CleanPath(composed)
	if err != nil {
		t.Fatal(err)
	}
	gotD, err := CleanPath(decomposed)
	if err != nil {
		t.Fatal(err)
	}
	if gotC != gotD {
		t.Errorf("NFC and NFD forms diverged:\n composed   = %q\n decomposed = %q", gotC, gotD)
	}
	if gotC != composed {
		t.Errorf("expected NFC output %q, got %q", composed, gotC)
	}
}

func TestCleanPathLengthLimits(t *testing.T) {
	if _, err := CleanPath(strings.Repeat("a", MaxPathBytes+1)); !errors.Is(err, ErrPathTooLong) {
		t.Errorf("oversized path: got %v, want ErrPathTooLong", err)
	}
	if _, err := CleanPath(strings.Repeat("a", MaxNameBytes+1)); !errors.Is(err, ErrNameTooLong) {
		t.Errorf("oversized component: got %v, want ErrNameTooLong", err)
	}
	// exactly at the component limit is allowed
	if _, err := CleanPath(strings.Repeat("a", MaxNameBytes)); err != nil {
		t.Errorf("component at limit should be accepted, got %v", err)
	}
}

func TestIsHidden(t *testing.T) {
	tests := map[string]bool{
		".yf":              true,
		".yf/trash":        true,
		".yf/thumbs/a.jpg": true,
		".yfx":             false,
		"Photos":           false,
		"":                 false,
		"a/.yf":            false, // CleanPath rejects these before they reach here
		".zfs":             true,
		".zfs/snapshot/x":  true,
		"a/.zfs":           true, // a nested dataset's own snapshot directory
		"a/.zfs/snapshot":  true,
		".zfsx":            false,
		"a/b.zfs":          false,
	}
	for in, want := range tests {
		if got := IsHidden(in); got != want {
			t.Errorf("IsHidden(%q) = %v, want %v", in, got, want)
		}
	}
}

func TestJoin(t *testing.T) {
	tests := []struct {
		parent, child, want string
		wantErr             bool
	}{
		{"", "file.txt", "file.txt", false},
		{"Photos", "img.jpg", "Photos/img.jpg", false},
		{"a/b", "c.txt", "a/b/c.txt", false},
		{"Photos", "..", "", true},
		{"Photos", "../escape", "", true},
		{"Photos", "a/b", "", true}, // child must be a single component
		{"Photos", `a\b`, "", true}, // including with a backslash
		{"Photos", ".yf", "", true},
	}
	for _, tt := range tests {
		got, err := Join(tt.parent, tt.child)
		if tt.wantErr {
			if err == nil {
				t.Errorf("Join(%q, %q) = %q, want error", tt.parent, tt.child, got)
			}
			continue
		}
		if err != nil {
			t.Errorf("Join(%q, %q) unexpected error: %v", tt.parent, tt.child, err)
			continue
		}
		if got != tt.want {
			t.Errorf("Join(%q, %q) = %q, want %q", tt.parent, tt.child, got, tt.want)
		}
	}
}

func TestUnsyncableReason(t *testing.T) {
	unsyncable := []string{"CON", "con.txt", "NUL", "LPT1.log", "aux", "file:name", "what?.txt", "trailing "}
	for _, name := range unsyncable {
		if UnsyncableReason(name) == "" {
			t.Errorf("UnsyncableReason(%q) = \"\", want a reason", name)
		}
	}
	portable := []string{"README.md", "img.jpg", "console.log", "auxiliary.txt", "Photos"}
	for _, name := range portable {
		if r := UnsyncableReason(name); r != "" {
			t.Errorf("UnsyncableReason(%q) = %q, want \"\"", name, r)
		}
	}
}
