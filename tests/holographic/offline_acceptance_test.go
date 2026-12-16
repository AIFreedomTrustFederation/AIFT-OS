// Package holographic_test is the first executable slice of the Holographic
// Federation offline multi-node acceptance environment (ledger:
// docs/HOLOGRAPHIC-FEDERATION-LEDGER.md).
//
// It starts several independent "aift" node processes on loopback, each with
// its own durable nervous store, enrolled transport credential and revocation
// list, and proves, using only existing AIFT-OS primitives:
//
//	step 1  independent initialisation
//	step 2  mutually authorised trust (and its negative controls)
//	step 6  authenticated, durable event exchange with acknowledgement
//	        (PARTIAL: deliveries carry event identifiers, not content)
//	step 9  PARTIAL: content-digest equality of an event held by two stores
//	step 10 recovery after an abrupt node failure (SIGKILL)
//	step 11 revocation of a compromised node at both trust layers
//	step 12 PARTIAL: no credential or external service is used; network
//	        isolation is asserted only when AIFT_HOLO_REQUIRE_OFFLINE=1
//	        (scripts/holographic-offline-acceptance.sh runs it in an
//	        unprivileged network namespace with loopback only)
//
// Nothing here is simulated: every node is a real "aift transport serve"
// process and every assertion is made against real TLS sessions and real
// durable stores. The test harness itself plays each node's local client role
// with that node's own enrolled credential because AIFT-OS has no
// "aift transport dial" command yet; that gap is recorded in the ledger.
package holographic_test

import (
	"bufio"
	"crypto/ecdsa"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/AIFreedomTrustFederation/AIFT-OS/internal/nervous"
	"github.com/AIFreedomTrustFederation/AIFT-OS/internal/transport"
)

// stepResult is one line of the machine-readable acceptance receipt.
type stepResult struct {
	Step     int    `json:"step"`
	Name     string `json:"name"`
	Status   string `json:"status"` // proven | partial | not_proven
	Evidence string `json:"evidence"`
}

type receipt struct {
	Schema       string       `json:"schema"`
	GeneratedAt  string       `json:"generated_at"`
	GoVersion    string       `json:"go_version"`
	Nodes        []string     `json:"nodes"`
	OfflineCheck string       `json:"offline_check"`
	Steps        []stepResult `json:"steps"`
	NotClaimed   []string     `json:"not_claimed"`
}

type node struct {
	id       string
	dir      string
	store    string
	crlDir   string
	certPath string
	keyPath  string
	keyID    string
	cert     tls.Certificate
	leaf     *x509.Certificate
	srvCert  string
	srvKey   string
	addr     string
	proc     *exec.Cmd
	// seq tracks this node's next source sequence per target store.
	seq map[string]uint64
}

type harness struct {
	t     *testing.T
	bin   string
	root  string
	env   []string
	ca    *transport.CA
	caDir string
	nodes map[string]*node
}

// cleanEnv returns a minimal environment: no inherited tokens, credentials,
// proxies or cloud configuration reach the node processes.
func cleanEnv(home string) []string {
	return []string{
		"PATH=" + os.Getenv("PATH"),
		"HOME=" + home,
		"TMPDIR=" + home,
		"LANG=C",
	}
}

func buildAift(t *testing.T, out string) string {
	t.Helper()
	if prebuilt := os.Getenv("AIFT_HOLO_BIN"); prebuilt != "" {
		return prebuilt
	}
	bin := filepath.Join(out, "aift")
	cmd := exec.Command("go", "build", "-o", bin, "./cmd/aift")
	cmd.Dir = filepath.Join("..", "..")
	cmd.Env = append(os.Environ(), "CGO_ENABLED=0")
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("build aift: %v\n%s", err, output)
	}
	return bin
}

func (h *harness) run(args ...string) (map[string]any, string, error) {
	cmd := exec.Command(h.bin, args...)
	cmd.Env = h.env
	out, err := cmd.CombinedOutput()
	var parsed map[string]any
	_ = json.Unmarshal(out, &parsed)
	return parsed, string(out), err
}

func (h *harness) mustRun(args ...string) map[string]any {
	h.t.Helper()
	parsed, out, err := h.run(args...)
	if err != nil {
		h.t.Fatalf("aift %s: %v\n%s", strings.Join(args, " "), err, out)
	}
	return parsed
}

