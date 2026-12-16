package monolithic0de

// HTTP surface of the ULP-002 native OAuth 2.1 authorization server:
// RFC 8414 metadata, RFC 9728 protected-resource metadata, authorization code
// + PKCE (S256 only), Client ID Metadata Documents, RFC 7591 DCR, RFC 8707
// resource indicators, RFC 7009 revocation and RFC 9207 "iss".

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"syscall"
	"time"
)

func (sv *server) issuerURL() string { return strings.TrimRight(sv.opt.PublicBaseURL, "/") }

// resources are the RFC 8707 resource identifiers served by this node.
func (sv *server) resources() []string {
	if !sv.opt.EnableOAuth || sv.opt.PublicBaseURL == "" {
		return nil
	}
	return []string{sv.issuerURL(), sv.issuerURL() + "/mcp"}
}

func (sv *server) registerOAuth(mux *http.ServeMux) {
	mux.HandleFunc("GET /.well-known/oauth-authorization-server", sv.asMetadata)
	mux.HandleFunc("GET /oauth/authorize", sv.authorize)
	mux.HandleFunc("GET /oauth/authorize/continue", sv.authorizeContinue)
	mux.HandleFunc("POST /oauth/token", sv.token)
	mux.HandleFunc("POST /oauth/register", sv.register)
	mux.HandleFunc("POST /oauth/revoke", sv.revoke)
}

func (sv *server) asMetadata(w http.ResponseWriter, r *http.Request) {
	kid, _, err := sv.s.IssuerPublicKey()
	if err != nil {
		writeJSON(w, 503, map[string]any{"error": "temporarily_unavailable", "error_description": "issuer unavailable; failing closed"})
		return
	}
	iss := sv.issuerURL()
	writeJSON(w, 200, map[string]any{
		"issuer":                                         iss,
		"authorization_endpoint":                         iss + "/oauth/authorize",
		"token_endpoint":                                 iss + "/oauth/token",
		"registration_endpoint":                          iss + "/oauth/register",
		"revocation_endpoint":                            iss + "/oauth/revoke",
		"response_types_supported":                       []string{"code"},
		"response_modes_supported":                       []string{"query"},
		"grant_types_supported":                          []string{"authorization_code", "refresh_token"},
		"code_challenge_methods_supported":               []string{"S256"},
		"token_endpoint_auth_methods_supported":          []string{"none"},
		"revocation_endpoint_auth_methods_supported":     []string{"none"},
		"scopes_supported":                               []string{OAuthScope},
		"client_id_metadata_document_supported":          true,
		"authorization_response_iss_parameter_supported": true,
		"resource_indicators_supported":                  true,
		"aift_issuer_key_id":                             kid,
		"aift_identity_authority":                        "ULP-002 enrolled principals of this Monolithic0de node; owner consent required",
		"aift_fuip": map[string]any{"contract": FUIPContract, "lane": "agent-principal", "audience": FUIPAudience, "role": FUIPAgentRole,
			"tenant": FUIPTenant, "resource": FUIPResource, "access_ttl_seconds": int(FUIPMaxAccessTTL / time.Second),
			"canonical_issuer": FUIPCanonicalIssuer, "canonical_issuer_commissioned": false,
			"human_accounts": "FUIP account authority only; never issued here"},
	})
}

func (sv *server) oauthErrorJSON(w http.ResponseWriter, err error) {
	w.Header().Set("Pragma", "no-cache")
	var oe *OAuthError
	switch {
	case errors.As(err, &oe):
		writeJSON(w, oe.Status, map[string]any{"error": oe.Code, "error_description": oe.Desc})
	case errors.Is(err, ErrIssuerUnavailable), errors.Is(err, ErrStoreBusy), errors.Is(err, ErrCorrupt):
		writeJSON(w, 503, map[string]any{"error": "temporarily_unavailable", "error_description": "issuer unavailable; failing closed"})
	default:
		writeJSON(w, 400, map[string]any{"error": "invalid_request", "error_description": "request rejected"})
	}
}

