package httpapi

import (
	"encoding/json"
	"errors"
	"html/template"
	"io"
	"net/http"
	"net/url"
	"strings"

	"github.com/greenlogles/fileyard/internal/audit"
	"github.com/greenlogles/fileyard/internal/auth"
	"github.com/greenlogles/fileyard/internal/config"
	"github.com/greenlogles/fileyard/internal/mcpauth"
)

func (s *Server) handleMCPProtectedResourceMetadata(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{
		"resource":                 s.mcpAuth.Resource(),
		"resource_name":            config.AppName + " files",
		"authorization_servers":    []string{s.mcpAuth.Issuer()},
		"scopes_supported":         []string{mcpauth.ScopeRead, mcpauth.ScopeWrite},
		"bearer_methods_supported": []string{"header"},
		"fileyard_binary_transfer": map[string]any{
			"version":           1,
			"download_endpoint": s.mcpAuth.Resource() + "/files",
			"upload_endpoint":   s.mcpAuth.Resource() + "/files",
		},
	})
}

func (s *Server) handleMCPAuthorizationServerMetadata(w http.ResponseWriter, _ *http.Request) {
	issuer := s.mcpAuth.Issuer()
	writeJSON(w, http.StatusOK, map[string]any{
		"issuer":                                         issuer,
		"authorization_endpoint":                         issuer + "/oauth/authorize",
		"token_endpoint":                                 issuer + "/oauth/token",
		"registration_endpoint":                          issuer + "/oauth/register",
		"revocation_endpoint":                            issuer + "/oauth/revoke",
		"response_types_supported":                       []string{"code"},
		"grant_types_supported":                          []string{"authorization_code", "refresh_token"},
		"code_challenge_methods_supported":               []string{"S256"},
		"token_endpoint_auth_methods_supported":          []string{"none"},
		"revocation_endpoint_auth_methods_supported":     []string{"none"},
		"scopes_supported":                               []string{mcpauth.ScopeRead, mcpauth.ScopeWrite, "offline_access"},
		"client_id_metadata_document_supported":          true,
		"authorization_response_iss_parameter_supported": true,
	})
}

func (s *Server) handleMCPRegister(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, 64<<10)
	var req mcpauth.Registration
	// RFC 7591 clients may send descriptive metadata FileYard does not use (for
	// example contacts or a logo URI). Decode that document permissively while
	// still bounding it and refusing concatenated JSON values.
	dec := json.NewDecoder(r.Body)
	if err := dec.Decode(&req); err != nil {
		writeOAuthJSONError(w, http.StatusBadRequest, "invalid_client_metadata", "invalid registration document")
		return
	}
	var trailing any
	if err := dec.Decode(&trailing); err != io.EOF {
		writeOAuthJSONError(w, http.StatusBadRequest, "invalid_client_metadata", "invalid registration document")
		return
	}
	client, err := s.mcpAuth.RegisterClient(r.Context(), req)
	if err != nil {
		if errors.Is(err, mcpauth.ErrInvalidRequest) {
			writeOAuthJSONError(w, http.StatusBadRequest, "invalid_client_metadata", err.Error())
		} else {
			s.log.Error("register MCP OAuth client", "error", err)
			writeOAuthJSONError(w, http.StatusInternalServerError, "server_error", "client registration failed")
		}
		return
	}
	writeOAuthJSON(w, http.StatusCreated, map[string]any{
		"client_id":                  client.ID,
		"client_name":                client.Name,
		"redirect_uris":              client.RedirectURIs,
		"token_endpoint_auth_method": "none",
		"grant_types":                []string{"authorization_code", "refresh_token"},
		"response_types":             []string{"code"},
	})
}

func authorizationRequest(r *http.Request) (mcpauth.AuthorizationRequest, error) {
	if err := r.ParseForm(); err != nil {
		return mcpauth.AuthorizationRequest{}, err
	}
	if r.Form.Get("response_type") != "code" {
		return mcpauth.AuthorizationRequest{}, errors.New("response_type must be code")
	}
	if r.Form.Get("code_challenge_method") != "S256" {
		return mcpauth.AuthorizationRequest{}, errors.New("code_challenge_method must be S256")
	}
	return mcpauth.AuthorizationRequest{
		ClientID:    r.Form.Get("client_id"),
		RedirectURI: r.Form.Get("redirect_uri"),
		Scope:       r.Form.Get("scope"),
		State:       r.Form.Get("state"),
		Challenge:   r.Form.Get("code_challenge"),
		Resource:    r.Form.Get("resource"),
	}, nil
}

