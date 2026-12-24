// Package monolithic0de implements the Monolithic0de native coordination module
// and ULP-001 (Universal Lease Protocol): durable, scope-bound, fenced leases
// with bounded renewal, expiry and recovery, idempotent acquisition, replay
// resistance, an append-only audit chain, and a mutation boundary that rejects
// unauthorized, stale, expired or incorrectly scoped work.
//
// The lease is a machine-enforced authorization prerequisite. Read-only
// inspection/status does not require a lease; every protected mutation must
// present a valid, unexpired, correctly scoped lease whose fencing token equals
// the current scope fencing token at the mutation boundary.
package monolithic0de

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

const (
	// StandardLease is the ULP-001 standard lease duration: exactly 600 seconds.
	StandardLease = 600 * time.Second
	// Worker attempt-lease limits reconcile the existing AIFT-OS automation and
	// remote-worker protocol (240s lease, 30s renewal, 300s hard timeout) under
	// a ULP-001 engineering lease. An attempt is a child lease: it cannot outlive
	// its parent, cannot exceed 240s, and every renewal/check is gated by the parent.
	DefaultWorkerAttemptLease  = 240 * time.Second
	DefaultWorkerRenewInterval = 30 * time.Second
	DefaultWorkerHardTimeout   = 300 * time.Second
	WorkerChildSuffix          = "/worker"
	DefaultMaxRenewals         = 3
	DefaultMaxLifetime         = 3600 * time.Second
	StateVersion               = 1
)

var (
	ErrInvalidRequest   = errors.New("monolithic0de: invalid request")
	ErrScopeBusy        = errors.New("monolithic0de: scope busy")
	ErrLeaseNotFound    = errors.New("monolithic0de: lease not found")
	ErrLeaseNotActive   = errors.New("monolithic0de: lease not active")
	ErrExpired          = errors.New("monolithic0de: lease expired")
	ErrStaleFencing     = errors.New("monolithic0de: stale fencing token")
	ErrHolderMismatch   = errors.New("monolithic0de: holder mismatch")
	ErrScopeMismatch    = errors.New("monolithic0de: scope mismatch")
	ErrRevisionMismatch = errors.New("monolithic0de: revision mismatch")
	ErrRenewalsExceeded = errors.New("monolithic0de: renewal limit exceeded")
	ErrLifetimeExceeded = errors.New("monolithic0de: maximum lease lifetime exceeded")
	ErrConflict         = errors.New("monolithic0de: request replay with different parameters")
	ErrStoreBusy        = errors.New("monolithic0de: store busy")
	ErrCorrupt          = errors.New("monolithic0de: corrupt store")
)

type State struct {
	Version      int                 `json:"version"`
	Leases       map[string]*Lease   `json:"leases"`
	ScopeFencing map[string]int64    `json:"scopeFencing"`
	Requests     map[string]*Request `json:"requests"`
	Audit        []AuditEntry        `json:"audit"`
	Seq          int64               `json:"seq"`
	Chain        string              `json:"chain"`

	// ULP-002 standing-delegation state. These maps are optional so that
	// ULP-001 stores written before ULP-002 remain readable unchanged.
	Principals  map[string]*Principal  `json:"principals,omitempty"`
	Delegations map[string]*Delegation `json:"delegations,omitempty"`
	Evidence    map[string]*Evidence   `json:"evidence,omitempty"`
	Acceptances map[string]*Acceptance `json:"acceptances,omitempty"`
	Nonces      map[string]time.Time   `json:"nonces,omitempty"`

	// V14 atomic execution and temporal integrity. Optional so older ULP-001
	// stores remain readable; ensureV2 initialises them.
	Resources        map[string]*Resource    `json:"resources,omitempty"`
	Transactions     map[string]*Transaction `json:"transactions,omitempty"`
	MaxSeenAt        time.Time               `json:"maxSeenAt,omitempty"`
	Epoch            int64                   `json:"epoch,omitempty"`
	MutationSeq      int64                   `json:"mutationSeq,omitempty"`
	Restricted       bool                    `json:"restricted,omitempty"`
	RestrictedReason string                  `json:"restrictedReason,omitempty"`
	// ULP-002.4 durable lease sessions. Sessions are persisted alongside the
	// leases they own so a process restart can restore renewal supervision
	// instead of dropping the holder's session context. Optional for ULP-001
	// stores written before this field existed.
	Sessions map[string]*SessionRecord `json:"sessions,omitempty"`

	// ULP-002 native OAuth authorization server state (digests only).
	OAuthClients  map[string]*OAuthClient  `json:"oauthClients,omitempty"`
	OAuthRequests map[string]*OAuthRequest `json:"oauthRequests,omitempty"`
	OAuthGrants   map[string]*OAuthGrant   `json:"oauthGrants,omitempty"`
	OAuthTokens   map[string]*OAuthToken   `json:"oauthTokens,omitempty"`
}

