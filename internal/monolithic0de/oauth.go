package monolithic0de

// ULP-002 native OAuth 2.1 authorization server (increment 2).
//
// This is not a new identity authority. It is a credential-delivery front end
// for the ULP-002 principals already enrolled in this store:
//
//   - the only identities it can issue tokens for are active ULP-002
//     principals (no user table, no passwords, no self-registration of
//     identities);
//   - an OAuth client becomes usable only when the owner approves a pending
//     authorization locally and maps it to an enrolled principal that holds at
//     least one active delegation (consent = OAuthGrant);
//   - an access token authenticates as that principal and nothing more: every
//     lease, renewal, transaction and evidence call still runs the ULP-002
//     delegation checks and the ULP-001 mutation boundary;
//   - authorization codes, access tokens, refresh tokens and browser handles
//     are random 256-bit values stored only as SHA-256 digests in the same
//     store, under the same lock and audit journal; grant approvals are signed
//     by the same operator-initialised issuer key, and every endpoint fails
//     closed without it;
//   - revoking the principal, or its last active delegation, revokes its
//     grants and every outstanding token immediately.

import (
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"sort"
	"strings"
	"time"
)

const (
	OAuthAccessTTL       = 300 * time.Second // FUIP v1 credential.access_ttl_seconds
	OAuthRefreshTTL      = 14 * 24 * time.Hour
	OAuthCodeTTL         = 60 * time.Second
	OAuthRequestTTL      = 15 * time.Minute
	OAuthScope           = "ulp"
	OAuthMaxClients      = 256
	OAuthMaxPending      = 64
	oauthTokenPrefixAcc  = "ulpat_"
	oauthTokenPrefixRef  = "ulprt_"
	oauthTokenPrefixCode = "ulpac_"
	oauthTokenPrefixHndl = "ulpbh_"
)

// OAuthError is an RFC 6749 error.
type OAuthError struct {
	Code   string
	Desc   string
	Status int
}

func (e *OAuthError) Error() string { return e.Code + ": " + e.Desc }

func oerr(code, desc string) *OAuthError { return &OAuthError{Code: code, Desc: desc, Status: 400} }

var (
	challengeRe = regexp.MustCompile(`^[A-Za-z0-9_-]{43}$`)
	verifierRe  = regexp.MustCompile(`^[A-Za-z0-9._~-]{43,128}$`)
	stateRe     = regexp.MustCompile(`^[\x20-\x7e]{0,512}$`)
)

type OAuthClient struct {
	ClientID     string    `json:"clientId"`
	Name         string    `json:"name,omitempty"`
	RedirectURIs []string  `json:"redirectUris"`
	Source       string    `json:"source"` // cimd|dcr|predefined
	Status       string    `json:"status"` // active|disabled
	CreatedAt    time.Time `json:"createdAt"`
	UpdatedAt    time.Time `json:"updatedAt"`
}

type OAuthRequest struct {
	ID            string    `json:"id"`
	ClientID      string    `json:"clientId"`
	ClientName    string    `json:"clientName,omitempty"`
	RedirectURI   string    `json:"redirectUri"`
	CodeChallenge string    `json:"codeChallenge"`
	Resource      string    `json:"resource"`
	Scope         string    `json:"scope"`
	State         string    `json:"state,omitempty"`
	HandleHash    string    `json:"handleHash"`
	Status        string    `json:"status"` // pending|approved|denied|code-issued|expired
	Principal     string    `json:"principal,omitempty"`
	GrantID       string    `json:"grantId,omitempty"`
	DecidedBy     string    `json:"decidedBy,omitempty"`
	CreatedAt     time.Time `json:"createdAt"`
	ExpiresAt     time.Time `json:"expiresAt"`
}