func (s *Server) browserSession(r *http.Request) (*auth.User, *auth.Session, error) {
	cookie, err := r.Cookie(sessionCookie)
	if err != nil || cookie.Value == "" {
		return nil, nil, auth.ErrSessionInvalid
	}
	return s.auth.ValidateSession(r.Context(), cookie.Value)
}

// refuseMustChangePassword stops an authorize page from minting a long-lived
// credential for an account still on a temporary password: whoever was handed
// that password could otherwise keep a token after the owner replaces it. A
// GET goes back to the web UI, which shows the change-password screen.
func refuseMustChangePassword(w http.ResponseWriter, r *http.Request, u *auth.User) bool {
	if !u.MustChangePassword {
		return false
	}
	if r.Method == http.MethodGet {
		http.Redirect(w, r, "/?oauth_return="+url.QueryEscape(r.URL.RequestURI()), http.StatusFound)
		return true
	}
	writeErr(w, http.StatusForbidden, "password change required")
	return true
}

func (s *Server) handleMCPAuthorize(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodPost {
		r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
	}
	req, err := authorizationRequest(r)
	if err != nil {
		writeErr(w, http.StatusBadRequest, "invalid OAuth request: "+err.Error())
		return
	}
	client, scopeText, err := s.mcpAuth.ValidateAuthorization(r.Context(), req)
	if err != nil {
		// Never redirect until both the client and exact redirect URI have been
		// validated, or this endpoint would be an open redirect.
		if errors.Is(err, mcpauth.ErrInvalidClient) || errors.Is(err, mcpauth.ErrInvalidRedirect) || errors.Is(err, mcpauth.ErrInvalidRequest) {
			writeErr(w, http.StatusBadRequest, err.Error())
		} else {
			s.writeServiceErr(w, r, err)
		}
		return
	}

	user, sess, err := s.browserSession(r)
	if err != nil {
		if r.Method == http.MethodGet {
			returnTo := r.URL.RequestURI()
			http.Redirect(w, r, "/?oauth_return="+url.QueryEscape(returnTo), http.StatusFound)
			return
		}
		writeErr(w, http.StatusUnauthorized, "sign in again before approving this connection")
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
			s.redirectOAuth(w, r, req.RedirectURI, map[string]string{"error": "access_denied", "state": req.State})
			return
		}
		available, err := s.mcpAuth.ConsentSpaces(r.Context(), user.ID)
		if err != nil {
			s.writeServiceErr(w, r, err)
			return
		}
		var choices []mcpauth.GrantChoice
		for _, sp := range available {
			access := r.Form.Get("grant_" + sp.SpaceID)
			if access == "read" || access == "write" {
				choices = append(choices, mcpauth.GrantChoice{SpaceID: sp.SpaceID, Access: access})
			}
		}
		code, err := s.mcpAuth.IssueCode(r.Context(), user.ID, req, choices)
		if err != nil {
			if errors.Is(err, mcpauth.ErrInvalidClient) || errors.Is(err, mcpauth.ErrInvalidRedirect) ||
				errors.Is(err, mcpauth.ErrInvalidRequest) || errors.Is(err, mcpauth.ErrInsufficient) {
				writeErr(w, http.StatusBadRequest, err.Error())
			} else {
				s.writeServiceErr(w, r, err)
			}
			return
		}
		s.audit.Record(r.Context(), audit.Entry{UserID: user.ID, Action: audit.ActionMCPConnected,
			Detail: client.Name, IP: s.clientIP(r)})
		s.redirectOAuth(w, r, req.RedirectURI, map[string]string{"code": code, "state": req.State})
		return
	}

	spaces, err := s.mcpAuth.ConsentSpaces(r.Context(), user.ID)
	if err != nil {
		s.writeServiceErr(w, r, err)
		return
	}
	data := consentData{
		AppName: config.AppName, ClientName: client.Name, UserEmail: user.Email,
		RedirectTo: redirectOrigin(req.RedirectURI),
		Scope:      scopeText, WantsWrite: strings.Contains(scopeText, mcpauth.ScopeWrite),
		CSRF: sess.CSRFToken, Request: req, Spaces: spaces,
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	if err := consentTemplate.Execute(w, data); err != nil {
		s.log.Error("render MCP consent", "error", err)
	}
}

