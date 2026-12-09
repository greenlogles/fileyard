package dav

import (
	"context"
	"testing"

	"github.com/greenlogles/fileyard/internal/index"
)

// WebDAV publishes through its own staging file and rename, so it needs the
// same guarantee as the app's write path: replacing a file always yields a new
// etag, even for same-size content written within one filesystem clock tick.
func TestSameSizeDAVWritesPublishDistinctETags(t *testing.T) {
	fs, _, _, slug := newQuotaFixture(t)
	seen := map[string]bool{}
	for i := 0; i < 50; i++ {
		if err := writeThroughDAV(t, fs, slug+"/same.txt", "abc"); err != nil {
			t.Fatal(err)
		}
		fi, err := fs.Stat(context.Background(), slug+"/same.txt")
		if err != nil {
			t.Fatal(err)
		}
		etag := index.MakeETag(fi.Size(), fi.ModTime())
		if seen[etag] {
			t.Fatalf("write %d republished etag %q", i, etag)
		}
		seen[etag] = true
	}
}