type Lease struct {
	ID            string        `json:"id"`
	Holder        string        `json:"holder"`
	Scope         string        `json:"scope"`
	Revision      string        `json:"revision"`
	Fencing       int64         `json:"fencing"`
	IssuedAt      time.Time     `json:"issuedAt"`
	ExpiresAt     time.Time     `json:"expiresAt"`
	Renewals      int           `json:"renewals"`
	MaxRenewals   int           `json:"maxRenewals"`
	MaxLifetime   time.Duration `json:"maxLifetime"`
	State         string        `json:"state"` // active|expired|released|superseded
	RequestID     string        `json:"requestId,omitempty"`
	CreatedAt     time.Time     `json:"createdAt"`
	UpdatedAt     time.Time     `json:"updatedAt"`
	Reason        string        `json:"reason,omitempty"`
	ParentLeaseID string        `json:"parentLeaseId,omitempty"`
	ParentFencing int64         `json:"parentFencing,omitempty"`

	// ULP-002 fields (empty for ULP-001 leases).
	DelegationID string    `json:"delegationId,omitempty"`
	Operations   []string  `json:"operations,omitempty"`
	Depth        int       `json:"depth,omitempty"`
	Executing    bool      `json:"executing,omitempty"`
	RenewedAt    time.Time `json:"renewedAt,omitempty"`
	Epoch        int64     `json:"epoch,omitempty"`
}

type Request struct {
	Action   string    `json:"action"` // acquire|renew|release
	LeaseID  string    `json:"leaseId,omitempty"`
	Holder   string    `json:"holder,omitempty"`
	Scope    string    `json:"scope,omitempty"`
	Revision string    `json:"revision,omitempty"`
	At       time.Time `json:"at"`
}

type AuditEntry struct {
	Seq           int64     `json:"seq"`
	TS            time.Time `json:"ts"`
	Action        string    `json:"action"`
	LeaseID       string    `json:"leaseId,omitempty"`
	Holder        string    `json:"holder,omitempty"`
	Scope         string    `json:"scope,omitempty"`
	Revision      string    `json:"revision,omitempty"`
	Fencing       int64     `json:"fencing,omitempty"`
	RequestID     string    `json:"requestId,omitempty"`
	ParentLeaseID string    `json:"parentLeaseId,omitempty"`
	ParentFencing int64     `json:"parentFencing,omitempty"`
	Result        string    `json:"result"`
	Detail        string    `json:"detail,omitempty"`
	PrevHash      string    `json:"prevHash"`
	Hash          string    `json:"hash"`
}

type AcquireRequest struct {
	RequestID     string        `json:"requestId"`
	Holder        string        `json:"holder"`
	Scope         string        `json:"scope"`
	Revision      string        `json:"revision"`
	ParentLeaseID string        `json:"parentLeaseId,omitempty"`
	TTL           time.Duration `json:"ttl,omitempty"`
	MaxRenewals   int           `json:"maxRenewals,omitempty"`
	MaxLifetime   time.Duration `json:"maxLifetime,omitempty"`

	// v2 is set only by the authenticated ULP-002 path (AcquireAuthenticated).
	v2 *acquireV2Hook
}

type RenewRequest struct {
	RequestID string
	LeaseID   string
	Holder    string
	Fencing   int64
	TTL       time.Duration

	// v2 is set only by the authenticated ULP-002 path.
	v2 func(st *State, l *Lease, now time.Time) error
}

type ReleaseRequest struct {
	RequestID string
	LeaseID   string
	Holder    string
	Fencing   int64

	v2 func(st *State, l *Lease, now time.Time) error
}

type MutationRequest struct {
	LeaseID  string `json:"leaseId"`
	Holder   string `json:"holder"`
	Fencing  int64  `json:"fencing"`
	Scope    string `json:"scope"`
	Revision string `json:"revision"`

	// v2 is an additional ULP-002 check evaluated under the store lock after
	// every ULP-001 check passed; a non-empty reason denies.
	v2 func(st *State, l *Lease, now time.Time) string
}

type MutationDecision struct {
	Allowed bool   `json:"allowed"`
	Lease   *Lease `json:"lease,omitempty"`
	Reason  string `json:"reason,omitempty"`
}

type Status struct {
	Initialized  bool   `json:"initialized"`
	Leases       int    `json:"leases"`
	ActiveNow    int    `json:"activeNow"`
	Expired      int    `json:"expired"`
	Released     int    `json:"released"`
	Scopes       int    `json:"scopes"`
	AuditEntries int    `json:"auditEntries"`
	AuditHead    string `json:"auditHead"`
	Node         string `json:"node"`
	StorePath    string `json:"storePath"`
}

type RecoveryReport struct {
	At        time.Time `json:"at"`
	Expired   int       `json:"expired"`
	Active    int       `json:"active"`
	Released  int       `json:"released"`
	Other     int       `json:"other"`
	Scopes    int       `json:"scopes"`
	AuditHead string    `json:"auditHead"`
}

type Store struct {
	mu             sync.Mutex
	dir            string
	now            func() time.Time
	lockPath       string
	lockFile       *os.File
	statePath      string
	anchorPath     string
	witnessPath    string
	requireWitness bool
	initializing   bool

	// sessions holds in-memory automatic renewal/release sessions for this
	// process. Durable lease state remains in state.json; a process restart
	// stops renewal, so the 600s lease expires rather than being silently
	// extended by a dead process.
	sessionsMu sync.Mutex
	sessions   map[string]*LeaseSession
}

func Open(dir string, now func() time.Time) (*Store, error) {
	return OpenWithOptions(dir, now, OpenOptions{WitnessPath: filepath.Join(dir, "temporal-witness.json"), RequireWitness: true})
}

