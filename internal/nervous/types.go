// Package nervous implements the Federation Nervous System's durable event
// core: versioned envelopes, per-source ordering, scoped delivery, retries,
// dead letters, checkpoints, independent evidence attestations, backup and
// integrity verification, and sanitized projections.
//
// Scope: this is a durable single-host log with an explicit intake contract
// and exclusive process ownership. It is not a network transport, a consensus
// protocol or an execution authorization system; those remain separate native
// components. Transport authentication and cross-node delivery are added by
// the native transport increment on top of this core.
package nervous

import (
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"time"
)

const (
	// Schema is the persistence schema for this package.
	Schema = "aift.federation.nervous.v1"

	// EventSchema is the event envelope contract version. Envelopes carrying a
	// different schema are rejected at intake rather than interpreted.
	EventSchema = "aift.federation.event.v1"

	// ObservationSchema is the operator projection schema.
	ObservationSchema = "aift.federation.nervous.observation.v1"

	// PublicObservationSchema is the sanitized public projection schema.
	PublicObservationSchema = "aift.federation.nervous.observation.public.v1"

	// DefaultMaxPending bounds one subscriber's queued work.
	DefaultMaxPending = 256

	// DefaultMaxAttempts bounds delivery attempts before dead-lettering.
	DefaultMaxAttempts = 5

	// MaxPayloadBytes bounds an event payload (256 KiB).
	MaxPayloadBytes = 256 << 10

	// MaxEnvelopeBytes bounds the encoded envelope including headers (512 KiB).
	MaxEnvelopeBytes = 512 << 10

	// DefaultFreshness is the observation staleness horizon (24h).
	DefaultFreshness = 24 * time.Hour

	minAttempts     = 1
	maxAttempts     = 100
	maxPendingLimit = 100000
	maxHeaders      = 64
	maxHeaderValue  = 512
)

// Visibility separates intentionally public information from organizational,
// workspace and private event metadata. A subscriber only receives events whose
// visibility is in its scopes; the public projection contains only public
// events and redacts identifiers by construction.
type Visibility string

const (
	VisibilityPublic       Visibility = "public"
	VisibilityOrganization Visibility = "organization"
	VisibilityWorkspace    Visibility = "workspace"
	VisibilityPrivate      Visibility = "private"
)

var visibilities = map[Visibility]bool{
	VisibilityPublic:       true,
	VisibilityOrganization: true,
	VisibilityWorkspace:    true,
	VisibilityPrivate:      true,
}

// Classification separates documented architecture, verified operation,
// proposals and simulations. It is a producer-declared statement about
// evidence, not independent proof; Attestation records establish independent
// verification.
type Classification string

const (
	ClassificationDocumented Classification = "documented"
	ClassificationVerified   Classification = "verified"
	ClassificationProposed   Classification = "proposed"
	ClassificationSimulated  Classification = "simulated"
	ClassificationPrivate    Classification = "private"
)

var classifications = map[Classification]bool{
	ClassificationDocumented: true,
	ClassificationVerified:   true,
	ClassificationProposed:   true,
	ClassificationSimulated:  true,
	ClassificationPrivate:    true,
}

const (
	// EvidenceIndependent means a verifier node recorded an attestation bound
	// to this event's content digest.
	EvidenceIndependent = "independent-attestation"
	// EvidenceProducerDeclared means the producer's classification is the
	// only evidence available.
	EvidenceProducerDeclared = "producer-declared"
)

// Envelope is one event in the Federation log. SourceSeq is authoritative for
// per-source ordering; OccurredAt is producer-clock metadata and is never used
// for ordering. ReceivedAt is stamped by the broker at intake.
type Envelope struct {
	ID              string         `json:"id"`
	Schema          string         `json:"schema"`
	Topic           string         `json:"topic"`
	Kind            string         `json:"kind"`
	Source          string         `json:"source"`
	SourceSeq       uint64         `json:"source_seq"`
	Subject         string         `json:"subject,omitempty"`
	CorrelationID   string         `json:"correlation_id,omitempty"`
	CausationID     string         `json:"causation_id,omitempty"`
	Contract        string         `json:"contract"`
	ContractVersion int            `json:"contract_version"`
	Classification  Classification `json:"classification"`
	Visibility      Visibility     `json:"visibility"`
	// EvidenceState is the durable verification state for this event:
	// not_required, pending_verification, verified or rejected. High-risk
	// signals are staged pending and remain undeliverable until an independent
	// attestation verifies them.
	EvidenceState  string            `json:"evidence_state,omitempty"`
	VerifiedAt     time.Time         `json:"verified_at,omitempty"`
	AttestationID  string            `json:"attestation_id,omitempty"`
	EvidenceReason string            `json:"evidence_reason,omitempty"`
	OccurredAt     time.Time         `json:"occurred_at"`
	ReceivedAt     time.Time         `json:"received_at"`
	Payload        json.RawMessage   `json:"payload,omitempty"`
	Headers        map[string]string `json:"headers,omitempty"`
	// Subscribers are the routing targets captured at intake. They are
	// infrastructure metadata, not event content, and are excluded from every
	// published projection.
	Subscribers []string `json:"subscribers,omitempty"`
}

