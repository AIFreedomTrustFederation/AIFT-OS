package monolithic0de

import (
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

type v2Clock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *v2Clock) now() time.Time      { c.mu.Lock(); defer c.mu.Unlock(); return c.t }
func (c *v2Clock) add(d time.Duration) { c.mu.Lock(); c.t = c.t.Add(d); c.mu.Unlock() }

const hfsScope = "repo:AIFreedomTrustFederation/AIFT-OS/branch:feat/hfs09-1-federation-reconciliation"

func v2Store(t *testing.T) (*Store, *v2Clock) {
	t.Helper()
	clk := &v2Clock{t: time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)}
	s, err := Open(t.TempDir(), clk.now)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.InitIssuer(); err != nil {
		t.Fatal(err)
	}
	return s, clk
}

func enroll(t *testing.T, s *Store, id string, ops ...string) (ed25519.PrivateKey, string) {
	t.Helper()
	pub, priv, _ := ed25519.GenerateKey(rand.Reader)
	tok := base64.RawURLEncoding.EncodeToString(append([]byte(id), make([]byte, 32)...))
	if _, err := s.EnrollPrincipal(id, strings.SplitN(id, ":", 2)[0], id, base64.StdEncoding.EncodeToString(pub), HashToken(tok), "founder:test"); err != nil {
		t.Fatal(err)
	}
	if len(ops) > 0 {
		if _, _, err := s.GrantDelegation(id, []string{"repo:AIFreedomTrustFederation/AIFT-OS"}, ops, 0, 0, "founder:test", "test"); err != nil {
			t.Fatal(err)
		}
	}
	return priv, tok
}

func TestULP002AcquireRenewPolicy(t *testing.T) {
	s, clk := v2Store(t)
	enroll(t, s, "agent:chatgpt", "reconcile", "test")
	l, rc, _, err := s.AcquireAuthenticated("agent:chatgpt", AcquireV2Request{Scope: hfsScope, Revision: "240b52b", Operations: []string{"test", "reconcile"}, Executing: true})
	if err != nil {
		t.Fatal(err)
	}
	if l.ExpiresAt.Sub(l.IssuedAt) != 600*time.Second || l.DelegationID == "" || l.Fencing != 1 {
		t.Fatalf("lease %+v", l)
	}
	_, pub, _ := s.IssuerPublicKey()
	if err := VerifyReceipt(rc, pub); err != nil {
		t.Fatal(err)
	}
	rc.Fencing = 9
	if VerifyReceipt(rc, pub) == nil {
		t.Fatal("tampered receipt verified")
	}
	clk.add(299 * time.Second)
	if _, _, err := s.RenewAuthenticated("agent:chatgpt", l.ID, l.Fencing, true, ""); !errors.Is(err, ErrRenewTooEarly) {
		t.Fatalf("early renew: %v", err)
	}
	clk.add(time.Second)
	if _, _, err := s.RenewAuthenticated("agent:chatgpt", l.ID, l.Fencing, false, ""); !errors.Is(err, ErrNotExecuting) {
		t.Fatalf("idle renew: %v", err)
	}
	// The 600-second maximum lifetime is cumulative: a renewal at 300s cannot
	// extend the lease past issuance + 600s.
	if _, _, err := s.RenewAuthenticated("agent:chatgpt", l.ID, l.Fencing, true, ""); !errors.Is(err, ErrLifetimeExceeded) {
		t.Fatalf("renewal past the 600s cap: %v", err)
	}
	st, err := s.readState()
	if err != nil {
		t.Fatal(err)
	}
	if l2 := st.Leases[l.ID]; l2.ExpiresAt.After(l.IssuedAt.Add(600 * time.Second)) {
		t.Fatalf("lease lifetime exceeded cap: %+v", l2)
	}
	// ULP-001 unauthenticated paths cannot renew, release or check a ULP-002 lease.
	if _, err := s.Renew(RenewRequest{LeaseID: l.ID, Holder: "agent:chatgpt", Fencing: l.Fencing}); err == nil {
		t.Fatal("ULP-001 renew of ULP-002 lease allowed")
	}
	if _, err := s.Release(ReleaseRequest{LeaseID: l.ID, Holder: "agent:chatgpt", Fencing: l.Fencing}); err == nil {
		t.Fatal("ULP-001 release of ULP-002 lease allowed")
	}
	if d, _ := s.CheckMutation(MutationRequest{LeaseID: l.ID, Holder: "agent:chatgpt", Fencing: l.Fencing, Scope: hfsScope, Revision: "240b52b"}); d.Allowed {
		t.Fatal("ULP-001 check of ULP-002 lease allowed")
	}
	if _, _, err := s.Acquire(AcquireRequest{Holder: "agent:chatgpt", Scope: hfsScope + "/x", Revision: "240b52b"}); !errors.Is(err, ErrScopeBusy) {
		t.Fatalf("ULP-001 overlapping acquire: %v", err)
	}
}

