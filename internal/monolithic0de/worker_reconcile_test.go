package monolithic0de

import (
	"errors"
	"testing"
	"time"
)

func TestWorkerAttemptCappedByParentAndPolicy(t *testing.T) {
	s, clock := newStore(t)
	parent := acquire(t, s, "worker-1", "job:123", "rev-1", "req-parent")
	attempt, _, err := s.Acquire(AcquireRequest{RequestID: "req-attempt", Holder: parent.Holder, Scope: parent.Scope + "/worker", Revision: parent.Revision, ParentLeaseID: parent.ID, TTL: 600 * time.Second})
	if err != nil {
		t.Fatalf("acquire attempt: %v", err)
	}
	if attempt.ParentLeaseID != parent.ID || attempt.ParentFencing != parent.Fencing {
		t.Fatalf("parent link = %q/%d, want %s/%d", attempt.ParentLeaseID, attempt.ParentFencing, parent.ID, parent.Fencing)
	}
	if got := attempt.ExpiresAt.Sub(attempt.IssuedAt); got != DefaultWorkerAttemptLease {
		t.Fatalf("attempt TTL = %s, want 240s", got)
	}
	if attempt.ExpiresAt.After(parent.ExpiresAt) {
		t.Fatalf("attempt outlives parent")
	}

	// Remaining parent lifetime caps the attempt.
	parent2 := acquire(t, s, "worker-2", "job:456", "rev-2", "req-parent2")
	clock.Advance(500 * time.Second) // parent2 has 100s left of its 600s
	attempt2, _, err := s.Acquire(AcquireRequest{RequestID: "req-attempt2", Holder: parent2.Holder, Scope: parent2.Scope + "/worker", Revision: parent2.Revision, ParentLeaseID: parent2.ID, TTL: 240 * time.Second})
	if err != nil {
		t.Fatalf("acquire attempt2: %v", err)
	}
	if got := attempt2.ExpiresAt.Sub(attempt2.IssuedAt); got != 100*time.Second {
		t.Fatalf("capped attempt TTL = %s, want 100s", got)
	}
}

func TestWorkerMutationRequiresValidParent(t *testing.T) {
	s, clock := newStore(t)
	_ = clock
	parent := acquire(t, s, "worker-1", "job:123", "rev-1", "req-parent")
	attempt, _, err := s.Acquire(AcquireRequest{RequestID: "req-attempt", Holder: parent.Holder, Scope: parent.Scope + "/worker", Revision: parent.Revision, ParentLeaseID: parent.ID})
	if err != nil {
		t.Fatalf("acquire attempt: %v", err)
	}
	d, err := s.CheckWorkerMutation(MutationRequest{LeaseID: attempt.ID, Holder: attempt.Holder, Fencing: attempt.Fencing, Scope: attempt.Scope, Revision: attempt.Revision})
	if err != nil || !d.Allowed {
		t.Fatalf("worker mutation denied with valid parent: %+v %v", d, err)
	}

	// Replace the parent: the attempt's parent fencing is stale and must be denied.
	if _, err := s.Release(ReleaseRequest{LeaseID: parent.ID, Holder: parent.Holder, Fencing: parent.Fencing}); err != nil {
		t.Fatalf("release parent: %v", err)
	}
	parent2 := acquire(t, s, "worker-1", "job:123", "rev-1", "req-parent2")
	if parent2.Fencing == parent.Fencing {
		t.Fatalf("expected fencing advancement")
	}
	d2, _ := s.CheckWorkerMutation(MutationRequest{LeaseID: attempt.ID, Holder: attempt.Holder, Fencing: attempt.Fencing, Scope: attempt.Scope, Revision: attempt.Revision})
	if d2.Allowed {
		t.Fatalf("worker mutation allowed with stale parent")
	}
	if d2.Reason != "parent_stale" && d2.Reason != "parent_not_active" {
		t.Fatalf("reason = %q, want parent_stale/parent_not_active", d2.Reason)
	}
}