type Capability struct {
	Name     string `json:"name"`
	Version  string `json:"version"`
	Contract string `json:"contract,omitempty"`
}

type Node struct {
	ID           string       `json:"id"`
	KeyID        string       `json:"key_id"`
	Capabilities []Capability `json:"capabilities"`
	Status       string       `json:"status"` // active | revoked
	RegisteredAt time.Time    `json:"registered_at"`
	RevokedAt    time.Time    `json:"revoked_at,omitempty"`
	Note         string       `json:"note,omitempty"`
	// H3 signed-trust state. All optional so pre-H3 registries load unchanged.
	PreviousKeyID    string    `json:"previous_key_id,omitempty"`
	PreviousKeyUntil time.Time `json:"previous_key_until,omitempty"`
	Endpoint         string    `json:"endpoint,omitempty"`
	AnnouncedAt      time.Time `json:"announced_at,omitempty"`
	IntroducedBy     []string  `json:"introduced_by,omitempty"`
	TrustUpdatedAt   time.Time `json:"trust_updated_at,omitempty"`
	LastStatementID  string    `json:"last_statement_id,omitempty"`
}

// Subscription is a bounded, scoped delivery target. Topics and Visibilities
// are allowlists: exact topics or trailing "prefix.*" patterns, and visibility
// values. Empty lists mean all (legacy/default scope) and should be treated as
// broad; new integrations should set explicit scopes.
type Subscription struct {
	ID           string       `json:"id"`
	MaxPending   int          `json:"max_pending"`
	MaxAttempts  int          `json:"max_attempts"`
	Topics       []string     `json:"topics,omitempty"`
	Visibilities []Visibility `json:"visibilities,omitempty"`
	CreatedAt    time.Time    `json:"created_at"`
}

type Delivery struct {
	Subscriber    string    `json:"subscriber"`
	EventID       string    `json:"event_id"`
	State         string    `json:"state"` // pending | acked | dead
	Attempts      int       `json:"attempts"`
	NextAttemptAt time.Time `json:"next_attempt_at"`
	LastError     string    `json:"last_error,omitempty"`
	UpdatedAt     time.Time `json:"updated_at"`
}

type deliveryKey struct {
	subscriber string
	eventID    string
}

type Checkpoint struct {
	Subscriber       string    `json:"subscriber"`
	LastAckedEventID string    `json:"last_acked_event_id,omitempty"`
	AckedCount       int       `json:"acked_count"`
	UpdatedAt        time.Time `json:"updated_at"`
}

// Attestation is an independent verifier's statement bound to an event's
// content digest. It is not a producer claim: RecordAttestation requires an
// active verifier node with the verification capability and a matching digest.
type Attestation struct {
	ID            string `json:"id"`
	EventID       string `json:"event_id"`
	VerifierNode  string `json:"verifier_node"`
	VerifierKeyID string `json:"verifier_key_id"`
	Method        string `json:"method"`
	EventDigest   string `json:"event_digest"`
	// PublicKey is the verifier's DER SubjectPublicKeyInfo and Signature is
	// the ECDSA SHA-256 signature over the event content digest. Both are
	// required so an attestation proves possession of the enrolled key.
	PublicKey  []byte    `json:"public_key"`
	Signature  []byte    `json:"signature"`
	ObservedAt time.Time `json:"observed_at"`
	Note       string    `json:"note,omitempty"`
}

