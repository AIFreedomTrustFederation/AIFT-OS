// Package ulp002acceptance runs the ULP-002 acceptance suite against the real
// aift binary: a real HTTP server process, real Ed25519 request signatures,
// real bearer credentials, real process kill/restart and the durable store.
// Only the clock is controlled, through the ulptestclock build tag, so that
// 300s/600s boundaries can be crossed without waiting; that binary advertises
// testClock=true in discovery and is never a production authority.
package ulp002acceptance

import (
	"bytes"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"
)

const (
	hfsRepoScope = "repo:AIFreedomTrustFederation/AIFT-OS"
	hfsScope     = hfsRepoScope + "/branch:feat/hfs09-1-federation-reconciliation"
	// Exact HFS-09 branch head observed via authenticated GitHub API on 2026-12-15.
	hfsRevision = "240b52beb713cb0994e86a93f0934828821b5743"
)

type harness struct {
	t            *testing.T
	bin          string
	dir          string
	clock        string
	offset       int64
	epoch        time.Time
	addr         string
	cmd          *exec.Cmd
	logs         *bytes.Buffer
	secret       []string // values that must never appear in any response
	oauth        bool     // start the node with its native OAuth authorization server
	repoRegistry string   // optional --repo-registry JSON file for native repository tools

	lastErrOutput string
}

func repoRoot(t *testing.T) string {
	_, file, _, _ := runtime.Caller(0)
	return filepath.Clean(filepath.Join(filepath.Dir(file), "..", ".."))
}

var buildOnce sync.Once
var builtBin string
var buildErr error

func newHarness(t *testing.T) *harness { return newHarnessOpts(t, false) }

func newHarnessOpts(t *testing.T, oauth bool) *harness {
	t.Helper()
	buildOnce.Do(func() {
		out := filepath.Join(os.TempDir(), fmt.Sprintf("aift-ulp002-acc-%d", os.Getpid()))
		cmd := exec.Command("go", "build", "-tags", "ulptestclock", "-o", out, "./cmd/aift")
		cmd.Dir = repoRoot(t)
		if b, err := cmd.CombinedOutput(); err != nil {
			buildErr = fmt.Errorf("build: %v\n%s", err, b)
		}
		builtBin = out
	})
	if buildErr != nil {
		t.Fatal(buildErr)
	}
	h := &harness{t: t, bin: builtBin, dir: filepath.Join(t.TempDir(), "store"), clock: filepath.Join(t.TempDir(), "clock"), oauth: oauth}
	h.epoch = time.Now().UTC()
	h.setClock(0)
	h.cli("issuer", "init")
	h.start()
	t.Cleanup(h.stop)
	return h
}

func (h *harness) setClock(off int64) {
	h.offset = off
	if err := os.WriteFile(h.clock, []byte(h.now().Format(time.RFC3339Nano)), 0600); err != nil {
		h.t.Fatal(err)
	}
}

func (h *harness) now() time.Time { return h.epoch.Add(time.Duration(h.offset) * time.Second) }

func (h *harness) env() []string {
	return append(os.Environ(), "AIFT_ULP_TEST_CLOCK_FILE="+h.clock, "AIFT_MONOLITHIC0DE_DIR="+h.dir)
}

func (h *harness) cli(args ...string) map[string]any {
	h.t.Helper()
	cmd := exec.Command(h.bin, append([]string{"monolithic0de"}, args...)...)
	cmd.Env = h.env()
	out, err := cmd.Output()
	if err != nil {
		h.t.Fatalf("cli %v: %v %s", args, err, out)
	}
	var m map[string]any
	if err := json.Unmarshal(out, &m); err != nil {
		h.t.Fatalf("cli %v output: %s", args, out)
	}
	return m
}

// cliErr runs a CLI command expected to fail and returns its error.
func (h *harness) cliErr(args ...string) error {
	cmd := exec.Command(h.bin, append([]string{"monolithic0de"}, args...)...)
	cmd.Env = h.env()
	var out strings.Builder
	cmd.Stdout, cmd.Stderr = &out, &out
	done := make(chan error, 1)
	if err := cmd.Start(); err != nil {
		return err
	}
	go func() { done <- cmd.Wait() }()
	select {
	case err := <-done:
		if err != nil {
			h.lastErrOutput = out.String()
			h.t.Logf("expected refusal: %s", strings.TrimSpace(out.String()))
		}
		return err
	case <-time.After(3 * time.Second):
		_ = cmd.Process.Kill()
		<-done
		return nil // still running: it did not refuse
	}
}

func pkceChallenge(v string) string {
	sum := sha256.Sum256([]byte(v))
	return base64.RawURLEncoding.EncodeToString(sum[:])
}

