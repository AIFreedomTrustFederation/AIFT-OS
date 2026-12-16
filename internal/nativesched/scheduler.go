package nativesched

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"sort"
	"time"

	"github.com/AIFreedomTrustFederation/AIFT-OS/internal/monolithic0de"
	"github.com/AIFreedomTrustFederation/AIFT-OS/internal/nervous"
)

const (
	// RegistryScope is the Monolithic0de lease scope that guards registry
	// mutations (register a revision, enable, pause). RegistryRevision is the
	// lease revision those mutations must present.
	RegistryScope    = "nativesched/registry"
	RegistryRevision = ManifestSchema
)

// LeaseAuthority is the Monolithic0de ULP-001 surface the scheduler needs.
// *monolithic0de.Store implements it directly; the scheduler never issues
// leases of its own.
type LeaseAuthority interface {
	Acquire(monolithic0de.AcquireRequest) (*monolithic0de.Lease, string, error)
	Renew(monolithic0de.RenewRequest) (*monolithic0de.Lease, error)
	Release(monolithic0de.ReleaseRequest) (*monolithic0de.Lease, error)
	CheckMutation(monolithic0de.MutationRequest) (monolithic0de.MutationDecision, error)
}

// Delegation answers whether a principal holds standing delegation for an
// operation on a resource. It is necessary but never sufficient: a valid
// current lease is also checked at every protected mutation boundary. The
// intended binding is ULP-002 standing delegation (AIFT-OS PR #243) once it is
// integrated; until then the default denies everything.
type Delegation interface {
	Authorize(principal, operation, resource string) error
}

// DenyAll is the fail-closed default delegation.
type DenyAll struct{}

func (DenyAll) Authorize(principal, operation, resource string) error {
	return fmt.Errorf("%w: no standing delegation authority configured (%s %s by %s)", ErrDenied, operation, resource, principal)
}

// Proof is what a caller presents for a protected registry mutation: its
// principal and the Monolithic0de lease it holds on RegistryScope.
type Proof struct {
	Principal string
	LeaseID   string
	Fencing   int64
}

// Scheduler materializes occurrences and admits them. Handlers is the set of
// registered handler names; a schedule whose handler is not registered cannot
// be enabled, and its occurrences are never admitted.
type Scheduler struct {
	Store      *Store
	Leases     LeaseAuthority
	Delegation Delegation
	Handlers   map[string]Handler
	// Optional Nervous System sink. When set, every materialization, attempt
	// outcome and acceptance is enqueued durably before state is written; if
	// the event cannot be made durable the transition fails closed.
	Outbox    *nervous.Outbox
	Publisher func(nervous.Envelope) error
}

func (s *Scheduler) delegation() Delegation {
	if s.Delegation == nil {
		return DenyAll{}
	}
	return s.Delegation
}

// authorizeRegistry enforces standing delegation plus a valid, current,
// correctly scoped and fenced registry lease.
func (s *Scheduler) authorizeRegistry(p Proof, operation, resource string) error {
	if err := s.delegation().Authorize(p.Principal, operation, resource); err != nil {
		return err
	}
	if s.Leases == nil {
		return fmt.Errorf("%w: no lease authority configured", ErrDenied)
	}
	d, err := s.Leases.CheckMutation(monolithic0de.MutationRequest{
		LeaseID: p.LeaseID, Holder: p.Principal, Fencing: p.Fencing, Scope: RegistryScope, Revision: RegistryRevision,
	})
	if err != nil {
		return err
	}
	if !d.Allowed {
		return fmt.Errorf("%w: registry lease rejected: %s", ErrDenied, d.Reason)
	}
	return nil
}

