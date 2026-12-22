package ulp002acceptance

// LOCAL EMULATION — NOT A REAL CHATGPT REQUEST.
//
// This test plays the role ChatGPT's custom MCP connector plays (RFC 9728
// discovery, RFC 8414 metadata, a Client ID Metadata Document, PKCE S256,
// owner consent, token exchange, MCP calls, refresh rotation and RFC 7009
// revocation) against the real aift server process. The "client" is this Go
// test serving its own CIMD on 127.0.0.1. Nothing here is evidence that
// ChatGPT has connected.

import (
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"html"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

type emulatedClient struct {
	t        *testing.T
	h        *harness
	base     string
	clientID string
	redirect string
	noFollow *http.Client
}

func newEmulatedClient(t *testing.T, h *harness) *emulatedClient {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	origin := "http://" + ln.Addr().String()
	c := &emulatedClient{t: t, h: h, base: "http://" + h.addr, clientID: origin + "/oauth/client.json", redirect: origin + "/connector_platform_oauth_redirect",
		noFollow: &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}}
	mux := http.NewServeMux()
	mux.HandleFunc("/oauth/client.json", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"client_id": c.clientID, "client_name": "ChatGPT connector (LOCAL EMULATION)",
			"redirect_uris": []string{c.redirect}, "token_endpoint_auth_method": "none", "grant_types": []string{"authorization_code", "refresh_token"}, "response_types": []string{"code"}})
	})
	srv := &http.Server{Handler: mux}
	go srv.Serve(ln)
	t.Cleanup(func() { srv.Close() })
	return c
}

func pkce() (string, string) {
	b := make([]byte, 48)
	_, _ = rand.Read(b)
	v := base64.RawURLEncoding.EncodeToString(b)
	return v, pkceChallenge(v)
}

var continueRe = regexp.MustCompile(`id="continue" href="([^"]+)"`)
var requestRe = regexp.MustCompile(`id="request-id">([^<]+)<`)

func (c *emulatedClient) get(u string) (*http.Response, string) {
	r, err := c.noFollow.Get(u)
	if err != nil {
		c.t.Fatal(err)
	}
	defer r.Body.Close()
	b, _ := io.ReadAll(r.Body)
	return r, string(b)
}

func (c *emulatedClient) authorizeURL(challenge, method, redirect, resource string) string {
	q := url.Values{"response_type": {"code"}, "client_id": {c.clientID}, "redirect_uri": {redirect}, "code_challenge": {challenge},
		"code_challenge_method": {method}, "state": {"emulated-state-123"}, "scope": {"ulp"}}
	if resource != "" {
		q.Set("resource", resource)
	}
	return c.base + "/oauth/authorize?" + q.Encode()
}

// start begins an authorization and returns the request id and continue URL.
func (c *emulatedClient) start(challenge string) (string, string) {
	c.t.Helper()
	r, body := c.get(c.authorizeURL(challenge, "S256", c.redirect, c.base+"/mcp"))
	if r.StatusCode != 200 {
		c.t.Fatalf("authorize %d %s", r.StatusCode, body)
	}
	m, id := continueRe.FindStringSubmatch(body), requestRe.FindStringSubmatch(body)
	if m == nil || id == nil {
		c.t.Fatalf("consent page: %s", body)
	}
	return id[1], html.UnescapeString(m[1])
}

// code completes consent as the owner (local CLI) and returns the code.
func (c *emulatedClient) code(challenge, principal string) string {
	c.t.Helper()
	id, cont := c.start(challenge)
	c.h.cli("oauth", "approve", "--request", id, "--principal", principal, "--by", "founder:acceptance-operator")
	r, _ := c.get(cont)
	if r.StatusCode != 302 {
		c.t.Fatalf("continue after consent: %d", r.StatusCode)
	}
	loc, _ := url.Parse(r.Header.Get("Location"))
	if !strings.HasPrefix(loc.String(), c.redirect+"?") || loc.Query().Get("iss") != c.base || loc.Query().Get("state") != "emulated-state-123" {
		c.t.Fatalf("redirect %s", loc)
	}
	return loc.Query().Get("code")
}

