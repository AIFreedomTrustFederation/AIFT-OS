package signals

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/AIFreedomTrustFederation/AIFT-OS/internal/nervous"
)

var (
	testVerifierKey  string
	testPublicKeyDER []byte
	testVerifierPriv *ecdsa.PrivateKey
)

func newTestKey(t *testing.T) (*ecdsa.PrivateKey, []byte, string) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("generate key: %v", err)
	}
	der, err := x509.MarshalPKIXPublicKey(&key.PublicKey)
	if err != nil {
		t.Fatalf("marshal public key: %v", err)
	}
	sum := sha256.Sum256(der)
	return key, der, hex.EncodeToString(sum[:])
}

func openSignalStore(t *testing.T) (*nervous.Store, string) {
	t.Helper()
	dir := t.TempDir()
	store, err := nervous.Open(dir)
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
	register("signal-authority", stringsRepeat("a", 64), nervous.Capability{Name: "signals", Version: "1.0.0"})
	register("worker", stringsRepeat("c", 64), nervous.Capability{Name: "compute", Version: "1.0.0"})
	testVerifierPriv, testPublicKeyDER, testVerifierKey = newTestKey(t)
	register("verifier-node", testVerifierKey, nervous.Capability{Name: "verification", Version: "1.0.0"})
	policy := DefaultPolicy()
	policy.AuthorizedSources["signal-authority"] = true
	if err := store.SetSignalPolicy(nervousPolicy(policy)); err != nil {
		t.Fatalf("set signal policy: %v", err)
	}
	if _, err := store.Subscribe(nervous.Subscription{ID: "worker", MaxPending: 100, MaxAttempts: 3}, now); err != nil {
		t.Fatalf("subscribe worker: %v", err)
	}
	return store, dir
}

func newTestStore(t *testing.T) *nervous.Store {
	t.Helper()
	store, _ := openSignalStore(t)
	return store
}

func stringsRepeat(prefix string, n int) string {
	out := make([]byte, n)
	for i := range out {
		out[i] = prefix[0]
	}
	return string(out)
}

func buildSignal(id string, kind Kind, seq uint64, now time.Time) (nervous.Envelope, error) {
	return Build(id, kind, "signal-authority", seq, nervous.VisibilityPublic, nervous.ClassificationProposed, map[string]any{"id": id}, now)
}

func publishSignal(t *testing.T, store *nervous.Store, id string, kind Kind, seq uint64, now time.Time) nervous.Envelope {
	t.Helper()
	env, err := buildSignal(id, kind, seq, now)
	if err != nil {
		t.Fatalf("build %s: %v", id, err)
	}
	if _, err := store.Publish(env, now); err != nil {
		t.Fatalf("publish %s: %v", id, err)
	}
	return env
}

func attest(t *testing.T, store *nervous.Store, eventID, attestationID string, now time.Time) {
	t.Helper()
	digest, err := store.EventDigest(eventID)
	if err != nil {
		t.Fatalf("digest: %v", err)
	}
	digestBytes, err := hex.DecodeString(digest)
	if err != nil {
		t.Fatalf("decode digest: %v", err)
	}
	signature, err := ecdsa.SignASN1(rand.Reader, testVerifierPriv, digestBytes)
	if err != nil {
		t.Fatalf("sign attestation: %v", err)
	}
	if _, err := store.RecordAttestation(nervous.AttestationInput{
		ID:            attestationID,
		EventID:       eventID,
		VerifierNode:  "verifier-node",
		VerifierKeyID: testVerifierKey,
		Method:        "digest-sha256",
		EventDigest:   digest,
		PublicKey:     testPublicKeyDER,
		Signature:     signature,
		ObservedAt:    now,
	}, now); err != nil {
		t.Fatalf("record attestation %s: %v", attestationID, err)
	}
}

