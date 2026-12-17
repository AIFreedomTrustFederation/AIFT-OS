package nervous

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

var testBase = time.Date(2026, 12, 14, 12, 0, 0, 0, time.UTC)

func testKeyID(n int) string {
	return strings.Repeat(fmt.Sprintf("%02x", n), 32)
}

func newTestStore(t *testing.T) *Store {
	t.Helper()
	s, err := Open(t.TempDir())
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	if err := s.RegisterNode(Node{
		ID:           "node-alpha",
		KeyID:        testKeyID(1),
		Capabilities: []Capability{{Name: "compute", Version: "1.0.0", Contract: "aift.capability.compute.v1"}},
	}, testBase); err != nil {
		t.Fatalf("RegisterNode: %v", err)
	}
	if err := s.RegisterNode(Node{
		ID:           "node-beta",
		KeyID:        testKeyID(2),
		Capabilities: []Capability{{Name: "verify", Version: "1.0.0"}},
	}, testBase.Add(time.Minute)); err != nil {
		t.Fatalf("RegisterNode beta: %v", err)
	}
	if _, err := s.Subscribe(Subscription{ID: "worker-a", MaxPending: 64, MaxAttempts: 3}, testBase.Add(2*time.Minute)); err != nil {
		t.Fatalf("Subscribe: %v", err)
	}
	return s
}

func testEnvelope(id, source string, seq uint64, payload string) Envelope {
	return Envelope{
		ID:              id,
		Schema:          EventSchema,
		Topic:           "cortex.objective.submitted",
		Kind:            "objective.submitted",
		Source:          source,
		SourceSeq:       seq,
		Subject:         "job-" + id,
		Contract:        "aift.event.objective.v1",
		ContractVersion: 1,
		Classification:  ClassificationVerified,
		Visibility:      VisibilityPrivate,
		OccurredAt:      testBase,
		Payload:         json.RawMessage(payload),
	}
}

func mustPublish(t *testing.T, s *Store, e Envelope, now time.Time) *Envelope {
	t.Helper()
	got, err := s.Publish(e, now)
	if err != nil {
		t.Fatalf("Publish %s: %v", e.ID, err)
	}
	return got
}

func TestPublishDeliverAckCheckpointPersists(t *testing.T) {
	s := newTestStore(t)
	e := mustPublish(t, s, testEnvelope("evt-1", "node-alpha", 1, `{"objective":"smoke"}`), testBase.Add(time.Hour))

	deliveries, err := s.Deliver("worker-a", 10, testBase.Add(time.Hour+time.Minute))
	if err != nil {
		t.Fatalf("Deliver: %v", err)
	}
	if len(deliveries) != 1 || deliveries[0].EventID != e.ID || deliveries[0].State != statePending {
		t.Fatalf("deliveries = %+v", deliveries)
	}

	if err := s.Ack("worker-a", e.ID, testBase.Add(time.Hour+2*time.Minute)); err != nil {
		t.Fatalf("Ack: %v", err)
	}
	left, err := s.Deliver("worker-a", 10, testBase.Add(time.Hour+3*time.Minute))
	if err != nil {
		t.Fatalf("Deliver after ack: %v", err)
	}
	if len(left) != 0 {
		t.Fatalf("acked delivery still pending: %+v", left)
	}

	ck, err := s.Checkpoint("worker-a", testBase.Add(time.Hour+4*time.Minute))
	if err != nil {
		t.Fatalf("Checkpoint: %v", err)
	}
	if ck.AckedCount != 1 || ck.LastAckedEventID != e.ID {
		t.Fatalf("checkpoint = %+v", ck)
	}

	if err := sClose(s); err != nil {
		t.Fatalf("close: %v", err)
	}
	reopened, err := Open(s.dir)
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	left, err = reopened.Deliver("worker-a", 10, testBase.Add(time.Hour+5*time.Minute))
	if err != nil {
		t.Fatalf("Deliver after reopen: %v", err)
	}
	if len(left) != 0 {
		t.Fatalf("acked delivery redelivered after reopen: %+v", left)
	}
	ck, err = reopened.Checkpoint("worker-a", testBase.Add(time.Hour+6*time.Minute))
	if err != nil {
		t.Fatalf("Checkpoint after reopen: %v", err)
	}
	if ck.AckedCount != 1 {
		t.Fatalf("checkpoint after reopen = %+v", ck)
	}
}

