package monolithic0de

import (
	"context"
	"errors"
	"sync"
	"time"
)

// LeaseSession is an automatic 600-second lease lifecycle. The holder starts
// a session; Monolithic0de renews it after 300 seconds while the session is
// active and the delegation/fencing remain valid, and releases it when the
// holder ends the session or the lease hits its maximum lifetime. Sessions are
// in-memory for renewal ownership; durable lease state stays in the store. A
// process restart stops renewal and fail-closed expires the lease within
// 600 seconds rather than extending it from a dead process.
type LeaseSession struct {
	ID          string    `json:"id"`
	LeaseID     string    `json:"leaseId"`
	Principal   string    `json:"principal"`
	Fencing     int64     `json:"fencing"`
	CreatedAt   time.Time `json:"createdAt"`
	LastRenewal time.Time `json:"lastRenewal"`
	Renewals    int       `json:"renewals"`
	State       string    `json:"state"` // active|ended
	Reason      string    `json:"reason,omitempty"`
	Deadline    time.Time `json:"deadline"`

	mu          sync.Mutex
	ctx         context.Context
	done        chan struct{}
	cancel      context.CancelFunc
	releaseOnce sync.Once
	lease       Lease
	receipt     Receipt
}

// LeaseSessionView is the public projection (no locks/channels).
type LeaseSessionView struct {
	ID          string    `json:"id"`
	LeaseID     string    `json:"leaseId"`
	Principal   string    `json:"principal"`
	Fencing     int64     `json:"fencing"`
	CreatedAt   time.Time `json:"createdAt"`
	LastRenewal time.Time `json:"lastRenewal"`
	Renewals    int       `json:"renewals"`
	State       string    `json:"state"`
	Reason      string    `json:"reason,omitempty"`
	Deadline    time.Time `json:"deadline"`
}

type LeaseSessionStatus struct {
	Session LeaseSessionView `json:"session"`
	Lease   Lease            `json:"lease"`
}

// BeginSession acquires a mandatory 600-second execution lease and starts
// automatic renewal/release supervision. The session is active work: renewal
// is permitted only after 300 seconds and only while the principal, delegation,
// fencing and lease remain valid.
func (s *Store) BeginSession(principal string, req AcquireV2Request) (*Lease, *LeaseSession, Receipt, error) {
	req.Executing = true
	l, rc, _, err := s.AcquireAuthenticated(principal, req)
	if err != nil {
		return nil, nil, rc, err
	}
	ctx, cancel := context.WithCancel(context.Background())
	now := s.now()
	sess := &LeaseSession{
		ID:          "lse-" + newID()[:16],
		LeaseID:     l.ID,
		Principal:   principal,
		Fencing:     l.Fencing,
		CreatedAt:   now,
		LastRenewal: l.RenewedAt,
		State:       "active",
		Deadline:    l.IssuedAt.Add(l.MaxLifetime),
		ctx:         ctx,
		done:        make(chan struct{}),
		cancel:      cancel,
		lease:       *l,
		receipt:     rc,
	}
	rec := &SessionRecord{
		ID:          sess.ID,
		LeaseID:     l.ID,
		Principal:   principal,
		Fencing:     l.Fencing,
		CreatedAt:   now,
		LastRenewal: l.RenewedAt,
		State:       "active",
		Deadline:    sess.Deadline,
		UpdatedAt:   now,
	}
	if err := s.mutate(func(st *State) error {
		if st.Sessions == nil {
			st.Sessions = map[string]*SessionRecord{}
		}
		st.Sessions[sess.ID] = rec
		return nil
	}); err != nil {
		_, _, _ = s.ReleaseAuthenticated(principal, l.ID, l.Fencing, "sessrecord-fail-"+newID())
		cancel()
		return nil, nil, rc, err
	}
	s.sessionsMu.Lock()
	s.sessions[sess.ID] = sess
	s.sessionsMu.Unlock()
	go s.runSession(sess)
	return l, sess, rc, nil
}

func (s *Store) runSession(sess *LeaseSession) {
	defer close(sess.done)
	ticker := time.NewTicker(100 * time.Millisecond)
	defer ticker.Stop()
	for {
		select {
		case <-sess.ctx.Done():
			return
		case <-sess.done:
			return
		case <-ticker.C:
			l, err := s.Inspect(sess.LeaseID)
			if err != nil {
				s.finishSession(sess, "not_found", false)
				return
			}
			now := s.now()
			if !now.Before(sess.Deadline) {
				// The delegation's maximum session lifetime is exhausted. End and
				// release the current lease; individual leases never exceed 600s.
				s.finishSession(sess, "max_lifetime", true)
				return
			}
			if l.State != "active" || !now.Before(l.ExpiresAt) {
				s.finishSession(sess, "not_active", false)
				return
			}
			if now.Sub(l.RenewedAt) < ULP002RenewAfter {
				continue
			}
			rotated, rotatedRC, err := s.RotateSessionLease(sess.ID, sess.Principal, "sessrotate-"+newID())
			if err != nil {
				if errors.Is(err, ErrRenewTooEarly) || errors.Is(err, ErrStoreBusy) {
					continue
				}
				s.finishSession(sess, "rotate_failed:"+err.Error(), true)
				return
			}
			sess.mu.Lock()
			sess.LeaseID = rotated.ID
			sess.Fencing = rotated.Fencing
			sess.lease = *rotated
			sess.receipt = rotatedRC
			sess.LastRenewal = rotated.RenewedAt
			sess.Renewals++
			sess.mu.Unlock()
		}
	}
}

