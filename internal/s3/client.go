package s3

import (
	"context"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"
)

// Config points a Client at one bucket.
type Config struct {
	Endpoint  string // https://s3.example.com:9000, or empty for AWS
	Region    string // us-east-1 when the server does not care, as MinIO does not
	Bucket    string
	AccessKey string
	SecretKey string
	// PathStyle addresses the bucket as /bucket/key rather than as a subdomain.
	// Required by MinIO, Garage, and Ceph unless wildcard DNS is configured,
	// which a homelab rarely has -- so it defaults on for custom endpoints.
	PathStyle bool
	// SessionToken is optional and only used with temporary credentials.
	SessionToken string
}

// Client is a minimal S3 client: the operations a file server actually issues,
// and nothing else.
type Client struct {
	cfg    Config
	scheme string
	host   string
	http   *http.Client
	now    func() time.Time // overridable so signing is testable
}

// Error is a structured S3 error response.
type Error struct {
	Code       string `xml:"Code"`
	Message    string `xml:"Message"`
	Key        string `xml:"Key"`
	StatusCode int    `xml:"-"`
}

func (e *Error) Error() string {
	if e.Code == "" {
		return fmt.Sprintf("s3: HTTP %d", e.StatusCode)
	}
	return fmt.Sprintf("s3: %s: %s", e.Code, e.Message)
}

// IsNotFound reports the two ways S3 says "no such thing". HEAD returns a bare
// 404 with no body, so the status has to be checked as well as the code.
func IsNotFound(err error) bool {
	var e *Error
	if !errors.As(err, &e) {
		return false
	}
	return e.StatusCode == http.StatusNotFound ||
		e.Code == "NoSuchKey" || e.Code == "NoSuchBucket"
}

// IsPermission reports a credential or policy refusal, which an operator has to
// fix in the bucket rather than in this application.
func IsPermission(err error) bool {
	var e *Error
	if !errors.As(err, &e) {
		return false
	}
	return e.StatusCode == http.StatusForbidden ||
		e.Code == "AccessDenied" || e.Code == "InvalidAccessKeyId" ||
		e.Code == "SignatureDoesNotMatch"
}

func New(cfg Config, hc *http.Client) (*Client, error) {
	if cfg.Bucket == "" {
		return nil, errors.New("s3: bucket is required")
	}
	if cfg.AccessKey == "" || cfg.SecretKey == "" {
		return nil, errors.New("s3: access key and secret key are required")
	}
	if cfg.Region == "" {
		cfg.Region = "us-east-1"
	}

	endpoint := cfg.Endpoint
	if endpoint == "" {
		endpoint = "https://s3." + cfg.Region + ".amazonaws.com"
	}
	if !strings.Contains(endpoint, "://") {
		endpoint = "https://" + endpoint
	}
	u, err := url.Parse(endpoint)
	if err != nil {
		return nil, fmt.Errorf("s3: bad endpoint %q: %w", cfg.Endpoint, err)
	}
	if u.Host == "" {
		return nil, fmt.Errorf("s3: endpoint %q has no host", cfg.Endpoint)
	}
	if hc == nil {
		hc = &http.Client{Timeout: 0} // no global timeout: object bodies stream
	}
	return &Client{cfg: cfg, scheme: u.Scheme, host: u.Host, http: hc, now: time.Now}, nil
}

// Bucket reports the configured bucket, for messages an operator will read.
func (c *Client) Bucket() string { return c.cfg.Bucket }

// Endpoint reports the resolved endpoint, likewise.
func (c *Client) Endpoint() string { return c.scheme + "://" + c.host }

// url builds the request URL for a key, honouring path vs virtual-host style.
//
// Path and RawPath are both set, rather than Opaque: with Opaque set,
// URL.EscapedPath returns "", so the signer would sign "/" while the wire
// carried the real key -- which the server rejects as SignatureDoesNotMatch and
// nothing else detects. RawPath carries AWS's encoding, which net/http then
// sends verbatim because it is a valid encoding of Path.
func (c *Client) url(key string, query url.Values) *url.URL {
	u := &url.URL{Scheme: c.scheme, Host: c.host}
	if c.cfg.PathStyle {
		u.Path = "/" + c.cfg.Bucket + "/" + key
		u.RawPath = "/" + uriEncode(c.cfg.Bucket, true) + "/" + uriEncode(key, false)
	} else {
		u.Host = c.cfg.Bucket + "." + c.host
		u.Path = "/" + key
		u.RawPath = "/" + uriEncode(key, false)
	}
	if len(query) > 0 {
		u.RawQuery = encodeQuery(query)
	}
	return u
}

