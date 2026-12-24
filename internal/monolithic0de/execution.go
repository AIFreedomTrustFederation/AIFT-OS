package monolithic0de

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"
)

// V14 atomic execution. ExecuteTransaction is the only mutation path: lease
// validation, resource revision binding, the mutation and the durable receipt
// are written in one store critical section (native resources) or behind a
// resource-enforced conditional write (external-compatible resources). The
// old authorize-only path returns a decision and is not a commit path.

var (
	ErrResourceNotFound    = errors.New("monolithic0de: resource not found")
	ErrDriverMismatch      = errors.New("monolithic0de: resource driver does not match request")
	ErrNonAtomicDenied     = errors.New("monolithic0de: resource cannot enforce atomic authorization")
	ErrIdempotencyConflict = errors.New("monolithic0de: idempotency key reused with different parameters")
	ErrTransactionNotFound = errors.New("monolithic0de: transaction not found")
	ErrExternalCASFailed   = errors.New("monolithic0de: external conditional write failed")
	ErrResourceCASRevision = errors.New("monolithic0de: external resource revision changed")
)

type Resource struct {
	ID           string          `json:"id"`
	Driver       string          `json:"driver"` // native | external-conditional | external-restricted
	Revision     int64           `json:"revision"`
	Value        json.RawMessage `json:"value,omitempty"`
	Path         string          `json:"path,omitempty"`
	UpdatedAt    time.Time       `json:"updatedAt"`
	UpdatedLease string          `json:"updatedLease,omitempty"`
}

type Transaction struct {
	ID               string          `json:"id"`
	IdempotencyKey   string          `json:"idempotencyKey"`
	LeaseID          string          `json:"leaseId"`
	Fencing          int64           `json:"fencing"`
	Principal        string          `json:"principal"`
	Scope            string          `json:"scope"`
	Revision         string          `json:"revision"`
	Operation        string          `json:"operation"`
	ResourceID       string          `json:"resourceId"`
	ExpectedRevision int64           `json:"expectedRevision"`
	NewRevision      int64           `json:"newRevision"`
	Driver           string          `json:"driver"`
	Params           json.RawMessage `json:"params,omitempty"`
	State            string          `json:"state"` // prepared|committed|aborted|unknown
	Receipt          *Receipt        `json:"receipt,omitempty"`
	CreatedAt        time.Time       `json:"createdAt"`
	CommittedAt      time.Time       `json:"committedAt,omitempty"`
	Detail           string          `json:"detail,omitempty"`
}

type ExecuteRequest struct {
	LeaseID          string          `json:"leaseId"`
	Fencing          int64           `json:"fencing"`
	Scope            string          `json:"scope"`
	Revision         string          `json:"revision"`
	Operation        string          `json:"operation"`
	ResourceID       string          `json:"resourceId"`
	ExpectedRevision int64           `json:"expectedRevision"`
	IdempotencyKey   string          `json:"idempotencyKey"`
	Driver           string          `json:"driver"`
	Params           json.RawMessage `json:"params,omitempty"`
}

type ExecutionResult struct {
	Transaction *Transaction `json:"transaction,omitempty"`
	Receipt     *Receipt     `json:"receipt,omitempty"`
	Allowed     bool         `json:"allowed"`
	Atomic      bool         `json:"atomic"`
	Reason      string       `json:"reason,omitempty"`
}

func newTransaction(req ExecuteRequest, l *Lease, principal, state string, now time.Time, detail string) *Transaction {
	return &Transaction{
		ID:               newID(),
		IdempotencyKey:   req.IdempotencyKey,
		LeaseID:          l.ID,
		Fencing:          l.Fencing,
		Principal:        principal,
		Scope:            l.Scope,
		Revision:         l.Revision,
		Operation:        req.Operation,
		ResourceID:       req.ResourceID,
		ExpectedRevision: req.ExpectedRevision,
		Driver:           req.Driver,
		Params:           append(json.RawMessage(nil), req.Params...),
		State:            state,
		CreatedAt:        now,
		Detail:           detail,
	}
}

// transactionParamsEqual ignores insignificant JSON
// whitespace without weakening exact parameter binding.
func transactionParamsEqual(a, b json.RawMessage) bool {
	if bytes.Equal(a, b) {
		return len(a) == 0 || json.Valid(a)
	}

	var left, right bytes.Buffer

	if err := json.Compact(&left, a); err != nil {
		return false
	}

	if err := json.Compact(&right, b); err != nil {
		return false
	}

	return bytes.Equal(left.Bytes(), right.Bytes())
}