func page(w http.ResponseWriter, status int, title, body, refresh string) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Content-Security-Policy", "default-src 'none'; frame-ancestors 'none'; form-action 'none'")
	w.Header().Set("X-Frame-Options", "DENY")
	w.Header().Set("Referrer-Policy", "no-referrer")
	w.WriteHeader(status)
	meta := ""
	if refresh != "" {
		meta = "<meta http-equiv=\"refresh\" content=\"3;url=" + html.EscapeString(refresh) + "\">"
	}
	fmt.Fprintf(w, "<!doctype html><html lang=\"en\"><head><meta charset=\"utf-8\"><meta name=\"viewport\" content=\"width=device-width\">%s<title>%s</title></head><body><main><h1>%s</h1>%s</main></body></html>",
		meta, html.EscapeString(title), html.EscapeString(title), body)
}

// fetchCIMD retrieves a Client ID Metadata Document with SSRF protection:
// https only (http on loopback only when explicitly allowed for local
// emulation), public addresses only, no redirects, 16 KiB, 5 s.
func (sv *server) fetchCIMD(clientID string) (string, []string, error) {
	u, err := ValidateClientURL(clientID, sv.opt.AllowLoopbackCIMD)
	if err != nil || u.Path == "" || u.Path == "/" {
		return "", nil, oerr("invalid_client", "client_id metadata document URL must be https with a path")
	}
	allowLoop := sv.opt.AllowLoopbackCIMD
	dialer := &net.Dialer{Timeout: 5 * time.Second, Control: func(network, address string, c syscall.RawConn) error {
		host, _, err := net.SplitHostPort(address)
		if err != nil {
			return err
		}
		ip := net.ParseIP(host)
		if ip == nil {
			return errors.New("unresolved address")
		}
		if ip.IsLoopback() {
			if allowLoop {
				return nil
			}
			return errors.New("loopback address refused")
		}
		if ip.IsPrivate() || ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() || ip.IsUnspecified() || ip.IsMulticast() || ip.IsInterfaceLocalMulticast() {
			return errors.New("non-public address refused")
		}
		return nil
	}}
	client := &http.Client{
		Timeout:       5 * time.Second,
		Transport:     &http.Transport{DialContext: dialer.DialContext, Proxy: nil, TLSHandshakeTimeout: 5 * time.Second, ResponseHeaderTimeout: 5 * time.Second},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	req, _ := http.NewRequestWithContext(context.Background(), "GET", u.String(), nil)
	req.Header.Set("Accept", "application/json")
	resp, err := client.Do(req)
	if err != nil {
		return "", nil, oerr("invalid_client", "client metadata document could not be fetched")
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return "", nil, oerr("invalid_client", fmt.Sprintf("client metadata document returned %d", resp.StatusCode))
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, 16<<10+1))
	if err != nil || len(data) > 16<<10 {
		return "", nil, oerr("invalid_client", "client metadata document too large")
	}
	var doc struct {
		ClientID                string   `json:"client_id"`
		ClientName              string   `json:"client_name"`
		RedirectURIs            []string `json:"redirect_uris"`
		TokenEndpointAuthMethod string   `json:"token_endpoint_auth_method"`
		GrantTypes              []string `json:"grant_types"`
	}
	if err := json.Unmarshal(data, &doc); err != nil {
		return "", nil, oerr("invalid_client", "client metadata document is not JSON")
	}
	if doc.ClientID != clientID {
		return "", nil, oerr("invalid_client", "client metadata document client_id does not equal its URL")
	}
	if doc.TokenEndpointAuthMethod != "" && doc.TokenEndpointAuthMethod != "none" {
		return "", nil, oerr("invalid_client", "only public clients (token_endpoint_auth_method=none) are supported")
	}
	return doc.ClientName, doc.RedirectURIs, nil
}