func (h *harness) start() {
	h.t.Helper()
	if h.addr == "" {
		ln, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			h.t.Fatal(err)
		}
		h.addr = ln.Addr().String()
		ln.Close()
	}
	h.logs = &bytes.Buffer{}
	args := []string{"monolithic0de", "serve", "--addr", h.addr}
	if h.repoRegistry != "" {
		args = append(args, "--repo-registry", h.repoRegistry)
	}
	if h.oauth {
		// Loopback issuer + loopback CIMD are accepted only for local emulation.
		args = append(args, "--oauth", "--public-base-url", "http://"+h.addr, "--oauth-allow-loopback-cimd")
	}
	h.cmd = exec.Command(h.bin, args...)
	h.cmd.Env = h.env()
	h.cmd.Stderr = h.logs
	if err := h.cmd.Start(); err != nil {
		h.t.Fatal(err)
	}
	for i := 0; i < 200; i++ {
		if r, err := http.Get("http://" + h.addr + "/healthz"); err == nil {
			r.Body.Close()
			if r.StatusCode == 200 {
				return
			}
		}
		time.Sleep(25 * time.Millisecond)
	}
	h.t.Fatalf("server did not start: %s", h.logs)
}

// kill hard-kills the server process (no graceful shutdown).
func (h *harness) kill() {
	if h.cmd != nil && h.cmd.Process != nil {
		_ = h.cmd.Process.Kill()
		_ = h.cmd.Wait()
		h.cmd = nil
	}
}

func (h *harness) stop() { h.kill() }

type client struct {
	h      *harness
	id     string
	priv   ed25519.PrivateKey
	bearer string
}

func (h *harness) enrollSigned(id string) *client {
	pub, priv, _ := ed25519.GenerateKey(rand.Reader)
	h.cli("principal", "enroll", "--id", id, "--public-key", base64.StdEncoding.EncodeToString(pub), "--by", "founder:acceptance-operator")
	return &client{h: h, id: id, priv: priv}
}

func (h *harness) enrollBearer(id string) *client {
	b := make([]byte, 32)
	_, _ = rand.Read(b)
	tok := base64.RawURLEncoding.EncodeToString(b)
	f := filepath.Join(h.t.TempDir(), "token")
	if err := os.WriteFile(f, []byte(tok), 0600); err != nil {
		h.t.Fatal(err)
	}
	h.cli("principal", "enroll", "--id", id, "--token-file", f, "--by", "founder:acceptance-operator")
	h.secret = append(h.secret, tok)
	return &client{h: h, id: id, bearer: tok}
}

func (h *harness) delegate(id string, ops ...string) string {
	return h.delegateScope(id, hfsRepoScope, ops...)
}

func (h *harness) delegateScope(id, scope string, ops ...string) string {
	m := h.cli("delegation", "grant", "--principal", id, "--scope", scope, "--ops", strings.Join(ops, ","), "--by", "founder:acceptance-operator", "--authority", "ULP-002 acceptance fixture")
	return m["delegation"].(map[string]any)["id"].(string)
}

type resp struct {
	status int
	body   map[string]any
	raw    string
	header http.Header
}

func (c *client) do(method, path string, body any, nonce string) resp {
	c.h.t.Helper()
	var data []byte
	if body != nil {
		data, _ = json.Marshal(body)
	}
	req, _ := http.NewRequest(method, "http://"+c.h.addr+path, bytes.NewReader(data))
	req.Header.Set("Content-Type", "application/json")
	if c != nil && c.bearer != "" {
		req.Header.Set("Authorization", "Bearer "+c.bearer)
	} else if c != nil && c.priv != nil {
		if nonce == "" {
			nb := make([]byte, 16)
			_, _ = rand.Read(nb)
			nonce = hex.EncodeToString(nb)
		}
		ts := c.h.now().UTC().Format(time.RFC3339)
		sum := sha256.Sum256(data)
		msg := strings.Join([]string{"ULP-002/1", method, path, ts, nonce, hex.EncodeToString(sum[:])}, "\n")
		req.Header.Set("X-ULP-Principal", c.id)
		req.Header.Set("X-ULP-Timestamp", ts)
		req.Header.Set("X-ULP-Nonce", nonce)
		req.Header.Set("X-ULP-Signature", base64.StdEncoding.EncodeToString(ed25519.Sign(c.priv, []byte(msg))))
	}
	r, err := http.DefaultClient.Do(req)
	if err != nil {
		c.h.t.Fatal(err)
	}
	defer r.Body.Close()
	raw, _ := io.ReadAll(r.Body)
	for _, s := range c.h.secret {
		if strings.Contains(string(raw), s) {
			c.h.t.Fatalf("PRIVACY: credential echoed by %s %s", method, path)
		}
	}
	if strings.Contains(string(raw), "tokenHash") || strings.Contains(string(raw), "PRIVATE KEY") {
		c.h.t.Fatalf("PRIVACY: credential material in %s %s", method, path)
	}
	out := resp{status: r.StatusCode, raw: string(raw), header: r.Header}
	_ = json.Unmarshal(raw, &out.body)
	return out
}

