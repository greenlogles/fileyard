package core

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"strings"
)

// LoginSession trades an email and password for an app token, then is meant to
// be discarded.
//
// This exists only for the local settings page's sign-in flow, so a user does
// not have to open the web UI and copy a token by hand. It deliberately does
// not become a long-lived credential: [Client] never accepts a password (see
// New), because a sync client should hold a credential that can be revoked on
// its own without disturbing the user's other devices. The password is used
// once here, immediately exchanged for a token, and the session is dropped --
// the same trade the Android app makes for the same reason.
type LoginSession struct {
	baseURL string
	http    *http.Client
	csrf    string
}

// Challenge is a two-factor prompt returned in place of a completed sign-in.
type Challenge struct {
	Token  string
	Method string
	SentTo string
}

// NewLoginSession starts a fresh, unauthenticated session against baseURL.
func NewLoginSession(baseURL string) (*LoginSession, error) {
	baseURL = strings.TrimRight(strings.TrimSpace(baseURL), "/")
	if baseURL == "" {
		return nil, errors.New("no server URL")
	}
	if _, err := url.Parse(baseURL); err != nil {
		return nil, fmt.Errorf("server URL: %w", err)
	}
	jar, err := cookiejar.New(nil)
	if err != nil {
		return nil, err
	}
	return &LoginSession{baseURL: baseURL, http: &http.Client{Jar: jar}}, nil
}

// SignIn authenticates with a password. It returns a non-nil Challenge when a
// second factor is enrolled, in which case the caller must call
// VerifyTwoFactor before CreateToken; otherwise it returns the signed-in user.
func (l *LoginSession) SignIn(ctx context.Context, email, password string) (*Challenge, *User, error) {
	return l.session(ctx, "/api/auth/login", map[string]string{"email": email, "password": password})
}

// VerifyTwoFactor completes a sign-in that SignIn reported needed a code.
func (l *LoginSession) VerifyTwoFactor(ctx context.Context, challenge, code string) (*User, error) {
	ch, user, err := l.session(ctx, "/api/auth/login/2fa", map[string]string{"challenge": challenge, "code": code})
	if err != nil {
		return nil, err
	}
	if ch != nil {
		return nil, errors.New("that code was not accepted")
	}
	return user, nil
}

func (l *LoginSession) session(ctx context.Context, path string, body map[string]string) (*Challenge, *User, error) {
	var resp struct {
		TwoFactorRequired bool   `json:"twoFactorRequired"`
		Challenge         string `json:"challenge"`
		Method            string `json:"method"`
		SentTo            string `json:"sentTo"`
		User              *User  `json:"user"`
		CSRFToken         string `json:"csrfToken"`
	}
	if err := l.postJSON(ctx, path, body, &resp); err != nil {
		return nil, nil, err
	}
	if resp.TwoFactorRequired {
		return &Challenge{Token: resp.Challenge, Method: resp.Method, SentTo: resp.SentTo}, nil, nil
	}
	l.csrf = resp.CSRFToken
	return nil, resp.User, nil
}

// CreateToken mints an app token using the session from SignIn or
// VerifyTwoFactor. The caller should discard this LoginSession afterward --
// there is no SignOut here, because nothing about it is meant to outlive the
// call.
func (l *LoginSession) CreateToken(ctx context.Context, name string) (string, error) {
	var resp struct {
		Token struct {
			Token string `json:"token"`
		} `json:"token"`
	}
	if err := l.postJSON(ctx, "/api/me/tokens", map[string]any{
		"name": name, "scopes": []string{"files:read", "files:write", "shares:write"},
	}, &resp); err != nil {
		return "", err
	}
	if resp.Token.Token == "" {
		return "", errors.New("the server returned no token")
	}
	return resp.Token.Token, nil
}

func (l *LoginSession) postJSON(ctx context.Context, path string, in, out any) error {
	payload, err := json.Marshal(in)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, l.baseURL+path, bytes.NewReader(payload))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", UserAgent)
	// A cookie alone must not authorize a state change; the CSRF token from
	// the login response is required on every call after it, same as the web
	// UI. There is none yet on the very first call.
	if l.csrf != "" {
		req.Header.Set("X-CSRF-Token", l.csrf)
	}

	resp, err := l.http.Do(req)
	if err != nil {
		return fmt.Errorf("%s: %w", path, err)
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
