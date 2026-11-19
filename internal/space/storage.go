package space

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"path"
	"path/filepath"
	"strings"

	"github.com/greenlogles/fileyard/internal/s3"
	"github.com/greenlogles/fileyard/internal/secret"
	"github.com/greenlogles/fileyard/internal/storage"
)

// Backend kinds. Stored as text so a new one does not need a migration to
// become readable by an older binary.
const (
	BackendLocal = "local"
	BackendS3    = "s3"
)

var ErrObjectStorageUnavailable = errors.New(
	"object storage is not configured on this server")

// S3Settings is what an operator supplies to point a space at a bucket.
//
// SecretKey is the only field that is a credential; it is encrypted before it
// reaches the database and is never returned by any read.
type S3Settings struct {
	Endpoint  string `json:"endpoint"`
	Region    string `json:"region"`
	Bucket    string `json:"bucket"`
	Prefix    string `json:"prefix"`
	AccessKey string `json:"accessKey"`
	SecretKey string `json:"secretKey,omitempty"`
	PathStyle bool   `json:"pathStyle"`
}

// StorageConfig describes where a space keeps its bytes.
type StorageConfig struct {
	Kind string     `json:"kind"`
	S3   S3Settings `json:"s3"`
}

// WithObjectStorage enables S3-backed spaces.
//
// The box decrypts stored credentials and the scratch directory holds staging
// and thumbnail files, which an object store cannot. Without this the server
// still runs; it simply refuses to open a space configured for S3 rather than
// silently serving it as an empty local directory.
func (s *Service) WithObjectStorage(box *secret.Box, scratchDir string) *Service {
	s.secrets = box
	s.scratchDir = scratchDir
	return s
}

// storageRow is a space's backend configuration as stored.
type storageRow struct {
	kind      string
	slug      string
	endpoint  sql.NullString
	region    sql.NullString
	bucket    sql.NullString
	prefix    sql.NullString
	accessKey sql.NullString
	secretKey sql.NullString
	pathStyle int
	origin    string
	diskPath  sql.NullString
}

func (s *Service) storageFor(ctx context.Context, spaceID string) (storageRow, error) {
	var r storageRow
	err := s.db.QueryRowContext(ctx, `
		SELECT slug, backend, s3_endpoint, s3_region, s3_bucket, s3_prefix,
		       s3_access_key, s3_secret_key, s3_path_style, origin, disk_path
		FROM spaces WHERE id = ?`, spaceID).
		Scan(&r.slug, &r.kind, &r.endpoint, &r.region, &r.bucket, &r.prefix,
			&r.accessKey, &r.secretKey, &r.pathStyle, &r.origin, &r.diskPath)
	if errors.Is(err, sql.ErrNoRows) {
		return r, ErrNotFound
	}
	if err != nil {
		return r, fmt.Errorf("look up space storage: %w", err)
	}
	return r, nil
}

// buildBackend constructs the storage for one space from its stored config.
func (s *Service) buildBackend(ctx context.Context, spaceID string, r storageRow) (storage.Backend, error) {
	if r.origin == OriginDiscovered {
		return s.discoveredBackend(spaceID, r.diskPath.String)
	}
	if r.kind != BackendS3 {
		b, err := storage.NewLocal(path.Join(s.rootDir, r.slug))
		if err != nil {
			return nil, fmt.Errorf("open space storage: %w", err)
		}
		return b, nil
	}

	if s.secrets == nil || s.scratchDir == "" {
		return nil, ErrObjectStorageUnavailable
	}
	secretKey, err := s.secrets.Decrypt(r.secretKey.String)
	if err != nil {
		// The encryption key changed or the row was tampered with. Say which,
		// because "access denied" from the bucket would send the operator to
		// the wrong place entirely.
		return nil, fmt.Errorf("cannot decrypt this space's storage credentials, "+
			"which usually means the secret key changed: %w", err)
	}

	client, err := s3.New(s3.Config{
		Endpoint:  r.endpoint.String,
		Region:    r.region.String,
		Bucket:    r.bucket.String,
		AccessKey: r.accessKey.String,
		SecretKey: secretKey,
		PathStyle: r.pathStyle == 1,
	}, nil)
	if err != nil {
		return nil, fmt.Errorf("open object storage for space: %w", err)
	}

	b, err := storage.NewS3(storage.S3Config{
		Client:   client,
		Prefix:   r.prefix.String,
		StageDir: filepath.Join(s.scratchDir, spaceID),
	})
	if err != nil {
		return nil, fmt.Errorf("open object storage for space: %w", err)
	}
	return b, nil
}

// Folder names where a space's files are, for the admin panel: the host path
// of a discovered space, or "spaces/<slug>" under the data directory.
func (s *Service) Folder(ctx context.Context, spaceID string) string {
	r, err := s.storageFor(ctx, spaceID)
	if err != nil {
		return ""
	}
	if r.origin == OriginDiscovered {
		return r.diskPath.String
	}
	return "spaces/" + r.slug
}

// StorageOf reports a space's backend configuration for display. The secret key
// is never included: it goes in and is not readable again, the same way a
// password field behaves.
func (s *Service) StorageOf(ctx context.Context, spaceID string) (StorageConfig, error) {
	r, err := s.storageFor(ctx, spaceID)
	if err != nil {
		return StorageConfig{}, err
	}
	cfg := StorageConfig{Kind: r.kind}
	if r.kind == BackendS3 {
		cfg.S3 = S3Settings{
			Endpoint:  r.endpoint.String,
			Region:    r.region.String,
			Bucket:    r.bucket.String,
			Prefix:    r.prefix.String,
			AccessKey: r.accessKey.String,
			PathStyle: r.pathStyle == 1,
		}
	}
	return cfg, nil
}

