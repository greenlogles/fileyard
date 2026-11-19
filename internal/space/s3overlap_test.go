package space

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

	"github.com/greenlogles/fileyard/internal/auth"
	"github.com/greenlogles/fileyard/internal/dbtest"
	"github.com/greenlogles/fileyard/internal/s3"
	"github.com/greenlogles/fileyard/internal/secret"
)

func TestPrefixesOverlap(t *testing.T) {
	tests := []struct {
		a, b string
		want bool
	}{
		{"", "", true},
		{"", "photos", true},
		{"photos", "photos/", true},
		{"photos", "photos/private", true},
		{"photos/private/", "photos", true},
		{"photos", "photo", false},
		{"photos", "photosX", false},
		{"a/b", "a/c", false},
	}
	for _, tt := range tests {
		if got := prefixesOverlap(tt.a, tt.b); got != tt.want {
			t.Errorf("prefixesOverlap(%q, %q) = %v, want %v", tt.a, tt.b, got, tt.want)
		}
	}
	if normalizeEndpoint("HTTPS://S3.Example.com/") != normalizeEndpoint("s3.example.com") {
		t.Error("two spellings of one endpoint compare different")
	}
}

// The database check needs no bucket: it refuses what this install already
// knows nests with the new location.
func TestLocalOverlapRefusesNestedLocationsOnTheSameBucket(t *testing.T) {
	ctx := context.Background()
	d := dbtest.Open(t)
	as := auth.NewService(d)
	u, err := as.CreateUser(ctx, "o@example.com", "password123", "O", false)
	if err != nil {
		t.Fatal(err)
	}
	svc := NewService(d, filepath.Join(t.TempDir(), "spaces"))
	sp, err := svc.Create(ctx, "Photos", u.ID, false)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := d.ExecContext(ctx, `UPDATE spaces SET backend = ?, s3_endpoint = ?, s3_bucket = ?, s3_prefix = ? WHERE id = ?`,
		BackendS3, "https://s3.example.com", "media", "photos", sp.ID); err != nil {
		t.Fatal(err)
	}

	tests := []struct {
		endpoint, bucket, prefix string
		overlap                  bool
	}{
		{"https://s3.example.com", "media", "photos", true},
		{"s3.example.com/", "media", "photos/private", true},
		{"https://s3.example.com", "media", "", true},
		{"https://s3.example.com", "media", "photosX", false},
		{"https://s3.example.com", "other", "photos", false},
		{"https://elsewhere.example.com", "media", "photos", false},
	}
	for _, tt := range tests {
		err := svc.checkLocalOverlap(ctx, S3Settings{Endpoint: tt.endpoint, Bucket: tt.bucket, Prefix: tt.prefix})
		if got := errors.Is(err, ErrStorageOverlap); got != tt.overlap {
			t.Errorf("%s %s/%s: overlap = %v (%v), want %v", tt.endpoint, tt.bucket, tt.prefix, got, err, tt.overlap)
		}
	}
}

// Against a real bucket: spaces this install does not know about -- another
// install sharing the bucket -- are found by their sidecar keys.
func TestS3OverlapIsCheckedInTheBucket(t *testing.T) {
	endpoint := os.Getenv("FILEYARD_TEST_S3_ENDPOINT")
	if endpoint == "" {
		t.Skip("set FILEYARD_TEST_S3_ENDPOINT to check overlap against a bucket")
	}
	ctx := context.Background()
	set := S3Settings{
		Endpoint: endpoint, Region: "us-east-1",
		Bucket:    fmt.Sprintf("fileyard-overlap-%d", time.Now().UnixNano()),
		AccessKey: os.Getenv("FILEYARD_TEST_S3_KEY"), SecretKey: os.Getenv("FILEYARD_TEST_S3_SECRET"),
		PathStyle: true,
	}
	client, err := newS3Client(set)
	if err != nil {
		t.Fatal(err)
	}
	if err := createTestBucket(client, set); err != nil {
		t.Fatalf("create bucket: %v", err)
	}

	d := dbtest.Open(t)
	as := auth.NewService(d)
	u, err := as.CreateUser(ctx, "admin@example.com", "password123", "A", true)
	if err != nil {
		t.Fatal(err)
	}
	box, err := secret.Load(t.TempDir(), "")
	if err != nil {
		t.Fatal(err)
	}
	svc := NewService(d, filepath.Join(t.TempDir(), "spaces")).WithObjectStorage(box, t.TempDir())
	create := func(name, prefix string) (*Space, error) {
		cfg := set
		cfg.Prefix = prefix
		return svc.CreateWithStorage(ctx, name, u.ID, false, CreateOptions{}, StorageConfig{Kind: BackendS3, S3: cfg})
	}

	photos, err := create("Photos", "photos")
	if err != nil {
		t.Fatalf("first space: %v", err)
	}
	if _, err := client.Head(ctx, "photos/.yf/space"); err != nil {
		t.Fatalf("no marker written: %v", err)
	}
	if _, err := create("Private", "photos/private"); !errors.Is(err, ErrStorageOverlap) {
		t.Fatalf("nested space in the same install: %v, want overlap", err)
	}
	if _, err := create("PhotosX", "photosX"); err != nil {
		t.Fatalf("a sibling sharing a name prefix was refused: %v", err)
	}

	// Another install: only the bucket can tell.
	put(t, client, "legacy/.yf/trash/1/old.txt")
	for _, tt := range []struct {
		prefix  string
		overlap bool
	}{
		{"photos/private", true}, // inside a marked space
		{"photos", true},         // the marked space itself
		{"", true},               // would contain every space
		{"legacy/sub", true},     // inside an older space known by its trash
		{"legacy", false},        // its own leftover trash is no other space
		{"photo", false},
		{"music", false},
	} {
		err := checkRemoteOverlap(ctx, client, tt.prefix)
		if got := errors.Is(err, ErrStorageOverlap); got != tt.overlap {
			t.Errorf("remote check %q: overlap = %v (%v), want %v", tt.prefix, got, err, tt.overlap)
		}
		if err != nil && !errors.Is(err, ErrStorageOverlap) {
			t.Errorf("remote check %q failed outright: %v", tt.prefix, err)
		}
	}

	// Deleting a space lifts its marker, so the location can be used again.
	if err := svc.Delete(ctx, photos.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := client.Head(ctx, "photos/.yf/space"); !s3.IsNotFound(err) {
		t.Fatalf("marker survived the space's deletion: %v", err)
	}
	if _, err := create("Photos again", "photos"); err != nil {
		t.Fatalf("re-creating a deleted space's location: %v", err)
	}
}

func put(t *testing.T, c *s3.Client, key string) {
	t.Helper()
	if err := c.Put(context.Background(), key, strings.NewReader("x"), 1, ""); err != nil {
		t.Fatal(err)
	}
}

// createTestBucket exists only for tests; the application is given a bucket.
func createTestBucket(c *s3.Client, set S3Settings) error {
	req, err := http.NewRequest(http.MethodPut, c.Endpoint()+"/"+c.Bucket(), nil)
	if err != nil {
		return err
	}
	req.ContentLength = 0
	s3.Sign(req, s3.Credentials{AccessKey: set.AccessKey, SecretKey: set.SecretKey},
		"us-east-1", s3.EmptyPayload, time.Now())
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
