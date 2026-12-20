package monolithic0de

import (
	"context"
	"fmt"
	"sync"
	"time"
)

// SessionRecord is the durable projection of a LeaseSession. The lease itself
// remains in State.Leases; the record keeps the session ID, current lease
// fencing, renewal counters and the delegation-bounded session deadline alive
// across process restarts. Rotating a lease updates the old lease, the new
// lease and this record in one state write, so a crash cannot leave the
// session pointing at a superseded lease.
type SessionRecord struct {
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
	UpdatedAt   time.Time `json:"updatedAt"`
}

// RestoreSessions rebuilds in-memory renewal supervision from the durable
// session records after opening a store. Active leases whose session is
// missing/expired/revoked are never renewed by a new process; the existing
// fail-closed expiry path applies. A record whose lease is inactive is ended
// and reconciled, and an unauthorized lease is released rather than left
// dangling.
func (s *Store) restoreSessions() {
	st, err := s.readState()
	if err != nil {
		return
	}
	now := s.now()
	for id, rec := range st.Sessions {
		if rec == nil || rec.State != "active" {
			continue
		}
		l, ok := st.Leases[rec.LeaseID]
		if !ok || l.State != "active" || !now.Before(l.ExpiresAt) {
			_ = s.mutate(func(st *State) error {
				r := st.Sessions[id]
				if r != nil && r.State == "active" {
					r.State = "ended"
					r.Reason = "restart_reconciled"
					r.UpdatedAt = s.now()
				}
				return nil
			})
			continue
		}
		if rec.Fencing != l.Fencing {
			// Rotation and record update are atomic; a mismatch is corruption.
			_ = s.mutate(func(st *State) error {
				r := st.Sessions[id]
				if r != nil && r.State == "active" {
					r.State = "ended"
					r.Reason = "restart_inconsistent"
					r.UpdatedAt = s.now()
				}
				return nil
			})
			continue
		}
		if err := v2LeaseStillAuthorized(st, l, rec.Principal); err != nil {
			// Do not leave an unauthorized lease active after a restart.
			_, _, _ = s.ReleaseAuthenticated(rec.Principal, l.ID, l.Fencing, "restore-revoked-"+id)
			_ = s.mutate(func(st *State) error {
				r := st.Sessions[id]
				if r != nil && r.State == "active" {
					r.State = "ended"
					r.Reason = "restart_revoked"
					r.UpdatedAt = s.now()
				}
				return nil
			})
			continue
		}
		if rec.Deadline.IsZero() {
			rec.Deadline = l.IssuedAt.Add(l.MaxLifetime)
		}
		ctx, cancel := context.WithCancel(context.Background())
		sess := &LeaseSession{
			ID:          id,
			LeaseID:     l.ID,
			Principal:   rec.Principal,
			Fencing:     rec.Fencing,
			CreatedAt:   rec.CreatedAt,
			LastRenewal: rec.LastRenewal,
			Renewals:    rec.Renewals,
			State:       "active",
			Deadline:    rec.Deadline,
			lease:       *l,
			ctx:         ctx,
			cancel:      cancel,
			done:        make(chan struct{}),
			releaseOnce: sync.Once{},
		}
		s.sessions[id] = sess
		go s.runSession(sess)
	}
}