type consentData struct {
	AppName    string
	ClientName string
	// RedirectTo is where the authorization code is sent. Registration is
	// open, so ClientName is whatever the registrant typed -- anyone can call
	// their client "Claude". The destination is the part they cannot fake.
	RedirectTo string
	UserEmail  string
	Scope      string
	WantsWrite bool
	CSRF       string
	Request    mcpauth.AuthorizationRequest
	Spaces     []mcpauth.ConsentSpace
}

var consentTemplate = template.Must(template.New("mcp-consent").Parse(`<!doctype html>
<html lang="en"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1">
<title>Connect {{.ClientName}} to {{.AppName}}</title>
<style>body{font:16px system-ui,sans-serif;max-width:680px;margin:48px auto;padding:0 20px;color:#18202a}main{border:1px solid #d8dee8;border-radius:14px;padding:26px}h1{margin-top:0;font-size:1.45rem}.muted{color:#5d6877}.space{display:grid;grid-template-columns:1fr auto;gap:12px;padding:14px 0;border-top:1px solid #e5e9ef}.paths{font-size:.85rem;color:#697586;margin-top:4px}select,button{font:inherit;padding:9px 12px;border-radius:8px;border:1px solid #aab4c3}button.primary{background:#225ee8;color:white;border-color:#225ee8}.actions{display:flex;justify-content:flex-end;gap:10px;margin-top:20px}</style>
</head><body><main><h1>Connect {{.ClientName}}?</h1><p class="muted">Signed in as {{.UserEmail}}. Choose exactly which files this AI client may reach. You can revoke it later in Settings.</p><p>Access will be sent to <strong>{{.RedirectTo}}</strong>. The name above is chosen by the client itself; connect only if you recognise this address.</p>
<form method="post" action="/oauth/authorize">
<input type="hidden" name="response_type" value="code"><input type="hidden" name="client_id" value="{{.Request.ClientID}}"><input type="hidden" name="redirect_uri" value="{{.Request.RedirectURI}}"><input type="hidden" name="scope" value="{{.Request.Scope}}"><input type="hidden" name="state" value="{{.Request.State}}"><input type="hidden" name="code_challenge" value="{{.Request.Challenge}}"><input type="hidden" name="code_challenge_method" value="S256"><input type="hidden" name="resource" value="{{.Request.Resource}}"><input type="hidden" name="csrf" value="{{.CSRF}}">
{{if .Spaces}}{{range .Spaces}}<div class="space"><div><strong>{{.Name}}</strong>{{if .Paths}}<div class="paths">{{range $i,$p := .Paths}}{{if $i}}, {{end}}{{if $p}}/{{$p}}{{else}}entire space{{end}}{{end}}</div>{{end}}</div><select name="grant_{{.SpaceID}}" aria-label="Access for {{.Name}}"><option value="">No access</option><option value="read">Read only</option>{{if and $.WantsWrite .CanWrite}}<option value="write">Read and write</option>{{end}}</select></div>{{end}}{{else}}<p>You do not currently have access to any spaces.</p>{{end}}
<p class="muted">Read access includes filenames, metadata, archive listings, and native document text. Write access is limited to safe create/replace/move/copy operations and recoverable trash; permanent deletion is not available.</p>
<div class="actions"><button type="submit" name="decision" value="deny">Cancel</button><button class="primary" type="submit" name="decision" value="approve">Connect</button></div></form></main></body></html>`))

// redirectOrigin reduces a validated redirect URI to what a person can judge:
// scheme and host, or the whole URI for a custom scheme with no host.
func redirectOrigin(raw string) string {
	u, err := url.Parse(raw)
	if err != nil {
		return raw
	}
	if u.Host == "" {
		return raw
	}
	return u.Scheme + "://" + u.Host
}

