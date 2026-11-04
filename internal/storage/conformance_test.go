package storage

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/greenlogles/fileyard/internal/s3"
)

// Every backend has to behave the same way, or a feature written against the
// local one breaks on the other in a way only a user notices. These tests are
// written once and run against each implementation.
//
// The S3 pass needs a real server, since object-store semantics cannot be
// faked convincingly enough to be worth trusting:
//
//	FILEYARD_TEST_S3_ENDPOINT=http://127.0.0.1:19000 \
//	  FILEYARD_TEST_S3_KEY=... FILEYARD_TEST_S3_SECRET=... go test ./internal/storage/
func eachBackend(t *testing.T, fn func(t *testing.T, b Backend)) {
	t.Helper()

	t.Run("local", func(t *testing.T) {
		b, err := NewLocal(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		fn(t, b)
	})

	t.Run("s3", func(t *testing.T) {
		endpoint := os.Getenv("FILEYARD_TEST_S3_ENDPOINT")
		if endpoint == "" {
			t.Skip("set FILEYARD_TEST_S3_ENDPOINT to run the S3 conformance pass")
		}
		bucket := fmt.Sprintf("fileyard-conf-%d", time.Now().UnixNano())
		client, err := s3.New(s3.Config{
			Endpoint:  endpoint,
			Bucket:    bucket,
			AccessKey: os.Getenv("FILEYARD_TEST_S3_KEY"),
			SecretKey: os.Getenv("FILEYARD_TEST_S3_SECRET"),
			PathStyle: true,
		}, nil)
		if err != nil {
			t.Fatal(err)
		}
		if err := createBucket(client); err != nil {
			t.Fatalf("create bucket: %v", err)
		}
		b, err := NewS3(S3Config{Client: client, StageDir: t.TempDir()})
		if err != nil {
			t.Fatal(err)
		}
		fn(t, b)
	})
}

// createBucket exists only for tests; the application is given a bucket.
func createBucket(c *s3.Client) error {
	req, err := http.NewRequest(http.MethodPut, c.Endpoint()+"/"+bucketOf(c), nil)
	if err != nil {
		return err
	}
	req.ContentLength = 0
	s3.Sign(req, s3.Credentials{
		AccessKey: os.Getenv("FILEYARD_TEST_S3_KEY"),
		SecretKey: os.Getenv("FILEYARD_TEST_S3_SECRET"),
	}, "us-east-1", s3.EmptyPayload, time.Now())
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return fmt.Errorf("HTTP %d: %s", resp.StatusCode, body)
	}
	return nil
}

func bucketOf(c *s3.Client) string { return c.Bucket() }

// plantSidecarFile writes inside .yf without going through the backend, which
// would refuse. Each implementation needs its own route to do so.
func plantSidecarFile(t *testing.T, b Backend, p string) {
	t.Helper()
	switch impl := b.(type) {
	case *Local:
		full := filepath.Join(impl.Root(), filepath.FromSlash(p))
		if err := os.MkdirAll(filepath.Dir(full), 0o750); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte("x"), 0o640); err != nil {
			t.Fatal(err)
		}
	case *S3:
		if err := impl.client.Put(context.Background(), impl.prefix+p,
			strings.NewReader("x"), 1, ""); err != nil {
			t.Fatal(err)
		}
	default:
		t.Fatalf("no way to plant a sidecar file for %T", b)
	}
}

func writeBackendFile(t *testing.T, b Backend, p, body string) {
	t.Helper()
	w, err := b.Create(context.Background(), p)
	if err != nil {
		t.Fatalf("create %q: %v", p, err)
	}
	if _, err := io.WriteString(w, body); err != nil {
		t.Fatalf("write %q: %v", p, err)
	}
	if err := w.Close(); err != nil {
		t.Fatalf("close %q: %v", p, err)
	}
}

func readBackendFile(t *testing.T, b Backend, p string) string {
	t.Helper()
	rc, err := b.Open(context.Background(), p, 0, -1)
	if err != nil {
		t.Fatalf("open %q: %v", p, err)
	}
	defer rc.Close()
	got, err := io.ReadAll(rc)
	if err != nil {
		t.Fatalf("read %q: %v", p, err)
	}
	return string(got)
}