// OpenOptions controls witness provisioning. RequireWitness defaults to true
// for production: an existing state without a witness must not be silently
// treated as authoritative. AdoptMissingWitness is an explicit migration path.
type OpenOptions struct {
	WitnessPath         string
	RequireWitness      bool
	AdoptMissingWitness bool
}

func OpenWithOptions(dir string, now func() time.Time, opts OpenOptions) (*Store, error) {
	if now == nil {
		now = time.Now
	}
	if err := os.MkdirAll(dir, 0700); err != nil {
		return nil, err
	}
	info, statErr := os.Stat(dir)
	if statErr != nil || !info.IsDir() {
		return nil, fmt.Errorf("%w: directory not found or not a directory", ErrCorrupt)
	}
	if info.Mode().Perm()&0o077 != 0 {
		if err := os.Chmod(dir, 0700); err != nil {
			return nil, fmt.Errorf("%w: cannot restrict directory permissions", ErrCorrupt)
		}
	}
	if opts.WitnessPath == "" {
		opts.WitnessPath = filepath.Join(dir, "temporal-witness.json")
	}
	if opts.RequireWitness {
		opts.RequireWitness = true
	}
	s := &Store{
		dir:            dir,
		now:            now,
		lockPath:       filepath.Join(dir, "lock"),
		statePath:      filepath.Join(dir, "state.json"),
		anchorPath:     filepath.Join(dir, "temporal.json"),
		witnessPath:    opts.WitnessPath,
		requireWitness: opts.RequireWitness,
		sessions:       map[string]*LeaseSession{},
	}
	if _, err := os.Stat(s.statePath); errors.Is(err, os.ErrNotExist) {
		// A missing state file is only a new store if nothing records an
		// earlier one. The anchor and witness are written on every mutation,
		// so either surviving means the state was lost or removed; starting a
		// fresh genesis state would silently erase the audit log and restart
		// scope fencing. Removing state, anchor and witness together is the
		// deliberate way to start over.
		if err := s.checkNoPriorHistory(); err != nil {
			return nil, err
		}
		s.initializing = true
		if err := s.mutate(func(st *State) error { return nil }); err != nil {
			return nil, err
		}
		s.initializing = false
		return s, nil
	} else if err != nil {
		return nil, err
	}
	if _, err := os.Stat(s.witnessPath); err != nil {
		if errors.Is(err, os.ErrNotExist) && opts.AdoptMissingWitness {
			st, err := s.readState()
			if err != nil {
				return nil, err
			}
			if err := s.writeWitness(st); err != nil {
				return nil, err
			}
		} else {
			return nil, fmt.Errorf("%w: witness %s missing; restore it or use OpenWithOptions with AdoptMissingWitness", ErrWitnessUnavailable, s.witnessPath)
		}
	}
	if _, err := s.readState(); err != nil {
		return nil, err
	}
	// Restore renewal ownership for durable sessions before serving. A
	// restart must not leave an active lease without a supervisor or a
	// supervisor without a durable record.
	s.restoreSessions()
	return s, nil
}

// checkNoPriorHistory reports ErrStateMissing when the anchor or a witness
// with recorded mutations exists without a state file.
func (s *Store) checkNoPriorHistory() error {
	if _, err := os.Stat(s.anchorPath); err == nil {
		return fmt.Errorf("%w: anchor %s exists; restore state.json from backup, or remove state, anchor and witness together to start a new store", ErrStateMissing, s.anchorPath)
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	w, err := readWitness(s.witnessPath)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("%w: witness %s unreadable: %v", ErrStateMissing, s.witnessPath, err)
	}
	if w.Seq > 0 {
		return fmt.Errorf("%w: witness %s records %d mutations; restore state.json from backup, or remove state, anchor and witness together to start a new store", ErrStateMissing, s.witnessPath, w.Seq)
	}
	return nil
}

// auditGenesis is the chain value before the first audit entry. Every audit
// log starts from it; the log is append-only and never compacted.
func auditGenesis() string {
	sum := sha256.Sum256([]byte("aift-monolithic0de-genesis"))
	return hex.EncodeToString(sum[:])
}

func newState() *State {
	return &State{
		Version:      StateVersion,
		Leases:       map[string]*Lease{},
		ScopeFencing: map[string]int64{},
		Requests:     map[string]*Request{},
		Audit:        []AuditEntry{},
		Seq:          0,
		Chain:        auditGenesis(),
	}
}

func (s *Store) readState() (*State, error) {
	data, err := os.ReadFile(s.statePath)
	if errors.Is(err, os.ErrNotExist) {
		return newState(), nil
	}
	if err != nil {
		return nil, err
	}
	var st State
	if err := json.Unmarshal(data, &st); err != nil {
		return nil, fmt.Errorf("%w: %v", ErrCorrupt, err)
	}
	if st.Version != StateVersion || st.Leases == nil || st.ScopeFencing == nil || st.Requests == nil {
		return nil, ErrCorrupt
	}
	if st.Audit == nil {
		st.Audit = []AuditEntry{}
	}
	if st.Sessions == nil {
		st.Sessions = map[string]*SessionRecord{}
	}
	return &st, nil
}

