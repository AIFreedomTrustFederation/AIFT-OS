package monolithic0de

import (
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"
)

const (
	tIssuer   = "https://ulp.example.test"
	tResource = tIssuer + "/mcp"
	tClient   = "https://chatgpt.example.test/oauth/client.json"
	tRedirect = "https://chatgpt.example.test/connector_platform_oauth_redirect"
	tVerifier = "verifier-0123456789-abcdefghijklmnopqrstuvwxyz-ABCDEFG"
)

var tResources = []string{tIssuer, tResource}

func oauthStore(t *testing.T) (*Store, *v2Clock) {
	t.Helper()
	s, clk := v2Store(t)
	enroll(t, s, "agent:chatgpt", "reconcile", "test")
	if _, err := s.RegisterOAuthClient(tClient, "ChatGPT (test double)", []string{tRedirect}, "cimd", false); err != nil {
		t.Fatal(err)
	}
	return s, clk
}

func isOAuth(err error, code string) bool {
	var oe *OAuthError
	return errors.As(err, &oe) && oe.Code == code
}

func authorizeCode(t *testing.T, s *Store, principal string) string {
	t.Helper()
	r, handle, err := s.BeginAuthorization(AuthorizationRequest{ClientID: tClient, RedirectURI: tRedirect, CodeChallenge: PKCEChallenge(tVerifier), CodeChallengeMethod: "S256", Resource: tResource, State: "st"}, tResources)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.ApproveAuthorization(r.ID, principal, "founder:test"); err != nil {
		t.Fatal(err)
	}
	_, code, err := s.ContinueAuthorization(r.ID, handle)
	if err != nil || code == "" {
		t.Fatalf("continue: %v", err)
	}
	return code
}

func TestOAuthAuthorizeValidation(t *testing.T) {
	s, _ := oauthStore(t)
	base := AuthorizationRequest{ClientID: tClient, RedirectURI: tRedirect, CodeChallenge: PKCEChallenge(tVerifier), CodeChallengeMethod: "S256", Resource: tResource}
	cases := map[string]func(r *AuthorizationRequest){
		"plain PKCE":        func(r *AuthorizationRequest) { r.CodeChallengeMethod = "plain" },
		"no PKCE":           func(r *AuthorizationRequest) { r.CodeChallenge = ""; r.CodeChallengeMethod = "" },
		"redirect prefix":   func(r *AuthorizationRequest) { r.RedirectURI = tRedirect + "/x" },
		"redirect query":    func(r *AuthorizationRequest) { r.RedirectURI = tRedirect + "?a=b" },
		"unknown client":    func(r *AuthorizationRequest) { r.ClientID = "https://evil.example.test/c.json" },
		"foreign resource":  func(r *AuthorizationRequest) { r.Resource = "https://other.example.test/mcp" },
		"unsupported scope": func(r *AuthorizationRequest) { r.Scope = "admin" },
	}
	for name, mut := range cases {
		r := base
		mut(&r)
		if _, _, err := s.BeginAuthorization(r, tResources); err == nil {
			t.Fatalf("%s accepted", name)
		}
	}
	r, handle, err := s.BeginAuthorization(base, tResources)
	if err != nil {
		t.Fatal(err)
	}
	if st, code, _ := s.ContinueAuthorization(r.ID, handle); code != "" || st.Status != "pending" {
		t.Fatal("code issued before owner consent")
	}
	if _, _, err := s.ContinueAuthorization(r.ID, handle+"x"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("foreign browser handle: %v", err)
	}
	enroll(t, s, "agent:nodelegation")
	if _, _, err := s.ApproveAuthorization(r.ID, "agent:nodelegation", "founder:test"); !errors.Is(err, ErrNotDelegated) {
		t.Fatalf("consent to undelegated principal: %v", err)
	}
	if _, _, err := s.ApproveAuthorization(r.ID, "agent:unknown", "founder:test"); !errors.Is(err, ErrUnauthenticated) {
		t.Fatalf("consent to unknown principal: %v", err)
	}
	if _, _, err := s.ApproveAuthorization(r.ID, "agent:chatgpt", "founder:test"); err != nil {
		t.Fatal(err)
	}
	if _, code, _ := s.ContinueAuthorization(r.ID, handle); code == "" {
		t.Fatal("no code after consent")
	}
	if _, code, _ := s.ContinueAuthorization(r.ID, handle); code != "" {
		t.Fatal("second code issued for one request")
	}
}