// initNode performs step 1 for one node: its own directory, an initialised
// empty durable store and an enrolled transport credential.
func (h *harness) initNode(id string) *node {
	h.t.Helper()
	n := &node{id: id, dir: filepath.Join(h.root, id), seq: map[string]uint64{}}
	n.store = filepath.Join(n.dir, "nervous")
	n.crlDir = filepath.Join(n.dir, "crl")
	status := h.mustRun("nervous", "--dir", n.store, "status")
	summary, _ := status["summary"].(map[string]any)
	if summary == nil {
		h.t.Fatalf("%s: store status has no summary: %v", id, status)
	}
	if nodes, _ := summary["nodes"].(float64); nodes != 0 {
		h.t.Fatalf("%s: fresh store already has %v nodes", id, nodes)
	}
	enrolled := h.mustRun("transport", "enroll", "--ca", h.caDir, "--node", id, "--out", filepath.Join(n.dir, "cred"), "--ttl", "1h")
	n.certPath, _ = enrolled["certificate"].(string)
	n.keyPath, _ = enrolled["key"].(string)
	n.keyID, _ = enrolled["key_id"].(string)
	if len(n.keyID) != 64 {
		h.t.Fatalf("%s: enrollment returned no key id: %v", id, enrolled)
	}
	cert, err := tls.LoadX509KeyPair(n.certPath, n.keyPath)
	if err != nil {
		h.t.Fatalf("%s: load enrolled credential: %v", id, err)
	}
	n.cert = cert
	n.leaf, err = x509.ParseCertificate(cert.Certificate[0])
	if err != nil {
		h.t.Fatal(err)
	}
	if got := transport.KeyIDForCertificate(n.leaf); got != n.keyID {
		h.t.Fatalf("%s: key id mismatch %s != %s", id, got, n.keyID)
	}
	// Server identity: a ServerAuth certificate whose DNS name is the node id,
	// so a dialing peer can pin which node it is talking to.
	key, srv, err := transport.CreateServerCert(h.ca, id, []net.IP{net.ParseIP("127.0.0.1")}, []string{id}, time.Hour)
	if err != nil {
		h.t.Fatal(err)
	}
	keyDER, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		h.t.Fatal(err)
	}
	n.srvCert = filepath.Join(n.dir, "cred", "server.crt")
	n.srvKey = filepath.Join(n.dir, "cred", "server.key")
	writePEM(h.t, n.srvCert, "CERTIFICATE", srv.Raw)
	writePEM(h.t, n.srvKey, "EC PRIVATE KEY", keyDER)
	h.nodes[id] = n
	return n
}

func writePEM(t *testing.T, path, kind string, der []byte) {
	t.Helper()
	if err := os.WriteFile(path, pem.EncodeToMemory(&pem.Block{Type: kind, Bytes: der}), 0o600); err != nil {
		t.Fatal(err)
	}
}

// authorize registers peer in owner's store (offline, before serving).
func (h *harness) authorize(owner, peer *node) {
	h.t.Helper()
	h.mustRun("nervous", "--dir", owner.store, "node", "register", "--id", peer.id, "--key-id", peer.keyID,
		"--capability", "transport=1.0.0=aift.transport.v1", "--capability", "nervous=1.0.0=aift.nervous.v1")
}

func (h *harness) start(n *node, withCRL bool) {
	h.t.Helper()
	args := []string{"transport", "serve", "--store", n.store, "--ca", h.caDir, "--cert", n.srvCert, "--key", n.srvKey, "--addr", "127.0.0.1:0"}
	if withCRL {
		args = append(args, "--crl", n.crlDir)
	}
	cmd := exec.Command(h.bin, args...)
	cmd.Env = h.env
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		h.t.Fatal(err)
	}
	cmd.Stderr = os.Stderr
	if err := cmd.Start(); err != nil {
		h.t.Fatal(err)
	}
	lines := make(chan string, 1)
	go func() {
		sc := bufio.NewScanner(stdout)
		var buf strings.Builder
		for sc.Scan() {
			buf.WriteString(sc.Text())
			var probe map[string]string
			if json.Unmarshal([]byte(buf.String()), &probe) == nil {
				lines <- buf.String()
				buf.Reset()
			}
		}
	}()
	select {
	case line := <-lines:
		var ready map[string]string
		_ = json.Unmarshal([]byte(line), &ready)
		if ready["status"] != "listening" || ready["addr"] == "" {
			h.t.Fatalf("%s: unexpected serve output %q", n.id, line)
		}
		n.addr = ready["addr"]
	case <-time.After(20 * time.Second):
		_ = cmd.Process.Kill()
		h.t.Fatalf("%s: serve did not report listening", n.id)
	}
	n.proc = cmd
}