// Register records an immutable manifest revision. It never enables anything.
// Re-registering the same revision with identical content is idempotent;
// different content under an existing revision is a conflict.
func (s *Scheduler) Register(m Manifest, p Proof) (string, error) {
	if err := m.Validate(); err != nil {
		return "", err
	}
	if err := s.authorizeRegistry(p, "schedule.register", m.ID); err != nil {
		return "", err
	}
	digest := m.Digest()
	result := "registered"
	err := s.Store.mutate(func(st *State) error {
		sch := st.Schedules[m.ID]
		if sch == nil {
			sch = &Schedule{ID: m.ID, Revisions: map[string]*Revision{}}
			st.Schedules[m.ID] = sch
		}
		if r, ok := sch.Revisions[revKey(m.Revision)]; ok {
			if r.Digest != digest {
				return fmt.Errorf("%w: %s revision %d already registered with digest %s", ErrConflict, m.ID, m.Revision, r.Digest[:12])
			}
			result = "unchanged"
			return nil
		}
		// Every referenced dependency must already be registered, and the
		// resulting set must stay acyclic.
		set := []Manifest{m}
		for id, other := range st.Schedules {
			if id == m.ID {
				continue
			}
			if r := latestRevision(other); r != nil {
				set = append(set, r.Manifest)
			}
		}
		if err := ValidateSet(set); err != nil {
			return err
		}
		now := s.Store.now().UTC()
		sch.Revisions[revKey(m.Revision)] = &Revision{Manifest: m, Digest: digest, RegisteredAt: now, RegisteredBy: p.Principal}
		s.Store.journal(st, JournalEntry{Action: "register", ScheduleID: m.ID, Result: "ok", Detail: fmt.Sprintf("revision=%d digest=%s", m.Revision, digest)})
		return nil
	})
	return result, err
}

func latestRevision(sch *Schedule) *Revision {
	var best *Revision
	for _, r := range sch.Revisions {
		if best == nil || r.Manifest.Revision > best.Manifest.Revision {
			best = r
		}
	}
	if sch.ActiveRevision != 0 {
		if r := sch.Revisions[revKey(sch.ActiveRevision)]; r != nil {
			return r
		}
	}
	return best
}

// Enable activates one registered revision. The cutover boundary is the
// activation instant: occurrences of an earlier revision are never replayed
// under the new one. The interval anchor is retained across pause/resume of
// the same revision.
func (s *Scheduler) Enable(id string, revision int64, p Proof) error {
	if err := s.authorizeRegistry(p, "schedule.enable", id); err != nil {
		return err
	}
	return s.Store.mutate(func(st *State) error {
		sch := st.Schedules[id]
		if sch == nil {
			return fmt.Errorf("%w: schedule %s", ErrNotFound, id)
		}
		r := sch.Revisions[revKey(revision)]
		if r == nil {
			return fmt.Errorf("%w: schedule %s revision %d", ErrNotFound, id, revision)
		}
		if _, ok := s.Handlers[r.Manifest.Handler]; !ok {
			return fmt.Errorf("%w: handler %s is not registered on this node", ErrDenied, r.Manifest.Handler)
		}
		for _, d := range r.Manifest.DependsOn {
			if st.Schedules[d] == nil {
				return fmt.Errorf("%w: dependency %s is not registered", ErrDenied, d)
			}
		}
		now := s.Store.now().UTC()
		if sch.ActiveRevision != revision || sch.Anchor.IsZero() {
			sch.Anchor = now
		}
		if sch.Cursor.IsZero() || sch.ActiveRevision != revision || sch.Cursor.Before(now) {
			// Resuming never back-fills the paused window.
			sch.Cursor = now
		}
		sch.ActiveRevision = revision
		sch.Enabled = true
		sch.ActivatedBy = p.Principal
		sch.ActivatedAt = now
		s.Store.journal(st, JournalEntry{Action: "enable", ScheduleID: id, Result: "ok", Detail: fmt.Sprintf("revision=%d digest=%s", revision, r.Digest)})
		return nil
	})
}

// Pause disables materialization. Admitted work is left as is.
func (s *Scheduler) Pause(id string, p Proof) error {
	if err := s.authorizeRegistry(p, "schedule.pause", id); err != nil {
		return err
	}
	return s.Store.mutate(func(st *State) error {
		sch := st.Schedules[id]
		if sch == nil {
			return fmt.Errorf("%w: schedule %s", ErrNotFound, id)
		}
		sch.Enabled = false
		s.Store.journal(st, JournalEntry{Action: "pause", ScheduleID: id, Result: "ok"})
		return nil
	})
}

