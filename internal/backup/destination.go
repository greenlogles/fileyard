package backup

import (
	"crypto/rand"
	"encoding/base32"
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"strings"
)

const (
	KindS3   = "s3"
	KindREST = "rest"
)

// ErrInvalid marks a problem with what the admin entered; its text is shown.
var ErrInvalid = errors.New("invalid backup settings")

func invalid(format string, args ...any) error {
	return fmt.Errorf("%w: %s", ErrInvalid, fmt.Sprintf(format, args...))
}

// Destination is where a repository lives. Secret goes in and is never
// returned by any read.
type Destination struct {
	Kind string `json:"kind"`
	// Endpoint is the S3 server, or the full repository URL of a rest-server.
	Endpoint  string `json:"endpoint"`
	Region    string `json:"region,omitempty"`
	Bucket    string `json:"bucket,omitempty"`
	Prefix    string `json:"prefix,omitempty"`
	PathStyle bool   `json:"pathStyle,omitempty"`
	Username  string `json:"username,omitempty"`
	Secret    string `json:"secret,omitempty"`
	// Code is a pairing code, for KindFileYard. It replaces every other field
	// and is never stored or returned.
	Code string `json:"code,omitempty"`
}

var bucketRE = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{1,254}$`)

func (d Destination) normalize() (Destination, error) {
	if d.Kind == KindFileYard && d.Code != "" {
		p, err := ParsePairing(d.Code)
		if err != nil {
			return d, err
		}
		d.Endpoint, d.Username, d.Secret = p.RepoURL(), p.Slot, p.Secret
	}
	d.Code = ""
	d.Endpoint = strings.TrimSpace(d.Endpoint)
	d.Region = strings.TrimSpace(d.Region)
	d.Bucket = strings.TrimSpace(d.Bucket)
	d.Prefix = strings.Trim(strings.TrimSpace(d.Prefix), "/")
	d.Username = strings.TrimSpace(d.Username)

	for _, v := range []string{d.Endpoint, d.Region, d.Bucket, d.Prefix, d.Username, d.Secret} {
		// These become environment variables of the child process.
		if strings.ContainsAny(v, "\x00\r\n") {
			return d, invalid("control characters are not allowed")
		}
	}
	switch d.Kind {
	case KindS3:
		if d.Endpoint == "" {
			d.Endpoint = "https://s3.amazonaws.com"
		}
		if !strings.Contains(d.Endpoint, "://") {
			d.Endpoint = "https://" + d.Endpoint
		}
		if !bucketRE.MatchString(d.Bucket) {
			return d, invalid("enter the bucket name")
		}
		if d.Username == "" || d.Secret == "" {
			return d, invalid("enter the access key and secret key")
		}
	case KindREST, KindFileYard:
		if d.Kind == KindFileYard && d.Endpoint == "" {
			return d, invalid("paste the pairing code")
		}
		d.Region, d.Bucket, d.Prefix, d.PathStyle = "", "", "", false
		// Restic's own spelling, which is what a rest-server's guide prints.
		d.Endpoint = strings.TrimPrefix(d.Endpoint, "rest:")
	default:
		return d, invalid("unknown destination type")
	}
	u, err := url.Parse(d.Endpoint)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return d, invalid("the address must start with http:// or https://")
	}
	if u.User != nil {
		return d, invalid("enter the user name and password in their own fields, not in the address")
	}
	if u.RawQuery != "" || u.Fragment != "" {
		return d, invalid("the address must not contain ? or #")
	}
	d.Endpoint = strings.TrimRight(d.Endpoint, "/")
	return d, nil
}

// repository is the address in restic's syntax, with no credentials in it.
func (d Destination) repository() string {
	if d.Kind != KindS3 {
		return "rest:" + d.Endpoint + "/"
	}
	s := "s3:" + d.Endpoint + "/" + d.Bucket
	if d.Prefix != "" {
		s += "/" + d.Prefix
	}
	return s
}

// newKey returns 160 random bits in a form a person can copy from paper.
func newKey() (string, error) {
	b := make([]byte, 20)
	if _, err := rand.Read(b); err != nil {
		return "", fmt.Errorf("generate backup key: %w", err)
	}
	s := base32.StdEncoding.EncodeToString(b)
	var parts []string
	for i := 0; i < len(s); i += 4 {
		parts = append(parts, s[i:i+4])
	}
	return strings.Join(parts, "-"), nil
}

// keyCheck is the part of a key the admin types back to prove it was saved.
func keyCheck(key string) string {
	k := bare(key)
	return k[max(0, len(k)-8):]
}

func bare(s string) string {
	return strings.ToUpper(strings.NewReplacer("-", "", " ", "").Replace(s))
}

// RecoveryKit is the text the admin saves. It is enough to restore with stock
// restic when nothing of this server is left.
func RecoveryKit(name string, d Destination, key string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "FileYard backup recovery kit: %s\n\n", name)
	b.WriteString("Keep this somewhere other than the FileYard server. Without the key the\n" +
		"backup cannot be read by anyone, and nobody can reset it.\n\n")
	fmt.Fprintf(&b, "Backup key:   %s\nRepository:   %s\n", key, d.repository())
	if d.Username != "" {
		fmt.Fprintf(&b, "Access key or user name:   %s\n", d.Username)
	}
	b.WriteString("\nTo restore without FileYard, install restic (https://restic.net), then:\n\n")
	fmt.Fprintf(&b, "  export RESTIC_REPOSITORY='%s'\n  export RESTIC_PASSWORD='%s'\n",
		strings.ReplaceAll(d.repository(), "'", `'\''`), key)
	opt := ""
	if d.Kind == KindS3 {
		b.WriteString("  export AWS_ACCESS_KEY_ID='...'\n  export AWS_SECRET_ACCESS_KEY='...'\n")
		if d.Region != "" {
			fmt.Fprintf(&b, "  export AWS_DEFAULT_REGION='%s'\n", d.Region)
		}
		if d.PathStyle {
			opt = " -o s3.bucket-lookup=path"
		}
	} else if d.Kind == KindFileYard {
		// Unlike a cloud key, this password exists nowhere the reader could
		// look it up again.
		fmt.Fprintf(&b, "  export RESTIC_REST_USERNAME='%s'\n  export RESTIC_REST_PASSWORD='%s'\n", d.Username, d.Secret)
	} else if d.Username != "" {
		b.WriteString("  export RESTIC_REST_USERNAME='...'\n  export RESTIC_REST_PASSWORD='...'\n")
	}
	fmt.Fprintf(&b, "  restic%s snapshots\n  restic%s restore SNAPSHOT_ID --target ./restored\n", opt, opt)
	if d.Kind == KindFileYard {
		b.WriteString("\nIf the password is refused, ask the owner of the other FileYard for a new\n" +
			"pairing code. On a new FileYard, paste the code and enter the backup key above.\n")
	}
	b.WriteString("\nEach snapshot is one space; the slug: tag is its folder name. The snapshot\n" +
		"tagged fileyard-server holds the database and the server's secret key.\n")
	return b.String()
}