// FUIP v1 conformance (AIFT-Genesis #17, aift.fuip.authorization.v1). This
// authorization server is FUIP's agent-principal lane: it serves only ULP-002
// enrolled agents. Human accounts stay with the FUIP account authority.
const (
	FUIPContract        = "aift.fuip.authorization.v1"
	FUIPCanonicalIssuer = "https://identity.aifreedomtrust.com" // proposed, not commissioned
	FUIPAudience        = "aift-os"                             // FUIP application "os"
	FUIPAgentRole       = "agent"                               // pending FUIP's separate agent-delegation contract
	FUIPTenant          = "federation"
	FUIPResource        = "ulp-lease-authority"
	FUIPScopePrefix     = "os:ulp:"
	FUIPMaxAccessTTL    = 300 * time.Second
)

// fuipSubject is a stable opaque per-audience subject for a principal, bound
// to the issuer key lineage (FUIP: never a username or public identifier).
func fuipSubject(issuerKeyID, audience, principal string) string {
	return "agt_" + HashToken(issuerKeyID + "\n" + audience + "\n" + principal)[:32]
}

// fuipScopesLocked derives the grant's scopes from the principal's active
// delegations: a token can never carry more than the delegation.
func fuipScopesLocked(st *State, principal string) []string {
	seen := map[string]bool{}
	var out []string
	for _, d := range st.Delegations {
		if d.Principal != principal || d.Status != "active" {
			continue
		}
		for _, op := range d.Operations {
			if sc := FUIPScopePrefix + op; !seen[sc] {
				seen[sc] = true
				out = append(out, sc)
			}
		}
	}
	sort.Strings(out)
	return out
}

type OAuthGrant struct {
	// FUIP grant fields (see FUIPGrantView).
	Audience     string    `json:"audience,omitempty"`
	Subject      string    `json:"subject,omitempty"`
	Tenant       string    `json:"tenant,omitempty"`
	FUIPResource string    `json:"fuipResource,omitempty"`
	Role         string    `json:"role,omitempty"`
	Scopes       []string  `json:"scopes,omitempty"`
	IssuerKeyID  string    `json:"issuerKeyId,omitempty"`
	ID           string    `json:"id"`
	ClientID     string    `json:"clientId"`
	Principal    string    `json:"principal"`
	Status       string    `json:"status"` // active|revoked
	ApprovedBy   string    `json:"approvedBy"`
	CreatedAt    time.Time `json:"createdAt"`
	UpdatedAt    time.Time `json:"updatedAt"`
	Reason       string    `json:"reason,omitempty"`
}

// OAuthToken is stored under the SHA-256 digest of the token value; the
// value itself is never persisted.
type OAuthToken struct {
	Kind        string    `json:"kind"` // code|access|refresh
	GrantID     string    `json:"grantId"`
	RequestID   string    `json:"requestId,omitempty"`
	ClientID    string    `json:"clientId"`
	Principal   string    `json:"principal"`
	Resource    string    `json:"resource"`
	Scope       string    `json:"scope"`
	RedirectURI string    `json:"redirectUri,omitempty"`
	Challenge   string    `json:"challenge,omitempty"`
	Status      string    `json:"status"` // active|used|revoked
	IssuedAt    time.Time `json:"issuedAt"`
	ExpiresAt   time.Time `json:"expiresAt"`
	Parent      string    `json:"parent,omitempty"` // digest of the code/refresh that produced it
}

// TokenResponse is the RFC 6749 section 5.1 response.
type TokenResponse struct {
	AccessToken  string `json:"access_token"`
	TokenType    string `json:"token_type"`
	ExpiresIn    int    `json:"expires_in"`
	RefreshToken string `json:"refresh_token"`
	Scope        string `json:"scope"`
}

func ensureOAuth(st *State) {
	ensureV2(st)
	if st.OAuthClients == nil {
		st.OAuthClients = map[string]*OAuthClient{}
	}
	if st.OAuthRequests == nil {
		st.OAuthRequests = map[string]*OAuthRequest{}
	}
	if st.OAuthGrants == nil {
		st.OAuthGrants = map[string]*OAuthGrant{}
	}
	if st.OAuthTokens == nil {
		st.OAuthTokens = map[string]*OAuthToken{}
	}
}

