package monolithic0de

import (
	"testing"
)

// auditFixture builds a store with a few audited transitions and returns it
// with its persisted state. Tests then rewrite the state file directly, the
// way an operator or attacker with file access could, and check that
// VerifyAudit reports the change instead of "verified".
func auditFixture(t *testing.T) (*Store, *State) {
	t.Helper()
	s, _ := newStore(t)
	l := acquire(t, s, "h", "s", "r", "req-1")
	if _, err := s.Renew(RenewRequest{LeaseID: l.ID, Holder: l.Holder, Fencing: l.Fencing}); err != nil {
		t.Fatalf("renew: %v", err)
	}
	if _, err := s.Release(ReleaseRequest{LeaseID: l.ID, Holder: l.Holder, Fencing: l.Fencing}); err != nil {
		t.Fatalf("release: %v", err)
	}
	if err := s.VerifyAudit(); err != nil {
		t.Fatalf("verify untouched audit: %v", err)
	}
	st, err := s.readState()
	if err != nil {
		t.Fatalf("read state: %v", err)
	}
	if len(st.Audit) < 3 {
		t.Fatalf("fixture produced %d audit entries, want at least 3", len(st.Audit))
	}
	return s, st
}

func TestVerifyAuditEmptyLogAtGenesis(t *testing.T) {
	s, _ := newStore(t)
	if err := s.VerifyAudit(); err != nil {
		t.Fatalf("verify fresh store: %v", err)
	}
}

func TestVerifyAuditRejectsTailTruncation(t *testing.T) {
	s, st := auditFixture(t)
	// Drop the newest entry but leave the recorded chain tip and sequence.
	st.Audit = st.Audit[:len(st.Audit)-1]
	if err := s.writeState(st); err != nil {
		t.Fatalf("write truncated state: %v", err)
	}
	if err := s.VerifyAudit(); err == nil {
		t.Fatalf("verify audit accepted a log with its newest entry removed")
	}
}

func TestVerifyAuditRejectsFullyTruncatedLog(t *testing.T) {
	s, st := auditFixture(t)
	st.Audit = []AuditEntry{}
	if err := s.writeState(st); err != nil {
		t.Fatalf("write emptied state: %v", err)
	}
	if err := s.VerifyAudit(); err == nil {
		t.Fatalf("verify audit accepted an emptied log whose chain tip is not genesis")
	}
}

func TestVerifyAuditRejectsHeadTruncationWithRenumbering(t *testing.T) {
	s, st := auditFixture(t)
	// Remove the oldest entry and renumber the rest so sequence continuity and
	// every per-entry hash still check out. The chain no longer starts at the
	// genesis value.
	rest := append([]AuditEntry(nil), st.Audit[1:]...)
	for i := range rest {
		rest[i].Seq = int64(i) + 1
		if i > 0 {
			rest[i].PrevHash = rest[i-1].Hash
		}
		rest[i].Hash = auditHash(rest[i])
	}
	st.Audit = rest
	st.Seq = int64(len(rest))
	st.Chain = rest[len(rest)-1].Hash
	if err := s.writeState(st); err != nil {
		t.Fatalf("write rewritten state: %v", err)
	}
	if err := s.VerifyAudit(); err == nil {
		t.Fatalf("verify audit accepted a chain that does not start at genesis")
	}
}

func TestVerifyAuditRejectsChainTipMismatch(t *testing.T) {
	s, st := auditFixture(t)
	st.Chain = st.Audit[len(st.Audit)-2].Hash
	if err := s.writeState(st); err != nil {
		t.Fatalf("write state: %v", err)
	}
	if err := s.VerifyAudit(); err == nil {
		t.Fatalf("verify audit accepted a chain tip that is not the newest entry")
	}
}

func TestVerifyAuditRejectsSequenceCounterMismatch(t *testing.T) {
	s, st := auditFixture(t)
	st.Seq = st.Seq + 5
	if err := s.writeState(st); err != nil {
		t.Fatalf("write state: %v", err)
	}
	if err := s.VerifyAudit(); err == nil {
		t.Fatalf("verify audit accepted a sequence counter ahead of the log")
	}
}