func (h *harness) stop(n *node) {
	if n.proc == nil {
		return
	}
	_ = n.proc.Process.Signal(syscall.SIGTERM)
	done := make(chan struct{})
	go func() { _ = n.proc.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		_ = n.proc.Process.Kill()
		<-done
	}
	n.proc = nil
}

func (h *harness) crash(n *node) {
	h.t.Helper()
	if err := n.proc.Process.Kill(); err != nil { // SIGKILL: no graceful close
		h.t.Fatal(err)
	}
	_ = n.proc.Wait()
	n.proc = nil
}

// dial connects from -> to with from's enrolled credential, pinning to's
// server identity.
func (h *harness) dial(from, to *node) (*transport.Client, error) {
	return h.dialAs(from.id, from.cert, to.addr, to.id, h.ca.Cert)
}

func (h *harness) dialAs(id string, cert tls.Certificate, addr, serverName string, root *x509.Certificate) (*transport.Client, error) {
	return transport.Dial(transport.ClientConfig{Addr: addr, CACert: root, Certificate: cert, ServerName: serverName}, id)
}

func (h *harness) envelope(from, to *node, id, subject string) *nervous.Envelope {
	from.seq[to.id]++
	return &nervous.Envelope{
		ID:              id,
		Schema:          nervous.EventSchema,
		Topic:           "federation.message.direct",
		Kind:            "message.direct",
		Source:          from.id,
		SourceSeq:       from.seq[to.id],
		Subject:         subject,
		Contract:        "aift.federation.message.v1",
		ContractVersion: 1,
		Classification:  nervous.ClassificationVerified,
		Visibility:      nervous.VisibilityPrivate,
		OccurredAt:      time.Date(2026, 12, 15, 0, 0, 0, 0, time.UTC),
		Payload:         json.RawMessage(fmt.Sprintf(`{"from":%q,"to":%q,"body":"holographic acceptance"}`, from.id, to.id)),
	}
}

func (h *harness) publish(from, to *node, e *nervous.Envelope) {
	h.t.Helper()
	c, err := h.dial(from, to)
	if err != nil {
		h.t.Fatalf("%s -> %s dial: %v", from.id, to.id, err)
	}
	defer c.Close()
	stored, err := c.Publish(e)
	if err != nil {
		h.t.Fatalf("%s -> %s publish %s: %v", from.id, to.id, e.ID, err)
	}
	if stored.ID != e.ID || stored.Source != from.id {
		h.t.Fatalf("publish receipt mismatch: %+v", stored)
	}
}

// inbox makes n's own local client subscribe at n's own server.
func (h *harness) subscribeInbox(n *node) {
	h.t.Helper()
	c, err := h.dial(n, n)
	if err != nil {
		h.t.Fatalf("%s local dial: %v", n.id, err)
	}
	defer c.Close()
	if _, err := c.Subscribe(nervous.Subscription{MaxPending: 64, MaxAttempts: 5, Topics: []string{"federation.message.*"}}); err != nil {
		h.t.Fatalf("%s subscribe: %v", n.id, err)
	}
}

func (h *harness) drainInbox(n *node) []string {
	h.t.Helper()
	c, err := h.dial(n, n)
	if err != nil {
		h.t.Fatalf("%s local dial: %v", n.id, err)
	}
	defer c.Close()
	deliveries, err := c.Deliver(16)
	if err != nil {
		h.t.Fatalf("%s deliver: %v", n.id, err)
	}
	ids := []string{}
	for _, d := range deliveries {
		if err := c.Ack(d.EventID); err != nil {
			h.t.Fatalf("%s ack %s: %v", n.id, d.EventID, err)
		}
		ids = append(ids, d.EventID)
	}
	sort.Strings(ids)
	return ids
}

