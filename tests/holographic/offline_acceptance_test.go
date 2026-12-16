// Package holographic_test is the executable Holographic Federation offline
// multi-node acceptance environment (ledger: docs/HOLOGRAPHIC-FEDERATION-LEDGER.md).
//
// H2 slice. Every node is a real "aift" process and every node-to-node
// action goes through the "aift transport dial" command with that node's own
// credential; the test harness only writes envelope files, starts and kills
// processes, and checks outputs. There is no certificate authority: each node
// generates its own key locally ("aift transport keygen"), and trust is the
// exchange of public key ids, pinned in each node's nervous registry (server
// side) and on every dial (client side).
//
// Steps proven here: 1, 2, 4, 6, 9, 10, 11. Step 12 is partial: network
// isolation is asserted only when AIFT_HOLO_REQUIRE_OFFLINE=1
// (scripts/holographic-offline-acceptance.sh), and steps 3, 5, 7 and 8 are
// not part of this slice.
package holographic_test

import (
	"bufio"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"sort"
	"strings"
	"syscall"
	"testing"
	"time"
)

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
	Trust        string       `json:"trust"`
	Nodes        []string     `json:"nodes"`
	OfflineCheck string       `json:"offline_check"`
	Steps        []stepResult `json:"steps"`
	NotClaimed   []string     `json:"not_claimed"`
}

type capability struct {
	Name     string `json:"name"`
	Version  string `json:"version"`
	Contract string `json:"contract,omitempty"`
}

type node struct {
	id       string
	dir      string
	store    string
	crlDir   string
	certPath string
	keyPath  string
	keyID    string
	caps     []string // name=version=contract
	addr     string
	proc     *exec.Cmd
	seq      map[string]uint64 // next source sequence per target store
}

type harness struct {
	t     *testing.T
	bin   string
	root  string
	env   []string
	nodes map[string]*node
	files int
}

func cleanEnv(home string) []string {
	return []string{"PATH=" + os.Getenv("PATH"), "HOME=" + home, "TMPDIR=" + home, "LANG=C"}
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

// dial runs one "aift transport dial" session from -> to, pinning to's key.
func (h *harness) dial(from, to *node, action string, args ...string) (map[string]any, string, error) {
	return h.dialPinned(from, to.addr, to.keyID, action, args...)
}

func (h *harness) dialPinned(from *node, addr, pin, action string, args ...string) (map[string]any, string, error) {
	full := append([]string{"transport", "dial", "--addr", addr, "--node", from.id, "--cert", from.certPath, "--key", from.keyPath, "--peer-key-id", pin, action}, args...)
	return h.run(full...)
}

func (h *harness) mustDial(from, to *node, action string, args ...string) map[string]any {
	h.t.Helper()
	parsed, out, err := h.dial(from, to, action, args...)
	if err != nil {
		h.t.Fatalf("%s -> %s %s: %v\n%s", from.id, to.id, action, err, out)
	}
	return parsed
}

func expectRejected(t *testing.T, what string, out string, err error, want string) string {
	t.Helper()
	if err == nil {
		t.Fatalf("%s: expected rejection, got success: %s", what, out)
	}
	if want != "" && !strings.Contains(out, want) {
		t.Fatalf("%s: rejected with %q, want %q", what, strings.TrimSpace(out), want)
	}
	return strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(out), "command failed: "))
}

// initNode is step 1: own directory, initialised empty store, and a key
// generated locally by the node itself.
func (h *harness) initNode(id string, caps ...string) *node {
	h.t.Helper()
	n := &node{id: id, dir: filepath.Join(h.root, id), seq: map[string]uint64{}, caps: caps}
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
	gen := h.mustRun("transport", "keygen", "--node", id, "--out", filepath.Join(n.dir, "cred"), "--ttl", "1h")
	n.certPath, _ = gen["certificate"].(string)
	n.keyPath, _ = gen["key"].(string)
	n.keyID, _ = gen["key_id"].(string)
	if len(n.keyID) != 64 || gen["trust"] != "pinned" {
		h.t.Fatalf("%s: keygen output %v", id, gen)
	}
	info, err := os.Stat(n.keyPath)
	if err != nil || info.Mode().Perm() != 0o600 || !strings.HasPrefix(n.keyPath, n.dir+string(os.PathSeparator)) {
		h.t.Fatalf("%s: private key not node-local 0600: %v %v", id, info, err)
	}
	return n
}

