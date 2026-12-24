package monolithic0de

import (
	"errors"
	"os"
	"testing"
)

// Post-merge review of #274, note 2: a corrupt temporal.json was ignored and
// the store kept mutating. An anchor that exists but cannot be read may hide a
// higher high-water mark or a restricted flag, so the store now fails closed.
func TestUnreadableAnchorRestrictsUntilRecovery(t *testing.T) {
	s, clock := newStore(t)
	acquire(t, s, "holder-a", "repo/main", "rev-1", "req-1")
	if err := os.WriteFile(s.anchorPath, []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	r, err := Open(s.dir, clock.Now)
	if err != nil {
		t.Fatal(err)
	}
	_, _, err = r.Acquire(AcquireRequest{RequestID: "req-2", Holder: "holder-b", Scope: "repo/dev", Revision: "rev-2"})
	if !errors.Is(err, ErrRestricted) {
		t.Fatalf("unreadable anchor must restrict, got %v", err)
	}
	st := readStateFile(t, r.statePath)
	if !st.Restricted || st.RestrictedReason != "temporal_anchor_unreadable" {
		t.Fatalf("state: restricted=%v reason=%q", st.Restricted, st.RestrictedReason)
	}
	// The restriction is durable: the anchor was rewritten with it.
	a, err := readAnchor(r.anchorPath)
	if err != nil || !a.Restricted {
		t.Fatalf("anchor after restriction: %+v err=%v", a, err)
	}
	if _, _, err := r.Acquire(AcquireRequest{RequestID: "req-3", Holder: "holder-b", Scope: "repo/dev", Revision: "rev-2"}); !errors.Is(err, ErrRestricted) {
		t.Fatalf("store must stay restricted, got %v", err)
	}
	if err := r.VerifyAudit(); err != nil {
		t.Fatalf("audit after restriction: %v", err)
	}
	// The operator's recovery path still works.
	if err := r.ResolveRecovery(true); err != nil {
		t.Fatalf("resolve recovery: %v", err)
	}
	acquire(t, r, "holder-b", "repo/dev", "rev-2", "req-4")
}

// A missing anchor is not treated as corrupt: a new store has none until its
// first commit, and the witness still guards an existing store.
func TestMissingAnchorDoesNotRestrict(t *testing.T) {
	s, clock := newStore(t)
	acquire(t, s, "holder-a", "repo/main", "rev-1", "req-1")
	if err := os.Remove(s.anchorPath); err != nil {
		t.Fatal(err)
	}
	r, err := Open(s.dir, clock.Now)
	if err != nil {
		t.Fatal(err)
	}
	acquire(t, r, "holder-b", "repo/dev", "rev-2", "req-2")
	if _, err := readAnchor(r.anchorPath); err != nil {
		t.Fatalf("anchor was not rewritten: %v", err)
	}
}