func TestOAuthCodeExchangeAudienceAndHashes(t *testing.T) {
	s, _ := oauthStore(t)
	code := authorizeCode(t, s, "agent:chatgpt")
	if _, err := s.ExchangeCode(code, tClient, tRedirect, tVerifier+"x", tResource); !isOAuth(err, "invalid_grant") {
		t.Fatalf("wrong verifier: %v", err)
	}
	if _, err := s.ExchangeCode(code, tClient, tRedirect, tVerifier, tResource); !isOAuth(err, "invalid_grant") {
		t.Fatalf("code reuse after failure: %v", err)
	}
	code = authorizeCode(t, s, "agent:chatgpt")
	for name, c := range map[string][4]string{
		"client":   {"https://other.example.test/c.json", tRedirect, tVerifier, tResource},
		"redirect": {tClient, tRedirect + "x", tVerifier, tResource},
		"resource": {tClient, tRedirect, tVerifier, "https://other.example.test/mcp"},
	} {
		code := authorizeCode(t, s, "agent:chatgpt")
		if _, err := s.ExchangeCode(code, c[0], c[1], c[2], c[3]); err == nil {
			t.Fatalf("%s mismatch accepted", name)
		}
	}
	tr, err := s.ExchangeCode(code, tClient, tRedirect, tVerifier, tResource)
	if err != nil || tr.ExpiresIn != 300 || tr.TokenType != "Bearer" {
		t.Fatalf("exchange: %v %+v", err, tr)
	}
	if id, err := s.Authenticate(Credentials{Bearer: tr.AccessToken, Resources: tResources}); err != nil || id != "agent:chatgpt" {
		t.Fatalf("access token: %v", err)
	}
	if _, err := s.Authenticate(Credentials{Bearer: tr.AccessToken, Resources: []string{"https://other.example.test/mcp"}}); !errors.Is(err, ErrUnauthenticated) {
		t.Fatal("token accepted for another audience")
	}
	if _, err := s.Authenticate(Credentials{Bearer: tr.RefreshToken, Resources: tResources}); !errors.Is(err, ErrUnauthenticated) {
		t.Fatal("refresh token accepted as bearer")
	}
	// Code replay after success revokes the grant and its tokens.
	if _, err := s.ExchangeCode(code, tClient, tRedirect, tVerifier, tResource); !isOAuth(err, "invalid_grant") {
		t.Fatalf("code replay: %v", err)
	}
	if _, err := s.Authenticate(Credentials{Bearer: tr.AccessToken, Resources: tResources}); err == nil {
		t.Fatal("token survived code replay")
	}
	raw, _ := os.ReadFile(filepath.Join(s.dir, "state.json"))
	for _, secret := range []string{code, tr.AccessToken, tr.RefreshToken} {
		if strings.Contains(string(raw), secret) {
			t.Fatal("token value persisted in clear")
		}
	}
}

func TestOAuthRefreshRotationReplayAndExpiry(t *testing.T) {
	s, clk := oauthStore(t)
	tr, err := s.ExchangeCode(authorizeCode(t, s, "agent:chatgpt"), tClient, tRedirect, tVerifier, tResource)
	if err != nil {
		t.Fatal(err)
	}
	clk.add(601 * time.Second)
	if _, err := s.Authenticate(Credentials{Bearer: tr.AccessToken, Resources: tResources}); err == nil {
		t.Fatal("expired access token accepted")
	}
	tr2, err := s.RefreshToken(tr.RefreshToken, tClient, tResource)
	if err != nil || tr2.RefreshToken == tr.RefreshToken {
		t.Fatalf("rotate: %v", err)
	}
	if _, err := s.RefreshToken(tr2.RefreshToken, "https://other.example.test/c.json", ""); !isOAuth(err, "invalid_grant") {
		t.Fatalf("refresh by another client: %v", err)
	}
	if _, err := s.Authenticate(Credentials{Bearer: tr2.AccessToken, Resources: tResources}); err != nil {
		t.Fatalf("rotated access: %v", err)
	}
	if _, err := s.RefreshToken(tr.RefreshToken, tClient, ""); !isOAuth(err, "invalid_grant") {
		t.Fatalf("refresh replay: %v", err)
	}
	if _, err := s.Authenticate(Credentials{Bearer: tr2.AccessToken, Resources: tResources}); err == nil {
		t.Fatal("family survived refresh replay")
	}
	if _, err := s.RefreshToken(tr2.RefreshToken, tClient, ""); err == nil {
		t.Fatal("refresh after family revocation")
	}
	// Codes expire after 60s.
	code := authorizeCode(t, s, "agent:chatgpt")
	clk.add(61 * time.Second)
	if _, err := s.ExchangeCode(code, tClient, tRedirect, tVerifier, tResource); !isOAuth(err, "invalid_grant") {
		t.Fatalf("expired code: %v", err)
	}
}

