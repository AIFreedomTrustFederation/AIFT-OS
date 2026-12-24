package monolithic0de

import (
	"errors"
	"testing"
)

// A request id identifies one caller's request. Replaying it must return the
// stored result only to the same holder, and only through the same interface.

func TestRenewReplayRequiresSameHolder(t *testing.T) {
	s, _ := newStore(t)
	l := acquire(t, s, "holder:a", "repo:astra", "rev-1", "acq-1")
	if _, err := s.Renew(RenewRequest{RequestID: "ren-1", LeaseID: l.ID, Holder: "holder:a", Fencing: l.Fencing}); err != nil {
		t.Fatalf("renew: %v", err)
	}
	if _, err := s.Renew(RenewRequest{RequestID: "ren-1", LeaseID: l.ID, Holder: "holder:a", Fencing: l.Fencing}); err != nil {
		t.Fatalf("same-holder replay should stay idempotent: %v", err)
	}
	got, err := s.Renew(RenewRequest{RequestID: "ren-1", LeaseID: l.ID, Holder: "holder:b", Fencing: 0})
	if !errors.Is(err, ErrConflict) {
		t.Fatalf("replay by another holder: lease=%v err=%v, want ErrConflict", got != nil, err)
	}
}

func TestReleaseReplayRequiresSameHolder(t *testing.T) {
	s, _ := newStore(t)
	l := acquire(t, s, "holder:a", "repo:astra", "rev-1", "acq-1")
	if _, err := s.Release(ReleaseRequest{RequestID: "rel-1", LeaseID: l.ID, Holder: "holder:a", Fencing: l.Fencing}); err != nil {
		t.Fatalf("release: %v", err)
	}
	if _, err := s.Release(ReleaseRequest{RequestID: "rel-1", LeaseID: l.ID, Holder: "holder:a", Fencing: l.Fencing}); err != nil {
		t.Fatalf("same-holder replay should stay idempotent: %v", err)
	}
	got, err := s.Release(ReleaseRequest{RequestID: "rel-1", LeaseID: l.ID, Holder: "holder:b", Fencing: 0})
	if !errors.Is(err, ErrConflict) {
		t.Fatalf("replay by another holder: lease=%v err=%v, want ErrConflict", got != nil, err)
	}
}

func TestReleaseAuthenticatedReplayDoesNotSignForAnotherPrincipal(t *testing.T) {
	s, _ := v2Store(t)
	enroll(t, s, "agent:chatgpt", "reconcile")
	enroll(t, s, "agent:grok", "reconcile")
	l, _, _, err := s.AcquireAuthenticated("agent:chatgpt", AcquireV2Request{Scope: hfsScope, Revision: "r1", Operations: []string{"reconcile"}})
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.ReleaseAuthenticated("agent:chatgpt", l.ID, l.Fencing, "rel-v2"); err != nil {
		t.Fatalf("release: %v", err)
	}
	if _, _, err := s.ReleaseAuthenticated("agent:chatgpt", l.ID, l.Fencing, "rel-v2"); err != nil {
		t.Fatalf("same-principal replay should stay idempotent: %v", err)
	}
	got, rc, err := s.ReleaseAuthenticated("agent:grok", l.ID, 0, "rel-v2")
	if err == nil {
		t.Fatalf("another principal received lease %s and a signed %q receipt by replaying a request id", got.ID, rc.Type)
	}
	if rc.Signature != "" {
		t.Fatalf("receipt signed despite error: %+v", rc)
	}
}

func TestUnauthenticatedReplayCannotReadULP002Lease(t *testing.T) {
	s, _ := v2Store(t)
	enroll(t, s, "agent:chatgpt", "reconcile")
	l, _, _, err := s.AcquireAuthenticated("agent:chatgpt", AcquireV2Request{Scope: hfsScope, Revision: "r1", Operations: []string{"reconcile"}})
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.ReleaseAuthenticated("agent:chatgpt", l.ID, l.Fencing, "rel-v2"); err != nil {
		t.Fatalf("release: %v", err)
	}
	// Same holder string, but through the unauthenticated ULP-001 interface.
	if got, err := s.Release(ReleaseRequest{RequestID: "rel-v2", LeaseID: l.ID, Holder: "agent:chatgpt"}); err == nil {
		t.Fatalf("ULP-001 replay returned ULP-002 lease %s", got.ID)
	}
}
