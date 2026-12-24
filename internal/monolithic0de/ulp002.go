package monolithic0de

// ULP-002 — Persistent Federation Engineering Authority.
//
// ULP-002 extends the ULP-001 store in this package; it does not introduce a
// second issuer, lease table or fencing sequence. It adds:
//
//   - enrolled principals with independently verifiable credentials
//     (Ed25519 request signatures or a bearer credential of which only the
//     SHA-256 digest is stored);
//   - standing, revocable engineering delegations that name the scopes and
//     operations a principal may *request*. A delegation never authorizes a
//     mutation by itself: every mutation still needs an active ULP-001 lease
//     that passes the ULP-001 mutation boundary;
//   - a 600-second mandatory lease, renewable only by the authenticated
//     holder, only while it reports active execution, and only once at least
//     300 seconds have elapsed since issue/last renewal;
//   - hierarchical (overlapping) scope exclusion, operation binding,
//     bounded parent/child inheritance, immediate revocation that cascades
//     to children, evidence publication/readback, independent acceptance
//     and Ed25519-signed receipts from the store's issuer key.
//
// Every state change runs inside the existing ULP-001 mutate() critical
// section (process mutex + cross-process lock + atomic write) and is
// appended to the same hash-chained audit journal.

import (
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"
)

const (
	ULP002Protocol           = "ULP-002/1"
	ULP002LeaseTTL           = StandardLease // mandatory 600s
	ULP002RenewAfter         = 300 * time.Second
	ULP002DefaultMaxLifetime = ULP002LeaseTTL
	ULP002MaxLifetimeCeiling = ULP002LeaseTTL
	ULP002DefaultChildDepth  = 2
	ULP002MaxChildDepth      = 4
	ULP002ClockSkew          = 120 * time.Second
	ULP002NonceRetention     = 2 * ULP002ClockSkew
	ULP002MaxPending         = 64

	OpAccept    = "accept"     // record independent acceptance of evidence
	OpRevokeAny = "revoke-any" // revoke other principals' leases within scope

	issuerKeyFile = "issuer.ed25519"
)

var (
	ErrUnauthenticated      = errors.New("monolithic0de: unauthenticated")
	ErrNotDelegated         = errors.New("monolithic0de: no active delegation covers the scope and operations")
	ErrRevoked              = errors.New("monolithic0de: revoked")
	ErrRenewTooEarly        = errors.New("monolithic0de: renewal permitted only after 300s since issue or last renewal")
	ErrNotExecuting         = errors.New("monolithic0de: renewal permitted only during active execution")
	ErrSessionNotFound      = errors.New("monolithic0de: lease session not found")
	ErrRotationChildBlocked = errors.New("monolithic0de: lease rotation blocked by active child")
	ErrIssuerUnavailable    = errors.New("monolithic0de: issuer unavailable")
	ErrOperationDenied      = errors.New("monolithic0de: operation not bound to lease")
	ErrSelfAcceptance       = errors.New("monolithic0de: independent acceptance requires a different principal")
	ErrPrivateData          = errors.New("monolithic0de: content appears to contain a credential or private key")
	ErrReplay               = errors.New("monolithic0de: replayed or stale request")
	ErrNotFound             = errors.New("monolithic0de: not found")
)

