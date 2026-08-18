package cfapi

import (
	"strings"
	"testing"
)

func TestCleanRelPathAcceptsAnOrdinaryPath(t *testing.T) {
	got, err := cleanRelPath("Documents/report.pdf", isWindowsAbs)
	if err != nil {
		t.Fatalf("cleanRelPath: %v", err)
	}
	if got != "Documents/report.pdf" {
		t.Errorf("got %q", got)
	}
}

func TestCleanRelPathNormalizesBackslashes(t *testing.T) {
	got, err := cleanRelPath(`Documents\report.pdf`, isWindowsAbs)
	if err != nil {
		t.Fatalf("cleanRelPath: %v", err)
	}
	if got != "Documents/report.pdf" {
		t.Errorf("got %q", got)
	}
}

func TestCleanRelPathRootIsEmptyString(t *testing.T) {
	for _, p := range []string{"", "/", "."} {
		got, err := cleanRelPath(p, isWindowsAbs)
		if err != nil {
			t.Fatalf("cleanRelPath(%q): %v", p, err)
		}
		if got != "" {
			t.Errorf("cleanRelPath(%q) = %q, want empty", p, got)
		}
	}
}

func TestCleanRelPathRejectsTraversal(t *testing.T) {
	cases := []string{"../secrets", "a/../../secrets", "..", "a/../.."}
	for _, p := range cases {
		if _, err := cleanRelPath(p, isWindowsAbs); err == nil {
			t.Errorf("cleanRelPath(%q) succeeded, want an escape error", p)
		}
	}
}

func TestCleanRelPathRejectsWindowsAbsolutePaths(t *testing.T) {
	cases := []string{`C:\Windows\System32\evil.dll`, "C:/Windows/System32"}
	for _, p := range cases {
		if _, err := cleanRelPath(p, isWindowsAbs); err == nil {
			t.Errorf("cleanRelPath(%q) succeeded, want an escape error", p)
		}
	}
}

// A single leading slash is normalization, not an absolute path -- the same
// convention diskfs.clean uses, since an engine-supplied path can arrive
// with one ("/Documents/report.pdf") without meaning to escape anything.
func TestCleanRelPathNormalizesALeadingSlash(t *testing.T) {
	got, err := cleanRelPath("/Documents/report.pdf", isWindowsAbs)
	if err != nil {
		t.Fatalf("cleanRelPath: %v", err)
	}
	if got != "Documents/report.pdf" {
		t.Errorf("got %q", got)
	}
}

func TestCleanRelPathRejectsNUL(t *testing.T) {
	if _, err := cleanRelPath("a\x00b", isWindowsAbs); err == nil {
		t.Error("cleanRelPath with a NUL byte succeeded, want an error")
	}
}

func TestIsWindowsAbs(t *testing.T) {
	cases := map[string]bool{
		"C:/Windows":        true,
		"c:/windows":        true,
		"/absolute":         true,
		"Documents/x":       false,
		"":                  false,
		"C":                 false,
		"CC:/notADriveThis": false,
	}
	for p, want := range cases {
		if got := isWindowsAbs(p); got != want {
			t.Errorf("isWindowsAbs(%q) = %v, want %v", p, got, want)
		}
	}
}

func TestRelFromVolumePathOrdinaryFile(t *testing.T) {
	rootVol := "/Users/alex/AppData/Local/Temp/dormer-abc123"
	normalized := `\Users\alex\AppData\Local\Temp\dormer-abc123\Documents\report.pdf`
	got, err := relFromVolumePath(normalized, rootVol)
	if err != nil {
		t.Fatalf("relFromVolumePath: %v", err)
	}
	if got != "Documents/report.pdf" {
		t.Errorf("got %q", got)
	}
}

