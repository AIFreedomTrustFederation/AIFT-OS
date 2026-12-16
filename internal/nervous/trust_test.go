package nervous

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"
)

type trustNode struct {
	id  string
	key *ecdsa.PrivateKey
}

func newTrustNode(t *testing.T, id string) trustNode {
	t.Helper()
	k, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	return trustNode{id: id, key: k}
}

func (n trustNode) keyID(t *testing.T) string {
	t.Helper()
	der, err := x509.MarshalPKIXPublicKey(&n.key.PublicKey)
	if err != nil {
		t.Fatal(err)
	}
	return KeyIDForPublicKeyDER(der)
}

func (n trustNode) sign(t *testing.T, kind string, st TrustStatement) SignedStatement {
	t.Helper()
	ss, err := SignStatement(kind, n.id, n.key, st)
	if err != nil {
		t.Fatal(err)
	}
	return ss
}

func caps(names ...string) []Capability {
	out := make([]Capability, 0, len(names))
	for _, n := range names {
		out = append(out, Capability{Name: n, Version: "1.0.0"})
	}
	return out
}

func bundle(t *testing.T, ss ...SignedStatement) []byte {
	t.Helper()
	b, err := json.Marshal(TrustBundle{Statements: ss})
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// trustFixture: two introducer roots (root-a, root-b), one ordinary member.
func trustFixture(t *testing.T, threshold int) (*Store, string, map[string]trustNode) {
	t.Helper()
	dir := t.TempDir()
	s, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	now := time.Now().UTC()
	nodes := map[string]trustNode{}
	for _, spec := range []struct {
		id   string
		caps []Capability
	}{
		{"root-a", caps("transport", IntroducerCapability)},
		{"root-b", caps("transport", IntroducerCapability)},
		{"member", caps("transport", "compute")},
	} {
		n := newTrustNode(t, spec.id)
		nodes[spec.id] = n
		if err := s.RegisterNode(Node{ID: spec.id, KeyID: n.keyID(t), Capabilities: spec.caps}, now); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.SetTrustPolicy(TrustPolicy{IntroductionThreshold: threshold}); err != nil {
		t.Fatal(err)
	}
	return s, dir, nodes
}

func stmt(id, subject, keyID string, issued time.Time) TrustStatement {
	return TrustStatement{ID: id, Subject: subject, KeyID: keyID, IssuedAt: issued, ExpiresAt: issued.Add(time.Hour)}
}

func mustReject(t *testing.T, label string, err error) {
	t.Helper()
	if err == nil {
		t.Fatalf("%s: accepted, want rejection", label)
	}
	if !errors.Is(err, ErrStatementRejected) && !errors.Is(err, ErrStatementSignature) {
		t.Fatalf("%s: unexpected error class: %v", label, err)
	}
}

func TestSignedStatementDetectsTampering(t *testing.T) {
	n := newTrustNode(t, "member")
	other := newTrustNode(t, "other")
	ss := n.sign(t, KindAnnouncement, TrustStatement{ID: "ann-1", Subject: "member", KeyID: n.keyID(t), Endpoint: "127.0.0.1:7000", IssuedAt: time.Now(), ExpiresAt: time.Now().Add(time.Hour)})
	if _, err := ss.Verify(); err != nil {
		t.Fatalf("valid statement: %v", err)
	}
	cases := map[string]func(SignedStatement) SignedStatement{
		"altered statement bytes": func(s SignedStatement) SignedStatement {
			s.Statement = []byte(strings.Replace(string(s.Statement), "127.0.0.1:7000", "127.0.0.1:7666", 1))
			return s
		},
		"kind changed (domain separation)": func(s SignedStatement) SignedStatement { s.Kind = KindRevocation; return s },
		"signer renamed":                   func(s SignedStatement) SignedStatement { s.Signer = "other"; return s },
		"public key swapped": func(s SignedStatement) SignedStatement {
			der, _ := x509.MarshalPKIXPublicKey(&other.key.PublicKey)
			s.PublicKey = der
			return s
		},
		"key id lies about public key": func(s SignedStatement) SignedStatement { s.SignerKeyID = other.keyID(t); return s },
		"signature truncated":          func(s SignedStatement) SignedStatement { s.Signature = s.Signature[:len(s.Signature)-2]; return s },
		"wrong schema":                 func(s SignedStatement) SignedStatement { s.Schema = "x"; return s },
	}
	for name, mutate := range cases {
		c := ss
		c.Statement = append([]byte(nil), ss.Statement...)
		if _, err := mutate(c).Verify(); !errors.Is(err, ErrStatementSignature) {
			t.Fatalf("%s: want signature failure, got %v", name, err)
		}
	}
	// A re-signature by a different key over the altered bytes is valid as a
	// signature but names a key the registry does not bind to "member".
	forged, err := SignStatement(KindAnnouncement, "member", other.key, TrustStatement{ID: "ann-1", Subject: "member", KeyID: other.keyID(t), Endpoint: "127.0.0.1:7666", IssuedAt: time.Now(), ExpiresAt: time.Now().Add(time.Hour)})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := forged.Verify(); err != nil {
		t.Fatalf("forged statement should verify cryptographically (rejected later by registry): %v", err)
	}
}

func TestAnnouncementVerifiedAgainstRegistry(t *testing.T) {
	s, _, nodes := trustFixture(t, 2)
	m := nodes["member"]
	now := time.Now().UTC()
	st := stmt("ann-member-1", "member", m.keyID(t), now.Add(-time.Minute))
	st.Endpoint = "127.0.0.1:7100"
	st.Capabilities = caps("compute")
	res, err := s.ApplyTrustBundle(bundle(t, m.sign(t, KindAnnouncement, st)), now)
	if err != nil || res.Outcome != "applied" || res.Endpoint != "127.0.0.1:7100" {
		t.Fatalf("announcement: %+v %v", res, err)
	}
	if n, _ := s.Node("member"); n.Endpoint != "127.0.0.1:7100" || n.LastStatementID != "ann-member-1" {
		t.Fatalf("registry not updated: %+v", n)
	}
	if res, err := s.ApplyTrustBundle(bundle(t, m.sign(t, KindAnnouncement, st)), now); err != nil || res.Outcome != "already_applied" {
		t.Fatalf("replay of applied statement: %+v %v", res, err)
	}
	older := st
	older.ID = "ann-member-0"
	older.IssuedAt = now.Add(-2 * time.Minute)
	_, err = s.ApplyTrustBundle(bundle(t, m.sign(t, KindAnnouncement, older)), now)
	mustReject(t, "stale announcement", err)

	impostor := newTrustNode(t, "member")
	fake := stmt("ann-member-2", "member", impostor.keyID(t), now)
	fake.Endpoint = "127.0.0.1:7666"
	_, err = s.ApplyTrustBundle(bundle(t, impostor.sign(t, KindAnnouncement, fake)), now)
	mustReject(t, "announcement signed by unregistered key", err)

	byOther := stmt("ann-member-3", "member", m.keyID(t), now)
	byOther.Endpoint = "127.0.0.1:7666"
	_, err = s.ApplyTrustBundle(bundle(t, nodes["root-a"].sign(t, KindAnnouncement, byOther)), now)
	mustReject(t, "announcement about another node", err)

	escalate := stmt("ann-member-4", "member", m.keyID(t), now)
	escalate.Endpoint = "127.0.0.1:7100"
	escalate.Capabilities = caps("storage")
	_, err = s.ApplyTrustBundle(bundle(t, m.sign(t, KindAnnouncement, escalate)), now)
	mustReject(t, "announcement claiming unregistered capability", err)

	tampered := m.sign(t, KindAnnouncement, func() TrustStatement {
		x := stmt("ann-member-5", "member", m.keyID(t), now)
		x.Endpoint = "127.0.0.1:7101"
		return x
	}())
	tampered.Statement = []byte(strings.Replace(string(tampered.Statement), "7101", "7666", 1))
	_, err = s.ApplyTrustBundle(bundle(t, tampered), now)
	mustReject(t, "relay-altered announcement", err)
	if n, _ := s.Node("member"); n.Endpoint != "127.0.0.1:7100" {
		t.Fatalf("rejected statements changed the registry: %+v", n)
	}
}

func TestIntroductionThresholdAndEscalation(t *testing.T) {
	s, dir, nodes := trustFixture(t, 2)
	now := time.Now().UTC()
	newcomer := newTrustNode(t, "newcomer")
	st := stmt("intro-newcomer", "newcomer", newcomer.keyID(t), now)
	st.Capabilities = caps("transport", "publishing")
	a := nodes["root-a"].sign(t, KindIntroduction, st)
	b := nodes["root-b"].sign(t, KindIntroduction, st)

	_, err := s.ApplyTrustBundle(bundle(t, a), now)
	mustReject(t, "one of two required introducers", err)
	_, err = s.ApplyTrustBundle(bundle(t, a, a), now)
	mustReject(t, "same introducer twice", err)
	_, err = s.ApplyTrustBundle(bundle(t, a, nodes["member"].sign(t, KindIntroduction, st)), now)
	mustReject(t, "non-introducer co-signer", err)
	other := st
	other.Capabilities = caps("transport")
	_, err = s.ApplyTrustBundle(bundle(t, a, nodes["root-b"].sign(t, KindIntroduction, other)), now)
	mustReject(t, "co-signers vouching for different content", err)
	if _, ok := s.Node("newcomer"); ok {
		t.Fatal("rejected introductions registered the node")
	}

	res, err := s.ApplyTrustBundle(bundle(t, a, b), now)
	if err != nil || res.Outcome != "applied" {
		t.Fatalf("2-of-2 introduction: %+v %v", res, err)
	}
	n, ok := s.Node("newcomer")
	if !ok || n.Status != "active" || n.KeyID != newcomer.keyID(t) || strings.Join(n.IntroducedBy, ",") != "root-a,root-b" {
		t.Fatalf("introduced node: %+v", n)
	}
	if res, err := s.ApplyTrustBundle(bundle(t, b, a), now); err != nil || res.Outcome != "already_applied" {
		t.Fatalf("replayed introduction: %+v %v", res, err)
	}

	esc := stmt("intro-escalate", "climber", newTrustNode(t, "climber").keyID(t), now)
	esc.Capabilities = caps("transport", IntroducerCapability)
	_, err = s.ApplyTrustBundle(bundle(t, nodes["root-a"].sign(t, KindIntroduction, esc), nodes["root-b"].sign(t, KindIntroduction, esc)), now)
	mustReject(t, "granting introducer by introduction", err)

	reuse := stmt("intro-reuse", "twin", newcomer.keyID(t), now)
	reuse.Capabilities = caps("transport")
	_, err = s.ApplyTrustBundle(bundle(t, nodes["root-a"].sign(t, KindIntroduction, reuse), nodes["root-b"].sign(t, KindIntroduction, reuse)), now)
	mustReject(t, "key already bound to another node", err)

	expired := stmt("intro-expired", "late", newTrustNode(t, "late").keyID(t), now.Add(-2*time.Hour))
	expired.Capabilities = caps("transport")
	_, err = s.ApplyTrustBundle(bundle(t, nodes["root-a"].sign(t, KindIntroduction, expired), nodes["root-b"].sign(t, KindIntroduction, expired)), now)
	mustReject(t, "expired introduction", err)
	future := stmt("intro-future", "early", newTrustNode(t, "early").keyID(t), now.Add(time.Hour))
	future.Capabilities = caps("transport")
	_, err = s.ApplyTrustBundle(bundle(t, nodes["root-a"].sign(t, KindIntroduction, future), nodes["root-b"].sign(t, KindIntroduction, future)), now)
	mustReject(t, "introduction issued in the future", err)

	// Policy and introduced state survive a restart.
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	if reopened.TrustPolicy().IntroductionThreshold != 2 {
		t.Fatalf("policy not persisted: %+v", reopened.TrustPolicy())
	}
	if n, ok := reopened.Node("newcomer"); !ok || n.LastStatementID != "intro-newcomer" {
		t.Fatalf("introduction not persisted: %+v", n)
	}
}

func TestRotationRequiresBothKeysAndOverlapExpires(t *testing.T) {
	s, _, nodes := trustFixture(t, 2)
	now := time.Now().UTC()
	m := nodes["member"]
	oldKey := m.keyID(t)
	next := newTrustNode(t, "member")
	st := stmt("rot-1", "member", next.keyID(t), now)
	st.PreviousKeyID = oldKey
	st.OverlapUntil = now.Add(10 * time.Minute)
	oldSig := m.sign(t, KindRotation, st)
	newSig := next.sign(t, KindRotation, st)

	_, err := s.ApplyTrustBundle(bundle(t, oldSig), now)
	mustReject(t, "rotation without new-key proof", err)
	_, err = s.ApplyTrustBundle(bundle(t, newSig, newSig), now)
	mustReject(t, "rotation signed only by the new key", err)
	stolen := newTrustNode(t, "member")
	hijack := st
	hijack.ID = "rot-hijack"
	hijack.KeyID = stolen.keyID(t)
	hijack.PreviousKeyID = oldKey
	_, err = s.ApplyTrustBundle(bundle(t, stolen.sign(t, KindRotation, hijack), stolen.sign(t, KindRotation, hijack)), now)
	mustReject(t, "rotation not signed by current key", err)
	long := st
	long.ID = "rot-long"
	long.OverlapUntil = now.Add(48 * time.Hour)
	_, err = s.ApplyTrustBundle(bundle(t, m.sign(t, KindRotation, long), next.sign(t, KindRotation, long)), now)
	mustReject(t, "overlap beyond limit", err)

	res, err := s.ApplyTrustBundle(bundle(t, oldSig, newSig), now)
	if err != nil || res.Outcome != "applied" {
		t.Fatalf("rotation: %+v %v", res, err)
	}
	n, _ := s.Node("member")
	if n.KeyID != next.keyID(t) || n.PreviousKeyID != oldKey {
		t.Fatalf("rotated node: %+v", n)
	}
	if !n.AcceptsKey(next.keyID(t), now) || !n.AcceptsKey(oldKey, now.Add(5*time.Minute)) {
		t.Fatal("new key and in-overlap old key must both authenticate")
	}
	if n.AcceptsKey(oldKey, now.Add(11*time.Minute)) {
		t.Fatal("old key authenticated after the overlap window")
	}
	if res, err := s.ApplyTrustBundle(bundle(t, oldSig, newSig), now); err != nil || res.Outcome != "already_applied" {
		t.Fatalf("rotation replay: %+v %v", res, err)
	}
	// After the overlap, statements signed with the old key are refused.
	ann := stmt("ann-old-key", "member", oldKey, now.Add(time.Minute))
	ann.Endpoint = "127.0.0.1:7200"
	_, err = s.ApplyTrustBundle(bundle(t, m.sign(t, KindAnnouncement, ann)), now.Add(11*time.Minute))
	mustReject(t, "old key after overlap", err)
}

func TestRevocationAuthorityReplayAndTerminality(t *testing.T) {
	s, _, nodes := trustFixture(t, 1)
	now := time.Now().UTC()
	m := nodes["member"]
	mk := m.keyID(t)
	newcomer := newTrustNode(t, "newcomer")
	intro := stmt("intro-n", "newcomer", newcomer.keyID(t), now)
	intro.Capabilities = caps("transport")
	introBundle := bundle(t, nodes["root-a"].sign(t, KindIntroduction, intro))
	if _, err := s.ApplyTrustBundle(introBundle, now); err != nil {
		t.Fatal(err)
	}

	byPeer := stmt("rev-by-peer", "newcomer", newcomer.keyID(t), now)
	_, err := s.ApplyTrustBundle(bundle(t, m.sign(t, KindRevocation, byPeer)), now)
	mustReject(t, "revocation by a non-introducer peer", err)
	wrongKey := stmt("rev-wrong-key", "newcomer", mk, now)
	_, err = s.ApplyTrustBundle(bundle(t, nodes["root-a"].sign(t, KindRevocation, wrongKey)), now)
	mustReject(t, "revocation naming a key the node does not hold", err)

	rev := stmt("rev-newcomer", "newcomer", newcomer.keyID(t), now)
	rev.Reason = "test containment"
	revBundle := bundle(t, nodes["root-b"].sign(t, KindRevocation, rev))
	res, err := s.ApplyTrustBundle(revBundle, now)
	if err != nil || res.Outcome != "applied" || res.Status != "revoked" {
		t.Fatalf("revocation: %+v %v", res, err)
	}
	if res, err := s.ApplyTrustBundle(revBundle, now.Add(time.Second)); err != nil || res.Outcome != "already_applied" {
		t.Fatalf("revocation replay: %+v %v", res, err)
	}
	_, err = s.ApplyTrustBundle(introBundle, now)
	mustReject(t, "replayed introduction of a revoked node", err)
	ann := stmt("ann-revoked", "newcomer", newcomer.keyID(t), now.Add(time.Minute))
	ann.Endpoint = "127.0.0.1:7300"
	_, err = s.ApplyTrustBundle(bundle(t, newcomer.sign(t, KindAnnouncement, ann)), now)
	mustReject(t, "statement from revoked node", err)

	self := stmt("rev-self", "member", mk, now)
	if res, err := s.ApplyTrustBundle(bundle(t, m.sign(t, KindRevocation, self)), now); err != nil || res.Status != "revoked" {
		t.Fatalf("self revocation: %+v %v", res, err)
	}
	// A revoked node can no longer revoke or introduce.
	ghost := stmt("rev-by-revoked", "root-a", nodes["root-a"].keyID(t), now)
	_, err = s.ApplyTrustBundle(bundle(t, m.sign(t, KindRevocation, ghost)), now)
	mustReject(t, "revocation signed by revoked node", err)
}

func TestPublishTrustRefusesUnverifiedBundles(t *testing.T) {
	s, _, nodes := trustFixture(t, 1)
	now := time.Now().UTC()
	newcomer := newTrustNode(t, "newcomer")
	st := stmt("intro-pub", "newcomer", newcomer.keyID(t), now)
	st.Capabilities = caps("transport")
	env := Envelope{
		ID: "trust-1", Schema: EventSchema, Topic: "federation.trust.introduction", Kind: "trust.introduction", Source: "root-a", SourceSeq: 1,
		Contract: TrustContract, ContractVersion: 1, Classification: ClassificationVerified, Visibility: VisibilityOrganization,
		OccurredAt: now, Headers: map[string]string{AudienceHeader: "*"},
		Payload: bundle(t, nodes["member"].sign(t, KindIntroduction, st)),
	}
	if _, _, err := s.PublishTrust(env, now); err == nil {
		t.Fatal("bundle signed by non-introducer stored")
	}
	s.mu.Lock()
	_, wasStored := s.events["trust-1"]
	s.mu.Unlock()
	if wasStored {
		t.Fatal("rejected trust envelope was stored")
	}
	wrongTopic := env
	wrongTopic.Topic = "federation.message.x"
	if _, _, err := s.PublishTrust(wrongTopic, now); err == nil {
		t.Fatal("trust envelope outside trust topic accepted")
	}
	env.Payload = bundle(t, nodes["root-a"].sign(t, KindIntroduction, st))
	stored, res, err := s.PublishTrust(env, now)
	if err != nil || stored == nil || res.Outcome != "applied" {
		t.Fatalf("valid trust envelope: %+v %+v %v", stored, res, err)
	}
}
