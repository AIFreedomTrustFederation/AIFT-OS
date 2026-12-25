package nativesched

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"sync"
	"time"

	"github.com/AIFreedomTrustFederation/AIFT-OS/internal/monolithic0de"
)

// ReceiptSchema identifies scheduler execution receipts.
const ReceiptSchema = "aift.native-scheduler.receipt.v1"

// ErrNoWork means nothing is eligible to dispatch right now.
var ErrNoWork = errors.New("nativesched: no eligible occurrence")

// Job is what a handler receives. It carries identities, never secrets.
type Job struct {
	OccurrenceID    string
	ScheduleID      string
	Revision        int64
	Digest          string
	Manifest        Manifest
	TriggerKind     string
	TriggerIdentity string
	DueAt           time.Time
	Attempt         int
	Holder          string
	Node            string
}

type Artifact struct {
	Name   string `json:"name"`
	SHA256 string `json:"sha256"`
}

type TestResult struct {
	Name   string `json:"name"`
	Status string `json:"status"` // PASS|FAIL|NOT_TESTED|BLOCKED
}

// Result is a handler's own account of its work. It is evidence for an
// independent verifier, not acceptance.
type Result struct {
	OutputDigest string       `json:"outputDigest,omitempty"`
	Artifacts    []Artifact   `json:"artifacts,omitempty"`
	Tests        []TestResult `json:"tests,omitempty"`
	Limitations  []string     `json:"limitations,omitempty"`
}

// Handler is a registered, trusted unit of work. Model output may inform a
// handler but can never register one or widen what a Guard permits.
type Handler interface {
	Run(ctx context.Context, job Job, guard *Guard) (Result, error)
}

// HandlerFunc adapts a function to Handler.
type HandlerFunc func(ctx context.Context, job Job, guard *Guard) (Result, error)

func (f HandlerFunc) Run(ctx context.Context, job Job, guard *Guard) (Result, error) {
	return f(ctx, job, guard)
}

// Receipt binds one attempt to exact identities and digests. It is unsigned in
// this increment; signing waits for production identity binding (ULP-002 and
// FIAM/FUIP), so a receipt alone proves nothing beyond this node's journal.
type Receipt struct {
	Schema          string       `json:"schema"`
	Producer        string       `json:"producer"`
	Node            string       `json:"node"`
	OccurrenceID    string       `json:"occurrenceId"`
	Attempt         int          `json:"attempt"`
	TriggerKind     string       `json:"triggerKind"`
	TriggerIdentity string       `json:"triggerIdentity"`
	ScheduleID      string       `json:"scheduleId"`
	Revision        int64        `json:"revision"`
	ManifestDigest  string       `json:"manifestDigest"`
	Handler         string       `json:"handler"`
	LeaseID         string       `json:"leaseId"`
	LeaseScope      string       `json:"leaseScope"`
	Fencing         int64        `json:"fencing"`
	StartedAt       time.Time    `json:"startedAt"`
	EndedAt         time.Time    `json:"endedAt"`
	Status          string       `json:"status"` // completed|error|lease_lost|timeout
	Error           string       `json:"error,omitempty"`
	OutputDigest    string       `json:"outputDigest,omitempty"`
	Artifacts       []Artifact   `json:"artifacts,omitempty"`
	Tests           []TestResult `json:"tests,omitempty"`
	Mutations       int          `json:"mutations"`
	Limitations     []string     `json:"limitations"`
	JournalHead     string       `json:"journalHead"`
	Signature       string       `json:"signature"`
}

