package transport

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/AIFreedomTrustFederation/AIFT-OS/internal/nervous"
	obsapi "github.com/AIFreedomTrustFederation/AIFT-OS/internal/observatory"
)

type testEnv struct {
	ca             *CA
	server         *Server
	certs          map[string]tls.Certificate
	keys           map[string]*ecdsa.PrivateKey
	addr           string
	revocationPath string
	storeDir       string
}

func newTestEnv(t *testing.T) *testEnv {
	t.Helper()
	base := t.TempDir()
	ca, err := CreateCA(filepath.Join(base, "ca"), "aift-test-ca", 24*time.Hour)
	if err != nil {
		t.Fatalf("CreateCA: %v", err)
	}
	keys := map[string]*ecdsa.PrivateKey{}
	certs := map[string]tls.Certificate{}
	for _, nodeID := range []string{"node-a", "node-b", "node-c"} {
		key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
		if err != nil {
			t.Fatalf("key: %v", err)
		}
		cert, err := EnrollKey(ca, nodeID, key, time.Hour)
		if err != nil {
			t.Fatalf("enroll: %v", err)
		}
		keys[nodeID] = key
		certs[nodeID] = tls.Certificate{
			Certificate: [][]byte{cert.Raw, ca.Cert.Raw},
			PrivateKey:  key,
		}
	}
	storeDir := filepath.Join(base, "store")
	serverKey, serverCert, err := CreateServerCert(ca, "aift-server", []net.IP{net.ParseIP("127.0.0.1")}, []string{"localhost"}, time.Hour)
	if err != nil {
		t.Fatalf("server cert: %v", err)
	}
	_ = serverKey
	srv, err := Listen(Config{
		Addr:           "127.0.0.1:0",
		StoreDir:       storeDir,
		CACert:         ca.Cert,
		Server:         tls.Certificate{Certificate: [][]byte{serverCert.Raw, ca.Cert.Raw}, PrivateKey: serverKey},
		RevocationPath: filepath.Join(base, "revoked.json"),
		MaxFrameBytes:  512 << 10,
	})
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	for _, nodeID := range []string{"node-a", "node-b", "node-c"} {
		if err := srv.Store().RegisterNode(nervous.Node{
			ID:           nodeID,
			KeyID:        KeyIDForCertificate(certFor(t, certs[nodeID])),
			Capabilities: []nervous.Capability{{Name: "compute", Version: "1.0.0"}},
		}, time.Now().UTC()); err != nil {
			t.Fatalf("register %s: %v", nodeID, err)
		}
	}
	go srv.Serve()
	t.Cleanup(func() { _ = srv.Close() })

	return &testEnv{ca: ca, server: srv, certs: certs, keys: keys, addr: srv.Addr(), revocationPath: filepath.Join(base, "revoked.json"), storeDir: storeDir}
}

func certFor(t *testing.T, cert tls.Certificate) *x509.Certificate {
	t.Helper()
	if len(cert.Certificate) == 0 {
		t.Fatalf("empty certificate chain")
	}
	parsed, err := x509.ParseCertificate(cert.Certificate[0])
	if err != nil {
		t.Fatalf("parse cert: %v", err)
	}
	return parsed
}

func (e *testEnv) dial(nodeID string) (*Client, error) {
	cert, ok := e.certs[nodeID]
	if !ok {
		return nil, fmt.Errorf("unknown node %s", nodeID)
	}
	return Dial(ClientConfig{
		Addr:          e.addr,
		CACert:        e.ca.Cert,
		Certificate:   cert,
		ServerName:    "127.0.0.1",
		MaxFrameBytes: 512 << 10,
	}, nodeID)
}

func (e *testEnv) client(t *testing.T, nodeID string) *Client {
	t.Helper()
	cert, ok := e.certs[nodeID]
	if !ok {
		t.Fatalf("unknown node %s", nodeID)
	}
	c, err := Dial(ClientConfig{
		Addr:          e.addr,
		CACert:        e.ca.Cert,
		Certificate:   cert,
		ServerName:    "127.0.0.1",
		MaxFrameBytes: 512 << 10,
	}, nodeID)
	if err != nil {
		t.Fatalf("dial %s: %v", nodeID, err)
	}
	t.Cleanup(func() { _ = c.Close() })
	return c
}