// ValidateS3 checks settings and proves them against the bucket.
//
// Proving matters more than checking: a typo in the endpoint, a bucket that
// does not exist, or a key without permission all produce a space that appears
// to work and is simply always empty. Better to refuse at creation, while the
// operator still has the settings page open.
func ValidateS3(ctx context.Context, set S3Settings, scratchDir string) error {
	if strings.TrimSpace(set.Bucket) == "" {
		return errors.New("a bucket name is required")
	}
	if strings.TrimSpace(set.AccessKey) == "" || strings.TrimSpace(set.SecretKey) == "" {
		return errors.New("an access key and secret key are required")
	}

	client, err := newS3Client(set)
	if err != nil {
		return err
	}
	b, err := storage.NewS3(storage.S3Config{
		Client: client, Prefix: set.Prefix, StageDir: scratchDir,
	})
	if err != nil {
		return err
	}

	if _, err := b.List(ctx, ""); err != nil {
		switch {
		case s3.IsNotFound(err):
			return fmt.Errorf("the bucket %q does not exist at that endpoint", set.Bucket)
		case s3.IsPermission(err):
			return errors.New("those credentials were refused; check the access key, " +
				"the secret key, and that the key may list this bucket")
		default:
			return fmt.Errorf("could not reach the bucket: %w", err)
		}
	}

	// Listing can succeed on a read-only key, which would leave every upload
	// failing later. Prove a write too, and clean up after it.
	probe := ".fileyard-connection-test"
	w, err := b.Create(ctx, probe)
	if err == nil {
		_, werr := w.Write([]byte("ok"))
		err = errors.Join(werr, w.Close())
	}
	if err != nil {
		return errors.New("the bucket is readable but not writable by this key; " +
			"uploads would fail. Grant PutObject and DeleteObject")
	}
	_ = b.Remove(ctx, probe)
	return nil
}

func newS3Client(set S3Settings) (*s3.Client, error) {
	return s3.New(s3.Config{
		Endpoint:  set.Endpoint,
		Region:    set.Region,
		Bucket:    set.Bucket,
		AccessKey: set.AccessKey,
		SecretKey: set.SecretKey,
		PathStyle: set.PathStyle,
	}, nil)
}

// CreateWithStorage makes a space backed by something other than local disk.
//
// The configuration is proved against the bucket before any row is written, so
// a space that exists is a space that works.
func (s *Service) CreateWithStorage(ctx context.Context, name, ownerID string, isPersonal bool, opt CreateOptions, cfg StorageConfig) (*Space, error) {
	if cfg.Kind != BackendS3 {
		return s.CreateWith(ctx, name, ownerID, isPersonal, opt)
	}
	if s.secrets == nil || s.scratchDir == "" {
		return nil, ErrObjectStorageUnavailable
	}
	if err := ValidateS3(ctx, cfg.S3, s.scratchDir); err != nil {
		return nil, err
	}

	// Held from the overlap checks until the marker is written, so two
	// concurrent creations cannot both find the location free.
	s.s3CreateMu.Lock()
	defer s.s3CreateMu.Unlock()
	if err := s.checkLocalOverlap(ctx, cfg.S3); err != nil {
		return nil, err
	}
	client, err := newS3Client(cfg.S3)
	if err != nil {
		return nil, err
	}
	if err := checkRemoteOverlap(ctx, client, cfg.S3.Prefix); err != nil {
		return nil, err
	}

	sp, err := s.CreateWith(ctx, name, ownerID, isPersonal, opt)
	if err != nil {
		return nil, err
	}
	if err := writeSpaceMarker(ctx, client, cfg.S3.Prefix, sp.ID); err != nil {
		_ = s.Delete(ctx, sp.ID)
		return nil, err
	}

	enc, err := s.secrets.Encrypt(cfg.S3.SecretKey)
	if err != nil {
		return nil, fmt.Errorf("encrypt storage credentials: %w", err)
	}
	if _, err := s.db.ExecContext(ctx, `
		UPDATE spaces SET backend = ?, s3_endpoint = ?, s3_region = ?, s3_bucket = ?,
		       s3_prefix = ?, s3_access_key = ?, s3_secret_key = ?, s3_path_style = ?
		WHERE id = ?`,
		BackendS3, cfg.S3.Endpoint, cfg.S3.Region, cfg.S3.Bucket, cfg.S3.Prefix,
		cfg.S3.AccessKey, enc, boolInt(cfg.S3.PathStyle), sp.ID); err != nil {
		return nil, fmt.Errorf("record space storage: %w", err)
	}

	// Drop the cached local backend built by Create, so the next read opens the
	// bucket rather than the empty directory that Create left behind.
	s.mu.Lock()
	delete(s.backends, sp.ID)
	s.mu.Unlock()

	return sp, nil
}

// TestS3 proves a configuration without creating anything.
func (s *Service) TestS3(ctx context.Context, set S3Settings) error {
	if s.secrets == nil || s.scratchDir == "" {
		return ErrObjectStorageUnavailable
	}
	return ValidateS3(ctx, set, s.scratchDir)
}