func receiptHash(r *Receipt) string {
	raw, _ := json.Marshal(r)
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

// Guard is the only way a handler reaches a protected effect. Every call
// re-checks standing delegation and the current Monolithic0de lease at the
// mutation boundary and journals intent before the effect and outcome after.
type Guard struct {
	sched    *Scheduler
	occ      string
	attempt  int
	holder   string
	scope    string
	revision string
	leaseID  string
	fencing  int64
	risk     string
}

// Fence exposes the lease identity for resource backends that can commit
// conditionally on an expected fencing token (preferred over caller checks).
func (g *Guard) Fence() (leaseID string, fencing int64, scope, revision string) {
	return g.leaseID, g.fencing, g.scope, g.revision
}

// Mutate performs one protected effect. effect must be idempotent under the
// supplied key and return a digest of what it changed.
func (g *Guard) Mutate(operation, target string, effect func(idempotencyKey string) (effectDigest string, err error)) error {
	deny := func(reason string) error {
		_ = g.sched.recordMutation(g.occ, g.attempt, MutationRecord{Operation: operation, Target: target, Allowed: false, Reason: reason})
		return fmt.Errorf("%w: %s", ErrDenied, reason)
	}
	if g.risk == "read_only" {
		return deny("read_only schedule cannot mutate")
	}
	if err := g.sched.delegation().Authorize(g.holder, operation, target); err != nil {
		return deny("standing delegation: " + err.Error())
	}
	d, err := g.sched.Leases.CheckMutation(monolithic0de.MutationRequest{
		LeaseID: g.leaseID, Holder: g.holder, Fencing: g.fencing, Scope: g.scope, Revision: g.revision,
	})
	if err != nil {
		return deny("lease authority unavailable: " + err.Error())
	}
	if !d.Allowed {
		return deny("lease: " + d.Reason)
	}
	idx, err := g.sched.recordIntent(g.occ, g.attempt, operation, target)
	if err != nil {
		return err // no durable intent, no effect
	}
	key := fmt.Sprintf("%s/%d/%d/%d", g.occ, g.attempt, g.fencing, idx)
	digest, effErr := effect(key)
	outcome := "committed"
	if effErr != nil {
		outcome = "failed"
	}
	if err := g.sched.recordOutcome(g.occ, g.attempt, idx, outcome, digest); err != nil {
		return err
	}
	return effErr
}

func (s *Scheduler) recordMutation(occ string, attempt int, rec MutationRecord) error {
	return s.Store.mutate(func(st *State) error {
		a, err := attemptLocked(st, occ, attempt)
		if err != nil {
			return err
		}
		rec.IntentAt = s.Store.now().UTC()
		a.Mutations = append(a.Mutations, rec)
		s.Store.journal(st, JournalEntry{Action: "mutation_denied", Occurrence: occ, Attempt: attempt, Fencing: a.Fencing, Result: "denied", Detail: rec.Operation + " " + rec.Target + ": " + rec.Reason})
		return nil
	})
}

func (s *Scheduler) recordIntent(occ string, attempt int, op, target string) (int, error) {
	idx := -1
	err := s.Store.mutate(func(st *State) error {
		a, err := attemptLocked(st, occ, attempt)
		if err != nil {
			return err
		}
		a.Mutations = append(a.Mutations, MutationRecord{Operation: op, Target: target, IntentAt: s.Store.now().UTC(), Allowed: true})
		idx = len(a.Mutations) - 1
		s.Store.journal(st, JournalEntry{Action: "mutation_intent", Occurrence: occ, Attempt: attempt, Fencing: a.Fencing, Result: "intent", Detail: op + " " + target})
		return nil
	})
	return idx, err
}

func (s *Scheduler) recordOutcome(occ string, attempt, idx int, outcome, digest string) error {
	return s.Store.mutate(func(st *State) error {
		a, err := attemptLocked(st, occ, attempt)
		if err != nil {
			return err
		}
		if idx < 0 || idx >= len(a.Mutations) {
			return ErrCorrupt
		}
		a.Mutations[idx].Outcome = outcome
		a.Mutations[idx].OutcomeAt = s.Store.now().UTC()
		a.Mutations[idx].EffectHash = digest
		s.Store.journal(st, JournalEntry{Action: "mutation_outcome", Occurrence: occ, Attempt: attempt, Fencing: a.Fencing, Result: outcome, Detail: digest})
		return nil
	})
}

func attemptLocked(st *State, occ string, attempt int) (*Attempt, error) {
	o := st.Occurrences[occ]
	if o == nil || attempt < 1 || attempt > len(o.Attempts) {
		return nil, fmt.Errorf("%w: attempt %s/%d", ErrNotFound, occ, attempt)
	}
	return &o.Attempts[attempt-1], nil
}

func unresolvedMutation(a *Attempt) bool {
	for _, m := range a.Mutations {
		if m.Allowed && m.Outcome == "" {
			return true
		}
	}
	return false
}

// committedMutation reports whether the attempt applied at least one
// protected effect. An attempt that committed an effect and then failed must
// not be retried: a retry gets a new idempotency key and would apply the
// effect again.
func committedMutation(a *Attempt) bool {
	for _, m := range a.Mutations {
		if m.Allowed && m.Outcome == "committed" {
			return true
		}
	}
	return false
}

func leaseScope(m Manifest, occ string) string {
	if m.Execution.MaxConcurrent == 1 {
		return "nativesched/" + m.ID
	}
	return "nativesched/" + m.ID + "/" + occ
}

func executedAttempts(o *Occurrence) int {
	n := 0
	for _, a := range o.Attempts {
		if !a.StartedAt.IsZero() {
			n++
		}
	}
	return n
}

// claim selects the earliest eligible occurrence and records a claimed attempt.
func (s *Scheduler) claim(holder, node string) (*Occurrence, Manifest, int, error) {
	var out Occurrence
	var man Manifest
	attempt := 0
	err := s.Store.mutate(func(st *State) error {
		now := s.Store.now().UTC()
		running := map[string]int{}
		var cands []*Occurrence
		for _, o := range st.Occurrences {
			switch o.State {
			case StateClaimed, StateExecuting:
				running[o.ScheduleID]++
			case StateQueued:
				cands = append(cands, o)
			case StateRetryWait:
				if !o.NotBefore.After(now) {
					cands = append(cands, o)
				}
			}
		}
		sort.Slice(cands, func(i, j int) bool {
			if !cands[i].DueAt.Equal(cands[j].DueAt) {
				return cands[i].DueAt.Before(cands[j].DueAt)
			}
			return cands[i].ID < cands[j].ID
		})
		for _, o := range cands {
			if o.DueAt.After(now) || o.NotBefore.After(now) {
				continue
			}
			sch := st.Schedules[o.ScheduleID]
			r := sch.Revisions[revKey(o.Revision)]
			if r == nil {
				return ErrCorrupt
			}
			if _, ok := s.Handlers[r.Manifest.Handler]; !ok {
				continue // never admitted to an unregistered handler
			}
			if running[o.ScheduleID] >= r.Manifest.Execution.MaxConcurrent {
				continue
			}
			o.Attempts = append(o.Attempts, Attempt{
				N: len(o.Attempts) + 1, Holder: holder, Node: node,
				LeaseScope: leaseScope(r.Manifest, o.ID), ClaimedAt: now, Status: "claimed",
			})
			o.State = StateClaimed
			o.UpdatedAt = now
			attempt = len(o.Attempts)
			s.Store.journal(st, JournalEntry{Action: "claim", ScheduleID: o.ScheduleID, Occurrence: o.ID, Attempt: attempt, Result: "claimed", Detail: holder + "@" + node})
			out = *o
			man = r.Manifest
			return nil
		}
		return ErrNoWork
	})
	if err != nil {
		return nil, Manifest{}, 0, err
	}
	return &out, man, attempt, nil
}

// RunNext claims one eligible occurrence, obtains a Monolithic0de lease for it
// (at most leaseSecondsMax, never above 600s), runs its registered handler
// under a deadline with lease renewal, and records a receipt. Losing the lease
// cancels the handler. The occurrence ends evidence_pending (awaiting an
// independent verifier), retry_wait, dead_letter or quarantined.
func (s *Scheduler) RunNext(ctx context.Context, holder, node string) (*Occurrence, error) {
	if holder == "" || node == "" {
		return nil, fmt.Errorf("%w: holder and node identities required", ErrDenied)
	}
	if s.Leases == nil {
		return nil, fmt.Errorf("%w: no lease authority configured", ErrDenied)
	}
	occ, m, attempt, err := s.claim(holder, node)
	if err != nil {
		return nil, err
	}
	ttl := time.Duration(m.Execution.LeaseSecondsMax) * time.Second
	if ttl > monolithic0de.StandardLease {
		ttl = monolithic0de.StandardLease
	}
	timeout := time.Duration(m.Execution.TimeoutSeconds) * time.Second
	renewals := int(timeout/ttl) + 1
	scope := leaseScope(m, occ.ID)
	lease, _, lerr := s.Leases.Acquire(monolithic0de.AcquireRequest{
		RequestID:   fmt.Sprintf("%s/attempt/%d/acquire", occ.ID, attempt),
		Holder:      holder,
		Scope:       scope,
		Revision:    occ.Digest,
		TTL:         ttl,
		MaxRenewals: renewals,
		MaxLifetime: timeout + ttl,
	})
	if lerr != nil {
		// No lease, no execution. Return the occurrence to the queue; this
		// attempt never started and does not count toward maxAttempts.
		_ = s.Store.mutate(func(st *State) error {
			o := st.Occurrences[occ.ID]
			a := &o.Attempts[attempt-1]
			a.Status = "lease_denied"
			a.Error = lerr.Error()
			o.State = StateRetryWait
			o.NotBefore = s.Store.now().UTC().Add(30 * time.Second)
			s.Store.journal(st, JournalEntry{Action: "lease", Occurrence: occ.ID, Attempt: attempt, Result: "denied", Detail: lerr.Error()})
			return nil
		})
		return nil, fmt.Errorf("%w: lease: %v", ErrDenied, lerr)
	}
	started := s.Store.now().UTC()
	if err := s.Store.mutate(func(st *State) error {
		o := st.Occurrences[occ.ID]
		a := &o.Attempts[attempt-1]
		a.LeaseID, a.Fencing, a.LeaseExpires, a.StartedAt, a.Status = lease.ID, lease.Fencing, lease.ExpiresAt, started, "executing"
		o.State = StateExecuting
		o.UpdatedAt = started
		s.Store.journal(st, JournalEntry{Action: "execute", ScheduleID: o.ScheduleID, Occurrence: o.ID, Attempt: attempt, Fencing: lease.Fencing, Result: "started", Detail: scope})
		return nil
	}); err != nil {
		return nil, err
	}

	runCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	var lostMu sync.Mutex
	leaseLost := ""
	stopRenew := make(chan struct{})
	renewDone := make(chan struct{})
	go func() {
		defer close(renewDone)
		interval := ttl / 3
		if interval < time.Second {
			interval = time.Second
		}
		tick := time.NewTicker(interval)
		defer tick.Stop()
		k := 0
		for {
			select {
			case <-stopRenew:
				return
			case <-runCtx.Done():
				return
			case <-tick.C:
				k++
				l, err := s.Leases.Renew(monolithic0de.RenewRequest{
					RequestID: fmt.Sprintf("%s/attempt/%d/renew/%d", occ.ID, attempt, k),
					LeaseID:   lease.ID, Holder: holder, Fencing: lease.Fencing, TTL: ttl,
				})
				if err != nil {
					lostMu.Lock()
					leaseLost = err.Error()
					lostMu.Unlock()
					cancel()
					return
				}
				_ = s.Store.mutate(func(st *State) error {
					st.Occurrences[occ.ID].Attempts[attempt-1].LeaseExpires = l.ExpiresAt
					return nil
				})
			}
		}
	}()

	guard := &Guard{sched: s, occ: occ.ID, attempt: attempt, holder: holder, scope: scope, revision: occ.Digest, leaseID: lease.ID, fencing: lease.Fencing, risk: m.Risk}
	job := Job{OccurrenceID: occ.ID, ScheduleID: occ.ScheduleID, Revision: occ.Revision, Digest: occ.Digest, Manifest: m,
		TriggerKind: occ.TriggerKind, TriggerIdentity: occ.TriggerIdentity, DueAt: occ.DueAt, Attempt: attempt, Holder: holder, Node: node}
	res, herr := runHandler(runCtx, s.Handlers[m.Handler], job, guard)
	close(stopRenew)
	<-renewDone
	lostMu.Lock()
	lost := leaseLost
	lostMu.Unlock()
	timedOut := errors.Is(runCtx.Err(), context.DeadlineExceeded)

	_, _ = s.Leases.Release(monolithic0de.ReleaseRequest{
		RequestID: fmt.Sprintf("%s/attempt/%d/release", occ.ID, attempt),
		LeaseID:   lease.ID, Holder: holder, Fencing: lease.Fencing,
	})

	var final Occurrence
	err = s.Store.mutate(func(st *State) error {
		now := s.Store.now().UTC()
		o := st.Occurrences[occ.ID]
		a := &o.Attempts[attempt-1]
		a.EndedAt = now
		status := "completed"
		switch {
		case lost != "":
			status, a.Error = "lease_lost", lost
		case timedOut:
			status, a.Error = "timeout", "deadline exceeded"
		case herr != nil:
			status, a.Error = "error", herr.Error()
		}
		a.Status = status
		limitations := append([]string{
			"unsigned receipt: production identity binding pending",
			"handler result is evidence only; acceptance requires an independent verifier",
		}, res.Limitations...)
		rc := &Receipt{
			Schema: ReceiptSchema, Producer: holder, Node: node, OccurrenceID: o.ID, Attempt: attempt,
			TriggerKind: o.TriggerKind, TriggerIdentity: o.TriggerIdentity, ScheduleID: o.ScheduleID,
			Revision: o.Revision, ManifestDigest: o.Digest, Handler: m.Handler,
			LeaseID: lease.ID, LeaseScope: scope, Fencing: lease.Fencing,
			StartedAt: started, EndedAt: now, Status: status, Error: a.Error,
			OutputDigest: res.OutputDigest, Artifacts: res.Artifacts, Tests: res.Tests,
			Mutations: len(a.Mutations), Limitations: limitations, JournalHead: st.Chain, Signature: "",
		}
		switch {
		case unresolvedMutation(a):
			// An effect may or may not have happened. Never blind-retry it.
			o.State = StateQuarantined
			o.Reason = "ambiguous external effect after " + status
		case status == "completed":
			o.State = StateEvidencePending
		case committedMutation(a):
			// A protected effect was applied before the attempt failed. A retry
			// would get a new idempotency key and apply it again.
			o.State = StateQuarantined
			o.Reason = "protected effect committed before " + status
		case executedAttempts(o) >= m.Recovery.MaxAttempts:
			o.State = StateDeadLetter
			o.Reason = status + ": attempts exhausted"
		default:
			o.State = StateRetryWait
			o.NotBefore = now.Add(backoff(executedAttempts(o)))
		}
		// The receipt always describes the latest attempt; earlier attempts stay
		// in the attempt list and the hash-chained journal.
		o.Receipt = rc
		o.ReceiptHash = receiptHash(rc)
		o.UpdatedAt = now
		if err := s.emitLocked("attempt."+status, o, map[string]any{"attempt": attempt, "fencing": lease.Fencing, "receipt_hash": o.ReceiptHash}); err != nil {
			return err
		}
		s.Store.journal(st, JournalEntry{Action: "attempt_end", ScheduleID: o.ScheduleID, Occurrence: o.ID, Attempt: attempt, Fencing: lease.Fencing, Result: o.State, Detail: status + " receipt=" + o.ReceiptHash})
		final = *o
		return nil
	})
	if err != nil {
		return nil, err
	}
	return &final, nil
}

func runHandler(ctx context.Context, h Handler, job Job, g *Guard) (res Result, err error) {
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("handler panic: %v", r)
		}
	}()
	type out struct {
		res Result
		err error
	}
	ch := make(chan out, 1)
	go func() {
		defer func() {
			if r := recover(); r != nil {
				ch <- out{err: fmt.Errorf("handler panic: %v", r)}
			}
		}()
		r, e := h.Run(ctx, job, g)
		ch <- out{r, e}
	}()
	select {
	case o := <-ch:
		return o.res, o.err
	case <-ctx.Done():
		// The handler ignored cancellation; its Guard can no longer pass the
		// lease check once the lease is released, so it cannot commit effects.
		return Result{}, ctx.Err()
	}
}

