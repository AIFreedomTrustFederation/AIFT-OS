package signals

import (
	"encoding/json"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/AIFreedomTrustFederation/AIFT-OS/internal/nervous"
)

const (
	authorityKey = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	verifierKey  = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	workerKey    = "cccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccc"
	scopedKey    = "dddddddddddddddddddddddddddddddddddddddddddddddddddddddddddddddd"
)

func newTestStore(t *testing.T) *nervous.Store {
	t.Helper()
	store, err := nervous.Open(t.TempDir())
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })
	now := time.Now().UTC()
	register := func(id, keyID string, capabilities ...nervous.Capability) {
		if err := store.RegisterNode(nervous.Node{ID: id, KeyID: keyID, Capabilities: capabilities}, now); err != nil {
			t.Fatalf("register %s: %v", id, err)
		}
	}
	register("signal-authority", authorityKey, nervous.Capability{Name: "signals", Version: "1.0.0"})
	register("verifier-node", verifierKey, nervous.Capability{Name: "verification", Version: "1.0.0"})
	register("worker", workerKey, nervous.Capability{Name: "compute", Version: "1.0.0"})
	if _, err := store.Subscribe(nervous.Subscription{ID: "worker", MaxPending: 100, MaxAttempts: 3}, now); err != nil {
		t.Fatalf("subscribe worker: %v", err)
	}
	return store
}

func publishSignal(t *testing.T, store *nervous.Store, id string, kind Kind, seq uint64, now time.Time) nervous.Envelope {
	t.Helper()
	env, err := Build(id, kind, "signal-authority", seq, nervous.VisibilityPublic, nervous.ClassificationProposed, map[string]any{"id": id}, now)
	if err != nil {
		t.Fatalf("build %s: %v", id, err)
	}
	if _, err := store.Publish(env, now); err != nil {
		t.Fatalf("publish %s: %v", id, err)
	}
	return env
}

func TestSignalBuildAllKinds(t *testing.T) {
	store := newTestStore(t)
	now := time.Now().UTC()
	kinds := AllKinds()
	for i, kind := range kinds {
		env, err := Build(
			fmt.Sprintf("sig-%04d", i+1),
			kind,
			"signal-authority",
			uint64(i+1),
			nervous.VisibilityPublic,
			nervous.ClassificationProposed,
			map[string]any{"index": i + 1, "kind": string(kind)},
			now,
		)
		if err != nil {
			t.Fatalf("build %s: %v", kind, err)
		}
		if env.Topic != kind.Topic() || env.Kind != string(kind) || env.Contract != Contract || env.ContractVersion != 1 {
			t.Fatalf("%s: envelope topic/kind/contract = %q/%q/%s/%d", kind, env.Topic, env.Kind, env.Contract, env.ContractVersion)
		}
		if _, err := store.Publish(env, now); err != nil {
			t.Fatalf("publish %s: %v", kind, err)
		}
	}
	deliveries, err := store.Deliver("worker", 100, now)
	if err != nil {
		t.Fatalf("deliver: %v", err)
	}
	if len(deliveries) != len(kinds) {
		t.Fatalf("worker received %d deliveries, want %d", len(deliveries), len(kinds))
	}
	for _, delivery := range deliveries {
		if err := store.Ack("worker", delivery.EventID, now); err != nil {
			t.Fatalf("ack %s: %v", delivery.EventID, err)
		}
	}
	summary, err := store.Summary(now)
	if err != nil {
		t.Fatalf("summary: %v", err)
	}
	if summary.Events != len(kinds) || summary.Pending != 0 {
		t.Fatalf("summary = %+v, want %d events and no pending", summary, len(kinds))
	}
}

func TestHighRiskRequiresAuthorizationAndIndependentAttestation(t *testing.T) {
	store := newTestStore(t)
	now := time.Now().UTC()
	env := publishSignal(t, store, "sig-high-1", LeaseRevoked, 1, now)

	policy := DefaultPolicy()
	if err := Validate(store, env, policy); !errors.Is(err, ErrUnauthorizedSource) {
		t.Fatalf("validate without authorization = %v, want ErrUnauthorizedSource", err)
	}
	policy.AuthorizedSources["signal-authority"] = true
	if err := Validate(store, env, policy); !errors.Is(err, ErrAttestationRequired) {
		t.Fatalf("validate without attestation = %v, want ErrAttestationRequired", err)
	}

	digest, err := store.EventDigest(env.ID)
	if err != nil {
		t.Fatalf("digest: %v", err)
	}
	if _, err := store.RecordAttestation(nervous.AttestationInput{
		ID:            "att-1",
		EventID:       env.ID,
		VerifierNode:  "verifier-node",
		VerifierKeyID: verifierKey,
		Method:        "digest-sha256",
		EventDigest:   digest,
		ObservedAt:    now,
	}, now); err != nil {
		t.Fatalf("record attestation: %v", err)
	}
	if err := Validate(store, env, policy); err != nil {
		t.Fatalf("validated attested high-risk signal: %v", err)
	}

	attestations, err := store.Attestations(env.ID)
	if err != nil {
		t.Fatalf("attestations: %v", err)
	}
	independent := false
	for _, attestation := range attestations {
		if attestation.VerifierNode != "signal-authority" && attestation.VerifierKeyID != "" {
			independent = true
		}
	}
	if !independent {
		t.Fatalf("expected an independent attestation, got %+v", attestations)
	}

	// A producer-declared verified classification never substitutes for the
	// independent attestation.
	producerDeclared := env
	producerDeclared.Classification = nervous.ClassificationVerified
	if err := Validate(store, producerDeclared, policy); err != nil {
		t.Fatalf("producer-declared verified classification rejected attested signal: %v", err)
	}
}