func (c *emulatedClient) form(path string, v url.Values) (int, map[string]any) {
	r, err := http.PostForm(c.base+path, v)
	if err != nil {
		c.t.Fatal(err)
	}
	defer r.Body.Close()
	var m map[string]any
	_ = json.NewDecoder(r.Body).Decode(&m)
	return r.StatusCode, m
}

func (c *emulatedClient) exchange(code, verifier string) (int, map[string]any) {
	return c.form("/oauth/token", url.Values{"grant_type": {"authorization_code"}, "code": {code}, "client_id": {c.clientID}, "redirect_uri": {c.redirect},
		"code_verifier": {verifier}, "resource": {c.base + "/mcp"}})
}

func (c *emulatedClient) tokens(principal string) map[string]any {
	c.t.Helper()
	v, ch := pkce()
	st, tok := c.exchange(c.code(ch, principal), v)
	if st != 200 {
		c.t.Fatalf("exchange %d %v", st, tok)
	}
	return tok
}

func (c *emulatedClient) mcp(token, method string, params any) (int, map[string]any) {
	data, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": 7, "method": method, "params": params})
	req, _ := http.NewRequest("POST", c.base+"/mcp", strings.NewReader(string(data)))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	r, err := http.DefaultClient.Do(req)
	if err != nil {
		c.t.Fatal(err)
	}
	defer r.Body.Close()
	var m map[string]any
	_ = json.NewDecoder(r.Body).Decode(&m)
	return r.StatusCode, m
}

func (c *emulatedClient) tool(token, name string, args map[string]any) (int, map[string]any) {
	st, m := c.mcp(token, "tools/call", map[string]any{"name": name, "arguments": args})
	if st != 200 {
		return st, nil
	}
	return st, m["result"].(map[string]any)
}

const emulatedPrincipal = "fixture:chatgpt-emulator"

