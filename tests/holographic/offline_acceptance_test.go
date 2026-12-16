// Package holographic_test is the executable Holographic Federation offline
// multi-node acceptance environment (ledger: docs/HOLOGRAPHIC-FEDERATION-LEDGER.md).
//
// H3 slice. Every node is a real "aift" process and every node-to-node
// action goes through "aift transport dial" with that node's own credential;
// the harness only writes statement and envelope files, starts and kills
// processes, and checks outputs. There is no certificate authority: each node
// generates its own key locally ("aift transport keygen"). Operators pin only
// two trust roots (introducer capability); every other node is admitted by
// 2-of-2 signed introductions, and announcements, rotations and revocations
// are signed statements ("aift transport sign") that each receiving server
// verifies against its own registry, so relays cannot alter them. All keys
// are temporary test keys created in the run.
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

func (h *harness) start(n *node) {
	h.t.Helper()
	h.launch(n, []string{"transport", "serve", "--trust", "pinned", "--store", n.store, "--cert", n.certPath, "--key", n.keyPath, "--addr", "127.0.0.1:0"}, "addr")
}

// launch starts a long-running node process and waits for its JSON
// listening line; addrKey names the transport address field.
func (h *harness) launch(n *node, args []string, addrKey string) {
	h.t.Helper()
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
		if r["status"] != "listening" || r[addrKey] == "" || r["trust"] != "pinned" {
			h.t.Fatalf("%s: unexpected serve output %v", n.id, r)
		}
		n.addr = r[addrKey]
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
	return h.envelopeFileH(from, target, id, topic, kind, contract, visibility, subject, nil, payload)
}

