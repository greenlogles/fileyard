package core

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
)

// BrowserLogin signs the desktop client in through the system browser, the
// way native OAuth clients do (RFC 8252): the server's own web login does the
// authenticating -- password, second factor, single sign-on, whatever that
// install has -- so this client never sees a password and needs no change
// when the server gains a login method.
//
// The client listens on 127.0.0.1 on a random port, opens AuthURL in the
// browser, and receives a one-time code on /callback. PKCE binds the code to
// this process: another program on the machine that sees the redirect cannot
// redeem it without the verifier, which never leaves memory.
type BrowserLogin struct {
	// AuthURL is the page to open in the browser.
	AuthURL string

	baseURL  string
	redirect string
	state    string
	verifier string

	ln     net.Listener
	srv    *http.Server
	result chan loginResult
	closed chan struct{}
	once   sync.Once
}

// LoginResult is what a completed browser sign-in yields.
type LoginResult struct {
	Token   string
	Account string
}

type loginResult struct {
	res LoginResult
	err error
}

// StartBrowserLogin opens the loopback listener and builds the authorize URL.
// device is the name the server shows on its consent page and gives the
// token. Call Wait for the outcome and Close when done with it.
func StartBrowserLogin(serverURL, device string) (*BrowserLogin, error) {
	base := strings.TrimRight(strings.TrimSpace(serverURL), "/")
	u, err := url.Parse(base)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return nil, errors.New("enter the server address, starting with https://")
	}

	verifier, err := randomURLString(48)
	if err != nil {
		return nil, err
	}
	state, err := randomURLString(24)
	if err != nil {
		return nil, err
	}
	sum := sha256.Sum256([]byte(verifier))

	// Literal 127.0.0.1 rather than "localhost": the server accepts only a
	// loopback IP, because a name can resolve somewhere else.
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, fmt.Errorf("listen for the browser sign-in: %w", err)
	}
	b := &BrowserLogin{
		baseURL:  base,
		redirect: fmt.Sprintf("http://%s/callback", ln.Addr().String()),
		state:    state,
		verifier: verifier,
		ln:       ln,
		result:   make(chan loginResult, 1),
		closed:   make(chan struct{}),
	}
	q := url.Values{
		"redirect_uri":          {b.redirect},
		"state":                 {state},
		"code_challenge":        {base64.RawURLEncoding.EncodeToString(sum[:])},
		"code_challenge_method": {"S256"},
		"device":                {device},
	}
	b.AuthURL = base + "/oauth/desktop/authorize?" + q.Encode()

	mux := http.NewServeMux()
	mux.HandleFunc("/callback", b.handleCallback)
	b.srv = &http.Server{Handler: mux, ReadHeaderTimeout: 10 * time.Second}
	go b.srv.Serve(ln)
	return b, nil
}

// Wait blocks until the browser comes back, ctx ends, or Close is called.
func (b *BrowserLogin) Wait(ctx context.Context) (LoginResult, error) {
	select {
	case r := <-b.result:
		return r.res, r.err
	case <-ctx.Done():
		return LoginResult{}, ctx.Err()
	case <-b.closed:
		return LoginResult{}, context.Canceled
	}
}

// Close stops the listener. Safe to call more than once.
func (b *BrowserLogin) Close() {
	b.once.Do(func() {
		close(b.closed)
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_ = b.srv.Shutdown(ctx)
	})
}

func (b *BrowserLogin) handleCallback(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	// A request without the matching state is not the server's redirect --
	// another page on this machine can reach the port too. Refuse it without
	// ending the sign-in, so it cannot be used to cancel the real one.
	if subtle.ConstantTimeCompare([]byte(q.Get("state")), []byte(b.state)) != 1 {
		http.Error(w, "unexpected sign-in response", http.StatusBadRequest)
		return
	}

	var res loginResult
	switch {
	case q.Get("error") == "access_denied":
		res.err = errors.New("the sign-in was cancelled in the browser")
	case q.Get("error") != "":
		res.err = fmt.Errorf("the server refused the sign-in: %s", q.Get("error"))
	case q.Get("code") == "":
		res.err = errors.New("the server sent no sign-in code")
	default:
		ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
		res.res, res.err = b.exchange(ctx, q.Get("code"))
		cancel()
	}

	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	title, body := "Signed in", "You can close this tab and return to FileYard."
	if res.err != nil {
		title, body = "Sign-in failed", res.err.Error()
	}
	fmt.Fprintf(w, `<!doctype html><meta charset="utf-8"><title>%s</title>`+
		`<body style="font:16px system-ui,sans-serif;max-width:480px;margin:64px auto;padding:0 20px">`+
		`<h1>%s</h1><p>%s</p></body>`, html.EscapeString(title), html.EscapeString(title), html.EscapeString(body))

	select {
	case b.result <- res:
	default: // already answered; a reload of this page changes nothing
	}
}

func (b *BrowserLogin) exchange(ctx context.Context, code string) (LoginResult, error) {
	form := url.Values{
		"grant_type":    {"authorization_code"},
		"code":          {code},
		"code_verifier": {b.verifier},
		"redirect_uri":  {b.redirect},
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, b.baseURL+"/oauth/desktop/token",
		strings.NewReader(form.Encode()))
	if err != nil {
		return LoginResult{}, err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("User-Agent", UserAgent)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return LoginResult{}, fmt.Errorf("could not reach the server: %w", err)
	}
	defer resp.Body.Close()

	var out struct {
		AccessToken string `json:"access_token"`
		Account     string `json:"account"`
		Error       string `json:"error"`
		Description string `json:"error_description"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<16)).Decode(&out); err != nil {
		if resp.StatusCode == http.StatusNotFound {
			return LoginResult{}, errors.New("this server does not support browser sign-in; update it, or connect with an app token")
		}
		return LoginResult{}, fmt.Errorf("unexpected reply from the server (%d)", resp.StatusCode)
	}
	if resp.StatusCode != http.StatusOK || out.AccessToken == "" {
		msg := out.Description
		if msg == "" {
			msg = out.Error
		}
		return LoginResult{}, fmt.Errorf("the server refused the sign-in: %s", msg)
	}
	return LoginResult{Token: out.AccessToken, Account: out.Account}, nil
}

func randomURLString(n int) (string, error) {
	buf := make([]byte, n)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(buf), nil
}