func (e *testEnv) subscribe(t *testing.T, c *Client, maxPending, maxAttempts int) *nervous.Subscription {
	t.Helper()
	sub, err := c.Subscribe(nervous.Subscription{
		MaxPending:  maxPending,
		MaxAttempts: maxAttempts,
	})
	if err != nil {
		t.Fatalf("subscribe: %v", err)
	}
	return sub
}

func testEnvelope(id, source string, seq uint64, visibility nervous.Visibility) *nervous.Envelope {
	return &nervous.Envelope{
		ID:              id,
		Schema:          nervous.EventSchema,
		Topic:           "cortex.objective.submitted",
		Kind:            "objective.submitted",
		Source:          source,
		SourceSeq:       seq,
		Contract:        "aift.event.objective.v1",
		ContractVersion: 1,
		Classification:  nervous.ClassificationVerified,
		Visibility:      visibility,
		OccurredAt:      time.Now().UTC(),
		Payload:         json.RawMessage(`{"ok":true}`),
	}
}

func TestCrossNodeLifecycleAndInterruption(t *testing.T) {
	env := newTestEnv(t)
	a := env.client(t, "node-a")
	b := env.client(t, "node-b")
	env.subscribe(t, a, 64, 3)
	env.subscribe(t, b, 64, 3)

	publishedA, err := a.Publish(testEnvelope("evt-a", "node-a", 1, nervous.VisibilityPublic))
	if err != nil {
		t.Fatalf("publish A: %v", err)
	}
	publishedB, err := b.Publish(testEnvelope("evt-b", "node-b", 1, nervous.VisibilityPublic))
	if err != nil {
		t.Fatalf("publish B: %v", err)
	}
	if publishedA.ID != "evt-a" || publishedB.ID != "evt-b" {
		t.Fatalf("unexpected stored envelopes: %s %s", publishedA.ID, publishedB.ID)
	}

	deliveries, err := a.Deliver(10)
	if err != nil || len(deliveries) != 2 {
		t.Fatalf("A deliveries = %d, %v", len(deliveries), err)
	}
	for _, d := range deliveries {
		if err := a.Ack(d.EventID); err != nil {
			t.Fatalf("ack A: %v", err)
		}
	}
	deliveries, err = b.Deliver(10)
	if err != nil || len(deliveries) != 2 {
		t.Fatalf("B deliveries = %d, %v", len(deliveries), err)
	}
	for _, d := range deliveries {
		if err := b.Ack(d.EventID); err != nil {
			t.Fatalf("ack B: %v", err)
		}
	}
	summary, err := env.server.Store().Summary(time.Now().UTC())
	if err != nil {
		t.Fatalf("summary: %v", err)
	}
	if summary.Events != 2 || summary.Pending != 0 || summary.DeadLetters != 0 {
		t.Fatalf("summary = %+v", summary)
	}

	// Interrupt A before acking a new event, reconnect, and prove at-least-once
	// redelivery with idempotent application.
	if err := a.Close(); err != nil {
		t.Fatalf("close A: %v", err)
	}
	a2 := env.client(t, "node-a")
	if _, err := a2.Publish(testEnvelope("evt-c", "node-a", 2, nervous.VisibilityPublic)); err != nil {
		t.Fatalf("publish C: %v", err)
	}
	first, err := a2.Deliver(10)
	if err != nil || len(first) != 1 || first[0].EventID != "evt-c" {
		t.Fatalf("first C delivery = %+v, %v", first, err)
	}
	// Simulate a crash before ack.
	if err := a2.Close(); err != nil {
		t.Fatalf("close A2: %v", err)
	}
	a3 := env.client(t, "node-a")
	redelivered, err := a3.Deliver(10)
	if err != nil || len(redelivered) != 1 || redelivered[0].EventID != "evt-c" {
		t.Fatalf("redelivered = %+v, %v", redelivered, err)
	}
	applied := map[string]bool{}
	effects := 0
	for _, d := range append(first, redelivered...) {
		if applied[d.EventID] {
			continue
		}
		applied[d.EventID] = true
		effects++
		if err := a3.Ack(d.EventID); err != nil {
			t.Fatalf("ack redelivered: %v", err)
		}
	}
	if effects != 1 {
		t.Fatalf("idempotent effects = %d, want 1", effects)
	}
	// B still has evt-c pending; drain and ack it.
	bDeliveries, err := b.Deliver(10)
	if err != nil {
		t.Fatalf("B deliver: %v", err)
	}
	for _, d := range bDeliveries {
		if err := b.Ack(d.EventID); err != nil {
			t.Fatalf("ack B C: %v", err)
		}
	}
	summary, err = env.server.Store().Summary(time.Now().UTC())
	if err != nil {
		t.Fatalf("summary: %v", err)
	}
	if summary.Pending != 0 || summary.DeadLetters != 0 {
		t.Fatalf("pending after recovery = %+v", summary)
	}
	if report := env.server.Store().Verify(); report.Status != "ok" {
		t.Fatalf("verify = %+v", report)
	}
}