func TestDuplicateIDIsIdempotent(t *testing.T) {
	s := newTestStore(t)
	e := testEnvelope("evt-dup", "node-alpha", 1, `{"v":1}`)
	first := mustPublish(t, s, e, testBase)
	second, err := s.Publish(e, testBase.Add(time.Second))
	if err != nil {
		t.Fatalf("duplicate publish: %v", err)
	}
	if second.ID != first.ID {
		t.Fatalf("duplicate id changed: %s != %s", second.ID, first.ID)
	}
	summary, err := s.Summary(testBase.Add(time.Minute))
	if err != nil {
		t.Fatalf("observe: %v", err)
	}
	if summary.Events != 1 {
		t.Fatalf("events = %d, want 1", summary.Events)
	}
	deliveries, err := s.Deliver("worker-a", 10, testBase.Add(time.Minute))
	if err != nil {
		t.Fatalf("Deliver: %v", err)
	}
	if len(deliveries) != 1 {
		t.Fatalf("deliveries = %d, want 1", len(deliveries))
	}
}

func TestDuplicateIDWithNewClockIsIdempotent(t *testing.T) {
	s := newTestStore(t)
	e := testEnvelope("evt-clock", "node-alpha", 1, `{"v":1}`)
	mustPublish(t, s, e, testBase)
	retry := e
	retry.OccurredAt = testBase.Add(time.Hour)
	if _, err := s.Publish(retry, testBase.Add(time.Second)); err != nil {
		t.Fatalf("retry with new clock rejected: %v", err)
	}
	summary, err := s.Summary(testBase.Add(time.Minute))
	if err != nil {
		t.Fatalf("Summary: %v", err)
	}
	if summary.Events != 1 {
		t.Fatalf("events = %d, want 1", summary.Events)
	}
}

func TestDuplicateIDConflict(t *testing.T) {
	s := newTestStore(t)
	mustPublish(t, s, testEnvelope("evt-conflict", "node-alpha", 1, `{"v":1}`), testBase)
	conflict := testEnvelope("evt-conflict", "node-alpha", 2, `{"v":2}`)
	if _, err := s.Publish(conflict, testBase.Add(time.Second)); !errors.Is(err, ErrIDConflict) {
		t.Fatalf("got %v, want ErrIDConflict", err)
	}
}

func TestSequenceGapAndReplay(t *testing.T) {
	s := newTestStore(t)
	mustPublish(t, s, testEnvelope("seq-1", "node-alpha", 1, `{}`), testBase)
	if _, err := s.Publish(testEnvelope("seq-3", "node-alpha", 3, `{}`), testBase.Add(time.Second)); !errors.Is(err, ErrSequenceGap) {
		t.Fatalf("gap: got %v, want ErrSequenceGap", err)
	}
	// Replay of an earlier sequence with a new ID is rejected, not deduplicated.
	if _, err := s.Publish(testEnvelope("seq-1-replay", "node-alpha", 1, `{}`), testBase.Add(time.Second)); !errors.Is(err, ErrSequenceGap) {
		t.Fatalf("replay: got %v, want ErrSequenceGap", err)
	}
	mustPublish(t, s, testEnvelope("seq-2", "node-alpha", 2, `{}`), testBase.Add(2*time.Second))
	mustPublish(t, s, testEnvelope("seq-3b", "node-alpha", 3, `{}`), testBase.Add(3*time.Second))
	// Another source starts independently at 1.
	mustPublish(t, s, testEnvelope("beta-1", "node-beta", 1, `{}`), testBase.Add(4*time.Second))
}