func (s *Store) writeState(st *State) error {
	st.Version = StateVersion
	data, err := json.MarshalIndent(st, "", "  ")
	if err != nil {
		return err
	}
	tmp := fmt.Sprintf("%s.tmp-%d", s.statePath, time.Now().UnixNano())
	f, err := os.OpenFile(tmp, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	if _, err := f.Write(data); err != nil {
		f.Close()
		os.Remove(tmp)
		return err
	}
	if err := f.Sync(); err != nil {
		f.Close()
		os.Remove(tmp)
		return err
	}
	if err := f.Close(); err != nil {
		os.Remove(tmp)
		return err
	}
	if err := os.Rename(tmp, s.statePath); err != nil {
		os.Remove(tmp)
		return err
	}
	if d, err := os.Open(s.dir); err == nil {
		_ = d.Sync()
		_ = d.Close()
	}
	return nil
}

// mutate serializes, reloads the authoritative state from disk, applies fn and
// persists atomically (temp + fsync + rename + directory fsync).
func (s *Store) mutate(fn func(*State) error) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.lock(); err != nil {
		return err
	}
	defer s.unlock()
	st, err := s.readState()
	if err != nil {
		return err
	}
	ensureV2(st)
	// Hash the state as it was read, before this mutation touches it, so the
	// witness check compares like with like.
	persistedSeq := st.MutationSeq
	persisted := *st
	persistedHash := stateHash(&persisted)
	st.MutationSeq++
	if err := s.alignTemporalLocked(st, persistedSeq, persistedHash); err != nil {
		// Persist the restricted/rolled-back terminal state and anchor before
		// returning, so a restart cannot silently trust the older clock again.
		if err := s.writeState(st); err != nil {
			return err
		}
		if err := s.writeAnchor(st); err != nil {
			return err
		}
		// Do not overwrite a witness that is ahead: it is the rollback evidence.
		_ = s.writeWitnessIfNotAhead(st)
		return err
	}
	if err := fn(st); err != nil {
		// Persist terminal transitions even on denial (for example expiry) so a
		// later restart cannot undo them or trust a stale clock.
		if err := s.writeState(st); err != nil {
			return err
		}
		if err := s.writeAnchor(st); err != nil {
			return err
		}
		_ = s.writeWitnessIfNotAhead(st)
		return err
	}
	if err := s.writeState(st); err != nil {
		return err
	}
	if err := s.writeAnchor(st); err != nil {
		return err
	}
	return s.writeWitness(st)
}

// mutateRaw performs a state transition without the temporal alignment gate.
// It is limited to operator recovery actions that must clear a restricted
// flag; normal operations use mutate and remain fail-closed.
func (s *Store) mutateRaw(fn func(*State) error) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.lock(); err != nil {
		return err
	}
	defer s.unlock()
	st, err := s.readState()
	if err != nil {
		return err
	}
	ensureV2(st)
	st.MutationSeq++
	if err := fn(st); err != nil {
		if errors.Is(err, ErrNotRestricted) {
			// A refused recovery on a healthy store writes nothing.
			return err
		}
		if err := s.writeState(st); err != nil {
			return err
		}
		if err := s.writeAnchor(st); err != nil {
			return err
		}
		_ = s.writeWitnessIfNotAhead(st)
		return err
	}
	if err := s.writeState(st); err != nil {
		return err
	}
	if err := s.writeAnchor(st); err != nil {
		return err
	}
	return s.writeWitness(st)
}

func newID() string {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		panic(err)
	}
	return hex.EncodeToString(b[:])
}

func auditHash(e AuditEntry) string {
	copy := e
	copy.Hash = ""
	data, _ := json.Marshal(copy)
	sum := sha256.Sum256([]byte(e.PrevHash + string(data)))
	return hex.EncodeToString(sum[:])
}

func (s *Store) auditLocked(st *State, ts time.Time, action string, lease *Lease, result, detail string) {
	st.Seq++
	e := AuditEntry{
		Seq:      st.Seq,
		TS:       ts,
		Action:   action,
		Result:   result,
		Detail:   detail,
		PrevHash: st.Chain,
	}
	if lease != nil {
		e.LeaseID = lease.ID
		e.Holder = lease.Holder
		e.Scope = lease.Scope
		e.Revision = lease.Revision
		e.Fencing = lease.Fencing
		if lease.ParentLeaseID != "" {
			e.ParentLeaseID = lease.ParentLeaseID
			e.ParentFencing = lease.ParentFencing
		}
	}
	e.Hash = auditHash(e)
	st.Audit = append(st.Audit, e)
	st.Chain = e.Hash
}

// expireLocked marks lapsed leases expired. It must run under the store lock.
func (s *Store) expireLocked(st *State, now time.Time) int {
	count := 0
	for _, l := range st.Leases {
		if l.State == "active" && !now.Before(l.ExpiresAt) {
			l.State = "expired"
			l.Reason = "expired"
			l.UpdatedAt = now
			s.auditLocked(st, now, "expire", l, "expired", "lease elapsed")
			count++
		}
	}
	return count
}

