// Package nervous implements the first native Federation Nervous System
// transport layer: durable, ordered, deduplicated event ingestion with bounded
// per-subscriber delivery, retry/dead-letter handling, consumer checkpoints and
// a sanitized read-only projection.
//
// Scope: this is a durable single-host log with an explicit intake contract.
// It is not a network transport, a consensus protocol or an authorization
// system; those remain separate native components. Published events carry the
// identity of a registered node, but transport authentication is out of scope
// until a native transport exists.
package nervous

import (
	"encoding/json"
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

	// ObservationSchema is the read-only projection schema.
	ObservationSchema = "aift.federation.nervous.observation.v1"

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
)

// Classification separates documented architecture, verified operation,
// proposals and simulations. It is a statement about evidence, not a claim
// that an event happened.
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

// Envelope is one event in the Federation log. SourceSeq is authoritative for
// per-source ordering; OccurredAt is producer-clock metadata and is never used
// for ordering. ReceivedAt is stamped by the broker at intake.
type Envelope struct {
	ID              string            `json:"id"`
	Schema          string            `json:"schema"`
	Topic           string            `json:"topic"`
	Kind            string            `json:"kind"`
	Source          string            `json:"source"`
	SourceSeq       uint64            `json:"source_seq"`
	Subject         string            `json:"subject,omitempty"`
	CorrelationID   string            `json:"correlation_id,omitempty"`
	CausationID     string            `json:"causation_id,omitempty"`
	Contract        string            `json:"contract"`
	ContractVersion int               `json:"contract_version"`
	Classification  Classification    `json:"classification"`
	OccurredAt      time.Time         `json:"occurred_at"`
	ReceivedAt      time.Time         `json:"received_at"`
	Payload         json.RawMessage   `json:"payload,omitempty"`
	Headers         map[string]string `json:"headers,omitempty"`
	// Subscribers are the routing targets captured at intake. They are
	// infrastructure metadata, not event content, and are excluded from the
	// read-only projection.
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
}

type Subscription struct {
	ID          string    `json:"id"`
	MaxPending  int       `json:"max_pending"`
	MaxAttempts int       `json:"max_attempts"`
	CreatedAt   time.Time `json:"created_at"`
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

type Observation struct {
	ID               string    `json:"id"`
	Schema           string    `json:"schema"`
	Topic            string    `json:"topic"`
	Kind             string    `json:"kind"`
	Source           string    `json:"source"`
	SourceSeq        uint64    `json:"source_seq"`
	Subject          string    `json:"subject,omitempty"`
	CorrelationID    string    `json:"correlation_id,omitempty"`
	Contract         string    `json:"contract"`
	ContractVersion  int       `json:"contract_version"`
	Classification   string    `json:"classification"`
	OccurredAt       time.Time `json:"occurred_at"`
	ReceivedAt       time.Time `json:"received_at"`
	FreshnessSeconds int64     `json:"freshness_seconds"`
	Stale            bool      `json:"stale"`
	// Payload and Headers are deliberately absent: the projection is read-only
	// and withholds event content by construction.
}

type Summary struct {
	Schema          string         `json:"schema"`
	GeneratedAt     time.Time      `json:"generated_at"`
	Events          int            `json:"events"`
	Subscribers     int            `json:"subscribers"`
	Nodes           int            `json:"nodes"`
	ActiveNodes     int            `json:"active_nodes"`
	Topics          map[string]int `json:"topics"`
	Sources         map[string]int `json:"sources"`
	Classifications map[string]int `json:"classifications"`
	DeadLetters     int            `json:"dead_letters"`
	Pending         int            `json:"pending"`
	OldestReceived  time.Time      `json:"oldest_received,omitempty"`
	NewestReceived  time.Time      `json:"newest_received,omitempty"`
}

var (
	idRE        = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:-]{0,127}$`)
	hostRE      = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,119}$`)
	topicRE     = regexp.MustCompile(`^[a-z0-9]+(\.[a-z0-9]+){1,5}$`)
	contractRE  = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{2,127}$`)
	keyIDRE     = regexp.MustCompile(`^[0-9a-f]{64}$`)
	headerKeyRE = regexp.MustCompile(`^[a-z0-9][a-z0-9_.-]{0,63}$`)
	refRE       = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:/@-]{0,199}$`)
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
)