func (t *Transaction) sameRequest(req ExecuteRequest) bool {
	return t.LeaseID == req.LeaseID &&
		t.Fencing == req.Fencing &&
		t.Scope == req.Scope &&
		t.Revision == req.Revision &&
		t.Operation == req.Operation &&
		t.ResourceID == req.ResourceID &&
		t.ExpectedRevision == req.ExpectedRevision &&
		t.Driver == req.Driver &&
		transactionParamsEqual(t.Params, req.Params)
}

// txLeaseLocked validates the lease and all ULP-002 authorization fields under
// the store lock. It must not call mutate (non-reentrant).
func (s *Store) txLeaseLocked(st *State, principal string, req ExecuteRequest, now time.Time) (*Lease, error) {
	l, ok := st.Leases[req.LeaseID]
	if !ok {
		return nil, fmt.Errorf("%w: %s", ErrLeaseNotFound, req.LeaseID)
	}
	if l.State != "active" {
		if l.State == "expired" {
			return nil, fmt.Errorf("%w: %s", ErrExpired, req.LeaseID)
		}
		return nil, fmt.Errorf("%w: %s", ErrLeaseNotActive, req.LeaseID)
	}
	if !now.Before(l.ExpiresAt) {
		l.State = "expired"
		l.Reason = "expired"
		l.UpdatedAt = now
		s.auditLocked(st, now, "expire", l, "expired", "lease elapsed at execution")
		return nil, fmt.Errorf("%w: %s", ErrExpired, req.LeaseID)
	}
	if l.Holder != principal {
		return nil, fmt.Errorf("%w: %s", ErrHolderMismatch, req.LeaseID)
	}
	if l.Fencing != req.Fencing {
		return nil, fmt.Errorf("%w: %s", ErrStaleFencing, req.LeaseID)
	}
	if l.Scope != req.Scope {
		return nil, fmt.Errorf("%w: %s", ErrScopeMismatch, req.LeaseID)
	}
	if l.Revision != req.Revision {
		return nil, fmt.Errorf("%w: %s", ErrRevisionMismatch, req.LeaseID)
	}
	if st.ScopeFencing[l.Scope] != l.Fencing {
		return nil, fmt.Errorf("%w: %s", ErrStaleFencing, req.LeaseID)
	}
	if l.ParentLeaseID != "" {
		if _, _, err := s.parentForLocked(st, l.ParentLeaseID, l.Holder, l.Scope, l.Revision, l.ParentFencing, now); err != nil {
			return nil, err
		}
	}
	if err := v2LeaseStillAuthorized(st, l, principal); err != nil {
		if errors.Is(err, ErrRevoked) {
			return nil, fmt.Errorf("%w: %s", ErrRevoked, req.LeaseID)
		}
		return nil, fmt.Errorf("%w: %s", ErrNotDelegated, req.LeaseID)
	}
	if !containsOp(l.Operations, req.Operation) {
		return nil, fmt.Errorf("%w: %s", ErrOperationDenied, req.LeaseID)
	}
	return l, nil
}

