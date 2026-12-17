// Package signals defines the versioned native Federation signal contracts
// described by V56 section 3. Signals are events: they do not grant execution
// authority. Lease and release authorization remains with Monolithic0de/ULP-001
// and the release process respectively.
package signals

import (
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/AIFreedomTrustFederation/AIFT-OS/internal/nervous"
)

// Kind is a signal kind. The topic is "signals.<kind>" and the contract is
// aift.signal.v1.
type Kind string

const (
	NodeEnrolled             Kind = "node.enrolled"
	NodeAvailable            Kind = "node.available"
	CapabilitiesRegistered   Kind = "capabilities.registered"
	RepositoryChanged        Kind = "repository.changed"
	ObjectiveDefined         Kind = "objective.defined"
	LeaseAcquired            Kind = "lease.acquired"
	LeaseRenewed             Kind = "lease.renewed"
	LeaseExpired             Kind = "lease.expired"
	LeaseRevoked             Kind = "lease.revoked"
	ExecutionStarted         Kind = "execution.started"
	ExecutionInterrupted     Kind = "execution.interrupted"
	ExecutionCompleted       Kind = "execution.completed"
	TestingVerified          Kind = "testing.verified"
	ArchitectureSynchronized Kind = "architecture.synchronized"
	ServiceDegraded          Kind = "service.degraded"
	ServiceRestored          Kind = "service.restored"
	ReleaseAuthorized        Kind = "release.authorized"
)

const Contract = "aift.signal.v1"

var (
	ErrUnknownKind         = errors.New("signals: unknown kind")
	ErrUnauthorizedSource  = errors.New("signals: source not authorized")
	ErrAttestationRequired = errors.New("signals: independent attestation required")
)

var allKinds = []Kind{
	NodeEnrolled,
	NodeAvailable,
	CapabilitiesRegistered,
	RepositoryChanged,
	ObjectiveDefined,
	LeaseAcquired,
	LeaseRenewed,
	LeaseExpired,
	LeaseRevoked,
	ExecutionStarted,
	ExecutionInterrupted,
	ExecutionCompleted,
	TestingVerified,
	ArchitectureSynchronized,
	ServiceDegraded,
	ServiceRestored,
	ReleaseAuthorized,
}

var kindSet = func() map[Kind]bool {
	set := make(map[Kind]bool, len(allKinds))
	for _, kind := range allKinds {
		set[kind] = true
	}
	return set
}()

// highRisk are signals that change authority or release state. They require an
// authorized source and an independent attestation by a different verifier.
var highRisk = map[Kind]bool{
	LeaseAcquired:     true,
	LeaseRevoked:      true,
	ReleaseAuthorized: true,
}

// Policy authorizes signal sources and independently attested high-risk
// signals. Use DefaultPolicy rather than a zero Policy: a zero Policy authorizes
// no one and requires no attestations.
type Policy struct {
	AuthorizedSources  map[string]bool
	RequireAttestation map[Kind]bool
}

// DefaultPolicy returns a policy with no authorized sources and attestations
// required for high-risk signals. Operators add authorized sources explicitly.
func DefaultPolicy() Policy {
	policy := Policy{
		AuthorizedSources:  map[string]bool{},
		RequireAttestation: map[Kind]bool{},
	}
	for kind := range highRisk {
		policy.RequireAttestation[kind] = true
	}
	return policy
}

// AllKinds returns the signal kinds in a stable order.
func AllKinds() []Kind { return append([]Kind(nil), allKinds...) }

// Valid reports whether kind is a known signal kind.
func (k Kind) Valid() bool { return kindSet[k] }

// Topic returns the event topic for the signal.
func (k Kind) Topic() string { return "signals." + string(k) }

// Build constructs a signal envelope. It does not validate against a store;
// call Validate with the target store before publishing.
func Build(id string, kind Kind, source string, seq uint64, visibility nervous.Visibility, classification nervous.Classification, payload any, now time.Time) (nervous.Envelope, error) {
	if !kind.Valid() {
		return nervous.Envelope{}, fmt.Errorf("signals: unknown kind %q", kind)
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		return nervous.Envelope{}, fmt.Errorf("signals: marshal payload: %w", err)
	}
	if raw == nil {
		raw = json.RawMessage("{}")
	}
	return nervous.Envelope{
		ID:              id,
		Schema:          nervous.EventSchema,
		Topic:           kind.Topic(),
		Kind:            string(kind),
		Source:          source,
		SourceSeq:       seq,
		Contract:        Contract,
		ContractVersion: 1,
		Classification:  classification,
		Visibility:      visibility,
		OccurredAt:      now.UTC(),
		Payload:         raw,
	}, nil
}

// Validate checks a signal envelope against the store and policy: known kind,
// consistent topic/contract, authorized source for high-risk signals, and an
// independent attestation (different verifier, matching content digest) when
// required. A producer-declared classification alone never satisfies the
// attestation requirement.
func Validate(store *nervous.Store, e nervous.Envelope, p Policy) error {
	kind := Kind(e.Kind)
	if !kind.Valid() {
		return fmt.Errorf("%w: %q", ErrUnknownKind, e.Kind)
	}
	if e.Topic != kind.Topic() || e.Contract != Contract || e.ContractVersion != 1 {
		return fmt.Errorf("signals: envelope %s/%s/%d does not match contract %s", e.Topic, e.Kind, e.ContractVersion, Contract)
	}
	if highRisk[kind] {
		// Fail closed on nil policy maps: a zero Policy authorizes nobody and
		// does not opt out of attestation.
		if p.AuthorizedSources == nil || !p.AuthorizedSources[e.Source] {
			return fmt.Errorf("%w: %q for %s", ErrUnauthorizedSource, e.Source, kind)
		}
		if p.RequireAttestation == nil || !p.RequireAttestation[kind] {
			return fmt.Errorf("%w: %s requires an explicit attestation policy", ErrAttestationRequired, kind)
		}
		attestations, err := store.Attestations(e.ID)
		if err != nil {
			return err
		}
		digest, err := store.EventDigest(e.ID)
		if err != nil {
			return err
		}
		independent := false
		for _, attestation := range attestations {
			if attestation.VerifierNode != "" && attestation.VerifierNode != e.Source &&
				attestation.VerifierKeyID != "" && attestation.EventDigest == digest {
				independent = true
				break
			}
		}
		if !independent {
			return fmt.Errorf("%w: %s requires an independent attestation (producer-declared evidence is insufficient)", ErrAttestationRequired, kind)
		}
	}
	return nil
}