func TestProducerAttestationAloneIsNotIndependent(t *testing.T) {
	store := newTestStore(t)
	now := time.Now().UTC()
	env := publishSignal(t, store, "sig-high-2", LeaseRevoked, 1, now)
	policy := DefaultPolicy()
	policy.AuthorizedSources["signal-authority"] = true

	digest, err := store.EventDigest(env.ID)
	if err != nil {
		t.Fatalf("digest: %v", err)
	}
	// The store rejects a producer self-attestation when the producer lacks
	// the verification capability, so producer-only evidence cannot satisfy
	// the independent-attestation rule.
	if _, err := store.RecordAttestation(nervous.AttestationInput{
		ID:            "att-producer",
		EventID:       env.ID,
		VerifierNode:  "signal-authority",
		VerifierKeyID: authorityKey,
		Method:        "digest-sha256",
		EventDigest:   digest,
		ObservedAt:    now,
	}, now); err == nil {
		t.Fatalf("store accepted a producer self-attestation")
	}
	if err := Validate(store, env, policy); !errors.Is(err, ErrAttestationRequired) {
		t.Fatalf("producer-only attestation accepted = %v, want ErrAttestationRequired", err)
	}
}

func TestNonHighRiskSignalDoesNotRequireAttestation(t *testing.T) {
	store := newTestStore(t)
	now := time.Now().UTC()
	env := publishSignal(t, store, "sig-ok-1", NodeAvailable, 1, now)
	policy := DefaultPolicy()
	policy.AuthorizedSources["signal-authority"] = true
	if err := Validate(store, env, policy); err != nil {
		t.Fatalf("non-high-risk signal rejected without attestation: %v", err)
	}
}

func TestSignalRejectsUnknownKindAndContractMismatch(t *testing.T) {
	store := newTestStore(t)
	now := time.Now().UTC()
	if _, err := Build("sig-bad", Kind("bogus.kind"), "signal-authority", 1, nervous.VisibilityPublic, nervous.ClassificationProposed, nil, now); err == nil {
		t.Fatalf("build accepted unknown kind")
	}
	env := nervous.Envelope{
		ID:              "sig-bad-2",
		Schema:          nervous.EventSchema,
		Topic:           "signals.bogus.kind",
		Kind:            "bogus.kind",
		Source:          "signal-authority",
		SourceSeq:       1,
		Contract:        Contract,
		ContractVersion: 1,
		Classification:  nervous.ClassificationProposed,
		Visibility:      nervous.VisibilityPublic,
		OccurredAt:      now,
		Payload:         json.RawMessage(`{}`),
	}
	if err := Validate(store, env, DefaultPolicy()); !errors.Is(err, ErrUnknownKind) {
		t.Fatalf("validate unknown kind = %v, want ErrUnknownKind", err)
	}
	mismatched := env
	mismatched.Topic = "signals.node.available"
	if err := Validate(store, mismatched, DefaultPolicy()); err == nil {
		t.Fatalf("validate accepted topic/kind mismatch")
	}
}

func TestSignalDeliveryScopes(t *testing.T) {
	store := newTestStore(t)
	now := time.Now().UTC()
	if err := store.RegisterNode(nervous.Node{ID: "scoped-worker", KeyID: scopedKey, Capabilities: []nervous.Capability{{Name: "compute", Version: "1.0.0"}}}, now); err != nil {
		t.Fatalf("register scoped worker: %v", err)
	}
	if _, err := store.Subscribe(nervous.Subscription{
		ID:           "scoped-worker",
		MaxPending:   10,
		MaxAttempts:  2,
		Topics:       []string{"signals.lease.*"},
		Visibilities: []nervous.Visibility{nervous.VisibilityPublic},
	}, now); err != nil {
		t.Fatalf("subscribe scoped worker: %v", err)
	}
	lease := publishSignal(t, store, "sig-scope-lease", LeaseAcquired, 1, now)
	available := publishSignal(t, store, "sig-scope-available", NodeAvailable, 2, now)
	deliveries, err := store.Deliver("scoped-worker", 10, now)
	if err != nil {
		t.Fatalf("deliver scoped: %v", err)
	}
	if len(deliveries) != 1 || deliveries[0].EventID != lease.ID {
		t.Fatalf("scoped worker received %+v, want only the lease signal (available=%s)", deliveries, available.ID)
	}
}

func TestSignalPolicyRequiresExplicitAuthorizedSources(t *testing.T) {
	store := newTestStore(t)
	now := time.Now().UTC()
	env := publishSignal(t, store, "sig-auth-1", ReleaseAuthorized, 1, now)
	// A zero policy authorizes nobody; it must fail closed for high-risk
	// signals rather than implicitly trusting the producer.
	zero := Policy{}
	if err := Validate(store, env, zero); !errors.Is(err, ErrUnauthorizedSource) {
		t.Fatalf("zero policy accepted high-risk signal: %v", err)
	}
}