func TestOAuthChatGPTConnectorLocalEmulation(t *testing.T) {
	h := newHarnessOpts(t, true)
	c := newEmulatedClient(t, h)
	p := h.cli("principal", "enroll", "--id", emulatedPrincipal, "--kind", "agent", "--oauth-only", "--by", "founder:acceptance-operator")
	if fmt.Sprint(p["principal"].(map[string]any)["authMethods"]) != "[oauth]" {
		t.Fatalf("oauth-only principal %v", p)
	}
	dlg := h.delegate(emulatedPrincipal, "reconcile", "registry-remediate", "privacy-correct", "revision-validate", "test")

	t.Run("01_rfc9728_discovery_from_401", func(t *testing.T) {
		st, _ := c.mcp("", "initialize", map[string]any{"protocolVersion": "2025-06-18"})
		if st != 401 {
			t.Fatalf("unauthenticated MCP %d", st)
		}
		req, _ := http.NewRequest("POST", c.base+"/mcp", strings.NewReader("{}"))
		r, _ := http.DefaultClient.Do(req)
		r.Body.Close()
		m := regexp.MustCompile(`resource_metadata="([^"]+)"`).FindStringSubmatch(r.Header.Get("WWW-Authenticate"))
		if m == nil {
			t.Fatalf("challenge %q", r.Header.Get("WWW-Authenticate"))
		}
		resp, body := c.get(m[1])
		var prm map[string]any
		_ = json.Unmarshal([]byte(body), &prm)
		if resp.StatusCode != 200 || prm["resource"] != c.base+"/mcp" || prm["authorization_servers"].([]any)[0] != c.base {
			t.Fatalf("PRM %s", body)
		}
	})
	t.Run("02_rfc8414_metadata", func(t *testing.T) {
		_, body := c.get(c.base + "/.well-known/oauth-authorization-server")
		var md map[string]any
		_ = json.Unmarshal([]byte(body), &md)
		if md["issuer"] != c.base || md["client_id_metadata_document_supported"] != true || md["authorization_response_iss_parameter_supported"] != true ||
			fmt.Sprint(md["code_challenge_methods_supported"]) != "[S256]" || fmt.Sprint(md["token_endpoint_auth_methods_supported"]) != "[none]" || md["registration_endpoint"] == nil ||
			fmt.Sprint(md["aift_fuip"]) == "<nil>" || md["aift_fuip"].(map[string]any)["audience"] != "aift-os" || md["aift_fuip"].(map[string]any)["lane"] != "agent-principal" {
			t.Fatalf("metadata %s", body)
		}
	})
	t.Run("03_authorize_rejections_never_redirect", func(t *testing.T) {
		_, ch := pkce()
		for name, u := range map[string]string{
			"redirect mismatch": c.authorizeURL(ch, "S256", c.redirect+"/evil", c.base+"/mcp"),
			"plain PKCE":        c.authorizeURL(ch, "plain", c.redirect, c.base+"/mcp"),
			"no challenge":      c.authorizeURL("", "S256", c.redirect, c.base+"/mcp"),
			"foreign resource":  c.authorizeURL(ch, "S256", c.redirect, "https://elsewhere.example/mcp"),
		} {
			r, _ := c.get(u)
			if r.StatusCode != 400 || r.Header.Get("Location") != "" {
				t.Fatalf("%s: %d %q", name, r.StatusCode, r.Header.Get("Location"))
			}
		}
	})
	var tok map[string]any
	t.Run("04_consent_required_then_code_and_token", func(t *testing.T) {
		v, ch := pkce()
		id, cont := c.start(ch)
		if r, body := c.get(cont); r.StatusCode != 200 || !strings.Contains(body, "Owner approval required") {
			t.Fatalf("code before consent: %d", r.StatusCode)
		}
		pend := h.cli("oauth", "pending")
		if !strings.Contains(fmt.Sprint(pend["pending"]), id) {
			t.Fatalf("pending %v", pend)
		}
		h.cli("oauth", "approve", "--request", id, "--principal", emulatedPrincipal, "--by", "founder:acceptance-operator")
		r, _ := c.get(cont)
		loc, _ := url.Parse(r.Header.Get("Location"))
		if r.StatusCode != 302 || loc.Query().Get("iss") != c.base {
			t.Fatalf("continue %d %s", r.StatusCode, loc)
		}
		if st, m := c.exchange(loc.Query().Get("code"), v+"tampered"); st != 400 || m["error"] != "invalid_grant" {
			t.Fatalf("wrong verifier %d %v", st, m)
		}
		if st, m := c.exchange(loc.Query().Get("code"), v); st != 400 || m["error"] != "invalid_grant" {
			t.Fatalf("code reuse after failed attempt %d %v", st, m)
		}
		tok = c.tokens(emulatedPrincipal)
		if tok["token_type"] != "Bearer" || tok["expires_in"].(float64) != 300 || tok["refresh_token"] == "" {
			t.Fatalf("token %v", tok)
		}
	})
	t.Run("05_mcp_whoami_and_hfs09_lease_with_oauth_token", func(t *testing.T) {
		at := tok["access_token"].(string)
		if st, m := c.mcp(at, "initialize", map[string]any{"protocolVersion": "2025-06-18", "capabilities": map[string]any{}, "clientInfo": map[string]any{"name": "local-emulation"}}); st != 200 || m["result"] == nil {
			t.Fatalf("initialize %d %v", st, m)
		}
		_, who := c.tool(at, "ulp_whoami", map[string]any{})
		sc := who["structuredContent"].(map[string]any)
		if sc["principal"].(map[string]any)["id"] != emulatedPrincipal || len(sc["delegations"].([]any)) != 1 {
			t.Fatalf("whoami %v", who)
		}
		_, acq := c.tool(at, "ulp_lease_acquire", map[string]any{"scope": hfsScope, "revision": hfsRevision, "operations": []string{"reconcile", "test"}, "executing": true})
		if acq["isError"] != false {
			t.Fatalf("acquire %v", acq)
		}
		l := acq["structuredContent"].(map[string]any)["lease"].(map[string]any)
		if l["holder"] != emulatedPrincipal || l["revision"] != hfsRevision || l["scope"] != hfsScope {
			t.Fatalf("lease %v", l)
		}
		_, deny := c.tool(at, "ulp_lease_acquire", map[string]any{"scope": hfsRepoScope + "/branch:main", "revision": hfsRevision, "operations": []string{"merge"}})
		if deny["isError"] != true {
			t.Fatal("OAuth token exceeded the principal's delegation")
		}
		_, ax := c.tool(at, "ulp_transaction_authorize", map[string]any{"leaseId": l["id"], "fencing": l["fencing"], "scope": hfsScope, "revision": hfsRevision, "operation": "reconcile"})
		if ax["structuredContent"].(map[string]any)["allowed"] != true {
			t.Fatalf("authorize %v", ax)
		}
		_, rel := c.tool(at, "ulp_lease_release", map[string]any{"leaseId": l["id"], "fencing": l["fencing"]})
		if rel["isError"] != false {
			t.Fatalf("release %v", rel)
		}
		req, _ := http.NewRequest("GET", c.base+"/ulp/v2/whoami", nil)
		req.Header.Set("Authorization", "Bearer "+at)
		r, _ := http.DefaultClient.Do(req)
		r.Body.Close()
		if r.StatusCode != 200 {
			t.Fatalf("REST with OAuth token %d", r.StatusCode)
		}
	})
	t.Run("06_code_replay_revokes_grant", func(t *testing.T) {
		v, ch := pkce()
		code := c.code(ch, emulatedPrincipal)
		_, t1 := c.exchange(code, v)
		if st, m := c.exchange(code, v); st != 400 || m["error"] != "invalid_grant" {
			t.Fatalf("replay %d %v", st, m)
		}
		if st, _ := c.mcp(t1["access_token"].(string), "ping", map[string]any{}); st != 401 {
			t.Fatalf("token after code replay %d", st)
		}
	})
	t.Run("07_refresh_rotation_and_replay_detection", func(t *testing.T) {
		t1 := c.tokens(emulatedPrincipal)
		st, t2 := c.form("/oauth/token", url.Values{"grant_type": {"refresh_token"}, "refresh_token": {t1["refresh_token"].(string)}, "client_id": {c.clientID}})
		if st != 200 || t2["refresh_token"] == t1["refresh_token"] {
			t.Fatalf("rotate %d %v", st, t2)
		}
		if st, _ := c.mcp(t2["access_token"].(string), "ping", map[string]any{}); st != 200 {
			t.Fatalf("rotated access %d", st)
		}
		st, m := c.form("/oauth/token", url.Values{"grant_type": {"refresh_token"}, "refresh_token": {t1["refresh_token"].(string)}, "client_id": {c.clientID}})
		if st != 400 || m["error"] != "invalid_grant" {
			t.Fatalf("replayed refresh %d %v", st, m)
		}
		if st, _ := c.mcp(t2["access_token"].(string), "ping", map[string]any{}); st != 401 {
			t.Fatalf("family after replay %d", st)
		}
	})
	t.Run("08_rfc7009_revocation_is_immediate", func(t *testing.T) {
		t1 := c.tokens(emulatedPrincipal)
		if st, _ := c.form("/oauth/revoke", url.Values{"token": {t1["access_token"].(string)}, "client_id": {c.clientID}}); st != 200 {
			t.Fatalf("revoke %d", st)
		}
		if st, _ := c.mcp(t1["access_token"].(string), "ping", map[string]any{}); st != 401 {
			t.Fatalf("revoked access %d", st)
		}
		if st, _ := c.form("/oauth/revoke", url.Values{"token": {t1["refresh_token"].(string)}, "client_id": {c.clientID}}); st != 200 {
			t.Fatal("revoke refresh")
		}
		if st, m := c.form("/oauth/token", url.Values{"grant_type": {"refresh_token"}, "refresh_token": {t1["refresh_token"].(string)}, "client_id": {c.clientID}}); st != 400 || m["error"] != "invalid_grant" {
			t.Fatalf("revoked refresh %d %v", st, m)
		}
	})
	t.Run("09_token_endpoint_mismatches", func(t *testing.T) {
		v, ch := pkce()
		code := c.code(ch, emulatedPrincipal)
		if st, m := c.form("/oauth/token", url.Values{"grant_type": {"authorization_code"}, "code": {code}, "client_id": {c.clientID}, "redirect_uri": {c.redirect},
			"code_verifier": {v}, "resource": {"https://elsewhere.example/mcp"}}); st != 400 || m["error"] != "invalid_target" {
			t.Fatalf("resource mismatch %d %v", st, m)
		}
		v, ch = pkce()
		code = c.code(ch, emulatedPrincipal)
		if st, m := c.form("/oauth/token", url.Values{"grant_type": {"authorization_code"}, "code": {code}, "client_id": {c.clientID}, "redirect_uri": {c.redirect + "x"}, "code_verifier": {v}}); st != 400 || m["error"] != "invalid_grant" {
			t.Fatalf("redirect mismatch %d %v", st, m)
		}
		if st, m := c.form("/oauth/token", url.Values{"grant_type": {"password"}, "client_id": {c.clientID}}); st != 400 || m["error"] != "unsupported_grant_type" {
			t.Fatalf("password grant %d %v", st, m)
		}
	})
	t.Run("10_dcr_registration", func(t *testing.T) {
		body, _ := json.Marshal(map[string]any{"client_name": "DCR emulation", "redirect_uris": []string{c.redirect}, "token_endpoint_auth_method": "none"})
		r, err := http.Post(c.base+"/oauth/register", "application/json", strings.NewReader(string(body)))
		if err != nil {
			t.Fatal(err)
		}
		var m map[string]any
		_ = json.NewDecoder(r.Body).Decode(&m)
		r.Body.Close()
		if r.StatusCode != 201 || !strings.HasPrefix(m["client_id"].(string), "dcr-") {
			t.Fatalf("dcr %d %v", r.StatusCode, m)
		}
		bad, _ := json.Marshal(map[string]any{"redirect_uris": []string{c.redirect}, "token_endpoint_auth_method": "client_secret_basic"})
		if r, _ := http.Post(c.base+"/oauth/register", "application/json", strings.NewReader(string(bad))); r.StatusCode != 400 {
			t.Fatalf("confidential DCR accepted %d", r.StatusCode)
		}
	})
	t.Run("11_tokens_stored_only_as_digests", func(t *testing.T) {
		t1 := c.tokens(emulatedPrincipal)
		raw, _ := os.ReadFile(filepath.Join(h.dir, "state.json"))
		for _, k := range []string{"access_token", "refresh_token"} {
			if strings.Contains(string(raw), t1[k].(string)) {
				t.Fatalf("%s persisted in clear", k)
			}
		}
		if a := h.cli("audit", "--limit", "1000"); a["auditVerified"] != true {
			t.Fatal("audit chain broken")
		}
	})
	t.Run("12_delegation_revocation_revokes_oauth_tokens", func(t *testing.T) {
		t1 := c.tokens(emulatedPrincipal)
		h.cli("delegation", "revoke", "--id", dlg, "--by", "founder:acceptance-operator", "--reason", "acceptance")
		if st, _ := c.mcp(t1["access_token"].(string), "ping", map[string]any{}); st != 401 {
			t.Fatalf("token after delegation revocation %d", st)
		}
		if st, m := c.form("/oauth/token", url.Values{"grant_type": {"refresh_token"}, "refresh_token": {t1["refresh_token"].(string)}, "client_id": {c.clientID}}); st != 400 || m["error"] != "invalid_grant" {
			t.Fatalf("refresh after delegation revocation %d %v", st, m)
		}
		_, ch := pkce()
		id, _ := c.start(ch)
		cmd := h.cliErr("oauth", "approve", "--request", id, "--principal", emulatedPrincipal, "--by", "founder:acceptance-operator")
		if cmd == nil || !strings.Contains(h.lastErrOutput, "no active delegation") {
			t.Fatal("consent granted to a principal without delegations")
		}
	})
}

func TestOAuthServeRefusesUnsafeConfiguration(t *testing.T) {
	h := newHarness(t)
	for want, args := range map[string][]string{
		"must be https":                        {"--oauth", "--public-base-url", "http://ulp.example.org"},
		"requires --public-base-url":           {"--oauth"},
		"only permitted for a loopback issuer": {"--oauth", "--public-base-url", "https://ulp.example.org", "--oauth-allow-loopback-cimd"},
	} {
		if err := h.cliErr(append([]string{"serve", "--addr", "127.0.0.1:0"}, args...)...); err == nil || !strings.Contains(h.lastErrOutput, want) {
			t.Fatalf("%s: serve did not refuse as expected: %q", want, h.lastErrOutput)
		}
	}
}