// encodeQuery renders parameters with AWS's rules rather than Values.Encode,
// which writes '+' for a space and would not survive re-canonicalization during
// signing. The output is already sorted and canonical, so it doubles as the
// string the signer derives its canonical query from.
func encodeQuery(v url.Values) string {
	keys := make([]string, 0, len(v))
	for k := range v {
		keys = append(keys, k)
	}
	sort.Strings(keys)

	var parts []string
	for _, k := range keys {
		for _, val := range v[k] {
			parts = append(parts, uriEncode(k, true)+"="+uriEncode(val, true))
		}
	}
	return strings.Join(parts, "&")
}

// do signs and sends a request, converting a non-2xx response into an *Error.
func (c *Client) do(req *http.Request, payloadHash string) (*http.Response, error) {
	Sign(req, Credentials{
		AccessKey:    c.cfg.AccessKey,
		SecretKey:    c.cfg.SecretKey,
		SessionToken: c.cfg.SessionToken,
	}, c.cfg.Region, payloadHash, c.now())

	resp, err := c.http.Do(req)
	if err != nil {
		return nil, fmt.Errorf("s3 %s: %w", req.Method, err)
	}
	if resp.StatusCode >= 200 && resp.StatusCode < 300 {
		return resp, nil
	}
	return nil, parseError(resp)
}

// parseError consumes and closes the body, so the caller never has to.
func parseError(resp *http.Response) error {
	defer resp.Body.Close()
	e := &Error{StatusCode: resp.StatusCode}
	// A HEAD response has no body by definition, and some servers omit it on
	// other errors too; the status alone still classifies the failure.
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	if len(body) > 0 {
		_ = xml.Unmarshal(body, e)
	}
	return e
}

// ObjectInfo describes one object.
type ObjectInfo struct {
	Key          string
	Size         int64
	LastModified time.Time
	ETag         string
}

// Head fetches an object's metadata without its body.
func (c *Client) Head(ctx context.Context, key string) (ObjectInfo, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodHead, "", nil)
	if err != nil {
		return ObjectInfo{}, err
	}
	req.URL = c.url(key, nil)
	req.Host = req.URL.Host

	resp, err := c.do(req, EmptyPayload)
	if err != nil {
		return ObjectInfo{}, err
	}
	defer resp.Body.Close()

	size, _ := strconv.ParseInt(resp.Header.Get("Content-Length"), 10, 64)
	mod, _ := http.ParseTime(resp.Header.Get("Last-Modified"))
	return ObjectInfo{
		Key:          key,
		Size:         size,
		LastModified: mod,
		ETag:         strings.Trim(resp.Header.Get("ETag"), `"`),
	}, nil
}

// Get returns an object's body. length < 0 reads to the end. The caller closes
// the returned reader.
func (c *Client) Get(ctx context.Context, key string, offset, length int64) (io.ReadCloser, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "", nil)
	if err != nil {
		return nil, err
	}
	req.URL = c.url(key, nil)
	req.Host = req.URL.Host

	if offset > 0 || length >= 0 {
		if length < 0 {
			req.Header.Set("Range", fmt.Sprintf("bytes=%d-", offset))
		} else {
			// HTTP ranges are inclusive on both ends.
			req.Header.Set("Range", fmt.Sprintf("bytes=%d-%d", offset, offset+length-1))
		}
	}

	resp, err := c.do(req, EmptyPayload)
	if err != nil {
		return nil, err
	}
	return resp.Body, nil
}

// Put stores an object. size must be the exact body length; S3 requires
// Content-Length and will not accept a chunked upload without the streaming
// signature variant, which is deliberately not implemented here.
func (c *Client) Put(ctx context.Context, key string, body io.Reader, size int64, contentType string) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodPut, "", body)
	if err != nil {
		return err
	}
	req.URL = c.url(key, nil)
	req.Host = req.URL.Host
	req.ContentLength = size
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}

	resp, err := c.do(req, UnsignedPayload)
	if err != nil {
		return err
	}
	resp.Body.Close()
	return nil
}

