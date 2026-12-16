package nervous

import (
	"bytes"
	"crypto"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"regexp"
	"sort"
	"strings"
	"time"
)

// Signed trust statements (H3). A statement is a JSON document whose exact
// bytes are signed by a node's own P-256 key. Relaying nodes forward the
// bytes unchanged; every receiver verifies the signature against the key id
// in its own registry before applying anything, so a relay can neither alter
// nor forge a statement. Statements travel inside ordinary nervous envelopes
// (contract TrustContract) over the existing transport; there is no second
// registry or transport.
const (
	TrustContract         = "aift.trust.statement"
	TrustTopicPrefix      = "federation.trust."
	SignedStatementSchema = "aift.signed-statement.v1"
	trustPolicySchema     = "aift.trust-policy.v1"
	// IntroducerCapability marks a registered node as a trust root that may
	// vouch for new nodes and sign revocations. It is granted only by a
	// local operator and can never be granted through an introduction.
	IntroducerCapability = "introducer"
	// AudienceHeader carries the content owner's grant for organization
	// content: a comma-separated list of node ids, or "*" for every
	// registered member.
	AudienceHeader = "audience"

	KindAnnouncement = "announcement"
	KindIntroduction = "introduction"
	KindRotation     = "rotation"
	KindRevocation   = "revocation"

	MaxStatementLifetime = 7 * 24 * time.Hour
	MaxRotationOverlap   = 24 * time.Hour
	statementClockSkew   = 5 * time.Minute
	maxTrustStatements   = 16
	statementDomain      = "aift.signed-statement.v1\n"
)