func TestSignalBuildAllKinds(t *testing.T) {
	store := newTestStore(t)
	now := time.Now().UTC()
	kinds := AllKinds()
	highRiskIDs := map[string]string{}
	for i, kind := range kinds {
		env, err := buildSignal(fmt.Sprintf("sig-%04d", i+1), kind, uint64(i+1), now)
		if err != nil {
			t.Fatalf("build %s: %v", kind, err)
		}
		if env.Topic != kind.Topic() || env.Kind != string(kind) || env.Contract != Contract || env.ContractVersion != 1 {
			t.Fatalf("%s: envelope topic/kind/contract = %q/%q/%s/%d", kind, env.Topic, env.Kind, env.Contract, env.ContractVersion)
		}
		if _, err := store.Publish(env, now); err != nil {
			t.Fatalf("publish %s: %v", kind, err)
		}
		if isHighRiskKind(kind) {
			highRiskIDs[string(kind)] = env.ID
		}
	}
	deliveries, err := store.Deliver("worker", 100, now)
	if err != nil {
		t.Fatalf("deliver: %v", err)
	}
	if len(deliveries) != len(kinds)-3 {
		t.Fatalf("worker received %d deliveries, want %d (high-risk staged)", len(deliveries), len(kinds)-3)
	}
	summary, err := store.Summary(now)
	if err != nil {
		t.Fatalf("summary: %v", err)
	}
	if summary.PendingVerification != 3 || summary.Verified != 0 {
		observations, _, _ := store.Observe(now, nervous.DefaultFreshness)
		for _, observation := range observations {
			if observation.VerificationState == nervous.EvidencePending {
				t.Logf("pending: %s kind=%s topic=%s", observation.ID, observation.Kind, observation.Topic)
			}
		}
		t.Fatalf("summary = %+v, want 3 pending verification and 0 verified", summary)
	}
	// Drain and ack the actionable deliveries before verification.
	for _, delivery := range deliveries {
		if err := store.Ack("worker", delivery.EventID, now); err != nil {
			t.Fatalf("ack %s: %v", delivery.EventID, err)
		}
	}
	// Independent verification unblocks the staged high-risk signals.
	for kind, id := range highRiskIDs {
		attest(t, store, id, "att-"+kind, now)
	}
	remaining, err := store.Deliver("worker", 100, now)
	if err != nil {
		t.Fatalf("deliver after verification: %v", err)
	}
	if len(remaining) != 3 {
		t.Fatalf("worker received %d verified deliveries, want 3", len(remaining))
	}
	for _, delivery := range remaining {
		if err := store.Ack("worker", delivery.EventID, now); err != nil {
			t.Fatalf("ack %s: %v", delivery.EventID, err)
		}
	}
	summary, err = store.Summary(now)
	if err != nil {
		t.Fatalf("summary: %v", err)
	}
	if summary.Pending != 0 || summary.PendingVerification != 0 || summary.Verified != 3 {
		t.Fatalf("summary = %+v, want no pending and 3 verified", summary)
	}
}

func isHighRiskKind(kind Kind) bool {
	switch kind {
	case LeaseAcquired, LeaseRevoked, ReleaseAuthorized:
		return true
	}
	return false
}