func TestRelFromVolumePathMountRootItself(t *testing.T) {
	rootVol := "/Users/alex/AppData/Local/Temp/dormer-abc123"
	normalized := `\Users\alex\AppData\Local\Temp\dormer-abc123`
	got, err := relFromVolumePath(normalized, rootVol)
	if err != nil {
		t.Fatalf("relFromVolumePath: %v", err)
	}
	if got != "" {
		t.Errorf("got %q, want empty (the mount root)", got)
	}
}

func TestRelFromVolumePathRejectsOutsideMount(t *testing.T) {
	rootVol := "/Users/alex/AppData/Local/Temp/dormer-abc123"
	normalized := `\Users\alex\Documents\somethingElse.txt`
	if _, err := relFromVolumePath(normalized, rootVol); err == nil {
		t.Error("relFromVolumePath succeeded for a path outside the mount root")
	}
}

// A sibling folder that merely shares the mount root as a string prefix
// (dormer-abc123-old vs dormer-abc123) must not be treated as being under
// the mount -- this is the same class of bug descend's own "/" check
// guards against.
func TestRelFromVolumePathRejectsPrefixCollision(t *testing.T) {
	rootVol := "/Users/alex/AppData/Local/Temp/dormer-abc123"
	normalized := `\Users\alex\AppData\Local\Temp\dormer-abc123-old\file.txt`
	if _, err := relFromVolumePath(normalized, rootVol); err == nil {
		t.Error("relFromVolumePath accepted a sibling directory that merely shares a string prefix")
	}
}

func TestRelFromVolumePathRejectsEmpty(t *testing.T) {
	if _, err := relFromVolumePath("", "/Users/alex/dormer"); err == nil {
		t.Error("relFromVolumePath succeeded on an empty NormalizedPath")
	}
}

func TestDescendMovesAPathUnderTheRename(t *testing.T) {
	got, ok := descend("Docs/notes.txt", "Docs", "Archive")
	if !ok || got != "Archive/notes.txt" {
		t.Errorf("descend = %q, %v", got, ok)
	}
}

func TestDescendMovesTheRenamedPathItself(t *testing.T) {
	got, ok := descend("Docs", "Docs", "Archive")
	if !ok || got != "Archive" {
		t.Errorf("descend = %q, %v", got, ok)
	}
}

func TestDescendDoesNotSwallowASimilarlyNamedSibling(t *testing.T) {
	if _, ok := descend("Docs2/notes.txt", "Docs", "Archive"); ok {
		t.Error("descend treated Docs2 as being under Docs")
	}
}

func TestDescendIgnoresUnrelatedPaths(t *testing.T) {
	if _, ok := descend("Other/file.txt", "Docs", "Archive"); ok {
		t.Error("descend treated an unrelated path as being under Docs")
	}
}

func TestFileIdentityPrefersTheServerID(t *testing.T) {
	got := fileIdentity("file-42", "Documents/report.pdf")
	if string(got) != "file-42" {
		t.Errorf("got %q, want the server ID", got)
	}
}

func TestFileIdentityFallsBackToThePath(t *testing.T) {
	got := fileIdentity("", "Documents/report.pdf")
	if string(got) != "Documents/report.pdf" {
		t.Errorf("got %q, want the path", got)
	}
}

func TestFileIdentityIsNeverEmptyForANonEmptyPath(t *testing.T) {
	if got := fileIdentity("", "x"); len(got) == 0 {
		t.Error("fileIdentity returned an empty blob, which CfCreatePlaceholders documents as required for files")
	}
}

func TestFileIdentityIsCappedAtTheDocumentedLimit(t *testing.T) {
	long := strings.Repeat("a", placeholderMaxFileIdentityLength+1000)
	got := fileIdentity("", long)
	if len(got) != placeholderMaxFileIdentityLength {
		t.Errorf("len(fileIdentity(...)) = %d, want %d (CF_PLACEHOLDER_MAX_FILE_IDENTITY_LENGTH)", len(got), placeholderMaxFileIdentityLength)
	}
}
