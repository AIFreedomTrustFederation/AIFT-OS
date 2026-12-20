package nervous

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"encoding/hex"
	"errors"
	"testing"
	"time"
)

func generateTestKey(t *testing.T) (*ecdsa.PrivateKey, []byte, string) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("generate key: %v", err)
	}
	der, err := x509.MarshalPKIXPublicKey(&key.PublicKey)
	if err != nil {
		t.Fatalf("marshal key: %v", err)
	}
	sum := sha256.Sum256(der)
	return key, der, hex.EncodeToString(sum[:])
}

func signTestDigest(t *testing.T, key *ecdsa.PrivateKey, digest string) []byte {
	t.Helper()
	raw, err := hex.DecodeString(digest)
	if err != nil {
		t.Fatalf("decode digest: %v", err)
	}
	signature, err := ecdsa.SignASN1(rand.Reader, key, raw)
	if err != nil {
		t.Fatalf("sign digest: %v", err)
	}
	return signature
}

func TestAttestationProofRequiresPossession(t *testing.T) {
	store, err := Open(t.TempDir())
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })
	now := time.Now().UTC()

	producerKey, producerDER, producerKeyID := generateTestKey(t)
	verifierKey, verifierDER, verifierKeyID := generateTestKey(t)
	register := func(id, keyID string, capabilities ...Capability) {
		t.Helper()
		if err := store.RegisterNode(Node{ID: id, KeyID: keyID, Capabilities: capabilities}, now); err != nil {
			t.Fatalf("register %s: %v", id, err)
		}
	}
	register("producer", producerKeyID, Capability{Name: "compute", Version: "1.0.0"}, Capability{Name: "verification", Version: "1.0.0"})
	register("verifier", verifierKeyID, Capability{Name: "verification", Version: "1.0.0"})

	envelope := testEnvelope("proof-1", "producer", 1, `{}`)
	envelope.Visibility = VisibilityPublic
	stored := mustPublish(t, store, envelope, now)
	digest, err := store.EventDigest(stored.ID)
	if err != nil {
		t.Fatalf("digest: %v", err)
	}
	if _, err := store.RecordAttestation(AttestationInput{ID: "att-missing", EventID: stored.ID, VerifierNode: "verifier", VerifierKeyID: verifierKeyID, Method: attestationMethodDigest, EventDigest: digest, ObservedAt: now}, now); !errors.Is(err, ErrAttestationInvalid) {
		t.Fatalf("missing proof = %v, want ErrAttestationInvalid", err)
	}
	wrongSignature := signTestDigest(t, producerKey, digest)
	if _, err := store.RecordAttestation(AttestationInput{
		ID: "att-wrong", EventID: stored.ID, VerifierNode: "verifier", VerifierKeyID: verifierKeyID,
		Method: attestationMethodDigest, EventDigest: digest, PublicKey: verifierDER, Signature: wrongSignature, ObservedAt: now,
	}, now); !errors.Is(err, ErrAttestationInvalid) {
		t.Fatalf("wrong signature = %v, want ErrAttestationInvalid", err)
	}
	wrongKeyID := AttestationInput{
		ID: "att-key", EventID: stored.ID, VerifierNode: "verifier", VerifierKeyID: producerKeyID,
		Method: attestationMethodDigest, EventDigest: digest, PublicKey: verifierDER, Signature: signTestDigest(t, verifierKey, digest), ObservedAt: now,
	}
	if _, err := store.RecordAttestation(wrongKeyID, now); !errors.Is(err, ErrVerifierInvalid) {
		t.Fatalf("key id mismatch = %v, want ErrVerifierInvalid", err)
	}
	correct := AttestationInput{
		ID: "att-ok", EventID: stored.ID, VerifierNode: "verifier", VerifierKeyID: verifierKeyID,
		Method: attestationMethodDigest, EventDigest: digest, PublicKey: verifierDER,
		Signature: signTestDigest(t, verifierKey, digest), ObservedAt: now,
	}
	if _, err := store.RecordAttestation(correct, now); err != nil {
		t.Fatalf("correct proof: %v", err)
	}
	// A producer with the verification capability still cannot self-attest.
	self := AttestationInput{
		ID: "att-self", EventID: stored.ID, VerifierNode: "producer", VerifierKeyID: producerKeyID,
		Method: attestationMethodDigest, EventDigest: digest, PublicKey: producerDER,
		Signature: signTestDigest(t, producerKey, digest), ObservedAt: now,
	}
	if _, err := store.RecordAttestation(self, now); !errors.Is(err, ErrSelfAttestation) {
		t.Fatalf("self-attestation = %v, want ErrSelfAttestation", err)
	}
}