// tryDo is a signed request whose transport errors are ignored.
func (c *client) tryDo(method, path string, body any) {
	data, _ := json.Marshal(body)
	nb := make([]byte, 16)
	_, _ = rand.Read(nb)
	nonce := hex.EncodeToString(nb)
	ts := c.h.now().UTC().Format(time.RFC3339)
	sum := sha256.Sum256(data)
	msg := strings.Join([]string{"ULP-002/1", method, path, ts, nonce, hex.EncodeToString(sum[:])}, "\n")
	req, _ := http.NewRequest(method, "http://"+c.h.addr+path, bytes.NewReader(data))
	req.Header.Set("X-ULP-Principal", c.id)
	req.Header.Set("X-ULP-Timestamp", ts)
	req.Header.Set("X-ULP-Nonce", nonce)
	req.Header.Set("X-ULP-Signature", base64.StdEncoding.EncodeToString(ed25519.Sign(c.priv, []byte(msg))))
	if r, err := http.DefaultClient.Do(req); err == nil {
		_, _ = io.Copy(io.Discard, r.Body)
		r.Body.Close()
	}
}

func (c *client) acquire(scope string, ops ...string) resp {
	return c.do("POST", "/ulp/v2/leases", map[string]any{"scope": scope, "revision": hfsRevision, "operations": ops, "executing": true}, "")
}

func lease(r resp) (string, int64) {
	l := r.body["lease"].(map[string]any)
	return l["id"].(string), int64(l["fencing"].(float64))
}

func expect(t *testing.T, what string, r resp, status int, code string) {
	t.Helper()
	if r.status != status || (code != "" && r.body["error"] != code) {
		t.Fatalf("%s: got %d %s, want %d %s", what, r.status, r.raw, status, code)
	}
}

