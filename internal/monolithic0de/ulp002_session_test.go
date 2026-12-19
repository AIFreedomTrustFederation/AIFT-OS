package monolithic0de

import (
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"strings"
	"testing"
	"time"
)

func enrollLimited(t *testing.T, s *Store, id string, ops []string, max time.Duration) {
	t.Helper()
	pub, _, _ := ed25519.GenerateKey(rand.Reader)
	tok := base64.RawURLEncoding.EncodeToString(append([]byte(id), make([]byte, 32)...))
	if _, err := s.EnrollPrincipal(id, strings.SplitN(id, ":", 2)[0], id,
		base64.StdEncoding.EncodeToString(pub), HashToken(tok), "founder:test"); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.GrantDelegation(id, []string{hfsScope}, ops, max, 0, "founder:test", "test"); err != nil {
		t.Fatal(err)
	}
}

func waitSession(t *testing.T, s *Store, sessID string, deadline time.Duration, fn func(LeaseSessionStatus) bool) LeaseSessionStatus {
	t.Helper()
	limit := time.Now().Add(deadline)
	var st LeaseSessionStatus
	for time.Now().Before(limit) {
		var err error
		st, err = s.SessionStatus(sessID)
		if err == nil && fn(st) {
			return st
		}
		time.Sleep(25 * time.Millisecond)
	}
	t.Fatalf("session condition not met: %+v", st)
	return st
}