// parentForLocked validates that parentID is an active, unexpired, correctly
// held lease whose scope fencing has not moved and whose revision matches, and
// that childScope is a child scope beneath the parent. It returns the parent
// and the remaining parent lifetime. Must run under the store lock.
func (s *Store) parentForLocked(st *State, parentID, holder, childScope, childRevision string, expectedParentFencing int64, now time.Time) (*Lease, time.Duration, error) {
	parent, ok := st.Leases[parentID]
	if !ok {
		return nil, 0, ErrLeaseNotFound
	}
	if parent.State != "active" {
		if parent.State == "expired" && !now.Before(parent.ExpiresAt) {
			return nil, 0, fmt.Errorf("%w: parent %s", ErrExpired, parentID)
		}
		return nil, 0, fmt.Errorf("%w: parent %s", ErrLeaseNotActive, parentID)
	}
	if !now.Before(parent.ExpiresAt) {
		return nil, 0, fmt.Errorf("%w: parent %s", ErrExpired, parentID)
	}
	if parent.Holder != holder {
		return nil, 0, ErrHolderMismatch
	}
	if st.ScopeFencing[parent.Scope] != parent.Fencing {
		return nil, 0, fmt.Errorf("%w: parent %s", ErrStaleFencing, parentID)
	}
	if expectedParentFencing != 0 && parent.Fencing != expectedParentFencing {
		return nil, 0, fmt.Errorf("%w: parent %s", ErrStaleFencing, parentID)
	}
	if parent.Revision != childRevision {
		return nil, 0, fmt.Errorf("%w: parent %s", ErrRevisionMismatch, parentID)
	}
	if !strings.HasPrefix(childScope, parent.Scope+"/") {
		return nil, 0, fmt.Errorf("%w: child scope %q is not under parent %q", ErrInvalidRequest, childScope, parent.Scope)
	}
	remaining := parent.ExpiresAt.Sub(now)
	if remaining <= 0 {
		return nil, 0, ErrExpired
	}
	return parent, remaining, nil
}

func parentReason(err error) string {
	switch {
	case err == nil:
		return ""
	case errors.Is(err, ErrLeaseNotFound):
		return "parent_not_found"
	case errors.Is(err, ErrExpired):
		return "parent_expired"
	case errors.Is(err, ErrStaleFencing):
		return "parent_stale"
	case errors.Is(err, ErrRevisionMismatch):
		return "parent_revision_mismatch"
	case errors.Is(err, ErrHolderMismatch):
		return "parent_holder_mismatch"
	case errors.Is(err, ErrLeaseNotActive):
		return "parent_not_active"
	default:
		return "parent_invalid"
	}
}

// Acquire atomically grants a lease for a scope, binds the source revision and
// returns the fencing token. A repeated request id with identical parameters
// returns the original lease (idempotent); different parameters under the same
// request id are rejected as replay conflicts. An active lease on the scope is
// exclusive.
func (s *Store) Acquire(req AcquireRequest) (*Lease, string, error) {
	if req.Holder == "" || req.Scope == "" {
		return nil, "", ErrInvalidRequest
	}
	ttl := req.TTL
	if ttl == 0 {
		ttl = StandardLease
	}
	if ttl <= 0 || ttl > StandardLease {
		return nil, "", ErrInvalidRequest
	}
	maxRenewals := req.MaxRenewals
	if maxRenewals == 0 {
		maxRenewals = DefaultMaxRenewals
	}
	maxLifetime := req.MaxLifetime
	if maxLifetime == 0 {
		maxLifetime = DefaultMaxLifetime
	}
	if maxRenewals < 0 || maxLifetime <= 0 || maxLifetime < ttl {
		return nil, "", ErrInvalidRequest
	}
	var out *Lease
	result := ""
	err := s.mutate(func(st *State) error {
		now := s.now()
		s.expireLocked(st, now)
		if req.RequestID != "" {
			if r, ok := st.Requests[req.RequestID]; ok {
				if r.Action == "acquire" && r.Holder == req.Holder && r.Scope == req.Scope && r.Revision == req.Revision {
					lease, ok := st.Leases[r.LeaseID]
					if !ok {
						return ErrCorrupt
					}
					if (req.v2 != nil) != (lease.DelegationID != "") || (req.v2 != nil && !req.v2.sameOps(lease)) {
						return ErrConflict
					}
					if req.v2 != nil {
						req.v2.post(st, lease)
					}
					out = lease
					result = "duplicate"
					return nil
				}
				return ErrConflict
			}
		}
		var parent *Lease
		parentFencing := int64(0)
		effectiveTTL := ttl
		if req.v2 == nil && req.ParentLeaseID == "" {
			// A ULP-001 (unauthenticated holder string) lease may never be
			// issued over, under or beside an active ULP-002 lease scope.
			for _, l := range st.Leases {
				if l.DelegationID != "" && l.State == "active" && now.Before(l.ExpiresAt) && ScopesOverlap(l.Scope, req.Scope) {
					return fmt.Errorf("%w: ULP-002 lease %s fencing %d", ErrScopeBusy, l.ID, l.Fencing)
				}
			}
		}
		if req.ParentLeaseID != "" {
			var remaining time.Duration
			var perr error
			parent, remaining, perr = s.parentForLocked(st, req.ParentLeaseID, req.Holder, req.Scope, req.Revision, 0, now)
			if perr != nil {
				return perr
			}
			parentFencing = parent.Fencing
			if parent.DelegationID != "" && req.v2 == nil {
				return fmt.Errorf("%w: children of ULP-002 leases require authenticated acquisition", ErrInvalidRequest)
			}
			if remaining < effectiveTTL {
				effectiveTTL = remaining
			}
			if req.v2 == nil && effectiveTTL > DefaultWorkerAttemptLease {
				effectiveTTL = DefaultWorkerAttemptLease
			}
		}
		for _, l := range st.Leases {
			if l.Scope == req.Scope && l.State == "active" && now.Before(l.ExpiresAt) {
				return fmt.Errorf("%w: lease %s fencing %d", ErrScopeBusy, l.ID, l.Fencing)
			}
		}
		if req.v2 != nil {
			if err := req.v2.pre(st, now, parent); err != nil {
				return err
			}
		}
		fencing := st.ScopeFencing[req.Scope] + 1
		st.ScopeFencing[req.Scope] = fencing
		ts := s.now()
		lease := &Lease{
			ID:            newID(),
			Holder:        req.Holder,
			Scope:         req.Scope,
			Revision:      req.Revision,
			Fencing:       fencing,
			IssuedAt:      ts,
			ExpiresAt:     ts.Add(effectiveTTL),
			Renewals:      0,
			MaxRenewals:   maxRenewals,
			MaxLifetime:   maxLifetime,
			State:         "active",
			RequestID:     req.RequestID,
			CreatedAt:     ts,
			UpdatedAt:     ts,
			ParentLeaseID: req.ParentLeaseID,
			ParentFencing: parentFencing,
			RenewedAt:     ts,
		}
		if req.v2 != nil {
			req.v2.decorate(lease, parent)
		}
		st.Leases[lease.ID] = lease
		if req.RequestID != "" {
			st.Requests[req.RequestID] = &Request{Action: "acquire", LeaseID: lease.ID, Holder: req.Holder, Scope: req.Scope, Revision: req.Revision, At: ts}
		}
		detail := ""
		if parent != nil {
			detail = fmt.Sprintf("parent=%s fencing=%d", req.ParentLeaseID, parent.Fencing)
		}
		if req.v2 != nil {
			detail = strings.TrimSpace(detail + " " + req.v2.detail(lease))
		}
		s.auditLocked(st, ts, "acquire", lease, "granted", detail)
		if req.v2 != nil {
			req.v2.post(st, lease)
		}
		out = lease
		result = "acquired"
		return nil
	})
	if err != nil {
		return nil, "", err
	}
	return out, result, nil
}