func TestULP002AcceptanceRealServer(t *testing.T) {
	h := newHarness(t)
	alpha := h.enrollSigned("fixture:alpha")
	beta := h.enrollBearer("fixture:beta")
	verifier := h.enrollSigned("validator:fixture-01")
	anon := &client{h: h}
	h.delegate("fixture:alpha", "reconcile", "test", "registry-remediate")
	betaDelegation := h.delegate("fixture:beta", "reconcile", "test")
	h.delegate("validator:fixture-01", "accept")
	var aLease string
	var aFence int64

	t.Run("01_discovery", func(t *testing.T) {
		r := anon.do("GET", "/.well-known/aift-ulp", nil, "")
		expect(t, "discovery", r, 200, "")
		pol := r.body["policy"].(map[string]any)
		if pol["leaseSeconds"].(float64) != 600 || pol["renewAfterSeconds"].(float64) != 300 || r.body["testClock"] != true || r.body["issuer"].(map[string]any)["available"] != true {
			t.Fatalf("discovery %s", r.raw)
		}
	})
	t.Run("02_enrollment_pending_has_no_authority", func(t *testing.T) {
		pub, priv, _ := ed25519.GenerateKey(rand.Reader)
		r := anon.do("POST", "/ulp/v2/enrollment/requests", map[string]any{"id": "fixture:gamma", "kind": "fixture", "publicKey": base64.StdEncoding.EncodeToString(pub)}, "")
		expect(t, "enroll request", r, 202, "")
		gamma := &client{h: h, id: "fixture:gamma", priv: priv}
		expect(t, "pending whoami", gamma.do("GET", "/ulp/v2/whoami", nil, ""), 401, "unauthenticated")
		h.cli("principal", "approve", "--id", "fixture:gamma", "--by", "founder:acceptance-operator")
		r = gamma.do("GET", "/ulp/v2/whoami", nil, "")
		expect(t, "approved whoami", r, 200, "")
		if ds, _ := r.body["delegations"].([]any); len(ds) != 0 {
			t.Fatal("approval granted delegations")
		}
		expect(t, "approved but undelegated acquire", gamma.acquire(hfsScope, "test"), 403, "not_delegated")
	})
	t.Run("03_identity_and_delegation_discovery", func(t *testing.T) {
		r := alpha.do("GET", "/ulp/v2/whoami", nil, "")
		expect(t, "whoami", r, 200, "")
		if r.body["principal"].(map[string]any)["id"] != "fixture:alpha" || len(r.body["delegations"].([]any)) != 1 {
			t.Fatalf("whoami %s", r.raw)
		}
	})
	t.Run("04_authenticated_acquire", func(t *testing.T) {
		r := alpha.acquire(hfsScope, "reconcile", "test")
		expect(t, "acquire", r, 200, "")
		aLease, aFence = lease(r)
		l := r.body["lease"].(map[string]any)
		iss, _ := time.Parse(time.RFC3339Nano, l["issuedAt"].(string))
		exp, _ := time.Parse(time.RFC3339Nano, l["expiresAt"].(string))
		if exp.Sub(iss) != 600*time.Second || l["revision"] != hfsRevision {
			t.Fatalf("lease %s", r.raw)
		}
		v := anon.do("POST", "/ulp/v2/receipts/verify", map[string]any{"receipt": r.body["receipt"]}, "")
		if v.body["valid"] != true {
			t.Fatalf("receipt %s", v.raw)
		}
		bad := r.body["receipt"].(map[string]any)
		bad["fencing"] = float64(99)
		if v := anon.do("POST", "/ulp/v2/receipts/verify", map[string]any{"receipt": bad}, ""); v.body["valid"] != false {
			t.Fatal("tampered receipt verified")
		}
	})
	t.Run("05_reject_unauthorized", func(t *testing.T) {
		expect(t, "no credentials", anon.do("POST", "/ulp/v2/leases", map[string]any{"scope": hfsScope}, ""), 401, "unauthenticated")
		forged := &client{h: h, id: "fixture:alpha"}
		_, forged.priv, _ = ed25519.GenerateKey(rand.Reader)
		expect(t, "forged signature", forged.acquire(hfsScope, "test"), 401, "unauthenticated")
		expect(t, "wrong bearer", (&client{h: h, bearer: beta.bearer + "x"}).do("GET", "/ulp/v2/whoami", nil, ""), 401, "unauthenticated")
		expect(t, "first use of nonce", alpha.do("GET", "/ulp/v2/whoami", nil, "fixed-nonce-0000000001"), 200, "")
		expect(t, "replayed nonce", alpha.do("GET", "/ulp/v2/whoami", nil, "fixed-nonce-0000000001"), 401, "replay")
		expect(t, "undelegated operation", beta.acquire(hfsRepoScope+"/branch:other", "deploy"), 403, "not_delegated")
	})
	t.Run("06_reject_overlapping", func(t *testing.T) {
		for _, sc := range []string{hfsScope, hfsScope + "/path:tools", hfsRepoScope} {
			expect(t, "overlap "+sc, beta.acquire(sc, "test"), 409, "conflict")
		}
		r := beta.do("GET", "/ulp/v2/conflicts?scope="+hfsRepoScope, nil, "")
		if len(r.body["conflicts"].([]any)) != 1 {
			t.Fatalf("conflicts %s", r.raw)
		}
	})
	t.Run("07_mutation_boundary_stale_fence_changed_revision_unbound_op", func(t *testing.T) {
		tx := func(c *client, f int64, rev, op string) resp {
			return c.do("POST", "/ulp/v2/transactions/validate", map[string]any{"leaseId": aLease, "fencing": f, "scope": hfsScope, "revision": rev, "operation": op}, "")
		}
		if r := tx(alpha, aFence, hfsRevision, "reconcile"); r.body["allowed"] != true || r.body["reusable"] != false {
			t.Fatalf("valid tx %s", r.raw)
		}
		for _, c := range []struct {
			c      *client
			f      int64
			rev    string
			op     string
			reason string
		}{{alpha, aFence + 1, hfsRevision, "reconcile", "stale_fencing"}, {alpha, aFence, "0000000000000000000000000000000000000000", "reconcile", "revision_mismatch"},
			{alpha, aFence, hfsRevision, "merge", "operation_not_bound"}, {beta, aFence, hfsRevision, "reconcile", "holder_mismatch"}} {
			if r := tx(c.c, c.f, c.rev, c.op); r.body["allowed"] != false || r.body["reason"] != c.reason {
				t.Fatalf("want %s got %s", c.reason, r.raw)
			}
		}
	})
	t.Run("08_renewal_policy", func(t *testing.T) {
		h.setClock(299)
		expect(t, "renew at 299s", alpha.do("POST", "/ulp/v2/leases/"+aLease+"/renew", map[string]any{"fencing": aFence, "executing": true}, ""), 409, "renew_too_early")
		h.setClock(300)
		expect(t, "idle renew", alpha.do("POST", "/ulp/v2/leases/"+aLease+"/renew", map[string]any{"fencing": aFence, "executing": false}, ""), 409, "not_executing")
		expect(t, "stale-fence renew", alpha.do("POST", "/ulp/v2/leases/"+aLease+"/renew", map[string]any{"fencing": aFence + 1, "executing": true}, ""), 409, "stale_fencing")
		r := alpha.do("POST", "/ulp/v2/leases/"+aLease+"/renew", map[string]any{"fencing": aFence, "executing": true}, "")
		expect(t, "renew at 300s would exceed the 600s cap", r, 409, "bound_exceeded")
		expect(t, "immediate second renew still capped", alpha.do("POST", "/ulp/v2/leases/"+aLease+"/renew", map[string]any{"fencing": aFence, "executing": true}, ""), 409, "bound_exceeded")
	})
	t.Run("09_restart_recovery_durable_state_and_nonces", func(t *testing.T) {
		expect(t, "nonce before kill", alpha.do("GET", "/ulp/v2/whoami", nil, "restart-nonce-00000001"), 200, "")
		h.kill()
		h.start()
		r := alpha.do("GET", "/ulp/v2/leases/"+aLease, nil, "")
		expect(t, "inspect after restart", r, 200, "")
		l := r.body["lease"].(map[string]any)
		if l["state"] != "active" || int64(l["fencing"].(float64)) != aFence {
			t.Fatalf("after restart %s", r.raw)
		}
		expect(t, "nonce replay after restart", alpha.do("GET", "/ulp/v2/whoami", nil, "restart-nonce-00000001"), 401, "replay")
	})
	var evID string
	t.Run("10_evidence_publication_and_readback", func(t *testing.T) {
		sum := sha256.Sum256([]byte("fixture reconciliation report"))
		dg := "sha256:" + hex.EncodeToString(sum[:])
		leak := alpha.do("POST", "/ulp/v2/evidence", map[string]any{"leaseId": aLease, "fencing": aFence, "kind": "test-report", "digest": dg, "summary": "Authorization: Bearer " + strings.Repeat("Q", 30)}, "")
		expect(t, "credential in evidence", leak, 422, "private_data")
		r := alpha.do("POST", "/ulp/v2/evidence", map[string]any{"leaseId": aLease, "fencing": aFence, "kind": "test-report", "digest": dg, "summary": "fixture 7/7", "visibility": "public"}, "")
		expect(t, "publish", r, 200, "")
		evID = r.body["evidence"].(map[string]any)["id"].(string)
		rb := anon.do("GET", "/ulp/v2/evidence/"+evID, nil, "")
		expect(t, "public readback", rb, 200, "")
		if rb.body["evidence"].(map[string]any)["digest"] != dg {
			t.Fatal("readback digest mismatch")
		}
		rr := alpha.do("POST", "/ulp/v2/evidence", map[string]any{"leaseId": aLease, "fencing": aFence, "kind": "private-log", "digest": dg}, "")
		expect(t, "restricted publish", rr, 200, "")
		rid := rr.body["evidence"].(map[string]any)["id"].(string)
		expect(t, "restricted anon readback", anon.do("GET", "/ulp/v2/evidence/"+rid, nil, ""), 404, "not_found")
		expect(t, "restricted authed readback", verifier.do("GET", "/ulp/v2/evidence/"+rid, nil, ""), 200, "")
	})
	t.Run("11_independent_acceptance", func(t *testing.T) {
		expect(t, "self acceptance", alpha.do("POST", "/ulp/v2/acceptances", map[string]any{"evidenceId": evID, "verdict": "accept"}, ""), 403, "self_acceptance")
		expect(t, "undelegated acceptance", beta.do("POST", "/ulp/v2/acceptances", map[string]any{"evidenceId": evID, "verdict": "accept"}, ""), 403, "not_delegated")
		expect(t, "independent acceptance", verifier.do("POST", "/ulp/v2/acceptances", map[string]any{"evidenceId": evID, "verdict": "accept", "note": "re-ran fixture"}, ""), 200, "")
	})
	t.Run("12_partition_expiry_and_cross_agent_transfer", func(t *testing.T) {
		// alpha never renews under the 600s cumulative cap; its lease lapses at issuance + 600s.
		h.setClock(599)
		expect(t, "still held at 599s", beta.acquire(hfsScope, "test"), 409, "conflict")
		h.setClock(600)
		r := beta.acquire(hfsScope, "test", "reconcile")
		expect(t, "transfer after expiry", r, 200, "")
		bLease, bFence := lease(r)
		if bFence != aFence+1 {
			t.Fatalf("fence %d want %d", bFence, aFence+1)
		}
		// alpha reconnects: its renewal and its writes are rejected.
		expect(t, "partitioned renew", alpha.do("POST", "/ulp/v2/leases/"+aLease+"/renew", map[string]any{"fencing": aFence, "executing": true}, ""), 410, "")
		if r := alpha.do("POST", "/ulp/v2/transactions/validate", map[string]any{"leaseId": aLease, "fencing": aFence, "scope": hfsScope, "revision": hfsRevision, "operation": "reconcile"}, ""); r.body["allowed"] != false {
			t.Fatalf("stale holder authorized %s", r.raw)
		}
		if r := beta.do("POST", "/ulp/v2/transactions/validate", map[string]any{"leaseId": bLease, "fencing": bFence, "scope": hfsScope, "revision": hfsRevision, "operation": "test"}, ""); r.body["allowed"] != true {
			t.Fatalf("new holder denied %s", r.raw)
		}
		// Immediate revocation by the operator while the server runs.
		h.cli("delegation", "revoke", "--id", betaDelegation, "--by", "founder:acceptance-operator", "--reason", "acceptance")
		if r := beta.do("POST", "/ulp/v2/transactions/validate", map[string]any{"leaseId": bLease, "fencing": bFence, "scope": hfsScope, "revision": hfsRevision, "operation": "test"}, ""); r.body["allowed"] != false || r.body["reason"] != "lease_not_active:revoked" {
			t.Fatalf("revoked lease authorized %s", r.raw)
		}
		expect(t, "acquire after revocation", beta.acquire(hfsScope, "test"), 403, "not_delegated")
	})
	t.Run("13_mcp_streamable_http", func(t *testing.T) {
		mcpc := h.enrollBearer("fixture:mcp-client")
		h.delegate("fixture:mcp-client", "test")
		rpc := func(c *client, method string, params any) resp {
			return c.do("POST", "/mcp", map[string]any{"jsonrpc": "2.0", "id": 1, "method": method, "params": params}, "")
		}
		r := rpc(anon, "initialize", map[string]any{"protocolVersion": "2025-06-18"})
		if r.status != 401 || !strings.Contains(r.header.Get("WWW-Authenticate"), "Bearer") {
			t.Fatalf("unauthenticated MCP %d %v", r.status, r.header)
		}
		r = rpc(mcpc, "initialize", map[string]any{"protocolVersion": "2025-06-18", "capabilities": map[string]any{}, "clientInfo": map[string]any{"name": "acceptance"}})
		if r.body["result"].(map[string]any)["protocolVersion"] != "2025-06-18" {
			t.Fatalf("initialize %s", r.raw)
		}
		r = rpc(mcpc, "tools/list", map[string]any{})
		tools := r.body["result"].(map[string]any)["tools"].([]any)
		if n := len(tools); n != 21 {
			t.Fatalf("tools %d", n)
		}
		names := map[string]bool{}
		for _, x := range tools {
			names[x.(map[string]any)["name"].(string)] = true
		}
		for _, want := range []string{"ulp_repository_prepare_candidate", "ulp_repository_execute", "ulp_repository_readback",
			"ulp_lease_session_begin", "ulp_lease_session_end", "ulp_lease_session_status"} {
			if !names[want] {
				t.Fatalf("missing tool %s", want)
			}
		}
		r = rpc(mcpc, "tools/call", map[string]any{"name": "ulp_lease_acquire", "arguments": map[string]any{"scope": hfsRepoScope + "/branch:mcp-fixture", "revision": hfsRevision, "operations": []string{"test"}, "executing": true}})
		res := r.body["result"].(map[string]any)
		if res["isError"] != false {
			t.Fatalf("mcp acquire %s", r.raw)
		}
		sc := res["structuredContent"].(map[string]any)["lease"].(map[string]any)
		r = rpc(mcpc, "tools/call", map[string]any{"name": "ulp_lease_release", "arguments": map[string]any{"leaseId": sc["id"], "fencing": sc["fencing"]}})
		if r.body["result"].(map[string]any)["isError"] != false {
			t.Fatalf("mcp release %s", r.raw)
		}
		r = rpc(mcpc, "tools/call", map[string]any{"name": "ulp_lease_acquire", "arguments": map[string]any{"scope": hfsRepoScope + "/branch:mcp-fixture", "revision": hfsRevision, "operations": []string{"deploy"}}})
		if r.body["result"].(map[string]any)["isError"] != true {
			t.Fatalf("mcp undelegated %s", r.raw)
		}
	})
	t.Run("13b_lease_session_auto_renew", func(t *testing.T) {
		sc := h.enrollBearer("fixture:session-agent")
		h.delegate("fixture:session-agent", "test")
		rpc := func(c *client, method string, params any) resp {
			return c.do("POST", "/mcp", map[string]any{"jsonrpc": "2.0", "id": 2, "method": method, "params": params}, "")
		}
		tool := func(c *client, name string, args map[string]any) resp {
			return rpc(c, "tools/call", map[string]any{"name": name, "arguments": args})
		}
		if r := rpc(sc, "initialize", map[string]any{"protocolVersion": "2025-06-18"}); r.status != 200 {
			t.Fatalf("session initialize %d %s", r.status, r.raw)
		}
		sessionStart := h.offset
		h.setClock(sessionStart)
		r := tool(sc, "ulp_lease_session_begin", map[string]any{
			"scope":      hfsRepoScope + "/branch:session",
			"revision":   hfsRevision,
			"operations": []string{"test"},
			"executing":  true,
		})
		resultObj, ok := r.body["result"].(map[string]any)
		if !ok {
			t.Fatalf("session begin rpc error: %s", r.raw)
		}
		if resultObj["isError"] != false {
			t.Fatalf("session begin %s", r.raw)
		}
		res, ok := resultObj["structuredContent"].(map[string]any)
		if !ok {
			t.Fatalf("session begin no structuredContent: %s", r.raw)
		}
		lease := res["lease"].(map[string]any)
		sess := res["session"].(map[string]any)
		sid := sess["id"].(string)
		if lease["id"] == nil || sess["leaseId"] != lease["id"] {
			t.Fatalf("session/lease mismatch: %s", r.raw)
		}
		// Before 300s the supervisor must not renew.
		h.setClock(sessionStart + 299)
		time.Sleep(300 * time.Millisecond)
		st := tool(sc, "ulp_lease_session_status", map[string]any{"sessionId": sid})
		sres := st.body["result"].(map[string]any)["structuredContent"].(map[string]any)
		if sres["session"].(map[string]any)["renewals"].(float64) != 0 {
			t.Fatalf("renewed before 300s: %s", st.raw)
		}
		// At/after 300s Monolithic0de renews automatically.
		h.setClock(sessionStart + 301)
		deadline := time.Now().Add(3 * time.Second)
		for time.Now().Before(deadline) {
			st = tool(sc, "ulp_lease_session_status", map[string]any{"sessionId": sid})
			sres = st.body["result"].(map[string]any)["structuredContent"].(map[string]any)
			if sres["session"].(map[string]any)["renewals"].(float64) >= 1 {
				break
			}
			time.Sleep(50 * time.Millisecond)
		}
		if sres["session"].(map[string]any)["renewals"].(float64) < 1 {
			t.Fatalf("session did not auto-renew: %s", st.raw)
		}
		cur := sres["lease"].(map[string]any)
		// Ending the session stops renewal and releases the lease.
		r = tool(sc, "ulp_lease_session_end", map[string]any{"sessionId": sid, "reason": "work_complete"})
		if r.body["result"].(map[string]any)["isError"] != false {
			t.Fatalf("session end %s", r.raw)
		}
		st = tool(sc, "ulp_lease_session_status", map[string]any{"sessionId": sid})
		sres = st.body["result"].(map[string]any)["structuredContent"].(map[string]any)
		sessState := sres["session"].(map[string]any)["state"]
		if sessState != "ended" {
			t.Fatalf("session state = %v, want ended: %s", sessState, st.raw)
		}
		if sres["lease"].(map[string]any)["state"] == "active" {
			t.Fatalf("lease still active after session end: %s", st.raw)
		}
		r = tool(sc, "ulp_transaction_authorize", map[string]any{
			"leaseId": cur["id"], "fencing": cur["fencing"], "scope": hfsRepoScope + "/branch:session",
			"revision": hfsRevision, "operation": "test",
		})
		ares := r.body["result"].(map[string]any)["structuredContent"].(map[string]any)
		if ares["allowed"] != false {
			t.Fatalf("mutation authorized after session end: %s", r.raw)
		}
	})
	t.Run("14_living_index_visibility_and_journal", func(t *testing.T) {
		pub := anon.do("GET", "/ulp/v2/index", nil, "")
		auth := verifier.do("GET", "/ulp/v2/index", nil, "")
		count := func(r resp, kind, vis string) int {
			n := 0
			for _, x := range r.body["records"].([]any) {
				m := x.(map[string]any)
				if m["kind"] == kind && (vis == "" || m["visibility"] == vis) {
					n++
				}
			}
			return n
		}
		if count(pub, "evidence", "restricted") != 0 || count(auth, "evidence", "restricted") != 1 || count(pub, "evidence", "public") != 1 || count(pub, "acceptance", "") != 1 {
			t.Fatalf("index pub=%s", pub.raw)
		}
		v := alpha.do("GET", "/ulp/v2/audit/verify", nil, "")
		if v.body["verified"] != true || v.body["entries"].(float64) < 20 {
			t.Fatalf("audit %s", v.raw)
		}
		a := h.cli("audit", "--limit", "500")
		if a["auditVerified"] != true {
			t.Fatal("CLI audit verify failed")
		}
	})
	t.Run("15_interruption_during_concurrent_acquisition", func(t *testing.T) {
		ids := []*client{}
		for i := 0; i < 6; i++ {
			c := h.enrollSigned(fmt.Sprintf("fixture:racer-%d", i))
			h.delegate(c.id, "test")
			ids = append(ids, c)
		}
		var wg sync.WaitGroup
		for _, c := range ids {
			wg.Add(1)
			go func(c *client) {
				defer wg.Done()
				// Requests may legitimately fail with a transport error when the
				// server is killed underneath them; only the post-restart state
				// is asserted.
				c.tryDo("POST", "/ulp/v2/leases", map[string]any{"scope": hfsRepoScope + "/branch:race", "revision": hfsRevision, "operations": []string{"test"}})
			}(c)
		}
		time.Sleep(2 * time.Millisecond)
		h.kill() // hard interruption mid-burst
		wg.Wait()
		h.start()
		r := ids[0].do("GET", "/ulp/v2/conflicts?scope="+hfsRepoScope+"/branch:race", nil, "")
		expect(t, "conflicts after interruption", r, 200, "")
		if n := len(r.body["conflicts"].([]any)); n > 1 {
			t.Fatalf("exclusivity violated after interruption: %d holders", n)
		}
		if v := ids[0].do("GET", "/ulp/v2/audit/verify", nil, ""); v.body["verified"] != true {
			t.Fatalf("journal after interruption %s", v.raw)
		}
	})
	t.Run("16_corrupt_store_fails_closed", func(t *testing.T) {
		h.kill()
		state := filepath.Join(h.dir, "state.json")
		orig, _ := os.ReadFile(state)
		if err := os.WriteFile(state, orig[:len(orig)/2], 0600); err != nil {
			t.Fatal(err)
		}
		cmd := exec.Command(h.bin, "monolithic0de", "serve", "--addr", h.addr)
		cmd.Env = h.env()
		if out, err := cmd.CombinedOutput(); err == nil {
			t.Fatalf("server started on corrupt store: %s", out)
		}
		_ = os.WriteFile(state, orig, 0600)
		h.start()
	})
}

