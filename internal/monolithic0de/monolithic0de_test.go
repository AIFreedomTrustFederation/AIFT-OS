package monolithic0de

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

type fakeClock struct {
	mu sync.Mutex
	t  time.Time
}

func newFakeClock() *fakeClock {
	return &fakeClock{t: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)}
}

func (c *fakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *fakeClock) Advance(d time.Duration) {
	c.mu.Lock()
	c.t = c.t.Add(d)
	c.mu.Unlock()
}

func newStore(t *testing.T) (*Store, *fakeClock) {
	t.Helper()
	clock := newFakeClock()
	s, err := Open(t.TempDir(), clock.Now)
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	return s, clock
}

func acquire(t *testing.T, s *Store, holder, scope, rev string, reqID string) *Lease {
	t.Helper()
	l, result, err := s.Acquire(AcquireRequest{RequestID: reqID, Holder: holder, Scope: scope, Revision: rev})
	if err != nil {
		t.Fatalf("acquire %s/%s: %v", holder, scope, err)
	}
	if result != "acquired" {
		t.Fatalf("acquire result = %q, want acquired", result)
	}
	return l
}

func TestStandardLeaseIsExactly600Seconds(t *testing.T) {
	s, clock := newStore(t)
	l := acquire(t, s, "validator:alice", "repo:astra", "rev-1", "req-1")
	if got := l.ExpiresAt.Sub(l.IssuedAt); got != StandardLease {
		t.Fatalf("lease duration = %s, want exactly %s", got, StandardLease)
	}
	if l.Fencing != 1 {
		t.Fatalf("fencing = %d, want 1", l.Fencing)
	}
	if _, err := s.Inspect(l.ID); err != nil {
		t.Fatalf("inspect: %v", err)
	}
	// TTL above the standard is rejected.
	if _, _, err := s.Acquire(AcquireRequest{Holder: "h", Scope: "s", Revision: "r", TTL: StandardLease + time.Second}); !errors.Is(err, ErrInvalidRequest) {
		t.Fatalf("TTL > standard err = %v, want ErrInvalidRequest", err)
	}
	clock.Advance(time.Second)
}

func TestConcurrentAcquisitionIsExclusive(t *testing.T) {
	s, _ := newStore(t)
	const n = 32
	var wg sync.WaitGroup
	errs := make([]error, n)
	leases := make([]*Lease, n)
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			leases[i], _, errs[i] = s.Acquire(AcquireRequest{
				RequestID: string(rune('a'+i%26)) + string(rune('0'+i/26)),
				Holder:    "validator:alice",
				Scope:     "repo:astra",
				Revision:  "rev-1",
			})
		}(i)
	}
	wg.Wait()
	winner := 0
	var winnerLease *Lease
	for i, err := range errs {
		if err == nil {
			winner++
			winnerLease = leases[i]
			if leases[i] == nil || leases[i].Fencing != 1 {
				t.Fatalf("winner lease = %+v, want fencing 1", leases[i])
			}
			continue
		}
		if !errors.Is(err, ErrScopeBusy) {
			t.Fatalf("goroutine %d err = %v, want ErrScopeBusy", i, err)
		}
	}
	if winner != 1 || winnerLease == nil {
		t.Fatalf("winners = %d, want exactly 1", winner)
	}
	// Release and re-acquire: fencing advances and the old holder is stale.
	if _, err := s.Release(ReleaseRequest{LeaseID: winnerLease.ID, Holder: "validator:alice", Fencing: 1}); err != nil {
		t.Fatalf("release: %v", err)
	}
	next := acquire(t, s, "validator:bob", "repo:astra", "rev-2", "req-next")
	if next.Fencing != 2 {
		t.Fatalf("next fencing = %d, want 2", next.Fencing)
	}
	d, _ := s.CheckMutation(MutationRequest{LeaseID: winnerLease.ID, Holder: "validator:alice", Fencing: 1, Scope: "repo:astra", Revision: "rev-1"})
	if d.Allowed {
		t.Fatalf("released lease allowed mutation")
	}
}