func TestWorkerRenewalCappedAndParentGated(t *testing.T) {
	s, clock := newStore(t)
	parent := acquire(t, s, "worker-1", "job:123", "rev-1", "req-parent")
	attempt, _, err := s.Acquire(AcquireRequest{RequestID: "req-attempt", Holder: parent.Holder, Scope: parent.Scope + "/worker", Revision: parent.Revision, ParentLeaseID: parent.ID})
	if err != nil {
		t.Fatalf("acquire attempt: %v", err)
	}
	clock.Advance(200 * time.Second) // parent has 400s left; attempt cap is 240s
	if _, err := s.Renew(RenewRequest{LeaseID: attempt.ID, Holder: attempt.Holder, Fencing: attempt.Fencing}); err != nil {
		t.Fatalf("renew attempt: %v", err)
	}
	if attempt.ExpiresAt.After(parent.ExpiresAt) {
		t.Fatalf("renewed attempt outlives parent")
	}
	if remaining := attempt.ExpiresAt.Sub(clock.Now()); remaining > DefaultWorkerAttemptLease {
		t.Fatalf("renewed attempt remaining = %s, want <= 240s", remaining)
	}
	clock.Advance(401 * time.Second) // parent expired (600s total)
	d, _ := s.CheckWorkerMutation(MutationRequest{LeaseID: attempt.ID, Holder: attempt.Holder, Fencing: attempt.Fencing, Scope: attempt.Scope, Revision: attempt.Revision})
	if d.Allowed {
		t.Fatalf("worker mutation allowed after parent expiry")
	}
	if _, err := s.Renew(RenewRequest{LeaseID: attempt.ID, Holder: attempt.Holder, Fencing: attempt.Fencing}); err == nil {
		t.Fatalf("renew succeeded after parent expiry")
	}
}

func TestAttemptScopeMustBeChildOfParent(t *testing.T) {
	s, _ := newStore(t)
	parent := acquire(t, s, "worker-1", "job:123", "rev-1", "req-parent")
	if _, _, err := s.Acquire(AcquireRequest{RequestID: "req-bad", Holder: parent.Holder, Scope: "repo:other/worker", Revision: parent.Revision, ParentLeaseID: parent.ID}); !errors.Is(err, ErrInvalidRequest) {
		t.Fatalf("non-child scope err = %v, want ErrInvalidRequest", err)
	}
	if _, _, err := s.Acquire(AcquireRequest{RequestID: "req-bad2", Holder: parent.Holder, Scope: parent.Scope, Revision: parent.Revision, ParentLeaseID: parent.ID}); !errors.Is(err, ErrInvalidRequest) {
		t.Fatalf("sibling scope err = %v, want ErrInvalidRequest", err)
	}
}

func TestWorkerCheckRejectsLeaseWithoutParent(t *testing.T) {
	s, _ := newStore(t)
	plain := acquire(t, s, "worker-1", "job:999", "rev-1", "req-plain")
	d, _ := s.CheckWorkerMutation(MutationRequest{LeaseID: plain.ID, Holder: plain.Holder, Fencing: plain.Fencing, Scope: plain.Scope, Revision: plain.Revision})
	if d.Allowed || d.Reason != "missing_parent" {
		t.Fatalf("plain lease allowed as worker attempt: %+v", d)
	}
}

func TestAttemptRenewalDoesNotExceedParentRemaining(t *testing.T) {
	s, clock := newStore(t)
	parent := acquire(t, s, "worker-1", "job:123", "rev-1", "req-parent")
	attempt, _, err := s.Acquire(AcquireRequest{RequestID: "req-attempt", Holder: parent.Holder, Scope: parent.Scope + "/worker", Revision: parent.Revision, ParentLeaseID: parent.ID, TTL: 240 * time.Second})
	if err != nil {
		t.Fatalf("acquire attempt: %v", err)
	}
	clock.Advance(200 * time.Second) // attempt active; parent has 400s left
	if _, err := s.Renew(RenewRequest{LeaseID: attempt.ID, Holder: attempt.Holder, Fencing: attempt.Fencing, TTL: 240 * time.Second}); err != nil {
		t.Fatalf("first renewal near parent end: %v", err)
	}
	clock.Advance(200 * time.Second) // parent has 200s left; attempt active until 440
	if _, err := s.Renew(RenewRequest{LeaseID: attempt.ID, Holder: attempt.Holder, Fencing: attempt.Fencing, TTL: 240 * time.Second}); err != nil {
		t.Fatalf("second renewal near parent end: %v", err)
	}
	if remaining := attempt.ExpiresAt.Sub(clock.Now()); remaining > 200*time.Second {
		t.Fatalf("renewed attempt remaining = %s, want <= 200s parent remaining", remaining)
	}
	if attempt.ExpiresAt.After(parent.ExpiresAt) {
		t.Fatalf("renewed attempt outlives parent")
	}
}
