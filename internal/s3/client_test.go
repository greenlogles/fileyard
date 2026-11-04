package s3

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"sync"
	"testing"
	"time"
)

// These tests run against a real S3-compatible server, because that is the only
// thing that can confirm a signature is correct. A hand-written signer either
// matches what the server computes byte for byte or every request fails, and no
// amount of self-consistent unit testing detects a shared misunderstanding.
//
//	docker run -d --rm --name s3 -p 127.0.0.1:19000:8333 \
//	  -e AWS_ACCESS_KEY_ID=fileyardtest -e AWS_SECRET_ACCESS_KEY=fileyardtest123 \
//	  chrislusf/seaweedfs:latest server -s3 -dir=/data \
//	  -volume.max=0 -master.volumeSizeLimitMB=64
//	FILEYARD_TEST_S3_ENDPOINT=http://127.0.0.1:19000 \
//	  FILEYARD_TEST_S3_KEY=fileyardtest FILEYARD_TEST_S3_SECRET=fileyardtest123 go test ./internal/s3/
func testClient(t *testing.T) *Client {
	t.Helper()
	endpoint := os.Getenv("FILEYARD_TEST_S3_ENDPOINT")
	if endpoint == "" {
		t.Skip("set FILEYARD_TEST_S3_ENDPOINT to run S3 integration tests")
	}
	bucket := fmt.Sprintf("fileyard-test-%d", time.Now().UnixNano())

	c, err := New(Config{
		Endpoint:  endpoint,
		Bucket:    bucket,
		AccessKey: os.Getenv("FILEYARD_TEST_S3_KEY"),
		SecretKey: os.Getenv("FILEYARD_TEST_S3_SECRET"),
		PathStyle: true,
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := makeBucket(c); err != nil {
		t.Fatalf("create bucket: %v", err)
	}
	return c
}

// makeBucket is test-only: the application never creates buckets, it is given
// one that already exists.
func makeBucket(c *Client) error {
	req, err := http.NewRequest(http.MethodPut, "", nil)
	if err != nil {
		return err
	}
	req.URL = c.url("", nil)
	req.Host = req.URL.Host
	req.ContentLength = 0
	resp, err := c.do(req, EmptyPayload)
	if err != nil {
		return err
	}
	resp.Body.Close()
	return nil
}

func put(t *testing.T, c *Client, key, body string) {
	t.Helper()
	if err := c.Put(context.Background(), key, strings.NewReader(body), int64(len(body)), "text/plain"); err != nil {
		t.Fatalf("put %q: %v", key, err)
	}
}

func TestPutHeadGetRoundTrip(t *testing.T) {
	c := testClient(t)
	ctx := context.Background()
	put(t, c, "docs/report.txt", "hello fileyard")

	info, err := c.Head(ctx, "docs/report.txt")
	if err != nil {
		t.Fatalf("head: %v", err)
	}
	if info.Size != 14 {
		t.Errorf("size = %d, want 14", info.Size)
	}
	if info.ETag == "" {
		t.Error("no ETag; the thumbnail cache is keyed on it")
	}
	if time.Since(info.LastModified) > time.Hour {
		t.Errorf("LastModified = %v, which is not a parsed timestamp", info.LastModified)
	}

	rc, err := c.Get(ctx, "docs/report.txt", 0, -1)
	if err != nil {
		t.Fatalf("get: %v", err)
	}
	defer rc.Close()
	got, _ := io.ReadAll(rc)
	if string(got) != "hello fileyard" {
		t.Errorf("body = %q", got)
	}
}

// Range reads are how the media player seeks and how a resumed download starts
// partway in, so an off-by-one here is user-visible corruption.
func TestGetRange(t *testing.T) {
	c := testClient(t)
	ctx := context.Background()
	put(t, c, "r.txt", "0123456789")

	tests := []struct {
		name           string
		offset, length int64
		want           string
	}{
		{"prefix", 0, 4, "0123"},
		{"middle", 3, 3, "345"},
		{"to end", 6, -1, "6789"},
		{"single byte", 9, 1, "9"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			rc, err := c.Get(ctx, "r.txt", tt.offset, tt.length)
			if err != nil {
				t.Fatal(err)
			}
			defer rc.Close()
			got, _ := io.ReadAll(rc)
			if string(got) != tt.want {
				t.Errorf("range(%d,%d) = %q, want %q", tt.offset, tt.length, got, tt.want)
			}
		})
	}
}

// Keys that are legal on disk but awkward to sign. A mistake in uriEncode shows
// up here as SignatureDoesNotMatch and nowhere else.
func TestKeysNeedingEncoding(t *testing.T) {
	c := testClient(t)
	ctx := context.Background()

	keys := []string{
		"a file with spaces.txt",
		"café/résumé.txt",
		"punct/!'()*&=+,;@$.txt",
		"percent/100%25.txt",
		"tilde~and-dash_and.dot",
		"emoji/📁/note.txt",
		"deep/a/b/c/d/e/f/g.txt",
	}
	for _, k := range keys {
		t.Run(k, func(t *testing.T) {
			body := "content of " + k
			if err := c.Put(ctx, k, strings.NewReader(body), int64(len(body)), ""); err != nil {
				t.Fatalf("put: %v", err)
			}
			rc, err := c.Get(ctx, k, 0, -1)
			if err != nil {
				t.Fatalf("get: %v", err)
			}
			defer rc.Close()
			got, _ := io.ReadAll(rc)
			if string(got) != body {
				t.Errorf("body = %q, want %q", got, body)
			}
		})
	}
}

// A delimiter turns a flat keyspace into a directory listing, which is what
// every browse request depends on.
func TestListWithDelimiterActsLikeADirectory(t *testing.T) {
	c := testClient(t)
	ctx := context.Background()
	for _, k := range []string{
		"top.txt",
		"dir/one.txt",
		"dir/two.txt",
		"dir/sub/three.txt",
		"other/four.txt",
	} {
		put(t, c, k, "x")
	}

	var objects []string
	var prefixes []string
	err := c.List(ctx, "", "/", func(p Page) error {
		for _, o := range p.Objects {
			objects = append(objects, o.Key)
		}
		prefixes = append(prefixes, p.Prefixes...)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}

	if len(objects) != 1 || objects[0] != "top.txt" {
		t.Errorf("root objects = %v, want [top.txt]", objects)
	}
	want := map[string]bool{"dir/": true, "other/": true}
	if len(prefixes) != 2 {
		t.Errorf("root prefixes = %v, want dir/ and other/", prefixes)
	}
	for _, p := range prefixes {
		if !want[p] {
			t.Errorf("unexpected prefix %q", p)
		}
	}

	// And one level down, the subdirectory appears as a prefix, not as objects.
	objects, prefixes = nil, nil
	err = c.List(ctx, "dir/", "/", func(p Page) error {
		for _, o := range p.Objects {
			objects = append(objects, o.Key)
		}
		prefixes = append(prefixes, p.Prefixes...)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(objects) != 2 {
		t.Errorf("dir/ objects = %v, want two", objects)
	}
	if len(prefixes) != 1 || prefixes[0] != "dir/sub/" {
		t.Errorf("dir/ prefixes = %v, want [dir/sub/]", prefixes)
	}
}

// No delimiter walks the whole subtree, which is what the scanner needs.
func TestListRecursive(t *testing.T) {
	c := testClient(t)
	ctx := context.Background()
	for _, k := range []string{"a/1.txt", "a/b/2.txt", "a/b/c/3.txt"} {
		put(t, c, k, "x")
	}

	var got []string
	if err := c.List(ctx, "a/", "", func(p Page) error {
		for _, o := range p.Objects {
			got = append(got, o.Key)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if len(got) != 3 {
		t.Errorf("recursive list = %v, want 3 keys", got)
	}
}

// A listing that stops at 1000 keys silently hides a user's files. This is the
// bug pagination exists to prevent, so it is worth the objects it costs.
func TestListPaginatesBeyondOnePage(t *testing.T) {
	if testing.Short() {
		t.Skip("creates 1001 objects")
	}
	c := testClient(t)
	ctx := context.Background()

	const n = 1001
	var wg sync.WaitGroup
	sem := make(chan struct{}, 32)
	errs := make(chan error, n)
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			key := fmt.Sprintf("many/%05d.txt", i)
			if err := c.Put(ctx, key, strings.NewReader("x"), 1, ""); err != nil {
				errs <- err
			}
		}(i)
	}
	wg.Wait()
	close(errs)
	if err := <-errs; err != nil {
		t.Fatalf("seeding: %v", err)
	}

	count := 0
	pages := 0
	if err := c.List(ctx, "many/", "", func(p Page) error {
		pages++
		count += len(p.Objects)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if count != n {
		t.Errorf("listed %d objects across %d pages, want %d", count, pages, n)
	}
	if pages < 2 {
		t.Errorf("got %d page(s); the continuation token was not followed", pages)
	}
}

func TestCopyAndDelete(t *testing.T) {
	c := testClient(t)
	ctx := context.Background()
	put(t, c, "src/file.txt", "payload")

	if err := c.Copy(ctx, "src/file.txt", "dst/moved.txt"); err != nil {
		t.Fatalf("copy: %v", err)
	}
	rc, err := c.Get(ctx, "dst/moved.txt", 0, -1)
	if err != nil {
		t.Fatalf("get copy: %v", err)
	}
	got, _ := io.ReadAll(rc)
	rc.Close()
	if string(got) != "payload" {
		t.Errorf("copied body = %q", got)
	}

	if err := c.Delete(ctx, "src/file.txt"); err != nil {
		t.Fatalf("delete: %v", err)
	}
	if _, err := c.Head(ctx, "src/file.txt"); !IsNotFound(err) {
		t.Errorf("head after delete: %v, want not-found", err)
	}
	// Deleting again must not be an error; callers rely on it being idempotent.
	if err := c.Delete(ctx, "src/file.txt"); err != nil {
		t.Errorf("second delete: %v, want nil", err)
	}
}

// Copying a key with characters that need encoding exercises the copy-source
// header, which is signed differently from the request path.
func TestCopyEncodedKey(t *testing.T) {
	c := testClient(t)
	ctx := context.Background()
	put(t, c, "my folder/café.txt", "accented")

	if err := c.Copy(ctx, "my folder/café.txt", "trash/café copy.txt"); err != nil {
		t.Fatalf("copy: %v", err)
	}
	rc, err := c.Get(ctx, "trash/café copy.txt", 0, -1)
	if err != nil {
		t.Fatalf("get: %v", err)
	}
	defer rc.Close()
	got, _ := io.ReadAll(rc)
	if string(got) != "accented" {
		t.Errorf("body = %q", got)
	}
}

func TestNotFoundClassification(t *testing.T) {
	c := testClient(t)
	ctx := context.Background()

	_, err := c.Head(ctx, "definitely/missing.txt")
	if !IsNotFound(err) {
		t.Errorf("Head miss: %v, want IsNotFound", err)
	}
	// GET returns a body with <Code>NoSuchKey</Code>; HEAD returns a bare 404.
	// Both have to classify the same way or callers see spurious 500s.
	_, err = c.Get(ctx, "definitely/missing.txt", 0, -1)
	if !IsNotFound(err) {
		t.Errorf("Get miss: %v, want IsNotFound", err)
	}
}

func TestBadCredentialsAreClassified(t *testing.T) {
	good := testClient(t)
	bad, err := New(Config{
		Endpoint:  good.Endpoint(),
		Bucket:    good.Bucket(),
		AccessKey: "wrongkey",
		SecretKey: "wrongsecretwrongsecret",
		PathStyle: true,
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	err = bad.Put(context.Background(), "x.txt", bytes.NewReader([]byte("x")), 1, "")
	if err == nil {
		t.Fatal("a bad key was accepted")
	}
	if !IsPermission(err) {
		t.Errorf("error = %v, want a permission classification", err)
	}
}

func TestNewValidatesConfig(t *testing.T) {
	tests := []struct {
		name string
		cfg  Config
	}{
		{"no bucket", Config{AccessKey: "a", SecretKey: "b"}},
		{"no key", Config{Bucket: "b", SecretKey: "b"}},
		{"no secret", Config{Bucket: "b", AccessKey: "a"}},
		{"bad endpoint", Config{Bucket: "b", AccessKey: "a", SecretKey: "s", Endpoint: "http://%zz"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if _, err := New(tt.cfg, nil); err == nil {
				t.Error("accepted an unusable config")
			}
		})
	}
}
