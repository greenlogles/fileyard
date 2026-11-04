// Package core is the sync engine, shared by every client.
//
// Pure Go and no cgo: this package must build for every platform the client
// targets, including the ones whose materialization layer does not. Platform
// code lives under clients/vfs and talks to this through the vfs interfaces.
//
// Nothing here imports the server. The client speaks the documented HTTP API
// like any third-party consumer would, which keeps the API honest -- if
// something is awkward here it is awkward for everyone, and the fix belongs in
// the server rather than in a shortcut only the first-party client can take.
package core

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// UserAgent identifies this client in the server's logs. An operator reading an
// access log should be able to tell a sync client from a browser without
// guessing from the request pattern.
const UserAgent = "fileyard-sync/0.1"

// Client is an authenticated connection to one FileYard server.
type Client struct {
	baseURL string
	token   string
	http    *http.Client
	log     *slog.Logger
	// device names this machine, and reaches the server only in a conflict
	// fork, where it becomes part of the filename a human later reads.
	device string
}

// Option configures a Client.
type Option func(*Client)

// WithHTTPClient replaces the transport, for tests and for installs behind a
// proxy or a private certificate authority.
func WithHTTPClient(h *http.Client) Option { return func(c *Client) { c.http = h } }

// WithDevice sets the name that appears in conflicted-copy filenames.
func WithDevice(name string) Option { return func(c *Client) { c.device = name } }

// WithLogger records request outcomes at debug level. Authorization headers and
// bodies are never logged; paths and query parameters are useful for diagnosing
// sync decisions and contain no credentials in this API.
func WithLogger(log *slog.Logger) Option { return func(c *Client) { c.log = log } }

// New builds a client. The token is an app token (fyd_...), created under
// Settings in the web UI; an account password is deliberately not accepted,
// because a sync client should hold a credential that can be revoked on its own
// without disturbing the user's other devices.
func New(baseURL, token string, opts ...Option) (*Client, error) {
	baseURL = strings.TrimRight(strings.TrimSpace(baseURL), "/")
	if baseURL == "" {
		return nil, errors.New("no server URL")
	}
	if _, err := url.Parse(baseURL); err != nil {
		return nil, fmt.Errorf("server URL: %w", err)
	}
	if !strings.HasPrefix(token, "fyd_") {
		return nil, errors.New("token does not look like an app token (expected a fyd_ prefix)")
	}

	c := &Client{
		baseURL: baseURL,
		token:   token,
		// No global timeout: a download of a large file legitimately runs for
		// hours, and a timeout here would kill it. Deadlines belong on the
		// context of each call, where the caller knows what it is doing.
		http: &http.Client{},
	}
	for _, o := range opts {
		o(c)
	}
	return c, nil
}

// Device returns the configured device name.
func (c *Client) Device() string { return c.device }

// APIError is a non-2xx response.
type APIError struct {
	Status int
	Method string
	Path   string
	// Message is the server's `error` field when it sent one.
	Message string
	// Body is the raw payload, kept for the responses that carry more than a
	// message -- a 412 carries the server's current state, which the caller
	// needs and which would be lost if this only kept the string.
	Body []byte
}

func (e *APIError) Error() string {
	if e.Message != "" {
		return fmt.Sprintf("%s %s: %d: %s", e.Method, e.Path, e.Status, e.Message)
	}
	return fmt.Sprintf("%s %s: %d", e.Method, e.Path, e.Status)
}

// Retryable reports whether trying the same request again could succeed.
//
// Used to separate "the network is having a bad minute" from "this request is
// wrong and will always be wrong". Retrying the second forever is how a sync
// client turns one bad file into a permanent busy loop against a server.
func (e *APIError) Retryable() bool {
	switch e.Status {
	case http.StatusTooManyRequests,
		http.StatusInternalServerError,
		http.StatusBadGateway,
		http.StatusServiceUnavailable,
		http.StatusGatewayTimeout:
		return true
	}
	return false
}

// IsNotFound reports a 404 anywhere in the chain.
func IsNotFound(err error) bool {
	var e *APIError
	return errors.As(err, &e) && e.Status == http.StatusNotFound
}

// IsAlreadyExists reports the server refusing to create something that is
// already there. Not a failure for a sync client: two machines creating the
// same folder is the ordinary case, not a race worth reporting to anyone.
func IsAlreadyExists(err error) bool {
	var e *APIError
	return errors.As(err, &e) && e.Status == http.StatusConflict
}