func TestBackendWriteReadStat(t *testing.T) {
	eachBackend(t, func(t *testing.T, b Backend) {
		ctx := context.Background()
		writeBackendFile(t, b, "docs/report.txt", "hello")

		if got := readBackendFile(t, b, "docs/report.txt"); got != "hello" {
			t.Errorf("body = %q, want hello", got)
		}

		fi, err := b.Stat(ctx, "docs/report.txt")
		if err != nil {
			t.Fatalf("stat file: %v", err)
		}
		if fi.IsDir || fi.Size != 5 || fi.Name != "report.txt" || fi.Path != "docs/report.txt" {
			t.Errorf("stat = %+v", fi)
		}
		if !fi.IsRegular() {
			t.Error("a written file must be regular, or it is skipped by scans and zips")
		}

		// The parent directory has to exist even though nothing created it.
		di, err := b.Stat(ctx, "docs")
		if err != nil {
			t.Fatalf("stat implied dir: %v", err)
		}
		if !di.IsDir {
			t.Error("docs is not reported as a directory")
		}
	})
}

func TestBackendRangeRead(t *testing.T) {
	eachBackend(t, func(t *testing.T, b Backend) {
		ctx := context.Background()
		writeBackendFile(t, b, "r.bin", "0123456789")

		rc, err := b.Open(ctx, "r.bin", 3, 4)
		if err != nil {
			t.Fatal(err)
		}
		defer rc.Close()
		got, _ := io.ReadAll(rc)
		if string(got) != "3456" {
			t.Errorf("range read = %q, want 3456", got)
		}
	})
}

func TestBackendListOrdersDirsFirst(t *testing.T) {
	eachBackend(t, func(t *testing.T, b Backend) {
		ctx := context.Background()
		writeBackendFile(t, b, "beta.txt", "x")
		writeBackendFile(t, b, "Alpha.txt", "x")
		writeBackendFile(t, b, "zdir/inner.txt", "x")
		writeBackendFile(t, b, "adir/inner.txt", "x")

		entries, err := b.List(ctx, "")
		if err != nil {
			t.Fatal(err)
		}
		var names []string
		for _, e := range entries {
			names = append(names, e.Name)
		}
		want := []string{"adir", "zdir", "Alpha.txt", "beta.txt"}
		if len(names) != len(want) {
			t.Fatalf("listing = %v, want %v", names, want)
		}
		for i := range want {
			if names[i] != want[i] {
				t.Errorf("listing = %v, want %v (directories first, then case-insensitive)", names, want)
			}
		}
	})
}

