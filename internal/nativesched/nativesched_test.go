package nativesched

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/AIFreedomTrustFederation/AIFT-OS/internal/monolithic0de"
	"github.com/AIFreedomTrustFederation/AIFT-OS/internal/nervous"
)

type fakeClock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *fakeClock) now() time.Time  { c.mu.Lock(); defer c.mu.Unlock(); return c.t }
func (c *fakeClock) set(t time.Time) { c.mu.Lock(); c.t = t; c.mu.Unlock() }
func (c *fakeClock) add(d time.Duration) {
	c.mu.Lock()
	c.t = c.t.Add(d)
	c.mu.Unlock()
}

type allow struct{ deny map[string]bool }

func (a allow) Authorize(principal, op, res string) error {
	if a.deny[principal] || a.deny[op] {
		return fmt.Errorf("%w: test delegation denies %s %s", ErrDenied, principal, op)
	}
	return nil
}

type rig struct {
	t     *testing.T
	clock *fakeClock
	m0    *monolithic0de.Store
	s     *Scheduler
	proof Proof
}

func newRig(t *testing.T, handlers map[string]Handler) *rig {
	t.Helper()
	clock := &fakeClock{t: time.Date(2027, 1, 4, 16, 0, 0, 0, time.UTC)}
	m0, err := monolithic0de.Open(t.TempDir(), clock.now)
	if err != nil {
		t.Fatal(err)
	}
	st, err := Open(t.TempDir(), clock.now)
	if err != nil {
		t.Fatal(err)
	}
	r := &rig{t: t, clock: clock, m0: m0, s: &Scheduler{Store: st, Leases: m0, Delegation: allow{}, Handlers: handlers}}
	r.refreshProof()
	return r
}

// refreshProof acquires a fresh registry lease (leases last at most 600s).
func (r *rig) refreshProof() {
	l, _, err := r.m0.Acquire(monolithic0de.AcquireRequest{Holder: "founder-operator", Scope: RegistryScope, Revision: RegistryRevision})
	if err != nil {
		r.t.Fatal(err)
	}
	r.proof = Proof{Principal: "founder-operator", LeaseID: l.ID, Fencing: l.Fencing}
}

func baseManifest(id string) Manifest {
	return Manifest{
		ID: id, Label: id, Schema: ManifestSchema, Revision: 1, OwnerModule: "test", Scope: "node", Risk: "read_only",
		Handler: "test.handler", Trigger: Trigger{Type: "interval", Seconds: 3600},
		Capabilities: []string{"source.read"}, DependsOn: []string{},
		Execution: Execution{Provider: "native", TimeoutSeconds: 60, LeaseSecondsMax: 600, MaxConcurrent: 1,
			Resources: Resources{CPUMillis: 100, MemoryMiB: 64, DiskMiB: 16, OutputKiB: 16, NetworkPolicy: "deny_by_default"}},
		Recovery:        Recovery{MissedRuns: "coalesce", MaxCatchUp: 1, MaxAttempts: 2},
		ReceiptRequired: true, AcceptanceIDs: []string{"A04"},
	}
}

func okHandler() Handler {
	return HandlerFunc(func(ctx context.Context, j Job, g *Guard) (Result, error) {
		return Result{OutputDigest: strings.Repeat("ab", 32), Tests: []TestResult{{Name: "noop", Status: "PASS"}}}, nil
	})
}

func (r *rig) registerEnable(m Manifest) {
	r.t.Helper()
	if _, err := r.s.Register(m, r.proof); err != nil {
		r.t.Fatal(err)
	}
	if err := r.s.Enable(m.ID, m.Revision, r.proof); err != nil {
		r.t.Fatal(err)
	}
}

