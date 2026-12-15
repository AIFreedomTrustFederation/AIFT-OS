package nervous

import (
	"crypto/ecdsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"sort"
	"time"
)

const attestationMethodDigest = "digest-sha256"

// eventContentDigest binds an attestation to the event's identity content.
// Broker receipt time and producer clocks are excluded so a retry with a new
// timestamp does not invalidate independent verification; routing targets are
// also excluded because they are infrastructure metadata.
func eventContentDigest(e *Envelope) string {
	copyEnvelope := *e
	copyEnvelope.ReceivedAt = time.Time{}
	copyEnvelope.OccurredAt = time.Time{}
	copyEnvelope.Subscribers = nil
	// Verification metadata is not event content: recording an attestation
	// must not change the digest that later attestations are bound to.
	copyEnvelope.EvidenceState = ""
	copyEnvelope.VerifiedAt = time.Time{}
	copyEnvelope.AttestationID = ""
	copyEnvelope.EvidenceReason = ""
	data, err := json.Marshal(copyEnvelope)
	if err != nil {
		return ""
	}
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

// RecordAttestation stores an independent verifier's attestation bound to an
// event digest. The verifier must be an active node with the verification
// capability and the matching key id; a digest mismatch is rejected rather
// than recorded. A producer-declared "verified" classification never creates
// attestation evidence by itself.
func (s *Store) RecordAttestation(input AttestationInput, now time.Time) (*Attestation, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	if input.ID == "" || !idRE.MatchString(input.ID) {
		return nil, ErrAttestationInvalid
	}
	if input.Method != attestationMethodDigest {
		return nil, fmt.Errorf("%w: unsupported method %q", ErrAttestationInvalid, input.Method)
	}
	if !digestRE.MatchString(input.EventDigest) {
		return nil, fmt.Errorf("%w: digest must be 64 lowercase hex characters", ErrAttestationInvalid)
	}
	if _, exists := s.attestations[input.ID]; exists {
		return nil, ErrAttestationExists
	}
	event, exists := s.events[input.EventID]
	if !exists {
		return nil, ErrUnknownEvent
	}
	verifier, exists := s.nodes[input.VerifierNode]
	if !exists {
		return nil, ErrVerifierInvalid
	}
	if verifier.Status != "active" {
		return nil, fmt.Errorf("%w: verifier is revoked", ErrVerifierInvalid)
	}
	if verifier.KeyID != input.VerifierKeyID {
		return nil, fmt.Errorf("%w: verifier key id does not match the enrolled node", ErrVerifierInvalid)
	}
	hasVerification := false
	for _, capability := range verifier.Capabilities {
		if capability.Name == "verification" {
			hasVerification = true
			break
		}
	}
	if !hasVerification {
		return nil, fmt.Errorf("%w: verifier lacks the verification capability", ErrVerifierInvalid)
	}
	if got := eventContentDigest(event); got != input.EventDigest {
		return nil, fmt.Errorf("%w: got %s, want %s", ErrDigestMismatch, got, input.EventDigest)
	}
	// Bind the attestation to proof of the verifier's private key and reject
	// producer self-attestation explicitly. A key fingerprint alone is not
	// possession proof. The hook is test-only and nil in production, so the
	// production path always requires an embedded key pair and signature.
	if input.PublicKey == nil || input.Signature == nil {
		if s.attestationSignHook != nil {
			var err error
			input, err = s.attestationSignHook(input)
			if err != nil {
				return nil, err
			}
		}
	}
	if input.VerifierNode == event.Source {
		return nil, ErrSelfAttestation
	}
	if err := verifyAttestationProof(input); err != nil {
		return nil, err
	}
	for _, existingID := range s.attestationsByEvent[event.ID] {
		existing := s.attestations[existingID]
		if existing.VerifierNode == input.VerifierNode {
			if existing.EventDigest == input.EventDigest {
				return existing, nil
			}
			return nil, ErrDigestMismatch
		}
	}

	attestation := &Attestation{
		ID:            input.ID,
		EventID:       input.EventID,
		VerifierNode:  input.VerifierNode,
		VerifierKeyID: input.VerifierKeyID,
		Method:        input.Method,
		EventDigest:   input.EventDigest,
		PublicKey:     input.PublicKey,
		Signature:     input.Signature,
		ObservedAt:    input.ObservedAt.UTC(),
		Note:          input.Note,
	}
	if err := s.appendLine("attestations.jsonl", *attestation); err != nil {
		return nil, err
	}
	s.attestations[attestation.ID] = attestation
	s.attestationsByEvent[attestation.EventID] = append(s.attestationsByEvent[attestation.EventID], attestation.ID)
	if err := s.applyEvidenceLocked(event, attestation.ID, EvidenceVerified, now, "independent-attestation"); err != nil {
		return nil, err
	}
	return attestation, nil
}

// verifyAttestationProof checks that the attestation carries the verifier's
// public key, that the key fingerprint matches the enrolled KeyID, and that
// the signature validates over the exact event content digest.
func verifyAttestationProof(input AttestationInput) error {
	if len(input.PublicKey) == 0 || len(input.Signature) == 0 {
		return fmt.Errorf("%w: public key and signature are required", ErrAttestationInvalid)
	}
	parsed, err := x509.ParsePKIXPublicKey(input.PublicKey)
	if err != nil {
		return fmt.Errorf("%w: parse public key: %w", ErrAttestationInvalid, err)
	}
	key, ok := parsed.(*ecdsa.PublicKey)
	if !ok {
		return fmt.Errorf("%w: attestation key is not ECDSA", ErrAttestationInvalid)
	}
	digest, err := hex.DecodeString(input.EventDigest)
	if err != nil || len(digest) != sha256.Size {
		return fmt.Errorf("%w: digest must be 32 bytes", ErrAttestationInvalid)
	}
	if !ecdsa.VerifyASN1(key, digest, input.Signature) {
		return fmt.Errorf("%w: signature does not match event digest", ErrAttestationInvalid)
	}
	sum := sha256.Sum256(input.PublicKey)
	if hex.EncodeToString(sum[:]) != input.VerifierKeyID {
		return fmt.Errorf("%w: public key fingerprint does not match enrolled key id", ErrVerifierInvalid)
	}
	return nil
}

// Attestations returns the independent attestations recorded for an event,
// sorted by attestation ID. It is read-only and does not imply producer trust.
func (s *Store) Attestations(eventID string) ([]Attestation, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	ids := s.attestationsByEvent[eventID]
	out := make([]Attestation, 0, len(ids))
	for _, id := range ids {
		if attestation, ok := s.attestations[id]; ok {
			out = append(out, *attestation)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out, nil
}

// EventDigest returns the content digest for an existing event, for verifier
// tooling that must attest without changing the event.
func (s *Store) EventDigest(eventID string) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	event, exists := s.events[eventID]
	if !exists {
		return "", ErrUnknownEvent
	}
	return eventContentDigest(event), nil
}