func TestULP002Rejections(t *testing.T) {
	s, clk := v2Store(t)
	enroll(t, s, "agent:chatgpt", "reconcile")
	enroll(t, s, "agent:grok", "reconcile")
	if _, _, _, err := s.AcquireAuthenticated("agent:unknown", AcquireV2Request{Scope: hfsScope, Revision: "r", Operations: []string{"reconcile"}}); !errors.Is(err, ErrUnauthenticated) {
		t.Fatalf("unknown principal: %v", err)
	}
	if _, _, _, err := s.AcquireAuthenticated("agent:chatgpt", AcquireV2Request{Scope: hfsScope, Revision: "r", Operations: []string{"deploy"}}); !errors.Is(err, ErrNotDelegated) {
		t.Fatalf("undelegated op: %v", err)
	}
	if _, _, _, err := s.AcquireAuthenticated("agent:chatgpt", AcquireV2Request{Scope: "repo:AIFreedomTrustFederation/VPS", Revision: "r", Operations: []string{"reconcile"}}); !errors.Is(err, ErrNotDelegated) {
		t.Fatalf("undelegated scope: %v", err)
	}
	if _, _, _, err := s.AcquireAuthenticated("agent:chatgpt", AcquireV2Request{Scope: hfsScope, Revision: "r", Operations: []string{"*"}}); !errors.Is(err, ErrInvalidRequest) {
		t.Fatalf("wildcard: %v", err)
	}
	l, _, _, err := s.AcquireAuthenticated("agent:chatgpt", AcquireV2Request{Scope: hfsScope, Revision: "r1", Operations: []string{"reconcile"}})
	if err != nil {
		t.Fatal(err)
	}
	for _, sc := range []string{hfsScope, hfsScope + "/path:tools", "repo:AIFreedomTrustFederation/AIFT-OS"} {
		if _, _, _, err := s.AcquireAuthenticated("agent:grok", AcquireV2Request{Scope: sc, Revision: "r1", Operations: []string{"reconcile"}}); !errors.Is(err, ErrScopeBusy) {
			t.Fatalf("overlap %s: %v", sc, err)
		}
	}
	tx := func(p string, f int64, rev, op string) MutationDecision {
		d, _, err := s.AuthorizeTransaction(p, TransactionRequest{LeaseID: l.ID, Fencing: f, Scope: hfsScope, Revision: rev, Operation: op})
		if err != nil {
			t.Fatal(err)
		}
		return d
	}
	if d := tx("agent:chatgpt", l.Fencing, "r1", "reconcile"); !d.Allowed {
		t.Fatalf("valid tx denied: %s", d.Reason)
	}
	if d := tx("agent:chatgpt", l.Fencing, "r2", "reconcile"); d.Reason != "revision_mismatch" {
		t.Fatalf("changed revision: %+v", d)
	}
	if d := tx("agent:chatgpt", l.Fencing+1, "r1", "reconcile"); d.Reason != "stale_fencing" {
		t.Fatalf("stale fence: %+v", d)
	}
	if d := tx("agent:grok", l.Fencing, "r1", "reconcile"); d.Reason != "holder_mismatch" {
		t.Fatalf("other principal: %+v", d)
	}
	if d := tx("agent:chatgpt", l.Fencing, "r1", "merge"); d.Reason != "operation_not_bound" {
		t.Fatalf("unbound op: %+v", d)
	}
	clk.add(600 * time.Second)
	if d := tx("agent:chatgpt", l.Fencing, "r1", "reconcile"); d.Reason != "expired" {
		t.Fatalf("expired: %+v", d)
	}
	if _, _, err := s.RenewAuthenticated("agent:chatgpt", l.ID, l.Fencing, true, ""); !errors.Is(err, ErrExpired) {
		t.Fatalf("expired renew: %v", err)
	}
	// Cross-agent transfer after expiry: new holder gets a higher fence.
	l2, _, _, err := s.AcquireAuthenticated("agent:grok", AcquireV2Request{Scope: hfsScope, Revision: "r1", Operations: []string{"reconcile"}})
	if err != nil || l2.Fencing != l.Fencing+1 {
		t.Fatalf("transfer: %v %+v", err, l2)
	}
}