func randToken(prefix string) string {
	return prefix + newID() + newID()
}

func pruneOAuthLocked(st *State, now time.Time) {
	for h, t := range st.OAuthTokens {
		if now.After(t.ExpiresAt.Add(24 * time.Hour)) {
			delete(st.OAuthTokens, h)
		}
	}
	for id, r := range st.OAuthRequests {
		if now.After(r.ExpiresAt.Add(time.Hour)) {
			delete(st.OAuthRequests, id)
		}
	}
}

// IsLoopbackURL reports whether u is http(s) on a loopback host.
func IsLoopbackURL(u *url.URL) bool {
	h := u.Hostname()
	return h == "localhost" || h == "127.0.0.1" || h == "::1"
}

// ValidateClientURL accepts https URLs, or http on loopback when allowed.
func ValidateClientURL(raw string, allowLoopbackHTTP bool) (*url.URL, error) {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" || u.Fragment != "" || u.User != nil || len(raw) > 512 {
		return nil, fmt.Errorf("invalid URL")
	}
	switch {
	case u.Scheme == "https":
	case u.Scheme == "http" && allowLoopbackHTTP && IsLoopbackURL(u):
	default:
		return nil, fmt.Errorf("URL must be https")
	}
	return u, nil
}

// RegisterOAuthClient records a DCR or operator-predefined public client.
// Clients carry no authority; only an owner-approved grant does.
func (s *Store) RegisterOAuthClient(clientID, name string, redirectURIs []string, source string, allowLoopbackHTTP bool) (*OAuthClient, error) {
	if source != "dcr" && source != "predefined" && source != "cimd" {
		return nil, ErrInvalidRequest
	}
	if len(redirectURIs) == 0 || len(redirectURIs) > 10 || len(name) > 120 || ContainsPrivateData(name) {
		return nil, oerr("invalid_client_metadata", "redirect_uris required (max 10)")
	}
	for _, r := range redirectURIs {
		if _, err := ValidateClientURL(r, allowLoopbackHTTP); err != nil {
			return nil, oerr("invalid_redirect_uri", r+": "+err.Error())
		}
	}
	if clientID == "" {
		clientID = "dcr-" + newID()
	}
	var out OAuthClient
	err := s.mutate(func(st *State) error {
		ensureOAuth(st)
		now := s.now()
		c, ok := st.OAuthClients[clientID]
		if !ok {
			if len(st.OAuthClients) >= OAuthMaxClients {
				return oerr("invalid_client_metadata", "client registry full")
			}
			c = &OAuthClient{ClientID: clientID, CreatedAt: now}
			st.OAuthClients[clientID] = c
		} else if c.Source != source {
			return oerr("invalid_client_metadata", "client id already registered by another mechanism")
		}
		c.Name, c.RedirectURIs, c.Source, c.Status, c.UpdatedAt = name, append([]string(nil), redirectURIs...), source, "active", now
		s.auditLocked(st, now, "oauth-client", nil, source, "client="+clientID)
		out = *c
		return nil
	})
	if err != nil {
		return nil, err
	}
	return &out, nil
}

// OAuthClients lists registered clients.
func (s *Store) OAuthClients() ([]OAuthClient, error) {
	st, err := s.readState()
	if err != nil {
		return nil, err
	}
	ensureOAuth(st)
	out := []OAuthClient{}
	for _, c := range st.OAuthClients {
		out = append(out, *c)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ClientID < out[j].ClientID })
	return out, nil
}

// AuthorizationRequest is a validated /authorize request.
type AuthorizationRequest struct {
	ClientID            string
	RedirectURI         string
	CodeChallenge       string
	CodeChallengeMethod string
	Resource            string
	Scope               string
	State               string
}

