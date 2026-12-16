package nervous

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"
)

func fetchTestStore(t *testing.T) *Store {
	t.Helper()
	s, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	now := time.Now().UTC()
	for i, id := range []string{"node-a", "node-b", "node-c"} {
		key := strings.Repeat(string(rune('a'+i)), 64)
		if err := s.RegisterNode(Node{ID: id, KeyID: key, Status: "active", Capabilities: []Capability{{Name: "compute", Version: "1.0.0"}}}, now); err != nil {
			t.Fatal(err)
		}
	}
	return s
}

func fetchEnvelope(id string, seq uint64, topic string) Envelope {
	return Envelope{
		ID: id, Schema: EventSchema, Topic: topic, Kind: "message.direct", Source: "node-a", SourceSeq: seq, Subject: "node-b",
		Contract: "aift.federation.message.v1", ContractVersion: 1, Classification: ClassificationVerified,
		Visibility: VisibilityPrivate, OccurredAt: time.Now().UTC(), Payload: json.RawMessage(`{"body":"hello"}`),
		Headers: map[string]string{"artifact.name": "x"},
	}
}

func TestFetchForSubscriberIsAudienceBound(t *testing.T) {
	s := fetchTestStore(t)
	now := time.Now().UTC()
	if _, err := s.Subscribe(Subscription{ID: "node-b", MaxPending: 8, MaxAttempts: 3, Topics: []string{"federation.message.*"}}, now); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Subscribe(Subscription{ID: "node-c", MaxPending: 8, MaxAttempts: 3, Topics: []string{"federation.node.*"}}, now); err != nil {
		t.Fatal(err)
	}
	e := fetchEnvelope("msg-1", 1, "federation.message.direct")
	if _, err := s.Publish(e, now); err != nil {
		t.Fatal(err)
	}
	got, digest, err := s.FetchForSubscriber("node-b", "msg-1")
	if err != nil {
		t.Fatalf("routed subscriber fetch: %v", err)
	}
	if string(got.Payload) != `{"body":"hello"}` || got.Subscribers != nil {
		t.Fatalf("unexpected content %+v", got)
	}
	stored, _ := s.EventDigest("msg-1")
	if digest != stored || ContentDigest(*got) != stored {
		t.Fatalf("digest mismatch: fetch %s stored %s recomputed %s", digest, stored, ContentDigest(*got))
	}
	// The returned copy is detached from the store.
	got.Headers["artifact.name"] = "tampered"
	got.Payload[2] = 'X'
	if again, _, _ := s.FetchForSubscriber("node-b", "msg-1"); again.Headers["artifact.name"] != "x" || string(again.Payload) != `{"body":"hello"}` {
		t.Fatal("fetch returned shared state")
	}
	// Tampered content no longer matches the stored digest.
	if ContentDigest(*got) == stored {
		t.Fatal("tampered content kept the same digest")
	}
	if _, _, err := s.FetchForSubscriber("node-c", "msg-1"); !errors.Is(err, ErrFetchNotAuthorized) {
		t.Fatalf("unrouted subscriber: %v", err)
	}
	if _, _, err := s.FetchForSubscriber("node-x", "msg-1"); !errors.Is(err, ErrUnknownSubscriber) {
		t.Fatalf("unknown subscriber: %v", err)
	}
	if _, _, err := s.FetchForSubscriber("node-b", "msg-missing"); !errors.Is(err, ErrFetchNotAuthorized) {
		t.Fatalf("unknown event: %v", err)
	}
	// Acknowledged content stays readable by its recipient.
	if err := s.Ack("node-b", "msg-1", now); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.FetchForSubscriber("node-b", "msg-1"); err != nil {
		t.Fatalf("acked fetch: %v", err)
	}
}

func TestFetchForSubscriberRejectsDeadLetter(t *testing.T) {
	s := fetchTestStore(t)
	now := time.Now().UTC()
	if _, err := s.Subscribe(Subscription{ID: "node-b", MaxPending: 8, MaxAttempts: 1}, now); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Publish(fetchEnvelope("msg-dead", 1, "federation.message.direct"), now); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Deliver("node-b", 1, now); err != nil {
		t.Fatal(err)
	}
	d, err := s.Nack("node-b", "msg-dead", "boom", now)
	if err != nil {
		t.Fatal(err)
	}
	if d.State != stateDead {
		t.Fatalf("expected dead letter, got %s", d.State)
	}
	if _, _, err := s.FetchForSubscriber("node-b", "msg-dead"); !errors.Is(err, ErrFetchNotAuthorized) {
		t.Fatalf("dead-letter fetch: %v", err)
	}
}

func TestFetchForSubscriberPrivateContentRequiresAddressee(t *testing.T) {
	s := fetchTestStore(t)
	now := time.Now().UTC()
	// node-c subscribes with no scope filter, so private events are routed to it.
	for _, id := range []string{"node-b", "node-c"} {
		if _, err := s.Subscribe(Subscription{ID: id, MaxPending: 8, MaxAttempts: 3}, now); err != nil {
			t.Fatal(err)
		}
	}
	e := fetchEnvelope("msg-private", 1, "federation.message.direct")
	if _, err := s.Publish(e, now); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.FetchForSubscriber("node-b", "msg-private"); err != nil {
		t.Fatalf("addressee fetch: %v", err)
	}
	if _, _, err := s.FetchForSubscriber("node-c", "msg-private"); !errors.Is(err, ErrFetchNotAuthorized) {
		t.Fatalf("routed non-addressee fetched private content: %v", err)
	}
	org := fetchEnvelope("msg-org", 2, "federation.message.direct")
	org.Subject = ""
	org.Visibility = VisibilityOrganization
	if _, err := s.Publish(org, now); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.FetchForSubscriber("node-c", "msg-org"); err != nil {
		t.Fatalf("organization content to routed member: %v", err)
	}
	unaddressed := fetchEnvelope("msg-private-unaddressed", 3, "federation.message.direct")
	unaddressed.Subject = ""
	if _, err := s.Publish(unaddressed, now); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"node-b", "node-c"} {
		if _, _, err := s.FetchForSubscriber(id, "msg-private-unaddressed"); !errors.Is(err, ErrFetchNotAuthorized) {
			t.Fatalf("%s fetched unaddressed private content: %v", id, err)
		}
	}
}