func (h *harness) authorize(owner, peer *node) {
	h.t.Helper()
	args := []string{"nervous", "--dir", owner.store, "node", "register", "--id", peer.id, "--key-id", peer.keyID}
	for _, c := range peer.caps {
		args = append(args, "--capability", c)
	}
	h.mustRun(args...)
}

// registry returns owner's registry entry for id (read offline).
func (h *harness) registry(owner *node) map[string]map[string]any {
	h.t.Helper()
	cmd := exec.Command(h.bin, "nervous", "--dir", owner.store, "node", "list")
	cmd.Env = h.env
	out, err := cmd.Output()
	if err != nil {
		h.t.Fatalf("node list: %v", err)
	}
	var list []map[string]any
	if err := json.Unmarshal(out, &list); err != nil {
		h.t.Fatalf("node list decode: %v\n%s", err, out)
	}
	byID := map[string]map[string]any{}
	for _, entry := range list {
		id, _ := entry["id"].(string)
		byID[id] = entry
	}
	return byID
}

func (h *harness) start(n *node, withCRL bool) {
	h.t.Helper()
	args := []string{"transport", "serve", "--trust", "pinned", "--store", n.store, "--cert", n.certPath, "--key", n.keyPath, "--addr", "127.0.0.1:0"}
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
	ready := make(chan map[string]string, 1)
	go func() {
		sc := bufio.NewScanner(stdout)
		var buf strings.Builder
		for sc.Scan() {
			buf.WriteString(sc.Text())
			var probe map[string]string
			if json.Unmarshal([]byte(buf.String()), &probe) == nil {
				ready <- probe
				buf.Reset()
			}
		}
	}()
	select {
	case r := <-ready:
		if r["status"] != "listening" || r["addr"] == "" || r["trust"] != "pinned" {
			h.t.Fatalf("%s: unexpected serve output %v", n.id, r)
		}
		n.addr = r["addr"]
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
	if err := n.proc.Process.Kill(); err != nil {
		h.t.Fatal(err)
	}
	_ = n.proc.Wait()
	n.proc = nil
}

// envelopeFile writes an envelope from -> target store and returns its path.
func (h *harness) envelopeFile(from, target *node, id, topic, kind, contract, visibility, subject string, payload any) (string, map[string]any) {
	h.t.Helper()
	from.seq[target.id]++
	raw, err := json.Marshal(payload)
	if err != nil {
		h.t.Fatal(err)
	}
	env := map[string]any{
		"id": id, "schema": "aift.federation.event.v1", "topic": topic, "kind": kind, "source": from.id,
		"source_seq": from.seq[target.id], "contract": contract, "contract_version": 1, "classification": "verified",
		"visibility": visibility, "occurred_at": "2026-12-15T00:00:00Z", "payload": json.RawMessage(raw),
	}
	if subject != "" {
		env["subject"] = subject
	}
	h.files++
	path := filepath.Join(h.root, fmt.Sprintf("envelope-%03d.json", h.files))
	data, _ := json.Marshal(env)
	if err := os.WriteFile(path, data, 0o600); err != nil {
		h.t.Fatal(err)
	}
	return path, env
}

func received(t *testing.T, out map[string]any) []map[string]any {
	t.Helper()
	list, _ := out["received"].([]any)
	res := []map[string]any{}
	for _, item := range list {
		m, _ := item.(map[string]any)
		if m["digest_verified"] != true || len(fmt.Sprint(m["digest"])) != 64 {
			t.Fatalf("received item without verified digest: %v", m)
		}
		res = append(res, m)
	}
	return res
}

func payloadOf(t *testing.T, item map[string]any) map[string]any {
	t.Helper()
	env, _ := item["envelope"].(map[string]any)
	p, _ := env["payload"].(map[string]any)
	if p == nil {
		t.Fatalf("no payload in %v", item)
	}
	return p
}

func TestHolographicOfflineAcceptanceSlice(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX process signals required")
	}
	root := t.TempDir()
	h := &harness{t: t, root: root, nodes: map[string]*node{}}
	h.env = cleanEnv(root)
	h.bin = buildAift(t, root)
	rec := receipt{Schema: "aift.holographic.acceptance-slice.v2", GeneratedAt: time.Now().UTC().Format(time.RFC3339), GoVersion: runtime.Version(), Trust: "pinned node-local identities; no certificate authority"}
	add := func(step int, name, status, evidence string) {
		rec.Steps = append(rec.Steps, stepResult{Step: step, Name: name, Status: status, Evidence: evidence})
		t.Logf("step %d %s: %s — %s", step, name, status, evidence)
	}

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

	// Step 1: independent initialisation with node-local keys.
	alpha := h.initNode("node-alpha", "transport=1.0.0=aift.transport.v1", "nervous=1.0.0=aift.nervous.v1", "storage=1.0.0=aift.artifact.v1")
	beta := h.initNode("node-beta", "transport=1.0.0=aift.transport.v1", "nervous=1.0.0=aift.nervous.v1", "compute=1.0.0=aift.compute.v1")
	gamma := h.initNode("node-gamma", "transport=1.0.0=aift.transport.v1", "nervous=1.0.0=aift.nervous.v1", "publishing=1.0.0=aift.publishing.v1")
	all := []*node{alpha, beta, gamma}
	for _, n := range all {
		h.nodes[n.id] = n
	}
	rec.Nodes = []string{alpha.id, beta.id, gamma.id}
	if alpha.keyID == beta.keyID || beta.keyID == gamma.keyID || alpha.keyID == gamma.keyID {
		t.Fatal("nodes do not have distinct keys")
	}
	if matches, _ := filepath.Glob(filepath.Join(root, "*", "*", "ca.key")); len(matches) != 0 {
		t.Fatalf("unexpected CA key material: %v", matches)
	}
	add(1, "initialize independently", "proven", "3 nodes each initialised an empty durable store (aift nervous status) and generated their own P-256 key locally (aift transport keygen, key file 0600 inside the node directory); no certificate authority and no shared private material exist")

	// Step 2: mutual trust = exchange public key ids and pin them.
	for _, owner := range all {
		for _, peer := range all {
			h.authorize(owner, peer)
		}
	}
	registries := map[string]map[string]map[string]any{}
	for _, n := range all {
		registries[n.id] = h.registry(n)
	}
	for _, n := range all {
		h.start(n, true)
	}
	defer func() {
		for _, n := range h.nodes {
			h.stop(n)
		}
	}()
	pairs := 0
	for _, from := range all {
		for _, to := range all {
			if from == to {
				continue
			}
			h.mustDial(from, to, "hello")
			pairs++
		}
	}
	delta := h.initNode("node-delta", "transport=1.0.0=aift.transport.v1")
	_, outD, errD := h.dial(delta, alpha, "hello")
	negA := expectRejected(t, "self-keyed but unregistered node-delta", outD, errD, "unknown or revoked node")
	// A fresh key generated for beta's node id elsewhere (an impostor).
	impGen := h.mustRun("transport", "keygen", "--node", "node-beta", "--out", filepath.Join(root, "impostor"), "--ttl", "1h")
	imp := &node{id: "node-beta", certPath: impGen["certificate"].(string), keyPath: impGen["key"].(string)}
	_, outI, errI := h.dial(imp, alpha, "hello")
	negB := expectRejected(t, "fresh key impersonating node-beta", outI, errI, "certificate key does not match enrolled node key")
	_, outP, errP := h.dialPinned(beta, alpha.addr, gamma.keyID, "hello")
	negC := expectRejected(t, "beta dialing alpha with gamma's pin", outP, errP, "does not match pinned key id")
	add(2, "establish mutually authorized trust", "proven", fmt.Sprintf("%d/6 ordered TLS 1.3 sessions via aift transport dial, each side pinning the other's exchanged key id; rejected: unregistered self-keyed node (%q), impersonating key for a registered id (%q), wrong server pin (%q)", pairs, negA, negB, negC))

	// Subscriptions (scoped, least privilege).
	h.mustDial(alpha, alpha, "subscribe", "--topic", "federation.message.*")
	h.mustDial(beta, beta, "subscribe", "--topic", "federation.message.*")
	h.mustDial(gamma, alpha, "subscribe", "--topic", "federation.node.*", "--visibility", "organization")
	h.mustDial(beta, alpha, "subscribe", "--topic", "federation.artifact.*", "--visibility", "organization")

	// Step 4: discover services. beta announces its registry record and live
	// endpoint to alpha; gamma, whose only seed is alpha, discovers beta.
	betaSelf := registries[beta.id][beta.id]
	annPath, _ := h.envelopeFile(beta, alpha, "ann-node-beta-1", "federation.node.announced", "node.announced", "aift.federation.node-announcement.v1", "organization", beta.id, map[string]any{
		"node_id": beta.id, "endpoint": beta.addr, "key_id": betaSelf["key_id"], "capabilities": betaSelf["capabilities"],
	})
	h.mustDial(beta, alpha, "publish", "--envelope", annPath)
	gotAnn := received(t, h.mustDial(gamma, alpha, "receive", "--ack"))
	if len(gotAnn) != 1 || gotAnn[0]["event_id"] != "ann-node-beta-1" {
		t.Fatalf("gamma discovery = %v", gotAnn)
	}
	ann := payloadOf(t, gotAnn[0])
	gammaView := registries[gamma.id][beta.id]
	if ann["key_id"] != gammaView["key_id"] || !reflect.DeepEqual(ann["capabilities"], gammaView["capabilities"]) {
		t.Fatalf("announcement does not match gamma's registry entry for beta: %v vs %v", ann, gammaView)
	}
	hasCompute := false
	for _, c := range ann["capabilities"].([]any) {
		if c.(map[string]any)["name"] == "compute" {
			hasCompute = true
		}
	}
	endpoint, _ := ann["endpoint"].(string)
	if !hasCompute || endpoint == "" {
		t.Fatalf("no compute service discovered: %v", ann)
	}
	if _, out, err := h.dialPinned(gamma, endpoint, fmt.Sprint(gammaView["key_id"]), "hello"); err != nil {
		t.Fatalf("gamma -> discovered beta endpoint: %v %s", err, out)
	}
	_, outNR, errNR := h.dial(beta, alpha, "fetch", "--id", "ann-node-beta-1")
	expectRejected(t, "beta fetching an announcement not routed to it", outNR, errNR, "not authorized")
	add(4, "discover available services", "proven", "gamma (seeded only with alpha) received beta's announcement relayed by alpha, fetched its content with a verified digest, matched the announced key id and capabilities against its own existing node-registry entry for beta, and opened a pinned session to the discovered endpoint offering compute=1.0.0; an announcement not routed to a node is refused to it")

	// Step 6: message exchange with content, integrity and audience binding.
	m1Path, m1 := h.envelopeFile(alpha, beta, "msg-alpha-beta-1", "federation.message.direct", "message.direct", "aift.federation.message.v1", "private", beta.id, map[string]any{"from": alpha.id, "to": beta.id, "body": "One Living Genome. Many sovereign nodes."})
	pub := h.mustDial(alpha, beta, "publish", "--envelope", m1Path)
	gotB := received(t, h.mustDial(beta, beta, "receive", "--ack"))
	if len(gotB) != 1 || gotB[0]["event_id"] != m1["id"] || payloadOf(t, gotB[0])["body"] != "One Living Genome. Many sovereign nodes." {
		t.Fatalf("beta inbox = %v", gotB)
	}
	if gotB[0]["digest"] != pub["digest"] {
		t.Fatalf("receiver digest %v != sender digest %v", gotB[0]["digest"], pub["digest"])
	}
	// Replay: the identical envelope is idempotent and creates no new delivery;
	// the same id with different content is refused.
	h.mustDial(alpha, beta, "publish", "--envelope", m1Path)
	if again := received(t, h.mustDial(beta, beta, "receive", "--ack")); len(again) != 0 {
		t.Fatalf("replayed envelope was delivered again: %v", again)
	}
	alpha.seq[beta.id]-- // reuse sequence 1 for the conflicting replay
	conflictPath, _ := h.envelopeFile(alpha, beta, "msg-alpha-beta-1", "federation.message.direct", "message.direct", "aift.federation.message.v1", "private", beta.id, map[string]any{"body": "tampered"})
	_, outC, errC := h.dial(alpha, beta, "publish", "--envelope", conflictPath)
	expectRejected(t, "same id with different content", outC, errC, "already exists with different content")
	// Audience binding: gamma holds no subscription at beta.
	_, outG, errG := h.dial(gamma, beta, "fetch", "--id", "msg-alpha-beta-1")
	expectRejected(t, "gamma reading beta's message", outG, errG, "unknown subscriber")
	r1Path, _ := h.envelopeFile(beta, alpha, "msg-beta-alpha-1", "federation.message.direct", "message.direct", "aift.federation.message.v1", "private", alpha.id, map[string]any{"from": beta.id, "to": alpha.id, "body": "ALO'ha"})
	h.mustDial(beta, alpha, "publish", "--envelope", r1Path)
	gotA := received(t, h.mustDial(alpha, alpha, "receive", "--ack"))
	if len(gotA) != 1 || payloadOf(t, gotA[0])["body"] != "ALO'ha" {
		t.Fatalf("alpha inbox = %v", gotA)
	}
	add(6, "exchange messages", "proven", "alpha->beta and beta->alpha messages were published and their content received by the addressed node via aift transport dial receive, with the receiver recomputing the content digest (equal to the sender's publish digest) before acknowledging; replay of the identical envelope produced no second delivery, a conflicting envelope with the same id was refused, and a non-recipient was refused the content")

	// Step 9: authorized artifact replication with receiver-side digest checks.
	artifact, err := os.ReadFile(filepath.Join("..", "..", "docs", "HOLOGRAPHIC-FEDERATION-LEDGER.md"))
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(artifact)
	artifactSHA := hex.EncodeToString(sum[:])
	artPath, _ := h.envelopeFile(alpha, alpha, "artifact-ledger-1", "federation.artifact.replicated", "artifact.replicated", "aift.federation.artifact.v1", "organization", "", map[string]any{
		"name": "HOLOGRAPHIC-FEDERATION-LEDGER.md", "media_type": "text/markdown", "size": len(artifact), "sha256": artifactSHA, "content_base64": base64.StdEncoding.EncodeToString(artifact),
	})
	h.mustDial(alpha, alpha, "publish", "--envelope", artPath)
	privPath, _ := h.envelopeFile(alpha, alpha, "artifact-private-1", "federation.artifact.replicated", "artifact.replicated", "aift.federation.artifact.v1", "private", "", map[string]any{
		"name": "private-note.txt", "sha256": "0000000000000000000000000000000000000000000000000000000000000000", "content_base64": base64.StdEncoding.EncodeToString([]byte("private to alpha")),
	})
	h.mustDial(alpha, alpha, "publish", "--envelope", privPath)
	gotArt := received(t, h.mustDial(beta, alpha, "receive", "--ack"))
	if len(gotArt) != 1 || gotArt[0]["event_id"] != "artifact-ledger-1" {
		t.Fatalf("beta artifact replication = %v (private artifact must not be routed)", gotArt)
	}
	ap := payloadOf(t, gotArt[0])
	content, err := base64.StdEncoding.DecodeString(fmt.Sprint(ap["content_base64"]))
	if err != nil {
		t.Fatal(err)
	}
	rsum := sha256.Sum256(content)
	if hex.EncodeToString(rsum[:]) != artifactSHA || ap["sha256"] != artifactSHA || len(content) != len(artifact) {
		t.Fatal("replicated artifact digest mismatch on receiver")
	}
	replica := filepath.Join(beta.dir, "artifacts", "HOLOGRAPHIC-FEDERATION-LEDGER.md")
	if err := os.MkdirAll(filepath.Dir(replica), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(replica, content, 0o600); err != nil {
		t.Fatal(err)
	}
	_, outPA, errPA := h.dial(beta, alpha, "fetch", "--id", "artifact-private-1")
	expectRejected(t, "beta fetching alpha's private artifact", outPA, errPA, "not authorized")
	_, outGA, errGA := h.dial(gamma, alpha, "fetch", "--id", "artifact-ledger-1")
	expectRejected(t, "gamma fetching an artifact it is not subscribed to", outGA, errGA, "not authorized")
	add(9, "replicate authorized artifacts", "proven", fmt.Sprintf("beta pulled the organization-visibility artifact HOLOGRAPHIC-FEDERATION-LEDGER.md (%d bytes) from alpha; transport content digest verified by beta, then the artifact SHA-256 %s recomputed by beta over the decoded bytes before writing its replica; alpha's private artifact was never routed to beta and both it and the artifact were refused to nodes outside their audience", len(artifact), artifactSHA[:16]))

	// Step 10: recovery after abrupt failure, with content surviving.
	m2Path, _ := h.envelopeFile(alpha, beta, "msg-alpha-beta-2", "federation.message.direct", "message.direct", "aift.federation.message.v1", "private", beta.id, map[string]any{"body": "survives a crash"})
	h.mustDial(alpha, beta, "publish", "--envelope", m2Path)
	h.crash(beta)
	if _, _, err := h.dial(alpha, beta, "hello"); err == nil {
		t.Fatal("dial to crashed beta succeeded")
	}
	h.mustDial(gamma, alpha, "hello")
	h.start(beta, true)
	gotR := received(t, h.mustDial(beta, beta, "receive", "--ack"))
	if len(gotR) != 1 || payloadOf(t, gotR[0])["body"] != "survives a crash" {
		t.Fatalf("beta inbox after crash = %v", gotR)
	}
	add(10, "recover after node failures", "proven", "beta was SIGKILLed holding an undelivered message; alpha<->gamma kept operating; beta restarted on the same store with the same node-local key and received the message content with a verified digest")

	// Step 11: revoke a compromised node at both layers.
	for _, holder := range []*node{alpha, beta} {
		h.mustRun("transport", "revoke", "--cert", gamma.certPath, "--crl", holder.crlDir)
	}
	_, outRA, errRA := h.dial(gamma, alpha, "hello")
	crlA := expectRejected(t, "revoked gamma -> alpha", outRA, errRA, "node certificate revoked")
	_, outRB, errRB := h.dial(gamma, beta, "hello")
	expectRejected(t, "revoked gamma -> beta", outRB, errRB, "node certificate revoked")
	h.mustDial(alpha, beta, "hello")
	h.stop(alpha)
	h.mustRun("nervous", "--dir", alpha.store, "node", "revoke", "--id", gamma.id)
	h.start(alpha, false)
	_, outReg, errReg := h.dial(gamma, alpha, "hello")
	regA := expectRejected(t, "registry-revoked gamma -> alpha (no CRL)", outReg, errReg, "unknown or revoked node")
	h.mustDial(beta, alpha, "hello")
	h.mustDial(gamma, gamma, "hello")
	add(11, "revoke compromised authority", "proven", fmt.Sprintf("gamma's certificate revoked live on alpha and beta (%q); gamma's registry entry revoked durably on alpha and still refused with no revocation list (%q); alpha<->beta unaffected and gamma keeps operating locally", crlA, regA))

	for _, n := range h.nodes {
		h.stop(n)
	}
	for _, n := range all {
		v := h.mustRun("nervous", "--dir", n.store, "verify")
		if v["status"] != "ok" {
			t.Fatalf("%s store verify failed: %v", n.id, v)
		}
	}
	add(12, "continue operating when external services are unavailable", "partial", "all node processes ran with a minimal environment (no tokens, no cloud configuration), loopback only, no certificate authority; all stores pass aift nervous verify afterwards; "+rec.OfflineCheck+". NOT proven: the full 12-step workflow offline")
	for _, s := range []struct {
		step int
		name string
		why  string
	}{
		{3, "create and authenticate an account", "Identity Center accounts are not reachable from these nodes (issuer decision pending: AIFT-OS #244 vs www #109)"},
		{5, "access authorized applications", "no application gateway is bound to node identity in this slice"},
		{7, "execute native AI inference", "no model runtime is attached; AIFT-Runtime aetherion.gguf is a Git LFS pointer to weights this environment does not fetch or verify"},
		{8, "coordinate engineering work", "ULP-001/002 leases are not wired across nodes in this slice"},
	} {
		add(s.step, s.name, "not_proven", s.why)
	}
	sort.Slice(rec.Steps, func(i, j int) bool { return rec.Steps[i].Step < rec.Steps[j].Step })
	rec.NotClaimed = []string{
		"complete Federation independence",
		"production readiness of any component",
		"automated trust bootstrap: key ids are exchanged by the operator (here, the harness) out of band",
	}
	if out := os.Getenv("AIFT_HOLO_RECEIPT"); out != "" {
		data, _ := json.MarshalIndent(rec, "", "  ")
		if err := os.WriteFile(out, append(data, '\n'), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}
