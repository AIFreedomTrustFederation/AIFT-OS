package nervous

import (
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"time"
)

const (
	EvidenceNotRequired = "not_required"
	EvidencePending     = "pending_verification"
	EvidenceVerified    = "verified"
	EvidenceRejected    = "rejected"
	signalPolicySchema  = "aift.nervous.signal_policy.v1"
	evidenceLogSchema   = "aift.nervous.evidence.v1"
)

// highRiskSignalKinds are signals that change authority or release state. They
// require an authorized source at ingress and an independent attestation before
// they are deliverable or publicly represented as verified.
var highRiskSignalKinds = map[string]bool{
	"lease.acquired":     true,
	"lease.revoked":      true,
	"release.authorized": true,
}

// SignalPolicy is the durable ingress policy for signals. AuthorizedSources is
// an allowlist; RequireAttestation must include every high-risk kind (the
// normalized policy enforces this fail closed).
type SignalPolicy struct {
	AuthorizedSources  map[string]bool `json:"authorized_sources,omitempty"`
	RequireAttestation map[string]bool `json:"require_attestation,omitempty"`
}

type signalPolicyFile struct {
	Schema string       `json:"schema"`
	Policy SignalPolicy `json:"policy"`
}

type evidenceRecord struct {
	Schema        string    `json:"schema"`
	EventID       string    `json:"event_id"`
	State         string    `json:"state"`
	AttestationID string    `json:"attestation_id,omitempty"`
	Reason        string    `json:"reason,omitempty"`
	UpdatedAt     time.Time `json:"updated_at"`
}

// DefaultSignalPolicy denies all sources and requires independent attestation
// for high-risk signals.
func DefaultSignalPolicy() SignalPolicy {
	policy := SignalPolicy{
		AuthorizedSources:  map[string]bool{},
		RequireAttestation: map[string]bool{},
	}
	for kind := range highRiskSignalKinds {
		policy.RequireAttestation[kind] = true
	}
	return policy
}

func (p SignalPolicy) normalized() SignalPolicy {
	if p.AuthorizedSources == nil {
		p.AuthorizedSources = map[string]bool{}
	}
	if p.RequireAttestation == nil {
		p.RequireAttestation = map[string]bool{}
	}
	// Fail closed: high-risk kinds are never exempt from attestation unless a
	// caller explicitly sets false, which this policy representation does not
	// permit. This keeps an omitted map from silently weakening the boundary.
	for kind := range highRiskSignalKinds {
		p.RequireAttestation[kind] = true
	}
	return p
}

func isHighRiskSignal(e *Envelope) bool {
	return e.Contract == "aift.signal.v1" &&
		strings.HasPrefix(e.Topic, "signals.") &&
		highRiskSignalKinds[e.Kind]
}

func (s *Store) SignalPolicy() SignalPolicy {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.signalPolicy.normalized()
}

// SetSignalPolicy durably replaces the ingress policy. It fails closed on
// write errors and takes the exclusive store lock.
func (s *Store) SetSignalPolicy(policy SignalPolicy) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	policy = policy.normalized()
	s.signalPolicy = policy
	return s.writeJSON(s.path("signal-policy.json"), signalPolicyFile{Schema: signalPolicySchema, Policy: policy})
}

func (s *Store) loadSignalPolicy() error {
	data, err := os.ReadFile(s.path("signal-policy.json"))
	if err != nil {
		if os.IsNotExist(err) {
			s.signalPolicy = DefaultSignalPolicy()
			return nil
		}
		return err
	}
	var file signalPolicyFile
	if err := json.Unmarshal(data, &file); err != nil {
		return fmt.Errorf("nervous: parse signal policy: %w", err)
	}
	s.signalPolicy = file.Policy.normalized()
	return nil
}

// authorizeSignal enforces the high-risk source allowlist at ingress. It does
// not require the attestation yet: high-risk signals may be durably staged as
// pending, but they receive no deliveries until verified.
func (s *Store) authorizeSignal(e Envelope, policy SignalPolicy) error {
	if !isHighRiskSignal(&e) {
		return nil
	}
	if policy.AuthorizedSources == nil || !policy.AuthorizedSources[e.Source] {
		return ErrUnauthorizedSignalSource
	}
	return nil
}

