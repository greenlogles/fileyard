package space

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/greenlogles/fileyard/internal/s3"
	"github.com/greenlogles/fileyard/internal/vfs"
)

// ErrStorageOverlap refuses an S3 space whose bucket location contains, or is
// contained in, another space's. Two spaces over nested prefixes see and
// change each other's files, and the outer one also sees the inner one's
// trash: vfs.IsHidden hides only its own top-level .yf.
var ErrStorageOverlap = errors.New("that bucket location overlaps another space")

// spaceMarkerRel is written at a new S3 space's root so another install
// sharing the bucket -- invisible to this one's database -- can see it.
const spaceMarkerRel = "space"

// overlapScanLimit bounds the look for spaces nested under a new prefix. A
// bucket cannot be searched by key suffix, so this lists keys; past the limit
// a nested space goes unnoticed rather than making creation list a huge
// bucket. The database check has no such limit for this install's spaces.
const overlapScanLimit = 10000

type spaceMarker struct {
	App       string `json:"app"`
	SpaceID   string `json:"spaceId"`
	CreatedAt int64  `json:"createdAt"`
}

func normalizePrefix(p string) string {
	if p != "" && !strings.HasSuffix(p, "/") {
		p += "/"
	}
	return p
}

// normalizeEndpoint makes two spellings of one endpoint compare equal. It
// cannot know that two different hostnames reach the same store; the bucket
// check is what catches those.
func normalizeEndpoint(e string) string {
	e = strings.ToLower(strings.TrimSpace(e))
	e = strings.TrimPrefix(e, "https://")
	e = strings.TrimPrefix(e, "http://")
	return strings.TrimRight(e, "/")
}

func prefixesOverlap(a, b string) bool {
	a, b = normalizePrefix(a), normalizePrefix(b)
	return strings.HasPrefix(a, b) || strings.HasPrefix(b, a)
}

func describeLocation(bucket, prefix string) string {
	return "s3://" + bucket + "/" + normalizePrefix(prefix)
}

// checkLocalOverlap refuses a location that nests with a space this install
// already has on the same endpoint and bucket.
func (s *Service) checkLocalOverlap(ctx context.Context, set S3Settings) error {
	rows, err := s.db.QueryContext(ctx, `
		SELECT name, s3_endpoint, s3_bucket, s3_prefix FROM spaces WHERE backend = ?`, BackendS3)
	if err != nil {
		return fmt.Errorf("list object storage spaces: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var name string
		var endpoint, bucket, prefix sql.NullString
		if err := rows.Scan(&name, &endpoint, &bucket, &prefix); err != nil {
			return fmt.Errorf("list object storage spaces: %w", err)
		}
		if bucket.String != set.Bucket || normalizeEndpoint(endpoint.String) != normalizeEndpoint(set.Endpoint) {
			continue
		}
		if prefixesOverlap(prefix.String, set.Prefix) {
			return fmt.Errorf("%w: the space %q already uses %s", ErrStorageOverlap,
				name, describeLocation(bucket.String, prefix.String))
		}
	}
	return rows.Err()
}

var errStopListing = errors.New("stop listing")

// checkRemoteOverlap looks in the bucket for spaces this install does not
// know about. Every space keeps its sidecar at <prefix>.yf/, and new ones
// write a marker there, so a .yf/ key at an ancestor means the new space would
// sit inside another, and one below the prefix means another sits inside it.
//
// At the prefix itself only the marker counts. A trash left behind by a
// deleted space at the same location is not another space, and re-attaching
// a location is legitimate; refusing on it would make the leftover trash a
// lock nobody can see.
func checkRemoteOverlap(ctx context.Context, client *s3.Client, prefix string) error {
	prefix = normalizePrefix(prefix)
	sidecar := vfs.SidecarDir + "/"

	ancestors := []string{""}
	if prefix != "" {
		parts := strings.Split(strings.TrimSuffix(prefix, "/"), "/")
		for i := range parts[:len(parts)-1] {
			ancestors = append(ancestors, strings.Join(parts[:i+1], "/")+"/")
		}
	}
	if prefix != "" {
		for _, a := range ancestors {
			key, err := firstKey(ctx, client, a+sidecar)
			if err != nil {
				return err
			}
			if key != "" {
				return fmt.Errorf("%w: %s already holds a space (found %s); "+
					"if no space uses it any more, delete that key", ErrStorageOverlap,
					describeLocation(client.Bucket(), a), key)
			}
		}
	}

	marker := prefix + sidecar + spaceMarkerRel
	if _, err := client.Head(ctx, marker); err == nil {
		return fmt.Errorf("%w: %s is already a space (found %s); "+
			"if no space uses it any more, delete that key", ErrStorageOverlap,
			describeLocation(client.Bucket(), prefix), marker)
	} else if !s3.IsNotFound(err) {
		return fmt.Errorf("check %s: %w", marker, err)
	}

	var hit string
	scanned := 0
	err := client.List(ctx, prefix, "", func(p s3.Page) error {
		for _, o := range p.Objects {
			rest := strings.TrimPrefix(o.Key, prefix)
			if strings.Contains(rest, "/"+sidecar) {
				hit = o.Key
				return errStopListing
			}
			scanned++
		}
		if scanned >= overlapScanLimit {
			return errStopListing
		}
		return nil
	})
	if err != nil && !errors.Is(err, errStopListing) {
		return fmt.Errorf("look for spaces under %s: %w", describeLocation(client.Bucket(), prefix), err)
	}
	if hit != "" {
		return fmt.Errorf("%w: another space already lives under %s (found %s); "+
			"if no space uses it any more, delete its .yf keys", ErrStorageOverlap,
			describeLocation(client.Bucket(), prefix), hit)
	}
	return nil
}

func firstKey(ctx context.Context, client *s3.Client, prefix string) (string, error) {
	var key string
	err := client.List(ctx, prefix, "", func(p s3.Page) error {
		if len(p.Objects) > 0 {
			key = p.Objects[0].Key
			return errStopListing
		}
		return nil
	})
	if err != nil && !errors.Is(err, errStopListing) {
		return "", fmt.Errorf("list %s: %w", prefix, err)
	}
	return key, nil
}

func writeSpaceMarker(ctx context.Context, client *s3.Client, prefix, spaceID string) error {
	body, err := json.Marshal(spaceMarker{App: "fileyard", SpaceID: spaceID, CreatedAt: time.Now().UnixMilli()})
	if err != nil {
		return err
	}
	key := normalizePrefix(prefix) + vfs.SidecarDir + "/" + spaceMarkerRel
	if err := client.Put(ctx, key, strings.NewReader(string(body)), int64(len(body)), "application/json"); err != nil {
		return fmt.Errorf("write space marker %s: %w", key, err)
	}
	return nil
}