func TestULP002RevocationCascadesImmediately(t *testing.T) {
	s, _ := v2Store(t)
	enroll(t, s, "agent:chatgpt")
	d, _, err := s.GrantDelegation("agent:chatgpt", []string{"repo:AIFreedomTrustFederation/AIFT-OS"}, []string{"reconcile", "test"}, 0, 2, "founder:test", "t")
	if err != nil {
		t.Fatal(err)
	}
	p, _, _, err := s.AcquireAuthenticated("agent:chatgpt", AcquireV2Request{Scope: hfsScope, Revision: "r", Operations: []string{"reconcile", "test"}})
	if err != nil {
		t.Fatal(err)
	}
	if _, _, _, err := s.AcquireAuthenticated("agent:chatgpt", AcquireV2Request{Scope: hfsScope + "/task:a", Revision: "r", Operations: []string{"deploy"}, ParentLeaseID: p.ID}); err == nil {
		t.Fatal("child exceeded parent operations")
	}
	c, _, _, err := s.AcquireAuthenticated("agent:chatgpt", AcquireV2Request{Scope: hfsScope + "/task:a", Revision: "r", Operations: []string{"test"}, ParentLeaseID: p.ID})
	if err != nil || c.Depth != 1 || !c.ExpiresAt.Equal(p.ExpiresAt) {
		t.Fatalf("child: %v %+v", err, c)
	}
	n, err := s.RevokeDelegation(d.ID, "founder:test", "test")
	if err != nil || n != 2 {
		t.Fatalf("revoke n=%d err=%v", n, err)
	}
	for _, id := range []string{p.ID, c.ID} {
		l, _ := s.Inspect(id)
		if l.State != "revoked" {
			t.Fatalf("lease %s state %s", id, l.State)
		}
	}
	dd, _, _ := s.AuthorizeTransaction("agent:chatgpt", TransactionRequest{LeaseID: c.ID, Fencing: c.Fencing, Scope: c.Scope, Revision: "r", Operation: "test"})
	if dd.Allowed {
		t.Fatal("revoked child authorized")
	}
	if _, _, _, err := s.AcquireAuthenticated("agent:chatgpt", AcquireV2Request{Scope: hfsScope, Revision: "r", Operations: []string{"test"}}); !errors.Is(err, ErrNotDelegated) {
		t.Fatalf("post-revocation acquire: %v", err)
	}
	if err := s.VerifyAudit(); err != nil {
		t.Fatal(err)
	}
}