func TestExpiryDuringExecutionRejectsStaleHolder(t *testing.T) {
	s, clock := newStore(t)
	l := acquire(t, s, "validator:alice", "repo:astra", "rev-1", "req-1")
	clock.Advance(StandardLease + time.Second)

	d, err := s.CheckMutation(MutationRequest{LeaseID: l.ID, Holder: l.Holder, Fencing: l.Fencing, Scope: l.Scope, Revision: l.Revision})
	if err != nil {
		t.Fatalf("check: %v", err)
	}
	if d.Allowed || d.Reason != "expired" {
		t.Fatalf("decision = %+v, want denied expired", d)
	}
	if _, err := s.Renew(RenewRequest{LeaseID: l.ID, Holder: l.Holder, Fencing: l.Fencing}); !errors.Is(err, ErrExpired) {
		t.Fatalf("renew after expiry err = %v, want ErrExpired", err)
	}
	// Scope is free and the fencing advances; the old token is never reusable.
	l2 := acquire(t, s, "validator:bob", "repo:astra", "rev-2", "req-2")
	if l2.Fencing != 2 {
		t.Fatalf("new fencing = %d, want 2", l2.Fencing)
	}
	old, _ := s.CheckMutation(MutationRequest{LeaseID: l2.ID, Holder: l2.Holder, Fencing: 1, Scope: l2.Scope, Revision: l2.Revision})
	if old.Allowed || old.Reason != "stale_fencing" {
		t.Fatalf("old fencing decision = %+v, want denied stale_fencing", old)
	}
	cur, _ := s.CheckMutation(MutationRequest{LeaseID: l2.ID, Holder: l2.Holder, Fencing: l2.Fencing, Scope: l2.Scope, Revision: l2.Revision})
	if !cur.Allowed {
		t.Fatalf("current lease denied: %+v", cur)
	}
}

func TestBoundedRenewalAndLifetime(t *testing.T) {
	s, clock := newStore(t)
	l, _, _ := s.Acquire(AcquireRequest{Holder: "h", Scope: "s", Revision: "r", MaxRenewals: 1, MaxLifetime: 2 * StandardLease})
	clock.Advance(100 * time.Second)
	if _, err := s.Renew(RenewRequest{LeaseID: l.ID, Holder: l.Holder, Fencing: l.Fencing}); err != nil {
		t.Fatalf("first renewal: %v", err)
	}
	if _, err := s.Renew(RenewRequest{LeaseID: l.ID, Holder: l.Holder, Fencing: l.Fencing}); !errors.Is(err, ErrRenewalsExceeded) {
		t.Fatalf("second renewal err = %v, want ErrRenewalsExceeded", err)
	}

	// Absolute lifetime cap.
	l2, _, _ := s.Acquire(AcquireRequest{Holder: "h", Scope: "s2", Revision: "r", MaxRenewals: 5, MaxLifetime: 1000 * time.Second})
	clock.Advance(400 * time.Second)
	if _, err := s.Renew(RenewRequest{LeaseID: l2.ID, Holder: l2.Holder, Fencing: l2.Fencing}); err != nil {
		t.Fatalf("renewal at lifetime edge: %v", err)
	}
	clock.Advance(200 * time.Second)
	if _, err := s.Renew(RenewRequest{LeaseID: l2.ID, Holder: l2.Holder, Fencing: l2.Fencing}); !errors.Is(err, ErrLifetimeExceeded) {
		t.Fatalf("lifetime renewal err = %v, want ErrLifetimeExceeded", err)
	}
}

func TestStaleHolderWrongHolderScopeAndRevisionRejected(t *testing.T) {
	s, _ := newStore(t)
	l := acquire(t, s, "validator:alice", "repo:astra", "rev-1", "req-1")
	cases := []struct {
		name   string
		req    MutationRequest
		reason string
	}{
		{"wrong holder", MutationRequest{LeaseID: l.ID, Holder: "validator:bob", Fencing: l.Fencing, Scope: l.Scope, Revision: l.Revision}, "holder_mismatch"},
		{"wrong scope", MutationRequest{LeaseID: l.ID, Holder: l.Holder, Fencing: l.Fencing, Scope: "repo:other", Revision: l.Revision}, "scope_mismatch"},
		{"wrong revision", MutationRequest{LeaseID: l.ID, Holder: l.Holder, Fencing: l.Fencing, Scope: l.Scope, Revision: "rev-2"}, "revision_mismatch"},
		{"stale fencing", MutationRequest{LeaseID: l.ID, Holder: l.Holder, Fencing: l.Fencing + 1, Scope: l.Scope, Revision: l.Revision}, "stale_fencing"},
	}
	for _, tc := range cases {
		d, err := s.CheckMutation(tc.req)
		if err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		if d.Allowed || d.Reason != tc.reason {
			t.Fatalf("%s: decision = %+v, want denied %s", tc.name, d, tc.reason)
		}
	}
	// No lease at all is a denial, never a default allow.
	d, err := s.CheckMutation(MutationRequest{LeaseID: "missing", Holder: "validator:alice", Fencing: 1, Scope: "repo:astra", Revision: "rev-1"})
	if err != nil || d.Allowed {
		t.Fatalf("missing lease decision = %+v err=%v, want denied", d, err)
	}
	if _, err := s.CheckMutation(MutationRequest{Holder: "validator:alice", Fencing: 1, Scope: "repo:astra", Revision: "rev-1"}); !errors.Is(err, ErrInvalidRequest) {
		t.Fatalf("missing lease id err = %v, want ErrInvalidRequest", err)
	}
}