func backoff(n int) time.Duration {
	d := 30 * time.Second
	for i := 1; i < n && d < 30*time.Minute; i++ {
		d *= 2
	}
	if d > 30*time.Minute {
		d = 30 * time.Minute
	}
	return d
}

// RecoveryReport lists what Recover changed.
type RecoveryReport struct {
	Requeued    []string `json:"requeued"`
	Quarantined []string `json:"quarantined"`
	DeadLetter  []string `json:"deadLetter"`
}

// Recover reconciles attempts orphaned by a crash or hard kill: any claimed or
// executing attempt whose lease has expired (or that never obtained one and is
// older than the standard lease). Attempts with an intent but no recorded
// outcome are quarantined, never retried.
func (s *Scheduler) Recover() (RecoveryReport, error) {
	var rep RecoveryReport
	err := s.Store.mutate(func(st *State) error {
		now := s.Store.now().UTC()
		for _, o := range st.Occurrences {
			if o.State != StateClaimed && o.State != StateExecuting {
				continue
			}
			a := &o.Attempts[len(o.Attempts)-1]
			expired := (!a.LeaseExpires.IsZero() && !now.Before(a.LeaseExpires)) ||
				(a.LeaseExpires.IsZero() && now.Sub(a.ClaimedAt) >= monolithic0de.StandardLease)
			if !expired {
				continue
			}
			a.Status, a.EndedAt = "orphaned", now
			sch := st.Schedules[o.ScheduleID]
			m := sch.Revisions[revKey(o.Revision)].Manifest
			switch {
			case unresolvedMutation(a):
				o.State, o.Reason = StateQuarantined, "ambiguous external effect after orphaned attempt"
				rep.Quarantined = append(rep.Quarantined, o.ID)
			case committedMutation(a):
				o.State, o.Reason = StateQuarantined, "protected effect committed before attempt was orphaned"
				rep.Quarantined = append(rep.Quarantined, o.ID)
			case executedAttempts(o) >= m.Recovery.MaxAttempts:
				o.State, o.Reason = StateDeadLetter, "orphaned: attempts exhausted"
				rep.DeadLetter = append(rep.DeadLetter, o.ID)
			default:
				o.State, o.NotBefore = StateRetryWait, now.Add(backoff(executedAttempts(o)))
				rep.Requeued = append(rep.Requeued, o.ID)
			}
			o.UpdatedAt = now
			s.Store.journal(st, JournalEntry{Action: "recover", ScheduleID: o.ScheduleID, Occurrence: o.ID, Attempt: a.N, Fencing: a.Fencing, Result: o.State})
		}
		sort.Strings(rep.Requeued)
		sort.Strings(rep.Quarantined)
		sort.Strings(rep.DeadLetter)
		return nil
	})
	return rep, err
}

