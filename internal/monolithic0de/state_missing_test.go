package monolithic0de

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

// storeWithHistory returns a store directory that has durable history: a
// released lease, its audit entries, an anchor and a temporal witness.
func storeWithHistory(t *testing.T) (string, *fakeClock) {
	t.Helper()
	s, clock := newStore(t)
	l := acquire(t, s, "h", "repo:astra", "rev-1", "req-1")
	if _, err := s.Release(ReleaseRequest{LeaseID: l.ID, Holder: l.Holder, Fencing: l.Fencing}); err != nil {
		t.Fatalf("release: %v", err)
	}
	acquire(t, s, "h", "repo:astra", "rev-2", "req-2")
	return s.dir, clock
}

func TestOpenRefusesMissingStateWhenWitnessRecordsHistory(t *testing.T) {
	dir, clock := storeWithHistory(t)
	if err := os.Remove(filepath.Join(dir, "state.json")); err != nil {
		t.Fatalf("remove state: %v", err)
	}
	s, err := Open(dir, clock.Now)
	if err == nil {
		// Show what silently re-initializing costs: the audit history is gone
		// and scope fencing starts again from 1.
		st, _ := s.Status()
		t.Fatalf("open re-initialized a store whose state was deleted (audit entries now %d)", st.AuditEntries)
	}
	if !errors.Is(err, ErrStateMissing) {
		t.Fatalf("open error = %v, want ErrStateMissing", err)
	}
	if _, statErr := os.Stat(filepath.Join(dir, "state.json")); !errors.Is(statErr, os.ErrNotExist) {
		t.Fatalf("refused open still wrote a new state file (stat err %v)", statErr)
	}
}

func TestOpenRefusesMissingStateWhenOnlyAnchorRemains(t *testing.T) {
	dir, clock := storeWithHistory(t)
	for _, name := range []string{"state.json", "temporal-witness.json"} {
		if err := os.Remove(filepath.Join(dir, name)); err != nil {
			t.Fatalf("remove %s: %v", name, err)
		}
	}
	if _, err := Open(dir, clock.Now); !errors.Is(err, ErrStateMissing) {
		t.Fatalf("open error = %v, want ErrStateMissing", err)
	}
}

func TestOpenReinitializesAfterDeliberateFullReset(t *testing.T) {
	dir, clock := storeWithHistory(t)
	for _, name := range []string{"state.json", "temporal-witness.json", "temporal.json"} {
		if err := os.Remove(filepath.Join(dir, name)); err != nil {
			t.Fatalf("remove %s: %v", name, err)
		}
	}
	s, err := Open(dir, clock.Now)
	if err != nil {
		t.Fatalf("open after full reset: %v", err)
	}
	if err := s.VerifyAudit(); err != nil {
		t.Fatalf("verify fresh audit: %v", err)
	}
}