// BeginAuthorization records a pending request that only the owner can
// approve. It returns the request id and a browser handle (shown once).
func (s *Store) BeginAuthorization(req AuthorizationRequest, allowedResources []string) (*OAuthRequest, string, error) {
	if _, err := s.loadIssuer(); err != nil {
		return nil, "", err
	}
	if req.CodeChallengeMethod != "S256" {
		return nil, "", oerr("invalid_request", "code_challenge_method must be S256")
	}
	if !challengeRe.MatchString(req.CodeChallenge) {
		return nil, "", oerr("invalid_request", "code_challenge must be a base64url SHA-256 digest")
	}
	if !stateRe.MatchString(req.State) {
		return nil, "", oerr("invalid_request", "invalid state")
	}
	if req.Scope == "" {
		req.Scope = OAuthScope
	}
	for _, sc := range strings.Fields(req.Scope) {
		if sc != OAuthScope && sc != "openid" && sc != "offline_access" {
			return nil, "", oerr("invalid_scope", "only the 'ulp' scope is offered")
		}
	}
	if req.Resource == "" && len(allowedResources) > 0 {
		req.Resource = allowedResources[len(allowedResources)-1]
	}
	okRes := false
	for _, r := range allowedResources {
		if r == req.Resource {
			okRes = true
		}
	}
	if !okRes {
		return nil, "", oerr("invalid_target", "resource is not served by this node")
	}
	handle := randToken(oauthTokenPrefixHndl)
	var out OAuthRequest
	err := s.mutate(func(st *State) error {
		ensureOAuth(st)
		now := s.now()
		pruneOAuthLocked(st, now)
		c, ok := st.OAuthClients[req.ClientID]
		if !ok || c.Status != "active" {
			return oerr("unauthorized_client", "unknown client_id")
		}
		match := false
		for _, r := range c.RedirectURIs {
			if r == req.RedirectURI {
				match = true
			}
		}
		if !match {
			return oerr("invalid_request", "redirect_uri does not exactly match a registered redirect URI")
		}
		pending := 0
		for _, r := range st.OAuthRequests {
			if r.Status == "pending" && now.Before(r.ExpiresAt) {
				pending++
			}
		}
		if pending >= OAuthMaxPending {
			return &OAuthError{Code: "temporarily_unavailable", Desc: "too many pending authorizations", Status: 503}
		}
		r := &OAuthRequest{ID: "oar-" + newID()[:20], ClientID: c.ClientID, ClientName: c.Name, RedirectURI: req.RedirectURI, CodeChallenge: req.CodeChallenge,
			Resource: req.Resource, Scope: OAuthScope, State: req.State, HandleHash: HashToken(handle), Status: "pending", CreatedAt: now, ExpiresAt: now.Add(OAuthRequestTTL)}
		st.OAuthRequests[r.ID] = r
		s.auditLocked(st, now, "oauth-authorize", nil, "pending", "request="+r.ID+" client="+c.ClientID)
		out = *r
		return nil
	})
	if err != nil {
		return nil, "", err
	}
	return &out, handle, nil
}

// PendingAuthorizations lists requests awaiting owner consent.
func (s *Store) PendingAuthorizations() ([]OAuthRequest, error) {
	st, err := s.readState()
	if err != nil {
		return nil, err
	}
	ensureOAuth(st)
	now := s.now()
	out := []OAuthRequest{}
	for _, r := range st.OAuthRequests {
		if r.Status == "pending" && now.Before(r.ExpiresAt) {
			cp := *r
			cp.HandleHash = ""
			out = append(out, cp)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].CreatedAt.Before(out[j].CreatedAt) })
	return out, nil
}

func hasActiveDelegationLocked(st *State, principal string) bool {
	for _, d := range st.Delegations {
		if d.Principal == principal && d.Status == "active" {
			return true
		}
	}
	return false
}