var (
	ErrStatementSignature = errors.New("nervous: trust statement signature invalid")
	ErrStatementRejected  = errors.New("nervous: trust statement rejected")
	statementIDRE         = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:-]{2,127}$`)
)

// TrustStatement is the signed content. Which fields are required depends on
// the kind; see ApplyTrustBundle.
type TrustStatement struct {
	ID            string       `json:"id"`
	Subject       string       `json:"subject"`
	KeyID         string       `json:"key_id"`
	PreviousKeyID string       `json:"previous_key_id,omitempty"`
	OverlapUntil  time.Time    `json:"overlap_until,omitempty"`
	Capabilities  []Capability `json:"capabilities,omitempty"`
	Endpoint      string       `json:"endpoint,omitempty"`
	Reason        string       `json:"reason,omitempty"`
	IssuedAt      time.Time    `json:"issued_at"`
	ExpiresAt     time.Time    `json:"expires_at"`
}

// SignedStatement is a detached ECDSA P-256 signature over the exact
// statement bytes, domain-separated by schema, kind and signer.
type SignedStatement struct {
	Schema      string `json:"schema"`
	Kind        string `json:"kind"`
	Signer      string `json:"signer"`
	SignerKeyID string `json:"signer_key_id"`
	PublicKey   []byte `json:"public_key"` // PKIX DER
	Statement   []byte `json:"statement"`  // exact signed bytes
	Signature   []byte `json:"signature"`  // ASN.1 ECDSA
}

// TrustBundle is the envelope payload for TrustContract events. An
// introduction carries one statement per introducer; a rotation carries the
// old-key and new-key signatures over the same bytes.
type TrustBundle struct {
	Statements []SignedStatement `json:"statements"`
}

// TrustResult reports what a receiving node did with a bundle.
type TrustResult struct {
	Kind         string       `json:"kind"`
	StatementID  string       `json:"statement_id"`
	Subject      string       `json:"subject"`
	KeyID        string       `json:"key_id"`
	Outcome      string       `json:"outcome"` // applied | already_applied
	Status       string       `json:"status"`
	Signers      []string     `json:"signers"`
	Endpoint     string       `json:"endpoint,omitempty"`
	Capabilities []Capability `json:"capabilities,omitempty"`
}

// TrustPolicy is the receiving node's local admission policy.
type TrustPolicy struct {
	IntroductionThreshold int `json:"introduction_threshold"`
}

type trustPolicyFile struct {
	Schema string      `json:"schema"`
	Policy TrustPolicy `json:"policy"`
}

func (p TrustPolicy) normalized() TrustPolicy {
	if p.IntroductionThreshold < 1 {
		p.IntroductionThreshold = 1
	}
	return p
}

// KeyIDForPublicKeyDER is the federation key id: hex SHA-256 of the PKIX
// SubjectPublicKeyInfo, the same value transport derives from certificates.
func KeyIDForPublicKeyDER(der []byte) string {
	sum := sha256.Sum256(der)
	return hex.EncodeToString(sum[:])
}

func statementDigest(kind, signer string, statement []byte) []byte {
	h := sha256.New()
	h.Write([]byte(statementDomain))
	h.Write([]byte(kind))
	h.Write([]byte{'\n'})
	h.Write([]byte(signer))
	h.Write([]byte{'\n'})
	h.Write(statement)
	return h.Sum(nil)
}

func validStatementKind(kind string) bool {
	switch kind {
	case KindAnnouncement, KindIntroduction, KindRotation, KindRevocation:
		return true
	}
	return false
}

// SignStatement signs st with the node's own key. Only ECDSA P-256 keys are
// accepted, matching transport identities.
func SignStatement(kind, signer string, key crypto.Signer, st TrustStatement) (SignedStatement, error) {
	if !validStatementKind(kind) {
		return SignedStatement{}, fmt.Errorf("%w: unknown kind %q", ErrStatementRejected, kind)
	}
	if !hostRE.MatchString(signer) {
		return SignedStatement{}, fmt.Errorf("%w: invalid signer", ErrStatementRejected)
	}
	pub, ok := key.Public().(*ecdsa.PublicKey)
	if !ok || pub.Curve != elliptic.P256() {
		return SignedStatement{}, fmt.Errorf("%w: signer key must be ECDSA P-256", ErrStatementRejected)
	}
	der, err := x509.MarshalPKIXPublicKey(pub)
	if err != nil {
		return SignedStatement{}, err
	}
	st.IssuedAt = st.IssuedAt.UTC()
	st.ExpiresAt = st.ExpiresAt.UTC()
	if !st.OverlapUntil.IsZero() {
		st.OverlapUntil = st.OverlapUntil.UTC()
	}
	body, err := json.Marshal(st)
	if err != nil {
		return SignedStatement{}, err
	}
	sig, err := key.Sign(rand.Reader, statementDigest(kind, signer, body), crypto.SHA256)
	if err != nil {
		return SignedStatement{}, err
	}
	return SignedStatement{
		Schema:      SignedStatementSchema,
		Kind:        kind,
		Signer:      signer,
		SignerKeyID: KeyIDForPublicKeyDER(der),
		PublicKey:   der,
		Statement:   body,
		Signature:   sig,
	}, nil
}

// Verify checks the statement is self-consistent and correctly signed by the
// key it names. It does NOT decide whether that key is trusted; receivers do
// that against their own registry in ApplyTrustBundle.
func (ss SignedStatement) Verify() (TrustStatement, error) {
	var st TrustStatement
	if ss.Schema != SignedStatementSchema {
		return st, fmt.Errorf("%w: schema %q", ErrStatementSignature, ss.Schema)
	}
	if !validStatementKind(ss.Kind) {
		return st, fmt.Errorf("%w: unknown kind %q", ErrStatementSignature, ss.Kind)
	}
	if !hostRE.MatchString(ss.Signer) {
		return st, fmt.Errorf("%w: invalid signer", ErrStatementSignature)
	}
	if KeyIDForPublicKeyDER(ss.PublicKey) != ss.SignerKeyID {
		return st, fmt.Errorf("%w: public key does not match signer key id", ErrStatementSignature)
	}
	parsed, err := x509.ParsePKIXPublicKey(ss.PublicKey)
	if err != nil {
		return st, fmt.Errorf("%w: public key: %v", ErrStatementSignature, err)
	}
	pub, ok := parsed.(*ecdsa.PublicKey)
	if !ok || pub.Curve != elliptic.P256() {
		return st, fmt.Errorf("%w: signer key must be ECDSA P-256", ErrStatementSignature)
	}
	if !ecdsa.VerifyASN1(pub, statementDigest(ss.Kind, ss.Signer, ss.Statement), ss.Signature) {
		return st, ErrStatementSignature
	}
	dec := json.NewDecoder(bytes.NewReader(ss.Statement))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&st); err != nil {
		return st, fmt.Errorf("%w: statement body: %v", ErrStatementRejected, err)
	}
	if !statementIDRE.MatchString(st.ID) {
		return st, fmt.Errorf("%w: invalid statement id", ErrStatementRejected)
	}
	if !hostRE.MatchString(st.Subject) {
		return st, fmt.Errorf("%w: invalid subject", ErrStatementRejected)
	}
	if !keyIDRE.MatchString(st.KeyID) {
		return st, fmt.Errorf("%w: invalid key id", ErrStatementRejected)
	}
	if len(st.Reason) > 512 {
		return st, fmt.Errorf("%w: reason too long", ErrStatementRejected)
	}
	return st, nil
}

// AcceptsKey reports whether keyID authenticates this node at now: the
// current key, or the previous key during a signed rotation overlap.
func (n Node) AcceptsKey(keyID string, now time.Time) bool {
	if keyID == "" {
		return false
	}
	if keyID == n.KeyID {
		return true
	}
	return n.PreviousKeyID != "" && keyID == n.PreviousKeyID && now.Before(n.PreviousKeyUntil)
}

func (n Node) hasCapability(name string) bool {
	for _, c := range n.Capabilities {
		if c.Name == name {
			return true
		}
	}
	return false
}

func (s *Store) TrustPolicy() TrustPolicy {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.trustPolicy.normalized()
}

// SetTrustPolicy durably replaces the local admission policy.
func (s *Store) SetTrustPolicy(p TrustPolicy) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	p = p.normalized()
	if err := s.writeJSON(s.path("trust-policy.json"), trustPolicyFile{Schema: trustPolicySchema, Policy: p}); err != nil {
		return err
	}
	s.trustPolicy = p
	return nil
}

func (s *Store) loadTrustPolicy() error {
	data, err := os.ReadFile(s.path("trust-policy.json"))
	if err != nil {
		if os.IsNotExist(err) {
			s.trustPolicy = TrustPolicy{}.normalized()
			return nil
		}
		return err
	}
	var file trustPolicyFile
	if err := json.Unmarshal(data, &file); err != nil {
		return fmt.Errorf("nervous: parse trust policy: %w", err)
	}
	s.trustPolicy = file.Policy.normalized()
	return nil
}

type verifiedStatement struct {
	signed SignedStatement
	body   TrustStatement
}

func rejectf(format string, args ...any) error {
	return fmt.Errorf("%w: %s", ErrStatementRejected, fmt.Sprintf(format, args...))
}

// ApplyTrustBundle verifies every signature, checks each signer against
// this store's registry, enforces freshness and replay rules, and applies the
// statement atomically to nodes.json.
//
//   - announcement: one statement signed by the subject's current (or
//     overlapping) key; records the endpoint; capabilities must already be
//     registered; must be newer than the subject's last trust update.
//   - introduction: identical bytes signed by >= IntroductionThreshold
//     distinct active introducers; the subject id and key must be unused; the
//     introducer capability cannot be granted.
//   - rotation: identical bytes signed by the subject's current key and by
//     the new key (proof of possession); the old key stays valid until
//     overlap_until (<= 24h).
//   - revocation: one statement signed by an active introducer or by the
//     subject itself, naming the subject's current or previous key.
//     Revocation is terminal, so late or repeated delivery is idempotent.
//
// Replays of an applied statement report already_applied; any other stale
// statement is refused.
func (s *Store) ApplyTrustBundle(payload []byte, now time.Time) (*TrustResult, error) {
	now = now.UTC()
	var bundle TrustBundle
	dec := json.NewDecoder(bytes.NewReader(payload))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&bundle); err != nil {
		return nil, rejectf("bundle: %v", err)
	}
	if len(bundle.Statements) == 0 || len(bundle.Statements) > maxTrustStatements {
		return nil, rejectf("bundle must carry 1..%d statements", maxTrustStatements)
	}
	vs := make([]verifiedStatement, 0, len(bundle.Statements))
	for i, ss := range bundle.Statements {
		st, err := ss.Verify()
		if err != nil {
			return nil, err
		}
		if i > 0 && (ss.Kind != vs[0].signed.Kind || !bytes.Equal(ss.Statement, vs[0].signed.Statement)) {
			return nil, rejectf("bundle statements must sign identical bytes of one kind")
		}
		vs = append(vs, verifiedStatement{signed: ss, body: st})
	}
	st := vs[0].body
	kind := vs[0].signed.Kind
	if !st.ExpiresAt.After(st.IssuedAt) || st.ExpiresAt.Sub(st.IssuedAt) > MaxStatementLifetime {
		return nil, rejectf("validity window must be positive and at most %s", MaxStatementLifetime)
	}
	if st.IssuedAt.After(now.Add(statementClockSkew)) {
		return nil, rejectf("statement issued in the future")
	}
	if !now.Before(st.ExpiresAt) {
		return nil, rejectf("statement expired")
	}
	signers := make([]string, 0, len(vs))
	seen := map[string]bool{}
	for _, v := range vs {
		key := v.signed.Signer + "/" + v.signed.SignerKeyID
		if seen[key] {
			return nil, rejectf("duplicate signature from %s", v.signed.Signer)
		}
		seen[key] = true
		signers = append(signers, v.signed.Signer)
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	result := &TrustResult{Kind: kind, StatementID: st.ID, Subject: st.Subject, KeyID: st.KeyID, Signers: signers}
	switch kind {
	case KindAnnouncement:
		return s.applyAnnouncementLocked(vs, st, result, now)
	case KindIntroduction:
		return s.applyIntroductionLocked(vs, st, result, now)
	case KindRotation:
		return s.applyRotationLocked(vs, st, result, now)
	case KindRevocation:
		return s.applyRevocationLocked(vs, st, result, now)
	}
	return nil, rejectf("unknown kind %q", kind)
}

func (s *Store) signerTrustedLocked(v verifiedStatement, now time.Time) (*Node, error) {
	n, ok := s.nodes[v.signed.Signer]
	if !ok || n.Status != "active" {
		return nil, rejectf("signer %s is unknown or revoked", v.signed.Signer)
	}
	if !n.AcceptsKey(v.signed.SignerKeyID, now) {
		return nil, rejectf("signer %s key does not match its registered key", v.signed.Signer)
	}
	return n, nil
}

func (s *Store) keyInUseLocked(keyID, except string) bool {
	for id, n := range s.nodes {
		if id == except {
			continue
		}
		if n.KeyID == keyID || n.PreviousKeyID == keyID {
			return true
		}
	}
	return false
}

func staleLocked(n *Node, st TrustStatement) (already bool, err error) {
	if n.LastStatementID == st.ID {
		return true, nil
	}
	if !st.IssuedAt.After(n.TrustUpdatedAt) {
		return false, rejectf("stale or replayed statement for %s", n.ID)
	}
	return false, nil
}

func (s *Store) applyAnnouncementLocked(vs []verifiedStatement, st TrustStatement, r *TrustResult, now time.Time) (*TrustResult, error) {
	if len(vs) != 1 {
		return nil, rejectf("announcement carries exactly one signature")
	}
	v := vs[0]
	if v.signed.Signer != st.Subject || v.signed.SignerKeyID != st.KeyID {
		return nil, rejectf("announcement must be signed by its subject's own key")
	}
	n, err := s.signerTrustedLocked(v, now)
	if err != nil {
		return nil, err
	}
	host, port, err := net.SplitHostPort(st.Endpoint)
	if err != nil || host == "" || port == "" || len(st.Endpoint) > 255 {
		return nil, rejectf("announcement endpoint must be host:port")
	}
	for _, c := range st.Capabilities {
		found := false
		for _, have := range n.Capabilities {
			if have.Name == c.Name && have.Version == c.Version {
				found = true
				break
			}
		}
		if !found {
			return nil, rejectf("announcement claims capability %s@%s not registered for %s", c.Name, c.Version, n.ID)
		}
	}
	r.Endpoint = st.Endpoint
	r.Capabilities = st.Capabilities
	r.Status = n.Status
	already, err := staleLocked(n, st)
	if err != nil {
		return nil, err
	}
	if already {
		r.Outcome = "already_applied"
		return r, nil
	}
	if err := s.commitNodes(func(m map[string]*Node) {
		x := m[n.ID]
		x.Endpoint = st.Endpoint
		x.AnnouncedAt = st.IssuedAt
		x.TrustUpdatedAt = st.IssuedAt
		x.LastStatementID = st.ID
	}); err != nil {
		return nil, err
	}
	r.Outcome = "applied"
	return r, nil
}

func (s *Store) applyIntroductionLocked(vs []verifiedStatement, st TrustStatement, r *TrustResult, now time.Time) (*TrustResult, error) {
	introducers := map[string]bool{}
	for _, v := range vs {
		n, err := s.signerTrustedLocked(v, now)
		if err != nil {
			return nil, err
		}
		if !n.hasCapability(IntroducerCapability) {
			return nil, rejectf("signer %s is not an introducer", n.ID)
		}
		if v.signed.Signer == st.Subject {
			return nil, rejectf("a node cannot introduce itself")
		}
		introducers[n.ID] = true
	}
	threshold := s.trustPolicy.normalized().IntroductionThreshold
	if len(introducers) < threshold {
		return nil, rejectf("introduction has %d distinct introducer signature(s); local policy requires %d", len(introducers), threshold)
	}
	for _, c := range st.Capabilities {
		if c.Name == IntroducerCapability {
			return nil, rejectf("the introducer capability cannot be granted by introduction")
		}
	}
	candidate := Node{ID: st.Subject, KeyID: st.KeyID, Capabilities: st.Capabilities}
	if err := validateNode(candidate, now); err != nil {
		return nil, rejectf("introduced node: %v", err)
	}
	r.Capabilities = st.Capabilities
	if existing, ok := s.nodes[st.Subject]; ok {
		if existing.LastStatementID == st.ID && existing.Status == "active" && existing.KeyID == st.KeyID {
			r.Outcome = "already_applied"
			r.Status = existing.Status
			return r, nil
		}
		return nil, rejectf("node %s is already registered (status %s); re-admission needs the local operator", st.Subject, existing.Status)
	}
	if s.keyInUseLocked(st.KeyID, "") {
		return nil, rejectf("key %s is already bound to another node", st.KeyID)
	}
	by := make([]string, 0, len(introducers))
	for id := range introducers {
		by = append(by, id)
	}
	sort.Strings(by)
	node := Node{
		ID:              st.Subject,
		KeyID:           st.KeyID,
		Capabilities:    append([]Capability(nil), st.Capabilities...),
		Status:          "active",
		RegisteredAt:    now,
		Note:            "introduced by " + strings.Join(by, ","),
		IntroducedBy:    by,
		TrustUpdatedAt:  st.IssuedAt,
		LastStatementID: st.ID,
	}
	if err := s.commitNodes(func(m map[string]*Node) { m[node.ID] = &node }); err != nil {
		return nil, err
	}
	r.Outcome = "applied"
	r.Status = "active"
	return r, nil
}

func (s *Store) applyRotationLocked(vs []verifiedStatement, st TrustStatement, r *TrustResult, now time.Time) (*TrustResult, error) {
	if len(vs) != 2 {
		return nil, rejectf("rotation needs the old-key and new-key signatures")
	}
	n, ok := s.nodes[st.Subject]
	if !ok || n.Status != "active" {
		return nil, rejectf("rotation subject %s is unknown or revoked", st.Subject)
	}
	for _, v := range vs {
		if v.signed.Signer != st.Subject {
			return nil, rejectf("rotation must be signed by its subject")
		}
	}
	r.Status = n.Status
	if n.LastStatementID == st.ID {
		r.Outcome = "already_applied"
		return r, nil
	}
	if st.PreviousKeyID == "" || st.PreviousKeyID == st.KeyID {
		return nil, rejectf("rotation must name a different previous key")
	}
	if st.PreviousKeyID != n.KeyID {
		return nil, rejectf("rotation previous key is not %s's current key", n.ID)
	}
	var oldSig, newSig bool
	for _, v := range vs {
		switch v.signed.SignerKeyID {
		case n.KeyID:
			oldSig = true
		case st.KeyID:
			newSig = true
		}
	}
	if !oldSig || !newSig {
		return nil, rejectf("rotation must be signed by both the current key and the new key")
	}
	if !st.OverlapUntil.After(now) || st.OverlapUntil.After(now.Add(MaxRotationOverlap)) {
		return nil, rejectf("overlap_until must be in the future and within %s", MaxRotationOverlap)
	}
	if s.keyInUseLocked(st.KeyID, n.ID) {
		return nil, rejectf("key %s is already bound to another node", st.KeyID)
	}
	if _, err := staleLocked(n, st); err != nil {
		return nil, err
	}
	if err := s.commitNodes(func(m map[string]*Node) {
		x := m[n.ID]
		x.PreviousKeyID = x.KeyID
		x.PreviousKeyUntil = st.OverlapUntil
		x.KeyID = st.KeyID
		x.TrustUpdatedAt = st.IssuedAt
		x.LastStatementID = st.ID
	}); err != nil {
		return nil, err
	}
	r.Outcome = "applied"
	return r, nil
}

func (s *Store) applyRevocationLocked(vs []verifiedStatement, st TrustStatement, r *TrustResult, now time.Time) (*TrustResult, error) {
	if len(vs) != 1 {
		return nil, rejectf("revocation carries exactly one signature")
	}
	v := vs[0]
	signer, err := s.signerTrustedLocked(v, now)
	if err != nil {
		return nil, err
	}
	if signer.ID != st.Subject && !signer.hasCapability(IntroducerCapability) {
		return nil, rejectf("revocation must be signed by an introducer or by the subject")
	}
	n, ok := s.nodes[st.Subject]
	if !ok {
		return nil, rejectf("revocation subject %s is unknown", st.Subject)
	}
	if st.KeyID != n.KeyID && st.KeyID != n.PreviousKeyID {
		return nil, rejectf("revocation key does not match %s's registered keys", n.ID)
	}
	if n.Status == "revoked" {
		r.Outcome = "already_applied"
		r.Status = "revoked"
		return r, nil
	}
	if err := s.commitNodes(func(m map[string]*Node) {
		x := m[n.ID]
		x.Status = "revoked"
		x.RevokedAt = now
		if st.IssuedAt.After(x.TrustUpdatedAt) {
			x.TrustUpdatedAt = st.IssuedAt
		}
		x.LastStatementID = st.ID
		note := "revoked by " + signer.ID
		if st.Reason != "" {
			note += ": " + st.Reason
		}
		if len(note) > 512 {
			note = note[:512]
		}
		x.Note = note
	}); err != nil {
		return nil, err
	}
	r.Outcome = "applied"
	r.Status = "revoked"
	return r, nil
}

// PublishTrust applies a TrustContract envelope's bundle to this store's
// registry and then stores the envelope so it can be relayed. A bundle that
// fails verification is refused and not stored.
func (s *Store) PublishTrust(e Envelope, now time.Time) (*Envelope, *TrustResult, error) {
	if e.Contract != TrustContract {
		return nil, nil, rejectf("contract must be %s", TrustContract)
	}
	if !strings.HasPrefix(e.Topic, TrustTopicPrefix) {
		return nil, nil, rejectf("trust topic must start with %s", TrustTopicPrefix)
	}
	result, err := s.ApplyTrustBundle(e.Payload, now)
	if err != nil {
		return nil, nil, err
	}
	stored, err := s.Publish(e, now)
	if err != nil {
		return nil, result, err
	}
	return stored, result, nil
}
