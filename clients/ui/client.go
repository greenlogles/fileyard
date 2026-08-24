package ui

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"time"
)

// LocalClient talks to a running daemon's control server.
//
// Used by the tray, and by `dormer-sync ui` when a daemon is already running.
// It exists so the tray reaches the daemon exactly the way the browser page
// does -- one interface to keep correct rather than two, and the tray cannot
// quietly acquire powers the page does not have.
type LocalClient struct {
	endpoint Endpoint
	http     *http.Client
}

// Dial builds a client for the daemon described by an endpoint file.
func Dial(e Endpoint) *LocalClient {
	return &LocalClient{
		endpoint: e,
		http: &http.Client{
			// Short: this is a loopback call to a process on the same machine.
			// A tray that hangs for thirty seconds is a tray that looks broken.
			Timeout: 5 * time.Second,
			Transport: &http.Transport{
				// No proxy, ever. A system proxy configured for the user's
				// browser must not intercept a local control call, and on a
				// misconfigured machine it otherwise would.
				Proxy:       nil,
				DialContext: (&net.Dialer{Timeout: 2 * time.Second}).DialContext,
			},
		},
	}
}

// DialConfig finds a running daemon from the config directory.
func DialConfig(dir string) (*LocalClient, error) {
	e, err := ReadEndpoint(dir)
	if err != nil {
		return nil, err
	}
	return Dial(*e), nil
}

// URL is the control interface's address.
func (c *LocalClient) URL() string { return c.endpoint.URL }

// Token is the local control credential.
func (c *LocalClient) Token() string { return c.endpoint.Token }

func (c *LocalClient) call(ctx context.Context, method, path string, in, out any) error {
	var body io.Reader
	if in != nil {
		payload, err := json.Marshal(in)
		if err != nil {
			return err
		}
		body = bytes.NewReader(payload)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.endpoint.URL+path, body)
	if err != nil {
		return err
	}
	req.Header.Set("X-Dormer-Local-Token", c.endpoint.Token)
	if in != nil {
		req.Header.Set("Content-Type", "application/json")
	}

	resp, err := c.http.Do(req)
	if err != nil {
		return fmt.Errorf("reach the sync daemon: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode >= 300 {
		payload, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<16))
		var msg struct {
			Error string `json:"error"`
		}
		if json.Unmarshal(payload, &msg) == nil && msg.Error != "" {
			return fmt.Errorf("%s: %s", path, msg.Error)
		}
		return fmt.Errorf("%s: %s", path, resp.Status)
	}
	if out == nil {
		io.Copy(io.Discard, resp.Body)
		return nil
	}
	return json.NewDecoder(resp.Body).Decode(out)
}

// Status reads the daemon's current state.
func (c *LocalClient) Status(ctx context.Context) (StatusReport, error) {
	var st StatusReport
	err := c.call(ctx, http.MethodGet, "/api/status", nil, &st)
	return st, err
}

// Alive reports whether a daemon is actually listening. Used before offering a
// menu that would otherwise fail on every click.
func (c *LocalClient) Alive(ctx context.Context) bool {
	_, err := c.Status(ctx)
	return err == nil
}

// SignIn verifies and stores an app token in the running sync client.
func (c *LocalClient) SignIn(ctx context.Context, serverURL, token string) error {
	return c.call(ctx, http.MethodPost, "/api/signin", map[string]string{"serverUrl": serverURL, "token": token}, nil)
}

// SignInWithPassword exchanges a password for an app token. A non-nil prompt
// means the caller must collect and submit a second-factor code.
func (c *LocalClient) SignInWithPassword(ctx context.Context, serverURL, email, password string) (*TwoFactorPrompt, error) {
	var out struct {
		TwoFactorRequired bool   `json:"twoFactorRequired"`
		Method            string `json:"method"`
		SentTo            string `json:"sentTo"`
	}
	err := c.call(ctx, http.MethodPost, "/api/signin/password", map[string]string{"serverUrl": serverURL, "email": email, "password": password}, &out)
	if err != nil || !out.TwoFactorRequired {
		return nil, err
	}
	return &TwoFactorPrompt{Method: out.Method, SentTo: out.SentTo}, nil
}

func (c *LocalClient) VerifyTwoFactor(ctx context.Context, code string) error {
	return c.call(ctx, http.MethodPost, "/api/signin/2fa", map[string]string{"code": code}, nil)
}

func (c *LocalClient) SignOut(ctx context.Context) error {
	return c.call(ctx, http.MethodPost, "/api/signout", nil, nil)
}

func (c *LocalClient) Spaces(ctx context.Context) ([]SpaceView, error) {
	var out []SpaceView
	err := c.call(ctx, http.MethodGet, "/api/spaces", nil, &out)
	return out, err
}

func (c *LocalClient) ListFolders(ctx context.Context, spaceID, path string) ([]FolderView, error) {
	var out []FolderView
	err := c.call(ctx, http.MethodGet, "/api/spaces/"+url.PathEscape(spaceID)+"/folders?path="+url.QueryEscape(path), nil, &out)
	return out, err
}

func (c *LocalClient) Mounts(ctx context.Context) ([]MountView, error) {
	var out []MountView
	err := c.call(ctx, http.MethodGet, "/api/mounts", nil, &out)
	return out, err
}

func (c *LocalClient) AddMount(ctx context.Context, req MountRequest) error {
	return c.call(ctx, http.MethodPost, "/api/mounts", req, nil)
}

func (c *LocalClient) RemoveMount(ctx context.Context, id string) error {
	return c.call(ctx, http.MethodDelete, "/api/mounts/"+url.PathEscape(id), nil, nil)
}

func (c *LocalClient) FreeUpSpace(ctx context.Context, id string) error {
	return c.call(ctx, http.MethodPost, "/api/mounts/"+url.PathEscape(id)+"/free-up-space", nil, nil)
}

func (c *LocalClient) SyncNow(ctx context.Context) error {
	return c.call(ctx, http.MethodPost, "/api/sync-now", nil, nil)
}

func (c *LocalClient) Logs(ctx context.Context, lines int) (LogView, error) {
	var out LogView
	err := c.call(ctx, http.MethodGet, "/api/logs?lines="+strconv.Itoa(lines), nil, &out)
	return out, err
}

func (c *LocalClient) Autostart(ctx context.Context) (AutostartView, error) {
	var out AutostartView
	err := c.call(ctx, http.MethodGet, "/api/autostart", nil, &out)
	return out, err
}

func (c *LocalClient) SetAutostart(ctx context.Context, enabled bool) error {
	return c.call(ctx, http.MethodPut, "/api/autostart", map[string]bool{"enabled": enabled}, nil)
}

func (c *LocalClient) SetDebugLogging(ctx context.Context, enabled bool) error {
	return c.call(ctx, http.MethodPut, "/api/debug-logging", map[string]bool{"enabled": enabled}, nil)
}
