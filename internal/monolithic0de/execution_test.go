package monolithic0de

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

func v2TxStore(t *testing.T) (*Store, *v2Clock, *Lease) {
	t.Helper()
	s, clk := v2Store(t)
	enroll(t, s, "agent:tx", "write")
	l, _, _, err := s.AcquireAuthenticated("agent:tx", AcquireV2Request{
		Scope:      hfsScope,
		Revision:   "r1",
		Operations: []string{"write"},
		Executing:  true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.mutate(func(st *State) error {
		st.Resources["res"] = &Resource{ID: "res", Driver: "native", Revision: 0, Value: json.RawMessage("0")}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	return s, clk, l
}

func txReq(lease *Lease, key, resource string, rev int64, params string) ExecuteRequest {
	return ExecuteRequest{
		LeaseID:          lease.ID,
		Fencing:          lease.Fencing,
		Scope:            lease.Scope,
		Revision:         lease.Revision,
		Operation:        "write",
		ResourceID:       resource,
		ExpectedRevision: rev,
		IdempotencyKey:   key,
		Driver:           "native",
		Params:           json.RawMessage(params),
	}
}

func TestExecuteNativeAtomicAndReplay(t *testing.T) {
	s, _, l := v2TxStore(t)
	out, err := s.ExecuteTransaction("agent:tx", txReq(l, "k1", "res", 0, `"v1"`))
	if err != nil || !out.Allowed || !out.Atomic || out.Transaction == nil || out.Transaction.State != "committed" {
		t.Fatalf("first execute: %+v err=%v", out, err)
	}
	if out.Transaction.NewRevision != 1 {
		t.Fatalf("revision = %d", out.Transaction.NewRevision)
	}
	if out.Receipt == nil || out.Receipt.ResourceID != "res" || out.Receipt.ResourceRevision != 1 {
		t.Fatalf("receipt = %+v", out.Receipt)
	}
	_, pub, _ := s.IssuerPublicKey()
	if err := VerifyReceipt(*out.Receipt, pub); err != nil {
		t.Fatalf("receipt verification: %v", err)
	}
	// Replay with the same parameters must not mutate again.
	out2, err := s.ExecuteTransaction("agent:tx", txReq(l, "k1", "res", 0, `"v1"`))
	if err != nil || !out2.Allowed || out2.Transaction.NewRevision != 1 {
		t.Fatalf("replay: %+v err=%v", out2, err)
	}
	res, _ := s.GetResource("res")
	if res.Revision != 1 {
		t.Fatalf("replay mutated resource: rev=%d", res.Revision)
	}
	// Same key with different parameters is a replay conflict.
	if _, err := s.ExecuteTransaction("agent:tx", txReq(l, "k1", "res", 0, `"v2"`)); !errors.Is(err, ErrIdempotencyConflict) {
		t.Fatalf("idempotency conflict: %v", err)
	}
}

func TestExecuteNativeRejectsAfterRevocation(t *testing.T) {
	s, _, l := v2TxStore(t)
	if _, err := s.ExecuteTransaction("agent:tx", txReq(l, "k1", "res", 0, `"v1"`)); err != nil {
		t.Fatal(err)
	}
	if _, err := s.RevokeLease(l.ID, "founder:test", "test"); err != nil {
		t.Fatal(err)
	}
	out, err := s.ExecuteTransaction("agent:tx", txReq(l, "k2", "res", 1, `"v2"`))
	if err == nil || out.Allowed {
		t.Fatalf("execution after revocation must fail: %+v err=%v", out, err)
	}
	res, _ := s.GetResource("res")
	if res.Revision != 1 {
		t.Fatalf("revocation did not prevent commit: rev=%d", res.Revision)
	}
}

func TestExecuteNativeExpiry(t *testing.T) {
	s, clk, l := v2TxStore(t)
	clk.add(601 * time.Second)
	out, err := s.ExecuteTransaction("agent:tx", txReq(l, "k1", "res", 0, `"v1"`))
	if err == nil || out.Allowed {
		t.Fatalf("expired execution must fail: %+v err=%v", out, err)
	}
	res, _ := s.GetResource("res")
	if res.Revision != 0 {
		t.Fatalf("expired execution mutated: rev=%d", res.Revision)
	}
}

func TestExecuteNativeClockRollbackRestricted(t *testing.T) {
	s, clk, l := v2TxStore(t)
	clk.add(601 * time.Second) // lease expires and high-water mark advances
	if _, err := s.ExecuteTransaction("agent:tx", txReq(l, "k1", "res", 0, `"v1"`)); err == nil {
		t.Fatal("expected expiry rejection before rollback")
	}
	clk.set(time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC))
	out, err := s.ExecuteTransaction("agent:tx", txReq(l, "k2", "res", 0, `"v2"`))
	if err == nil || out.Allowed {
		t.Fatalf("clock rollback must fail closed: %+v err=%v", out, err)
	}
	if !errors.Is(err, ErrClockRollback) && !errors.Is(err, ErrRestricted) {
		t.Fatalf("expected rollback/restricted error, got %v", err)
	}
	res, _ := s.GetResource("res")
	if res.Revision != 0 {
		t.Fatalf("rollback reactivated an expired lease: rev=%d", res.Revision)
	}
	// Recovery acknowledgement must not resurrect the expired lease.
	if err := s.ResolveRecovery(true); err != nil {
		t.Fatalf("resolve recovery: %v", err)
	}
	if _, err := s.ExecuteTransaction("agent:tx", txReq(l, "k3", "res", 0, `"v3"`)); err == nil {
		t.Fatal("expired lease must remain terminal after recovery")
	}
}

func TestExecuteNativeParentRevocation(t *testing.T) {
	s, _, parent := v2TxStore(t)
	childScope := hfsScope + "/worker"
	child, _, _, err := s.AcquireAuthenticated("agent:tx", AcquireV2Request{
		Scope: childScope, Revision: "r1", Operations: []string{"write"}, Executing: true, ParentLeaseID: parent.ID,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.ExecuteTransaction("agent:tx", txReq(child, "child1", "res", 0, `"child"`)); err != nil {
		t.Fatalf("child before parent revocation: %v", err)
	}
	if _, err := s.RevokeLease(parent.ID, "founder:test", "test"); err != nil {
		t.Fatal(err)
	}
	out, err := s.ExecuteTransaction("agent:tx", txReq(child, "child2", "res", 1, `"child2"`))
	if err == nil || out.Allowed {
		t.Fatalf("child execution after parent revocation must fail: %+v err=%v", out, err)
	}
}

func TestExecuteNativeDriverMismatch(t *testing.T) {
	s, _, l := v2TxStore(t)
	req := txReq(l, "k1", "res", 0, `"v1"`)
	req.Driver = "external-conditional"
	if _, err := s.ExecuteTransaction("agent:tx", req); !errors.Is(err, ErrDriverMismatch) {
		t.Fatalf("driver substitution: %v", err)
	}
}

func TestExecuteExternalConditionalCommitAndConflict(t *testing.T) {
	s, clk, l := v2TxStore(t)
	path := filepath.Join(t.TempDir(), "res.json")
	if err := os.WriteFile(path, []byte(`{"revision":0,"value":"0"}`), 0600); err != nil {
		t.Fatal(err)
	}
	if err := s.mutate(func(st *State) error {
		st.Resources["ext"] = &Resource{ID: "ext", Driver: "external-conditional", Revision: 0, Path: path}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	req := txReq(l, "k1", "ext", 0, `"v1"`)
	req.Driver = "external-conditional"
	out, err := s.ExecuteTransaction("agent:tx", req)
	if err != nil || !out.Allowed || !out.Atomic {
		t.Fatalf("external commit: %+v err=%v", out, err)
	}
	raw, _ := os.ReadFile(path)
	var filed fileCAS
	if err := json.Unmarshal(raw, &filed); err != nil || filed.Revision != 1 || string(filed.Value) != `"v1"` {
		t.Fatalf("file state: %s err=%v", raw, err)
	}
	// Stale expected revision is rejected by the resource.
	req2 := txReq(l, "k2", "ext", 0, `"v2"`)
	req2.Driver = "external-conditional"
	if _, err := s.ExecuteTransaction("agent:tx", req2); !errors.Is(err, ErrRevisionMismatch) {
		t.Fatalf("stale external revision: %v", err)
	}
	_ = clk
}

func TestExecuteExternalRestrictedDenied(t *testing.T) {
	s, _, l := v2TxStore(t)
	path := filepath.Join(t.TempDir(), "restricted.json")
	os.WriteFile(path, []byte(`{"revision":0,"value":"0"}`), 0600)
	s.mutate(func(st *State) error {
		st.Resources["restricted"] = &Resource{ID: "restricted", Driver: "external-restricted", Revision: 0, Path: path}
		return nil
	})
	req := txReq(l, "k1", "restricted", 0, `"v1"`)
	req.Driver = "external-restricted"
	out, err := s.ExecuteTransaction("agent:tx", req)
	if err != nil || out.Allowed || out.Atomic {
		t.Fatalf("non-atomic resource must be denied: %+v err=%v", out, err)
	}
	if out.Reason != "non_atomic_resource" {
		t.Fatalf("reason = %q", out.Reason)
	}
	raw, _ := os.ReadFile(path)
	var filed fileCAS
	json.Unmarshal(raw, &filed)
	if filed.Revision != 0 {
		t.Fatalf("restricted resource mutated: %s", raw)
	}
}

func TestExecuteConcurrentCommitAndRevocation(t *testing.T) {
	s, _, l := v2TxStore(t)
	const n = 20
	if err := s.mutate(func(st *State) error {
		for i := 0; i < n; i++ {
			id := fmt.Sprintf("res%d", i)
			st.Resources[id] = &Resource{ID: id, Driver: "native", Revision: 0}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	run := func(i int) error {
		res := fmt.Sprintf("res%d", i)
		_, err := s.ExecuteTransaction("agent:tx", txReq(l, fmt.Sprintf("k%d", i), res, 0, fmt.Sprintf(`"v%d"`, i)))
		return err
	}
	var wg sync.WaitGroup
	results := make([]error, n)
	for i := 0; i < 5; i++ {
		wg.Add(1)
		go func(i int) { defer wg.Done(); results[i] = run(i) }(i)
	}
	deadline := time.Now().Add(3 * time.Second)
	committed := 0
	for time.Now().Before(deadline) && committed < 5 {
		committed = 0
		for i := 0; i < 5; i++ {
			if r, err := s.GetResource(fmt.Sprintf("res%d", i)); err == nil && r.Revision == 1 {
				committed++
			}
		}
		if committed < 5 {
			time.Sleep(2 * time.Millisecond)
		}
	}
	if committed != 5 {
		t.Fatalf("expected 5 commits before revocation, got %d", committed)
	}
	if _, err := s.RevokeLease(l.ID, "founder:test", "test"); err != nil {
		t.Fatal(err)
	}
	for i := 5; i < n; i++ {
		wg.Add(1)
		go func(i int) { defer wg.Done(); results[i] = run(i) }(i)
	}
	wg.Wait()
	committed, denied := 0, 0
	for _, err := range results {
		if err == nil {
			committed++
		} else {
			denied++
		}
	}
	if committed < 5 {
		t.Fatalf("commits before revocation lost: %d", committed)
	}
	if denied == 0 {
		t.Fatal("expected denials after revocation")
	}
	if _, err := s.ExecuteTransaction("agent:tx", txReq(l, "final", "res-final", 0, `"final"`)); err == nil {
		t.Fatal("execution after revocation completed")
	}
}
func (c *v2Clock) set(t time.Time) {
	c.mu.Lock()
	c.t = t
	c.mu.Unlock()
}

func TestExecuteStaleFencing(t *testing.T) {
	s, _, l := v2TxStore(t)
	// Simulate a competing issuance advancing the scope fencing while the old
	// lease remains active.
	if err := s.mutate(func(st *State) error {
		st.ScopeFencing[l.Scope] = l.Fencing + 1
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.ExecuteTransaction("agent:tx", txReq(l, "old", "res", 0, `"old"`)); !errors.Is(err, ErrStaleFencing) {
		t.Fatalf("old fencing: %v", err)
	}
	if _, _, err := s.ReleaseAuthenticated("agent:tx", l.ID, l.Fencing, ""); err != nil {
		t.Fatal(err)
	}
	// A lease issued under the new fencing is valid.
	l2, _, _, err := s.AcquireAuthenticated("agent:tx", AcquireV2Request{
		Scope: hfsScope, Revision: "r1", Operations: []string{"write"}, Executing: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.ExecuteTransaction("agent:tx", txReq(l2, "new", "res", 0, `"new"`)); err != nil {
		t.Fatalf("new fencing: %v", err)
	}
}

func TestExecuteConcurrentLeaseIssuance(t *testing.T) {
	s, _, l := v2TxStore(t)
	if _, _, err := s.ReleaseAuthenticated("agent:tx", l.ID, l.Fencing, ""); err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	var mu sync.Mutex
	successes, failures := 0, 0
	for i := 0; i < 10; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, _, _, err := s.AcquireAuthenticated("agent:tx", AcquireV2Request{
				Scope: hfsScope, Revision: "r1", Operations: []string{"write"}, Executing: true,
			})
			mu.Lock()
			defer mu.Unlock()
			if err == nil {
				successes++
			} else {
				failures++
			}
		}()
	}
	wg.Wait()
	if successes != 1 || failures != 9 {
		t.Fatalf("issuance: successes=%d failures=%d", successes, failures)
	}
}

func TestExecuteExternalReconcileCommitted(t *testing.T) {
	s, _, l := v2TxStore(t)
	path := filepath.Join(t.TempDir(), "ext.json")
	os.WriteFile(path, []byte(`{"revision":0,"value":"0"}`), 0600)
	s.mutate(func(st *State) error {
		st.Resources["ext2"] = &Resource{ID: "ext2", Driver: "external-conditional", Revision: 0, Path: path}
		return nil
	})
	req := txReq(l, "crash1", "ext2", 0, `"v1"`)
	req.Driver = "external-conditional"
	now := time.Now()
	tx := newTransaction(req, l, "agent:tx", "prepared", now, "")
	tx.NewRevision = 1
	s.mutate(func(st *State) error {
		st.Transactions["crash1"] = tx
		return nil
	})
	// Simulate the external conditional write landing before the crash.
	if err := commitFileCAS(path, 0, 1, tx.Params); err != nil {
		t.Fatal(err)
	}
	got, err := s.ReconcileTransaction("crash1")
	if err != nil || got.State != "committed" {
		t.Fatalf("reconcile committed: %+v err=%v", got, err)
	}
	res, _ := s.GetResource("ext2")
	if res.Revision != 1 || string(res.Value) != `"v1"` {
		t.Fatalf("resource not reconciled: %+v", res)
	}
}

func TestExecuteExternalReconcileAborted(t *testing.T) {
	s, _, l := v2TxStore(t)
	path := filepath.Join(t.TempDir(), "ext2.json")
	os.WriteFile(path, []byte(`{"revision":0,"value":"0"}`), 0600)
	s.mutate(func(st *State) error {
		st.Resources["ext3"] = &Resource{ID: "ext3", Driver: "external-conditional", Revision: 0, Path: path}
		return nil
	})
	req := txReq(l, "crash2", "ext3", 0, `"v1"`)
	req.Driver = "external-conditional"
	tx := newTransaction(req, l, "agent:tx", "prepared", time.Now(), "")
	tx.NewRevision = 1
	s.mutate(func(st *State) error {
		st.Transactions["crash2"] = tx
		return nil
	})
	got, err := s.ReconcileTransaction("crash2")
	if err != nil || got.State != "aborted" {
		t.Fatalf("reconcile aborted: %+v err=%v", got, err)
	}
}

func TestExecuteStaleStateRestorationGuardedByAnchor(t *testing.T) {
	s, clk, l := v2TxStore(t)
	if _, err := s.ExecuteTransaction("agent:tx", txReq(l, "k1", "res", 0, `"v1"`)); err != nil {
		t.Fatal(err)
	}
	stateCopy, err := os.ReadFile(filepath.Join(s.dir, "state.json"))
	if err != nil {
		t.Fatal(err)
	}
	clk.add(301 * time.Second)
	if _, _, err := s.ReleaseAuthenticated("agent:tx", l.ID, l.Fencing, ""); err != nil {
		t.Fatal(err)
	}
	renewed, _, _, err := s.AcquireAuthenticated("agent:tx", AcquireV2Request{
		Scope: hfsScope, Revision: "r1", Operations: []string{"write"}, Executing: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.ExecuteTransaction("agent:tx", txReq(renewed, "k2", "res", 1, `"v2"`)); err != nil {
		t.Fatal(err)
	}
	// Restore an older state but keep the newer temporal anchor.
	if err := os.WriteFile(filepath.Join(s.dir, "state.json"), stateCopy, 0600); err != nil {
		t.Fatal(err)
	}
	clk.set(time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC))
	s2, err := Open(s.dir, clk.now)
	if err != nil {
		t.Fatal(err)
	}
	if st, err := s2.readState(); err == nil {
		if oldLease, ok := st.Leases[l.ID]; ok {
			t.Logf("restored lease expiry=%s now=%s restricted=%v maxSeen=%s", oldLease.ExpiresAt, clk.now(), st.Restricted, st.MaxSeenAt)
		} else {
			t.Logf("lease %s not in restored state", l.ID)
		}
	}
	// The old lease exists in the old state, but the anchor prevents trusting it.
	if _, err := s2.ExecuteTransaction("agent:tx", txReq(l, "k3", "res", 0, `"v3"`)); err == nil {
		t.Fatal("stale state restoration was trusted")
	}
}

func TestValidateLeasePublicationBinding(t *testing.T) {
	s, _, l := v2TxStore(t)
	if _, err := s.ValidateLease("agent:tx", l.ID, l.Fencing, l.Scope, l.Revision, "write"); err != nil {
		t.Fatalf("valid lease: %v", err)
	}
	if _, err := s.ValidateLease("agent:tx", l.ID, l.Fencing, l.Scope, l.Revision, "git:push"); !errors.Is(err, ErrOperationDenied) {
		t.Fatalf("wrong operation: %v", err)
	}
	if _, err := s.ValidateLease("agent:tx", l.ID, l.Fencing, l.Scope, "r2", "write"); !errors.Is(err, ErrRevisionMismatch) {
		t.Fatalf("wrong revision: %v", err)
	}
	if _, err := s.RevokeLease(l.ID, "founder:test", "test"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.ValidateLease("agent:tx", l.ID, l.Fencing, l.Scope, l.Revision, "write"); err == nil {
		t.Fatal("revoked lease validated")
	}
}