// RotateSessionLease replaces the session's current lease with a new 600-second
// lease, superseding the old one in the same durable state write. The new
// lease is a sibling under the old lease's parent (so repeated renewals do not
// build an unbounded child chain), is bound to the same delegation/operations
// revision, and inherits the parent's remaining validity. Any active child of
// the old lease blocks rotation: the session must end/release rather than
// orphan children.
func (s *Store) RotateSessionLease(sessionID, principal, requestID string) (*Lease, Receipt, error) {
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
	is, err := s.loadIssuer()
	if err != nil {
		return nil, Receipt{}, err
	}
	var newLease *Lease
	err = s.mutate(func(st *State) error {
		now := s.now()
		s.expireLocked(st, now)
		rec := st.Sessions[sessionID]
		if rec == nil || rec.State != "active" {
			return ErrSessionNotFound
		}
		old := st.Leases[rec.LeaseID]
		if old == nil || old.State != "active" || !now.Before(old.ExpiresAt) {
			return ErrLeaseNotActive
		}
		if old.Holder != principal && !s.canRevokeSession(principal, old.ID) {
			return ErrNotDelegated
		}
		if err := v2LeaseStillAuthorized(st, old, principal); err != nil {
			return err
		}
		if st.Restricted || old.Epoch != st.Epoch || st.ScopeFencing[old.Scope] != old.Fencing {
			return ErrStaleFencing
		}
		if rec.Deadline.IsZero() || rec.Deadline.After(rec.CreatedAt.Add(ULP002LeaseTTL)) {
			return ErrCorrupt
		}
		if !old.Executing {
			return ErrNotExecuting
		}
		if now.Sub(old.RenewedAt) < ULP002RenewAfter {
			return ErrRenewTooEarly
		}
		for _, c := range st.Leases {
			if c.ParentLeaseID == old.ID && c.State == "active" && now.Before(c.ExpiresAt) {
				return fmt.Errorf("%w: child lease %s", ErrRotationChildBlocked, c.ID)
			}
		}
		for _, l := range st.Leases {
			if l.ID != old.ID && l.Scope == old.Scope && l.State == "active" && now.Before(l.ExpiresAt) {
				return fmt.Errorf("%w: overlapping lease %s on %s", ErrScopeBusy, l.ID, old.Scope)
			}
		}
		bound := now.Add(ULP002LeaseTTL)
		if old.ParentLeaseID != "" {
			p := st.Leases[old.ParentLeaseID]
			if p == nil || p.State != "active" || !now.Before(p.ExpiresAt) || p.Epoch != st.Epoch || p.Fencing != old.ParentFencing || st.ScopeFencing[p.Scope] != p.Fencing {
				return fmt.Errorf("%w: parent lease is not active", ErrInvalidRequest)
			}
			if p.ExpiresAt.Before(bound) {
				bound = p.ExpiresAt
			}
		}
		if !rec.Deadline.IsZero() && rec.Deadline.Before(bound) {
			bound = rec.Deadline
		}
		if !bound.After(now) {
			return fmt.Errorf("%w: session deadline reached", ErrLifetimeExceeded)
		}
		fencing := st.ScopeFencing[old.Scope] + 1
		st.ScopeFencing[old.Scope] = fencing
		ts := now
		newLease = &Lease{
			ID:            newID(),
			Holder:        principal,
			Scope:         old.Scope,
			Revision:      old.Revision,
			Fencing:       fencing,
			IssuedAt:      ts,
			ExpiresAt:     bound,
			Renewals:      0,
			MaxRenewals:   0,
			MaxLifetime:   bound.Sub(ts),
			State:         "active",
			RequestID:     requestID,
			CreatedAt:     ts,
			UpdatedAt:     ts,
			RenewedAt:     ts,
			ParentLeaseID: old.ParentLeaseID,
			ParentFencing: old.ParentFencing,
			Depth:         old.Depth,
			DelegationID:  old.DelegationID,
			Operations:    append([]string(nil), old.Operations...),
			Executing:     true,
			Epoch:         old.Epoch,
		}
		st.Leases[newLease.ID] = newLease
		old.State = "superseded"
		old.Reason = "rotated"
		old.UpdatedAt = ts
		rec.LeaseID = newLease.ID
		rec.Fencing = fencing
		rec.LastRenewal = ts
		rec.Renewals++
		rec.UpdatedAt = ts
		st.Requests[requestID] = &Request{Action: "rotate", LeaseID: newLease.ID, Holder: principal, Scope: old.Scope, Revision: old.Revision, At: ts}
		s.auditLocked(st, ts, "rotate_supersede", old, "superseded", "session="+sessionID+" new="+newLease.ID)
		s.auditLocked(st, ts, "rotate_grant", newLease, "granted", "session="+sessionID+" parent="+old.ParentLeaseID)
		return nil
	})
	if err != nil {
		return nil, Receipt{}, err
	}
	st, err := s.readState()
	if err != nil {
		return nil, Receipt{}, err
	}
	rc := is.sign(leaseReceipt("rotation", newLease, st))
	return newLease, rc, nil
}

func (s *Store) markSessionEnded(sessionID, leaseID, reason string) {
	_ = s.mutate(func(st *State) error {
		r := st.Sessions[sessionID]
		// A stale in-process supervisor (for example one that did not survive
		// a restart) must not end the session record now owned by another
		// supervisor after a lease rotation.
		if r != nil && r.State == "active" && r.LeaseID == leaseID {
			r.State = "ended"
			r.Reason = reason
			r.UpdatedAt = s.now()
		}
		return nil
	})
}