func TestDuplicateRequestIsIdempotentReplayConflict(t *testing.T) {
	s, _ := newStore(t)
	l1, result1, err := s.Acquire(AcquireRequest{RequestID: "req-1", Holder: "h", Scope: "s", Revision: "r"})
	if err != nil || result1 != "acquired" {
		t.Fatalf("first acquire = %+v %q %v", l1, result1, err)
	}
	l2, result2, err := s.Acquire(AcquireRequest{RequestID: "req-1", Holder: "h", Scope: "s", Revision: "r"})
	if err != nil || result2 != "duplicate" || l2.ID != l1.ID {
		t.Fatalf("duplicate acquire = %+v %q %v, want same lease %s", l2, result2, err, l1.ID)
	}
	if _, _, err := s.Acquire(AcquireRequest{RequestID: "req-1", Holder: "h", Scope: "s2", Revision: "r"}); !errors.Is(err, ErrConflict) {
		t.Fatalf("replay with different params err = %v, want ErrConflict", err)
	}
	if _, _, err := s.Acquire(AcquireRequest{RequestID: "req-2", Holder: "h", Scope: "s", Revision: "r"}); !errors.Is(err, ErrScopeBusy) {
		t.Fatalf("new request on busy scope err = %v, want ErrScopeBusy", err)
	}
}

func TestReleaseIdempotentAndRejected(t *testing.T) {
	s, _ := newStore(t)
	l := acquire(t, s, "h", "s", "r", "req-1")
	got1, err := s.Release(ReleaseRequest{RequestID: "rel-1", LeaseID: l.ID, Holder: l.Holder, Fencing: l.Fencing})
	if err != nil || got1.State != "released" {
		t.Fatalf("release = %+v %v", got1, err)
	}
	got2, err := s.Release(ReleaseRequest{RequestID: "rel-1", LeaseID: l.ID, Holder: l.Holder, Fencing: l.Fencing})
	if err != nil || got2.ID != l.ID || got2.State != "released" {
		t.Fatalf("duplicate release = %+v %v", got2, err)
	}
	if _, err := s.Release(ReleaseRequest{RequestID: "rel-2", LeaseID: l.ID, Holder: l.Holder, Fencing: l.Fencing}); !errors.Is(err, ErrLeaseNotActive) {
		t.Fatalf("release released lease err = %v, want ErrLeaseNotActive", err)
	}
	if _, err := s.Renew(RenewRequest{LeaseID: l.ID, Holder: l.Holder, Fencing: l.Fencing}); !errors.Is(err, ErrLeaseNotActive) {
		t.Fatalf("renew released lease err = %v, want ErrLeaseNotActive", err)
	}
}

func TestDurableRecoveryAcrossRestart(t *testing.T) {
	s, clock := newStore(t)
	l := acquire(t, s, "validator:alice", "repo:astra", "rev-1", "req-1")

	s2, err := Open(s.dir, clock.Now) // restarted process/store
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	d, err := s2.CheckMutation(MutationRequest{LeaseID: l.ID, Holder: l.Holder, Fencing: l.Fencing, Scope: l.Scope, Revision: l.Revision})
	if err != nil || !d.Allowed {
		t.Fatalf("lease not valid after restart: %+v %v", d, err)
	}
	clock.Advance(StandardLease + time.Second)
	report, err := s2.Recover()
	if err != nil {
		t.Fatalf("recover: %v", err)
	}
	if report.Expired != 1 {
		t.Fatalf("recover expired = %d, want 1", report.Expired)
	}
	d2, _ := s2.CheckMutation(MutationRequest{LeaseID: l.ID, Holder: l.Holder, Fencing: l.Fencing, Scope: l.Scope, Revision: l.Revision})
	if d2.Allowed || d2.Reason != "expired" {
		t.Fatalf("post-expiry decision = %+v, want denied expired", d2)
	}
	l2 := acquire(t, s2, "validator:bob", "repo:astra", "rev-2", "req-2")
	if l2.Fencing != 2 {
		t.Fatalf("new fencing = %d, want 2", l2.Fencing)
	}
	if err := s2.VerifyAudit(); err != nil {
		t.Fatalf("verify audit: %v", err)
	}
}