// IsUnauthorized reports a credential the server rejected. A sync client must
// stop and ask the user rather than retry: the token has been revoked, or the
// account disabled, and no amount of waiting fixes either.
func IsUnauthorized(err error) bool {
	var e *APIError
	return errors.As(err, &e) &&
		(e.Status == http.StatusUnauthorized || e.Status == http.StatusForbidden)
}

func (c *Client) newRequest(ctx context.Context, method, path string, body io.Reader) (*http.Request, error) {
	req, err := http.NewRequestWithContext(ctx, method, c.baseURL+path, body)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+c.token)
	req.Header.Set("User-Agent", UserAgent)
	return req, nil
}

// do sends a request and returns the response for the caller to read. The
// caller closes the body.
func (c *Client) do(req *http.Request) (*http.Response, error) {
	started := time.Now()
	resp, err := c.http.Do(req)
	if err != nil {
		if c.log != nil {
			c.log.Debug("server request failed", "method", req.Method,
				"path", req.URL.RequestURI(), "duration", time.Since(started), "error", err)
		}
		return nil, fmt.Errorf("%s %s: %w", req.Method, req.URL.Path, err)
	}
	if c.log != nil {
		c.log.Debug("server response", "method", req.Method,
			"path", req.URL.RequestURI(), "status", resp.StatusCode,
			"duration", time.Since(started))
	}
	if resp.StatusCode >= 300 {
		// Bounded: an error body is a small JSON object, and a server that
		// sends something enormous here must not exhaust a client's memory.
		payload, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
		resp.Body.Close()

		apiErr := &APIError{
			Status: resp.StatusCode,
			Method: req.Method,
			Path:   req.URL.Path,
			Body:   payload,
		}
		var msg struct {
			Error string `json:"error"`
		}
		if json.Unmarshal(payload, &msg) == nil {
			apiErr.Message = msg.Error
		}
		return nil, apiErr
	}
	return resp, nil
}

// getJSON issues a GET and decodes the response.
func (c *Client) getJSON(ctx context.Context, path string, out any) error {
	req, err := c.newRequest(ctx, http.MethodGet, path, nil)
	if err != nil {
		return err
	}
	resp, err := c.do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	return json.NewDecoder(resp.Body).Decode(out)
}

// postJSON issues a POST with a JSON body and decodes the response. out may be
// nil when the response is not needed.
func (c *Client) postJSON(ctx context.Context, path string, in, out any) error {
	payload, err := json.Marshal(in)
	if err != nil {
		return err
	}
	req, err := c.newRequest(ctx, http.MethodPost, path, bytes.NewReader(payload))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := c.do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if out == nil {
		io.Copy(io.Discard, resp.Body)
		return nil
	}
	return json.NewDecoder(resp.Body).Decode(out)
}

// --- types mirroring the API ------------------------------------------------
//
// Declared here rather than shared with the server: the client is an external
// consumer of a documented contract, and a shared struct would hide a breaking
// change behind a compile that still succeeds.

type User struct {
	ID          string `json:"id"`
	Email       string `json:"email"`
	DisplayName string `json:"displayName"`
	IsAdmin     bool   `json:"isAdmin"`
}

type Session struct {
	User User `json:"user"`
}

type Space struct {
	ID         string `json:"id"`
	Name       string `json:"name"`
	Slug       string `json:"slug"`
	Backend    string `json:"backend"`
	IsPersonal bool   `json:"isPersonal"`
	Role       string `json:"role"`
}

type Entry struct {
	Path    string    `json:"path"`
	Name    string    `json:"name"`
	Size    int64     `json:"size"`
	ModTime time.Time `json:"modTime"`
	IsDir   bool      `json:"isDir"`
	ETag    string    `json:"etag"`
}

type Page struct {
	Entries    []Entry `json:"entries"`
	Total      int     `json:"total"`
	NextCursor string  `json:"nextCursor"`
}

// Change kinds, matching the server's journal.
const (
	ChangeCreate = "create"
	ChangeUpdate = "update"
	ChangeDelete = "delete"
	ChangeRename = "rename"
)

type Change struct {
	Seq     int64     `json:"seq"`
	FileID  string    `json:"fileId"`
	Path    string    `json:"path"`
	Kind    string    `json:"kind"`
	OldPath string    `json:"oldPath"`
	IsDir   bool      `json:"isDir"`
	Size    int64     `json:"size"`
	ModTime time.Time `json:"modTime"`
	ETag    string    `json:"etag"`
	At      time.Time `json:"at"`
}