var (
	principalRe = regexp.MustCompile(`^[a-z][a-z0-9-]*:[a-z0-9][a-z0-9._-]{0,62}$`)
	opRe        = regexp.MustCompile(`^[a-z][a-z0-9:._-]{0,62}$`)
	segRe       = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9:@._+-]{0,127}$`)
	digestRe    = regexp.MustCompile(`^sha256:[0-9a-f]{64}$`)
	secretRe    = regexp.MustCompile(`(?i)(gh[pousr]_[A-Za-z0-9]{20,}|github_pat_[A-Za-z0-9_]{20,}|-----BEGIN [A-Z ]*PRIVATE KEY|xox[abprs]-[A-Za-z0-9-]{10,}|sk-[A-Za-z0-9_-]{20,}|AKIA[0-9A-Z]{16}|bearer\s+[A-Za-z0-9._~+/=-]{16,}|(password|passwd|secret|token)\s*[=:]\s*\S{8,})`)
)

// Principal is an enrolled Federation engineering identity. Credential
// material is never returned by the public interface (see Public()).
type Principal struct {
	ID          string    `json:"id"`
	Kind        string    `json:"kind"`
	DisplayName string    `json:"displayName,omitempty"`
	PublicKey   string    `json:"publicKey,omitempty"`
	TokenHash   string    `json:"tokenHash,omitempty"`
	OAuthOnly   bool      `json:"oauthOnly,omitempty"` // acts only via owner-approved OAuth grants
	Status      string    `json:"status"`              // pending|active|revoked
	EnrolledBy  string    `json:"enrolledBy,omitempty"`
	CreatedAt   time.Time `json:"createdAt"`
	UpdatedAt   time.Time `json:"updatedAt"`
	Reason      string    `json:"reason,omitempty"`
}

// PublicPrincipal is the redacted projection served to other agents.
type PublicPrincipal struct {
	ID          string   `json:"id"`
	Kind        string   `json:"kind"`
	DisplayName string   `json:"displayName,omitempty"`
	Status      string   `json:"status"`
	AuthMethods []string `json:"authMethods"`
}

func (p *Principal) Public() PublicPrincipal {
	var m []string
	if p.PublicKey != "" {
		m = append(m, "ed25519-signature")
	}
	if p.TokenHash != "" {
		m = append(m, "bearer")
	}
	if p.OAuthOnly {
		m = append(m, "oauth")
	}
	return PublicPrincipal{ID: p.ID, Kind: p.Kind, DisplayName: p.DisplayName, Status: p.Status, AuthMethods: m}
}

// Delegation is a standing, revocable engineering mandate. It bounds what a
// principal may request; it never grants mutation authority on its own.
type Delegation struct {
	ID            string        `json:"id"`
	Principal     string        `json:"principal"`
	Scopes        []string      `json:"scopes"`
	Operations    []string      `json:"operations"`
	MaxLifetime   time.Duration `json:"maxLifetime"`
	MaxChildDepth int           `json:"maxChildDepth"`
	Status        string        `json:"status"` // active|revoked
	GrantedBy     string        `json:"grantedBy"`
	Authority     string        `json:"authority,omitempty"` // e.g. founder authorization reference
	CreatedAt     time.Time     `json:"createdAt"`
	UpdatedAt     time.Time     `json:"updatedAt"`
	Reason        string        `json:"reason,omitempty"`
}

// Evidence is a content-addressed record published under an active lease.
type Evidence struct {
	ID          string    `json:"id"`
	LeaseID     string    `json:"leaseId"`
	Principal   string    `json:"principal"`
	Scope       string    `json:"scope"`
	Revision    string    `json:"revision"`
	Fencing     int64     `json:"fencing"`
	Kind        string    `json:"kind"`
	Digest      string    `json:"digest"`
	URI         string    `json:"uri,omitempty"`
	Summary     string    `json:"summary,omitempty"`
	Visibility  string    `json:"visibility"` // public|restricted
	PublishedAt time.Time `json:"publishedAt"`
	AuditSeq    int64     `json:"auditSeq"`
	AuditHash   string    `json:"auditHash"`
}

// Acceptance is an independent verdict on evidence by a different principal.
type Acceptance struct {
	ID         string    `json:"id"`
	EvidenceID string    `json:"evidenceId"`
	Verifier   string    `json:"verifier"`
	Author     string    `json:"author"`
	Verdict    string    `json:"verdict"` // accept|reject
	Note       string    `json:"note,omitempty"`
	At         time.Time `json:"at"`
	AuditSeq   int64     `json:"auditSeq"`
	AuditHash  string    `json:"auditHash"`
}

// Receipt is an issuer-signed statement bound to the audit journal position.
type Receipt struct {
	Protocol         string     `json:"protocol"`
	Type             string     `json:"type"` // lease|renewal|release|revocation|authorization|evidence|acceptance|delegation
	Subject          string     `json:"subject"`
	Principal        string     `json:"principal,omitempty"`
	Scope            string     `json:"scope,omitempty"`
	Revision         string     `json:"revision,omitempty"`
	Fencing          int64      `json:"fencing,omitempty"`
	Operations       []string   `json:"operations,omitempty"`
	Operation        string     `json:"operation,omitempty"`
	DelegationID     string     `json:"delegationId,omitempty"`
	State            string     `json:"state,omitempty"`
	Digest           string     `json:"digest,omitempty"`
	IssuedAt         time.Time  `json:"issuedAt"`
	ExpiresAt        *time.Time `json:"expiresAt,omitempty"`
	AuditSeq         int64      `json:"auditSeq"`
	AuditHash        string     `json:"auditHash"`
	Issuer           string     `json:"issuer"`
	Signature        string     `json:"signature,omitempty"`
	ResourceID       string     `json:"resourceId,omitempty"`
	ResourceRevision int64      `json:"resourceRevision,omitempty"`
	Epoch            int64      `json:"epoch,omitempty"`
}

// ---------------------------------------------------------------------------
// Scope and operation helpers

// ScopesOverlap reports whether two hierarchical scopes ("/"-separated) are
// equal or one contains the other.
func ScopesOverlap(a, b string) bool { return scopeCovers(a, b) || scopeCovers(b, a) }

func scopeCovers(pattern, scope string) bool {
	return pattern == scope || strings.HasPrefix(scope, pattern+"/")
}

func validScope(scope string, minSegments int) error {
	segs := strings.Split(scope, "/")
	if len(segs) < minSegments {
		return fmt.Errorf("%w: scope %q needs at least %d segments", ErrInvalidRequest, scope, minSegments)
	}
	for _, s := range segs {
		if !segRe.MatchString(s) || s == "*" || s == ".." {
			return fmt.Errorf("%w: invalid scope segment %q", ErrInvalidRequest, s)
		}
	}
	return nil
}

func normOps(ops []string) ([]string, error) {
	if len(ops) == 0 {
		return nil, fmt.Errorf("%w: operations required", ErrInvalidRequest)
	}
	seen := map[string]bool{}
	var out []string
	for _, o := range ops {
		o = strings.TrimSpace(o)
		if !opRe.MatchString(o) {
			return nil, fmt.Errorf("%w: invalid operation %q (wildcards are not delegable)", ErrInvalidRequest, o)
		}
		if !seen[o] {
			seen[o] = true
			out = append(out, o)
		}
	}
	sort.Strings(out)
	return out, nil
}

func opsSubset(sub, super []string) bool {
	set := map[string]bool{}
	for _, o := range super {
		set[o] = true
	}
	for _, o := range sub {
		if !set[o] {
			return false
		}
	}
	return true
}

func containsOp(ops []string, op string) bool {
	for _, o := range ops {
		if o == op {
			return true
		}
	}
	return false
}

// ContainsPrivateData is the publication privacy guard.
func ContainsPrivateData(s string) bool { return secretRe.MatchString(s) }

func ensureV2(st *State) {
	if st.Principals == nil {
		st.Principals = map[string]*Principal{}
	}
	if st.Delegations == nil {
		st.Delegations = map[string]*Delegation{}
	}
	if st.Evidence == nil {
		st.Evidence = map[string]*Evidence{}
	}
	if st.Acceptances == nil {
		st.Acceptances = map[string]*Acceptance{}
	}
	if st.Nonces == nil {
		st.Nonces = map[string]time.Time{}
	}
	if st.Resources == nil {
		st.Resources = map[string]*Resource{}
	}
	if st.Transactions == nil {
		st.Transactions = map[string]*Transaction{}
	}
}

func activePrincipalLocked(st *State, id string) (*Principal, error) {
	ensureV2(st)
	p, ok := st.Principals[id]
	if !ok {
		return nil, ErrUnauthenticated
	}
	if p.Status == "revoked" {
		return nil, fmt.Errorf("%w: principal %s", ErrRevoked, id)
	}
	if p.Status != "active" {
		return nil, fmt.Errorf("%w: principal %s is %s", ErrUnauthenticated, id, p.Status)
	}
	return p, nil
}

func delegationCovers(d *Delegation, principal, scope string, ops []string) bool {
	if d.Status != "active" || d.Principal != principal || !opsSubset(ops, d.Operations) {
		return false
	}
	for _, p := range d.Scopes {
		if scopeCovers(p, scope) {
			return true
		}
	}
	return false
}

func findDelegationLocked(st *State, principal, scope string, ops []string) *Delegation {
	ids := make([]string, 0, len(st.Delegations))
	for id := range st.Delegations {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	for _, id := range ids {
		if d := st.Delegations[id]; delegationCovers(d, principal, scope, ops) {
			return d
		}
	}
	return nil
}

// ---------------------------------------------------------------------------
// Issuer key (fail closed when absent)

type issuer struct {
	priv ed25519.PrivateKey
	pub  ed25519.PublicKey
	id   string
}

func keyID(pub ed25519.PublicKey) string {
	sum := sha256.Sum256(pub)
	return "ed25519:" + hex.EncodeToString(sum[:8])
}

// InitIssuer creates the store-local issuer signing key if it does not exist.
// It is an explicit operator action: the service never creates its own key.
func (s *Store) InitIssuer() (string, string, error) {
	path := filepath.Join(s.dir, issuerKeyFile)
	if is, err := s.loadIssuer(); err == nil {
		return is.id, base64.StdEncoding.EncodeToString(is.pub), nil
	}
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return "", "", err
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return "", "", err
	}
	if _, err := f.Write([]byte(base64.StdEncoding.EncodeToString(priv.Seed()) + "\n")); err != nil {
		f.Close()
		return "", "", err
	}
	if err := f.Close(); err != nil {
		return "", "", err
	}
	return keyID(pub), base64.StdEncoding.EncodeToString(pub), nil
}

func (s *Store) loadIssuer() (*issuer, error) {
	path := filepath.Join(s.dir, issuerKeyFile)
	info, err := os.Stat(path)
	if err != nil {
		return nil, ErrIssuerUnavailable
	}
	if info.Mode().Perm()&0o077 != 0 {
		return nil, fmt.Errorf("%w: issuer key permissions too open", ErrIssuerUnavailable)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, ErrIssuerUnavailable
	}
	seed, err := base64.StdEncoding.DecodeString(strings.TrimSpace(string(data)))
	if err != nil || len(seed) != ed25519.SeedSize {
		return nil, fmt.Errorf("%w: issuer key corrupt", ErrIssuerUnavailable)
	}
	priv := ed25519.NewKeyFromSeed(seed)
	pub := priv.Public().(ed25519.PublicKey)
	return &issuer{priv: priv, pub: pub, id: keyID(pub)}, nil
}

// IssuerPublicKey returns the issuer key id and base64 public key.
func (s *Store) IssuerPublicKey() (string, string, error) {
	is, err := s.loadIssuer()
	if err != nil {
		return "", "", err
	}
	return is.id, base64.StdEncoding.EncodeToString(is.pub), nil
}

func receiptMessage(r Receipt) []byte {
	r.Signature = ""
	data, _ := json.Marshal(r)
	return append([]byte("AIFT-ULP-002-RECEIPT\n"), data...)
}

func (is *issuer) sign(r Receipt) Receipt {
	r.Protocol = ULP002Protocol
	r.Issuer = is.id
	r.Signature = ""
	r.Signature = base64.StdEncoding.EncodeToString(ed25519.Sign(is.priv, receiptMessage(r)))
	return r
}

// VerifyReceipt checks a receipt signature against a base64 issuer public key.
func VerifyReceipt(r Receipt, issuerPublicKey string) error {
	pub, err := base64.StdEncoding.DecodeString(issuerPublicKey)
	if err != nil || len(pub) != ed25519.PublicKeySize {
		return errors.New("invalid issuer public key")
	}
	if keyID(pub) != r.Issuer {
		return errors.New("receipt issuer does not match key")
	}
	sig, err := base64.StdEncoding.DecodeString(r.Signature)
	if err != nil || !ed25519.Verify(pub, receiptMessage(r), sig) {
		return errors.New("receipt signature invalid")
	}
	return nil
}

func leaseReceipt(typ string, l *Lease, st *State) Receipt {
	exp := l.ExpiresAt
	return Receipt{Type: typ, Subject: l.ID, Principal: l.Holder, Scope: l.Scope, Revision: l.Revision, Fencing: l.Fencing,
		Operations: append([]string(nil), l.Operations...), DelegationID: l.DelegationID, State: l.State,
		IssuedAt: l.UpdatedAt, ExpiresAt: &exp, AuditSeq: st.Seq, AuditHash: st.Chain}
}

// ---------------------------------------------------------------------------
// Enrollment and delegation (operator/owner actions are local CLI only)

// RequestEnrollment records a pending enrollment with no authority. An owner
// must approve it locally (ApprovePrincipal) before it can authenticate.
func (s *Store) RequestEnrollment(id, kind, displayName, publicKey string) (*Principal, error) {
	if !principalRe.MatchString(id) || kind == "" || publicKey == "" {
		return nil, ErrInvalidRequest
	}
	if pk, err := base64.StdEncoding.DecodeString(publicKey); err != nil || len(pk) != ed25519.PublicKeySize {
		return nil, fmt.Errorf("%w: publicKey must be base64 Ed25519", ErrInvalidRequest)
	}
	if ContainsPrivateData(displayName) || len(displayName) > 120 {
		return nil, ErrInvalidRequest
	}
	var out Principal
	err := s.mutate(func(st *State) error {
		ensureV2(st)
		now := s.now()
		if _, ok := st.Principals[id]; ok {
			return fmt.Errorf("%w: principal %s already exists", ErrConflict, id)
		}
		pending := 0
		for _, p := range st.Principals {
			if p.Status == "pending" {
				pending++
			}
		}
		if pending >= ULP002MaxPending {
			return ErrStoreBusy
		}
		p := &Principal{ID: id, Kind: kind, DisplayName: displayName, PublicKey: publicKey, Status: "pending", CreatedAt: now, UpdatedAt: now}
		st.Principals[id] = p
		s.auditLocked(st, now, "enroll-request", nil, "pending", "principal="+id)
		out = *p
		return nil
	})
	if err != nil {
		return nil, err
	}
	return &out, nil
}

// EnrollPrincipal enrolls (or approves) a principal as active with an
// Ed25519 public key and/or the SHA-256 digest of a bearer credential.
func (s *Store) EnrollPrincipal(id, kind, displayName, publicKey, tokenHash, by string) (*Principal, error) {
	return s.enrollPrincipal(id, kind, displayName, publicKey, tokenHash, by, false)
}

// EnrollOAuthPrincipal enrolls a principal that holds no direct credential:
// it can act only through OAuth grants the owner approves for it (for
// example agent:chatgpt). No key or bearer secret is created for it.
func (s *Store) EnrollOAuthPrincipal(id, kind, displayName, by string) (*Principal, error) {
	return s.enrollPrincipal(id, kind, displayName, "", "", by, true)
}

func (s *Store) enrollPrincipal(id, kind, displayName, publicKey, tokenHash, by string, oauthOnly bool) (*Principal, error) {
	if !principalRe.MatchString(id) || kind == "" || by == "" {
		return nil, ErrInvalidRequest
	}
	if publicKey != "" {
		if pk, err := base64.StdEncoding.DecodeString(publicKey); err != nil || len(pk) != ed25519.PublicKeySize {
			return nil, fmt.Errorf("%w: publicKey must be base64 Ed25519", ErrInvalidRequest)
		}
	}
	if tokenHash != "" && !regexp.MustCompile("^[0-9a-f]{64}$").MatchString(tokenHash) {
		return nil, fmt.Errorf("%w: tokenHash must be sha256 hex", ErrInvalidRequest)
	}
	var out Principal
	err := s.mutate(func(st *State) error {
		ensureV2(st)
		now := s.now()
		p, ok := st.Principals[id]
		if ok && p.Status == "revoked" {
			return fmt.Errorf("%w: principal %s was revoked; enroll a new identity", ErrRevoked, id)
		}
		if !ok {
			p = &Principal{ID: id, CreatedAt: now}
			st.Principals[id] = p
		}
		if publicKey != "" {
			p.PublicKey = publicKey
		}
		if tokenHash != "" {
			for _, other := range st.Principals {
				if other.ID != id && other.TokenHash == tokenHash {
					return fmt.Errorf("%w: credential already enrolled", ErrConflict)
				}
			}
			p.TokenHash = tokenHash
		}
		p.OAuthOnly = oauthOnly && p.PublicKey == "" && p.TokenHash == ""
		if p.PublicKey == "" && p.TokenHash == "" && !p.OAuthOnly {
			return fmt.Errorf("%w: a public key or bearer credential digest is required", ErrInvalidRequest)
		}
		p.Kind, p.Status, p.EnrolledBy, p.UpdatedAt = kind, "active", by, now
		if displayName != "" {
			p.DisplayName = displayName
		}
		s.auditLocked(st, now, "enroll", nil, "active", "principal="+id+" by="+by)
		out = *p
		return nil
	})
	if err != nil {
		return nil, err
	}
	return &out, nil
}

// GrantDelegation records a standing, revocable delegation.
func (s *Store) GrantDelegation(principal string, scopes, ops []string, maxLifetime time.Duration, maxChildDepth int, by, authority string) (*Delegation, Receipt, error) {
	if by == "" || len(scopes) == 0 {
		return nil, Receipt{}, ErrInvalidRequest
	}
	for _, sc := range scopes {
		if err := validScope(sc, 2); err != nil {
			return nil, Receipt{}, err
		}
	}
	nops, err := normOps(ops)
	if err != nil {
		return nil, Receipt{}, err
	}
	if maxLifetime == 0 {
		maxLifetime = ULP002DefaultMaxLifetime
	}
	if maxLifetime < ULP002LeaseTTL || maxLifetime > ULP002MaxLifetimeCeiling {
		return nil, Receipt{}, fmt.Errorf("%w: maxLifetime must be exactly 600s", ErrInvalidRequest)
	}
	if maxChildDepth == 0 {
		maxChildDepth = ULP002DefaultChildDepth
	}
	if maxChildDepth < 0 || maxChildDepth > ULP002MaxChildDepth {
		return nil, Receipt{}, ErrInvalidRequest
	}
	is, err := s.loadIssuer()
	if err != nil {
		return nil, Receipt{}, err
	}
	var out Delegation
	var rc Receipt
	err = s.mutate(func(st *State) error {
		ensureV2(st)
		now := s.now()
		if _, err := activePrincipalLocked(st, principal); err != nil {
			return err
		}
		d := &Delegation{ID: "dlg-" + newID()[:16], Principal: principal, Scopes: append([]string(nil), scopes...), Operations: nops,
			MaxLifetime: maxLifetime, MaxChildDepth: maxChildDepth, Status: "active", GrantedBy: by, Authority: authority, CreatedAt: now, UpdatedAt: now}
		st.Delegations[d.ID] = d
		s.auditLocked(st, now, "delegate", nil, "granted", fmt.Sprintf("delegation=%s principal=%s scopes=%s ops=%s authority=%s", d.ID, principal, strings.Join(scopes, ","), strings.Join(nops, ","), authority))
		out = *d
		rc = is.sign(Receipt{Type: "delegation", Subject: d.ID, Principal: principal, Operations: nops, DelegationID: d.ID, State: "active", IssuedAt: now, AuditSeq: st.Seq, AuditHash: st.Chain})
		return nil
	})
	if err != nil {
		return nil, Receipt{}, err
	}
	return &out, rc, nil
}

// revokeLeaseLocked revokes a lease and, recursively, its active children.
func (s *Store) revokeLeaseLocked(st *State, l *Lease, now time.Time, by, reason string) int {
	n := 0
	if l.State == "active" {
		l.State = "revoked"
		l.Reason = "revoked: " + reason
		l.Executing = false
		l.UpdatedAt = now
		s.auditLocked(st, now, "revoke", l, "revoked", "by="+by+" reason="+reason)
		n++
	}
	for _, c := range st.Leases {
		if c.ParentLeaseID == l.ID && c.State == "active" {
			n += s.revokeLeaseLocked(st, c, now, by, "parent revoked")
		}
	}
	return n
}

// RevokeDelegation revokes a delegation and immediately every outstanding
// lease (and child lease) issued under it.
func (s *Store) RevokeDelegation(id, by, reason string) (int, error) {
	n := 0
	err := s.mutate(func(st *State) error {
		ensureV2(st)
		now := s.now()
		s.expireLocked(st, now)
		d, ok := st.Delegations[id]
		if !ok {
			return ErrNotFound
		}
		if d.Status != "revoked" {
			d.Status, d.Reason, d.UpdatedAt = "revoked", reason, now
			s.auditLocked(st, now, "delegation-revoke", nil, "revoked", "delegation="+id+" by="+by)
		}
		for _, l := range st.Leases {
			if l.DelegationID == id && l.State == "active" {
				n += s.revokeLeaseLocked(st, l, now, by, "delegation revoked")
			}
		}
		if !hasActiveDelegationLocked(st, d.Principal) {
			// The principal no longer holds any authority: its OAuth grants
			// and every outstanding token are revoked immediately.
			s.revokePrincipalGrantsLocked(st, d.Principal, by, "last delegation revoked")
		}
		return nil
	})
	return n, err
}

// RevokePrincipal revokes an identity, all of its delegations and leases.
func (s *Store) RevokePrincipal(id, by, reason string) (int, error) {
	n := 0
	err := s.mutate(func(st *State) error {
		ensureV2(st)
		now := s.now()
		s.expireLocked(st, now)
		p, ok := st.Principals[id]
		if !ok {
			return ErrNotFound
		}
		p.Status, p.Reason, p.UpdatedAt = "revoked", reason, now
		s.auditLocked(st, now, "principal-revoke", nil, "revoked", "principal="+id+" by="+by)
		for _, d := range st.Delegations {
			if d.Principal == id && d.Status == "active" {
				d.Status, d.Reason, d.UpdatedAt = "revoked", "principal revoked", now
			}
		}
		for _, l := range st.Leases {
			if l.Holder == id && l.DelegationID != "" && l.State == "active" {
				n += s.revokeLeaseLocked(st, l, now, by, "principal revoked")
			}
		}
		s.revokePrincipalGrantsLocked(st, id, by, "principal revoked")
		return nil
	})
	return n, err
}

// ---------------------------------------------------------------------------
// Authentication

// Credentials carries one request's authentication material.
type Credentials struct {
	Bearer     string
	Principal  string
	Timestamp  string // RFC3339 or unix seconds
	Nonce      string
	Signature  string // base64 Ed25519 over SigningMessage
	Method     string
	Path       string
	BodyDigest string // hex sha256 of the raw body
	// Resources are this node's resource identifiers (RFC 8707). OAuth access
	// tokens are accepted only when their audience is one of them.
	Resources []string
}

// SigningMessage is the canonical byte string an Ed25519 client signs.
func SigningMessage(method, path, timestamp, nonce, bodyDigestHex string) []byte {
	return []byte(strings.Join([]string{ULP002Protocol, strings.ToUpper(method), path, timestamp, nonce, bodyDigestHex}, "\n"))
}

// HashToken returns the stored digest form of a bearer credential.
func HashToken(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

// Authenticate verifies a bearer credential or a signed request and returns
// the active principal id. Signed-request nonces are recorded durably so a
// replay is rejected even across restart.
func (s *Store) Authenticate(c Credentials) (string, error) {
	if c.Bearer != "" {
		h := HashToken(c.Bearer)
		st, err := s.readState()
		if err != nil {
			return "", err
		}
		ensureV2(st)
		if id, found, err := authenticateOAuthLocked(st, s.now(), c.Bearer, c.Resources); found {
			if err != nil {
				return "", err
			}
			if c.Principal != "" && c.Principal != id {
				return "", ErrUnauthenticated
			}
			return id, nil
		}
		var match *Principal
		for _, p := range st.Principals {
			if p.TokenHash != "" && subtle.ConstantTimeCompare([]byte(p.TokenHash), []byte(h)) == 1 {
				match = p
			}
		}
		if match == nil {
			return "", ErrUnauthenticated
		}
		if c.Principal != "" && c.Principal != match.ID {
			return "", ErrUnauthenticated
		}
		if _, err := activePrincipalLocked(st, match.ID); err != nil {
			return "", err
		}
		return match.ID, nil
	}
	if c.Principal == "" || c.Signature == "" || c.Nonce == "" || c.Timestamp == "" {
		return "", ErrUnauthenticated
	}
	if len(c.Nonce) < 16 || len(c.Nonce) > 128 {
		return "", ErrUnauthenticated
	}
	ts, err := time.Parse(time.RFC3339, c.Timestamp)
	if err != nil {
		return "", ErrUnauthenticated
	}
	sig, err := base64.StdEncoding.DecodeString(c.Signature)
	if err != nil {
		return "", ErrUnauthenticated
	}
	id := ""
	err = s.mutate(func(st *State) error {
		ensureV2(st)
		now := s.now()
		p, err := activePrincipalLocked(st, c.Principal)
		if err != nil {
			return err
		}
		if p.PublicKey == "" {
			return ErrUnauthenticated
		}
		pub, err := base64.StdEncoding.DecodeString(p.PublicKey)
		if err != nil || len(pub) != ed25519.PublicKeySize {
			return ErrUnauthenticated
		}
		if !ed25519.Verify(pub, SigningMessage(c.Method, c.Path, c.Timestamp, c.Nonce, c.BodyDigest), sig) {
			return ErrUnauthenticated
		}
		if ts.Before(now.Add(-ULP002ClockSkew)) || ts.After(now.Add(ULP002ClockSkew)) {
			return fmt.Errorf("%w: timestamp outside allowed skew", ErrReplay)
		}
		for k, exp := range st.Nonces {
			if now.After(exp) {
				delete(st.Nonces, k)
			}
		}
		key := p.ID + "|" + c.Nonce
		if _, seen := st.Nonces[key]; seen {
			return fmt.Errorf("%w: nonce reused", ErrReplay)
		}
		st.Nonces[key] = now.Add(ULP002NonceRetention)
		id = p.ID
		return nil
	})
	if err != nil {
		return "", err
	}
	return id, nil
}

// ---------------------------------------------------------------------------
// Leases

// AcquireV2Request is an authenticated principal's lease request.
type AcquireV2Request struct {
	RequestID     string   `json:"requestId,omitempty"`
	Scope         string   `json:"scope"`
	Revision      string   `json:"revision"`
	Operations    []string `json:"operations"`
	ParentLeaseID string   `json:"parentLeaseId,omitempty"`
	Executing     bool     `json:"executing,omitempty"`
}

type acquireV2Hook struct {
	principal string
	ops       []string
	executing bool
	parentID  string
	scope     string
	d         *Delegation
	is        *issuer
	receipt   *Receipt
}

func (h *acquireV2Hook) pre(st *State, now time.Time, parent *Lease) error {
	if _, err := activePrincipalLocked(st, h.principal); err != nil {
		return err
	}
	d := findDelegationLocked(st, h.principal, h.scope, h.ops)
	if d == nil {
		return ErrNotDelegated
	}
	h.d = d
	if parent != nil {
		if parent.DelegationID == "" {
			return fmt.Errorf("%w: parent is not a ULP-002 lease", ErrInvalidRequest)
		}
		if !opsSubset(h.ops, parent.Operations) {
			return fmt.Errorf("%w: child operations exceed parent", ErrOperationDenied)
		}
		if parent.Depth+1 > d.MaxChildDepth {
			return fmt.Errorf("%w: child depth exceeds delegation bound %d", ErrInvalidRequest, d.MaxChildDepth)
		}
	}
	ancestors := map[string]bool{}
	for p := parent; p != nil; p = st.Leases[p.ParentLeaseID] {
		ancestors[p.ID] = true
		if p.ParentLeaseID == "" {
			break
		}
	}
	for _, l := range st.Leases {
		if l.State == "active" && now.Before(l.ExpiresAt) && !ancestors[l.ID] && ScopesOverlap(l.Scope, h.scope) {
			return fmt.Errorf("%w: overlapping lease %s on %s fencing %d", ErrScopeBusy, l.ID, l.Scope, l.Fencing)
		}
	}
	return nil
}

func (h *acquireV2Hook) decorate(l *Lease, parent *Lease) {
	l.DelegationID = h.d.ID
	l.Operations = append([]string(nil), h.ops...)
	l.Executing = h.executing
	l.MaxLifetime = h.d.MaxLifetime
	l.MaxRenewals = int(h.d.MaxLifetime / ULP002RenewAfter)
	if parent != nil {
		l.Depth = parent.Depth + 1
		if rem := parent.IssuedAt.Add(parent.MaxLifetime).Sub(l.IssuedAt); rem < l.MaxLifetime {
			l.MaxLifetime = rem
		}
	}
}

func (h *acquireV2Hook) detail(l *Lease) string {
	return fmt.Sprintf("ulp002 delegation=%s ops=%s depth=%d", l.DelegationID, strings.Join(l.Operations, ","), l.Depth)
}

func (h *acquireV2Hook) post(st *State, l *Lease) {
	r := h.is.sign(leaseReceipt("lease", l, st))
	h.receipt = &r
}

func (h *acquireV2Hook) sameOps(l *Lease) bool {
	if len(l.Operations) != len(h.ops) {
		return false
	}
	for i := range h.ops {
		if l.Operations[i] != h.ops[i] {
			return false
		}
	}
	return l.Holder == h.principal
}

// AcquireAuthenticated grants an exclusive ULP-002 lease (TTL exactly 600s, or
// the parent's remaining time for children) through the ULP-001 Acquire path.
func (s *Store) AcquireAuthenticated(principal string, req AcquireV2Request) (*Lease, Receipt, string, error) {
	if err := validScope(req.Scope, 2); err != nil {
		return nil, Receipt{}, "", err
	}
	if strings.TrimSpace(req.Revision) == "" {
		return nil, Receipt{}, "", fmt.Errorf("%w: exact revision required", ErrInvalidRequest)
	}
	ops, err := normOps(req.Operations)
	if err != nil {
		return nil, Receipt{}, "", err
	}
	is, err := s.loadIssuer()
	if err != nil {
		return nil, Receipt{}, "", err
	}
	h := &acquireV2Hook{principal: principal, ops: ops, executing: req.Executing, parentID: req.ParentLeaseID, scope: req.Scope, is: is}
	l, result, err := s.Acquire(AcquireRequest{RequestID: req.RequestID, Holder: principal, Scope: req.Scope, Revision: req.Revision,
		ParentLeaseID: req.ParentLeaseID, TTL: ULP002LeaseTTL, MaxRenewals: int(ULP002MaxLifetimeCeiling / ULP002RenewAfter), MaxLifetime: ULP002MaxLifetimeCeiling, v2: h})
	if err != nil {
		return nil, Receipt{}, "", err
	}
	if h.receipt == nil {
		return nil, Receipt{}, "", ErrIssuerUnavailable
	}
	return l, *h.receipt, result, nil
}

// RenewAuthenticated renews a ULP-002 lease: holder only, only during active
// execution, only after 300s since issue/last renewal, and only while the
// principal and delegation remain active and still cover the lease.
func (s *Store) RenewAuthenticated(principal, leaseID string, fencing int64, executing bool, requestID string) (*Lease, Receipt, error) {
	is, err := s.loadIssuer()
	if err != nil {
		return nil, Receipt{}, err
	}
	var rc Receipt
	l, err := s.Renew(RenewRequest{RequestID: requestID, LeaseID: leaseID, Holder: principal, Fencing: fencing, TTL: ULP002LeaseTTL,
		v2: func(st *State, l *Lease, now time.Time) error {
			if err := v2LeaseStillAuthorized(st, l, principal); err != nil {
				return err
			}
			if !executing {
				l.Executing = false
				return ErrNotExecuting
			}
			threshold := ULP002RenewAfter
			if l.ParentLeaseID != "" {
				// Children are bounded by their parent's remaining time; they
				// renew at half of their current term, never earlier.
				if half := l.ExpiresAt.Sub(l.RenewedAt) / 2; half < threshold {
					threshold = half
				}
			}
			if now.Sub(l.RenewedAt) < threshold {
				return ErrRenewTooEarly
			}
			l.Executing = true
			return nil
		}})
	if err != nil {
		return nil, Receipt{}, err
	}
	st, err := s.readState()
	if err != nil {
		return nil, Receipt{}, err
	}
	rc = is.sign(leaseReceipt("renewal", l, st))
	return l, rc, nil
}

func v2LeaseStillAuthorized(st *State, l *Lease, principal string) error {
	if l.DelegationID == "" {
		return fmt.Errorf("%w: not a ULP-002 lease", ErrInvalidRequest)
	}
	if l.Holder != principal {
		return ErrHolderMismatch
	}
	if _, err := activePrincipalLocked(st, principal); err != nil {
		return err
	}
	d, ok := st.Delegations[l.DelegationID]
	if !ok || !delegationCovers(d, principal, l.Scope, l.Operations) {
		return fmt.Errorf("%w: delegation %s", ErrRevoked, l.DelegationID)
	}
	return nil
}

// ReleaseAuthenticated releases a ULP-002 lease held by principal.
func (s *Store) ReleaseAuthenticated(principal, leaseID string, fencing int64, requestID string) (*Lease, Receipt, error) {
	is, err := s.loadIssuer()
	if err != nil {
		return nil, Receipt{}, err
	}
	l, err := s.Release(ReleaseRequest{RequestID: requestID, LeaseID: leaseID, Holder: principal, Fencing: fencing,
		v2: func(st *State, l *Lease, now time.Time) error {
			if l.DelegationID == "" || l.Holder != principal {
				return ErrHolderMismatch
			}
			for _, c := range st.Leases {
				if c.ParentLeaseID == l.ID && c.State == "active" && now.Before(c.ExpiresAt) {
					s.revokeLeaseLocked(st, c, now, principal, "parent released")
				}
			}
			l.Executing = false
			return nil
		}})
	if err != nil {
		return nil, Receipt{}, err
	}
	st, err := s.readState()
	if err != nil {
		return nil, Receipt{}, err
	}
	return l, is.sign(leaseReceipt("release", l, st)), nil
}

// RevokeLeaseAuthenticated lets the holder (or a principal delegated
// "revoke-any" over the scope) revoke a lease immediately.
func (s *Store) RevokeLeaseAuthenticated(principal, leaseID, reason string) (*Lease, Receipt, error) {
	is, err := s.loadIssuer()
	if err != nil {
		return nil, Receipt{}, err
	}
	var out Lease
	var rc Receipt
	err = s.mutate(func(st *State) error {
		ensureV2(st)
		now := s.now()
		s.expireLocked(st, now)
		if _, err := activePrincipalLocked(st, principal); err != nil {
			return err
		}
		l, ok := st.Leases[leaseID]
		if !ok {
			return ErrLeaseNotFound
		}
		if l.Holder != principal && findDelegationLocked(st, principal, l.Scope, []string{OpRevokeAny}) == nil {
			return ErrNotDelegated
		}
		if l.State != "active" {
			return fmt.Errorf("%w: %s", ErrLeaseNotActive, l.State)
		}
		s.revokeLeaseLocked(st, l, now, principal, reason)
		out = *l
		rc = is.sign(leaseReceipt("revocation", l, st))
		return nil
	})
	if err != nil {
		return nil, Receipt{}, err
	}
	return &out, rc, nil
}

// RevokeLease is the local operator (owner) revocation.
func (s *Store) RevokeLease(leaseID, by, reason string) (int, error) {
	n := 0
	err := s.mutate(func(st *State) error {
		now := s.now()
		s.expireLocked(st, now)
		l, ok := st.Leases[leaseID]
		if !ok {
			return ErrLeaseNotFound
		}
		n = s.revokeLeaseLocked(st, l, now, by, reason)
		return nil
	})
	return n, err
}

// TransactionRequest asks the mutation boundary to authorize one operation.
type TransactionRequest struct {
	LeaseID   string `json:"leaseId"`
	Fencing   int64  `json:"fencing"`
	Scope     string `json:"scope"`
	Revision  string `json:"revision"`
	Operation string `json:"operation"`
}

// AuthorizeTransaction runs the ULP-001 mutation boundary plus the ULP-002
// principal/delegation/operation checks atomically, and signs the decision.
func (s *Store) AuthorizeTransaction(principal string, req TransactionRequest) (MutationDecision, *Receipt, error) {
	is, err := s.loadIssuer()
	if err != nil {
		return MutationDecision{}, nil, err
	}
	if req.Operation == "" {
		return MutationDecision{}, nil, ErrInvalidRequest
	}
	d, err := s.CheckMutation(MutationRequest{LeaseID: req.LeaseID, Holder: principal, Fencing: req.Fencing, Scope: req.Scope, Revision: req.Revision,
		v2: func(st *State, l *Lease, now time.Time) string {
			if err := v2LeaseStillAuthorized(st, l, principal); err != nil {
				if errors.Is(err, ErrRevoked) {
					return "revoked"
				}
				return "unauthorized"
			}
			if !containsOp(l.Operations, req.Operation) {
				return "operation_not_bound"
			}
			return ""
		}})
	if err != nil {
		return d, nil, err
	}
	if !d.Allowed {
		return d, nil, nil
	}
	st, err := s.readState()
	if err != nil {
		return d, nil, err
	}
	r := leaseReceipt("authorization", d.Lease, st)
	r.Operation = req.Operation
	r.IssuedAt = s.now()
	signed := is.sign(r)
	return d, &signed, nil
}

// CheckMutationAuthenticated is the boundary for native consumers (modulectl,
// Forge/Git gateways) that already authenticated principal.
func (s *Store) CheckMutationAuthenticated(principal string, req TransactionRequest) (MutationDecision, error) {
	d, _, err := s.AuthorizeTransaction(principal, req)
	return d, err
}

// Conflicts lists active leases overlapping scope (read-only).
func (s *Store) Conflicts(scope string) ([]Lease, error) {
	st, err := s.readState()
	if err != nil {
		return nil, err
	}
	now := s.now()
	out := []Lease{}
	for _, l := range st.Leases {
		if l.State == "active" && now.Before(l.ExpiresAt) && ScopesOverlap(l.Scope, scope) {
			out = append(out, *l)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Scope < out[j].Scope })
	return out, nil
}

// ---------------------------------------------------------------------------
// Evidence, independent acceptance and Living Index projection

// EvidenceRequest publishes content-addressed evidence under a lease.
type EvidenceRequest struct {
	LeaseID    string `json:"leaseId"`
	Fencing    int64  `json:"fencing"`
	Kind       string `json:"kind"`
	Digest     string `json:"digest"`
	URI        string `json:"uri,omitempty"`
	Summary    string `json:"summary,omitempty"`
	Visibility string `json:"visibility,omitempty"`
}

func (s *Store) PublishEvidence(principal string, req EvidenceRequest) (*Evidence, Receipt, error) {
	if !opRe.MatchString(req.Kind) || !digestRe.MatchString(req.Digest) || len(req.Summary) > 4000 || len(req.URI) > 500 {
		return nil, Receipt{}, ErrInvalidRequest
	}
	if ContainsPrivateData(req.Summary) || ContainsPrivateData(req.URI) {
		return nil, Receipt{}, ErrPrivateData
	}
	vis := req.Visibility
	if vis == "" {
		vis = "restricted"
	}
	if vis != "public" && vis != "restricted" {
		return nil, Receipt{}, ErrInvalidRequest
	}
	is, err := s.loadIssuer()
	if err != nil {
		return nil, Receipt{}, err
	}
	var out Evidence
	var rc Receipt
	err = s.mutate(func(st *State) error {
		ensureV2(st)
		now := s.now()
		s.expireLocked(st, now)
		l, ok := st.Leases[req.LeaseID]
		if !ok {
			return ErrLeaseNotFound
		}
		if l.State != "active" || !now.Before(l.ExpiresAt) {
			return fmt.Errorf("%w: %s", ErrLeaseNotActive, l.State)
		}
		if l.Fencing != req.Fencing || st.ScopeFencing[l.Scope] != l.Fencing {
			return ErrStaleFencing
		}
		if err := v2LeaseStillAuthorized(st, l, principal); err != nil {
			return err
		}
		e := &Evidence{ID: "evd-" + newID()[:16], LeaseID: l.ID, Principal: principal, Scope: l.Scope, Revision: l.Revision, Fencing: l.Fencing,
			Kind: req.Kind, Digest: req.Digest, URI: req.URI, Summary: req.Summary, Visibility: vis, PublishedAt: now}
		s.auditLocked(st, now, "evidence", l, "published", "evidence="+e.ID+" digest="+e.Digest)
		e.AuditSeq, e.AuditHash = st.Seq, st.Chain
		st.Evidence[e.ID] = e
		out = *e
		rc = is.sign(Receipt{Type: "evidence", Subject: e.ID, Principal: principal, Scope: e.Scope, Revision: e.Revision, Fencing: e.Fencing,
			DelegationID: l.DelegationID, Digest: e.Digest, IssuedAt: now, AuditSeq: st.Seq, AuditHash: st.Chain})
		return nil
	})
	if err != nil {
		return nil, Receipt{}, err
	}
	return &out, rc, nil
}

// ReadEvidence returns evidence; restricted evidence requires an
// authenticated viewer (viewer == "" means anonymous).
func (s *Store) ReadEvidence(id, viewer string) (*Evidence, error) {
	st, err := s.readState()
	if err != nil {
		return nil, err
	}
	ensureV2(st)
	e, ok := st.Evidence[id]
	if !ok || (e.Visibility != "public" && viewer == "") {
		return nil, ErrNotFound
	}
	cp := *e
	return &cp, nil
}

// AcceptEvidence records an independent verdict. The verifier must be a
// different principal from the author, must hold an active delegation with
// the "accept" operation over the evidence scope, and cannot be the holder of
// any lease that produced the evidence.
func (s *Store) AcceptEvidence(verifier, evidenceID, verdict, note string) (*Acceptance, Receipt, error) {
	if verdict != "accept" && verdict != "reject" {
		return nil, Receipt{}, ErrInvalidRequest
	}
	if ContainsPrivateData(note) || len(note) > 2000 {
		return nil, Receipt{}, ErrPrivateData
	}
	is, err := s.loadIssuer()
	if err != nil {
		return nil, Receipt{}, err
	}
	var out Acceptance
	var rc Receipt
	err = s.mutate(func(st *State) error {
		ensureV2(st)
		now := s.now()
		if _, err := activePrincipalLocked(st, verifier); err != nil {
			return err
		}
		e, ok := st.Evidence[evidenceID]
		if !ok {
			return ErrNotFound
		}
		if e.Principal == verifier {
			return ErrSelfAcceptance
		}
		if l, ok := st.Leases[e.LeaseID]; ok && l.Holder == verifier {
			return ErrSelfAcceptance
		}
		if findDelegationLocked(st, verifier, e.Scope, []string{OpAccept}) == nil {
			return ErrNotDelegated
		}
		a := &Acceptance{ID: "acc-" + newID()[:16], EvidenceID: e.ID, Verifier: verifier, Author: e.Principal, Verdict: verdict, Note: note, At: now}
		s.auditLocked(st, now, "acceptance", nil, verdict, "evidence="+e.ID+" verifier="+verifier+" author="+e.Principal)
		a.AuditSeq, a.AuditHash = st.Seq, st.Chain
		st.Acceptances[a.ID] = a
		out = *a
		rc = is.sign(Receipt{Type: "acceptance", Subject: a.ID, Principal: verifier, Scope: e.Scope, Revision: e.Revision, Digest: e.Digest,
			State: verdict, IssuedAt: now, AuditSeq: st.Seq, AuditHash: st.Chain})
		return nil
	})
	if err != nil {
		return nil, Receipt{}, err
	}
	return &out, rc, nil
}

// Delegations lists delegations, optionally for one principal.
func (s *Store) Delegations(principal string) ([]Delegation, error) {
	st, err := s.readState()
	if err != nil {
		return nil, err
	}
	ensureV2(st)
	out := []Delegation{}
	for _, d := range st.Delegations {
		if principal == "" || d.Principal == principal {
			out = append(out, *d)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out, nil
}

// Principals lists the redacted principal projection.
func (s *Store) Principals() ([]PublicPrincipal, error) {
	st, err := s.readState()
	if err != nil {
		return nil, err
	}
	ensureV2(st)
	out := []PublicPrincipal{}
	for _, p := range st.Principals {
		out = append(out, p.Public())
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out, nil
}

// IndexRecord is one Universal Living Index entry projected from the
// journal. It never contains credential material.
type IndexRecord struct {
	Kind       string    `json:"kind"` // delegation|lease|evidence|acceptance
	ID         string    `json:"id"`
	Principal  string    `json:"principal,omitempty"`
	Scope      string    `json:"scope,omitempty"`
	Revision   string    `json:"revision,omitempty"`
	Fencing    int64     `json:"fencing,omitempty"`
	State      string    `json:"state,omitempty"`
	Digest     string    `json:"digest,omitempty"`
	Visibility string    `json:"visibility"`
	At         time.Time `json:"at"`
}

// LivingIndex projects delegations, leases, evidence and acceptances for the
// Universal Living Index. Anonymous viewers see public evidence only; lease
// and delegation records are public metadata (no credentials).
func (s *Store) LivingIndex(viewer string) ([]IndexRecord, error) {
	st, err := s.readState()
	if err != nil {
		return nil, err
	}
	ensureV2(st)
	now := s.now()
	out := []IndexRecord{}
	for _, d := range st.Delegations {
		out = append(out, IndexRecord{Kind: "delegation", ID: d.ID, Principal: d.Principal, Scope: strings.Join(d.Scopes, ","), State: d.Status, Visibility: "public", At: d.UpdatedAt})
	}
	for _, l := range st.Leases {
		if l.DelegationID == "" {
			continue
		}
		state := l.State
		if state == "active" && !now.Before(l.ExpiresAt) {
			state = "expired"
		}
		out = append(out, IndexRecord{Kind: "lease", ID: l.ID, Principal: l.Holder, Scope: l.Scope, Revision: l.Revision, Fencing: l.Fencing, State: state, Visibility: "public", At: l.UpdatedAt})
	}
	for _, e := range st.Evidence {
		if e.Visibility != "public" && viewer == "" {
			continue
		}
		out = append(out, IndexRecord{Kind: "evidence", ID: e.ID, Principal: e.Principal, Scope: e.Scope, Revision: e.Revision, Fencing: e.Fencing, Digest: e.Digest, Visibility: e.Visibility, At: e.PublishedAt})
	}
	for _, a := range st.Acceptances {
		vis := "public"
		if e, ok := st.Evidence[a.EvidenceID]; ok {
			vis = e.Visibility
		}
		if vis != "public" && viewer == "" {
			continue
		}
		out = append(out, IndexRecord{Kind: "acceptance", ID: a.ID, Principal: a.Verifier, State: a.Verdict, Visibility: vis, At: a.At})
	}
	sort.Slice(out, func(i, j int) bool {
		if !out[i].At.Equal(out[j].At) {
			return out[i].At.Before(out[j].At)
		}
		return out[i].ID < out[j].ID
	})
	return out, nil
}

// StandingAuthority represents an authenticated principal's
// existing delegation, independently of execution leases.
//
// This is an authorization decision, not a bearer credential,
// exclusive reservation, or permission to mutate resources.
type StandingAuthority struct {
	Principal    string `json:"principal"`
	Scope        string `json:"scope"`
	Operation    string `json:"operation"`
	DelegationID string `json:"delegationId"`
}

// AuthorizeStandingRead checks an existing delegation without
// acquiring, renewing, rotating or inspecting execution leases.
//
// Callers must authenticate the principal before invoking this
// method. Protected mutations must use their own integrity
// and authorization boundary.
func (s *Store) AuthorizeStandingRead(
	principal, scope, operation string,
) (StandingAuthority, error) {
	var out StandingAuthority

	if principal == "" {
		return out, ErrUnauthenticated
	}

	if err := validScope(scope, 2); err != nil {
		return out, err
	}

	// Explicit allowlist. Standing read authority cannot be
	// substituted for protected mutation authority.
	switch operation {
	case OpRepoReadback:
	default:
		return out, ErrOperationDenied
	}

	// Preserve the existing temporal integrity boundary during
	// migration. No execution lease or signing key is required.
	err := s.authoritySnapshot(func(st *State) error {
		if st.Restricted {
			return ErrRestricted
		}

		if _, err := activePrincipalLocked(st, principal); err != nil {
			return err
		}

		d := findDelegationLocked(
			st, principal, scope, []string{operation},
		)

		if d == nil {
			return ErrNotDelegated
		}

		out = StandingAuthority{
			Principal:    principal,
			Scope:        scope,
			Operation:    operation,
			DelegationID: d.ID,
		}

		return nil
	})

	if err != nil {
		return StandingAuthority{}, err
	}

	return out, nil
}