func (sv *server) authorize(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	fail := func(err error) {
		desc := "request rejected"
		var oe *OAuthError
		if errors.As(err, &oe) {
			desc = oe.Code + ": " + oe.Desc
		} else if errors.Is(err, ErrIssuerUnavailable) {
			page(w, 503, "Authorization unavailable", "<p>The issuer is unavailable; failing closed.</p>", "")
			return
		}
		// Errors are never redirected: the redirect URI may be unverified.
		page(w, 400, "Authorization request rejected", "<p id=\"error\">"+html.EscapeString(desc)+"</p>", "")
	}
	if q.Get("response_type") != "code" {
		fail(oerr("unsupported_response_type", "response_type must be code"))
		return
	}
	clientID := q.Get("client_id")
	if strings.HasPrefix(clientID, "https://") || strings.HasPrefix(clientID, "http://") {
		name, redirects, err := sv.fetchCIMD(clientID)
		if err != nil {
			fail(err)
			return
		}
		if _, err := sv.s.RegisterOAuthClient(clientID, name, redirects, "cimd", sv.opt.AllowLoopbackCIMD); err != nil {
			fail(err)
			return
		}
	}
	req, handle, err := sv.s.BeginAuthorization(AuthorizationRequest{ClientID: clientID, RedirectURI: q.Get("redirect_uri"), CodeChallenge: q.Get("code_challenge"),
		CodeChallengeMethod: q.Get("code_challenge_method"), Resource: q.Get("resource"), Scope: q.Get("scope"), State: q.Get("state")}, sv.resources())
	if err != nil {
		fail(err)
		return
	}
	cont := sv.issuerURL() + "/oauth/authorize/continue?" + url.Values{"request": {req.ID}, "handle": {handle}}.Encode()
	sv.pendingPage(w, req, cont)
}

func (sv *server) pendingPage(w http.ResponseWriter, req *OAuthRequest, cont string) {
	redir, _ := url.Parse(req.RedirectURI)
	body := fmt.Sprintf(`<p>An OAuth client is asking to act as an enrolled Federation principal on this node.</p>
<dl><dt>Client</dt><dd>%s</dd><dt>Client ID</dt><dd><code>%s</code></dd><dt>Returns to</dt><dd><code>%s</code></dd><dt>Resource</dt><dd><code>%s</code></dd><dt>Request</dt><dd><code id="request-id">%s</code></dd></dl>
<p>Nothing is granted until the node owner approves this request on the node and chooses the enrolled principal it maps to. The client will never receive more authority than that principal's existing delegations.</p>
<pre>aift monolithic0de oauth approve --request %s --principal agent:chatgpt --by founder:OWNER</pre>
<p>This page checks again every few seconds. <a id="continue" href="%s">Check now</a></p>`,
		html.EscapeString(req.ClientName), html.EscapeString(req.ClientID), html.EscapeString(redir.Host), html.EscapeString(req.Resource), html.EscapeString(req.ID), html.EscapeString(req.ID), html.EscapeString(cont))
	page(w, 200, "Owner approval required", body, cont)
}

func (sv *server) authorizeContinue(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	req, code, err := sv.s.ContinueAuthorization(q.Get("request"), q.Get("handle"))
	if err != nil {
		if errors.Is(err, ErrIssuerUnavailable) {
			page(w, 503, "Authorization unavailable", "<p>The issuer is unavailable; failing closed.</p>", "")
			return
		}
		page(w, 400, "Unknown authorization request", "<p id=\"error\">unknown or mismatched request</p>", "")
		return
	}
	back := func(v url.Values) {
		v.Set("iss", sv.issuerURL())
		if req.State != "" {
			v.Set("state", req.State)
		}
		target := req.RedirectURI
		if strings.Contains(target, "?") {
			target += "&" + v.Encode()
		} else {
			target += "?" + v.Encode()
		}
		w.Header().Set("Referrer-Policy", "no-referrer")
		http.Redirect(w, r, target, http.StatusFound)
	}
	switch {
	case code != "":
		back(url.Values{"code": {code}})
	case req.Status == "pending":
		sv.pendingPage(w, req, sv.issuerURL()+"/oauth/authorize/continue?"+url.Values{"request": {req.ID}, "handle": {q.Get("handle")}}.Encode())
	case req.Status == "denied" || req.Status == "expired":
		back(url.Values{"error": {"access_denied"}, "error_description": {"owner did not approve"}})
	default:
		page(w, 400, "Authorization already completed", "<p id=\"error\">the authorization code for this request was already issued</p>", "")
	}
}