func (s *Store) evidenceStateLocked(e *Envelope) string {
	if e.EvidenceState != "" {
		return e.EvidenceState
	}
	if isHighRiskSignal(e) {
		return EvidencePending
	}
	return EvidenceNotRequired
}

// applyEvidenceLocked records a state transition durably and, for verified
// high-risk signals, releases blocked deliveries when subscriber capacity is
// available. Callers must hold s.mu.
func (s *Store) applyEvidenceLocked(e *Envelope, attestationID, state string, now time.Time, reason string) error {
	e.EvidenceState = state
	e.AttestationID = attestationID
	e.EvidenceReason = reason
	if state == EvidenceVerified {
		e.VerifiedAt = now.UTC()
	} else {
		e.VerifiedAt = time.Time{}
	}
	record := evidenceRecord{
		Schema:        evidenceLogSchema,
		EventID:       e.ID,
		State:         state,
		AttestationID: attestationID,
		Reason:        reason,
		UpdatedAt:     now.UTC(),
	}
	if err := s.appendLine("evidence.jsonl", record); err != nil {
		return err
	}
	if state != EvidenceVerified {
		return nil
	}
	for key, delivery := range s.deliveries {
		if key.eventID != e.ID || delivery.State != stateBlocked {
			continue
		}
		sub := key.subscriber
		subscription, exists := s.subscriptions[sub]
		if !exists || s.pending[sub] >= subscription.MaxPending {
			continue
		}
		updated := *delivery
		updated.State = statePending
		updated.UpdatedAt = now.UTC()
		if err := s.appendLine("deliveries.jsonl", updated); err != nil {
			return err
		}
		s.deliveries[key] = &updated
		s.pending[sub]++
		s.blocked[sub]--
	}
	return nil
}

// RejectEvidence durably marks an event's evidence as rejected. Its deliveries
// remain blocked and are not actionable.
func (s *Store) RejectEvidence(eventID, reason, actor string, now time.Time) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	e, exists := s.events[eventID]
	if !exists {
		return ErrUnknownEvent
	}
	if reason == "" {
		reason = "evidence rejected"
	}
	if actor == "" {
		actor = "unauthorized"
	}
	return s.applyEvidenceLocked(e, "", EvidenceRejected, now, reason+":"+actor)
}

// loadEvidence replays durable evidence transitions and reconciles delivery
// states. Callers must hold s.mu.
func (s *Store) loadEvidence() error {
	return s.replayLog("evidence.jsonl", func(raw []byte) error {
		var record evidenceRecord
		if err := json.Unmarshal(raw, &record); err != nil {
			return err
		}
		e, exists := s.events[record.EventID]
		if !exists {
			return nil
		}
		switch record.State {
		case EvidenceVerified, EvidenceRejected, EvidencePending:
		default:
			return fmt.Errorf("nervous: unknown evidence state %q", record.State)
		}
		e.EvidenceState = record.State
		e.AttestationID = record.AttestationID
		e.EvidenceReason = record.Reason
		e.VerifiedAt = record.UpdatedAt
		if record.State == EvidenceVerified {
			for key, delivery := range s.deliveries {
				if key.eventID != e.ID || delivery.State != stateBlocked {
					continue
				}
				sub := key.subscriber
				subscription, exists := s.subscriptions[sub]
				if !exists || s.pending[sub] >= subscription.MaxPending {
					continue
				}
				delivery.State = statePending
				delivery.UpdatedAt = record.UpdatedAt
				s.pending[sub]++
				s.blocked[sub]--
			}
		}
		return nil
	})
}

// reconcileUnverifiedHighRisk blocks deliveries for high-risk signals that
// have no verified evidence transition. Callers must hold s.mu.
func (s *Store) reconcileUnverifiedHighRisk() {
	for _, e := range s.events {
		if !isHighRiskSignal(e) || s.evidenceStateLocked(e) == EvidenceVerified {
			continue
		}
		for key, delivery := range s.deliveries {
			if key.eventID != e.ID || delivery.State != statePending {
				continue
			}
			delivery.State = stateBlocked
			s.pending[key.subscriber]--
			s.blocked[key.subscriber]++
		}
	}
}