func TestULP002LeaseSessionAutoRenewAndEnd(t *testing.T) {
	s, clk := v2Store(t)
	enroll(t, s, "agent:chatgpt", "reconcile", "test")
	l, sess, _, err := s.BeginSession("agent:chatgpt", AcquireV2Request{
		Scope: hfsScope, Revision: "240b52b", Operations: []string{"reconcile", "test"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if l.ExpiresAt.Sub(l.IssuedAt) != 600*time.Second {
		t.Fatalf("initial TTL = %s, want 600s", l.ExpiresAt.Sub(l.IssuedAt))
	}
	oldExpiry := l.ExpiresAt

	// No renewal before the 300s eligibility threshold.
	clk.add(299 * time.Second)
	time.Sleep(250 * time.Millisecond)
	if st, _ := s.SessionStatus(sess.ID); st.Session.Renewals != 0 {
		t.Fatalf("renewed before 300s: %d", st.Session.Renewals)
	}

	// At/after 300s the supervisor renews automatically.
	clk.add(2 * time.Second)
	st := waitSession(t, s, sess.ID, 3*time.Second, func(st LeaseSessionStatus) bool {
		return st.Session.Renewals >= 1 && st.Lease.ExpiresAt.After(oldExpiry)
	})
	if st.Session.State != "active" {
		t.Fatalf("session state = %s, want active", st.Session.State)
	}

	// Ending the session releases the lease and children and invalidates it.
	if _, _, err := s.EndSession("agent:chatgpt", sess.ID, "work_complete"); err != nil {
		t.Fatal(err)
	}
	st, err = s.SessionStatus(sess.ID)
	if err != nil {
		t.Fatal(err)
	}
	if st.Session.State != "ended" {
		t.Fatalf("session state = %s, want ended", st.Session.State)
	}
	if st.Lease.State == "active" {
		t.Fatalf("lease still active after session end: %+v", st.Lease)
	}
	d, _, err := s.AuthorizeTransaction("agent:chatgpt", TransactionRequest{
		LeaseID: st.Lease.ID, Fencing: st.Lease.Fencing, Scope: hfsScope,
		Revision: "240b52b", Operation: "reconcile",
	})
	if err == nil && d.Allowed {
		t.Fatal("mutation authorized after session end")
	}
}

func TestULP002LeaseSessionStopsOnDelegationRevocation(t *testing.T) {
	s, clk := v2Store(t)
	enroll(t, s, "agent:chatgpt", "reconcile", "test")
	l, sess, _, err := s.BeginSession("agent:chatgpt", AcquireV2Request{
		Scope: hfsScope, Revision: "240b52b", Operations: []string{"reconcile", "test"},
	})
	if err != nil {
		t.Fatal(err)
	}
	clk.add(301 * time.Second)
	st := waitSession(t, s, sess.ID, 3*time.Second, func(st LeaseSessionStatus) bool {
		return st.Session.Renewals >= 1
	})
	if st.Session.Renewals < 1 {
		t.Fatal("session did not renew before revocation")
	}
	if _, err := s.RevokeDelegation(l.DelegationID, "founder:test", "test revocation"); err != nil {
		t.Fatal(err)
	}
	st = waitSession(t, s, sess.ID, 3*time.Second, func(st LeaseSessionStatus) bool {
		return st.Session.State == "ended" && st.Lease.State != "active"
	})
	if st.Session.State != "ended" {
		t.Fatalf("session state = %s, want ended", st.Session.State)
	}
	d, _, err := s.AuthorizeTransaction("agent:chatgpt", TransactionRequest{
		LeaseID: st.Lease.ID, Fencing: st.Lease.Fencing, Scope: hfsScope,
		Revision: "240b52b", Operation: "reconcile",
	})
	if err == nil && d.Allowed {
		t.Fatal("mutation authorized after delegation revocation")
	}
}

func TestULP002LeaseSessionEndsAtMaxLifetime(t *testing.T) {
	s, clk := v2Store(t)
	enrollLimited(t, s, "agent:short", []string{"reconcile"}, 1200*time.Second)
	l, sess, _, err := s.BeginSession("agent:short", AcquireV2Request{
		Scope: hfsScope, Revision: "240b52b", Operations: []string{"reconcile"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if l.MaxLifetime != 1200*time.Second {
		t.Fatalf("max lifetime = %s, want 1200s", l.MaxLifetime)
	}
	// Renew once at 301s, then reach the point where a 600s renewal would
	// exceed the 1200s delegation maximum.
	clk.add(301 * time.Second)
	if st := waitSession(t, s, sess.ID, 3*time.Second, func(st LeaseSessionStatus) bool {
		return st.Session.Renewals >= 1
	}); st.Session.Renewals < 1 {
		t.Fatal("session did not renew before max-lifetime check")
	}
	clk.add(301 * time.Second)
	if st := waitSession(t, s, sess.ID, 3*time.Second, func(st LeaseSessionStatus) bool {
		return st.Session.Renewals >= 2
	}); st.Session.Renewals < 2 {
		t.Fatal("session did not rotate before max-lifetime check")
	}
	clk.add(600 * time.Second)
	st := waitSession(t, s, sess.ID, 3*time.Second, func(st LeaseSessionStatus) bool {
		return st.Session.State == "ended" && st.Session.Reason == "max_lifetime" &&
			(st.Lease.State != "active" || !clk.now().Before(st.Lease.ExpiresAt))
	})
	if st.Session.State != "ended" || st.Session.Reason != "max_lifetime" {
		t.Fatalf("session = %+v, want ended/max_lifetime", st.Session)
	}
}

func TestULP002LeaseSessionRotationUsesNewLease(t *testing.T) {
	s, clk := v2Store(t)
	enroll(t, s, "agent:chatgpt", "reconcile", "test")
	l, sess, _, err := s.BeginSession("agent:chatgpt", AcquireV2Request{
		Scope: hfsScope, Revision: "240b52b", Operations: []string{"reconcile", "test"},
	})
	if err != nil {
		t.Fatal(err)
	}
	oldID, oldFence := l.ID, l.Fencing
	clk.add(301 * time.Second)
	st := waitSession(t, s, sess.ID, 3*time.Second, func(st LeaseSessionStatus) bool {
		return st.Session.Renewals >= 1
	})
	if st.Lease.ID == oldID {
		t.Fatal("rotation kept the same lease ID")
	}
	if st.Lease.Fencing == oldFence {
		t.Fatal("rotation kept the same fencing token")
	}
	if st.Lease.ExpiresAt.Sub(st.Lease.IssuedAt) != 600*time.Second {
		t.Fatalf("new lease TTL = %s, want 600s", st.Lease.ExpiresAt.Sub(st.Lease.IssuedAt))
	}
	old, err := s.Inspect(oldID)
	if err != nil {
		t.Fatal(err)
	}
	if old.State != "superseded" {
		t.Fatalf("old lease state = %s, want superseded", old.State)
	}
	if d, _, err := s.AuthorizeTransaction("agent:chatgpt", TransactionRequest{
		LeaseID: oldID, Fencing: oldFence, Scope: hfsScope, Revision: "240b52b", Operation: "reconcile",
	}); err == nil && d.Allowed {
		t.Fatal("superseded lease still authorized a mutation")
	}
	d, _, err := s.AuthorizeTransaction("agent:chatgpt", TransactionRequest{
		LeaseID: st.Lease.ID, Fencing: st.Lease.Fencing, Scope: hfsScope, Revision: "240b52b", Operation: "reconcile",
	})
	if err != nil || !d.Allowed {
		t.Fatalf("current lease not authorized after rotation: err=%v decision=%+v", err, d)
	}
	if _, _, err := s.EndSession("agent:chatgpt", sess.ID, "work_complete"); err != nil {
		t.Fatal(err)
	}
	st, err = s.SessionStatus(sess.ID)
	if err != nil {
		t.Fatal(err)
	}
	if st.Lease.State == "active" {
		t.Fatalf("current lease still active after session end: %+v", st.Lease)
	}
}
