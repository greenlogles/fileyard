package ui

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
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