// Renew extends a valid lease within its bounded renewal count and maximum
// lifetime. Expired, superseded, wrongly held or stale-fenced leases are
// rejected; a repeated request id returns the current lease (idempotent).
func (s *Store) Renew(req RenewRequest) (*Lease, error) {
	if req.LeaseID == "" || req.Holder == "" {
		return nil, ErrInvalidRequest
	}
	ttl := req.TTL
	if ttl == 0 {
		ttl = StandardLease
	}
	if ttl <= 0 || ttl > StandardLease {
		return nil, ErrInvalidRequest
	}
	var out *Lease
	err := s.mutate(func(st *State) error {
		now := s.now()
		s.expireLocked(st, now)
		if req.RequestID != "" {
			if r, ok := st.Requests[req.RequestID]; ok {
				if r.Action == "renew" && r.LeaseID == req.LeaseID && r.Holder == req.Holder {
					lease, ok := st.Leases[req.LeaseID]
					if !ok {
						return ErrCorrupt
					}
					// A replay returns the stored result only to the holder that
					// made the request, and a ULP-002 result only through the
					// authenticated interface (which then signs a receipt).
					if (lease.DelegationID != "") != (req.v2 != nil) {
						return ErrConflict
					}
					out = lease
					return nil
				}
				return ErrConflict
			}
		}
		l, ok := st.Leases[req.LeaseID]
		if !ok {
			return ErrLeaseNotFound
		}
		if l.State != "active" {
			if l.State == "expired" && !now.Before(l.ExpiresAt) {
				return fmt.Errorf("%w: %s", ErrExpired, l.ID)
			}
			return fmt.Errorf("%w: %s", ErrLeaseNotActive, l.State)
		}
		if !now.Before(l.ExpiresAt) {
			l.State = "expired"
			l.Reason = "expired"
			l.UpdatedAt = now
			s.auditLocked(st, now, "expire", l, "expired", "lease elapsed")
			return fmt.Errorf("%w: %s", ErrExpired, l.ID)
		}
		if l.Holder != req.Holder {
			return ErrHolderMismatch
		}
		if l.Fencing != req.Fencing {
			return fmt.Errorf("%w: lease %d", ErrStaleFencing, l.Fencing)
		}
		if st.ScopeFencing[l.Scope] != l.Fencing {
			return fmt.Errorf("%w: scope %s", ErrStaleFencing, l.Scope)
		}
		if l.DelegationID != "" && req.v2 == nil {
			return fmt.Errorf("%w: ULP-002 leases renew only through the authenticated interface", ErrInvalidRequest)
		}
		if req.v2 != nil {
			if err := req.v2(st, l, now); err != nil {
				return err
			}
		}
		if l.ParentLeaseID != "" {
			var remaining time.Duration
			var perr error
			_, remaining, perr = s.parentForLocked(st, l.ParentLeaseID, l.Holder, l.Scope, l.Revision, l.ParentFencing, now)
			if perr != nil {
				return perr
			}
			if remaining < ttl {
				ttl = remaining
			}
			if req.v2 == nil && ttl > DefaultWorkerAttemptLease {
				ttl = DefaultWorkerAttemptLease
			}
		}
		if l.Renewals >= l.MaxRenewals {
			return ErrRenewalsExceeded
		}
		if now.Add(ttl).After(l.IssuedAt.Add(l.MaxLifetime)) {
			return ErrLifetimeExceeded
		}
		l.Renewals++
		l.ExpiresAt = now.Add(ttl)
		l.UpdatedAt = now
		l.RenewedAt = now
		if req.RequestID != "" {
			st.Requests[req.RequestID] = &Request{Action: "renew", LeaseID: l.ID, Holder: l.Holder, Scope: l.Scope, Revision: l.Revision, At: now}
		}
		s.auditLocked(st, now, "renew", l, "extended", fmt.Sprintf("renewals=%d expires=%s", l.Renewals, l.ExpiresAt.Format(time.RFC3339)))
		out = l
		return nil
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// Release releases a valid lease early. Expired leases are not released (their
// scope is already free); a repeated request id returns the current lease.
func (s *Store) Release(req ReleaseRequest) (*Lease, error) {
	if req.LeaseID == "" || req.Holder == "" {
		return nil, ErrInvalidRequest
	}
	var out *Lease
	err := s.mutate(func(st *State) error {
		now := s.now()
		s.expireLocked(st, now)
		if req.RequestID != "" {
			if r, ok := st.Requests[req.RequestID]; ok {
				if r.Action == "release" && r.LeaseID == req.LeaseID && r.Holder == req.Holder {
					lease, ok := st.Leases[req.LeaseID]
					if !ok {
						return ErrCorrupt
					}
					// A replay returns the stored result only to the holder that
					// made the request, and a ULP-002 result only through the
					// authenticated interface (which then signs a receipt).
					if (lease.DelegationID != "") != (req.v2 != nil) {
						return ErrConflict
					}
					out = lease
					return nil
				}
				return ErrConflict
			}
		}
		l, ok := st.Leases[req.LeaseID]
		if !ok {
			return ErrLeaseNotFound
		}
		if l.State != "active" {
			if l.State == "expired" && !now.Before(l.ExpiresAt) {
				return fmt.Errorf("%w: %s", ErrExpired, l.ID)
			}
			return fmt.Errorf("%w: %s", ErrLeaseNotActive, l.State)
		}
		if !now.Before(l.ExpiresAt) {
			l.State = "expired"
			l.Reason = "expired"
			l.UpdatedAt = now
			s.auditLocked(st, now, "expire", l, "expired", "lease elapsed")
			return fmt.Errorf("%w: %s", ErrExpired, l.ID)
		}
		if l.Holder != req.Holder {
			return ErrHolderMismatch
		}
		if l.Fencing != req.Fencing {
			return fmt.Errorf("%w: lease %d", ErrStaleFencing, l.Fencing)
		}
		if l.DelegationID != "" && req.v2 == nil {
			return fmt.Errorf("%w: ULP-002 leases release only through the authenticated interface", ErrInvalidRequest)
		}
		if req.v2 != nil {
			if err := req.v2(st, l, now); err != nil {
				return err
			}
		}
		if l.ParentLeaseID != "" {
			if _, _, err := s.parentForLocked(st, l.ParentLeaseID, l.Holder, l.Scope, l.Revision, l.ParentFencing, now); err != nil {
				return err
			}
		}
		l.State = "released"
		l.Reason = "released"
		l.UpdatedAt = now
		if req.RequestID != "" {
			st.Requests[req.RequestID] = &Request{Action: "release", LeaseID: l.ID, Holder: l.Holder, Scope: l.Scope, Revision: l.Revision, At: now}
		}
		s.auditLocked(st, now, "release", l, "released", "")
		out = l
		return nil
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// CheckMutation is the mutation boundary. It re-evaluates expiry and requires
// an active, unexpired, correctly held, correctly scoped lease whose fencing
// token equals the current scope fencing and whose revision matches. Any
// denial fails closed; the gateway must not proceed on a non-allowed decision.
func (s *Store) CheckMutation(req MutationRequest) (MutationDecision, error) {
	if req.LeaseID == "" || req.Holder == "" || req.Scope == "" {
		return MutationDecision{}, ErrInvalidRequest
	}
	var out MutationDecision
	err := s.mutate(func(st *State) error {
		now := s.now()
		s.expireLocked(st, now)
		l, ok := st.Leases[req.LeaseID]
		if !ok {
			out = MutationDecision{Reason: "lease_not_found"}
			return nil
		}
		if l.State != "active" {
			reason := "lease_not_active:" + l.State
			if l.State == "expired" {
				reason = "expired"
			}
			out = MutationDecision{Lease: l, Reason: reason}
			return nil
		}
		if !now.Before(l.ExpiresAt) {
			l.State = "expired"
			l.Reason = "expired"
			l.UpdatedAt = now
			s.auditLocked(st, now, "expire", l, "expired", "lease elapsed at mutation boundary")
			out = MutationDecision{Lease: l, Reason: "expired"}
			return nil
		}
		if l.Holder != req.Holder {
			out = MutationDecision{Lease: l, Reason: "holder_mismatch"}
			return nil
		}
		if l.Fencing != req.Fencing {
			out = MutationDecision{Lease: l, Reason: "stale_fencing"}
			return nil
		}
		if l.Scope != req.Scope {
			out = MutationDecision{Lease: l, Reason: "scope_mismatch"}
			return nil
		}
		if l.Revision != req.Revision {
			out = MutationDecision{Lease: l, Reason: "revision_mismatch"}
			return nil
		}
		if st.ScopeFencing[l.Scope] != l.Fencing {
			out = MutationDecision{Lease: l, Reason: "stale_fencing"}
			return nil
		}
		if l.ParentLeaseID != "" {
			if _, _, err := s.parentForLocked(st, l.ParentLeaseID, l.Holder, l.Scope, l.Revision, l.ParentFencing, now); err != nil {
				out = MutationDecision{Lease: l, Reason: parentReason(err)}
				return nil
			}
		}
		if req.v2 != nil {
			if reason := req.v2(st, l, now); reason != "" {
				out = MutationDecision{Lease: l, Reason: reason}
				return nil
			}
		} else if l.DelegationID != "" {
			out = MutationDecision{Lease: l, Reason: "ulp002_authentication_required"}
			return nil
		}
		out = MutationDecision{Allowed: true, Lease: l}
		return nil
	})
	return out, err
}

// CheckWorkerMutation enforces the worker-attempt policy: a worker attempt must
// be a child lease of a valid ULP engineering lease. A plain lease is not a
// valid worker attempt.
func (s *Store) CheckWorkerMutation(req MutationRequest) (MutationDecision, error) {
	d, err := s.CheckMutation(req)
	if err != nil {
		return d, err
	}
	if !d.Allowed {
		return d, nil
	}
	if d.Lease == nil || d.Lease.ParentLeaseID == "" {
		return MutationDecision{Reason: "missing_parent"}, nil
	}
	return d, nil
}

// ExpireDue sweeps elapsed leases and is idempotent.
func (s *Store) ExpireDue() (int, error) {
	n := 0
	err := s.mutate(func(st *State) error {
		n = s.expireLocked(st, s.now())
		return nil
	})
	return n, err
}

// Recover expires elapsed leases, records a recovery audit entry and returns a
// report. Expired leases free their scopes; the fencing tokens are never
// reused, so stale holders remain rejected.
func (s *Store) Recover() (RecoveryReport, error) {
	var report RecoveryReport
	err := s.mutate(func(st *State) error {
		now := s.now()
		expired := s.expireLocked(st, now)
		active, released, other := 0, 0, 0
		for _, l := range st.Leases {
			switch l.State {
			case "active":
				active++
			case "released":
				released++
			default:
				other++
			}
		}
		report = RecoveryReport{At: now, Expired: expired, Active: active, Released: released, Other: other, Scopes: len(st.ScopeFencing), AuditHead: st.Chain}
		s.auditLocked(st, now, "recover", nil, "ok", fmt.Sprintf("expired=%d active=%d released=%d", expired, active, released))
		return nil
	})
	return report, err
}

// Inspect is read-only and never requires a lease.
func (s *Store) Inspect(id string) (*Lease, error) {
	st, err := s.readState()
	if err != nil {
		return nil, err
	}
	l, ok := st.Leases[id]
	if !ok {
		return nil, ErrLeaseNotFound
	}
	return l, nil
}

// Status is read-only and never requires a lease.
func (s *Store) Status() (Status, error) {
	st, err := s.readState()
	if err != nil {
		return Status{}, err
	}
	now := s.now()
	active, expired, released := 0, 0, 0
	for _, l := range st.Leases {
		switch {
		case l.State == "released":
			released++
		case l.State == "active" && now.Before(l.ExpiresAt):
			active++
		default:
			expired++
		}
	}
	hostname, _ := os.Hostname()
	return Status{
		Initialized:  true,
		Leases:       len(st.Leases),
		ActiveNow:    active,
		Expired:      expired,
		Released:     released,
		Scopes:       len(st.ScopeFencing),
		AuditEntries: len(st.Audit),
		AuditHead:    st.Chain,
		Node:         hostname,
		StorePath:    s.statePath,
	}, nil
}

// Audit returns the newest entries (limit <= 0 returns all).
func (s *Store) Audit(limit int) ([]AuditEntry, error) {
	st, err := s.readState()
	if err != nil {
		return nil, err
	}
	if limit > 0 && limit < len(st.Audit) {
		return append([]AuditEntry(nil), st.Audit[len(st.Audit)-limit:]...), nil
	}
	return append([]AuditEntry(nil), st.Audit...), nil
}

// VerifyAudit checks the append-only hash chain: it must start at the genesis
// value, every entry must link to the one before it with continuous sequence
// numbers and a matching hash, and the state's recorded chain tip and sequence
// counter must point at the newest entry. Without the last two checks a log
// with entries removed from either end could still verify.
func (s *Store) VerifyAudit() error {
	st, err := s.readState()
	if err != nil {
		return err
	}
	return verifyAuditState(st)
}

// verifyAuditState checks the audit chain of an already-loaded state.
func verifyAuditState(st *State) error {
	prev := auditGenesis()
	for i, e := range st.Audit {
		if e.Seq != int64(i)+1 {
			return fmt.Errorf("audit sequence gap at %d", i)
		}
		if e.PrevHash != prev {
			if i == 0 {
				return errors.New("audit chain does not start at genesis")
			}
			return errors.New("audit hash chain broken")
		}
		if auditHash(e) != e.Hash {
			return errors.New("audit hash mismatch")
		}
		prev = e.Hash
	}
	if st.Chain != prev {
		return errors.New("audit chain tip does not match the newest entry")
	}
	if st.Seq != int64(len(st.Audit)) {
		return fmt.Errorf("audit sequence counter %d does not match %d entries", st.Seq, len(st.Audit))
	}
	return nil
}
