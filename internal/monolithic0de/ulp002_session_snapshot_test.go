package monolithic0de

import (
	"errors"
	"testing"
	"time"
)

// A rotation reaches the durable store before runSession updates its cache.
// Stop the ticker so this intermediate state can be tested without a sleep.
func TestULP002StatusDuringRotation(t *testing.T) {
	s, clk := v2Store(t)
	enroll(t, s, "agent:snapshot", "reconcile")
	initial, session, _, err := s.BeginSession("agent:snapshot", AcquireV2Request{
		Scope: hfsScope, Revision: "240b52b", Operations: []string{"reconcile"},
	})
	if err != nil {
		t.Fatal(err)
	}
	session.cancel()
	select {
	case <-session.done:
	case <-time.After(3 * time.Second):
		t.Fatal("supervisor did not stop")
	}
	clk.add(301 * time.Second)
	current, _, err := s.RotateSessionLease(session.ID, "agent:snapshot", "snapshot-test")
	if err != nil {
		t.Fatal(err)
	}
	got, err := s.SessionStatus(session.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.Session.Renewals != 1 || got.Session.LeaseID != current.ID || got.Lease.ID != current.ID ||
		got.Session.Fencing != current.Fencing || got.Lease.Fencing != current.Fencing ||
		current.Fencing <= initial.Fencing || got.Lease.State != "active" {
		t.Fatal("session and lease did not both reflect the committed rotation")
	}
	if !got.Session.Deadline.Equal(initial.ExpiresAt) || !got.Lease.ExpiresAt.Equal(initial.ExpiresAt) ||
		got.Lease.ExpiresAt.Sub(got.Lease.IssuedAt) != 299*time.Second {
		t.Fatal("status did not preserve the original deadline and remaining lifetime")
	}
	if err := s.mutate(func(st *State) error {
		st.Sessions[session.ID].Fencing++
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.SessionStatus(session.ID); !errors.Is(err, ErrCorrupt) {
		t.Fatalf("expected corrupt-store error for inconsistent fencing, got %v", err)
	}
}