func TestPublishValidation(t *testing.T) {
	s := newTestStore(t)
	valid := testEnvelope("valid-1", "node-alpha", 1, `{}`)

	cases := map[string]func(Envelope) Envelope{
		"bad schema":     func(e Envelope) Envelope { e.Schema = "aift.federation.event.v0"; return e },
		"bad topic":      func(e Envelope) Envelope { e.Topic = "Bad Topic"; return e },
		"bad kind":       func(e Envelope) Envelope { e.Kind = "Bad Kind"; return e },
		"bad source":     func(e Envelope) Envelope { e.Source = "bad source!"; return e },
		"zero seq":       func(e Envelope) Envelope { e.SourceSeq = 0; return e },
		"bad contract":   func(e Envelope) Envelope { e.Contract = "not a contract"; return e },
		"bad version":    func(e Envelope) Envelope { e.ContractVersion = 0; return e },
		"bad class":      func(e Envelope) Envelope { e.Classification = "claimed"; return e },
		"no time":        func(e Envelope) Envelope { e.OccurredAt = time.Time{}; return e },
		"bad payload":    func(e Envelope) Envelope { e.Payload = json.RawMessage("{not json"); return e },
		"bad header key": func(e Envelope) Envelope { e.Headers = map[string]string{"BAD KEY": "v"}; return e },
		"header control": func(e Envelope) Envelope { e.Headers = map[string]string{"ok": "line\nbreak"}; return e },
	}
	for name, mutate := range cases {
		t.Run(name, func(t *testing.T) {
			if _, err := s.Publish(mutate(valid), testBase); err == nil {
				t.Fatalf("expected rejection")
			}
		})
	}

	t.Run("invalid subject", func(t *testing.T) {
		bad := valid
		bad.Subject = "not a valid subject!"
		if _, err := s.Publish(bad, testBase); !errors.Is(err, ErrInvalidEnvelope) {
			t.Fatalf("got %v, want ErrInvalidEnvelope", err)
		}
	})

	t.Run("payload too large", func(t *testing.T) {
		big := `{"data":"` + strings.Repeat("a", MaxPayloadBytes) + `"}`
		e := testEnvelope("big-1", "node-alpha", 1, big)
		if _, err := s.Publish(e, testBase); !errors.Is(err, ErrPayloadTooLarge) {
			t.Fatalf("got %v, want ErrPayloadTooLarge", err)
		}
	})

	t.Run("unregistered node", func(t *testing.T) {
		if _, err := s.Publish(testEnvelope("ghost-1", "node-ghost", 1, `{}`), testBase); !errors.Is(err, ErrNodeNotRegistered) {
			t.Fatalf("got %v, want ErrNodeNotRegistered", err)
		}
	})

	t.Run("revoked node", func(t *testing.T) {
		if err := s.RevokeNode("node-alpha", testBase); err != nil {
			t.Fatalf("RevokeNode: %v", err)
		}
		if _, err := s.Publish(testEnvelope("revoked-1", "node-alpha", 1, `{}`), testBase.Add(time.Second)); !errors.Is(err, ErrNodeRevoked) {
			t.Fatalf("got %v, want ErrNodeRevoked", err)
		}
	})
}

func TestBoundedMailbox(t *testing.T) {
	s, err := Open(t.TempDir())
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	mustRegister(t, s, "node-alpha", testKeyID(1))
	if _, err := s.Subscribe(Subscription{ID: "tiny", MaxPending: 2, MaxAttempts: 2}, testBase); err != nil {
		t.Fatalf("Subscribe: %v", err)
	}
	mustPublish(t, s, testEnvelope("full-1", "node-alpha", 1, `{}`), testBase)
	mustPublish(t, s, testEnvelope("full-2", "node-alpha", 2, `{}`), testBase)
	if _, err := s.Publish(testEnvelope("full-3", "node-alpha", 3, `{}`), testBase); !errors.Is(err, ErrMailboxFull) {
		t.Fatalf("got %v, want ErrMailboxFull", err)
	}
	// The rejected publish must not have advanced the source sequence or written an event.
	if _, err := s.Publish(testEnvelope("full-3b", "node-alpha", 3, `{}`), testBase.Add(time.Second)); !errors.Is(err, ErrMailboxFull) {
		t.Fatalf("got %v, want ErrMailboxFull", err)
	}
	summary, err := s.Summary(testBase.Add(time.Minute))
	if err != nil {
		t.Fatalf("Summary: %v", err)
	}
	if summary.Events != 2 {
		t.Fatalf("events = %d, want 2", summary.Events)
	}
}

