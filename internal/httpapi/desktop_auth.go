package httpapi

import (
	"errors"
	"html/template"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/greenlogles/fileyard/internal/audit"
	"github.com/greenlogles/fileyard/internal/auth"
	"github.com/greenlogles/fileyard/internal/config"
)

// Desktop and mobile client sign-in. See internal/auth/desktop.go for the protocol and
// why it exists; these handlers only parse, render and redirect.

func desktopRequest(r *http.Request) (auth.DesktopRequest, error) {
	if err := r.ParseForm(); err != nil {
		return auth.DesktopRequest{}, err
	}
	if m := r.Form.Get("code_challenge_method"); m != "" && m != "S256" {
		return auth.DesktopRequest{}, errors.New("only code_challenge_method=S256 is supported")
	}
	return auth.DesktopRequest{
		RedirectURI: r.Form.Get("redirect_uri"),
		State:       r.Form.Get("state"),
		Challenge:   r.Form.Get("code_challenge"),
		Device:      r.Form.Get("device"),
	}, nil
}

func (s *Server) handleDesktopAuthorize(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodPost {
		r.Body = http.MaxBytesReader(w, r.Body, 64<<10)
	}
	req, err := desktopRequest(r)
	if err == nil {
		err = s.desktop.Validate(req)
	}
	if err != nil {
		// Never redirect an unvalidated request: this page would otherwise be
		// an open redirect.
		writeErr(w, http.StatusBadRequest, "invalid device sign-in request: "+err.Error())
		return
	}

	user, sess, err := s.browserSession(r)
	if err != nil {
		if r.Method == http.MethodGet {
			// The web login handles every sign-in method and comes back here.
			http.Redirect(w, r, "/?oauth_return="+url.QueryEscape(r.URL.RequestURI()), http.StatusFound)
			return
		}
		writeErr(w, http.StatusUnauthorized, "sign in again before approving this device")
		return
	}
	if refuseMustChangePassword(w, r, user) {
		return
	}

	if r.Method == http.MethodPost {
		if r.Form.Get("csrf") != sess.CSRFToken {
			writeErr(w, http.StatusForbidden, "invalid CSRF token")
			return
		}
		if r.Form.Get("decision") != "approve" {
			s.redirectDesktop(w, r, req.RedirectURI, url.Values{"error": {"access_denied"}, "state": {req.State}})
			return
		}
		ttl := auth.DefaultDesktopTokenTTL
		if v := r.Form.Get("expires_days"); v != "" {
			var ok bool
			if ttl, ok = auth.DesktopTokenTTLs[v]; !ok {
				writeErr(w, http.StatusBadRequest, "invalid token lifetime")
				return
			}
		}
		code, err := s.desktop.Issue(user.ID, req, ttl)
		if err != nil {
			writeErr(w, http.StatusBadRequest, err.Error())
			return
		}
		s.redirectDesktop(w, r, req.RedirectURI, url.Values{"code": {code}, "state": {req.State}})
		return
	}

	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	data := desktopConsentData{
		AppName: config.AppName, Device: auth.DeviceName(req.Device), UserEmail: user.Email,
		CSRF: sess.CSRFToken, Request: req, Mobile: req.Mobile(),
	}
	if err := desktopConsentTemplate.Execute(w, data); err != nil {
		s.log.Error("render desktop consent", "error", err)
	}
}

func (s *Server) redirectDesktop(w http.ResponseWriter, r *http.Request, target string, values url.Values) {
	u, err := url.Parse(target)
	if err != nil {
		writeErr(w, http.StatusBadRequest, "invalid redirect URI")
		return
	}
	q := u.Query()
	for k, v := range values {
		q[k] = v
	}
	u.RawQuery = q.Encode()
	http.Redirect(w, r, u.String(), http.StatusFound)
}

