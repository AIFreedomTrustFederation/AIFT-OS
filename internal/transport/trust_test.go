package transport

import (
	"crypto"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/AIFreedomTrustFederation/AIFT-OS/internal/nervous"
)

func trustEnvelope(t *testing.T, id, source string, seq uint64, statements ...nervous.SignedStatement) *nervous.Envelope {
	t.Helper()
	payload, err := json.Marshal(nervous.TrustBundle{Statements: statements})
	if err != nil {
		t.Fatal(err)
	}
	return &nervous.Envelope{
		ID: id, Schema: nervous.EventSchema, Topic: "federation.trust.statement", Kind: "trust.statement", Source: source, SourceSeq: seq,
		Contract: nervous.TrustContract, ContractVersion: 1, Classification: nervous.ClassificationVerified,
		Visibility: nervous.VisibilityOrganization, OccurredAt: time.Now().UTC(), Payload: payload,
		Headers: map[string]string{nervous.AudienceHeader: "*"},
	}
}

func signAs(t *testing.T, n pinnedNode, kind string, st nervous.TrustStatement) nervous.SignedStatement {
	t.Helper()
	ss, err := nervous.SignStatement(kind, n.id, n.cert.PrivateKey.(crypto.Signer), st)
	if err != nil {
		t.Fatal(err)
	}
	return ss
}

// TestTrustStatementsOverTransport admits a node by signed introduction,
// rotates its key with an overlap window, and revokes it, all through the
// existing publish frame; the server verifies every statement against its
// own registry.
func TestTrustStatementsOverTransport(t *testing.T) {
	dir := t.TempDir()
	root, srvNode, newcomer := newPinnedNode(t, dir, "root-a"), newPinnedNode(t, dir, "node-b"), newPinnedNode(t, dir, "node-c")
	srv, err := Listen(Config{Addr: "127.0.0.1:0", StoreDir: filepath.Join(t.TempDir(), "store"), Server: srvNode.cert, PinnedIdentities: true})
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	if err := srv.Store().RegisterNode(nervous.Node{ID: root.id, KeyID: root.keyID, Capabilities: []nervous.Capability{{Name: "transport", Version: "1.0.0"}, {Name: nervous.IntroducerCapability, Version: "1.0.0"}}}, now); err != nil {
		t.Fatal(err)
	}
	go srv.Serve()
	t.Cleanup(func() { _ = srv.Close() })

	if _, err := pinnedDial(srv, newcomer, srvNode.keyID); err == nil || !strings.Contains(err.Error(), "unknown or revoked node") {
		t.Fatalf("node-c admitted before introduction: %v", err)
	}
	rc, err := pinnedDial(srv, root, srvNode.keyID)
	if err != nil {
		t.Fatal(err)
	}
	defer rc.Close()
	intro := nervous.TrustStatement{ID: "intro-node-c", Subject: newcomer.id, KeyID: newcomer.keyID, Capabilities: []nervous.Capability{{Name: "transport", Version: "1.0.0"}}, IssuedAt: now, ExpiresAt: now.Add(time.Hour)}
	tampered := signAs(t, root, nervous.KindIntroduction, intro)
	tampered.Statement = []byte(strings.Replace(string(tampered.Statement), newcomer.keyID, strings.Repeat("e", 64), 1))
	if _, _, err := rc.PublishDetailed(trustEnvelope(t, "trust-bad", root.id, 1, tampered)); err == nil || !strings.Contains(err.Error(), "signature") {
		t.Fatalf("tampered introduction: %v", err)
	}
	if _, err := srv.Store().EventDigest("trust-bad"); err == nil {
		t.Fatal("refused trust envelope was stored")
	}
	_, res, err := rc.PublishDetailed(trustEnvelope(t, "trust-intro", root.id, 1, signAs(t, root, nervous.KindIntroduction, intro)))
	if err != nil || res == nil || res.Outcome != "applied" {
		t.Fatalf("introduction: %+v %v", res, err)
	}
	cc, err := pinnedDial(srv, newcomer, srvNode.keyID)
	if err != nil {
		t.Fatalf("introduced node refused: %v", err)
	}

	// Rotation: signed by old and new key, old key valid for a short overlap.
	next := newPinnedNode(t, t.TempDir(), "node-c")
	rot := nervous.TrustStatement{ID: "rot-node-c", Subject: newcomer.id, KeyID: next.keyID, PreviousKeyID: newcomer.keyID, OverlapUntil: time.Now().UTC().Add(1500 * time.Millisecond), IssuedAt: time.Now().UTC(), ExpiresAt: time.Now().UTC().Add(time.Hour)}
	_, res, err = cc.PublishDetailed(trustEnvelope(t, "trust-rot", newcomer.id, 1, signAs(t, newcomer, nervous.KindRotation, rot), signAs(t, next, nervous.KindRotation, rot)))
	if err != nil || res.Outcome != "applied" {
		t.Fatalf("rotation: %+v %v", res, err)
	}
	cc.Close()
	if c, err := pinnedDial(srv, next, srvNode.keyID); err != nil {
		t.Fatalf("new key refused: %v", err)
	} else {
		c.Close()
	}
	if c, err := pinnedDial(srv, newcomer, srvNode.keyID); err != nil {
		t.Fatalf("old key refused inside overlap: %v", err)
	} else {
		c.Close()
	}
	time.Sleep(time.Until(rot.OverlapUntil) + 200*time.Millisecond)
	if _, err := pinnedDial(srv, newcomer, srvNode.keyID); err == nil || !strings.Contains(err.Error(), "does not match enrolled node key") {
		t.Fatalf("old key after overlap: %v", err)
	}

	// Revocation by the introducer; replay is idempotent; node is refused.
	rev := nervous.TrustStatement{ID: "rev-node-c", Subject: newcomer.id, KeyID: next.keyID, Reason: "test", IssuedAt: time.Now().UTC(), ExpiresAt: time.Now().UTC().Add(time.Hour)}
	revSigned := signAs(t, root, nervous.KindRevocation, rev)
	if _, res, err := rc.PublishDetailed(trustEnvelope(t, "trust-rev", root.id, 2, revSigned)); err != nil || res.Status != "revoked" {
		t.Fatalf("revocation: %+v %v", res, err)
	}
	if _, res, err := rc.PublishDetailed(trustEnvelope(t, "trust-rev-replay", root.id, 3, revSigned)); err != nil || res.Outcome != "already_applied" {
		t.Fatalf("revocation replay: %+v %v", res, err)
	}
	if _, err := pinnedDial(srv, next, srvNode.keyID); err == nil || !strings.Contains(err.Error(), "unknown or revoked node") {
		t.Fatalf("revoked node: %v", err)
	}
	if _, _, err := rc.PublishDetailed(trustEnvelope(t, "trust-intro-replay", root.id, 4, signAs(t, root, nervous.KindIntroduction, intro))); err == nil {
		t.Fatal("re-introduction of revoked node accepted")
	}
}