type Observation struct {
	ID                string    `json:"id"`
	Schema            string    `json:"schema"`
	Topic             string    `json:"topic"`
	Kind              string    `json:"kind"`
	Source            string    `json:"source"`
	SourceSeq         uint64    `json:"source_seq"`
	Subject           string    `json:"subject,omitempty"`
	CorrelationID     string    `json:"correlation_id,omitempty"`
	Contract          string    `json:"contract"`
	ContractVersion   int       `json:"contract_version"`
	Classification    string    `json:"classification"`
	Visibility        string    `json:"visibility"`
	Evidence          string    `json:"evidence"`
	Attestations      int       `json:"attestations"`
	VerificationState string    `json:"verification_state"`
	VerifiedAt        time.Time `json:"verified_at,omitempty"`
	AttestationID     string    `json:"attestation_id,omitempty"`
	EvidenceReason    string    `json:"evidence_reason,omitempty"`
	OccurredAt        time.Time `json:"occurred_at"`
	ReceivedAt        time.Time `json:"received_at"`
	FreshnessSeconds  int64     `json:"freshness_seconds"`
	Stale             bool      `json:"stale"`
	// Payload and Headers are deliberately absent: the projection is read-only
	// and withholds event content by construction.
}

// PublicObservation is the sanitized public projection. It deliberately omits
// source identifiers, subjects and correlation IDs, and includes only
// intentionally public events.
type PublicObservation struct {
	ID                string    `json:"id"`
	Schema            string    `json:"schema"`
	Topic             string    `json:"topic"`
	Kind              string    `json:"kind"`
	Contract          string    `json:"contract"`
	ContractVersion   int       `json:"contract_version"`
	Classification    string    `json:"classification"`
	Evidence          string    `json:"evidence"`
	Attestations      int       `json:"attestations"`
	VerificationState string    `json:"verification_state"`
	OccurredAt        time.Time `json:"occurred_at"`
	ReceivedAt        time.Time `json:"received_at"`
	FreshnessSeconds  int64     `json:"freshness_seconds"`
	Stale             bool      `json:"stale"`
}

type PublicSummary struct {
	Schema              string         `json:"schema"`
	GeneratedAt         time.Time      `json:"generated_at"`
	Events              int            `json:"events"`
	Topics              map[string]int `json:"topics"`
	Classifications     map[string]int `json:"classifications"`
	Evidence            map[string]int `json:"evidence"`
	DeadLetters         int            `json:"dead_letters"`
	Pending             int            `json:"pending"`
	Blocked             int            `json:"blocked"`
	PendingVerification int            `json:"pending_verification"`
	Verified            int            `json:"verified"`
	Rejected            int            `json:"rejected"`
	OldestReceived      time.Time      `json:"oldest_received,omitempty"`
	NewestReceived      time.Time      `json:"newest_received,omitempty"`
}

type Summary struct {
	Schema              string         `json:"schema"`
	GeneratedAt         time.Time      `json:"generated_at"`
	Events              int            `json:"events"`
	Subscribers         int            `json:"subscribers"`
	Nodes               int            `json:"nodes"`
	ActiveNodes         int            `json:"active_nodes"`
	Topics              map[string]int `json:"topics"`
	Sources             map[string]int `json:"sources"`
	Classifications     map[string]int `json:"classifications"`
	ByVisibility        map[string]int `json:"by_visibility"`
	Evidence            map[string]int `json:"evidence"`
	DeadLetters         int            `json:"dead_letters"`
	Pending             int            `json:"pending"`
	Blocked             int            `json:"blocked"`
	PendingVerification int            `json:"pending_verification"`
	Verified            int            `json:"verified"`
	Rejected            int            `json:"rejected"`
	OldestReceived      time.Time      `json:"oldest_received,omitempty"`
	NewestReceived      time.Time      `json:"newest_received,omitempty"`
}

type RetentionPolicy struct {
	MaxAge    time.Duration `json:"max_age"`
	MaxEvents int           `json:"max_events"`
}

type RetentionReport struct {
	Schema          string          `json:"schema"`
	GeneratedAt     time.Time       `json:"generated_at"`
	Policy          RetentionPolicy `json:"policy"`
	Events          int             `json:"events"`
	OlderThanMaxAge int             `json:"older_than_max_age"`
	OverMaxEvents   int             `json:"over_max_events"`
	OldestReceived  time.Time       `json:"oldest_received,omitempty"`
	NewestReceived  time.Time       `json:"newest_received,omitempty"`
}

type VerifyReport struct {
	Schema      string    `json:"schema"`
	GeneratedAt time.Time `json:"generated_at"`
	Status      string    `json:"status"` // ok | failed
	Errors      []string  `json:"errors,omitempty"`
	Events      int       `json:"events"`
	Deliveries  int       `json:"deliveries"`
	Nodes       int       `json:"nodes"`
	Subscribers int       `json:"subscribers"`
}

type BackupManifest struct {
	Schema    string            `json:"schema"`
	CreatedAt time.Time         `json:"created_at"`
	SourceDir string            `json:"source_dir"`
	Files     map[string]string `json:"files"` // sha256 per file
	Counts    map[string]int    `json:"counts"`
}