// TestHFS09FixtureSequence demonstrates the commissioned HFS-09 sequence on a
// real local server with a FIXTURE principal bound to the real branch head.
// It is not, and must not be reported as, a ChatGPT lease.
func TestHFS09FixtureSequence(t *testing.T) {
	h := newHarness(t)
	op := h.enrollSigned("fixture:hfs09-operator")
	ver := h.enrollSigned("validator:fixture-02")
	h.delegate("fixture:hfs09-operator", "reconcile", "registry-remediate", "privacy-correct", "revision-validate", "evidence-publish", "test")
	h.delegate("validator:fixture-02", "accept")
	who := op.do("GET", "/ulp/v2/whoami", nil, "")
	expect(t, "delegation discovery", who, 200, "")
	r := op.acquire(hfsScope, "reconcile", "registry-remediate", "privacy-correct", "revision-validate", "test")
	expect(t, "acquire", r, 200, "")
	id, f := lease(r)
	for _, o := range []string{"reconcile", "registry-remediate", "privacy-correct", "revision-validate", "test"} {
		if x := op.do("POST", "/ulp/v2/transactions/validate", map[string]any{"leaseId": id, "fencing": f, "scope": hfsScope, "revision": hfsRevision, "operation": o}, ""); x.body["allowed"] != true {
			t.Fatalf("authorize %s: %s", o, x.raw)
		}
	}
	sum := sha256.Sum256([]byte("hfs09 fixture evidence " + hfsRevision))
	e := op.do("POST", "/ulp/v2/evidence", map[string]any{"leaseId": id, "fencing": f, "kind": "acceptance-evidence", "digest": "sha256:" + hex.EncodeToString(sum[:]), "summary": "fixture sequence", "visibility": "public"}, "")
	expect(t, "evidence", e, 200, "")
	evID := e.body["evidence"].(map[string]any)["id"].(string)
	expect(t, "readback", (&client{h: h}).do("GET", "/ulp/v2/evidence/"+evID, nil, ""), 200, "")
	expect(t, "independent acceptance", ver.do("POST", "/ulp/v2/acceptances", map[string]any{"evidenceId": evID, "verdict": "accept"}, ""), 200, "")
	rel := op.do("POST", "/ulp/v2/leases/"+id+"/release", map[string]any{"fencing": f}, "")
	expect(t, "release", rel, 200, "")
	if rel.body["lease"].(map[string]any)["state"] != "released" {
		t.Fatal("not released")
	}
	idx := (&client{h: h}).do("GET", "/ulp/v2/index", nil, "")
	found := false
	for _, x := range idx.body["records"].([]any) {
		m := x.(map[string]any)
		if m["kind"] == "lease" && m["id"] == id && m["state"] == "released" && m["revision"] == hfsRevision {
			found = true
		}
	}
	if !found {
		t.Fatalf("index readback missing released lease: %s", idx.raw)
	}
}