// ExecuteTransaction prepares and commits one protected mutation. Native
// resources commit atomically with the lease validation and durable receipt.
// External-conditional resources use a durable prepared intent, a resource
// conditional write, then a commit/reconcile; external-restricted resources
// are denied without mutation.
func (s *Store) ExecuteTransaction(principal string, req ExecuteRequest) (ExecutionResult, error) {
	if req.IdempotencyKey == "" {
		return ExecutionResult{}, fmt.Errorf("%w: idempotency key required", ErrInvalidRequest)
	}
	if req.Driver == "external-conditional" {
		return s.executeExternalConditional(principal, req)
	}
	is, err := s.loadIssuer()
	if err != nil {
		return ExecutionResult{}, err
	}
	var out ExecutionResult
	err = s.mutate(func(st *State) error {
		now := s.now()
		s.expireLocked(st, now)
		if st.Restricted {
			out.Reason = "restricted"
			return ErrRestricted
		}
		l, err := s.txLeaseLocked(st, principal, req, now)
		if err != nil {
			out.Reason = err.Error()
			return err
		}
		// Idempotency is resolved before the current resource revision so a
		// replay of a committed intent is not rejected as a stale revision.
		if tx, exists := st.Transactions[req.IdempotencyKey]; exists {
			return s.replayTransaction(st, tx, req, &out)
		}
		res, ok := st.Resources[req.ResourceID]
		if !ok {
			return ErrResourceNotFound
		}
		if res.Driver != req.Driver {
			return ErrDriverMismatch
		}
		if res.Revision != req.ExpectedRevision {
			return ErrRevisionMismatch
		}
		if req.Driver == "external-restricted" {
			tx := newTransaction(req, l, principal, "aborted", now, "non-atomic resource: no atomic authorization claimed")
			st.Transactions[req.IdempotencyKey] = tx
			s.auditLocked(st, now, "execute_rejected", l, "aborted", "non-atomic resource")
			out.Transaction = tx
			out.Allowed = false
			out.Atomic = false
			out.Reason = "non_atomic_resource"
			return nil
		}
		if req.Driver != "native" {
			return ErrDriverMismatch
		}
		newRev := res.Revision + 1
		res.Revision = newRev
		res.Value = append(json.RawMessage(nil), req.Params...)
		res.UpdatedAt = now
		res.UpdatedLease = l.ID
		tx := newTransaction(req, l, principal, "committed", now, "")
		tx.NewRevision = newRev
		tx.CommittedAt = now
		rc := leaseReceipt("execution", l, st)
		rc.Operation = req.Operation
		rc.ResourceID = req.ResourceID
		rc.ResourceRevision = newRev
		rc.Epoch = st.Epoch
		signed := is.sign(rc)
		tx.Receipt = &signed
		st.Transactions[req.IdempotencyKey] = tx
		s.auditLocked(st, now, "execute", l, "committed", fmt.Sprintf("resource=%s new_revision=%d", req.ResourceID, newRev))
		out.Transaction = tx
		out.Receipt = &signed
		out.Allowed = true
		out.Atomic = true
		return nil
	})
	return out, err
}

func (s *Store) replayTransaction(st *State, tx *Transaction, req ExecuteRequest, out *ExecutionResult) error {
	if !tx.sameRequest(req) {
		return ErrIdempotencyConflict
	}
	out.Transaction = tx
	out.Receipt = tx.Receipt
	out.Allowed = tx.State == "committed"
	out.Atomic = true
	switch tx.State {
	case "aborted":
		out.Reason = tx.Detail
	case "prepared":
		out.Reason = "transaction_prepared_not_committed"
	case "unknown":
		out.Reason = "unknown_outcome"
	}
	return nil
}