func (sv *server) token(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, 16<<10)
	if err := r.ParseForm(); err != nil {
		sv.oauthErrorJSON(w, oerr("invalid_request", "form body required"))
		return
	}
	f := r.PostForm
	if f.Get("client_id") == "" {
		sv.oauthErrorJSON(w, &OAuthError{Code: "invalid_client", Desc: "client_id required (public client)", Status: 401})
		return
	}
	var tr *TokenResponse
	var err error
	switch f.Get("grant_type") {
	case "authorization_code":
		tr, err = sv.s.ExchangeCode(f.Get("code"), f.Get("client_id"), f.Get("redirect_uri"), f.Get("code_verifier"), f.Get("resource"))
	case "refresh_token":
		tr, err = sv.s.RefreshToken(f.Get("refresh_token"), f.Get("client_id"), f.Get("resource"))
	default:
		err = oerr("unsupported_grant_type", "authorization_code or refresh_token")
	}
	if err != nil {
		sv.oauthErrorJSON(w, err)
		return
	}
	w.Header().Set("Pragma", "no-cache")
	writeJSON(w, 200, tr)
}

func (sv *server) register(w http.ResponseWriter, r *http.Request) {
	if _, _, err := sv.s.IssuerPublicKey(); err != nil {
		sv.oauthErrorJSON(w, err)
		return
	}
	body, _, err := readBody(r)
	if err != nil {
		sv.oauthErrorJSON(w, oerr("invalid_client_metadata", "body too large"))
		return
	}
	var md struct {
		RedirectURIs            []string `json:"redirect_uris"`
		ClientName              string   `json:"client_name"`
		TokenEndpointAuthMethod string   `json:"token_endpoint_auth_method"`
		GrantTypes              []string `json:"grant_types"`
		ResponseTypes           []string `json:"response_types"`
	}
	if err := json.Unmarshal(body, &md); err != nil {
		sv.oauthErrorJSON(w, oerr("invalid_client_metadata", "JSON required"))
		return
	}
	if md.TokenEndpointAuthMethod != "" && md.TokenEndpointAuthMethod != "none" {
		sv.oauthErrorJSON(w, oerr("invalid_client_metadata", "only token_endpoint_auth_method=none is supported"))
		return
	}
	for _, g := range md.GrantTypes {
		if g != "authorization_code" && g != "refresh_token" {
			sv.oauthErrorJSON(w, oerr("invalid_client_metadata", "unsupported grant type "+g))
			return
		}
	}
	for _, rt := range md.ResponseTypes {
		if rt != "code" {
			sv.oauthErrorJSON(w, oerr("invalid_client_metadata", "unsupported response type "+rt))
			return
		}
	}
	c, err := sv.s.RegisterOAuthClient("", md.ClientName, md.RedirectURIs, "dcr", sv.opt.AllowLoopbackCIMD)
	if err != nil {
		sv.oauthErrorJSON(w, err)
		return
	}
	writeJSON(w, 201, map[string]any{
		"client_id": c.ClientID, "client_id_issued_at": c.CreatedAt.Unix(), "client_name": c.Name, "redirect_uris": c.RedirectURIs,
		"token_endpoint_auth_method": "none", "grant_types": []string{"authorization_code", "refresh_token"}, "response_types": []string{"code"},
	})
}

func (sv *server) revoke(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, 16<<10)
	if err := r.ParseForm(); err != nil || r.PostForm.Get("token") == "" {
		sv.oauthErrorJSON(w, oerr("invalid_request", "token required"))
		return
	}
	if err := sv.s.RevokeOAuthToken(r.PostForm.Get("token"), r.PostForm.Get("client_id")); err != nil {
		sv.oauthErrorJSON(w, err)
		return
	}
	w.WriteHeader(200)
}
