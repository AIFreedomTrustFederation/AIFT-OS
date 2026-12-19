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
			if now.After(sess.Deadline) {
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

func (s *Store) finishSession(sess *LeaseSession, reason string, release bool) {
	if release {
		sess.releaseOnce.Do(func() {
			sess.mu.Lock()
			fencing := sess.Fencing
			sess.mu.Unlock()
			l, rc, err := s.ReleaseAuthenticated(sess.Principal, sess.LeaseID, fencing, "sessauto-"+newID())
			sess.mu.Lock()
			if err == nil {
				sess.lease = *l
				sess.receipt = rc
			}
			if sess.State == "active" {
				sess.State = "ended"
			}
			if reason != "" {
				sess.Reason = reason
			}
			sess.mu.Unlock()
		})
		s.markSessionEnded(sess.ID, sess.LeaseID, reason)
		return
	}
	sess.mu.Lock()
	if sess.State == "active" {
		sess.State = "ended"
	}
	if reason != "" {
		sess.Reason = reason
	}
	sess.mu.Unlock()
	s.markSessionEnded(sess.ID, sess.LeaseID, reason)
}

// EndSession stops automatic renewal and releases the lease and its children.
// It is idempotent for an already ended session: the current lease/receipt is
// returned. A non-holder may end only with a revoke-any delegation over the
// lease scope.
func (s *Store) EndSession(principal, sessionID, reason string) (*Lease, Receipt, error) {
	s.sessionsMu.Lock()
	sess := s.sessions[sessionID]
	s.sessionsMu.Unlock()
	if sess == nil {
		return nil, Receipt{}, ErrSessionNotFound
	}
	if sess.Principal != principal {
		if !s.canRevokeSession(principal, sess.LeaseID) {
			return nil, Receipt{}, ErrNotDelegated
		}
	}
	sess.cancel()
	select {
	case <-sess.done:
	case <-time.After(3 * time.Second):
	}
	sess.releaseOnce.Do(func() {
		sess.mu.Lock()
		fencing := sess.Fencing
		sess.mu.Unlock()
		l, rc, err := s.ReleaseAuthenticated(principal, sess.LeaseID, fencing, "sessend-"+newID())
		sess.mu.Lock()
		if err == nil {
			sess.lease = *l
			sess.receipt = rc
		} else if errors.Is(err, ErrLeaseNotActive) || errors.Is(err, ErrLeaseNotFound) {
			if cur, ierr := s.Inspect(sess.LeaseID); ierr == nil {
				sess.lease = *cur
			}
		}
		if sess.State == "active" {
			sess.State = "ended"
		}
		if reason != "" {
			sess.Reason = reason
		}
		sess.mu.Unlock()
	})
	sess.mu.Lock()
	l := sess.lease
	rc := sess.receipt
	state := sess.State
	sess.mu.Unlock()
	if state != "ended" {
		s.markSessionEnded(sessionID, sess.LeaseID, reason)
		// The lease was already inactive (revoked/expired) and never released.
		if cur, err := s.Inspect(sess.LeaseID); err == nil {
			return cur, rc, nil
		}
	}
	return &l, rc, nil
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

// SessionStatus returns the live session projection and current lease.
func (s *Store) SessionStatus(sessionID string) (LeaseSessionStatus, error) {
	s.sessionsMu.Lock()
	sess := s.sessions[sessionID]
	s.sessionsMu.Unlock()
	if sess == nil {
		return LeaseSessionStatus{}, ErrSessionNotFound
	}
	l, err := s.Inspect(sess.LeaseID)
	if err != nil {
		return LeaseSessionStatus{}, err
	}
	return LeaseSessionStatus{Session: s.sessionView(sess), Lease: *l}, nil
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