type ChangeFeed struct {
	Changes        []Change `json:"changes"`
	Cursor         int64    `json:"cursor"`
	More           bool     `json:"more"`
	ResyncRequired bool     `json:"resyncRequired"`
}

// Conflict is the body of a 412.
type Conflict struct {
	Error       string `json:"error"`
	Path        string `json:"path"`
	Current     *Entry `json:"current"`
	CurrentHash string `json:"currentHash"`
	Deleted     bool   `json:"deleted"`
}

// AsConflict extracts the server's state from a rejected write. The second
// return distinguishes "this was a conflict" from "this was some other error",
// which the caller must not confuse: only the former is resolved by forking.
func AsConflict(err error) (*Conflict, bool) {
	var e *APIError
	if !errors.As(err, &e) || e.Status != http.StatusPreconditionFailed {
		return nil, false
	}
	var c Conflict
	if json.Unmarshal(e.Body, &c) != nil {
		// A 412 whose body we cannot read is still a conflict; the caller must
		// not treat it as a success just because the detail is missing.
		return &Conflict{Path: "", Error: e.Message}, true
	}
	return &c, true
}

// --- calls ------------------------------------------------------------------

// Me resolves which account this token belongs to. Worth calling at startup:
// it is the cheapest way to find out that a token has been revoked, and it
// fails clearly rather than at the first file operation.
func (c *Client) Me(ctx context.Context) (*User, error) {
	var s Session
	if err := c.getJSON(ctx, "/api/me", &s); err != nil {
		return nil, err
	}
	return &s.User, nil
}

// Spaces lists what this account can see.
//
// The response is an object wrapping the array, not a bare array. Worth a
// comment because decoding it as an array does not fail -- it yields an empty
// slice and a client that reports no spaces at all, with no error anywhere to
// explain why. This was written wrong first and only a call against a real
// server found it.
func (c *Client) Spaces(ctx context.Context) ([]Space, error) {
	var out struct {
		Spaces []Space `json:"spaces"`
	}
	if err := c.getJSON(ctx, "/api/spaces", &out); err != nil {
		return nil, err
	}
	return out.Spaces, nil
}

// List returns one page of a directory.
func (c *Client) List(ctx context.Context, spaceID, dir, cursor string, limit int) (*Page, error) {
	q := url.Values{}
	if dir != "" {
		q.Set("path", dir)
	}
	if cursor != "" {
		q.Set("cursor", cursor)
	}
	if limit > 0 {
		q.Set("limit", strconv.Itoa(limit))
	}
	var p Page
	err := c.getJSON(ctx, "/api/spaces/"+url.PathEscape(spaceID)+"/files?"+q.Encode(), &p)
	return &p, err
}

// FromNow is the Changes cursor meaning "do not replay history, just tell me
// where the log is now".
//
// Negative rather than zero because zero is a real cursor: a client starting
// against an empty space is handed zero, and collapsing the two would leave it
// polling forever and never being told about anything.
const FromNow int64 = -1

// Changes reads the journal. This is the call a sync client lives on.
func (c *Client) Changes(ctx context.Context, spaceID string, since int64, limit int) (*ChangeFeed, error) {
	q := url.Values{}
	if since >= 0 {
		q.Set("since", strconv.FormatInt(since, 10))
	}
	if limit > 0 {
		q.Set("limit", strconv.Itoa(limit))
	}
	var f ChangeFeed
	err := c.getJSON(ctx, "/api/spaces/"+url.PathEscape(spaceID)+"/changes?"+q.Encode(), &f)
	return &f, err
}

// Hashes returns the content hashes the server already has cached, computing
// none. Lead with this: it is the cheap half of deciding what to transfer, and
// paths with no cached hash are simply absent rather than an error.
func (c *Client) Hashes(ctx context.Context, spaceID string, paths []string) (map[string]string, error) {
	var out struct {
		Algorithm string            `json:"algorithm"`
		Hashes    map[string]string `json:"hashes"`
	}
	err := c.postJSON(ctx, "/api/spaces/"+url.PathEscape(spaceID)+"/hashes",
		map[string]any{"paths": paths}, &out)
	if err != nil {
		return nil, err
	}
	return out.Hashes, nil
}

// Hash computes one file's content hash. May read the whole file server-side,
// so ask only for files actually about to be transferred.
func (c *Client) Hash(ctx context.Context, spaceID, path string) (string, error) {
	q := url.Values{"path": {path}}
	var out struct {
		Hash string `json:"hash"`
	}
	err := c.getJSON(ctx, "/api/spaces/"+url.PathEscape(spaceID)+"/hash?"+q.Encode(), &out)
	return out.Hash, err
}