func TestRetryBackoffAndDeadLetter(t *testing.T) {
	s := newTestStore(t)
	if _, err := s.Subscribe(Subscription{ID: "flaky", MaxPending: 16, MaxAttempts: 2}, testBase); err != nil {
		t.Fatalf("Subscribe: %v", err)
	}
	e := mustPublish(t, s, testEnvelope("retry-1", "node-alpha", 1, `{}`), testBase)

	due, err := s.Deliver("flaky", 10, testBase)
	if err != nil || len(due) != 1 {
		t.Fatalf("Deliver = %d, %v", len(due), err)
	}
	if _, err := s.Nack("flaky", e.ID, "worker died", testBase.Add(time.Second)); err != nil {
		t.Fatalf("Nack: %v", err)
	}
	tooEarly, err := s.Deliver("flaky", 10, testBase.Add(2*time.Second))
	if err != nil || len(tooEarly) != 0 {
		t.Fatalf("delivered before backoff: %d, %v", len(tooEarly), err)
	}
	later, err := s.Deliver("flaky", 10, testBase.Add(4*time.Second))
	if err != nil || len(later) != 1 || later[0].Attempts != 1 {
		t.Fatalf("retry delivery = %+v, %v", later, err)
	}
	if _, err := s.Nack("flaky", e.ID, "still broken", testBase.Add(5*time.Second)); err != nil {
		t.Fatalf("second Nack: %v", err)
	}
	if dead, err := s.Deliver("flaky", 10, testBase.Add(time.Minute)); err != nil || len(dead) != 0 {
		t.Fatalf("dead letter redelivered: %d, %v", len(dead), err)
	}
	summary, err := s.Summary(testBase.Add(time.Minute))
	if err != nil {
		t.Fatalf("Summary: %v", err)
	}
	if summary.DeadLetters != 1 {
		t.Fatalf("dead letters = %d, want 1", summary.DeadLetters)
	}
	if _, err := s.Nack("flaky", e.ID, "too late", testBase.Add(time.Minute)); !errors.Is(err, ErrInvalidState) {
		t.Fatalf("nack dead: got %v, want ErrInvalidState", err)
	}
}

func TestCrashRedeliveryRequiresIdempotentConsumer(t *testing.T) {
	s := newTestStore(t)
	e := mustPublish(t, s, testEnvelope("crash-1", "node-alpha", 1, `{"job":"x"}`), testBase)
	deliveries, err := s.Deliver("worker-a", 10, testBase)
	if err != nil || len(deliveries) != 1 {
		t.Fatalf("Deliver = %d, %v", len(deliveries), err)
	}
	// Simulate a crash before ack: close without acking.
	if err := sClose(s); err != nil {
		t.Fatalf("close: %v", err)
	}
	if err := sClose(s); err != nil {
		t.Fatalf("close: %v", err)
	}
	reopened, err := Open(s.dir)
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	redelivered, err := reopened.Deliver("worker-a", 10, testBase.Add(time.Minute))
	if err != nil || len(redelivered) != 1 || redelivered[0].EventID != e.ID {
		t.Fatalf("redelivered = %+v, %v", redelivered, err)
	}
	// An idempotent consumer applies the effect once and ignores the duplicate.
	applied := map[string]bool{}
	effects := 0
	for _, d := range append(deliveries, redelivered...) {
		if applied[d.EventID] {
			continue
		}
		applied[d.EventID] = true
		effects++
	}
	if effects != 1 {
		t.Fatalf("effects = %d, want 1", effects)
	}
	if err := reopened.Ack("worker-a", e.ID, testBase.Add(2*time.Minute)); err != nil {
		t.Fatalf("Ack: %v", err)
	}
}

func TestDeliveryOrderAndLimit(t *testing.T) {
	s := newTestStore(t)
	for i := 1; i <= 5; i++ {
		mustPublish(t, s, testEnvelope(fmt.Sprintf("ord-%d", i), "node-alpha", uint64(i), `{}`), testBase.Add(time.Duration(i)*time.Second))
	}
	first, err := s.Deliver("worker-a", 2, testBase.Add(time.Minute))
	if err != nil || len(first) != 2 || first[0].EventID != "ord-1" || first[1].EventID != "ord-2" {
		t.Fatalf("first deliver = %+v, %v", first, err)
	}
	for _, d := range first {
		if err := s.Ack("worker-a", d.EventID, testBase.Add(time.Minute)); err != nil {
			t.Fatalf("ack: %v", err)
		}
	}
	second, err := s.Deliver("worker-a", 2, testBase.Add(time.Minute))
	if err != nil || len(second) != 2 || second[0].EventID != "ord-3" {
		t.Fatalf("second deliver = %+v, %v", second, err)
	}
}