func TestHighRiskRequiresAuthorizationThenIndependentAttestation(t *testing.T) {
	store := newTestStore(t)
	now := time.Now().UTC()
	env, err := buildSignal("sig-high-1", LeaseRevoked, 1, now)
	if err != nil {
		t.Fatalf("build: %v", err)
	}

	// Default policy denies the source at ingress.
	if err := store.SetSignalPolicy(nervous.DefaultSignalPolicy()); err != nil {
		t.Fatalf("reset policy: %v", err)
	}
	if _, err := store.Publish(env, now); !errors.Is(err, nervous.ErrUnauthorizedSignalSource) {
		t.Fatalf("publish with default policy = %v, want ErrUnauthorizedSignalSource", err)
	}

	policy := DefaultPolicy()
	policy.AuthorizedSources["signal-authority"] = true
	if err := store.SetSignalPolicy(nervousPolicy(policy)); err != nil {
		t.Fatalf("set policy: %v", err)
	}
	if _, err := store.Publish(env, now); err != nil {
		t.Fatalf("publish authorized high-risk: %v", err)
	}
	// Staged, but not trusted or deliverable without independent evidence.
	if err := Validate(store, env, policy); !errors.Is(err, ErrAttestationRequired) {
		t.Fatalf("validate without attestation = %v, want ErrAttestationRequired", err)
	}
	publicBefore, err := store.ObservePublic(now, nervous.DefaultFreshness)
	if err != nil {
		t.Fatalf("public observe: %v", err)
	}
	for _, observation := range publicBefore.Observations {
		if observation.Topic == env.Topic {
			t.Fatalf("unverified high-risk signal exposed publicly: %s", observation.ID)
		}
	}
	operatorObservations, _, err := store.Observe(now, nervous.DefaultFreshness)
	if err != nil {
		t.Fatalf("operator observe: %v", err)
	}
	for _, observation := range operatorObservations {
		if observation.ID == env.ID && observation.VerificationState != nervous.EvidencePending {
			t.Fatalf("staged verification state = %q, want pending", observation.VerificationState)
		}
	}
	attest(t, store, env.ID, "att-high-1", now)
	if err := Validate(store, env, policy); err != nil {
		t.Fatalf("validated attested high-risk signal: %v", err)
	}
	publicAfter, err := store.ObservePublic(now.Add(time.Minute), nervous.DefaultFreshness)
	if err != nil {
		t.Fatalf("public observe after attestation: %v", err)
	}
	publicFound := false
	for _, observation := range publicAfter.Observations {
		if observation.Topic == env.Topic && observation.VerificationState == nervous.EvidenceVerified {
			publicFound = true
		}
	}
	if !publicFound {
		t.Fatalf("verified high-risk signal missing from public projection")
	}
	observations, _, err := store.Observe(now.Add(time.Minute), nervous.DefaultFreshness)
	if err != nil {
		t.Fatalf("observe: %v", err)
	}
	for _, observation := range observations {
		if observation.ID == env.ID {
			if observation.VerificationState != nervous.EvidenceVerified {
				t.Fatalf("verification state = %q, want verified", observation.VerificationState)
			}
		}
	}
}

func TestProducerAttestationAloneIsNotIndependent(t *testing.T) {
	store := newTestStore(t)
	now := time.Now().UTC()
	env := publishSignal(t, store, "sig-high-2", LeaseRevoked, 1, now)
	policy := DefaultPolicy()
	policy.AuthorizedSources["signal-authority"] = true

	// The producer lacks the verification capability and cannot self-attest.
	if _, err := store.RecordAttestation(nervous.AttestationInput{
		ID:            "att-producer",
		EventID:       env.ID,
		VerifierNode:  "signal-authority",
		VerifierKeyID: stringsRepeat("a", 64),
		Method:        "digest-sha256",
		EventDigest:   mustDigest(t, store, env.ID),
		ObservedAt:    now,
	}, now); err == nil {
		t.Fatalf("store accepted a producer self-attestation")
	}
	if err := Validate(store, env, policy); !errors.Is(err, ErrAttestationRequired) {
		t.Fatalf("producer-only attestation accepted = %v, want ErrAttestationRequired", err)
	}
}

func nervousPolicy(policy Policy) nervous.SignalPolicy {
	require := map[string]bool{}
	for kind, required := range policy.RequireAttestation {
		require[string(kind)] = required
	}
	return nervous.SignalPolicy{AuthorizedSources: policy.AuthorizedSources, RequireAttestation: require}
}