func TestOAuthRevocationTiedToULP002(t *testing.T) {
	s, _ := oauthStore(t)
	tr, _ := s.ExchangeCode(authorizeCode(t, s, "agent:chatgpt"), tClient, tRedirect, tVerifier, tResource)
	if err := s.RevokeOAuthToken(tr.AccessToken, "https://other.example.test/c.json"); !isOAuth(err, "invalid_client") {
		t.Fatalf("revoke by another client: %v", err)
	}
	if err := s.RevokeOAuthToken(tr.AccessToken, tClient); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Authenticate(Credentials{Bearer: tr.AccessToken, Resources: tResources}); err == nil {
		t.Fatal("RFC 7009 revoked access token accepted")
	}
	tr2, err := s.RefreshToken(tr.RefreshToken, tClient, "")
	if err != nil {
		t.Fatalf("refresh after access revocation: %v", err)
	}
	ds, _ := s.Delegations("agent:chatgpt")
	if _, err := s.RevokeDelegation(ds[0].ID, "founder:test", "test"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Authenticate(Credentials{Bearer: tr2.AccessToken, Resources: tResources}); err == nil {
		t.Fatal("token survived revocation of the principal's last delegation")
	}
	if _, err := s.RefreshToken(tr2.RefreshToken, tClient, ""); err == nil {
		t.Fatal("refresh survived delegation revocation")
	}
	gs, _ := s.OAuthGrants()
	if len(gs) != 1 || gs[0].Status != "revoked" {
		t.Fatalf("grants %+v", gs)
	}
	// Principal revocation.
	enroll(t, s, "agent:second", "test")
	tr3, _ := s.ExchangeCode(authorizeCode(t, s, "agent:second"), tClient, tRedirect, tVerifier, tResource)
	if _, err := s.RevokePrincipal("agent:second", "founder:test", "test"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Authenticate(Credentials{Bearer: tr3.AccessToken, Resources: tResources}); err == nil {
		t.Fatal("token survived principal revocation")
	}
}

func TestOAuthFailsClosedWithoutIssuerKey(t *testing.T) {
	s, _ := oauthStore(t)
	if err := os.Remove(filepath.Join(s.dir, issuerKeyFile)); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.BeginAuthorization(AuthorizationRequest{ClientID: tClient, RedirectURI: tRedirect, CodeChallenge: PKCEChallenge(tVerifier), CodeChallengeMethod: "S256", Resource: tResource}, tResources); !errors.Is(err, ErrIssuerUnavailable) {
		t.Fatalf("authorize without issuer: %v", err)
	}
	if _, err := s.ExchangeCode("x", tClient, tRedirect, tVerifier, ""); !errors.Is(err, ErrIssuerUnavailable) {
		t.Fatalf("token without issuer: %v", err)
	}
	if _, err := s.RefreshToken("x", tClient, ""); !errors.Is(err, ErrIssuerUnavailable) {
		t.Fatalf("refresh without issuer: %v", err)
	}
}

func TestOAuthClientURLValidation(t *testing.T) {
	for raw, loop := range map[string]bool{"https://chatgpt.com/c.json": false, "http://127.0.0.1:9/c.json": true} {
		if _, err := ValidateClientURL(raw, loop); err != nil {
			t.Fatalf("%s: %v", raw, err)
		}
	}
	for raw, loop := range map[string]bool{"http://example.com/c.json": true, "http://127.0.0.1:9/c.json": false, "https://u:p@example.com/c": false, "https://example.com/c#f": false, "javascript:alert(1)": true} {
		if _, err := ValidateClientURL(raw, loop); err == nil {
			t.Fatalf("%s accepted", raw)
		}
	}
	s, _ := v2Store(t)
	if _, err := s.RegisterOAuthClient("", "x", []string{"http://example.com/cb"}, "dcr", false); err == nil {
		t.Fatal("http redirect accepted for DCR")
	}
}

func TestOAuthOnlyPrincipalHasNoDirectCredential(t *testing.T) {
	s, _ := v2Store(t)
	if _, err := s.EnrollPrincipal("agent:nocred", "agent", "", "", "", "founder:test"); err == nil {
		t.Fatal("credential-less enrollment accepted without --oauth-only")
	}
	if _, err := s.EnrollOAuthPrincipal("agent:chatgpt", "agent", "", "founder:test"); err != nil {
		t.Fatal(err)
	}
	for _, c := range []Credentials{{Principal: "agent:chatgpt"}, {Principal: "agent:chatgpt", Bearer: ""}, {Bearer: strings.Repeat("a", 40)}} {
		if _, err := s.Authenticate(c); err == nil {
			t.Fatalf("oauth-only principal authenticated directly with %+v", c)
		}
	}
}

// TestOAuthFUIPv1GrantConformance checks the agent-lane grant against the
// FUIP v1 reference decision inputs (AIFT-Genesis #17): exact audience,
// opaque per-audience subject, tenant/resource identifiers, <=300s access
// grants and scopes bounded by the ULP-002 delegation.
func TestOAuthFUIPv1GrantConformance(t *testing.T) {
	s, _ := oauthStore(t)
	enroll(t, s, "agent:other", "test")
	fuipID := regexp.MustCompile("^[A-Za-z0-9_-]{1,128}$")
	tr, err := s.ExchangeCode(authorizeCode(t, s, "agent:chatgpt"), tClient, tRedirect, tVerifier, tResource)
	if err != nil {
		t.Fatal(err)
	}
	v, err := s.FUIPGrantView(tr.AccessToken, FUIPCanonicalIssuer)
	if err != nil {
		t.Fatal(err)
	}
	if v["active"] != true || v["audience"] != "aift-os" || v["role"] != "agent" || v["tenant"] != "federation" || v["resource"] != "ulp-lease-authority" || v["resource_indicator"] != tResource {
		t.Fatalf("grant view %v", v)
	}
	for _, k := range []string{"subject", "grant_id", "session_id", "tenant", "resource"} {
		if !fuipID.MatchString(v[k].(string)) {
			t.Fatalf("%s=%q is not a FUIP identifier", k, v[k])
		}
	}
	if strings.Contains(v["subject"].(string), "chatgpt") {
		t.Fatal("subject leaks the principal id")
	}
	if ttl := v["expires_at"].(int64) - v["issued_at"].(int64); ttl <= 0 || ttl > 300 {
		t.Fatalf("access ttl %d", ttl)
	}
	if got := strings.Join(v["scopes"].([]string), ","); got != "os:ulp:reconcile,os:ulp:test" {
		t.Fatalf("scopes %s exceed or differ from the delegation", got)
	}
	// Stable per principal+audience, distinct across principals.
	tr2, _ := s.ExchangeCode(authorizeCode(t, s, "agent:chatgpt"), tClient, tRedirect, tVerifier, tResource)
	v2, _ := s.FUIPGrantView(tr2.AccessToken, FUIPCanonicalIssuer)
	tr3, _ := s.ExchangeCode(authorizeCode(t, s, "agent:other"), tClient, tRedirect, tVerifier, tResource)
	v3, _ := s.FUIPGrantView(tr3.AccessToken, FUIPCanonicalIssuer)
	if v2["subject"] != v["subject"] || v3["subject"] == v["subject"] || v2["grant_id"] == v["grant_id"] {
		t.Fatalf("subject stability: %v %v %v", v["subject"], v2["subject"], v3["subject"])
	}
	// A grant without the FUIP agent-lane audience is never accepted.
	if err := s.mutate(func(st *State) error { st.OAuthGrants[v["grant_id"].(string)].Audience = "aift-mcp"; return nil }); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Authenticate(Credentials{Bearer: tr.AccessToken, Resources: tResources}); err == nil {
		t.Fatal("non-FUIP audience grant accepted")
	}
}