func TestObservatoryWithholdsPayloadAndPrivateHeaders(t *testing.T) {
	s := newTestStore(t)
	e := testEnvelope("obs-1", "node-alpha", 1, `{"prompt":"TOP_SECRET_PROMPT","token":"abc123"}`)
	e.Headers = map[string]string{"authorization": "Bearer secret", "x-private": "do-not-show"}
	mustPublish(t, s, e, testBase)

	observations, summary, err := s.Observe(testBase.Add(time.Hour), DefaultFreshness)
	if err != nil {
		t.Fatalf("Observe: %v", err)
	}
	if len(observations) != 1 {
		t.Fatalf("observations = %d", len(observations))
	}
	o := observations[0]
	if o.Classification != string(ClassificationVerified) {
		t.Fatalf("classification = %q", o.Classification)
	}
	if o.Stale {
		t.Fatalf("unexpected stale")
	}
	if o.FreshnessSeconds < 0 {
		t.Fatalf("negative freshness")
	}
	encoded, err := json.Marshal(observations)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	for _, forbidden := range []string{"TOP_SECRET_PROMPT", "abc123", "authorization", "x-private", "Bearer secret", `"payload`} {
		if strings.Contains(string(encoded), forbidden) {
			t.Fatalf("observation leaked %q: %s", forbidden, encoded)
		}
	}
	if summary.Events != 1 || summary.Pending != 1 {
		t.Fatalf("summary = %+v", summary)
	}
}

func TestObservatoryStaleAndClassificationCounts(t *testing.T) {
	s := newTestStore(t)
	mustPublish(t, s, testEnvelope("stale-1", "node-alpha", 1, `{}`), testBase)
	observations, summary, err := s.Observe(testBase.Add(48*time.Hour), time.Hour)
	if err != nil {
		t.Fatalf("Observe: %v", err)
	}
	if len(observations) != 1 || !observations[0].Stale {
		t.Fatalf("observations = %+v", observations)
	}
	if observations[0].FreshnessSeconds != 172800 {
		t.Fatalf("freshness = %d", observations[0].FreshnessSeconds)
	}
	if summary.Events != 1 || summary.Classifications["verified"] != 1 {
		t.Fatalf("summary = %+v", summary)
	}
}

func TestProducerClockDoesNotOrder(t *testing.T) {
	s := newTestStore(t)
	old := testEnvelope("clock-old", "node-alpha", 1, `{}`)
	old.OccurredAt = testBase.Add(-10 * 365 * 24 * time.Hour)
	mustPublish(t, s, old, testBase)
	future := testEnvelope("clock-new", "node-alpha", 2, `{}`)
	future.OccurredAt = testBase.Add(10 * 365 * 24 * time.Hour)
	mustPublish(t, s, future, testBase.Add(time.Minute))

	observations, _, err := s.Observe(testBase.Add(2*time.Minute), DefaultFreshness)
	if err != nil {
		t.Fatalf("Observe: %v", err)
	}
	if len(observations) != 2 {
		t.Fatalf("observations = %d", len(observations))
	}
	if observations[0].ID != "clock-old" || observations[1].ID != "clock-new" {
		t.Fatalf("order followed occurred_at, not source_seq: %+v", observations)
	}
	if observations[0].FreshnessSeconds != 120 || observations[1].FreshnessSeconds != 60 {
		t.Fatalf("freshness used producer clock: %+v", observations)
	}
}

func TestNodeLifecycle(t *testing.T) {
	s := newTestStore(t)
	nodes, err := s.ListNodes()
	if err != nil {
		t.Fatalf("ListNodes: %v", err)
	}
	if len(nodes) != 2 {
		t.Fatalf("nodes = %d, want 2", len(nodes))
	}
	if err := s.RegisterNode(Node{ID: "node-alpha", KeyID: testKeyID(1)}, testBase); err == nil {
		t.Fatalf("duplicate registration accepted")
	}
	if err := s.RevokeNode("missing", testBase); !errors.Is(err, ErrUnknownNode) {
		t.Fatalf("revoke missing: %v", err)
	}
	if err := s.RevokeNode("node-beta", testBase); err != nil {
		t.Fatalf("RevokeNode: %v", err)
	}
	nodes, _ = s.ListNodes()
	for _, n := range nodes {
		if n.ID == "node-beta" && n.Status != "revoked" {
			t.Fatalf("node-beta status = %q", n.Status)
		}
	}
	if _, err := s.Publish(testEnvelope("after-revoke", "node-beta", 1, `{}`), testBase.Add(time.Hour)); !errors.Is(err, ErrNodeRevoked) {
		t.Fatalf("publish from revoked: %v", err)
	}
}