// MaterializeReport summarizes one evaluation pass.
type MaterializeReport struct {
	Created []string `json:"created"`
	Skipped int      `json:"skipped"`
	Promote int      `json:"promoted"`
	Notes   []string `json:"notes,omitempty"`
}

// Materialize evaluates every enabled timed schedule against the store clock.
// Each new occurrence and its cursor advance commit in one atomic write. A
// clock behind the durable cursor materializes nothing and never moves the
// cursor backwards.
func (s *Scheduler) Materialize() (MaterializeReport, error) {
	var rep MaterializeReport
	err := s.Store.mutate(func(st *State) error {
		now := s.Store.now().UTC()
		ids := make([]string, 0, len(st.Schedules))
		for id := range st.Schedules {
			ids = append(ids, id)
		}
		sort.Strings(ids)
		for _, id := range ids {
			sch := st.Schedules[id]
			if !sch.Enabled {
				continue
			}
			r := sch.Revisions[revKey(sch.ActiveRevision)]
			if r == nil {
				return fmt.Errorf("%w: %s active revision missing", ErrCorrupt, id)
			}
			m := r.Manifest
			if m.Trigger.Type != "interval" && m.Trigger.Type != "calendar" {
				continue
			}
			if now.Before(sch.Cursor) {
				rep.Notes = append(rep.Notes, id+": clock behind durable cursor; nothing materialized")
				s.Store.journal(st, JournalEntry{Action: "clock_behind_cursor", ScheduleID: id, Result: "skipped", Detail: sch.Cursor.Format(time.RFC3339Nano)})
				continue
			}
			keep := m.Recovery.MaxCatchUp
			if keep < 1 {
				keep = 1
			}
			var due []time.Time
			var total int
			switch m.Trigger.Type {
			case "interval":
				due, total = intervalDue(sch.Anchor, sch.Cursor, now, time.Duration(m.Trigger.Seconds)*time.Second, keep)
			case "calendar":
				var err error
				due, total, err = calendarDue(m.Trigger, sch.Cursor, now, keep)
				if err != nil {
					return err
				}
			}
			keepDue, skipped := applyMissedPolicy(due, total, m.Recovery)
			for _, t := range keepDue {
				ident := t.UTC().Format(time.RFC3339Nano)
				created, err := s.admitLocked(st, sch, r, m.Trigger.Type, ident, t.UTC(), now)
				if err != nil {
					return err
				}
				if created != "" {
					rep.Created = append(rep.Created, created)
				}
			}
			if skipped > 0 {
				sch.SkippedTotal += skipped
				rep.Skipped += skipped
				s.Store.journal(st, JournalEntry{Action: "missed_runs", ScheduleID: id, Result: m.Recovery.MissedRuns, Detail: fmt.Sprintf("skipped=%d kept=%d", skipped, len(keepDue))})
			}
			sch.Cursor = now
		}
		rep.Promote = s.promoteLocked(st, now)
		return nil
	})
	return rep, err
}

// admitLocked inserts one occurrence (idempotent on its derived ID) inside the
// caller's transaction. It enforces the active-work bound.
func (s *Scheduler) admitLocked(st *State, sch *Schedule, r *Revision, kind, ident string, due, now time.Time) (string, error) {
	m := r.Manifest
	id := OccurrenceID(m.ID, m.Revision, kind, ident)
	if _, exists := st.Occurrences[id]; exists {
		return "", nil
	}
	if activeCount(st) >= MaxActiveOccurrences {
		s.Store.journal(st, JournalEntry{Action: "admit", ScheduleID: m.ID, Occurrence: id, Result: "refused", Detail: "active occurrence limit"})
		return "", ErrBacklogFull
	}
	if _, ok := s.Handlers[m.Handler]; !ok {
		return "", fmt.Errorf("%w: handler %s not registered", ErrDenied, m.Handler)
	}
	o := &Occurrence{
		ID: id, ScheduleID: m.ID, Revision: m.Revision, Digest: r.Digest,
		TriggerKind: kind, TriggerIdentity: ident, DueAt: due, CreatedAt: now, UpdatedAt: now,
		State: StateWaiting,
	}
	if depsSatisfied(st, m) {
		o.State = StateQueued
	}
	if err := s.emitLocked("occurrence.materialized", o, nil); err != nil {
		return "", err
	}
	st.Occurrences[id] = o
	s.Store.journal(st, JournalEntry{Action: "materialize", ScheduleID: m.ID, Occurrence: id, Result: o.State, Detail: kind + " " + ident})
	return id, nil
}