// handleDesktopToken answers in the OAuth token-response shape, so a client
// library that already speaks it needs nothing special.
func (s *Server) handleDesktopToken(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, 64<<10)
	if err := r.ParseForm(); err != nil {
		writeOAuthJSONError(w, http.StatusBadRequest, "invalid_request", "malformed form body")
		return
	}
	if gt := r.PostForm.Get("grant_type"); gt != "" && gt != "authorization_code" {
		writeOAuthJSONError(w, http.StatusBadRequest, "unsupported_grant_type", "only authorization_code is supported")
		return
	}
	t, u, err := s.desktop.Exchange(r.Context(), r.PostForm.Get("code"),
		r.PostForm.Get("code_verifier"), r.PostForm.Get("redirect_uri"))
	switch {
	case errors.Is(err, auth.ErrDesktopGrant), errors.Is(err, auth.ErrAccountDisabled):
		writeOAuthJSONError(w, http.StatusBadRequest, "invalid_grant", err.Error())
		return
	case err != nil:
		s.log.Error("desktop sign-in", "error", err)
		writeOAuthJSONError(w, http.StatusInternalServerError, "server_error", "could not create a device token")
		return
	}
	s.audit.Record(r.Context(), audit.Entry{
		UserID: u.ID, Action: audit.ActionTokenCreated, Detail: t.Name + " (browser sign-in)", IP: s.clientIP(r),
	})
	resp := map[string]any{
		"access_token": t.Token,
		"token_type":   "Bearer",
		"scope":        strings.Join(t.Scopes, " "),
		"account":      u.Email,
	}
	if t.ExpiresAt != nil {
		resp["expires_in"] = int64(time.Until(*t.ExpiresAt).Seconds())
	}
	writeOAuthJSON(w, http.StatusOK, resp)
}

type desktopConsentData struct {
	AppName   string
	Device    string
	UserEmail string
	CSRF      string
	Request   auth.DesktopRequest
	Mobile    bool
}

var desktopConsentTemplate = template.Must(template.New("desktop-consent").Parse(`<!doctype html>
<html lang="en"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1">
<title>Connect a device to {{.AppName}}</title>
<style>body{font:16px system-ui,sans-serif;max-width:560px;margin:48px auto;padding:0 20px;color:#18202a}main{border:1px solid #d8dee8;border-radius:14px;padding:26px}h1{margin-top:0;font-size:1.4rem}.muted{color:#5d6877}button,select{font:inherit;padding:9px 14px;border-radius:8px;border:1px solid #aab4c3;background:white}button.primary{background:#225ee8;color:white;border-color:#225ee8}.actions{display:flex;justify-content:flex-end;gap:10px;margin-top:22px}@media (prefers-color-scheme:dark){body{background:#12161c;color:#e3e8ef}main{border-color:#2c3440}.muted{color:#9aa5b4}button,select{background:#1b2129;color:#e3e8ef;border-color:#3a4452}}</style>
</head><body><main><h1>Connect {{.AppName}} on {{.Device}}?</h1>
<p class="muted">Signed in as {{.UserEmail}}.</p>
<p>{{if .Mobile}}The {{.AppName}} app on this phone will be able to read, change and share every file you can reach.{{else}}The desktop client on this computer will be able to read, change and share every file you can reach. You choose which spaces it keeps in sync after connecting.{{end}}</p>
<p class="muted">{{if .Mobile}}Continue only if you just started signing in from the app. The device name is supplied by the app.{{else}}The device name is supplied by the client. The sign-in is returned only to this computer.{{end}} You can revoke it at any time under Settings, Connect a device.</p>
<form method="post" action="/oauth/desktop/authorize">
<input type="hidden" name="redirect_uri" value="{{.Request.RedirectURI}}"><input type="hidden" name="state" value="{{.Request.State}}"><input type="hidden" name="code_challenge" value="{{.Request.Challenge}}"><input type="hidden" name="code_challenge_method" value="S256"><input type="hidden" name="device" value="{{.Request.Device}}"><input type="hidden" name="csrf" value="{{.CSRF}}">
<p><label for="expires_days">Keep this {{if .Mobile}}phone{{else}}computer{{end}} signed in for</label>
<select id="expires_days" name="expires_days"><option value="30">30 days</option><option value="90">90 days</option><option value="365"{{if not .Mobile}} selected{{end}}>1 year</option><option value="0"{{if .Mobile}} selected{{end}}>No expiry</option></select></p>
<p class="muted">{{if .Mobile}}When it expires, photo backup and folder sync stop until you sign in again.{{else}}When it expires, the desktop client asks you to sign in again in the browser.{{end}}</p>
<div class="actions"><button type="submit" name="decision" value="deny">Cancel</button><button class="primary" type="submit" name="decision" value="approve">Connect</button></div></form></main></body></html>`))