func TestInvalidSubscriptionsAndNodes(t *testing.T) {
	s := newTestStore(t)
	if _, err := s.Subscribe(Subscription{ID: "bad", MaxPending: 0, MaxAttempts: 2}, testBase); !errors.Is(err, ErrInvalidSubscription) {
		t.Fatalf("bad max pending: %v", err)
	}
	if _, err := s.Subscribe(Subscription{ID: "bad", MaxPending: 2, MaxAttempts: 0}, testBase); !errors.Is(err, ErrInvalidSubscription) {
		t.Fatalf("bad max attempts: %v", err)
	}
	if _, err := s.Subscribe(Subscription{ID: "Bad ID", MaxPending: 2, MaxAttempts: 2}, testBase); !errors.Is(err, ErrInvalidSubscription) {
		t.Fatalf("bad id: %v", err)
	}
	if _, err := s.Subscribe(Subscription{ID: "dup", MaxPending: 2, MaxAttempts: 2}, testBase); err != nil {
		t.Fatalf("first subscribe: %v", err)
	}
	if _, err := s.Subscribe(Subscription{ID: "dup", MaxPending: 2, MaxAttempts: 2}, testBase); err == nil {
		t.Fatalf("duplicate subscribe accepted")
	}
	if err := s.RegisterNode(Node{ID: "bad id!", KeyID: testKeyID(1)}, testBase); !errors.Is(err, ErrInvalidNode) {
		t.Fatalf("bad node id: %v", err)
	}
	if err := s.RegisterNode(Node{ID: "node-x", KeyID: "zzzz"}, testBase); !errors.Is(err, ErrInvalidKeyID) {
		t.Fatalf("bad key id: %v", err)
	}
	if err := s.RegisterNode(Node{ID: "node-x", KeyID: testKeyID(3), Capabilities: []Capability{{Name: "Bad Cap", Version: "1.0.0"}}}, testBase); !errors.Is(err, ErrInvalidCapability) {
		t.Fatalf("bad capability: %v", err)
	}
	if err := s.RegisterNode(Node{ID: "node-x", KeyID: testKeyID(3)}, testBase); !errors.Is(err, ErrInvalidNode) {
		t.Fatalf("missing capability: %v", err)
	}
}

func TestAckUnknownAndTwice(t *testing.T) {
	s := newTestStore(t)
	e := mustPublish(t, s, testEnvelope("ack-1", "node-alpha", 1, `{}`), testBase)
	if err := s.Ack("worker-a", "missing", testBase); !errors.Is(err, ErrUnknownEvent) {
		t.Fatalf("ack unknown: %v", err)
	}
	if err := s.Ack("worker-a", e.ID, testBase); err != nil {
		t.Fatalf("ack: %v", err)
	}
	if err := s.Ack("worker-a", e.ID, testBase); !errors.Is(err, ErrInvalidState) {
		t.Fatalf("double ack: %v", err)
	}
	if _, err := s.Checkpoint("missing-sub", testBase); !errors.Is(err, ErrUnknownSubscriber) {
		t.Fatalf("checkpoint unknown subscriber: %v", err)
	}
}

func mustRegister(t *testing.T, s *Store, id, keyID string) {
	t.Helper()
	if err := s.RegisterNode(Node{ID: id, KeyID: keyID, Capabilities: []Capability{{Name: "compute", Version: "1.0.0"}}}, testBase); err != nil {
		t.Fatalf("RegisterNode %s: %v", id, err)
	}
}

func sClose(s *Store) error {
	// Release the exclusive lock before reopening in the same test process.
	return s.Close()
}

func TestSubscriptionAccessorsAndObservationSet(t *testing.T) {
	s := newTestStore(t)
	sub, err := s.Subscription("worker-a")
	if err != nil || sub.ID != "worker-a" || sub.MaxPending != 64 || sub.MaxAttempts != 3 {
		t.Fatalf("Subscription = %+v, %v", sub, err)
	}
	if _, err := s.Subscription("missing"); !errors.Is(err, ErrUnknownSubscriber) {
		t.Fatalf("Subscription missing: %v", err)
	}
	subs, err := s.ListSubscriptions()
	if err != nil || len(subs) != 1 || subs[0].ID != "worker-a" {
		t.Fatalf("ListSubscriptions = %+v, %v", subs, err)
	}

	// A checkpoint exists before any ack and reports zero progress.
	ck, err := s.Checkpoint("worker-a", testBase)
	if err != nil {
		t.Fatalf("Checkpoint before ack: %v", err)
	}
	if ck.AckedCount != 0 || ck.LastAckedEventID != "" {
		t.Fatalf("checkpoint before ack = %+v", ck)
	}

	empty, err := s.ObservationSet(testBase.Add(time.Minute), time.Hour)
	if err != nil {
		t.Fatalf("ObservationSet: %v", err)
	}
	if empty.Schema != ObservationSchema || empty.FreshnessPolicySeconds != 3600 || len(empty.Observations) != 0 {
		t.Fatalf("ObservationSet empty = %+v", empty)
	}

	mustPublish(t, s, testEnvelope("accessor-1", "node-alpha", 1, `{}`), testBase)
	withEvent, err := s.ObservationSet(testBase.Add(time.Minute), time.Hour)
	if err != nil {
		t.Fatalf("ObservationSet after publish: %v", err)
	}
	if len(withEvent.Observations) != 1 || withEvent.Summary.Events != 1 {
		t.Fatalf("ObservationSet after publish = %+v", withEvent)
	}
}