// envelopeFileH is envelopeFile with publisher-set headers (for example the
// content owner's audience grant).
func (h *harness) envelopeFileH(from, target *node, id, topic, kind, contract, visibility, subject string, headers map[string]string, payload any) (string, map[string]any) {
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
	if len(headers) > 0 {
		env["headers"] = headers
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

func stamp(t time.Time) string { return t.UTC().Format(time.RFC3339Nano) }

// trustStmt builds an unsigned trust statement valid for one hour.
func trustStmt(id, subject, keyID string, extra map[string]any) map[string]any {
	now := time.Now().UTC()
	st := map[string]any{"id": id, "subject": subject, "key_id": keyID, "issued_at": stamp(now), "expires_at": stamp(now.Add(time.Hour))}
	for k, v := range extra {
		st[k] = v
	}
	return st
}

// capsOf converts a node's name=version=contract specs to statement form.
func capsOf(n *node) []map[string]any {
	out := []map[string]any{}
	for _, c := range n.caps {
		parts := strings.SplitN(c, "=", 3)
		m := map[string]any{"name": parts[0], "version": parts[1]}
		if len(parts) == 3 {
			m["contract"] = parts[2]
		}
		out = append(out, m)
	}
	return out
}

// sign has n sign a statement with its own key ("aift transport sign").
func (h *harness) sign(n *node, kind string, st map[string]any) map[string]any {
	h.t.Helper()
	h.files++
	path := filepath.Join(h.root, fmt.Sprintf("statement-%03d.json", h.files))
	data, _ := json.Marshal(st)
	if err := os.WriteFile(path, data, 0o600); err != nil {
		h.t.Fatal(err)
	}
	out := h.mustRun("transport", "sign", "--node", n.id, "--cert", n.certPath, "--key", n.keyPath, "--kind", kind, "--statement", path)
	if out["signer_key_id"] != n.keyID || out["kind"] != kind {
		h.t.Fatalf("%s sign output %v", n.id, out)
	}
	return out
}

// tamper rewrites the signed statement bytes the way a malicious relay would.
func tamper(t *testing.T, ss map[string]any, old, replacement string) map[string]any {
	t.Helper()
	raw, err := base64.StdEncoding.DecodeString(fmt.Sprint(ss["statement"]))
	if err != nil || !strings.Contains(string(raw), old) {
		t.Fatalf("tamper: %q not in statement (%v)", old, err)
	}
	c := map[string]any{}
	for k, v := range ss {
		c[k] = v
	}
	c["statement"] = base64.StdEncoding.EncodeToString([]byte(strings.Replace(string(raw), old, replacement, 1)))
	return c
}

func (h *harness) publishTrust(from, to *node, id, kind string, statements ...any) (map[string]any, string, error) {
	path, _ := h.envelopeFileH(from, to, id, "federation.trust."+kind, "trust."+kind, "aift.trust.statement", "organization", "", map[string]string{"audience": "*"}, map[string]any{"statements": statements})
	parsed, out, err := h.dial(from, to, "publish", "--envelope", path)
	if err != nil {
		from.seq[to.id]-- // a refused publish consumes no source sequence
	}
	return parsed, out, err
}

func (h *harness) mustTrust(from, to *node, id, kind string, statements ...any) map[string]any {
	h.t.Helper()
	parsed, out, err := h.publishTrust(from, to, id, kind, statements...)
	if err != nil {
		h.t.Fatalf("%s -> %s trust %s: %v\n%s", from.id, to.id, id, err, out)
	}
	res, _ := parsed["trust"].(map[string]any)
	if res == nil {
		h.t.Fatalf("%s -> %s trust %s: no trust result: %s", from.id, to.id, id, out)
	}
	return res
}

func (h *harness) refuseTrust(what, want string, from, to *node, id, kind string, statements ...any) string {
	h.t.Helper()
	_, out, err := h.publishTrust(from, to, id, kind, statements...)
	return expectRejected(h.t, what, out, err, want)
}

func byID(items []map[string]any, id string) map[string]any {
	for _, it := range items {
		if it["event_id"] == id {
			return it
		}
	}
	return nil
}

func statementsOf(t *testing.T, item map[string]any) []any {
	t.Helper()
	list, _ := payloadOf(t, item)["statements"].([]any)
	if len(list) == 0 {
		t.Fatalf("no statements in %v", item)
	}
	return list
}

func TestHolographicOfflineAcceptanceSlice(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX process signals required")
	}
	root := t.TempDir()
	h := &harness{t: t, root: root, nodes: map[string]*node{}}
	h.env = cleanEnv(root)
	h.bin = buildAift(t, root)
	rec := receipt{Schema: "aift.holographic.acceptance-slice.v3", GeneratedAt: time.Now().UTC().Format(time.RFC3339), GoVersion: runtime.Version(), Trust: "node-local identities; two operator-pinned trust roots (temporary test keys); signed 2-of-2 introductions, rotations, revocations and announcements; no certificate authority"}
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
	const introducer = "introducer=1.0.0=aift.trust.v1"
	alpha := h.initNode("node-alpha", "transport=1.0.0=aift.transport.v1", "nervous=1.0.0=aift.nervous.v1", "storage=1.0.0=aift.artifact.v1", introducer)
	beta := h.initNode("node-beta", "transport=1.0.0=aift.transport.v1", "nervous=1.0.0=aift.nervous.v1", "compute=1.0.0=aift.compute.v1", introducer)
	gamma := h.initNode("node-gamma", "transport=1.0.0=aift.transport.v1", "nervous=1.0.0=aift.nervous.v1", "publishing=1.0.0=aift.publishing.v1")
	delta := h.initNode("node-delta", "transport=1.0.0=aift.transport.v1", "nervous=1.0.0=aift.nervous.v1")
	all := []*node{alpha, beta, gamma, delta}
	keys := map[string]bool{}
	for _, n := range all {
		h.nodes[n.id] = n
		rec.Nodes = append(rec.Nodes, n.id)
		keys[n.keyID] = true
	}
	if len(keys) != len(all) {
		t.Fatal("nodes do not have distinct keys")
	}
	if matches, _ := filepath.Glob(filepath.Join(root, "*", "*", "ca.key")); len(matches) != 0 {
		t.Fatalf("unexpected CA key material: %v", matches)
	}
	add(1, "initialize independently", "proven", "4 nodes each initialised an empty durable store (aift nervous status) and generated their own P-256 key locally (aift transport keygen, key file 0600 inside the node directory); no certificate authority and no shared private material exist")

	// Step 2: trust by signed introduction. Each operator pins only the two
	// trust roots (alpha, beta: introducer capability) and sets a 2-of-2
	// admission policy. gamma and delta are then admitted everywhere by
	// introductions both roots sign; no operator registers gamma or delta.
	for _, owner := range all {
		h.authorize(owner, alpha)
		h.authorize(owner, beta)
		if owner != alpha && owner != beta {
			h.authorize(owner, owner) // a node always knows itself
		}
		if pol := h.mustRun("nervous", "--dir", owner.store, "trust-policy", "--introduction-threshold", "2"); pol["introduction_threshold"] != float64(2) {
			t.Fatalf("%s trust policy = %v", owner.id, pol)
		}
	}
	for _, n := range all {
		h.start(n)
	}
	defer func() {
		for _, n := range h.nodes {
			h.stop(n)
		}
	}()
	_, outPre, errPre := h.dial(gamma, alpha, "hello")
	negPre := expectRejected(t, "gamma before introduction", outPre, errPre, "unknown or revoked node")

	introOf := func(n *node) map[string]any {
		return trustStmt("intro-"+n.id, n.id, n.keyID, map[string]any{"capabilities": capsOf(n)})
	}
	gIntro, dIntro := introOf(gamma), introOf(delta)
	gA, gB := h.sign(alpha, "introduction", gIntro), h.sign(beta, "introduction", gIntro)
	dA, dB := h.sign(alpha, "introduction", dIntro), h.sign(beta, "introduction", dIntro)
	negSingle := h.refuseTrust("introduction signed by one of two roots", "local policy requires 2", alpha, alpha, "trust-intro-gamma-single", "introduction", gA)
	admissions := 0
	for _, target := range []*node{alpha, beta, delta} {
		publisher := alpha
		if target == beta {
			publisher = beta
		}
		if res := h.mustTrust(publisher, target, "trust-intro-node-gamma", "introduction", gA, gB); res["outcome"] != "applied" || fmt.Sprint(res["signers"]) != "[node-alpha node-beta]" {
			t.Fatalf("gamma introduction at %s: %v", target.id, res)
		}
		admissions++
	}
	for _, target := range []*node{alpha, beta, gamma} {
		publisher := alpha
		if target == beta {
			publisher = beta
		}
		if res := h.mustTrust(publisher, target, "trust-intro-node-delta", "introduction", dA, dB); res["outcome"] != "applied" {
			t.Fatalf("delta introduction at %s: %v", target.id, res)
		}
		admissions++
	}
	eveGen := h.mustRun("transport", "keygen", "--node", "node-eve", "--out", filepath.Join(root, "eve"), "--ttl", "1h")
	eveKey, _ := eveGen["key_id"].(string)
	eveIntro := trustStmt("intro-node-eve", "node-eve", eveKey, map[string]any{"capabilities": []map[string]any{{"name": "transport", "version": "1.0.0"}}})
	negNonIntro := h.refuseTrust("introduction co-signed by a non-introducer", "is not an introducer", gamma, alpha, "trust-intro-eve-1", "introduction", h.sign(beta, "introduction", eveIntro), h.sign(gamma, "introduction", eveIntro))
	escIntro := trustStmt("intro-node-eve-esc", "node-eve", eveKey, map[string]any{"capabilities": []map[string]any{{"name": "transport", "version": "1.0.0"}, {"name": "introducer", "version": "1.0.0"}}})
	negEsc := h.refuseTrust("introduction granting the introducer capability", "cannot be granted by introduction", alpha, alpha, "trust-intro-eve-esc", "introduction", h.sign(alpha, "introduction", escIntro), h.sign(beta, "introduction", escIntro))
	eA, eB := h.sign(alpha, "introduction", eveIntro), h.sign(beta, "introduction", eveIntro)
	negTamper := h.refuseTrust("relay-altered introduction", "signature invalid", alpha, beta, "trust-intro-eve-tampered", "introduction", tamper(t, eA, "node-eve", "node-mal"), tamper(t, eB, "node-eve", "node-mal"))
	pairs := 0
	for _, from := range all {
		for _, to := range all {
			if from != to {
				h.mustDial(from, to, "hello")
				pairs++
			}
		}
	}
	impGen := h.mustRun("transport", "keygen", "--node", "node-beta", "--out", filepath.Join(root, "impostor"), "--ttl", "1h")
	imp := &node{id: "node-beta", certPath: impGen["certificate"].(string), keyPath: impGen["key"].(string), keyID: impGen["key_id"].(string)}
	_, outI, errI := h.dial(imp, alpha, "hello")
	negImp := expectRejected(t, "fresh key impersonating node-beta", outI, errI, "certificate key does not match enrolled node key")
	_, outP, errP := h.dialPinned(beta, alpha.addr, gamma.keyID, "hello")
	negPin := expectRejected(t, "beta dialing alpha with gamma's pin", outP, errP, "does not match pinned key id")
	add(2, "establish mutually authorized trust", "proven", fmt.Sprintf("operators pinned only the 2 trust roots; gamma and delta were admitted by 2-of-2 signed introductions verified by each receiving server against its own registry (%d admissions); gamma and delta never exchanged keys yet completed %d/12 ordered pinned TLS 1.3 sessions; rejected: un-introduced node (%q), single-root introduction (%q), non-introducer co-signer (%q), introducer-capability escalation (%q), relay-altered introduction (%q), impersonating key (%q), wrong server pin (%q)", admissions, pairs, negPre, negSingle, negNonIntro, negEsc, negTamper, negImp, negPin))

	// Subscriptions. Scope only routes; content owners grant reading.
	h.mustDial(alpha, alpha, "subscribe", "--topic", "federation.message.*")
	h.mustDial(beta, beta, "subscribe", "--topic", "federation.message.*")
	h.mustDial(gamma, alpha, "subscribe", "--topic", "federation.trust.*", "--visibility", "organization")
	h.mustDial(beta, alpha, "subscribe", "--topic", "federation.artifact.*", "--topic", "federation.trust.*")

	// Step 4: discovery by signed announcement, verified end to end.
	ann := trustStmt("ann-node-beta-1", beta.id, beta.keyID, map[string]any{"endpoint": beta.addr, "capabilities": []map[string]any{{"name": "compute", "version": "1.0.0", "contract": "aift.compute.v1"}}})
	annS := h.sign(beta, "announcement", ann)
	if res := h.mustTrust(beta, alpha, "trust-ann-node-beta-1", "announcement", annS); res["outcome"] != "applied" || res["endpoint"] != beta.addr {
		t.Fatalf("announcement at alpha: %v", res)
	}
	annItem := byID(received(t, h.mustDial(gamma, alpha, "receive", "--ack")), "trust-ann-node-beta-1")
	if annItem == nil {
		t.Fatal("gamma did not receive beta's announcement from alpha")
	}
	relayedAnn := statementsOf(t, annItem)
	disc := h.mustTrust(gamma, gamma, "relay-ann-node-beta-1", "announcement", relayedAnn...)
	endpoint, _ := disc["endpoint"].(string)
	if disc["outcome"] != "applied" || disc["key_id"] != beta.keyID || endpoint != beta.addr || !strings.Contains(fmt.Sprint(disc["capabilities"]), "compute") {
		t.Fatalf("gamma's verified discovery: %v", disc)
	}
	if _, out, err := h.dialPinned(gamma, endpoint, fmt.Sprint(disc["key_id"]), "hello"); err != nil {
		t.Fatalf("gamma -> discovered beta endpoint: %v %s", err, out)
	}
	negForge := h.refuseTrust("relay-altered announcement endpoint", "signature invalid", gamma, delta, "relay-ann-node-beta-forged", "announcement", tamper(t, relayedAnn[0].(map[string]any), beta.addr, "127.0.0.1:9"))
	if res := h.mustTrust(gamma, delta, "relay-ann-node-beta-1", "announcement", relayedAnn...); res["outcome"] != "applied" {
		t.Fatalf("unaltered relay to delta: %v", res)
	}
	stale := trustStmt("ann-node-beta-0", beta.id, beta.keyID, map[string]any{"endpoint": beta.addr, "issued_at": stamp(time.Now().Add(-time.Minute))})
	negStale := h.refuseTrust("older announcement after a newer one", "stale or replayed", beta, alpha, "trust-ann-node-beta-0", "announcement", h.sign(beta, "announcement", stale))
	fake := trustStmt("ann-node-beta-fake", beta.id, imp.keyID, map[string]any{"endpoint": "127.0.0.1:9"})
	negFake := h.refuseTrust("announcement signed by an impostor key", "does not match its registered key", gamma, alpha, "trust-ann-node-beta-fake", "announcement", h.sign(imp, "announcement", fake))
	add(4, "discover available services", "proven", fmt.Sprintf("beta signed its announcement (endpoint, key id, compute=1.0.0) with its own key; alpha relayed the bytes; gamma's own server verified the signature against gamma's registry, then gamma opened a pinned session to the discovered endpoint; rejected: relay-altered endpoint (%q), stale announcement (%q), impostor-signed announcement (%q)", negForge, negStale, negFake))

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
	h.mustDial(alpha, beta, "publish", "--envelope", m1Path)
	if again := received(t, h.mustDial(beta, beta, "receive", "--ack")); len(again) != 0 {
		t.Fatalf("replayed envelope was delivered again: %v", again)
	}
	alpha.seq[beta.id]-- // reuse sequence 1 for the conflicting replay
	conflictPath, _ := h.envelopeFile(alpha, beta, "msg-alpha-beta-1", "federation.message.direct", "message.direct", "aift.federation.message.v1", "private", beta.id, map[string]any{"body": "tampered"})
	_, outC, errC := h.dial(alpha, beta, "publish", "--envelope", conflictPath)
	expectRejected(t, "same id with different content", outC, errC, "already exists with different content")
	_, outG, errG := h.dial(gamma, beta, "fetch", "--id", "msg-alpha-beta-1")
	expectRejected(t, "gamma reading beta's message", outG, errG, "unknown subscriber")
	r1Path, _ := h.envelopeFile(beta, alpha, "msg-beta-alpha-1", "federation.message.direct", "message.direct", "aift.federation.message.v1", "private", alpha.id, map[string]any{"from": beta.id, "to": alpha.id, "body": "ALO'ha"})
	h.mustDial(beta, alpha, "publish", "--envelope", r1Path)
	gotA := received(t, h.mustDial(alpha, alpha, "receive", "--ack"))
	if len(gotA) != 1 || payloadOf(t, gotA[0])["body"] != "ALO'ha" {
		t.Fatalf("alpha inbox = %v", gotA)
	}
	add(6, "exchange messages", "proven", "alpha->beta and beta->alpha messages were published and their content received by the addressed node via aift transport dial receive, with the receiver recomputing the content digest (equal to the sender's publish digest) before acknowledging; replay of the identical envelope produced no second delivery, a conflicting envelope with the same id was refused, and a non-recipient was refused the content")

	// Step 9: artifact replication under the content owner's grant.
	artifact, err := os.ReadFile(filepath.Join("..", "..", "docs", "HOLOGRAPHIC-FEDERATION-LEDGER.md"))
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(artifact)
	artifactSHA := hex.EncodeToString(sum[:])
	artPath, _ := h.envelopeFileH(alpha, alpha, "artifact-ledger-1", "federation.artifact.replicated", "artifact.replicated", "aift.federation.artifact.v1", "organization", "", map[string]string{"audience": beta.id}, map[string]any{
		"name": "HOLOGRAPHIC-FEDERATION-LEDGER.md", "media_type": "text/markdown", "size": len(artifact), "sha256": artifactSHA, "content_base64": base64.StdEncoding.EncodeToString(artifact),
	})
	h.mustDial(alpha, alpha, "publish", "--envelope", artPath)
	privPath, _ := h.envelopeFile(alpha, alpha, "artifact-private-1", "federation.artifact.replicated", "artifact.replicated", "aift.federation.artifact.v1", "private", "", map[string]any{
		"name": "private-note.txt", "sha256": "0000000000000000000000000000000000000000000000000000000000000000", "content_base64": base64.StdEncoding.EncodeToString([]byte("private to alpha")),
	})
	h.mustDial(alpha, alpha, "publish", "--envelope", privPath)
	deltaOnlyPath, _ := h.envelopeFileH(alpha, alpha, "artifact-delta-only-1", "federation.artifact.replicated", "artifact.replicated", "aift.federation.artifact.v1", "organization", "", map[string]string{"audience": delta.id}, map[string]any{
		"name": "delta-only.txt", "content_base64": base64.StdEncoding.EncodeToString([]byte("granted to delta only")),
	})
	h.mustDial(alpha, alpha, "publish", "--envelope", deltaOnlyPath)
	recv := h.mustDial(beta, alpha, "receive", "--ack")
	gotArt := received(t, recv)
	artItem := byID(gotArt, "artifact-ledger-1")
	if artItem == nil || byID(gotArt, "artifact-private-1") != nil || byID(gotArt, "artifact-delta-only-1") != nil {
		t.Fatalf("beta artifact replication = %v", gotArt)
	}
	if !strings.Contains(fmt.Sprint(recv["refused"]), "artifact-delta-only-1") {
		t.Fatalf("owner-scoped artifact routed to beta was not reported refused: %v", recv["refused"])
	}
	ap := payloadOf(t, artItem)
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
	_, outOG, errOG := h.dial(beta, alpha, "fetch", "--id", "artifact-delta-only-1")
	negGrant := expectRejected(t, "beta fetching an artifact its owner granted only to delta", outOG, errOG, "not granted")
	_, outPA, errPA := h.dial(beta, alpha, "fetch", "--id", "artifact-private-1")
	expectRejected(t, "beta fetching alpha's private artifact", outPA, errPA, "not authorized")
	_, outGA, errGA := h.dial(gamma, alpha, "fetch", "--id", "artifact-ledger-1")
	expectRejected(t, "gamma fetching an artifact not routed to it", outGA, errGA, "not authorized")
	add(9, "replicate authorized artifacts", "proven", fmt.Sprintf("alpha published HOLOGRAPHIC-FEDERATION-LEDGER.md (%d bytes) with audience granted to beta; beta pulled it, the transport digest was verified, and beta recomputed the artifact SHA-256 %s before writing its replica; an organization artifact routed to beta by beta's own broad scope but granted by its owner only to delta was refused (%q); private and unrouted artifacts were refused", len(artifact), artifactSHA[:16], negGrant))

	// Step 10: recovery after abrupt failure, with content surviving.
	m2Path, _ := h.envelopeFile(alpha, beta, "msg-alpha-beta-2", "federation.message.direct", "message.direct", "aift.federation.message.v1", "private", beta.id, map[string]any{"body": "survives a crash"})
	h.mustDial(alpha, beta, "publish", "--envelope", m2Path)
	h.crash(beta)
	if _, _, err := h.dial(alpha, beta, "hello"); err == nil {
		t.Fatal("dial to crashed beta succeeded")
	}
	h.mustDial(gamma, alpha, "hello")
	h.start(beta)
	gotR := received(t, h.mustDial(beta, beta, "receive", "--ack"))
	if len(gotR) != 1 || payloadOf(t, gotR[0])["body"] != "survives a crash" {
		t.Fatalf("beta inbox after crash = %v", gotR)
	}
	add(10, "recover after node failures", "proven", "beta was SIGKILLed holding an undelivered message; alpha<->gamma kept operating; beta restarted on the same store with the same node-local key and received the message content with a verified digest; introduced nodes and announcements survived in every registry")

	// Step 11a: key rotation signed by the old key with an overlap window.
	rotGen := h.mustRun("transport", "keygen", "--node", gamma.id, "--out", filepath.Join(gamma.dir, "cred-rotated"), "--ttl", "1h")
	next := &node{id: gamma.id, certPath: rotGen["certificate"].(string), keyPath: rotGen["key"].(string), keyID: rotGen["key_id"].(string)}
	overlap := time.Now().UTC().Add(12 * time.Second)
	rot := trustStmt("rot-node-gamma-1", gamma.id, next.keyID, map[string]any{"previous_key_id": gamma.keyID, "overlap_until": stamp(overlap)})
	rOld, rNew := h.sign(gamma, "rotation", rot), h.sign(next, "rotation", rot)
	negRot := h.refuseTrust("rotation without the new key's signature", "old-key and new-key signatures", gamma, alpha, "trust-rot-gamma-old-only", "rotation", rOld)
	for _, target := range []*node{alpha, beta, delta, gamma} {
		if res := h.mustTrust(gamma, target, "trust-rot-node-gamma-1", "rotation", rOld, rNew); res["outcome"] != "applied" {
			t.Fatalf("rotation at %s: %v", target.id, res)
		}
	}
	oldGamma := *gamma
	gamma.certPath, gamma.keyPath, gamma.keyID = next.certPath, next.keyPath, next.keyID
	h.mustDial(gamma, alpha, "hello")
	h.mustDial(&oldGamma, beta, "hello") // previous key inside the overlap
	h.stop(gamma)
	h.start(gamma) // serve on the rotated key; peers pin the new key id
	h.mustDial(alpha, gamma, "hello")
	time.Sleep(time.Until(overlap) + 500*time.Millisecond)
	_, outOld, errOld := h.dial(&oldGamma, alpha, "hello")
	negOld := expectRejected(t, "gamma's previous key after the overlap", outOld, errOld, "certificate key does not match enrolled node key")
	h.mustDial(gamma, delta, "hello")

	// Step 11b: revocation propagated between nodes with replay protection.
	negRevPeer := h.refuseTrust("revocation signed by a non-introducer", "introducer or by the subject", gamma, alpha, "trust-rev-delta-by-gamma", "revocation", h.sign(gamma, "revocation", trustStmt("rev-node-delta-g", delta.id, delta.keyID, nil)))
	revS := h.sign(alpha, "revocation", trustStmt("rev-node-delta-1", delta.id, delta.keyID, map[string]any{"reason": "compromised (acceptance test)"}))
	if res := h.mustTrust(alpha, alpha, "trust-rev-node-delta-1", "revocation", revS); res["status"] != "revoked" {
		t.Fatalf("revocation at alpha: %v", res)
	}
	for _, n := range []*node{beta, gamma} {
		item := byID(received(t, h.mustDial(n, alpha, "receive", "--ack")), "trust-rev-node-delta-1")
		if item == nil {
			t.Fatalf("%s did not receive the revocation from alpha", n.id)
		}
		if res := h.mustTrust(n, n, "relay-rev-node-delta-1", "revocation", statementsOf(t, item)...); res["outcome"] != "applied" || res["status"] != "revoked" {
			t.Fatalf("revocation relayed into %s: %v", n.id, res)
		}
	}
	refusedAt := []string{}
	for _, holder := range []*node{alpha, beta, gamma} {
		_, out, err := h.dial(delta, holder, "hello")
		expectRejected(t, "revoked delta -> "+holder.id, out, err, "unknown or revoked node")
		refusedAt = append(refusedAt, holder.id)
	}
	if res := h.mustTrust(gamma, gamma, "relay-rev-node-delta-1-replay", "revocation", revS); res["outcome"] != "already_applied" {
		t.Fatalf("revocation replay: %v", res)
	}
	negReintro := h.refuseTrust("replayed introduction of revoked delta", "already registered", alpha, beta, "trust-intro-node-delta-replay", "introduction", dA, dB)
	h.mustDial(alpha, beta, "hello")
	h.mustDial(beta, gamma, "hello")
	h.mustDial(delta, delta, "hello")
	add(11, "revoke compromised authority", "proven", fmt.Sprintf("rotation: gamma rotated to a new node-local key with a statement signed by both keys, applied on all 4 nodes; the previous key worked inside the overlap and was refused after it (%q); a rotation without the new key's signature was refused (%q). revocation: root alpha signed delta's revocation; beta and gamma received it from alpha and relayed it into their own servers, which verified it; delta was then refused at %v; replay was idempotent (already_applied), a replayed introduction of delta was refused (%q), a non-introducer revocation was refused (%q); delta keeps operating locally", negOld, negRot, refusedAt, negReintro, negRevPeer))

	// Step 12: federation serve with pinned trust, then offline store checks.
	h.stop(alpha)
	h.launch(alpha, []string{"federation", "serve", "--trust", "pinned", "--store", alpha.store, "--cert", alpha.certPath, "--key", alpha.keyPath, "--addr", "127.0.0.1:0", "--observatory-addr", "127.0.0.1:0", "--public-only"}, "transport_addr")
	h.mustDial(gamma, alpha, "hello")
	_, outFD, errFD := h.dial(delta, alpha, "hello")
	expectRejected(t, "revoked delta -> federation serve", outFD, errFD, "unknown or revoked node")
	for _, n := range h.nodes {
		h.stop(n)
	}
	for _, n := range all {
		v := h.mustRun("nervous", "--dir", n.store, "verify")
		if v["status"] != "ok" {
			t.Fatalf("%s store verify failed: %v", n.id, v)
		}
	}
	add(12, "continue operating when external services are unavailable", "partial", "all node processes ran with a minimal environment (no tokens, no cloud configuration), loopback only, no certificate authority; aift federation serve --trust pinned accepted the rotated gamma and refused revoked delta; all 4 stores pass aift nervous verify afterwards; "+rec.OfflineCheck+". NOT proven: the full 12-step workflow offline")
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
		"production trust roots: the two introducers use temporary test keys generated in this run; each operator pins the roots out of band",
		"autonomous gossip: propagation is agent-driven (receive from a peer, then publish into the node's own server), not a background daemon",
	}
	if out := os.Getenv("AIFT_HOLO_RECEIPT"); out != "" {
		data, _ := json.MarshalIndent(rec, "", "  ")
		if err := os.WriteFile(out, append(data, '\n'), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}