func TestULP002SignedAuthReplayAndBearer(t *testing.T) {
	s, clk := v2Store(t)
	priv, tok := enroll(t, s, "agent:chatgpt")
	ts := clk.now().Format(time.RFC3339)
	msg := SigningMessage("POST", "/ulp/v2/leases", ts, "nonce-0123456789abcdef", "00")
	c := Credentials{Principal: "agent:chatgpt", Timestamp: ts, Nonce: "nonce-0123456789abcdef", Signature: base64.StdEncoding.EncodeToString(ed25519.Sign(priv, msg)), Method: "POST", Path: "/ulp/v2/leases", BodyDigest: "00"}
	if id, err := s.Authenticate(c); err != nil || id != "agent:chatgpt" {
		t.Fatalf("auth %v", err)
	}
	if _, err := s.Authenticate(c); !errors.Is(err, ErrReplay) {
		t.Fatalf("replay: %v", err)
	}
	c2 := c
	c2.Nonce = "nonce-different-000000"
	if _, err := s.Authenticate(c2); !errors.Is(err, ErrUnauthenticated) {
		t.Fatalf("bad sig: %v", err)
	}
	if id, err := s.Authenticate(Credentials{Bearer: tok}); err != nil || id != "agent:chatgpt" {
		t.Fatalf("bearer: %v", err)
	}
	if _, err := s.Authenticate(Credentials{Bearer: tok + "x"}); !errors.Is(err, ErrUnauthenticated) {
		t.Fatal("wrong bearer accepted")
	}
	if _, err := s.RevokePrincipal("agent:chatgpt", "founder:test", "t"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Authenticate(Credentials{Bearer: tok}); !errors.Is(err, ErrRevoked) {
		t.Fatalf("revoked bearer: %v", err)
	}
}

func TestULP002EvidenceAcceptancePrivacy(t *testing.T) {
	s, _ := v2Store(t)
	enroll(t, s, "agent:chatgpt", "reconcile")
	enroll(t, s, "validator:01", OpAccept)
	enroll(t, s, "agent:other", "reconcile")
	l, _, _, _ := s.AcquireAuthenticated("agent:chatgpt", AcquireV2Request{Scope: hfsScope, Revision: "r", Operations: []string{"reconcile"}})
	dg := "sha256:" + strings.Repeat("ab", 32)
	if _, _, err := s.PublishEvidence("agent:chatgpt", EvidenceRequest{LeaseID: l.ID, Fencing: l.Fencing, Kind: "test-report", Digest: dg, Summary: "token=" + "ghp_" + strings.Repeat("A", 36)}); !errors.Is(err, ErrPrivateData) {
		t.Fatalf("secret evidence: %v", err)
	}
	e, _, err := s.PublishEvidence("agent:chatgpt", EvidenceRequest{LeaseID: l.ID, Fencing: l.Fencing, Kind: "test-report", Digest: dg, Summary: "7 passed", Visibility: "restricted"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.ReadEvidence(e.ID, ""); !errors.Is(err, ErrNotFound) {
		t.Fatal("restricted evidence visible anonymously")
	}
	if _, _, err := s.AcceptEvidence("agent:chatgpt", e.ID, "accept", ""); !errors.Is(err, ErrSelfAcceptance) {
		t.Fatalf("self acceptance: %v", err)
	}
	if _, _, err := s.AcceptEvidence("agent:other", e.ID, "accept", ""); !errors.Is(err, ErrNotDelegated) {
		t.Fatalf("undelegated acceptance: %v", err)
	}
	if _, _, err := s.AcceptEvidence("validator:01", e.ID, "accept", "rerun 7/7"); err != nil {
		t.Fatal(err)
	}
	anon, _ := s.LivingIndex("")
	for _, r := range anon {
		if r.Kind == "evidence" || r.Kind == "acceptance" {
			t.Fatalf("restricted record in public index: %+v", r)
		}
	}
	authed, _ := s.LivingIndex("validator:01")
	kinds := map[string]int{}
	for _, r := range authed {
		kinds[r.Kind]++
	}
	if kinds["evidence"] != 1 || kinds["acceptance"] != 1 || kinds["lease"] != 1 || kinds["delegation"] != 3 {
		t.Fatalf("index kinds %v", kinds)
	}
}

func TestULP002IssuerUnavailableFailsClosed(t *testing.T) {
	clk := &v2Clock{t: time.Now()}
	s, _ := Open(t.TempDir(), clk.now)
	if _, err := s.EnrollPrincipal("agent:chatgpt", "agent", "", "", HashToken(strings.Repeat("x", 40)), "founder:test"); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.GrantDelegation("agent:chatgpt", []string{"repo:a/b"}, []string{"x"}, 0, 0, "founder:test", ""); !errors.Is(err, ErrIssuerUnavailable) {
		t.Fatalf("grant without issuer: %v", err)
	}
	if _, _, _, err := s.AcquireAuthenticated("agent:chatgpt", AcquireV2Request{Scope: "repo:a/b", Revision: "r", Operations: []string{"x"}}); !errors.Is(err, ErrIssuerUnavailable) {
		t.Fatalf("acquire without issuer: %v", err)
	}
}

func TestULP002ConcurrentAcquireAndRenewRace(t *testing.T) {
	s, clk := v2Store(t)
	ids := []string{"agent:chatgpt", "agent:grok", "agent:hermes", "agent:claude", "validator:01", "validator:02", "validator:03", "validator:04"}
	for _, id := range ids {
		enroll(t, s, id, "reconcile")
	}
	var wg sync.WaitGroup
	var mu sync.Mutex
	won := []*Lease{}
	for _, id := range ids {
		wg.Add(1)
		go func(id string) {
			defer wg.Done()
			l, _, _, err := s.AcquireAuthenticated(id, AcquireV2Request{Scope: hfsScope, Revision: "r", Operations: []string{"reconcile"}, Executing: true})
			if err == nil {
				mu.Lock()
				won = append(won, l)
				mu.Unlock()
			}
		}(id)
	}
	wg.Wait()
	if len(won) != 1 {
		t.Fatalf("winners %d", len(won))
	}
	l := won[0]
	clk.add(301 * time.Second)
	ok := 0
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, _, err := s.RenewAuthenticated(l.Holder, l.ID, l.Fencing, true, ""); err == nil {
				mu.Lock()
				ok++
				mu.Unlock()
			}
		}()
	}
	wg.Wait()
	if ok != 0 {
		t.Fatalf("renewal race: %d renewals succeeded, want 0 past the 600s cap", ok)
	}
}

func TestULP002InterruptedLockHolderRecovery(t *testing.T) {
	s, _ := v2Store(t)
	enroll(t, s, "agent:chatgpt", "reconcile")
	dead := exec.Command("true")
	if err := dead.Run(); err != nil {
		t.Skip("no 'true' binary")
	}
	lockPath := filepath.Join(s.dir, "lock")
	// A hard-killed holder: lock file names a process that no longer exists.
	if err := os.WriteFile(lockPath, []byte(fmt.Sprintf("%d %d\n", dead.Process.Pid, time.Now().UnixNano())), 0600); err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	if _, _, _, err := s.AcquireAuthenticated("agent:chatgpt", AcquireV2Request{Scope: hfsScope, Revision: "r", Operations: []string{"reconcile"}}); err != nil {
		t.Fatalf("acquire after dead holder: %v", err)
	}
	if time.Since(start) > time.Second {
		t.Fatalf("dead-holder takeover took %s", time.Since(start))
	}
	// A live holder (our parent process) is never taken over early.
	if err := os.WriteFile(lockPath, []byte(fmt.Sprintf("%d %d\n", os.Getppid(), time.Now().UnixNano())), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := s.ExpireDue(); err != ErrStoreBusy {
		t.Fatalf("live holder lock taken over: %v", err)
	}
	_ = os.Remove(lockPath)
}