// terminateSession resolves the current lease from durable state under the
// same mutation lock used by rotation. No cached fencing is authoritative.
func (s *Store) terminateSession(principal, id, reason string) (*Lease, Receipt, error) {
	issuer, err := s.loadIssuer()
	if err != nil {
		return nil, Receipt{}, err
	}
	var out Lease
	var rc Receipt
	err = s.mutate(func(st *State) error {
		rec := st.Sessions[id]
		if rec == nil {
			return ErrSessionNotFound
		}
		l := st.Leases[rec.LeaseID]
		if l == nil || l.Holder != rec.Principal || l.Fencing != rec.Fencing {
			return ErrCorrupt
		}
		if principal != rec.Principal {
			if _, err := activePrincipalLocked(st, principal); err != nil {
				return err
			}
			if findDelegationLocked(st, principal, l.Scope, []string{OpRevokeAny}) == nil {
				return ErrNotDelegated
			}
		}
		now := s.now()
		s.expireLocked(st, now)
		if rec.State == "ended" && l.State == "active" {
			return ErrCorrupt
		}
		if rec.State != "ended" {
			if l.State == "active" {
				l.State = "released"
				l.Reason = "released"
				l.UpdatedAt = now
				s.auditLocked(st, now, "release", l, "released", "session="+id)
			}
			l.Executing = false
			for _, c := range st.Leases {
				if c.ParentLeaseID == l.ID && c.State == "active" {
					s.revokeLeaseLocked(st, c, now, principal, "parent session ended")
				}
			}
			rec.State, rec.Reason, rec.UpdatedAt = "ended", reason, now
		}
		out = *l
		rc = issuer.sign(leaseReceipt("release", l, st))
		return nil
	})
	if err != nil {
		return nil, Receipt{}, err
	}
	return &out, rc, nil
}

func (s *Store) finishSession(sess *LeaseSession, reason string, release bool) {
	_, _, _ = s.terminateSession(sess.Principal, sess.ID, reason)
}

func (s *Store) EndSession(principal, sessionID, reason string) (*Lease, Receipt, error) {
	l, rc, err := s.terminateSession(principal, sessionID, reason)
	if err != nil {
		return nil, Receipt{}, err
	}
	s.sessionsMu.Lock()
	sess := s.sessions[sessionID]
	s.sessionsMu.Unlock()
	if sess != nil {
		sess.cancel()
		<-sess.done
	}
	return l, rc, nil
}

func (s *Store) sessionView(sess *LeaseSession) LeaseSessionView {
	sess.mu.Lock()
	defer sess.mu.Unlock()
	return LeaseSessionView{
		ID: sess.ID, LeaseID: sess.LeaseID, Principal: sess.Principal, Fencing: sess.Fencing,
		CreatedAt: sess.CreatedAt, LastRenewal: sess.LastRenewal, Renewals: sess.Renewals,
		State: sess.State, Reason: sess.Reason, Deadline: sess.Deadline,
	}
}

// SessionStatus reads the session's rotation and lease from one durable
// snapshot. The supervisor may still be updating its local copy.
func (s *Store) SessionStatus(sessionID string) (LeaseSessionStatus, error) {
	s.sessionsMu.Lock()
	sess := s.sessions[sessionID]
	s.sessionsMu.Unlock()
	if sess == nil {
		return LeaseSessionStatus{}, ErrSessionNotFound
	}
	view := s.sessionView(sess)
	st, err := s.readState()
	if err != nil {
		return LeaseSessionStatus{}, err
	}
	rec := st.Sessions[sessionID]
	if rec == nil || rec.ID != view.ID || rec.Principal != view.Principal ||
		rec.Fencing < view.Fencing || rec.Renewals < view.Renewals {
		return LeaseSessionStatus{}, ErrCorrupt
	}
	l := st.Leases[rec.LeaseID]
	if l == nil || l.ID != rec.LeaseID || l.Holder != rec.Principal || l.Fencing != rec.Fencing {
		return LeaseSessionStatus{}, ErrCorrupt
	}
	view.LeaseID, view.Fencing = rec.LeaseID, rec.Fencing
	view.LastRenewal, view.Renewals = rec.LastRenewal, rec.Renewals
	// Keep the original session deadline and never reopen a locally ended
	// session while its terminal record is being persisted.
	if rec.State == "ended" {
		view.State, view.Reason = rec.State, rec.Reason
	}
	return LeaseSessionStatus{Session: view, Lease: *l}, nil
}

func (s *Store) canRevokeSession(principal, leaseID string) bool {
	st, err := s.readState()
	if err != nil {
		return false
	}
	l, ok := st.Leases[leaseID]
	if !ok {
		return false
	}
	return findDelegationLocked(st, principal, l.Scope, []string{OpRevokeAny}) != nil
}