// Accept records an independent verifier's decision on an evidence_pending
// occurrence. The verifier must hold standing delegation for acceptance and
// must not be any principal that executed the occurrence. The decision must
// name the exact receipt hash it re-checked.
func (s *Scheduler) Accept(occurrenceID, verifier, decision, receiptHash, evidenceHash, note string) error {
	if decision != "PASS" && decision != "FAIL" && decision != "BLOCKED" {
		return fmt.Errorf("%w: decision must be PASS, FAIL or BLOCKED", ErrDenied)
	}
	if err := s.delegation().Authorize(verifier, "acceptance.record", occurrenceID); err != nil {
		return err
	}
	return s.Store.mutate(func(st *State) error {
		o := st.Occurrences[occurrenceID]
		if o == nil {
			return fmt.Errorf("%w: occurrence %s", ErrNotFound, occurrenceID)
		}
		if o.State != StateEvidencePending {
			return fmt.Errorf("%w: occurrence is %s, not evidence_pending", ErrDenied, o.State)
		}
		for _, a := range o.Attempts {
			if a.Holder == verifier {
				return fmt.Errorf("%w: self-acceptance by executing principal %s", ErrDenied, verifier)
			}
		}
		if receiptHash != o.ReceiptHash {
			return fmt.Errorf("%w: verifier checked receipt %s, current is %s", ErrConflict, receiptHash, o.ReceiptHash)
		}
		now := s.Store.now().UTC()
		o.Acceptance = &Acceptance{Verifier: verifier, Decision: decision, ReceiptHash: receiptHash, EvidenceHash: evidenceHash, At: now, Note: note}
		switch decision {
		case "PASS":
			o.State = StateAccepted
		case "FAIL":
			o.State = StateFailed
		default:
			o.State = StateBlocked
		}
		o.UpdatedAt = now
		if err := s.emitLocked("acceptance."+decision, o, map[string]any{"verifier": verifier, "receipt_hash": receiptHash}); err != nil {
			return err
		}
		s.Store.journal(st, JournalEntry{Action: "accept", ScheduleID: o.ScheduleID, Occurrence: o.ID, Result: decision, Detail: "verifier=" + verifier + " receipt=" + receiptHash})
		if o.State == StateAccepted {
			if err := s.fireDependenciesLocked(st, o, now); err != nil {
				return err
			}
			s.promoteLocked(st, now)
		}
		return nil
	})
}