func TestRetryDelayCapsAndTruncate(t *testing.T) {
	cases := map[int]time.Duration{
		0:  2 * time.Second,
		1:  2 * time.Second,
		8:  256 * time.Second,
		20: 256 * time.Second,
	}
	for attempts, want := range cases {
		if got := retryDelay(attempts); got != want {
			t.Fatalf("retryDelay(%d) = %s, want %s", attempts, got, want)
		}
	}
	if got := truncate("short", 10); got != "short" {
		t.Fatalf("truncate short = %q", got)
	}
	if got := truncate("0123456789", 5); got != "01234..." {
		t.Fatalf("truncate long = %q", got)
	}
}

func TestEnvelopeHeaderLimits(t *testing.T) {
	s := newTestStore(t)
	mustPublish(t, s, testEnvelope("hdr-1", "node-alpha", 1, `{}`), testBase)

	tooMany := testEnvelope("hdr-many", "node-alpha", 2, `{}`)
	tooMany.Headers = map[string]string{}
	for i := 0; i < 65; i++ {
		tooMany.Headers[fmt.Sprintf("h%d", i)] = "v"
	}
	if _, err := s.Publish(tooMany, testBase.Add(time.Second)); !errors.Is(err, ErrInvalidEnvelope) {
		t.Fatalf("65 headers: got %v, want ErrInvalidEnvelope", err)
	}

	tooLongValue := testEnvelope("hdr-long", "node-alpha", 3, `{}`)
	tooLongValue.Headers = map[string]string{"ok": strings.Repeat("v", 513)}
	if _, err := s.Publish(tooLongValue, testBase.Add(2*time.Second)); !errors.Is(err, ErrInvalidEnvelope) {
		t.Fatalf("long header value: got %v, want ErrInvalidEnvelope", err)
	}
}

func TestNodeValidationDetails(t *testing.T) {
	s := newTestStore(t)
	dupCap := Node{ID: "node-dup", KeyID: testKeyID(4), Capabilities: []Capability{
		{Name: "compute", Version: "1.0.0"},
		{Name: "compute", Version: "2.0.0"},
	}}
	if err := s.RegisterNode(dupCap, testBase); !errors.Is(err, ErrInvalidCapability) {
		t.Fatalf("duplicate capability: %v", err)
	}
	badContract := Node{ID: "node-contract", KeyID: testKeyID(5), Capabilities: []Capability{
		{Name: "compute", Version: "1.0.0", Contract: "not valid!"},
	}}
	if err := s.RegisterNode(badContract, testBase); !errors.Is(err, ErrInvalidContract) {
		t.Fatalf("bad capability contract: %v", err)
	}
	badStatus := Node{ID: "node-status", KeyID: testKeyID(6), Status: "paused", Capabilities: []Capability{
		{Name: "compute", Version: "1.0.0"},
	}}
	if err := s.RegisterNode(badStatus, testBase); !errors.Is(err, ErrInvalidNode) {
		t.Fatalf("bad status: %v", err)
	}
}

func TestOpenRejectsEmptyAndCorruptState(t *testing.T) {
	if _, err := Open(""); err == nil {
		t.Fatalf("Open empty dir succeeded")
	}
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "nodes.json"), []byte("{not json"), 0600); err != nil {
		t.Fatalf("write corrupt nodes: %v", err)
	}
	if _, err := Open(dir); err == nil {
		t.Fatalf("Open corrupt nodes.json succeeded")
	}
}
