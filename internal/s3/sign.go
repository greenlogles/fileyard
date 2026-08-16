// Package s3 speaks the S3 REST API over net/http, with request signing
// implemented here rather than pulled in from a vendor SDK.
//
// The reason is the same one that keeps internal/oidc free of a JWT library:
// this binary is static, CGO-free, and small enough to run on a Pi, and
// aws-sdk-go-v2 would be the largest dependency in the tree by an order of
// magnitude for the handful of calls actually made -- GET, PUT, DELETE, HEAD,
// COPY, and ListObjectsV2. Signature Version 4 is a documented HMAC-SHA256
// construction; the whole of it is below.
//
// What is deliberately not implemented: presigned URLs, the IAM role and
// profile credential chain, and adaptive retry. Homelab S3 (MinIO, Garage,
// Ceph, Backblaze) is reached with a static access key pair, which is the only
// credential source supported.
package s3

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/http"
	"sort"
	"strings"
	"time"
)

// UnsignedPayload signs a request without hashing its body.
//
// Permitted by SigV4 and required in practice for streaming uploads: hashing
// the body first would mean buffering an arbitrarily large file in memory or
// reading it twice. The signature still covers every header, so the request
// cannot be redirected to another bucket or key; only the body is unprotected,
// and TLS covers that when the endpoint is HTTPS.
const UnsignedPayload = "UNSIGNED-PAYLOAD"

// EmptyPayload is the SHA-256 of the empty string, used for bodyless requests.
const EmptyPayload = "e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855"

const (
	algorithm   = "AWS4-HMAC-SHA256"
	iso8601     = "20060102T150405Z"
	yyyymmdd    = "20060102"
	terminator  = "aws4_request"
	serviceName = "s3"
)

// Credentials is a static access key pair. Session tokens are supported so a
// temporary credential from an external process still works.
type Credentials struct {
	AccessKey    string
	SecretKey    string
	SessionToken string
}

// Sign adds the Authorization header and the headers it covers to req.
//
// payloadHash is the hex SHA-256 of the body, or UnsignedPayload. The caller
// supplies it because only the caller knows whether the body is buffered.
func Sign(req *http.Request, creds Credentials, region, payloadHash string, now time.Time) {
	now = now.UTC()
	amzDate := now.Format(iso8601)
	scopeDate := now.Format(yyyymmdd)

	// Host is not in req.Header for client requests; it lives in req.Host/URL,
	// and it must be signed or the request could be replayed at another host.
	if req.Host == "" {
		req.Host = req.URL.Host
	}
	req.Header.Set("X-Amz-Date", amzDate)
	req.Header.Set("X-Amz-Content-Sha256", payloadHash)
	if creds.SessionToken != "" {
		req.Header.Set("X-Amz-Security-Token", creds.SessionToken)
	}

	canonicalHeaders, signedHeaders := canonicalizeHeaders(req)

	canonicalRequest := strings.Join([]string{
		req.Method,
		canonicalURI(req.URL.EscapedPath()),
		canonicalQuery(req.URL.RawQuery),
		canonicalHeaders,
		signedHeaders,
		payloadHash,
	}, "\n")

	scope := strings.Join([]string{scopeDate, region, serviceName, terminator}, "/")
	stringToSign := strings.Join([]string{
		algorithm,
		amzDate,
		scope,
		hexSHA256([]byte(canonicalRequest)),
	}, "\n")

	signature := hex.EncodeToString(hmacSHA256(signingKey(creds.SecretKey, scopeDate, region), stringToSign))

	req.Header.Set("Authorization", fmt.Sprintf(
		"%s Credential=%s/%s, SignedHeaders=%s, Signature=%s",
		algorithm, creds.AccessKey, scope, signedHeaders, signature))
}

// signingKey derives the per-day, per-region key. The nesting is the point of
// the scheme: the derived key is useless outside that day, region, and service.
func signingKey(secret, date, region string) []byte {
	k := hmacSHA256([]byte("AWS4"+secret), date)
	k = hmacSHA256(k, region)
	k = hmacSHA256(k, serviceName)
	return hmacSHA256(k, terminator)
}

func hmacSHA256(key []byte, data string) []byte {
	h := hmac.New(sha256.New, key)
	h.Write([]byte(data))
	return h.Sum(nil)
}