func TestCorruptStoreFailsClosed(t *testing.T) {
	s, _ := newStore(t)
	acquire(t, s, "h", "s", "r", "req-1")
	if err := os.WriteFile(filepath.Join(s.dir, "state.json"), []byte("{not json"), 0600); err != nil {
		t.Fatalf("corrupt: %v", err)
	}
	if _, err := Open(s.dir, newFakeClock().Now); !errors.Is(err, ErrCorrupt) {
		t.Fatalf("open corrupt store err = %v, want ErrCorrupt", err)
	}
}

func TestAuditChainAndTamperDetection(t *testing.T) {
	s, clock := newStore(t)
	l := acquire(t, s, "h", "s", "r", "req-1")
	if _, err := s.Renew(RenewRequest{LeaseID: l.ID, Holder: l.Holder, Fencing: l.Fencing}); err != nil {
		t.Fatalf("renew: %v", err)
	}
	if _, err := s.Release(ReleaseRequest{LeaseID: l.ID, Holder: l.Holder, Fencing: l.Fencing}); err != nil {
		t.Fatalf("release: %v", err)
	}
	clock.Advance(StandardLease + time.Second)
	if n, err := s.ExpireDue(); err != nil || n != 0 {
		t.Fatalf("expire due = %d, %v; want 0 (released lease is not active)", n, err)
	}
	if err := s.VerifyAudit(); err != nil {
		t.Fatalf("verify audit: %v", err)
	}
	// Tamper with the persisted audit hash; verification must fail closed.
	path := filepath.Join(s.dir, "state.json")
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read state: %v", err)
	}
	var st map[string]any
	if err := json.Unmarshal(data, &st); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	audit := st["audit"].([]any)
	first := audit[0].(map[string]any)
	first["hash"] = "0"
	raw, _ := json.Marshal(st)
	if err := os.WriteFile(path, raw, 0600); err != nil {
		t.Fatalf("write tampered: %v", err)
	}
	s2, err := Open(s.dir, clock.Now)
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	if err := s2.VerifyAudit(); err == nil {
		t.Fatalf("verify audit accepted tampered chain")
	}
}

func TestExpireDueIsIdempotentAndRecoversScopes(t *testing.T) {
	s, clock := newStore(t)
	acquire(t, s, "h", "s", "r", "req-1")
	clock.Advance(StandardLease + time.Second)
	n, err := s.ExpireDue()
	if err != nil || n != 1 {
		t.Fatalf("expire due = %d, %v; want 1", n, err)
	}
	n2, err := s.ExpireDue()
	if err != nil || n2 != 0 {
		t.Fatalf("second expire due = %d, %v; want 0", n2, err)
	}
	l2 := acquire(t, s, "h2", "s", "r2", "req-2")
	if l2.Fencing != 2 {
		t.Fatalf("fencing after recovery = %d, want 2", l2.Fencing)
	}
}

func TestReadOnlyOperationsDoNotNeedLease(t *testing.T) {
	s, _ := newStore(t)
	// Empty store: status/audit/inspect-missing are readable without any lease.
	st, err := s.Status()
	if err != nil || !st.Initialized || st.Leases != 0 {
		t.Fatalf("status = %+v %v", st, err)
	}
	if _, err := s.Audit(10); err != nil {
		t.Fatalf("audit: %v", err)
	}
	if _, err := s.Inspect("missing"); !errors.Is(err, ErrLeaseNotFound) {
		t.Fatalf("inspect missing err = %v, want ErrLeaseNotFound", err)
	}
	if err := s.VerifyAudit(); err != nil {
		t.Fatalf("verify empty audit: %v", err)
	}
}