func TestRegisteredIntelligenceRolesValidateAndStayDisabled(t *testing.T) {
	raw, err := os.ReadFile("../../registry/native-scheduler/intelligence-roles.json")
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		Roles []struct {
			Role, ScheduleID  string
			Enabled           bool
			HandlerRegistered bool
		} `json:"roles"`
		Schedules json.RawMessage `json:"schedules"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	ms, err := DecodeManifests(doc.Schedules)
	if err != nil {
		t.Fatal(err)
	}
	if err := ValidateSet(ms); err != nil {
		t.Fatal(err)
	}
	byID := map[string]Manifest{}
	for _, m := range ms {
		if m.Enabled {
			t.Fatalf("%s must stay disabled", m.ID)
		}
		byID[m.ID] = m
	}
	want := map[string]string{"ALIA": "alia.observatory", "Hermes": "monolithic0de.acceptance", "Mysterion": "living-genome.reconcile", "Booksmith": "booksmith.memory.reconcile", "Aetherion": "aetherion.research"}
	if len(doc.Roles) != len(want) {
		t.Fatalf("want 5 roles, got %d", len(doc.Roles))
	}
	for _, r := range doc.Roles {
		if want[r.Role] != r.ScheduleID || r.Enabled || r.HandlerRegistered {
			t.Fatalf("role %+v does not match the disabled binding", r)
		}
		if _, ok := byID[r.ScheduleID]; !ok {
			t.Fatalf("role %s schedule missing", r.Role)
		}
	}
	// No handler is registered for any role, so none can be enabled.
	rg := newRig(t, map[string]Handler{})
	for _, m := range ms {
		if _, err := rg.s.Register(m, rg.proof); err != nil {
			t.Fatal(err)
		}
		if err := rg.s.Enable(m.ID, m.Revision, rg.proof); !errors.Is(err, ErrDenied) {
			t.Fatalf("%s enabled without a registered handler: %v", m.ID, err)
		}
	}
}

func TestManifestFailsClosed(t *testing.T) {
	cases := map[string]func(*Manifest){
		"lease above ten minutes": func(m *Manifest) { m.Execution.LeaseSecondsMax = 601 },
		"skip with catch-up":      func(m *Manifest) { m.Recovery = Recovery{MissedRuns: "skip", MaxCatchUp: 1, MaxAttempts: 1} },
		"write with concurrency":  func(m *Manifest) { m.Risk = "controlled_write"; m.Execution.MaxConcurrent = 2 },
		"foreign trigger field":   func(m *Manifest) { m.Trigger.Timezone = "UTC" },
		"unknown timezone": func(m *Manifest) {
			m.Trigger = Trigger{Type: "calendar", Timezone: "Mars/Olympus", LocalTime: "08:00", DaysOfWeek: []int{1}, GapPolicy: "skip", FoldPolicy: "first"}
		},
		"receipt not required":    func(m *Manifest) { m.ReceiptRequired = false },
		"interval below a minute": func(m *Manifest) { m.Trigger.Seconds = 59 },
		"non-native provider":     func(m *Manifest) { m.Execution.Provider = "openai" },
		"self dependency":         func(m *Manifest) { m.DependsOn = []string{m.ID} },
		"duplicate capability":    func(m *Manifest) { m.Capabilities = []string{"a", "a"} },
	}
	for name, mutate := range cases {
		m := baseManifest("x")
		mutate(&m)
		if err := m.Validate(); !errors.Is(err, ErrInvalidManifest) {
			t.Errorf("%s: expected rejection, got %v", name, err)
		}
	}
	if _, err := DecodeManifests([]byte(`{"id":"x","shell":"rm -rf /"}`)); err == nil {
		t.Fatal("unknown field accepted")
	}
	a, b := baseManifest("a"), baseManifest("b")
	a.DependsOn, b.DependsOn = []string{"b"}, []string{"a"}
	if err := ValidateSet([]Manifest{a, b}); err == nil || !strings.Contains(err.Error(), "cycle") {
		t.Fatalf("cycle accepted: %v", err)
	}
	c := baseManifest("c")
	c.DependsOn = []string{"missing"}
	if err := ValidateSet([]Manifest{c}); err == nil {
		t.Fatal("undeclared dependency accepted")
	}
}

func TestOccurrenceIdentityIsUnambiguous(t *testing.T) {
	a := OccurrenceID("ab", 1, "c", "d")
	if a != OccurrenceID("ab", 1, "c", "d") {
		t.Fatal("not deterministic")
	}
	if a == OccurrenceID("a", 1, "bc", "d") || a == OccurrenceID("ab", 2, "c", "d") {
		t.Fatal("ambiguous identity")
	}
}

func TestRegistryMutationsNeedDelegationAndCurrentLease(t *testing.T) {
	r := newRig(t, map[string]Handler{"test.handler": okHandler()})
	m := baseManifest("guarded")
	r.s.Delegation = nil
	if _, err := r.s.Register(m, r.proof); !errors.Is(err, ErrDenied) {
		t.Fatalf("registered without delegation: %v", err)
	}
	r.s.Delegation = allow{}
	stale := r.proof
	stale.Fencing++
	if _, err := r.s.Register(m, stale); !errors.Is(err, ErrDenied) {
		t.Fatalf("registered with stale fence: %v", err)
	}
	r.clock.add(601 * time.Second)
	if _, err := r.s.Register(m, r.proof); !errors.Is(err, ErrDenied) {
		t.Fatalf("registered with expired lease: %v", err)
	}
	r.refreshProof()
	if res, err := r.s.Register(m, r.proof); err != nil || res != "registered" {
		t.Fatalf("register: %v %s", err, res)
	}
	if res, _ := r.s.Register(m, r.proof); res != "unchanged" {
		t.Fatalf("idempotent re-register: %s", res)
	}
	changed := m
	changed.Label = "changed"
	if _, err := r.s.Register(changed, r.proof); !errors.Is(err, ErrConflict) {
		t.Fatalf("revision content replaced: %v", err)
	}
	st, _ := r.s.Store.Read()
	if st.Schedules["guarded"].Enabled {
		t.Fatal("registration enabled the schedule")
	}
}

func TestIntervalMaterializationIsDurableIdempotentAndBounded(t *testing.T) {
	for _, tc := range []struct {
		policy  Recovery
		created int
		skipped int
	}{
		{Recovery{MissedRuns: "coalesce", MaxCatchUp: 1, MaxAttempts: 1}, 1, 4},
		{Recovery{MissedRuns: "bounded_catch_up", MaxCatchUp: 3, MaxAttempts: 1}, 3, 2},
		{Recovery{MissedRuns: "skip", MaxCatchUp: 0, MaxAttempts: 1}, 0, 5},
	} {
		r := newRig(t, map[string]Handler{"test.handler": okHandler()})
		m := baseManifest("tick")
		m.Recovery = tc.policy
		r.registerEnable(m)
		r.clock.add(time.Hour)
		rep, err := r.s.Materialize()
		if err != nil || len(rep.Created) != 1 {
			t.Fatalf("%s on-time tick: %v %+v", tc.policy.MissedRuns, err, rep)
		}
		if rep2, _ := r.s.Materialize(); len(rep2.Created) != 0 {
			t.Fatalf("re-evaluation duplicated work: %+v", rep2)
		}
		// Five instants missed during downtime.
		r.clock.add(5*time.Hour + 30*time.Minute)
		rep, err = r.s.Materialize()
		if err != nil || len(rep.Created) != tc.created || rep.Skipped != tc.skipped {
			t.Fatalf("%s downtime: created %d skipped %d (%v)", tc.policy.MissedRuns, len(rep.Created), rep.Skipped, err)
		}
		// Reopening the store sees the same durable state (restart).
		reopened, err := Open(r.s.Store.dir, r.clock.now)
		if err != nil {
			t.Fatal(err)
		}
		st, _ := reopened.Read()
		if len(st.Occurrences) != 1+tc.created || !st.Schedules["tick"].Cursor.Equal(r.clock.now()) {
			t.Fatalf("state not durable: %d occurrences", len(st.Occurrences))
		}
		if err := reopened.VerifyJournal(); err != nil {
			t.Fatal(err)
		}
	}
}

func TestClockRollbackNeverMovesCursorBackwards(t *testing.T) {
	r := newRig(t, map[string]Handler{"test.handler": okHandler()})
	r.registerEnable(baseManifest("tick"))
	r.clock.add(2 * time.Hour)
	if _, err := r.s.Materialize(); err != nil {
		t.Fatal(err)
	}
	st, _ := r.s.Store.Read()
	cursor := st.Schedules["tick"].Cursor
	r.clock.add(-90 * time.Minute)
	rep, err := r.s.Materialize()
	if err != nil || len(rep.Created) != 0 || len(rep.Notes) != 1 {
		t.Fatalf("rollback materialized work: %v %+v", err, rep)
	}
	st, _ = r.s.Store.Read()
	if !st.Schedules["tick"].Cursor.Equal(cursor) {
		t.Fatal("cursor moved backwards")
	}
}

func TestCalendarGapAndFoldPolicies(t *testing.T) {
	la := Trigger{Type: "calendar", Timezone: "America/Los_Angeles", LocalTime: "02:30", DaysOfWeek: []int{7}, GapPolicy: "skip", FoldPolicy: "first"}
	// 2027-03-14 is a Sunday; 02:30 does not exist in Los Angeles that day.
	from := time.Date(2027, 3, 13, 0, 0, 0, 0, time.UTC)
	to := time.Date(2027, 3, 15, 0, 0, 0, 0, time.UTC)
	due, total, err := calendarDue(la, from, to, 5)
	if err != nil || total != 0 || len(due) != 0 {
		t.Fatalf("gap skip produced %v (%d, %v)", due, total, err)
	}
	la.GapPolicy = "next_valid"
	due, _, _ = calendarDue(la, from, to, 5)
	if len(due) != 1 || !due[0].Equal(time.Date(2027, 3, 14, 10, 30, 0, 0, time.UTC)) {
		t.Fatalf("gap next_valid: %v", due)
	}
	// 2027-11-07 is a Sunday; 01:30 happens twice (PDT then PST).
	fold := Trigger{Type: "calendar", Timezone: "America/Los_Angeles", LocalTime: "01:30", DaysOfWeek: []int{7}, GapPolicy: "skip", FoldPolicy: "first"}
	from, to = time.Date(2027, 11, 6, 0, 0, 0, 0, time.UTC), time.Date(2027, 11, 8, 0, 0, 0, 0, time.UTC)
	due, _, _ = calendarDue(fold, from, to, 5)
	if len(due) != 1 || !due[0].Equal(time.Date(2027, 11, 7, 8, 30, 0, 0, time.UTC)) {
		t.Fatalf("fold first: %v", due)
	}
	fold.FoldPolicy = "second"
	due, _, _ = calendarDue(fold, from, to, 5)
	if len(due) != 1 || !due[0].Equal(time.Date(2027, 11, 7, 9, 30, 0, 0, time.UTC)) {
		t.Fatalf("fold second: %v", due)
	}
	// Bounded scan: a cursor years old still evaluates a bounded window.
	daily := Trigger{Type: "calendar", Timezone: "UTC", LocalTime: "08:00", DaysOfWeek: []int{1, 2, 3, 4, 5, 6, 7}, GapPolicy: "skip", FoldPolicy: "first"}
	_, total, _ = calendarDue(daily, time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC), time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC), 1)
	if total > maxCalendarScanDays+1 {
		t.Fatalf("unbounded scan: %d", total)
	}
}

func TestDispatchUsesTenMinuteFencedLeaseAndIndependentAcceptance(t *testing.T) {
	var seen Job
	r := newRig(t, map[string]Handler{"test.handler": HandlerFunc(func(ctx context.Context, j Job, g *Guard) (Result, error) {
		seen = j
		if err := g.Mutate("repo.write", "x", func(string) (string, error) { return "", nil }); !errors.Is(err, ErrDenied) {
			return Result{}, fmt.Errorf("read_only schedule mutated: %v", err)
		}
		return Result{OutputDigest: "d"}, nil
	})})
	m := baseManifest("hermes")
	r.registerEnable(m)
	r.clock.add(time.Hour)
	if _, err := r.s.Materialize(); err != nil {
		t.Fatal(err)
	}
	o, err := r.s.RunNext(context.Background(), "worker-a", "node-1")
	if err != nil {
		t.Fatal(err)
	}
	if o.State != StateEvidencePending || o.Receipt == nil || o.Receipt.Fencing < 1 || o.Receipt.ManifestDigest != m.Digest() {
		t.Fatalf("unexpected outcome %+v", o)
	}
	a := o.Attempts[0]
	if a.LeaseExpires.Sub(a.StartedAt) > 600*time.Second {
		t.Fatalf("lease longer than ten minutes: %v", a.LeaseExpires.Sub(a.StartedAt))
	}
	if seen.OccurrenceID != o.ID || seen.Holder != "worker-a" {
		t.Fatalf("job identity: %+v", seen)
	}
	lease, _ := r.m0.Inspect(a.LeaseID)
	if lease.State != "released" || lease.Revision != m.Digest() {
		t.Fatalf("lease not released or not bound to manifest digest: %+v", lease)
	}
	if err := r.s.Accept(o.ID, "worker-a", "PASS", o.ReceiptHash, "", ""); !errors.Is(err, ErrDenied) {
		t.Fatalf("self-acceptance allowed: %v", err)
	}
	if err := r.s.Accept(o.ID, "hermes-verifier", "PASS", "wrong", "", ""); !errors.Is(err, ErrConflict) {
		t.Fatalf("acceptance of a different receipt allowed: %v", err)
	}
	if err := r.s.Accept(o.ID, "hermes-verifier", "PASS", o.ReceiptHash, "e", "re-ran"); err != nil {
		t.Fatal(err)
	}
	st, _ := r.s.Store.Read()
	if st.Occurrences[o.ID].State != StateAccepted {
		t.Fatal("not accepted")
	}
	if _, err := r.s.RunNext(context.Background(), "worker-a", "node-1"); !errors.Is(err, ErrNoWork) {
		t.Fatalf("accepted work dispatched again: %v", err)
	}
}

func TestMutationBoundaryRechecksLeaseAndDelegation(t *testing.T) {
	var commits int
	var expiredErr, delegErr error
	r := newRig(t, nil)
	r.s.Handlers = map[string]Handler{"test.handler": HandlerFunc(func(ctx context.Context, j Job, g *Guard) (Result, error) {
		if err := g.Mutate("module.write", "alpha", func(key string) (string, error) { commits++; return "h1", nil }); err != nil {
			return Result{}, err
		}
		r.s.Delegation = allow{deny: map[string]bool{"module.delete": true}}
		delegErr = g.Mutate("module.delete", "alpha", func(string) (string, error) { commits++; return "", nil })
		r.s.Delegation = allow{}
		r.clock.add(601 * time.Second) // lease elapses mid-run
		expiredErr = g.Mutate("module.write", "beta", func(string) (string, error) { commits++; return "h2", nil })
		return Result{}, nil
	})}
	m := baseManifest("writer")
	m.Risk = "controlled_write"
	m.Trigger = Trigger{Type: "manual"}
	r.registerEnable(m)
	id, err := r.s.RequestRun("writer", "founder-operator", "run-1")
	if err != nil {
		t.Fatal(err)
	}
	o, err := r.s.RunNext(context.Background(), "worker-a", "node-1")
	if err != nil || o.ID != id {
		t.Fatalf("%v %v", err, o)
	}
	if commits != 1 || !errors.Is(delegErr, ErrDenied) || !errors.Is(expiredErr, ErrDenied) {
		t.Fatalf("commits=%d deleg=%v expired=%v", commits, delegErr, expiredErr)
	}
	muts := o.Attempts[0].Mutations
	if len(muts) != 3 || muts[0].Outcome != "committed" || muts[0].EffectHash != "h1" || muts[1].Allowed || muts[2].Allowed || !strings.Contains(muts[2].Reason, "expired") {
		t.Fatalf("mutation journal: %+v", muts)
	}
}

func TestRecoveryQuarantinesAmbiguousEffectsAndRetriesClean(t *testing.T) {
	r := newRig(t, map[string]Handler{"test.handler": okHandler()})
	m := baseManifest("job")
	m.Trigger = Trigger{Type: "manual"}
	m.Risk = "controlled_write"
	r.registerEnable(m)
	// crash simulates a hard kill after the attempt started and held a lease.
	crash := func(key string, withIntent bool) string {
		id, err := r.s.RequestRun("job", "founder-operator", key)
		if err != nil {
			t.Fatal(err)
		}
		o, _, n, err := r.s.claim("worker-a", "node-1")
		if err != nil || o.ID != id {
			t.Fatalf("claim %s: %v", key, err)
		}
		_ = r.s.Store.mutate(func(st *State) error {
			a := &st.Occurrences[id].Attempts[n-1]
			a.StartedAt, a.LeaseExpires = r.clock.now(), r.clock.now().Add(600*time.Second)
			st.Occurrences[id].State = StateExecuting
			return nil
		})
		if withIntent {
			if _, err := r.s.recordIntent(id, n, "module.write", "alpha"); err != nil {
				t.Fatal(err)
			}
		}
		if rep, _ := r.s.Recover(); len(rep.Requeued)+len(rep.Quarantined) != 0 {
			t.Fatal("recovered a live lease")
		}
		r.clock.add(601 * time.Second)
		if _, err := r.s.Recover(); err != nil {
			t.Fatal(err)
		}
		return id
	}
	ambiguous := crash("k1", true)
	clean := crash("k2", false)
	st, _ := r.s.Store.Read()
	if st.Occurrences[ambiguous].State != StateQuarantined {
		t.Fatalf("ambiguous effect not quarantined: %s", st.Occurrences[ambiguous].State)
	}
	if st.Occurrences[clean].State != StateRetryWait {
		t.Fatalf("clean orphan not requeued: %s", st.Occurrences[clean].State)
	}
	if err := r.s.Store.VerifyJournal(); err != nil {
		t.Fatal(err)
	}
}

func TestEventManualAndDependencyTriggers(t *testing.T) {
	r := newRig(t, map[string]Handler{"test.handler": okHandler()})
	ev := baseManifest("on-push")
	ev.Trigger = Trigger{Type: "event", Topic: "source.push", EventKind: "main.updated"}
	dep := baseManifest("after-push")
	dep.Trigger = Trigger{Type: "dependency", ScheduleID: "on-push"}
	r.registerEnable(ev)
	r.registerEnable(dep)
	e := Event{Publisher: "node-1", ID: "evt-1", Topic: "source.push", Kind: "main.updated"}
	ids, err := r.s.SubmitEvent(e)
	if err != nil || len(ids) != 1 {
		t.Fatalf("event: %v %v", ids, err)
	}
	if again, err := r.s.SubmitEvent(e); err != nil || len(again) != 0 {
		t.Fatalf("event replay admitted work: %v %v", again, err)
	}
	e.Kind = "other.kind"
	if _, err := r.s.SubmitEvent(e); !errors.Is(err, ErrConflict) {
		t.Fatalf("same event id with different content accepted: %v", err)
	}
	if _, err := r.s.RequestRun("on-push", "founder-operator", "k"); !errors.Is(err, ErrDenied) {
		t.Fatalf("manual run on an event schedule: %v", err)
	}
	o, err := r.s.RunNext(context.Background(), "worker-a", "node-1")
	if err != nil {
		t.Fatal(err)
	}
	if err := r.s.Accept(o.ID, "hermes-verifier", "PASS", o.ReceiptHash, "", ""); err != nil {
		t.Fatal(err)
	}
	st, _ := r.s.Store.Read()
	var depOcc *Occurrence
	for _, x := range st.Occurrences {
		if x.ScheduleID == "after-push" {
			depOcc = x
		}
	}
	if depOcc == nil || depOcc.TriggerKind != "dependency" || !strings.Contains(depOcc.TriggerIdentity, o.ReceiptHash) {
		t.Fatalf("dependency occurrence not admitted from accepted receipt: %+v", depOcc)
	}
}

func TestDependsOnWaitsForIndependentAcceptance(t *testing.T) {
	r := newRig(t, map[string]Handler{"test.handler": okHandler()})
	up := baseManifest("genome")
	up.Trigger = Trigger{Type: "manual"}
	down := baseManifest("observatory")
	down.Trigger = Trigger{Type: "manual"}
	down.DependsOn = []string{"genome"}
	r.registerEnable(up)
	r.registerEnable(down)
	downID, _ := r.s.RequestRun("observatory", "founder-operator", "d1")
	st, _ := r.s.Store.Read()
	if st.Occurrences[downID].State != StateWaiting {
		t.Fatalf("dependent admitted before dependency accepted: %s", st.Occurrences[downID].State)
	}
	upID, _ := r.s.RequestRun("genome", "founder-operator", "u1")
	o, err := r.s.RunNext(context.Background(), "worker-a", "node-1")
	if err != nil || o.ID != upID {
		t.Fatalf("expected dependency first: %v", err)
	}
	if err := r.s.Accept(upID, "hermes-verifier", "PASS", o.ReceiptHash, "", ""); err != nil {
		t.Fatal(err)
	}
	st, _ = r.s.Store.Read()
	if st.Occurrences[downID].State != StateQueued {
		t.Fatalf("dependent not promoted after acceptance: %s", st.Occurrences[downID].State)
	}
}

func TestFailuresRetryThenDeadLetterAndBacklogIsBounded(t *testing.T) {
	r := newRig(t, map[string]Handler{"test.handler": HandlerFunc(func(ctx context.Context, j Job, g *Guard) (Result, error) {
		return Result{}, errors.New("boom")
	})})
	m := baseManifest("flaky")
	m.Trigger = Trigger{Type: "manual"}
	m.Execution.MaxConcurrent = 16
	r.registerEnable(m)
	id, _ := r.s.RequestRun("flaky", "founder-operator", "f1")
	o, err := r.s.RunNext(context.Background(), "worker-a", "node-1")
	if err != nil || o.State != StateRetryWait {
		t.Fatalf("first failure: %v %s", err, o.State)
	}
	r.clock.add(time.Minute)
	o, err = r.s.RunNext(context.Background(), "worker-a", "node-1")
	if err != nil || o.ID != id || o.State != StateDeadLetter {
		t.Fatalf("second failure should dead-letter: %v %+v", err, o)
	}
	var full error
	for i := 0; i < MaxActiveOccurrences+1 && full == nil; i++ {
		_, full = r.s.RequestRun("flaky", "founder-operator", fmt.Sprintf("bulk-%d", i))
	}
	if !errors.Is(full, ErrBacklogFull) {
		t.Fatalf("backlog not bounded: %v", full)
	}
}

func TestEventsAreDurableInNervousOutbox(t *testing.T) {
	r := newRig(t, map[string]Handler{"test.handler": okHandler()})
	ob, err := nervous.OpenOutbox(t.TempDir(), 5)
	if err != nil {
		t.Fatal(err)
	}
	var published []nervous.Envelope
	r.s.Outbox = ob
	r.s.Publisher = func(e nervous.Envelope) error { published = append(published, e); return nil }
	m := baseManifest("evented")
	m.Trigger = Trigger{Type: "manual"}
	r.registerEnable(m)
	id, err := r.s.RequestRun("evented", "founder-operator", "e1")
	if err != nil {
		t.Fatal(err)
	}
	o, err := r.s.RunNext(context.Background(), "worker-a", "node-1")
	if err != nil || o.ID != id {
		t.Fatal(err)
	}
	stats, _ := ob.Stats()
	if stats.Pending != 2 {
		t.Fatalf("expected 2 durable pending events, got %+v", stats)
	}
	if err := r.s.DrainEvents(); err != nil || len(published) != 2 {
		t.Fatalf("drain: %v %d", err, len(published))
	}
}

// An attempt that commits a protected effect and then ends unsuccessfully must
// be quarantined, never retried: a retry would carry a new idempotency key and
// apply the effect a second time.
func TestCommittedEffectThenFailureIsQuarantined(t *testing.T) {
	endings := []struct {
		name   string
		status string
		setup  func(m *Manifest)
		finish func(r *rig, ctx context.Context) error
	}{
		{"error", "error", nil, func(r *rig, ctx context.Context) error { return errors.New("handler failed after commit") }},
		{"timeout", "timeout", func(m *Manifest) { m.Execution.TimeoutSeconds = 1 }, func(r *rig, ctx context.Context) error {
			<-ctx.Done()
			return ctx.Err()
		}},
		{"lease lost", "lease_lost", func(m *Manifest) { m.Execution.LeaseSecondsMax = 3 }, func(r *rig, ctx context.Context) error {
			r.clock.add(601 * time.Second) // the next renewal finds the lease expired
			<-ctx.Done()
			return ctx.Err()
		}},
	}
	for _, e := range endings {
		t.Run(e.name, func(t *testing.T) {
			commits := 0
			r := newRig(t, nil)
			r.s.Handlers = map[string]Handler{"test.handler": HandlerFunc(func(ctx context.Context, j Job, g *Guard) (Result, error) {
				if err := g.Mutate("module.write", "alpha", func(string) (string, error) { commits++; return "h1", nil }); err != nil {
					return Result{}, err
				}
				return Result{}, e.finish(r, ctx)
			})}
			m := baseManifest("writer")
			m.Risk = "controlled_write"
			m.Trigger = Trigger{Type: "manual"}
			m.Recovery.MaxAttempts = 3
			if e.setup != nil {
				e.setup(&m)
			}
			r.registerEnable(m)
			if _, err := r.s.RequestRun("writer", "founder-operator", "run-1"); err != nil {
				t.Fatal(err)
			}
			o, err := r.s.RunNext(context.Background(), "worker-a", "node-1")
			if err != nil {
				t.Fatal(err)
			}
			if o.Attempts[0].Status != e.status || o.State != StateQuarantined {
				t.Fatalf("attempt %s, occurrence %s (%s)", o.Attempts[0].Status, o.State, o.Reason)
			}
			r.clock.add(2 * time.Hour)
			if _, err := r.s.RunNext(context.Background(), "worker-a", "node-1"); !errors.Is(err, ErrNoWork) {
				t.Fatalf("quarantined occurrence dispatched again: %v", err)
			}
			if rep, err := r.s.Recover(); err != nil || len(rep.Requeued) != 0 {
				t.Fatalf("recover requeued %v (%v)", rep.Requeued, err)
			}
			if commits != 1 {
				t.Fatalf("effect applied %d times", commits)
			}
		})
	}
}

// A hard-killed attempt that had already committed an effect is quarantined by
// recovery, not requeued.
func TestRecoveryQuarantinesOrphanWithCommittedEffect(t *testing.T) {
	r := newRig(t, map[string]Handler{"test.handler": okHandler()})
	m := baseManifest("job")
	m.Trigger = Trigger{Type: "manual"}
	m.Risk = "controlled_write"
	r.registerEnable(m)
	id, err := r.s.RequestRun("job", "founder-operator", "k1")
	if err != nil {
		t.Fatal(err)
	}
	o, _, n, err := r.s.claim("worker-a", "node-1")
	if err != nil || o.ID != id {
		t.Fatalf("claim: %v", err)
	}
	idx, err := r.s.recordIntent(id, n, "module.write", "alpha")
	if err != nil {
		t.Fatal(err)
	}
	if err := r.s.recordOutcome(id, n, idx, "committed", "h1"); err != nil {
		t.Fatal(err)
	}
	r.clock.add(601 * time.Second)
	rep, err := r.s.Recover()
	if err != nil || len(rep.Quarantined) != 1 || rep.Quarantined[0] != id || len(rep.Requeued) != 0 {
		t.Fatalf("recover: %+v %v", rep, err)
	}
}