// ApproveAuthorization is the owner consent step: it maps the OAuth client
// to an enrolled principal with at least one active delegation.
func (s *Store) ApproveAuthorization(requestID, principal, by string) (*OAuthGrant, Receipt, error) {
	if by == "" {
		return nil, Receipt{}, ErrInvalidRequest
	}
	is, err := s.loadIssuer()
	if err != nil {
		return nil, Receipt{}, err
	}
	var out OAuthGrant
	var rc Receipt
	err = s.mutate(func(st *State) error {
		ensureOAuth(st)
		now := s.now()
		r, ok := st.OAuthRequests[requestID]
		if !ok {
			return ErrNotFound
		}
		if r.Status != "pending" || !now.Before(r.ExpiresAt) {
			return fmt.Errorf("%w: request is %s", ErrInvalidRequest, r.Status)
		}
		if _, err := activePrincipalLocked(st, principal); err != nil {
			return err
		}
		if !hasActiveDelegationLocked(st, principal) {
			return fmt.Errorf("%w: principal %s holds no active delegation", ErrNotDelegated, principal)
		}
		g := &OAuthGrant{ID: "ogr-" + newID()[:20], ClientID: r.ClientID, Principal: principal, Status: "active", ApprovedBy: by, CreatedAt: now, UpdatedAt: now,
			Audience: FUIPAudience, Subject: fuipSubject(is.id, FUIPAudience, principal), Tenant: FUIPTenant, FUIPResource: FUIPResource,
			Role: FUIPAgentRole, Scopes: fuipScopesLocked(st, principal), IssuerKeyID: is.id}
		st.OAuthGrants[g.ID] = g
		r.Status, r.Principal, r.GrantID, r.DecidedBy = "approved", principal, g.ID, by
		s.auditLocked(st, now, "oauth-consent", nil, "approved", "request="+r.ID+" grant="+g.ID+" client="+r.ClientID+" principal="+principal+" by="+by)
		out = *g
		rc = is.sign(Receipt{Type: "oauth-grant", Subject: g.ID, Principal: principal, State: "active", Digest: "client:" + r.ClientID + " aud:" + FUIPAudience + " sub:" + g.Subject, IssuedAt: now, AuditSeq: st.Seq, AuditHash: st.Chain})
		return nil
	})
	if err != nil {
		return nil, Receipt{}, err
	}
	return &out, rc, nil
}

// DenyAuthorization rejects a pending request.
func (s *Store) DenyAuthorization(requestID, by string) error {
	return s.mutate(func(st *State) error {
		ensureOAuth(st)
		r, ok := st.OAuthRequests[requestID]
		if !ok {
			return ErrNotFound
		}
		if r.Status != "pending" {
			return ErrInvalidRequest
		}
		r.Status, r.DecidedBy = "denied", by
		s.auditLocked(st, s.now(), "oauth-consent", nil, "denied", "request="+r.ID+" by="+by)
		return nil
	})
}

// ContinueAuthorization is called by the browser that started the request
// (proved by its handle). It returns the status and, once approved, a
// one-time authorization code (issued once; stored only as a digest).
func (s *Store) ContinueAuthorization(requestID, handle string) (*OAuthRequest, string, error) {
	if _, err := s.loadIssuer(); err != nil {
		return nil, "", err
	}
	var out OAuthRequest
	code := ""
	err := s.mutate(func(st *State) error {
		ensureOAuth(st)
		now := s.now()
		r, ok := st.OAuthRequests[requestID]
		if !ok || handle == "" || HashToken(handle) != r.HandleHash {
			return ErrNotFound
		}
		if r.Status == "pending" && !now.Before(r.ExpiresAt) {
			r.Status = "expired"
		}
		if r.Status == "approved" {
			g, ok := st.OAuthGrants[r.GrantID]
			if !ok || g.Status != "active" {
				r.Status = "denied"
			} else {
				code = randToken(oauthTokenPrefixCode)
				st.OAuthTokens[HashToken(code)] = &OAuthToken{Kind: "code", GrantID: g.ID, RequestID: r.ID, ClientID: r.ClientID, Principal: g.Principal, Resource: r.Resource,
					Scope: r.Scope, RedirectURI: r.RedirectURI, Challenge: r.CodeChallenge, Status: "active", IssuedAt: now, ExpiresAt: now.Add(OAuthCodeTTL)}
				r.Status = "code-issued"
				s.auditLocked(st, now, "oauth-code", nil, "issued", "request="+r.ID+" grant="+g.ID)
			}
		}
		out = *r
		out.HandleHash = ""
		return nil
	})
	if err != nil {
		return nil, "", err
	}
	return &out, code, nil
}