type AttestationInput struct {
	ID            string
	EventID       string
	VerifierNode  string
	VerifierKeyID string
	Method        string
	EventDigest   string
	// PublicKey/Signature prove possession of the verifier's enrolled key.
	PublicKey  []byte
	Signature  []byte
	ObservedAt time.Time
	Note       string
}

var (
	ErrInvalidSignal             = errors.New("nervous: invalid signal envelope")
	ErrUnauthorizedSignalSource  = errors.New("nervous: signal source not authorized")
	ErrAttestationRequiredSignal = errors.New("nervous: independent attestation required")
	ErrSelfAttestation           = errors.New("nervous: producer self-attestation rejected")
	ErrDeliveryBlocked           = errors.New("nervous: delivery blocked pending verification")
	idRE                         = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:-]{0,127}$`)
	hostRE                       = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,119}$`)
	topicRE                      = regexp.MustCompile(`^[a-z0-9]+(\.[a-z0-9]+){1,5}$`)
	contractRE                   = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{2,127}$`)
	keyIDRE                      = regexp.MustCompile(`^[0-9a-f]{64}$`)
	digestRE                     = regexp.MustCompile(`^[0-9a-f]{64}$`)
	headerKeyRE                  = regexp.MustCompile(`^[a-z0-9][a-z0-9_.-]{0,63}$`)
	refRE                        = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:/@-]{0,199}$`)
	topicPatternRE               = regexp.MustCompile(`^[a-z0-9]+(\.[a-z0-9*]{0,63})*$`)
)

var (
	ErrInvalidEnvelope       = fmt.Errorf("nervous: invalid event envelope")
	ErrInvalidTopic          = fmt.Errorf("nervous: invalid topic")
	ErrInvalidKind           = fmt.Errorf("nervous: invalid kind")
	ErrInvalidContract       = fmt.Errorf("nervous: invalid contract")
	ErrInvalidID             = fmt.Errorf("nervous: invalid event id")
	ErrInvalidNode           = fmt.Errorf("nervous: invalid node")
	ErrInvalidKeyID          = fmt.Errorf("nervous: invalid key id (expected 64 lowercase hex characters)")
	ErrInvalidPayload        = fmt.Errorf("nervous: payload is not valid JSON")
	ErrPayloadTooLarge       = fmt.Errorf("nervous: payload exceeds maximum size")
	ErrEnvelopeTooLarge      = fmt.Errorf("nervous: encoded envelope exceeds maximum size")
	ErrInvalidClassification = fmt.Errorf("nervous: unknown classification")
	ErrInvalidVisibility     = fmt.Errorf("nervous: unknown visibility")
	ErrInvalidTopicPattern   = fmt.Errorf("nervous: invalid topic pattern")
	ErrNodeNotRegistered     = fmt.Errorf("nervous: node is not registered")
	ErrNodeRevoked           = fmt.Errorf("nervous: node is revoked")
	ErrSequenceGap           = fmt.Errorf("nervous: per-source sequence gap or replay")
	ErrIDConflict            = fmt.Errorf("nervous: event id already exists with different content")
	ErrDuplicateID           = fmt.Errorf("nervous: duplicate event id")
	ErrMailboxFull           = fmt.Errorf("nervous: subscriber mailbox is full")
	ErrUnknownSubscriber     = fmt.Errorf("nervous: unknown subscriber")
	ErrUnknownEvent          = fmt.Errorf("nervous: unknown event for subscriber")
	ErrInvalidState          = fmt.Errorf("nervous: invalid delivery state transition")
	ErrUnknownNode           = fmt.Errorf("nervous: unknown node")
	ErrInvalidCapability     = fmt.Errorf("nervous: invalid capability")
	ErrInvalidSubscription   = fmt.Errorf("nervous: invalid subscription")
	ErrStoreLocked           = fmt.Errorf("nervous: store is open by another process")
	ErrStoreClosed           = fmt.Errorf("nervous: store is closed")
	ErrAttestationInvalid    = fmt.Errorf("nervous: invalid attestation")
	ErrVerifierInvalid       = fmt.Errorf("nervous: verifier is not eligible")
	ErrDigestMismatch        = fmt.Errorf("nervous: attestation digest does not match event content")
	ErrAttestationExists     = fmt.Errorf("nervous: attestation id already exists")
	ErrBackupExists          = fmt.Errorf("nervous: backup destination already exists and is not empty")
	ErrIntegrityFailed       = fmt.Errorf("nervous: store integrity check failed")
	ErrRestoreFailed         = fmt.Errorf("nervous: restore failed")
)