// depsSatisfied: every dependsOn schedule has at least one independently
// accepted occurrence of its currently active revision.
func depsSatisfied(st *State, m Manifest) bool {
	for _, d := range m.DependsOn {
		dep := st.Schedules[d]
		if dep == nil {
			return false
		}
		ok := false
		for _, o := range st.Occurrences {
			if o.ScheduleID == d && o.Revision == dep.ActiveRevision && o.State == StateAccepted {
				ok = true
				break
			}
		}
		if !ok {
			return false
		}
	}
	return true
}

func (s *Scheduler) promoteLocked(st *State, now time.Time) int {
	n := 0
	for _, o := range st.Occurrences {
		if o.State != StateWaiting {
			continue
		}
		sch := st.Schedules[o.ScheduleID]
		r := sch.Revisions[revKey(o.Revision)]
		if r != nil && depsSatisfied(st, r.Manifest) {
			o.State = StateQueued
			o.UpdatedAt = now
			s.Store.journal(st, JournalEntry{Action: "promote", ScheduleID: o.ScheduleID, Occurrence: o.ID, Result: StateQueued})
			n++
		}
	}
	return n
}

// Event is an event already authenticated by the Nervous System (registered
// source node, sequence and signature checks happen there). Publisher is the
// envelope source namespace; ID its event id.
type Event struct {
	Publisher string
	ID        string
	Topic     string
	Kind      string
}

// SubmitEvent admits occurrences for every enabled event schedule matching
// topic and kind. The same publisher/event id is admitted once; the same id
// with different content is rejected as a conflict.
func (s *Scheduler) SubmitEvent(e Event) ([]string, error) {
	if e.Publisher == "" || e.ID == "" || !identRE.MatchString(e.Topic) || !identRE.MatchString(e.Kind) {
		return nil, fmt.Errorf("%w: incomplete event", ErrDenied)
	}
	key, _ := json.Marshal([]string{e.Publisher, e.ID})
	content, _ := json.Marshal([]string{e.Topic, e.Kind})
	sum := sha256.Sum256(content)
	digest := hex.EncodeToString(sum[:])
	var created []string
	err := s.Store.mutate(func(st *State) error {
		if prev, seen := st.Events[string(key)]; seen {
			if prev != digest {
				return fmt.Errorf("%w: event %s/%s", ErrConflict, e.Publisher, e.ID)
			}
			return nil
		}
		now := s.Store.now().UTC()
		for _, sch := range sortedSchedules(st) {
			if !sch.Enabled {
				continue
			}
			r := sch.Revisions[revKey(sch.ActiveRevision)]
			if r == nil || r.Manifest.Trigger.Type != "event" || r.Manifest.Trigger.Topic != e.Topic || r.Manifest.Trigger.EventKind != e.Kind {
				continue
			}
			id, err := s.admitLocked(st, sch, r, "event", string(key), now, now)
			if err != nil {
				return err
			}
			if id != "" {
				created = append(created, id)
			}
		}
		st.Events[string(key)] = digest
		return nil
	})
	return created, err
}