func (s *Server) redirectOAuth(w http.ResponseWriter, r *http.Request, target string, values map[string]string) {
	u, err := url.Parse(target)
	if err != nil {
		writeErr(w, http.StatusBadRequest, "invalid redirect URI")
		return
	}
	q := u.Query()
	// RFC 9207 issuer identification prevents authorization responses from one
	// issuer being confused with another. The discovery document advertises
	// this behavior, so both successful and error responses must include it.
	q.Set("iss", s.mcpAuth.Issuer())
	for key, value := range values {
		if value != "" {
			q.Set(key, value)
		}
	}
	u.RawQuery = q.Encode()
	http.Redirect(w, r, u.String(), http.StatusFound)
}

func (s *Server) handleMCPToken(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, 64<<10)
	if err := r.ParseForm(); err != nil {
		writeOAuthJSONError(w, http.StatusBadRequest, "invalid_request", "malformed form body")
		return
	}
	if r.Header.Get("Authorization") != "" {
		writeOAuthJSONError(w, http.StatusUnauthorized, "invalid_client", "this public client must not use client authentication")
		return
	}
	var (
		pair *mcpauth.TokenPair
		err  error
	)
	switch r.Form.Get("grant_type") {
	case "authorization_code":
		pair, err = s.mcpAuth.ExchangeCode(r.Context(), r.Form.Get("client_id"), r.Form.Get("code"),
			r.Form.Get("redirect_uri"), r.Form.Get("code_verifier"), r.Form.Get("resource"))
	case "refresh_token":
		pair, err = s.mcpAuth.Refresh(r.Context(), r.Form.Get("client_id"), r.Form.Get("refresh_token"),
			r.Form.Get("scope"), r.Form.Get("resource"))
	default:
		writeOAuthJSONError(w, http.StatusBadRequest, "unsupported_grant_type", "supported grant types are authorization_code and refresh_token")
		return
	}
	if err != nil {
		switch {
		case errors.Is(err, mcpauth.ErrInvalidClient):
			writeOAuthJSONError(w, http.StatusBadRequest, "invalid_client", "the OAuth client is invalid")
		case errors.Is(err, mcpauth.ErrInvalidGrant), errors.Is(err, mcpauth.ErrInvalidRequest):
			writeOAuthJSONError(w, http.StatusBadRequest, "invalid_grant", "the OAuth grant is invalid, expired, or already used")
		default:
			s.log.Error("exchange MCP OAuth token", "error", err)
			writeOAuthJSONError(w, http.StatusInternalServerError, "server_error", "token exchange failed")
		}
		return
	}
	writeOAuthJSON(w, http.StatusOK, pair)
}

func (s *Server) handleMCPRevokeToken(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, 64<<10)
	if err := r.ParseForm(); err == nil {
		s.mcpAuth.RevokeToken(r.Context(), r.Form.Get("token"))
	}
	// RFC 7009 returns success even when the token was unknown.
	w.WriteHeader(http.StatusOK)
}

func writeOAuthJSON(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Pragma", "no-cache")
	writeJSON(w, status, value)
}

func writeOAuthJSONError(w http.ResponseWriter, status int, code, description string) {
	writeOAuthJSON(w, status, map[string]string{"error": code, "error_description": description})
}

func (s *Server) handleListMCPConnections(w http.ResponseWriter, r *http.Request) {
	connections, err := s.mcpAuth.ListConnections(r.Context(), userFrom(r.Context()).ID)
	if err != nil {
		s.writeServiceErr(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"enabled": s.mcp != nil, "connections": connections})
}

func (s *Server) handleRevokeMCPConnection(w http.ResponseWriter, r *http.Request) {
	u := userFrom(r.Context())
	id := r.PathValue("connectionId")
	if err := s.mcpAuth.RevokeConnection(r.Context(), u.ID, id); err != nil {
		if errors.Is(err, mcpauth.ErrConnectionAbsent) {
			writeErr(w, http.StatusNotFound, "connection not found")
			return
		}
		s.writeServiceErr(w, r, err)
		return
	}
	s.audit.Record(r.Context(), audit.Entry{UserID: u.ID, Action: audit.ActionMCPRevoked, Detail: id, IP: s.clientIP(r)})
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}
