package cfapi

import (
	"strings"
	"testing"
	"time"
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

func TestRelFromNormalizedPathOrdinaryFile(t *testing.T) {
	root := `\Device\HarddiskVolume3\Users\alex\AppData\Local\Temp\fileyard-abc123`
	normalized := `\Device\HarddiskVolume3\Users\alex\AppData\Local\Temp\fileyard-abc123\Documents\report.pdf`
	got, err := relFromNormalizedPath(normalized, root)
	if err != nil {
		t.Fatalf("relFromNormalizedPath: %v", err)
	}
	if got != "Documents/report.pdf" {
		t.Errorf("got %q", got)
	}
}

func TestRelFromNormalizedPathMountRootItself(t *testing.T) {
	root := `\Device\HarddiskVolume3\Users\alex\AppData\Local\Temp\fileyard-abc123`
	normalized := `\Device\HarddiskVolume3\Users\alex\AppData\Local\Temp\fileyard-abc123`
	got, err := relFromNormalizedPath(normalized, root)
	if err != nil {
		t.Fatalf("relFromNormalizedPath: %v", err)
	}
	if got != "" {
		t.Errorf("got %q, want empty (the mount root)", got)
	}
}

func TestRelFromNormalizedPathRejectsOutsideMount(t *testing.T) {
	root := `\Device\HarddiskVolume3\Users\alex\AppData\Local\Temp\fileyard-abc123`
	normalized := `\Device\HarddiskVolume3\Users\alex\Documents\somethingElse.txt`
	if _, err := relFromNormalizedPath(normalized, root); err == nil {
		t.Error("relFromNormalizedPath succeeded for a path outside the mount root")
	}
}

// A sibling folder that merely shares the mount root as a string prefix
// (fileyard-abc123-old vs fileyard-abc123) must not be treated as being under
// the mount -- this is the same class of bug descend's own "/" check
// guards against.
func TestRelFromNormalizedPathRejectsPrefixCollision(t *testing.T) {
	root := `\Device\HarddiskVolume3\Users\alex\AppData\Local\Temp\fileyard-abc123`
	normalized := `\Device\HarddiskVolume3\Users\alex\AppData\Local\Temp\fileyard-abc123-old\file.txt`
	if _, err := relFromNormalizedPath(normalized, root); err == nil {
		t.Error("relFromNormalizedPath accepted a sibling directory that merely shares a string prefix")
	}
}

func TestRelFromNormalizedPathRejectsEmpty(t *testing.T) {
	if _, err := relFromNormalizedPath("", `\Device\HarddiskVolume3\Users\alex\fileyard`); err == nil {
		t.Error("relFromNormalizedPath succeeded on an empty NormalizedPath")
	}
}

func TestRelFromNormalizedPathIsCaseInsensitive(t *testing.T) {
	root := `\Device\HarddiskVolume3\Users\Alex\FileYard`
	normalized := `\device\harddiskvolume3\users\alex\fileyard\REPORT.PDF`
	got, err := relFromNormalizedPath(normalized, root)
	if err != nil || got != "REPORT.PDF" {
		t.Errorf("relFromNormalizedPath = %q, %v", got, err)
	}
}

func TestRelFromVolumePathHandlesRenameSource(t *testing.T) {
	root := "/Users/alex/AppData/Local/Temp/fileyard-abc123"
	source := `\Users\alex\AppData\Local\Temp\fileyard-abc123\Documents\report.pdf`
	got, err := relFromVolumePath(source, root)
	if err != nil || got != "Documents/report.pdf" {
		t.Errorf("relFromVolumePath = %q, %v", got, err)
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

func TestPairLocalRenamesMatchesAUniqueSizeAndModtime(t *testing.T) {
	mtime := time.Now()
	deleted := []renameCandidate{{rel: "old/photo.jpg", size: 1000, modTime: mtime}}
	created := []renameCandidate{{rel: "new/photo.jpg", size: 1000, modTime: mtime}}

	got := pairLocalRenames(deleted, created)
	if got["new/photo.jpg"] != "old/photo.jpg" {
		t.Errorf("pairLocalRenames = %v, want new/photo.jpg -> old/photo.jpg", got)
	}
}

func TestPairLocalRenamesToleratesSmallModtimeSlop(t *testing.T) {
	mtime := time.Now()
	deleted := []renameCandidate{{rel: "old.jpg", size: 1000, modTime: mtime}}
	created := []renameCandidate{{rel: "new.jpg", size: 1000, modTime: mtime.Add(time.Second)}}

	got := pairLocalRenames(deleted, created)
	if got["new.jpg"] != "old.jpg" {
		t.Errorf("pairLocalRenames = %v, want a match despite 1s of slop", got)
	}
}

func TestPairLocalRenamesRejectsASizeMismatch(t *testing.T) {
	mtime := time.Now()
	deleted := []renameCandidate{{rel: "old.jpg", size: 1000, modTime: mtime}}
	created := []renameCandidate{{rel: "new.jpg", size: 2000, modTime: mtime}}

	if got := pairLocalRenames(deleted, created); len(got) != 0 {
		t.Errorf("pairLocalRenames = %v, want no match for differing sizes", got)
	}
}

func TestPairLocalRenamesRejectsAStaleModtime(t *testing.T) {
	mtime := time.Now()
	deleted := []renameCandidate{{rel: "old.jpg", size: 1000, modTime: mtime}}
	created := []renameCandidate{{rel: "new.jpg", size: 1000, modTime: mtime.Add(time.Hour)}}

	if got := pairLocalRenames(deleted, created); len(got) != 0 {
		t.Errorf("pairLocalRenames = %v, want no match for a modtime an hour apart", got)
	}
}

// Two deleted files sharing a size+mtime make the match ambiguous for a
// created file that fits both -- the whole point of the timid heuristic is
// to leave this as a plain delete-and-create rather than attach the new
// file's identity to whichever old one happened to be found first.
func TestPairLocalRenamesLeavesAnAmbiguousDeletedSideUnpaired(t *testing.T) {
	mtime := time.Now()
	deleted := []renameCandidate{
		{rel: "old1.jpg", size: 1000, modTime: mtime},
		{rel: "old2.jpg", size: 1000, modTime: mtime},
	}
	created := []renameCandidate{{rel: "new.jpg", size: 1000, modTime: mtime}}

	if got := pairLocalRenames(deleted, created); len(got) != 0 {
		t.Errorf("pairLocalRenames = %v, want no match: two deleted candidates fit the same created one", got)
	}
}

// The mirror case: two created files both fit the same deleted one, so
// neither may claim it.
func TestPairLocalRenamesLeavesAnAmbiguousCreatedSideUnpaired(t *testing.T) {
	mtime := time.Now()
	deleted := []renameCandidate{{rel: "old.jpg", size: 1000, modTime: mtime}}
	created := []renameCandidate{
		{rel: "new1.jpg", size: 1000, modTime: mtime},
		{rel: "new2.jpg", size: 1000, modTime: mtime},
	}

	if got := pairLocalRenames(deleted, created); len(got) != 0 {
		t.Errorf("pairLocalRenames = %v, want no match: one deleted candidate fits two created ones", got)
	}
}

// A zero-byte file is excluded even when both sides agree exactly -- an
// empty placeholder is never dehydrated (there is nothing to fetch), so a
// plain delete-and-create is always safe for it, and matching by size alone
// would pair unrelated empty files far too readily.
func TestPairLocalRenamesNeverMatchesZeroByteFiles(t *testing.T) {
	mtime := time.Now()
	deleted := []renameCandidate{{rel: "old.txt", size: 0, modTime: mtime}}
	created := []renameCandidate{{rel: "new.txt", size: 0, modTime: mtime}}

	if got := pairLocalRenames(deleted, created); len(got) != 0 {
		t.Errorf("pairLocalRenames = %v, want zero-byte files left unpaired", got)
	}
}

func TestPairLocalRenamesHandlesMultipleIndependentPairs(t *testing.T) {
	mtime := time.Now()
	deleted := []renameCandidate{
		{rel: "a-old.jpg", size: 1000, modTime: mtime},
		{rel: "b-old.iso", size: 5000, modTime: mtime},
	}
	created := []renameCandidate{
		{rel: "a-new.jpg", size: 1000, modTime: mtime},
		{rel: "b-new.iso", size: 5000, modTime: mtime},
	}

	got := pairLocalRenames(deleted, created)
	if got["a-new.jpg"] != "a-old.jpg" || got["b-new.iso"] != "b-old.iso" {
		t.Errorf("pairLocalRenames = %v, want both pairs matched independently", got)
	}
}