func mustDigest(t *testing.T, store *nervous.Store, eventID string) string {
	t.Helper()
	digest, err := store.EventDigest(eventID)
	if err != nil {
		t.Fatalf("digest: %v", err)
	}
	return digest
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
	if err := store.RegisterNode(nervous.Node{ID: "scoped-worker", KeyID: stringsRepeat("d", 64), Capabilities: []nervous.Capability{{Name: "compute", Version: "1.0.0"}}}, now); err != nil {
		t.Fatalf("register scoped worker: %v", err)
	}
	if _, err := store.Subscribe(nervous.Subscription{
		ID:           "scoped-worker",
		MaxPending:   10,
		MaxAttempts:  2,
		Topics:       []string{"signals.repository.*"},
		Visibilities: []nervous.Visibility{nervous.VisibilityPublic},
	}, now); err != nil {
		t.Fatalf("subscribe scoped worker: %v", err)
	}
	repository := publishSignal(t, store, "sig-scope-repo", RepositoryChanged, 1, now)
	available := publishSignal(t, store, "sig-scope-available", NodeAvailable, 2, now)
	deliveries, err := store.Deliver("scoped-worker", 10, now)
	if err != nil {
		t.Fatalf("deliver scoped: %v", err)
	}
	if len(deliveries) != 1 || deliveries[0].EventID != repository.ID {
		t.Fatalf("scoped worker received %+v, want only the repository signal (available=%s)", deliveries, available.ID)
	}
}

func TestSignalPolicyAndEvidencePersistAcrossReopen(t *testing.T) {
	store, dir := openSignalStore(t)
	now := time.Now().UTC()
	policy := DefaultPolicy()
	policy.AuthorizedSources["signal-authority"] = true
	if err := store.SetSignalPolicy(nervousPolicy(policy)); err != nil {
		t.Fatalf("set policy: %v", err)
	}
	env := publishSignal(t, store, "sig-reload-1", LeaseRevoked, 1, now)
	attest(t, store, env.ID, "att-reload-1", now)
	if err := store.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}
	reopened, err := nervous.Open(dir)
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	t.Cleanup(func() { _ = reopened.Close() })
	// The durable policy still authorizes the source without reconfiguration.
	second := publishSignal(t, reopened, "sig-reload-2", LeaseRevoked, 2, now)
	if second.ID != "sig-reload-2" {
		t.Fatalf("second high-risk publish failed or returned wrong ID")
	}
	// Evidence and verification state survived the reopen.
	observations, _, err := reopened.Observe(now.Add(time.Minute), nervous.DefaultFreshness)
	if err != nil {
		t.Fatalf("observe: %v", err)
	}
	verified := false
	for _, observation := range observations {
		if observation.ID == env.ID && observation.VerificationState == nervous.EvidenceVerified {
			verified = true
		}
	}
	if !verified {
		t.Fatalf("verified evidence state did not persist across reopen")
	}
	deliveries, err := reopened.Deliver("worker", 10, now)
	if err != nil {
		t.Fatalf("deliver after reopen: %v", err)
	}
	found := false
	for _, delivery := range deliveries {
		if delivery.EventID == env.ID {
			found = true
		}
	}
	if !found {
		t.Fatalf("verified delivery did not unblock after reopen")
	}
	_ = second
}

func TestSignalPolicyRequiresExplicitAuthorizedSources(t *testing.T) {
	store, err := nervous.Open(t.TempDir())
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })
	now := time.Now().UTC()
	if err := store.RegisterNode(nervous.Node{ID: "signal-authority", KeyID: stringsRepeat("a", 64), Capabilities: []nervous.Capability{{Name: "signals", Version: "1.0.0"}}}, now); err != nil {
		t.Fatalf("register authority: %v", err)
	}
	env, err := buildSignal("sig-auth-1", ReleaseAuthorized, 1, now)
	if err != nil {
		t.Fatalf("build: %v", err)
	}
	// Default policy has no authorized sources; high-risk publication fails closed.
	if _, err := store.Publish(env, now); !errors.Is(err, nervous.ErrUnauthorizedSignalSource) {
		t.Fatalf("publish with default policy = %v, want ErrUnauthorizedSignalSource", err)
	}
}