// PKCEChallenge returns BASE64URL(SHA256(verifier)).
func PKCEChallenge(verifier string) string {
	sum := sha256.Sum256([]byte(verifier))
	return base64.RawURLEncoding.EncodeToString(sum[:])
}

func (s *Store) issuePairLocked(st *State, now time.Time, parent *OAuthToken, parentHash string) TokenResponse {
	at := randToken(oauthTokenPrefixAcc)
	rt := randToken(oauthTokenPrefixRef)
	base := OAuthToken{GrantID: parent.GrantID, ClientID: parent.ClientID, Principal: parent.Principal, Resource: parent.Resource, Scope: parent.Scope, Status: "active", IssuedAt: now, Parent: parentHash}
	a, r := base, base
	a.Kind, a.ExpiresAt = "access", now.Add(OAuthAccessTTL)
	r.Kind, r.ExpiresAt = "refresh", now.Add(OAuthRefreshTTL)
	st.OAuthTokens[HashToken(at)] = &a
	st.OAuthTokens[HashToken(rt)] = &r
	return TokenResponse{AccessToken: at, TokenType: "Bearer", ExpiresIn: int(OAuthAccessTTL / time.Second), RefreshToken: rt, Scope: parent.Scope}
}

func (s *Store) revokeGrantLocked(st *State, grantID, by, reason string) int {
	ensureOAuth(st)
	n := 0
	now := s.now()
	if g, ok := st.OAuthGrants[grantID]; ok && g.Status == "active" {
		g.Status, g.Reason, g.UpdatedAt = "revoked", reason, now
		s.auditLocked(st, now, "oauth-grant-revoke", nil, "revoked", "grant="+grantID+" by="+by+" reason="+reason)
	}
	for _, t := range st.OAuthTokens {
		if t.GrantID == grantID && t.Status != "revoked" {
			t.Status = "revoked"
			n++
		}
	}
	return n
}

func (s *Store) revokePrincipalGrantsLocked(st *State, principal, by, reason string) {
	ensureOAuth(st)
	for id, g := range st.OAuthGrants {
		if g.Principal == principal {
			s.revokeGrantLocked(st, id, by, reason)
		}
	}
}

func checkGrantLocked(st *State, t *OAuthToken) error {
	g, ok := st.OAuthGrants[t.GrantID]
	if !ok || g.Status != "active" {
		return oerr("invalid_grant", "grant revoked")
	}
	if g.Audience != FUIPAudience || g.Role != FUIPAgentRole {
		return oerr("invalid_grant", "grant is not a FUIP agent-lane grant")
	}
	if _, err := activePrincipalLocked(st, t.Principal); err != nil {
		return oerr("invalid_grant", "principal not active")
	}
	if !hasActiveDelegationLocked(st, t.Principal) {
		return oerr("invalid_grant", "principal holds no active delegation")
	}
	return nil
}