// Open streams a file, or a byte range of one.
//
// The range is what makes a virtual drive feel like a local disk: opening a
// large video seeks rather than downloading to the end. length < 0 means "to
// the end". The caller closes the reader.
//
// length == 0 is a real, if unusual, request -- Windows Cloud Filter has been
// observed issuing a FETCH_DATA with RequiredLength 0 (for example, Firefox
// probing a placeholder before reading it) -- and it has no valid HTTP Range
// expression: "bytes=N-N-1" is malformed and the server correctly answers 416.
// It is handled as "zero bytes, no request" instead of being sent at all.
func (c *Client) Open(ctx context.Context, spaceID, path string, offset, length int64) (io.ReadCloser, error) {
	if length == 0 {
		return io.NopCloser(strings.NewReader("")), nil
	}
	q := url.Values{"path": {path}}
	req, err := c.newRequest(ctx, http.MethodGet,
		"/api/spaces/"+url.PathEscape(spaceID)+"/file?"+q.Encode(), nil)
	if err != nil {
		return nil, err
	}
	if offset > 0 || length >= 0 {
		if length < 0 {
			req.Header.Set("Range", fmt.Sprintf("bytes=%d-", offset))
		} else {
			req.Header.Set("Range", fmt.Sprintf("bytes=%d-%d", offset, offset+length-1))
		}
	}
	resp, err := c.do(req)
	if err != nil {
		return nil, err
	}
	return resp.Body, nil
}

// WriteOptions controls an upload.
type WriteOptions struct {
	// IfMatch is the etag the edit was based on. Send it whenever overwriting
	// something already held: without it the write is unconditional and will
	// silently clobber a change made since the file was read.
	IfMatch string
	// Fork writes beside the server's copy under a conflicted-copy name the
	// server chooses, instead of overwriting. This is the deliberate second
	// step after a 412, never a first attempt -- a client that forks
	// speculatively produces duplicates nobody asked for.
	Fork bool
}

// Write uploads a file.
//
// A 412 is returned as an *APIError carrying the server's current state; use
// AsConflict to read it, and decide. Do not retry the same write: it will fail
// identically, because the precondition is about content and not about timing.
func (c *Client) Write(ctx context.Context, spaceID, path string, body io.Reader, opts WriteOptions) (*Entry, error) {
	q := url.Values{"path": {path}}
	if opts.Fork {
		q.Set("onConflict", "fork")
		if c.device != "" {
			q.Set("device", c.device)
		}
	}
	req, err := c.newRequest(ctx, http.MethodPut,
		"/api/spaces/"+url.PathEscape(spaceID)+"/file?"+q.Encode(), body)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/octet-stream")
	if opts.IfMatch != "" {
		req.Header.Set("If-Match", opts.IfMatch)
	}
	resp, err := c.do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	var e Entry
	if err := json.NewDecoder(resp.Body).Decode(&e); err != nil {
		return nil, fmt.Errorf("decode write response: %w", err)
	}
	return &e, nil
}

// Mkdir creates a folder.
func (c *Client) Mkdir(ctx context.Context, spaceID, path string) (*Entry, error) {
	q := url.Values{}
	q.Set("path", path)
	var e Entry
	err := c.postJSON(ctx, "/api/spaces/"+url.PathEscape(spaceID)+"/folder?"+q.Encode(),
		struct{}{}, &e)
	return &e, err
}

// Move renames or relocates, preserving the file's identity so that other
// clients see a rename rather than a delete and a create.
func (c *Client) Move(ctx context.Context, spaceID, from, to string) (*Entry, error) {
	var e Entry
	err := c.postJSON(ctx, "/api/spaces/"+url.PathEscape(spaceID)+"/move",
		map[string]any{"from": from, "to": to}, &e)
	return &e, err
}

// Delete moves a path to the trash. Not a permanent delete: a sync client
// acting on a mistaken local signal should be recoverable by the user.
func (c *Client) Delete(ctx context.Context, spaceID, path, ifMatch string) error {
	q := url.Values{"path": {path}}
	req, err := c.newRequest(ctx, http.MethodDelete,
		"/api/spaces/"+url.PathEscape(spaceID)+"/file?"+q.Encode(), nil)
	if err != nil {
		return err
	}
	if ifMatch != "" {
		req.Header.Set("If-Match", ifMatch)
	}
	resp, err := c.do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	io.Copy(io.Discard, resp.Body)
	return nil
}
