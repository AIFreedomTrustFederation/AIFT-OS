package nervous

import (
	"fmt"
	"testing"
	"time"
)

func newTestOutbox(t *testing.T, maxAttempts int) (*Store, *Outbox, string) {
	t.Helper()
	store := newTestStore(t)
	dir := t.TempDir()
	ob, err := OpenOutbox(dir, maxAttempts)
	if err != nil {
		t.Fatalf("OpenOutbox: %v", err)
	}
	return store, ob, dir
}

func outboxPublish(store *Store, now time.Time) func(Envelope) error {
	return func(e Envelope) error {
		_, err := store.Publish(e, now)
		return err
	}
}

func TestOutboxDurableDeliveryAndReopen(t *testing.T) {
	store, ob, dir := newTestOutbox(t, 3)
	now := testBase
	if err := ob.Enqueue(testEnvelope("out-1", "node-alpha", 1, `{"n":1}`), now); err != nil {
		t.Fatal(err)
	}
	if err := ob.Enqueue(testEnvelope("out-2", "node-alpha", 2, `{"n":2}`), now); err != nil {
		t.Fatal(err)
	}
	result, err := ob.Drain(outboxPublish(store, now), now)
	if err != nil {
		t.Fatal(err)
	}
	if result.Published != 2 || result.Retries != 0 || result.Dead != 0 {
		t.Fatalf("drain result = %+v", result)
	}
	stats, err := ob.Stats()
	if err != nil {
		t.Fatal(err)
	}
	if stats.Pending != 0 || stats.Published != 2 || stats.Dead != 0 {
		t.Fatalf("stats = %+v", stats)
	}
	reopened, err := OpenOutbox(dir, 3)
	if err != nil {
		t.Fatal(err)
	}
	stats, err = reopened.Stats()
	if err != nil {
		t.Fatal(err)
	}
	if stats.Pending != 0 || stats.Published != 2 {
		t.Fatalf("reopened stats = %+v", stats)
	}
	result, err = reopened.Drain(outboxPublish(store, now), now.Add(time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	if result.Published != 0 {
		t.Fatalf("replayed delivered events: %+v", result)
	}
}

func TestOutboxCrashAfterPublishRecoversIdempotently(t *testing.T) {
	store, ob, dir := newTestOutbox(t, 3)
	now := testBase
	if err := ob.Enqueue(testEnvelope("out-crash", "node-alpha", 1, `{"n":1}`), now); err != nil {
		t.Fatal(err)
	}
	calls := 0
	publish := func(e Envelope) error {
		calls++
		if _, err := store.Publish(e, now); err != nil {
			return err
		}
		if calls == 1 {
			return fmt.Errorf("simulated crash after publish before outbox rewrite")
		}
		return nil
	}
	result, err := ob.Drain(publish, now)
	if err != nil {
		t.Fatal(err)
	}
	if result.Published != 0 || result.Retries != 1 {
		t.Fatalf("first drain = %+v", result)
	}
	reopened, err := OpenOutbox(dir, 3)
	if err != nil {
		t.Fatal(err)
	}
	result, err = reopened.Drain(publish, now.Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if result.Published != 1 || result.Retries != 0 {
		t.Fatalf("recovery drain = %+v", result)
	}
	summary, err := store.Summary(now.Add(time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	if summary.Events != 1 {
		t.Fatalf("store events = %d; want 1 (duplicate must be idempotent)", summary.Events)
	}
	stats, _ := reopened.Stats()
	if stats.Published != 1 || stats.Pending != 0 {
		t.Fatalf("stats = %+v", stats)
	}
}

func TestOutboxDuplicateAndConflict(t *testing.T) {
	_, ob, _ := newTestOutbox(t, 3)
	now := testBase
	event := testEnvelope("out-dup", "node-alpha", 1, `{"n":1}`)
	if err := ob.Enqueue(event, now); err != nil {
		t.Fatal(err)
	}
	if err := ob.Enqueue(event, now.Add(time.Second)); err != nil {
		t.Fatalf("idempotent duplicate accepted: %v", err)
	}
	conflict := event
	conflict.Payload = []byte(`{"n":2}`)
	if err := ob.Enqueue(conflict, now.Add(2*time.Second)); err != ErrOutboxConflict {
		t.Fatalf("conflicting ID error = %v; want %v", err, ErrOutboxConflict)
	}
}

func TestOutboxDeadLettersAfterBoundedAttempts(t *testing.T) {
	_, ob, _ := newTestOutbox(t, 2)
	now := testBase
	if err := ob.Enqueue(testEnvelope("out-dead", "node-alpha", 1, `{}`), now); err != nil {
		t.Fatal(err)
	}
	failing := func(Envelope) error { return fmt.Errorf("broker unavailable") }
	result, err := ob.Drain(failing, now)
	if err != nil {
		t.Fatal(err)
	}
	if result.Retries != 1 || result.Dead != 0 {
		t.Fatalf("first drain = %+v", result)
	}
	result, err = ob.Drain(failing, now.Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if result.Dead != 1 {
		t.Fatalf("second drain = %+v; want dead", result)
	}
	stats, _ := ob.Stats()
	if stats.Dead != 1 || stats.Pending != 0 {
		t.Fatalf("stats = %+v", stats)
	}
}

func TestOutboxAssignsSequenceWhenZero(t *testing.T) {
	store, ob, _ := newTestOutbox(t, 3)
	now := testBase
	if err := ob.Enqueue(testEnvelope("zero-seq", "node-alpha", 0, `{}`), now); err != nil {
		t.Fatal(err)
	}
	records, err := ob.load()
	if err != nil {
		t.Fatal(err)
	}
	if len(records) != 1 || records[0].Event.SourceSeq != 1 {
		t.Fatalf("records = %+v; want source seq 1", records)
	}
	t.Logf("record before drain: %+v", records[0].Event)
	publish := func(e Envelope) error {
		t.Logf("publishing seq=%d source=%s", e.SourceSeq, e.Source)
		return outboxPublish(store, now)(e)
	}
	if _, err := ob.Drain(publish, now); err != nil {
		t.Fatal(err)
	}
}