// ExchangeCode implements grant_type=authorization_code with mandatory PKCE.
// Any failure consumes the code; a replayed code revokes the whole grant.
func (s *Store) ExchangeCode(code, clientID, redirectURI, verifier, resource string) (*TokenResponse, error) {
	if _, err := s.loadIssuer(); err != nil {
		return nil, err
	}
	var out TokenResponse
	var result error
	// Consumption and replay revocation must persist even when the request
	// fails, so the outcome is carried out of mutate() instead of aborting it.
	err := s.mutate(func(st *State) error {
		result = func() error {
			ensureOAuth(st)
			now := s.now()
			h := HashToken(code)
			t, ok := st.OAuthTokens[h]
			if !ok || t.Kind != "code" {
				return oerr("invalid_grant", "unknown authorization code")
			}
			if t.Status == "used" {
				s.revokeGrantLocked(st, t.GrantID, "oauth", "authorization code replay")
				return oerr("invalid_grant", "authorization code already used; grant revoked")
			}
			if t.Status != "active" {
				return oerr("invalid_grant", "authorization code revoked")
			}
			t.Status = "used"
			if !now.Before(t.ExpiresAt) {
				return oerr("invalid_grant", "authorization code expired")
			}
			if t.ClientID != clientID {
				return oerr("invalid_grant", "client_id mismatch")
			}
			if t.RedirectURI != redirectURI {
				return oerr("invalid_grant", "redirect_uri mismatch")
			}
			if !verifierRe.MatchString(verifier) || PKCEChallenge(verifier) != t.Challenge {
				return oerr("invalid_grant", "PKCE verification failed")
			}
			if resource != "" && resource != t.Resource {
				return oerr("invalid_target", "resource mismatch")
			}
			if err := checkGrantLocked(st, t); err != nil {
				return err
			}
			out = s.issuePairLocked(st, now, t, h)
			s.auditLocked(st, now, "oauth-token", nil, "issued", "grant="+t.GrantID+" via=authorization_code")
			return nil
		}()
		return nil
	})
	if err != nil {
		return nil, err
	}
	if result != nil {
		return nil, result
	}
	return &out, nil
}

// RefreshToken rotates a refresh token. Reuse of a rotated refresh token is
// treated as theft: the whole grant and all its tokens are revoked.
func (s *Store) RefreshToken(refresh, clientID, resource string) (*TokenResponse, error) {
	if _, err := s.loadIssuer(); err != nil {
		return nil, err
	}
	var out TokenResponse
	var result error
	err := s.mutate(func(st *State) error {
		result = func() error {
			ensureOAuth(st)
			now := s.now()
			pruneOAuthLocked(st, now)
			h := HashToken(refresh)
			t, ok := st.OAuthTokens[h]
			if !ok || t.Kind != "refresh" {
				return oerr("invalid_grant", "unknown refresh token")
			}
			if t.Status == "used" {
				s.revokeGrantLocked(st, t.GrantID, "oauth", "refresh token replay")
				return oerr("invalid_grant", "refresh token already rotated; grant revoked")
			}
			if t.Status != "active" || !now.Before(t.ExpiresAt) {
				return oerr("invalid_grant", "refresh token not active")
			}
			if t.ClientID != clientID {
				return oerr("invalid_grant", "client_id mismatch")
			}
			if resource != "" && resource != t.Resource {
				return oerr("invalid_target", "resource mismatch")
			}
			if err := checkGrantLocked(st, t); err != nil {
				return err
			}
			t.Status = "used"
			out = s.issuePairLocked(st, now, t, h)
			s.auditLocked(st, now, "oauth-token", nil, "issued", "grant="+t.GrantID+" via=refresh_token")
			return nil
		}()
		return nil
	})
	if err != nil {
		return nil, err
	}
	if result != nil {
		return nil, result
	}
	return &out, nil
}