// The sidecar must be invisible at the lowest level, so no handler can leak it.
func TestBackendHidesSidecar(t *testing.T) {
	eachBackend(t, func(t *testing.T, b Backend) {
		ctx := context.Background()
		writeBackendFile(t, b, "visible.txt", "x")
		// Planted out-of-band on purpose: CleanPath refuses a sidecar path
		// outright, so the backend can never be asked to write one. The case
		// that matters is content already there -- put by the trash, the
		// thumbnailer, or a previous version of this program -- staying
		// invisible to listings and walks.
		plantSidecarFile(t, b, ".yf/trash/secret.txt")

		entries, err := b.List(ctx, "")
		if err != nil {
			t.Fatal(err)
		}
		for _, e := range entries {
			if e.Name == ".yf" {
				t.Error("the sidecar appears in a listing")
			}
		}

		var walked []string
		if err := b.Walk(ctx, "", func(fi FileInfo) error {
			walked = append(walked, fi.Path)
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		for _, p := range walked {
			if strings.HasPrefix(p, ".yf") {
				t.Errorf("walk visited %q inside the sidecar", p)
			}
		}
		if len(walked) != 1 || walked[0] != "visible.txt" {
			t.Errorf("walk = %v, want [visible.txt]", walked)
		}
	})
}

func TestBackendMkdirAndEmptyDirectory(t *testing.T) {
	eachBackend(t, func(t *testing.T, b Backend) {
		ctx := context.Background()
		if err := b.Mkdir(ctx, "empty"); err != nil {
			t.Fatalf("mkdir: %v", err)
		}

		fi, err := b.Stat(ctx, "empty")
		if err != nil {
			t.Fatalf("stat after mkdir: %v", err)
		}
		if !fi.IsDir {
			t.Error("mkdir did not produce a directory")
		}

		// An empty directory lists as empty, and is not a not-found error.
		entries, err := b.List(ctx, "empty")
		if err != nil {
			t.Fatalf("list empty dir: %v", err)
		}
		if len(entries) != 0 {
			t.Errorf("empty dir listed %d entries", len(entries))
		}

		if err := b.Mkdir(ctx, "empty"); !errors.Is(err, ErrExists) {
			t.Errorf("second mkdir = %v, want ErrExists", err)
		}
	})
}

func TestBackendRenameFileAndDirectory(t *testing.T) {
	eachBackend(t, func(t *testing.T, b Backend) {
		ctx := context.Background()
		writeBackendFile(t, b, "a.txt", "content")

		if err := b.Rename(ctx, "a.txt", "b.txt"); err != nil {
			t.Fatalf("rename file: %v", err)
		}
		if got := readBackendFile(t, b, "b.txt"); got != "content" {
			t.Errorf("after rename body = %q", got)
		}
		if _, err := b.Stat(ctx, "a.txt"); !errors.Is(err, ErrNotFound) {
			t.Errorf("original still present: %v", err)
		}

		writeBackendFile(t, b, "dir/one.txt", "1")
		writeBackendFile(t, b, "dir/sub/two.txt", "2")
		if err := b.Rename(ctx, "dir", "moved"); err != nil {
			t.Fatalf("rename dir: %v", err)
		}
		if got := readBackendFile(t, b, "moved/one.txt"); got != "1" {
			t.Errorf("moved/one.txt = %q", got)
		}
		if got := readBackendFile(t, b, "moved/sub/two.txt"); got != "2" {
			t.Errorf("moved/sub/two.txt = %q", got)
		}
		if _, err := b.Stat(ctx, "dir/one.txt"); !errors.Is(err, ErrNotFound) {
			t.Errorf("original tree survived the move: %v", err)
		}
	})
}

func TestBackendRenameRefusals(t *testing.T) {
	eachBackend(t, func(t *testing.T, b Backend) {
		ctx := context.Background()
		writeBackendFile(t, b, "tree/file.txt", "x")
		writeBackendFile(t, b, "taken.txt", "x")

		if err := b.Rename(ctx, "tree", "tree/inner"); err == nil {
			t.Error("moving a directory into its own subtree was allowed")
		}
		writeBackendFile(t, b, "other.txt", "y")
		if err := b.Rename(ctx, "other.txt", "taken.txt"); !errors.Is(err, ErrExists) {
			t.Errorf("rename onto an existing path = %v, want ErrExists", err)
		}
	})
}

func TestBackendRemoveSemantics(t *testing.T) {
	eachBackend(t, func(t *testing.T, b Backend) {
		ctx := context.Background()
		writeBackendFile(t, b, "keep/inner.txt", "x")
		writeBackendFile(t, b, "gone.txt", "x")

		if err := b.Remove(ctx, "gone.txt"); err != nil {
			t.Fatalf("remove file: %v", err)
		}
		if _, err := b.Stat(ctx, "gone.txt"); !errors.Is(err, ErrNotFound) {
			t.Errorf("file survived removal: %v", err)
		}

		if err := b.Remove(ctx, "keep"); !errors.Is(err, ErrNotEmpty) {
			t.Errorf("removing a non-empty directory = %v, want ErrNotEmpty", err)
		}

		if err := b.RemoveAll(ctx, "keep"); err != nil {
			t.Fatalf("remove tree: %v", err)
		}
		if _, err := b.Stat(ctx, "keep/inner.txt"); !errors.Is(err, ErrNotFound) {
			t.Errorf("tree survived RemoveAll: %v", err)
		}
	})
}

// The root is not deletable by any route; a bug here empties someone's space.
func TestBackendRefusesToDestroyTheRoot(t *testing.T) {
	eachBackend(t, func(t *testing.T, b Backend) {
		ctx := context.Background()
		writeBackendFile(t, b, "important.txt", "x")

		if err := b.RemoveAll(ctx, ""); err == nil {
			t.Error("RemoveAll on the root was allowed")
		}
		if err := b.Remove(ctx, ""); err == nil {
			t.Error("Remove on the root was allowed")
		}
		if got := readBackendFile(t, b, "important.txt"); got != "x" {
			t.Error("the root operation damaged the space")
		}
	})
}

func TestBackendOpenMissing(t *testing.T) {
	eachBackend(t, func(t *testing.T, b Backend) {
		if _, err := b.Open(context.Background(), "nope.txt", 0, -1); !errors.Is(err, ErrNotFound) {
			t.Errorf("open missing = %v, want ErrNotFound", err)
		}
	})
}

// An aborted write must leave the previous content exactly as it was. This is
// the invariant every upload depends on.
func TestBackendAbortLeavesDestinationUntouched(t *testing.T) {
	eachBackend(t, func(t *testing.T, b Backend) {
		ctx := context.Background()
		writeBackendFile(t, b, "doc.txt", "original")

		w, err := b.Create(ctx, "doc.txt")
		if err != nil {
			t.Fatal(err)
		}
		if _, err := io.WriteString(w, "replacement that never lands"); err != nil {
			t.Fatal(err)
		}
		if err := w.Abort(); err != nil {
			t.Fatalf("abort: %v", err)
		}
		if got := readBackendFile(t, b, "doc.txt"); got != "original" {
			t.Errorf("body after abort = %q, want original", got)
		}
	})
}

// A path that tries to climb above the root must be refused identically
// everywhere.
func TestBackendRefusesEscapingPaths(t *testing.T) {
	eachBackend(t, func(t *testing.T, b Backend) {
		ctx := context.Background()
		for _, p := range []string{"../escape.txt", "a/../../escape.txt", "..", "a/b/../../../x"} {
			if _, err := b.Create(ctx, p); err == nil {
				t.Errorf("Create(%q) was allowed", p)
			}
			if _, err := b.Stat(ctx, p); err == nil {
				t.Errorf("Stat(%q) was allowed", p)
			}
		}
	})
}

// A leading slash is URL-shaped input meaning "space root", not filesystem
// root, so it is stripped rather than rejected. The result must land inside the
// space -- the danger is not the slash, it is where the write ends up.
func TestBackendTreatsLeadingSlashAsSpaceRoot(t *testing.T) {
	eachBackend(t, func(t *testing.T, b Backend) {
		ctx := context.Background()
		writeBackendFile(t, b, "/etc/passwd", "not the real one")

		fi, err := b.Stat(ctx, "etc/passwd")
		if err != nil {
			t.Fatalf("the write did not land at etc/passwd inside the space: %v", err)
		}
		if fi.Path != "etc/passwd" {
			t.Errorf("path = %q, want etc/passwd", fi.Path)
		}
		// And it is reachable only from inside the space.
		entries, err := b.List(ctx, "")
		if err != nil {
			t.Fatal(err)
		}
		found := false
		for _, e := range entries {
			if e.Name == "etc" && e.IsDir {
				found = true
			}
		}
		if !found {
			t.Error("etc/ is not a normal directory of the space")
		}
	})
}

func TestBackendCapabilitiesAreDeclared(t *testing.T) {
	eachBackend(t, func(t *testing.T, b Backend) {
		caps := b.Capabilities()
		note := b.Unsupported(CapVersioning)
		if caps.Has(CapVersioning) {
			if note != "" {
				t.Error("a supported capability must not carry an explanation")
			}
			return
		}
		if note == "" {
			t.Error("an unsupported capability must explain itself")
		}
	})
}

// ---- sidecar --------------------------------------------------------------

// The trash is a move into the sidecar and back. It has to behave the same on
// both backends, including the awkward cases: restoring over something that
// now exists, and trashing a whole folder.
func TestBackendSidecarRoundTrip(t *testing.T) {
	eachBackend(t, func(t *testing.T, b Backend) {
		ctx := context.Background()
		sc, ok := b.(SidecarStore)
		if !ok {
			t.Fatalf("%T cannot hold a sidecar, so it cannot support the trash", b)
		}
		writeBackendFile(t, b, "notes.txt", "keep me")

		if err := sc.SidecarMoveIn(ctx, "notes.txt", "trash/item1/notes.txt"); err != nil {
			t.Fatalf("move in: %v", err)
		}
		// Gone from the visible tree...
		if _, err := b.Stat(ctx, "notes.txt"); !errors.Is(err, ErrNotFound) {
			t.Errorf("the file is still visible after being trashed: %v", err)
		}
		// ...and invisible to a listing, since the sidecar is hidden.
		entries, err := b.List(ctx, "")
		if err != nil {
			t.Fatal(err)
		}
		if len(entries) != 0 {
			t.Errorf("listing after trashing = %v, want empty", entries)
		}

		// Still enumerable through the sidecar, which is how the trash view works.
		items, err := sc.SidecarList(ctx, "trash/item1")
		if err != nil {
			t.Fatalf("sidecar list: %v", err)
		}
		if len(items) != 1 || items[0].Name != "notes.txt" {
			t.Fatalf("sidecar list = %+v, want one notes.txt", items)
		}

		if err := sc.SidecarMoveOut(ctx, "trash/item1/notes.txt", "notes.txt"); err != nil {
			t.Fatalf("move out: %v", err)
		}
		if got := readBackendFile(t, b, "notes.txt"); got != "keep me" {
			t.Errorf("restored body = %q", got)
		}
	})
}

func TestBackendSidecarRefusesToRestoreOverSomethingElse(t *testing.T) {
	eachBackend(t, func(t *testing.T, b Backend) {
		ctx := context.Background()
		sc := b.(SidecarStore)
		writeBackendFile(t, b, "doc.txt", "old")

		if err := sc.SidecarMoveIn(ctx, "doc.txt", "trash/i/doc.txt"); err != nil {
			t.Fatal(err)
		}
		// Someone creates a new file at the same path before restoring.
		writeBackendFile(t, b, "doc.txt", "new")

		if err := sc.SidecarMoveOut(ctx, "trash/i/doc.txt", "doc.txt"); !errors.Is(err, ErrExists) {
			t.Errorf("restore over an existing file = %v, want ErrExists", err)
		}
		if got := readBackendFile(t, b, "doc.txt"); got != "new" {
			t.Errorf("the restore clobbered the newer file: %q", got)
		}
	})
}

func TestBackendSidecarHandlesFolders(t *testing.T) {
	eachBackend(t, func(t *testing.T, b Backend) {
		ctx := context.Background()
		sc := b.(SidecarStore)
		writeBackendFile(t, b, "project/a.txt", "1")
		writeBackendFile(t, b, "project/sub/b.txt", "2")

		if err := sc.SidecarMoveIn(ctx, "project", "trash/p"); err != nil {
			t.Fatalf("trash a folder: %v", err)
		}
		if _, err := b.Stat(ctx, "project/a.txt"); !errors.Is(err, ErrNotFound) {
			t.Errorf("folder contents survived trashing: %v", err)
		}

		if err := sc.SidecarMoveOut(ctx, "trash/p", "project"); err != nil {
			t.Fatalf("restore a folder: %v", err)
		}
		if got := readBackendFile(t, b, "project/a.txt"); got != "1" {
			t.Errorf("project/a.txt = %q", got)
		}
		if got := readBackendFile(t, b, "project/sub/b.txt"); got != "2" {
			t.Errorf("project/sub/b.txt = %q", got)
		}
	})
}

func TestBackendSidecarRemoveAll(t *testing.T) {
	eachBackend(t, func(t *testing.T, b Backend) {
		ctx := context.Background()
		sc := b.(SidecarStore)
		writeBackendFile(t, b, "gone.txt", "x")
		if err := sc.SidecarMoveIn(ctx, "gone.txt", "trash/g/gone.txt"); err != nil {
			t.Fatal(err)
		}
		if err := sc.SidecarRemoveAll(ctx, "trash/g"); err != nil {
			t.Fatalf("empty the trash: %v", err)
		}
		if items, err := sc.SidecarList(ctx, "trash/g"); err == nil && len(items) > 0 {
			t.Errorf("trash item survived: %+v", items)
		}
	})
}

// A sidecar path is the application's own, but it must still be impossible to
// aim one outside the sidecar.
func TestBackendSidecarRefusesTraversal(t *testing.T) {
	eachBackend(t, func(t *testing.T, b Backend) {
		ctx := context.Background()
		sc := b.(SidecarStore)
		writeBackendFile(t, b, "f.txt", "x")

		for _, rel := range []string{"../escape", "trash/../../escape", "", "/"} {
			if err := sc.SidecarMoveIn(ctx, "f.txt", rel); err == nil {
				t.Errorf("SidecarMoveIn to %q was allowed", rel)
			}
		}
		if got := readBackendFile(t, b, "f.txt"); got != "x" {
			t.Error("a refused sidecar move still damaged the file")
		}
	})
}

func TestBackendLocalScratchIsUsable(t *testing.T) {
	eachBackend(t, func(t *testing.T, b Backend) {
		dir := b.LocalScratch()
		if dir == "" {
			t.Fatal("no scratch directory; uploads and thumbnails have nowhere to go")
		}
		if err := os.MkdirAll(dir, 0o750); err != nil {
			t.Fatalf("scratch dir unusable: %v", err)
		}
		f, err := os.CreateTemp(dir, "probe-*")
		if err != nil {
			t.Fatalf("cannot stage in the scratch dir: %v", err)
		}
		f.Close()
		os.Remove(f.Name())
	})
}
