package transport

import (
	"crypto"
	"crypto/ecdsa"
	"crypto/tls"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/AIFreedomTrustFederation/AIFT-OS/internal/nervous"
)

type pinnedNode struct {
	id    string
	cert  tls.Certificate
	keyID string
}

func newPinnedNode(t *testing.T, dir, id string) pinnedNode {
	t.Helper()
	leaf, err := GenerateIdentity(dir, id, time.Hour)
	if err != nil {
		t.Fatalf("generate %s: %v", id, err)
	}
	cert, err := tls.LoadX509KeyPair(filepath.Join(dir, id+".crt"), filepath.Join(dir, id+".key"))
	if err != nil {
		t.Fatal(err)
	}
	return pinnedNode{id: id, cert: cert, keyID: KeyIDForCertificate(leaf)}
}

func pinnedServer(t *testing.T, server pinnedNode, authorized ...pinnedNode) *Server {
	t.Helper()
	srv, err := Listen(Config{Addr: "127.0.0.1:0", StoreDir: filepath.Join(t.TempDir(), "store"), Server: server.cert, PinnedIdentities: true})
	if err != nil {
		t.Fatal(err)
	}
	for _, n := range authorized {
		if err := srv.Store().RegisterNode(nervous.Node{ID: n.id, KeyID: n.keyID, Capabilities: []nervous.Capability{{Name: "transport", Version: "1.0.0"}}}, time.Now().UTC()); err != nil {
			t.Fatal(err)
		}
	}
	go srv.Serve()
	t.Cleanup(func() { _ = srv.Close() })
	return srv
}

func pinnedDial(srv *Server, from pinnedNode, pin string) (*Client, error) {
	return Dial(ClientConfig{Addr: srv.Addr(), Certificate: from.cert, PinnedKeyID: pin}, from.id)
}

func TestPinnedIdentitiesMutualAuthenticationWithoutCA(t *testing.T) {
	dir := t.TempDir()
	a, b, c := newPinnedNode(t, dir, "node-a"), newPinnedNode(t, dir, "node-b"), newPinnedNode(t, dir, "node-c")
	srv := pinnedServer(t, b, a)

	cl, err := pinnedDial(srv, a, b.keyID)
	if err != nil {
		t.Fatalf("pinned dial: %v", err)
	}
	cl.Close()
	// Unregistered node with its own valid self-signed identity is refused.
	if _, err := pinnedDial(srv, c, b.keyID); err == nil || !strings.Contains(err.Error(), "unknown or revoked node") {
		t.Fatalf("unregistered node: %v", err)
	}
	// Client refuses a server whose key does not match the pin.
	if _, err := pinnedDial(srv, a, c.keyID); err == nil || !strings.Contains(err.Error(), "does not match pinned key id") {
		t.Fatalf("pin mismatch: %v", err)
	}
	// A client with neither CA nor pin is refused before connecting.
	if _, err := Dial(ClientConfig{Addr: srv.Addr(), Certificate: a.cert}, a.id); err != ErrPinnedKeyRequired {
		t.Fatalf("no trust anchor: %v", err)
	}
	// Impersonation: a fresh key claiming node-a's id is refused by the registry pin.
	imp := newPinnedNode(t, t.TempDir(), "node-a")
	if _, err := pinnedDial(srv, imp, b.keyID); err == nil || !strings.Contains(err.Error(), "does not match enrolled node key") {
		t.Fatalf("impersonation: %v", err)
	}
	// A CA-issued chain is not accepted in pinned mode (exactly one self-signed certificate).
	ca, err := CreateCA(filepath.Join(t.TempDir(), "ca"), "aift-test-ca", time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	priv := a.cert.PrivateKey
	caLeaf, err := EnrollKey(ca, "node-a", mustECDSA(t, priv), time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	chain := tls.Certificate{Certificate: [][]byte{caLeaf.Raw, ca.Cert.Raw}, PrivateKey: priv}
	if c2, err := Dial(ClientConfig{Addr: srv.Addr(), Certificate: chain, PinnedKeyID: b.keyID}, a.id); err == nil {
		// TLS 1.3 client certificate errors surface on first read.
		if _, err := c2.Deliver(1); err == nil {
			t.Fatal("CA chain accepted in pinned mode")
		}
		c2.Close()
	}
}

func TestPinnedServerRequiresTrustAnchor(t *testing.T) {
	dir := t.TempDir()
	b := newPinnedNode(t, dir, "node-b")
	if _, err := Listen(Config{Addr: "127.0.0.1:0", StoreDir: filepath.Join(dir, "store"), Server: b.cert}); err == nil {
		t.Fatal("server without CA or pinned identities started")
	}
	if _, err := GenerateIdentity(dir, "node-b", time.Hour); err == nil {
		t.Fatal("existing node key was overwritten")
	}
}

func TestFetchDeliversContentOnlyToRoutedSubscriber(t *testing.T) {
	dir := t.TempDir()
	a, b, c := newPinnedNode(t, dir, "node-a"), newPinnedNode(t, dir, "node-b"), newPinnedNode(t, dir, "node-c")
	srv := pinnedServer(t, b, a, b, c)
	cb, err := pinnedDial(srv, b, b.keyID)
	if err != nil {
		t.Fatal(err)
	}
	defer cb.Close()
	if _, err := cb.Subscribe(nervous.Subscription{MaxPending: 8, MaxAttempts: 3, Topics: []string{"federation.message.*"}}); err != nil {
		t.Fatal(err)
	}
	cc, err := pinnedDial(srv, c, b.keyID)
	if err != nil {
		t.Fatal(err)
	}
	defer cc.Close()
	if _, err := cc.Subscribe(nervous.Subscription{MaxPending: 8, MaxAttempts: 3, Topics: []string{"federation.node.*"}}); err != nil {
		t.Fatal(err)
	}
	ca, err := pinnedDial(srv, a, b.keyID)
	if err != nil {
		t.Fatal(err)
	}
	defer ca.Close()
	e := testEnvelope("msg-content-1", "node-a", 1, nervous.VisibilityPrivate)
	e.Topic = "federation.message.direct"
	e.Subject = "node-b"
	e.Payload = json.RawMessage(`{"body":"sovereign"}`)
	if _, err := ca.Publish(e); err != nil {
		t.Fatal(err)
	}
	got, digest, err := cb.Fetch("msg-content-1")
	if err != nil {
		t.Fatalf("recipient fetch: %v", err)
	}
	if string(got.Payload) != `{"body":"sovereign"}` || got.Source != "node-a" || len(got.Subscribers) != 0 {
		t.Fatalf("content: %+v", got)
	}
	stored, _ := srv.Store().EventDigest("msg-content-1")
	if digest != stored {
		t.Fatalf("digest %s != stored %s", digest, stored)
	}
	// Not routed to node-c: refused. Publisher node-a has no subscription: refused.
	if _, _, err := cc.Fetch("msg-content-1"); err == nil || !strings.Contains(err.Error(), "not authorized") {
		t.Fatalf("unrouted fetch: %v", err)
	}
	if _, _, err := ca.Fetch("msg-content-1"); err == nil || !strings.Contains(err.Error(), "unknown subscriber") {
		t.Fatalf("publisher fetch: %v", err)
	}
}

func mustECDSA(t *testing.T, key crypto.PrivateKey) *ecdsa.PrivateKey {
	t.Helper()
	k, ok := key.(*ecdsa.PrivateKey)
	if !ok {
		t.Fatalf("unexpected key type %T", key)
	}
	return k
}