func expectRejected(t *testing.T, what string, err error, want string) string {
	t.Helper()
	if err == nil {
		t.Fatalf("%s: expected rejection, connection was accepted", what)
	}
	if want != "" && !strings.Contains(err.Error(), want) {
		t.Fatalf("%s: rejected with %q, want %q", what, err, want)
	}
	return err.Error()
}

func TestHolographicOfflineAcceptanceSlice(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX process signals required")
	}
	root := t.TempDir()
	h := &harness{t: t, root: root, nodes: map[string]*node{}}
	h.env = cleanEnv(root)
	h.bin = buildAift(t, root)
	rec := receipt{Schema: "aift.holographic.acceptance-slice.v1", GeneratedAt: time.Now().UTC().Format(time.RFC3339), GoVersion: runtime.Version()}
	add := func(step int, name, status, evidence string) {
		rec.Steps = append(rec.Steps, stepResult{Step: step, Name: name, Status: status, Evidence: evidence})
		t.Logf("step %d %s: %s — %s", step, name, status, evidence)
	}

	// Offline enforcement (step 12 precondition).
	rec.OfflineCheck = "not enforced (run scripts/holographic-offline-acceptance.sh for network-namespace isolation)"
	if os.Getenv("AIFT_HOLO_REQUIRE_OFFLINE") == "1" {
		if conn, err := net.DialTimeout("tcp", "1.1.1.1:443", 2*time.Second); err == nil {
			conn.Close()
			t.Fatal("AIFT_HOLO_REQUIRE_OFFLINE=1 but an external TCP connection succeeded")
		}
		if _, err := net.LookupHost("github.com"); err == nil {
			t.Fatal("AIFT_HOLO_REQUIRE_OFFLINE=1 but external DNS resolution succeeded")
		}
		rec.OfflineCheck = "enforced: external TCP to 1.1.1.1:443 and DNS for github.com both failed before the run"
	}

	// Genesis trust root (offline, local). A single shared CA is a known gap
	// against "no single master"; see ledger increment H3.
	h.caDir = filepath.Join(root, "genesis-ca")
	h.mustRun("transport", "ca", "--dir", h.caDir)
	ca, err := transport.LoadCA(h.caDir)
	if err != nil {
		t.Fatal(err)
	}
	h.ca = ca

	// Step 1: independent initialisation.
	ids := []string{"node-alpha", "node-beta", "node-gamma"}
	for _, id := range ids {
		h.initNode(id)
	}
	rec.Nodes = ids
	keyIDs := map[string]bool{}
	for _, n := range h.nodes {
		keyIDs[n.keyID] = true
	}
	if len(keyIDs) != len(ids) {
		t.Fatal("nodes do not have distinct keys")
	}
	add(1, "initialize independently", "proven", "3 nodes each initialised an empty durable nervous store (aift nervous status) and a distinct enrolled P-256 credential (aift transport enroll) in separate directories; no shared state besides the genesis CA certificate")

	// Step 2: mutually authorised trust. Each node authorises itself (local
	// client) and every peer, offline, in its own store.
	for _, owner := range h.nodes {
		for _, peer := range h.nodes {
			h.authorize(owner, peer)
		}
	}
	for _, n := range h.nodes {
		h.start(n, true)
	}
	defer func() {
		for _, n := range h.nodes {
			h.stop(n)
		}
	}()
	pairs := 0
	for _, from := range h.nodes {
		for _, to := range h.nodes {
			if from == to {
				continue
			}
			c, err := h.dial(from, to)
			if err != nil {
				t.Fatalf("mutual trust %s -> %s: %v", from.id, to.id, err)
			}
			c.Close()
			pairs++
		}
	}
	alpha, beta, gamma := h.nodes["node-alpha"], h.nodes["node-beta"], h.nodes["node-gamma"]
	// Negative control A: CA membership alone is not authorisation.
	delta := h.initNode("node-delta")
	_, errDelta := h.dial(delta, alpha)
	negA := expectRejected(t, "enrolled but unauthorised node-delta", errDelta, "unknown or revoked node")
	// Negative control B: a credential from a foreign CA is rejected in TLS.
	rogueDir := filepath.Join(root, "rogue-ca")
	h.mustRun("transport", "ca", "--dir", rogueDir)
	rogue, err := transport.LoadCA(rogueDir)
	if err != nil {
		t.Fatal(err)
	}
	roguePriv := alpha.cert.PrivateKey.(*ecdsa.PrivateKey) // same key, foreign issuer
	rogueLeaf, err := transport.EnrollKey(rogue, "node-beta", roguePriv, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	rogueCert := tls.Certificate{Certificate: [][]byte{rogueLeaf.Raw}, PrivateKey: roguePriv}
	if c, err := h.dialAs("node-beta", rogueCert, alpha.addr, alpha.id, h.ca.Cert); err == nil {
		c.Close()
		t.Fatal("foreign-CA credential was accepted")
	}
	// Negative control C: the dialer pins the peer's identity.
	if c, err := h.dialAs(beta.id, beta.cert, alpha.addr, "node-gamma", h.ca.Cert); err == nil {
		c.Close()
		t.Fatal("server identity was not pinned")
	}
	delete(h.nodes, "node-delta")
	add(2, "establish mutually authorized trust", "proven", fmt.Sprintf("%d/6 ordered mTLS (TLS 1.3) sessions accepted between peers that registered each other's key id; rejected: CA-enrolled but unregistered node (%q), foreign-CA credential (TLS handshake), wrong pinned server identity", pairs, negA))

	// Step 6: authenticated durable event exchange with acknowledgement.
	for _, n := range []*node{alpha, beta} {
		h.subscribeInbox(n)
	}
	m1 := h.envelope(alpha, beta, "msg-alpha-beta-1", beta.id)
	h.publish(alpha, beta, m1)
	m1local := *m1
	alpha.seq[alpha.id]++
	m1local.SourceSeq = alpha.seq[alpha.id]
	// alpha keeps its own copy as the sender log. The routing sequence differs
	// per store, so content digests (which exclude routing) are compared later.
	h.publish(alpha, alpha, &m1local)
	if got := h.drainInbox(beta); len(got) != 1 || got[0] != m1.ID {
		t.Fatalf("beta inbox = %v", got)
	}
	r1 := h.envelope(beta, alpha, "msg-beta-alpha-1", alpha.id)
	h.publish(beta, alpha, r1)
	gotAlpha := h.drainInbox(alpha)
	if !contains(gotAlpha, r1.ID) {
		t.Fatalf("alpha inbox = %v", gotAlpha)
	}
	// Source authentication: gamma cannot publish as alpha.
	spoof := h.envelope(alpha, beta, "msg-spoofed-1", beta.id)
	cg, err := h.dial(gamma, beta)
	if err != nil {
		t.Fatal(err)
	}
	_, spoofErr := cg.Publish(spoof)
	cg.Close()
	alpha.seq[beta.id]-- // the spoofed envelope consumed no real sequence
	expectRejected(t, "gamma publishing as alpha", spoofErr, "envelope source does not authenticate the connection")
	add(6, "exchange messages", "partial", "alpha->beta and beta->alpha events were published over mTLS, durably stored, delivered to the recipient's own subscription and acknowledged; spoofed source rejected. NOT proven: content-bearing delivery to a remote reader (transport deliveries carry event ids only; no fetch-by-id frame)")

	// Step 10: recovery after abrupt failure.
	m2 := h.envelope(alpha, beta, "msg-alpha-beta-2", beta.id)
	h.publish(alpha, beta, m2)
	h.crash(beta)
	if c, err := h.dial(alpha, beta); err == nil {
		c.Close()
		t.Fatal("dial to crashed beta succeeded")
	}
	// The rest of the federation keeps operating while beta is down.
	if c, err := h.dial(gamma, alpha); err != nil {
		t.Fatalf("gamma -> alpha during beta outage: %v", err)
	} else {
		c.Close()
	}
	h.start(beta, true)
	if got := h.drainInbox(beta); len(got) != 1 || got[0] != m2.ID {
		t.Fatalf("beta inbox after crash recovery = %v", got)
	}
	add(10, "recover after node failures", "proven", "beta was SIGKILLed holding an undelivered event; alpha<->gamma kept operating; beta restarted on the same store, its pending event survived and was delivered and acknowledged")

	// Step 11: revoke compromised authority.
	for _, holder := range []*node{alpha, beta} {
		h.mustRun("transport", "revoke", "--cert", gamma.certPath, "--crl", holder.crlDir)
	}
	_, errA := h.dial(gamma, alpha)
	crlA := expectRejected(t, "revoked gamma -> alpha", errA, "node certificate revoked")
	_, errB := h.dial(gamma, beta)
	expectRejected(t, "revoked gamma -> beta", errB, "node certificate revoked")
	if c, err := h.dial(alpha, beta); err != nil {
		t.Fatalf("alpha -> beta after revoking gamma: %v", err)
	} else {
		c.Close()
	}
	// Durable registry revocation: stop alpha, revoke gamma's enrolment in
	// alpha's store, restart WITHOUT the revocation list.
	h.stop(alpha)
	h.mustRun("nervous", "--dir", alpha.store, "node", "revoke", "--id", gamma.id)
	h.start(alpha, false)
	_, errReg := h.dial(gamma, alpha)
	regA := expectRejected(t, "registry-revoked gamma -> alpha (no CRL)", errReg, "unknown or revoked node")
	if c, err := h.dial(beta, alpha); err != nil {
		t.Fatalf("beta -> alpha after registry revocation: %v", err)
	} else {
		c.Close()
	}
	// gamma itself keeps operating independently.
	if c, err := h.dial(gamma, gamma); err != nil {
		t.Fatalf("gamma local operation: %v", err)
	} else {
		c.Close()
	}
	add(11, "revoke compromised authority", "proven", fmt.Sprintf("gamma's certificate revoked live on alpha and beta (%q) without restart; gamma's enrolment revoked durably in alpha's registry and still rejected with no revocation list (%q); alpha<->beta unaffected", crlA, regA))

	// Step 9 (partial): verify content integrity across stores offline.
	for _, n := range h.nodes {
		h.stop(n)
	}
	da := h.mustRun("nervous", "--dir", alpha.store, "digest", "--id", m1.ID)
	db := h.mustRun("nervous", "--dir", beta.store, "digest", "--id", m1.ID)
	if da["digest"] == nil || da["digest"] != db["digest"] {
		t.Fatalf("content digest mismatch: alpha %v beta %v", da, db)
	}
	for _, n := range []*node{alpha, beta, gamma} {
		v := h.mustRun("nervous", "--dir", n.store, "verify")
		if v["status"] != "ok" {
			t.Fatalf("%s store verify failed: %v", n.id, v)
		}
	}
	add(9, "replicate authorized artifacts", "partial", fmt.Sprintf("event %s has identical content digest %v in alpha's and beta's independent stores; all three stores pass aift nervous verify after crash/restart. NOT proven: artifact (blob) replication; VPS ops/storage replication is not yet wired to these nodes", m1.ID, da["digest"]))

	add(12, "continue operating when external services are unavailable", "partial", "all node processes ran with a minimal environment (no tokens, no cloud configuration) on loopback only; "+rec.OfflineCheck+". NOT proven: the full 12-step workflow offline (identity, inference, engineering coordination are not in this slice)")
	for _, s := range []struct {
		step int
		name string
		why  string
	}{
		{3, "create and authenticate an account", "Identity Center accounts are not reachable from these nodes yet (ULP-002 #243 / OAuth AS / FUIP #109 reconciliation pending)"},
		{4, "discover available services", "node registries are configured locally; no remote registry query or content-bearing announcement frame exists in internal/transport (PR #224 announcement fan-out is unmerged and Python-worker based)"},
		{5, "access authorized applications", "no application gateway is bound to node identity in this slice"},
		{7, "execute native AI inference", "no model runtime is attached to these nodes; AIFT-Runtime runtime/ai/models/aetherion.gguf is a Git LFS pointer to 2104932768 bytes of weights that this environment does not fetch or verify"},
		{8, "coordinate engineering work", "ULP-001/002 leases are not wired across nodes in this slice"},
	} {
		add(s.step, s.name, "not_proven", s.why)
	}
	sort.Slice(rec.Steps, func(i, j int) bool { return rec.Steps[i].Step < rec.Steps[j].Step })
	rec.NotClaimed = []string{
		"complete Federation independence",
		"production readiness of any component",
		"elimination of the single genesis CA (one offline trust root is used)",
	}
	if out := os.Getenv("AIFT_HOLO_RECEIPT"); out != "" {
		data, _ := json.MarshalIndent(rec, "", "  ")
		if err := os.WriteFile(out, append(data, '\n'), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

func contains(list []string, want string) bool {
	for _, v := range list {
		if v == want {
			return true
		}
	}
	return false
}