func hexSHA256(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

// canonicalizeHeaders returns the canonical header block and the signed-header
// list. Every header present is signed, which is stricter than required and
// avoids a class of bug where an unsigned header changes request meaning.
func canonicalizeHeaders(req *http.Request) (string, string) {
	names := make([]string, 0, len(req.Header)+1)
	values := map[string]string{}

	for name, vs := range req.Header {
		lower := strings.ToLower(name)
		// Content-Length is not signed: net/http sets it after this runs, and a
		// value of -1 for a streaming body would sign something that is never
		// sent.
		if lower == "content-length" || lower == "authorization" || lower == "user-agent" {
			continue
		}
		names = append(names, lower)
		// Sequential whitespace collapses and the value is trimmed; a header
		// sent with different spacing must produce the same signature.
		trimmed := make([]string, len(vs))
		for i, v := range vs {
			trimmed[i] = strings.Join(strings.Fields(v), " ")
		}
		values[lower] = strings.Join(trimmed, ",")
	}
	names = append(names, "host")
	values["host"] = req.Host

	sort.Strings(names)

	var b strings.Builder
	for _, n := range names {
		b.WriteString(n)
		b.WriteByte(':')
		b.WriteString(values[n])
		b.WriteByte('\n')
	}
	return b.String(), strings.Join(names, ";")
}

// canonicalURI normalizes the path for signing.
//
// S3 is the exception among AWS services: the path is encoded once, not twice.
// EscapedPath has already done that encoding, but Go's escaping differs from
// AWS's in which characters it leaves alone, so each segment is re-encoded from
// its decoded form to get a byte-for-byte match with what the server computes.
func canonicalURI(escapedPath string) string {
	if escapedPath == "" {
		return "/"
	}
	segments := strings.Split(escapedPath, "/")
	for i, s := range segments {
		// Undo Go's encoding before applying AWS's, so the two never stack.
		decoded := unescape(s)
		segments[i] = uriEncode(decoded, false)
	}
	joined := strings.Join(segments, "/")
	if !strings.HasPrefix(joined, "/") {
		joined = "/" + joined
	}
	return joined
}

// canonicalQuery sorts and re-encodes query parameters. Values are encoded with
// the same rules as the path, and a parameter with no value still gets its '='.
func canonicalQuery(raw string) string {
	if raw == "" {
		return ""
	}
	type kv struct{ k, v string }
	var pairs []kv
	for _, part := range strings.Split(raw, "&") {
		if part == "" {
			continue
		}
		k, v, _ := strings.Cut(part, "=")
		pairs = append(pairs, kv{uriEncode(unescape(k), true), uriEncode(unescape(v), true)})
	}
	sort.Slice(pairs, func(i, j int) bool {
		if pairs[i].k != pairs[j].k {
			return pairs[i].k < pairs[j].k
		}
		return pairs[i].v < pairs[j].v
	})
	out := make([]string, len(pairs))
	for i, p := range pairs {
		out[i] = p.k + "=" + p.v
	}
	return strings.Join(out, "&")
}

// uriEncode implements AWS's percent-encoding rules, which are not Go's.
// Unreserved characters are A-Z a-z 0-9 - _ . ~ and nothing else; space is
// %20 rather than '+', and hex digits are uppercase.
func uriEncode(s string, encodeSlash bool) string {
	var b strings.Builder
	b.Grow(len(s))
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case c >= 'A' && c <= 'Z', c >= 'a' && c <= 'z', c >= '0' && c <= '9',
			c == '-', c == '_', c == '.', c == '~':
			b.WriteByte(c)
		case c == '/' && !encodeSlash:
			b.WriteByte(c)
		default:
			fmt.Fprintf(&b, "%%%02X", c)
		}
	}
	return b.String()
}

// unescape reverses percent-encoding without url.PathUnescape's rejection of
// stray '%', which would turn a legal object key into an error.
func unescape(s string) string {
	if !strings.Contains(s, "%") {
		return s
	}
	var b strings.Builder
	b.Grow(len(s))
	for i := 0; i < len(s); i++ {
		if s[i] == '%' && i+2 < len(s) {
			if hi, ok := hexVal(s[i+1]); ok {
				if lo, ok2 := hexVal(s[i+2]); ok2 {
					b.WriteByte(hi<<4 | lo)
					i += 2
					continue
				}
			}
		}
		b.WriteByte(s[i])
	}
	return b.String()
}

func hexVal(c byte) (byte, bool) {
	switch {
	case c >= '0' && c <= '9':
		return c - '0', true
	case c >= 'a' && c <= 'f':
		return c - 'a' + 10, true
	case c >= 'A' && c <= 'F':
		return c - 'A' + 10, true
	}
	return 0, false
}