// RevokeOAuthToken implements RFC 7009. Revoking a refresh token revokes the
// grant; revoking an access token revokes that token. Unknown tokens are not
// an error (RFC 7009 section 2.2).
func (s *Store) RevokeOAuthToken(token, clientID string) error {
	return s.mutate(func(st *State) error {
		ensureOAuth(st)
		t, ok := st.OAuthTokens[HashToken(token)]
		if !ok {
			return nil
		}
		if clientID != "" && t.ClientID != clientID {
			return &OAuthError{Code: "invalid_client", Desc: "token was not issued to this client", Status: 401}
		}
		if t.Kind == "refresh" {
			s.revokeGrantLocked(st, t.GrantID, "client", "refresh token revoked")
			return nil
		}
		t.Status = "revoked"
		s.auditLocked(st, s.now(), "oauth-token-revoke", nil, "revoked", "grant="+t.GrantID+" kind="+t.Kind)
		return nil
	})
}

// RevokeOAuthGrant is the owner revocation of a consent grant.
func (s *Store) RevokeOAuthGrant(grantID, by, reason string) (int, error) {
	n := 0
	err := s.mutate(func(st *State) error {
		ensureOAuth(st)
		if _, ok := st.OAuthGrants[grantID]; !ok {
			return ErrNotFound
		}
		n = s.revokeGrantLocked(st, grantID, by, reason)
		return nil
	})
	return n, err
}

// OAuthGrants lists consent grants.
func (s *Store) OAuthGrants() ([]OAuthGrant, error) {
	st, err := s.readState()
	if err != nil {
		return nil, err
	}
	ensureOAuth(st)
	out := []OAuthGrant{}
	for _, g := range st.OAuthGrants {
		out = append(out, *g)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].CreatedAt.Before(out[j].CreatedAt) })
	return out, nil
}

// authenticateOAuthLocked resolves an access token to its principal. found is
// false when the value is not an OAuth token at all.
func authenticateOAuthLocked(st *State, now time.Time, bearer string, resources []string) (string, bool, error) {
	ensureOAuth(st)
	t, ok := st.OAuthTokens[HashToken(bearer)]
	if !ok {
		return "", false, nil
	}
	if t.Kind != "access" || t.Status != "active" || !now.Before(t.ExpiresAt) || t.ExpiresAt.Sub(t.IssuedAt) > FUIPMaxAccessTTL {
		return "", true, ErrUnauthenticated
	}
	aud := false
	for _, r := range resources {
		if r == t.Resource {
			aud = true
		}
	}
	if !aud {
		return "", true, ErrUnauthenticated
	}
	if err := checkGrantLocked(st, t); err != nil {
		if _, perr := activePrincipalLocked(st, t.Principal); errors.Is(perr, ErrRevoked) {
			return "", true, perr
		}
		return "", true, ErrUnauthenticated
	}
	return t.Principal, true, nil
}

// FUIPGrantView projects an access token's grant onto the FUIP v1 reference
// decision inputs (AIFT-Genesis #17 tools/validation/fuip-authorization.mjs):
// grant{active, issuer, audience, client_id, subject, grant_id, session_id,
// issued_at, expires_at, tenant, resource, role, scopes}. It is used by tests
// and operators to check conformance; it contains no secret material.
func (s *Store) FUIPGrantView(accessToken, issuer string) (map[string]any, error) {
	st, err := s.readState()
	if err != nil {
		return nil, err
	}
	var out map[string]any
	err = func() error {
		ensureOAuth(st)
		t, ok := st.OAuthTokens[HashToken(accessToken)]
		if !ok || t.Kind != "access" {
			return ErrNotFound
		}
		g, ok := st.OAuthGrants[t.GrantID]
		if !ok {
			return ErrNotFound
		}
		out = map[string]any{"active": t.Status == "active" && g.Status == "active" && s.now().Before(t.ExpiresAt),
			"issuer": issuer, "audience": g.Audience, "client_id": g.ClientID, "subject": g.Subject, "grant_id": g.ID,
			"session_id": g.ID, "issued_at": t.IssuedAt.Unix(), "expires_at": t.ExpiresAt.Unix(), "tenant": g.Tenant,
			"resource": g.FUIPResource, "role": g.Role, "scopes": append([]string{}, g.Scopes...), "resource_indicator": t.Resource}
		return nil
	}()
	return out, err
}