// executeExternalConditional uses a durable prepared intent, a resource
// conditional write, then a commit. If the process dies between the conditional
// write and the commit, ReconcileTransaction resolves the prepared intent from
// the resource's actual revision/value.
func (s *Store) executeExternalConditional(principal string, req ExecuteRequest) (ExecutionResult, error) {
	is, err := s.loadIssuer()
	if err != nil {
		return ExecutionResult{}, err
	}
	var existing bool
	// Phase 1: durable prepared intent before touching the external resource.
	if err := s.mutate(func(st *State) error {
		now := s.now()
		s.expireLocked(st, now)
		if st.Restricted {
			return ErrRestricted
		}
		l, err := s.txLeaseLocked(st, principal, req, now)
		if err != nil {
			return err
		}
		if tx, exists := st.Transactions[req.IdempotencyKey]; exists {
			if tx.Principal != principal || !tx.sameRequest(req) {
				return ErrIdempotencyConflict
			}
			existing = true
			return nil
		}

		res, ok := st.Resources[req.ResourceID]
		if !ok {
			return ErrResourceNotFound
		}
		if res.Driver != req.Driver {
			return ErrDriverMismatch
		}
		if res.Revision != req.ExpectedRevision {
			return ErrRevisionMismatch
		}

		tx := newTransaction(req, l, principal, "prepared", now, "")
		tx.NewRevision = res.Revision + 1
		st.Transactions[req.IdempotencyKey] = tx
		s.auditLocked(st, now, "execute_prepare", l, "prepared", "resource="+req.ResourceID)
		return nil
	}); err != nil {
		return ExecutionResult{}, err
	}
	if existing {
		tx, err := s.GetTransaction(req.IdempotencyKey)
		if err != nil {
			return ExecutionResult{}, err
		}

		var out ExecutionResult
		if err := s.replayTransaction(nil, tx, req, &out); err != nil {
			return ExecutionResult{}, err
		}
		return out, nil
	}

	crashPoint("after_prepare")
	// Phase 2: revalidate under the store lock, perform the resource
	// conditional write and commit the receipt in one critical section. The
	// lock prevents a revocation from interleaving between validation and the
	// resource write. A crash after the resource write but before the state
	// write leaves a prepared intent that ReconcileTransaction resolves.
	if err := s.mutate(func(st *State) error {
		now := s.now()
		t := st.Transactions[req.IdempotencyKey]
		if t == nil || t.State != "prepared" {
			return ErrTransactionNotFound
		}
		s.expireLocked(st, now)

		abort := func(reason string) error {
			t.State = "aborted"
			t.Detail = reason
			s.auditLocked(
				st, now, "execute_abort",
				nil, "aborted", reason,
			)
			return nil
		}

		if st.Restricted {
			return abort("restricted before external commit")
		}

		if t.Principal != principal || !t.sameRequest(req) {
			return abort("transaction binding changed")
		}

		// Revalidate the complete authorization contract,
		// not only the lease state and expiry.
		l, err := s.txLeaseLocked(st, principal, req, now)
		if err != nil {
			return abort(err.Error())
		}

		r := st.Resources[t.ResourceID]
		if r == nil {
			return abort("resource missing before external commit")
		}

		if r.Driver != t.Driver {
			return abort("resource driver changed before external commit")
		}

		if r.Revision != t.ExpectedRevision {
			t.State = "aborted"
			t.Detail = "resource revision changed before external commit"
			s.auditLocked(st, now, "execute_abort", nil, "aborted", t.Detail)
			return nil
		}
		if err := commitFileCAS(r.Path, t.ExpectedRevision, t.NewRevision, t.Params); err != nil {
			t.State = "aborted"
			t.Detail = err.Error()
			s.auditLocked(st, now, "execute_abort", nil, "aborted", err.Error())
			return nil
		}
		crashPoint("after_resource_write")
		r.Revision = t.NewRevision
		r.Value = append(json.RawMessage(nil), t.Params...)
		r.UpdatedAt = now
		r.UpdatedLease = l.ID
		t.State = "committed"
		t.CommittedAt = now
		rc := leaseReceipt("execution", l, st)
		rc.Operation = t.Operation
		rc.ResourceID = t.ResourceID
		rc.ResourceRevision = t.NewRevision
		rc.Epoch = st.Epoch
		signed := is.sign(rc)
		t.Receipt = &signed
		s.auditLocked(st, now, "execute", l, "committed", fmt.Sprintf("resource=%s new_revision=%d", t.ResourceID, t.NewRevision))
		return nil
	}); err != nil {
		return ExecutionResult{}, err
	}
	crashPoint("after_commit")
	tx, err := s.GetTransaction(req.IdempotencyKey)
	if err != nil {
		return ExecutionResult{}, err
	}
	return ExecutionResult{Transaction: tx, Receipt: tx.Receipt, Allowed: tx.State == "committed", Atomic: tx.State == "committed", Reason: tx.Detail}, nil
}

// GetTransaction returns a transaction by idempotency key.
func (s *Store) GetTransaction(idempotencyKey string) (*Transaction, error) {
	st, err := s.readState()
	if err != nil {
		return nil, err
	}
	ensureV2(st)
	tx, ok := st.Transactions[idempotencyKey]
	if !ok {
		return nil, ErrTransactionNotFound
	}
	cp := *tx
	return &cp, nil
}

// GetResource returns a copy of a resource.
func (s *Store) GetResource(id string) (*Resource, error) {
	st, err := s.readState()
	if err != nil {
		return nil, err
	}
	ensureV2(st)
	r, ok := st.Resources[id]
	if !ok {
		return nil, ErrResourceNotFound
	}
	cp := *r
	cp.Value = append(json.RawMessage(nil), r.Value...)
	return &cp, nil
}