// Copy duplicates an object server-side. This is what makes a rename or a move
// to trash possible at all on S3: the bytes never leave the store.
func (c *Client) Copy(ctx context.Context, srcKey, dstKey string) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodPut, "", nil)
	if err != nil {
		return err
	}
	req.URL = c.url(dstKey, nil)
	req.Host = req.URL.Host
	// The source is bucket-qualified and encoded, but the slash separating
	// bucket from key must survive.
	req.Header.Set("X-Amz-Copy-Source", "/"+uriEncode(c.cfg.Bucket, true)+"/"+uriEncode(srcKey, false))
	req.ContentLength = 0

	resp, err := c.do(req, EmptyPayload)
	if err != nil {
		return err
	}
	defer resp.Body.Close()

	// A copy can fail *after* a 200: S3 streams the response and reports a late
	// error in the body. Treating the status alone as success would silently
	// lose data on a rename.
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	if strings.Contains(string(body), "<Error>") {
		e := &Error{StatusCode: resp.StatusCode}
		_ = xml.Unmarshal(body, e)
		return e
	}
	return nil
}

// Delete removes one object. S3 deletes are idempotent: removing a key that is
// already gone succeeds, which callers rely on.
func (c *Client) Delete(ctx context.Context, key string) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodDelete, "", nil)
	if err != nil {
		return err
	}
	req.URL = c.url(key, nil)
	req.Host = req.URL.Host

	resp, err := c.do(req, EmptyPayload)
	if err != nil {
		return err
	}
	resp.Body.Close()
	return nil
}

// listResult mirrors the ListObjectsV2 response.
type listResult struct {
	XMLName               xml.Name `xml:"ListBucketResult"`
	IsTruncated           bool     `xml:"IsTruncated"`
	NextContinuationToken string   `xml:"NextContinuationToken"`
	Contents              []struct {
		Key          string    `xml:"Key"`
		Size         int64     `xml:"Size"`
		LastModified time.Time `xml:"LastModified"`
		ETag         string    `xml:"ETag"`
	} `xml:"Contents"`
	CommonPrefixes []struct {
		Prefix string `xml:"Prefix"`
	} `xml:"CommonPrefixes"`
}

// Page is one response from List.
type Page struct {
	Objects  []ObjectInfo
	Prefixes []string // subdirectories, when a delimiter was given
}

// List enumerates keys under prefix. A delimiter of "/" makes the listing
// behave like a directory read, returning immediate children only; an empty
// delimiter walks the whole subtree.
//
// fn is called once per page. Returning an error from it stops the walk.
func (c *Client) List(ctx context.Context, prefix, delimiter string, fn func(Page) error) error {
	token := ""
	for {
		q := url.Values{}
		q.Set("list-type", "2")
		q.Set("prefix", prefix)
		if delimiter != "" {
			q.Set("delimiter", delimiter)
		}
		// 1000 is the server-side maximum; asking for more is silently capped.
		q.Set("max-keys", "1000")
		if token != "" {
			q.Set("continuation-token", token)
		}

		req, err := http.NewRequestWithContext(ctx, http.MethodGet, "", nil)
		if err != nil {
			return err
		}
		req.URL = c.url("", q)
		req.Host = req.URL.Host

		resp, err := c.do(req, EmptyPayload)
		if err != nil {
			return err
		}
		body, err := io.ReadAll(resp.Body)
		resp.Body.Close()
		if err != nil {
			return fmt.Errorf("s3 list %q: %w", prefix, err)
		}

		var res listResult
		if err := xml.Unmarshal(body, &res); err != nil {
			return fmt.Errorf("s3 list %q: parse response: %w", prefix, err)
		}

		page := Page{}
		for _, o := range res.Contents {
			page.Objects = append(page.Objects, ObjectInfo{
				Key: o.Key, Size: o.Size, LastModified: o.LastModified,
				ETag: strings.Trim(o.ETag, `"`),
			})
		}
		for _, p := range res.CommonPrefixes {
			page.Prefixes = append(page.Prefixes, p.Prefix)
		}
		if err := fn(page); err != nil {
			return err
		}

		if !res.IsTruncated || res.NextContinuationToken == "" {
			return nil
		}
		token = res.NextContinuationToken
	}
}