// RequestRun admits a manual occurrence. The idempotency key is scoped to the
// authenticated principal; manual requests never bypass admission.
func (s *Scheduler) RequestRun(scheduleID, principal, idempotencyKey string) (string, error) {
	if principal == "" || idempotencyKey == "" || len(idempotencyKey) > 128 {
		return "", fmt.Errorf("%w: principal and idempotency key required", ErrDenied)
	}
	if err := s.delegation().Authorize(principal, "schedule.run", scheduleID); err != nil {
		return "", err
	}
	key, _ := json.Marshal([]string{principal, idempotencyKey})
	var out string
	err := s.Store.mutate(func(st *State) error {
		if prev, ok := st.Manual[string(key)]; ok {
			if o := st.Occurrences[prev]; o == nil || o.ScheduleID != scheduleID {
				return fmt.Errorf("%w: idempotency key reused for another schedule", ErrConflict)
			}
			out = prev
			return nil
		}
		sch := st.Schedules[scheduleID]
		if sch == nil || !sch.Enabled {
			return fmt.Errorf("%w: schedule %s is not enabled", ErrDenied, scheduleID)
		}
		r := sch.Revisions[revKey(sch.ActiveRevision)]
		if r.Manifest.Trigger.Type != "manual" {
			return fmt.Errorf("%w: schedule %s does not accept manual runs", ErrDenied, scheduleID)
		}
		now := s.Store.now().UTC()
		id, err := s.admitLocked(st, sch, r, "manual", string(key), now, now)
		if err != nil {
			return err
		}
		st.Manual[string(key)] = id
		out = id
		return nil
	})
	return out, err
}

// fireDependenciesLocked admits dependency-triggered occurrences after an
// occurrence is independently accepted.
func (s *Scheduler) fireDependenciesLocked(st *State, accepted *Occurrence, now time.Time) error {
	for _, sch := range sortedSchedules(st) {
		if !sch.Enabled {
			continue
		}
		r := sch.Revisions[revKey(sch.ActiveRevision)]
		if r == nil || r.Manifest.Trigger.Type != "dependency" || r.Manifest.Trigger.ScheduleID != accepted.ScheduleID {
			continue
		}
		ident, _ := json.Marshal([]string{accepted.ID, accepted.ReceiptHash})
		if _, err := s.admitLocked(st, sch, r, "dependency", string(ident), now, now); err != nil {
			return err
		}
	}
	return nil
}

func sortedSchedules(st *State) []*Schedule {
	out := make([]*Schedule, 0, len(st.Schedules))
	for _, sch := range st.Schedules {
		out = append(out, sch)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}

func (s *Scheduler) emitLocked(kind string, o *Occurrence, extra map[string]any) error {
	if s.Outbox == nil {
		return nil
	}
	payload := map[string]any{
		"occurrence_id": o.ID, "schedule_id": o.ScheduleID, "revision": o.Revision,
		"manifest_digest": o.Digest, "state": o.State, "trigger_kind": o.TriggerKind,
	}
	for k, v := range extra {
		payload[k] = v
	}
	raw, _ := json.Marshal(payload)
	sum := sha256.Sum256(append([]byte(kind+"|"), raw...))
	e := nervous.Envelope{
		ID:              "evt-" + hex.EncodeToString(sum[:])[:32],
		Schema:          nervous.EventSchema,
		Topic:           "scheduler.occurrence",
		Kind:            "scheduler." + kind,
		Source:          "nativesched-producer",
		Subject:         o.ScheduleID,
		Contract:        "aift.native-scheduler.event.v1",
		ContractVersion: 1,
		Classification:  nervous.ClassificationDocumented,
		Visibility:      nervous.VisibilityPrivate,
		OccurredAt:      s.Store.now().UTC(),
		Payload:         raw,
		Headers:         map[string]string{"schedule": o.ScheduleID, "state": o.State},
	}
	if err := s.Outbox.Enqueue(e, s.Store.now().UTC()); err != nil {
		return fmt.Errorf("nativesched: durable event: %w", err)
	}
	return nil
}

// DrainEvents publishes pending scheduler events through the configured
// Nervous publisher. Publication failure leaves events pending for redrive.
func (s *Scheduler) DrainEvents() error {
	if s.Outbox == nil || s.Publisher == nil {
		return nil
	}
	res, err := s.Outbox.Drain(s.Publisher, s.Store.now().UTC())
	if err != nil {
		return err
	}
	if res.Error != "" {
		return fmt.Errorf("nativesched: event publish failed: %s", res.Error)
	}
	return nil
}