// ReconcileTransaction resolves a prepared external-conditional transaction
// against the resource's actual revision/value. It is idempotent and safe to
// call after a crash or an unknown outcome.
func (s *Store) ReconcileTransaction(idempotencyKey string) (*Transaction, error) {
	err := s.mutate(func(st *State) error {
		now := s.now()
		tx := st.Transactions[idempotencyKey]
		if tx == nil || tx.State != "prepared" {
			return nil
		}
		if tx.Driver != "external-conditional" {
			return nil
		}
		r := st.Resources[tx.ResourceID]
		if r == nil {
			tx.State = "unknown"
			tx.Detail = "resource missing during reconciliation"
			return nil
		}
		current, err := readFileCAS(r.Path)
		if err != nil {
			tx.State = "unknown"
			tx.Detail = "resource unreadable during reconciliation: " + err.Error()
			return nil
		}
		switch {
		case current.Revision == tx.NewRevision && transactionParamsEqual(current.Value, tx.Params):
			tx.State = "committed"
			tx.CommittedAt = s.now()
			r.Revision = tx.NewRevision
			r.Value = append(json.RawMessage(nil), tx.Params...)
			r.UpdatedLease = tx.LeaseID
			// A reconciled external commit must still receive a signed receipt;
			// recovery must not leave a committed resource without one.
			is, err := s.loadIssuer()
			if err != nil {
				tx.State = "unknown"
				tx.Detail = "receipt issuance failed: " + err.Error()
				return nil
			}
			l := st.Leases[tx.LeaseID]
			if l == nil {
				tx.State = "unknown"
				tx.Detail = "lease missing during receipt issuance"
				return nil
			}
			rc := leaseReceipt("execution", l, st)
			rc.Operation = tx.Operation
			rc.ResourceID = tx.ResourceID
			rc.ResourceRevision = tx.NewRevision
			rc.Epoch = st.Epoch
			signed := is.sign(rc)
			tx.Receipt = &signed
			s.auditLocked(st, now, "execute_reconciled", l, "committed",
				fmt.Sprintf("resource=%s new_revision=%d reconciled", tx.ResourceID, tx.NewRevision))
		case current.Revision == tx.ExpectedRevision:
			tx.State = "aborted"
			tx.Detail = "external resource unchanged"
		default:
			tx.State = "unknown"
			tx.Detail = fmt.Sprintf("external resource revision %d neither expected %d nor prepared %d", current.Revision, tx.ExpectedRevision, tx.NewRevision)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return s.GetTransaction(idempotencyKey)
}

type fileCAS struct {
	Revision int64           `json:"revision"`
	Value    json.RawMessage `json:"value"`
}

func readFileCAS(path string) (fileCAS, error) {
	var v fileCAS
	data, err := os.ReadFile(path)
	if err != nil {
		return v, err
	}
	if err := json.Unmarshal(data, &v); err != nil {
		return v, err
	}
	return v, nil
}

// commitFileCAS performs an atomic compare-and-swap on a JSON resource file:
// the new revision/value is written to a temp file, fsynced, and renamed over
// the target only if the current revision still equals expected. A crash after
// the rename leaves the resource at newRevision for ReconcileTransaction.
func commitFileCAS(path string, expected, newRev int64, value json.RawMessage) error {
	current, err := readFileCAS(path)
	if err != nil {
		return err
	}
	if current.Revision != expected {
		return fmt.Errorf("%w: have %d want %d", ErrResourceCASRevision, current.Revision, expected)
	}
	next := fileCAS{Revision: newRev, Value: append(json.RawMessage(nil), value...)}
	data, err := json.Marshal(next)
	if err != nil {
		return err
	}
	dir := filepath.Dir(path)
	tmp, err := os.CreateTemp(dir, ".cas-*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName)
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpName, path); err != nil {
		return err
	}
	if d, err := os.Open(dir); err == nil {
		_ = d.Sync()
		_ = d.Close()
	}
	return nil
}

// ValidateLease checks a lease against the principal, exact scope/revision and
// operation at the current temporal state. It is used by operational gates
// (publication, deployment, remote execution) before an external side effect.
func (s *Store) ValidateLease(principal, leaseID string, fencing int64, scope, revision, operation string) (*Lease, error) {
	var l *Lease
	err := s.mutate(func(st *State) error {
		now := s.now()
		s.expireLocked(st, now)
		if st.Restricted {
			return ErrRestricted
		}
		var err error
		l, err = s.txLeaseLocked(st, principal, ExecuteRequest{
			LeaseID: leaseID, Fencing: fencing, Scope: scope, Revision: revision, Operation: operation,
		}, now)
		return err
	})
	if err != nil {
		return nil, err
	}
	cp := *l
	return &cp, nil
}