func TestObservatorySharesTransportStore(t *testing.T) {
	env := newTestEnv(t)
	a := env.client(t, "node-a")
	env.subscribe(t, a, 64, 3)
	if _, err := a.Publish(testEnvelope("shared-1", "node-a", 1, nervous.VisibilityPublic)); err != nil {
		t.Fatalf("publish: %v", err)
	}
	// The Observatory must use the transport's already-open store, not open a
	// second exclusive handle.
	obs, err := obsapi.New(obsapi.Config{Store: env.server.Store(), OperatorToken: "op", Policy: time.Hour})
	if err != nil {
		t.Fatalf("observatory: %v", err)
	}
	ts := httptest.NewServer(obs.Handler())
	defer ts.Close()
	req, err := http.NewRequest(http.MethodGet, ts.URL+"/v1/observations?limit=10", nil)
	if err != nil {
		t.Fatalf("request: %v", err)
	}
	req.Header.Set("Authorization", "Bearer op")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("GET observations: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("observations status = %d, want 200", resp.StatusCode)
	}
	var body struct {
		Observations []struct {
			ID string `json:"id"`
		} `json:"observations"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
		t.Fatalf("decode: %v", err)
	}
	found := false
	for _, observation := range body.Observations {
		if observation.ID == "shared-1" {
			found = true
		}
	}
	if !found {
		t.Fatalf("shared store observation missing from Observatory")
	}
	// The transport remains writable while the Observatory is serving.
	if _, err := a.Publish(testEnvelope("shared-2", "node-a", 2, nervous.VisibilityPublic)); err != nil {
		t.Fatalf("publish after observatory attached: %v", err)
	}
}

func TestTransportScopedSubscriptions(t *testing.T) {
	env := newTestEnv(t)
	a := env.client(t, "node-a")
	b := env.client(t, "node-b")
	env.subscribe(t, a, 64, 3)
	if _, err := b.Subscribe(nervous.Subscription{
		MaxPending:   64,
		MaxAttempts:  3,
		Topics:       []string{"cortex.objective.*"},
		Visibilities: []nervous.Visibility{nervous.VisibilityPublic},
	}); err != nil {
		t.Fatalf("scoped subscribe: %v", err)
	}

	if _, err := a.Publish(testEnvelope("scope-1", "node-a", 1, nervous.VisibilityPublic)); err != nil {
		t.Fatalf("publish scope-1: %v", err)
	}
	// Scope-2 matches the topic but is private, so node-b must not receive it.
	if _, err := a.Publish(testEnvelope("scope-2", "node-a", 2, nervous.VisibilityPrivate)); err != nil {
		t.Fatalf("publish scope-2: %v", err)
	}
	// Scope-3 is public but outside the subscribed topic, so node-b must not receive it.
	scope3 := testEnvelope("scope-3", "node-a", 3, nervous.VisibilityPublic)
	scope3.Topic = "cortex.telemetry"
	if _, err := a.Publish(scope3); err != nil {
		t.Fatalf("publish scope-3: %v", err)
	}

	bDeliveries, err := b.Deliver(10)
	if err != nil {
		t.Fatalf("b deliver: %v", err)
	}
	if len(bDeliveries) != 1 || bDeliveries[0].EventID != "scope-1" {
		t.Fatalf("b received %+v, want only scope-1", bDeliveries)
	}
	aDeliveries, err := a.Deliver(10)
	if err != nil {
		t.Fatalf("a deliver: %v", err)
	}
	if len(aDeliveries) != 3 {
		t.Fatalf("a received %d deliveries, want 3", len(aDeliveries))
	}
	for _, id := range []string{"scope-1", "scope-2", "scope-3"} {
		if err := a.Ack(id); err != nil {
			t.Fatalf("ack %s: %v", id, err)
		}
	}
	if err := b.Ack("scope-1"); err != nil {
		t.Fatalf("ack b scope-1: %v", err)
	}
	summary, err := env.server.Store().Summary(time.Now().UTC())
	if err != nil {
		t.Fatalf("summary: %v", err)
	}
	if summary.Pending != 0 || summary.DeadLetters != 0 {
		t.Fatalf("summary = %+v, want no pending or dead letters", summary)
	}
}

func TestTransportRejectsOversizedFrame(t *testing.T) {
	env := newTestEnv(t)
	a := env.client(t, "node-a")
	big := testEnvelope("oversized", "node-a", 1, nervous.VisibilityPublic)
	big.Payload = json.RawMessage(`{"pad":"` + strings.Repeat("a", 600<<10) + `"}`)
	writeErr := writeFrame(a.writer, Frame{Type: publishFrame, Envelope: big, Seq: 2})
	if writeErr == nil {
		if err := a.writer.Flush(); err != nil {
			writeErr = err
		}
	}
	if writeErr == nil {
		// The server closes when the frame exceeds its bound; either the write
		// or the read fails, and never a successful application response.
		if _, err := readFrame(a.conn, 1<<20); err == nil {
			t.Fatalf("oversized frame was accepted")
		}
	}
}

func fetchJSON(t *testing.T, url string) map[string]any {
	t.Helper()
	req, err := http.NewRequest(http.MethodGet, url, nil)
	if err != nil {
		t.Fatalf("request %s: %v", url, err)
	}
	req.Header.Set("Authorization", "Bearer op")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("GET %s: %v", url, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET %s: status %d", url, resp.StatusCode)
	}
	var value map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&value); err != nil {
		t.Fatalf("decode %s: %v", url, err)
	}
	return value
}

func TestCrossNodeLifecycleScopedObservatory(t *testing.T) {
	env := newTestEnv(t)
	a := env.client(t, "node-a")
	b := env.client(t, "node-b")
	env.subscribe(t, a, 64, 3)
	if _, err := b.Subscribe(nervous.Subscription{
		MaxPending:   64,
		MaxAttempts:  3,
		Topics:       []string{"cortex.objective.*"},
		Visibilities: []nervous.Visibility{nervous.VisibilityPublic},
	}); err != nil {
		t.Fatalf("scoped subscribe: %v", err)
	}

	if _, err := a.Publish(testEnvelope("e2e-1", "node-a", 1, nervous.VisibilityPublic)); err != nil {
		t.Fatalf("publish e2e-1: %v", err)
	}
	if _, err := a.Publish(testEnvelope("e2e-2", "node-a", 2, nervous.VisibilityPrivate)); err != nil {
		t.Fatalf("publish e2e-2: %v", err)
	}
	if _, err := b.Publish(testEnvelope("e2e-3", "node-b", 1, nervous.VisibilityOrganization)); err != nil {
		t.Fatalf("publish e2e-3: %v", err)
	}

	bDeliveries, err := b.Deliver(10)
	if err != nil || len(bDeliveries) != 1 || bDeliveries[0].EventID != "e2e-1" {
		t.Fatalf("b deliveries = %+v, %v", bDeliveries, err)
	}
	if err := b.Ack("e2e-1"); err != nil {
		t.Fatalf("ack b e2e-1: %v", err)
	}
	aDeliveries, err := a.Deliver(10)
	if err != nil || len(aDeliveries) != 3 {
		t.Fatalf("a deliveries = %d, %v", len(aDeliveries), err)
	}
	for _, d := range aDeliveries {
		if err := a.Ack(d.EventID); err != nil {
			t.Fatalf("ack a %s: %v", d.EventID, err)
		}
	}
	if bDeliveries, err := b.Deliver(10); err != nil || len(bDeliveries) != 0 {
		t.Fatalf("b received out-of-scope deliveries: %+v, %v", bDeliveries, err)
	}

	// Interrupt A before acking a new event, reconnect, and prove at-least-once
	// redelivery with idempotent application.
	if err := a.Close(); err != nil {
		t.Fatalf("close a: %v", err)
	}
	a2 := env.client(t, "node-a")
	if _, err := a2.Publish(testEnvelope("e2e-4", "node-a", 3, nervous.VisibilityPublic)); err != nil {
		t.Fatalf("publish e2e-4: %v", err)
	}
	first, err := a2.Deliver(10)
	if err != nil || len(first) != 1 || first[0].EventID != "e2e-4" {
		t.Fatalf("first e2e-4 delivery = %+v, %v", first, err)
	}
	if err := a2.Close(); err != nil {
		t.Fatalf("close a2: %v", err)
	}
	a3 := env.client(t, "node-a")
	redelivered, err := a3.Deliver(10)
	if err != nil || len(redelivered) != 1 || redelivered[0].EventID != "e2e-4" {
		t.Fatalf("redelivered e2e-4 = %+v, %v", redelivered, err)
	}
	applied := map[string]bool{}
	for _, d := range append(first, redelivered...) {
		if applied[d.EventID] {
			continue
		}
		applied[d.EventID] = true
		if err := a3.Ack(d.EventID); err != nil {
			t.Fatalf("ack e2e-4: %v", err)
		}
	}
	if len(applied) != 1 {
		t.Fatalf("idempotent effects = %d, want 1", len(applied))
	}
	// The scoped subscriber also receives the public objective, then must drain it.
	if deliveries, err := b.Deliver(10); err != nil || len(deliveries) != 1 || deliveries[0].EventID != "e2e-4" {
		t.Fatalf("b deliveries = %+v, %v", deliveries, err)
	} else if err := b.Ack("e2e-4"); err != nil {
		t.Fatalf("ack b e2e-4: %v", err)
	}
	summary, err := env.server.Store().Summary(time.Now().UTC())
	if err != nil {
		t.Fatalf("summary: %v", err)
	}
	if summary.Pending != 0 || summary.DeadLetters != 0 || summary.Events != 4 {
		t.Fatalf("summary = %+v, want 4 events with no pending/dead", summary)
	}

	// The read-only Observatory exposes the same accepted facts: public tokens
	// only, operator identifiers retained.
	if err := env.server.Close(); err != nil {
		t.Fatalf("close transport server: %v", err)
	}
	obs, err := obsapi.New(obsapi.Config{StoreDir: env.storeDir, OperatorToken: "op", Policy: time.Hour})
	if err != nil {
		t.Fatalf("observatory: %v", err)
	}
	defer func() { _ = obs.Close() }()
	ts := httptest.NewServer(obs.Handler())
	defer ts.Close()

	public := fetchJSON(t, ts.URL+"/v1/public/observations?limit=100")
	publicObs := public["observations"].([]any)
	if len(publicObs) != 2 {
		t.Fatalf("public observations = %d, want 2 (e2e-1, e2e-4)", len(publicObs))
	}
	publicEncoded, _ := json.Marshal(public)
	for _, forbidden := range []string{"e2e-2", "e2e-3", "node-a", "node-b", "PRIVATE", "ORGANIZATION"} {
		if bytes.Contains(publicEncoded, []byte(forbidden)) {
			t.Fatalf("public projection leaked %q", forbidden)
		}
	}
	for _, raw := range publicObs {
		observation := raw.(map[string]any)
		if len(observation["id"].(string)) != 32 {
			t.Fatalf("public id %v is not a token", observation["id"])
		}
	}
	operator := fetchJSON(t, ts.URL+"/v1/observations?limit=100")
	operatorObs := operator["observations"].([]any)
	if len(operatorObs) != 4 {
		t.Fatalf("operator observations = %d, want 4", len(operatorObs))
	}
	operatorEncoded, _ := json.Marshal(operator)
	for _, required := range []string{"e2e-2", "e2e-3", "node-a", "node-b"} {
		if !bytes.Contains(operatorEncoded, []byte(required)) {
			t.Fatalf("operator projection missing %q", required)
		}
	}
	status := fetchJSON(t, ts.URL+"/v1/status")
	if status["verify"].(map[string]any)["status"] != "ok" {
		t.Fatalf("verify status = %v", status["verify"])
	}
}

func TestTransportRejectsWrongKey(t *testing.T) {
	env := newTestEnv(t)
	_, err := Dial(ClientConfig{
		Addr:        env.addr,
		CACert:      env.ca.Cert,
		Certificate: env.certs["node-a"],
		ServerName:  "127.0.0.1",
	}, "node-a")
	// Replace the private key with node-b's; the certificate and key must match.
	bad := env.certs["node-a"]
	bad.PrivateKey = env.keys["node-b"]
	_, err = Dial(ClientConfig{Addr: env.addr, CACert: env.ca.Cert, Certificate: bad, ServerName: "127.0.0.1"}, "node-a")
	if err == nil {
		t.Fatalf("dial with mismatched private key succeeded")
	}
}

func TestTransportRejectsRevokedNode(t *testing.T) {
	env := newTestEnv(t)
	if err := Revoke(env.revocationPath, certFor(t, env.certs["node-b"])); err != nil {
		t.Fatalf("revoke: %v", err)
	}
	if _, err := env.dial("node-b"); err == nil {
		t.Fatalf("dial with revoked certificate succeeded")
	}
	// Unrevoked nodes still work.
	env.client(t, "node-a")
}

func TestTransportRejectsForgedSource(t *testing.T) {
	env := newTestEnv(t)
	a := env.client(t, "node-a")
	env.subscribe(t, a, 64, 3)
	forged := testEnvelope("evt-forged", "node-b", 1, nervous.VisibilityPublic)
	if _, err := a.Publish(forged); err == nil {
		t.Fatalf("publish with forged source succeeded")
	}
}

func TestTransportRejectsUnauthorizedSubscription(t *testing.T) {
	env := newTestEnv(t)
	a := env.client(t, "node-a")
	// Send a subscribe frame for another node id directly; the server must reject.
	seq := uint64(2)
	if err := writeFrame(a.writer, Frame{Type: subscribeFrame, Subscription: &nervous.Subscription{ID: "node-c", MaxPending: 8, MaxAttempts: 2}, Seq: seq}); err != nil {
		t.Fatalf("write subscribe: %v", err)
	}
	if err := a.writer.Flush(); err != nil {
		t.Fatalf("flush: %v", err)
	}
	resp, err := readFrame(a.conn, 512<<10)
	if err != nil {
		t.Fatalf("read response: %v", err)
	}
	if resp.Type != errorFrame {
		t.Fatalf("expected error frame, got %q", resp.Type)
	}
}

func TestTransportRejectsReplayedFrame(t *testing.T) {
	env := newTestEnv(t)
	a := env.client(t, "node-a")
	// The hello consumed sequence 1; skip sequence 2 and present sequence 5.
	if err := writeFrame(a.writer, Frame{Type: "ping", Seq: 5}); err != nil {
		t.Fatalf("write replay: %v", err)
	}
	if err := a.writer.Flush(); err != nil {
		t.Fatalf("flush: %v", err)
	}
	resp, err := readFrame(a.conn, 512<<10)
	if err != nil {
		t.Fatalf("read replay response: %v", err)
	}
	if resp.Type != errorFrame {
		t.Fatalf("replayed frame was accepted (frame %q)", resp.Type)
	}
}

func TestTransportMailboxBackpressure(t *testing.T) {
	env := newTestEnv(t)
	a := env.client(t, "node-a")
	c := env.client(t, "node-c")
	env.subscribe(t, c, 1, 2) // node-c mailbox holds one delivery
	if _, err := a.Publish(testEnvelope("bp-1", "node-a", 1, nervous.VisibilityPublic)); err != nil {
		t.Fatalf("first publish: %v", err)
	}
	if _, err := a.Publish(testEnvelope("bp-2", "node-a", 2, nervous.VisibilityPublic)); err == nil {
		t.Fatalf("publish to full mailbox succeeded")
	}
}

func TestTransportDeadLetterReleasesMailboxCapacity(t *testing.T) {
	env := newTestEnv(t)
	a := env.client(t, "node-a")
	c := env.client(t, "node-c")
	env.subscribe(t, c, 1, 2) // one slot, two attempts, then dead-letter
	env.subscribe(t, a, 64, 3)

	if _, err := a.Publish(testEnvelope("nack-1", "node-a", 1, nervous.VisibilityPublic)); err != nil {
		t.Fatalf("publish: %v", err)
	}
	deliveries, err := c.Deliver(10)
	if err != nil || len(deliveries) != 1 || deliveries[0].EventID != "nack-1" {
		t.Fatalf("delivery = %+v, %v", deliveries, err)
	}
	if _, err := c.Nack("nack-1", "temporary failure"); err != nil {
		t.Fatalf("nack 1: %v", err)
	}
	// First nack requeues and must still hold the single slot.
	if _, err := a.Publish(testEnvelope("nack-2", "node-a", 2, nervous.VisibilityPublic)); err == nil {
		t.Fatalf("publish succeeded while a requeued delivery held mailbox capacity")
	}
	// A rejected publish must not consume the source sequence.
	if _, err := a.Publish(testEnvelope("nack-2", "node-a", 3, nervous.VisibilityPublic)); err == nil {
		t.Fatalf("publish with a skipped source sequence succeeded after a rejected publish")
	}
	if _, err := c.Nack("nack-1", "permanent failure"); err != nil {
		t.Fatalf("nack 2: %v", err)
	}
	// Dead-lettering is per subscriber: drain node-a's copy before resuming.
	if deliveries, err := a.Deliver(10); err != nil {
		t.Fatalf("a deliver after dead-letter: %v", err)
	} else {
		for _, d := range deliveries {
			if d.EventID == "nack-1" {
				if err := a.Ack("nack-1"); err != nil {
					t.Fatalf("ack a nack-1: %v", err)
				}
			}
		}
	}
	// Dead-lettering releases the slot; the producer resumes at sequence 2.
	if _, err := a.Publish(testEnvelope("nack-2", "node-a", 2, nervous.VisibilityPublic)); err != nil {
		t.Fatalf("publish after dead-letter: %v", err)
	}
	// Drain and ack both subscribers for nack-2 before sending the next event.
	if deliveries, err := c.Deliver(10); err != nil || len(deliveries) != 1 || deliveries[0].EventID != "nack-2" {
		t.Fatalf("c delivery after dead-letter = %+v, %v", deliveries, err)
	} else if err := c.Ack("nack-2"); err != nil {
		t.Fatalf("ack c: %v", err)
	}
	if deliveries, err := a.Deliver(10); err != nil {
		t.Fatalf("a deliver: %v", err)
	} else {
		for _, d := range deliveries {
			if d.EventID == "nack-2" {
				if err := a.Ack("nack-2"); err != nil {
					t.Fatalf("ack a: %v", err)
				}
			}
		}
	}
	if _, err := a.Publish(testEnvelope("nack-3", "node-a", 3, nervous.VisibilityPublic)); err != nil {
		t.Fatalf("publish after draining: %v", err)
	}
	summary, err := env.server.Store().Summary(time.Now().UTC())
	if err != nil {
		t.Fatalf("summary: %v", err)
	}
	if summary.DeadLetters != 1 || summary.Pending != 2 {
		t.Fatalf("summary = %+v, want one dead letter and two pending deliveries (nack-3 to node-a and node-c)", summary)
	}
}

func TestTransportRejectsSequenceGap(t *testing.T) {
	env := newTestEnv(t)
	a := env.client(t, "node-a")
	env.subscribe(t, a, 64, 3)
	if _, err := a.Publish(testEnvelope("gap-1", "node-a", 1, nervous.VisibilityPublic)); err != nil {
		t.Fatalf("first publish: %v", err)
	}
	if _, err := a.Publish(testEnvelope("gap-3", "node-a", 3, nervous.VisibilityPublic)); err == nil {
		t.Fatalf("sequence gap accepted over transport")
	}
}
