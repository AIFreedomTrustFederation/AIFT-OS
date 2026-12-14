package nervous

import (
	"crypto/sha256"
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
		ObservedAt:    input.ObservedAt.UTC(),
		Note:          input.Note,
	}
	if err := s.appendLine("attestations.jsonl", *attestation); err != nil {
		return nil, err
	}
	s.attestations[attestation.ID] = attestation
	s.attestationsByEvent[attestation.EventID] = append(s.attestationsByEvent[attestation.EventID], attestation.ID)
	return attestation, nil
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
