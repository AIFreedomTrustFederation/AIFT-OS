package nervous

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"regexp"
	"sort"
	"strings"
	"time"
)

const (
	statePending = "pending"
	stateAcked   = "acked"
	stateDead    = "dead"
	stateBlocked = "blocked"
)

var (
	capabilityRE     = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{1,63}$`)
	versionRE        = regexp.MustCompile(`^[0-9]+\.[0-9]+\.[0-9]+(-[0-9A-Za-z.-]+)?$`)
	subscriptionIDRE = regexp.MustCompile(`^[a-z0-9][a-z0-9_.-]{1,63}$`)
	kindRE           = regexp.MustCompile(`^[a-z0-9][a-z0-9._:-]{0,127}$`)
)

// RegisterNode enrolls a node identity. KeyID is the hash of the node's
// public key (the same identity convention used by the existing worker key
// enrollment), not a bearer token.
func (s *Store) RegisterNode(n Node, now time.Time) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	if err := validateNode(n, now); err != nil {
		return err
	}
	if _, exists := s.nodes[n.ID]; exists {
		return fmt.Errorf("nervous: node %q already registered", n.ID)
	}
	clone := n
	clone.RegisteredAt = now.UTC()
	if clone.Status == "" {
		clone.Status = "active"
	}
	return s.commitNodes(func(m map[string]*Node) { m[clone.ID] = &clone })
}

func (s *Store) RevokeNode(id string, now time.Time) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	n, exists := s.nodes[id]
	if !exists {
		return ErrUnknownNode
	}
	if n.Status == "revoked" {
		return nil
	}
	return s.commitNodes(func(m map[string]*Node) {
		n := m[id]
		n.Status = "revoked"
		n.RevokedAt = now.UTC()
	})
}

func (s *Store) ListNodes() ([]Node, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	out := make([]Node, 0, len(s.nodes))
	for _, n := range s.nodes {
		out = append(out, *n)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out, nil
}

func validateNode(n Node, now time.Time) error {
	if !hostRE.MatchString(n.ID) {
		return ErrInvalidNode
	}
	if !keyIDRE.MatchString(n.KeyID) {
		return ErrInvalidKeyID
	}
	if n.Status != "" && n.Status != "active" && n.Status != "revoked" {
		return ErrInvalidNode
	}
	if len(n.Capabilities) == 0 {
		return fmt.Errorf("%w: at least one capability is required", ErrInvalidNode)
	}
	seen := map[string]bool{}
	for _, c := range n.Capabilities {
		if !capabilityRE.MatchString(c.Name) || !versionRE.MatchString(c.Version) {
			return ErrInvalidCapability
		}
		if c.Contract != "" && !contractRE.MatchString(c.Contract) {
			return ErrInvalidContract
		}
		if seen[c.Name] {
			return fmt.Errorf("%w: duplicate capability %q", ErrInvalidCapability, c.Name)
		}
		seen[c.Name] = true
	}
	return nil
}

// Subscribe creates a bounded subscriber. MaxPending and MaxAttempts are
// enforced at intake and delivery respectively.
func (s *Store) Subscribe(sub Subscription, now time.Time) (Subscription, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	if sub.ID == "" || !subscriptionIDRE.MatchString(sub.ID) {
		return Subscription{}, ErrInvalidSubscription
	}
	if sub.MaxPending <= 0 || sub.MaxPending > maxPendingLimit {
		return Subscription{}, ErrInvalidSubscription
	}
	if sub.MaxAttempts < minAttempts || sub.MaxAttempts > maxAttempts {
		return Subscription{}, ErrInvalidSubscription
	}
	if err := validateScopes(sub.Topics, sub.Visibilities); err != nil {
		return Subscription{}, err
	}
	if _, exists := s.subscriptions[sub.ID]; exists {
		return Subscription{}, fmt.Errorf("nervous: subscriber %q already exists", sub.ID)
	}
	clone := sub
	clone.CreatedAt = now.UTC()
	if err := s.commitSubscriptions(func(m map[string]*Subscription) { m[clone.ID] = &clone }); err != nil {
		return Subscription{}, err
	}
	s.pending[clone.ID] = 0
	return clone, nil
}

// Subscription returns one stored subscription.
func (s *Store) Subscription(id string) (Subscription, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	sub, exists := s.subscriptions[id]
	if !exists {
		return Subscription{}, ErrUnknownSubscriber
	}
	return *sub, nil
}

func (s *Store) ListSubscriptions() ([]Subscription, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	out := make([]Subscription, 0, len(s.subscriptions))
	for _, sub := range s.subscriptions {
		out = append(out, *sub)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out, nil
}

// Publish validates and durably appends one event and captures its routing.
// Publishing is idempotent by event ID; a replay of the same envelope returns
// the stored event. Per-source sequences must be contiguous, which rejects
// replays and out-of-order producer writes instead of silently reordering.
func (s *Store) Publish(e Envelope, now time.Time) (*Envelope, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	if e.Visibility == "" {
		// Backward compatibility for envelopes written before visibility
		// existed: absent visibility is least-privilege private.
		e.Visibility = VisibilityPrivate
	}
	if err := validateEnvelope(e, now); err != nil {
		return nil, err
	}
	node, exists := s.nodes[e.Source]
	if !exists {
		return nil, ErrNodeNotRegistered
	}
	if node.Status != "active" {
		return nil, ErrNodeRevoked
	}
	if existing, ok := s.events[e.ID]; ok {
		if sameEnvelope(existing, &e) {
			return existing, nil
		}
		return nil, ErrIDConflict
	}
	expected := s.seq[e.Source] + 1
	if e.SourceSeq != expected {
		return nil, fmt.Errorf("%w: %s expected source_seq %d, got %d", ErrSequenceGap, e.Source, expected, e.SourceSeq)
	}

	// High-risk signals are staged pending verification and receive no
	// deliveries until an independent attestation verifies them. Ingress
	// authorization is enforced here, so CLI, transport and adapters cannot
	// bypass it by calling Store.Publish.
	staged := isHighRiskSignal(&e)
	if staged {
		if err := s.authorizeSignal(e, s.signalPolicy); err != nil {
			return nil, err
		}
	}

	subs := make([]string, 0, len(s.subscriptions))
	for id, sub := range s.subscriptions {
		if !subscriptionMatches(*sub, e) {
			continue
		}
		if s.pending[id]+s.blocked[id] >= sub.MaxPending {
			return nil, fmt.Errorf("%w: %s (%d/%d)", ErrMailboxFull, id, s.pending[id]+s.blocked[id], sub.MaxPending)
		}
		subs = append(subs, id)
	}
	sort.Strings(subs)

	envelope := e
	envelope.Schema = EventSchema
	if staged {
		envelope.EvidenceState = EvidencePending
	}
	envelope.ReceivedAt = now.UTC()
	if envelope.Payload == nil {
		envelope.Payload = json.RawMessage("{}")
	}
	if envelope.Headers == nil {
		envelope.Headers = map[string]string{}
	}
	envelope.Subscribers = subs
	if err := s.appendLine("events.jsonl", envelope); err != nil {
		return nil, err
	}

	stored := envelope
	s.events[stored.ID] = &stored
	s.order = append(s.order, stored.ID)
	s.seq[stored.Source] = stored.SourceSeq
	for _, id := range stored.Subscribers {
		key := deliveryKey{subscriber: id, eventID: stored.ID}
		state := statePending
		blocked := 0
		if staged {
			// Staged high-risk signals are not actionable until verified.
			state = stateBlocked
			blocked = 1
		}
		s.deliveries[key] = &Delivery{
			Subscriber: id,
			EventID:    stored.ID,
			State:      state,
			UpdatedAt:  now.UTC(),
		}
		if blocked > 0 {
			s.blocked[id]++
		} else {
			s.pending[id]++
		}
	}
	return &stored, nil
}

// Deliver returns due undelivered work for a subscriber. It does not mark
// work in flight: a process that dies after delivery and before ack redelivers
// on reopen, which is why consumers must be idempotent by event ID.
func (s *Store) Deliver(subscriber string, limit int, now time.Time) ([]Delivery, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	sub, exists := s.subscriptions[subscriber]
	if !exists {
		return nil, ErrUnknownSubscriber
	}
	if limit <= 0 {
		limit = sub.MaxPending
	}
	if limit > sub.MaxPending {
		limit = sub.MaxPending
	}

	out := make([]Delivery, 0, limit)
	for _, id := range s.order {
		if len(out) >= limit {
			break
		}
		key := deliveryKey{subscriber: subscriber, eventID: id}
		d, exists := s.deliveries[key]
		if !exists || d.State != statePending {
			continue
		}
		if !d.NextAttemptAt.IsZero() && d.NextAttemptAt.After(now) {
			continue
		}
		out = append(out, *d)
	}
	return out, nil
}

// Ack marks one delivery complete and advances the subscriber checkpoint.
func (s *Store) Ack(subscriber, eventID string, now time.Time) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	key := deliveryKey{subscriber: subscriber, eventID: eventID}
	d, exists := s.deliveries[key]
	if !exists {
		return ErrUnknownEvent
	}
	if d.State == stateBlocked {
		return ErrDeliveryBlocked
	}
	if d.State != statePending {
		return fmt.Errorf("%w: %s is %s", ErrInvalidState, eventID, d.State)
	}
	updated := *d
	updated.State = stateAcked
	updated.UpdatedAt = now.UTC()
	updated.NextAttemptAt = time.Time{}
	if err := s.appendLine("deliveries.jsonl", updated); err != nil {
		return err
	}
	// Apply only after the transition is durable.
	s.deliveries[key] = &updated
	s.pending[subscriber]--
	s.recomputeCheckpointLocked(subscriber, now)
	return nil
}

// Nack schedules a retry with bounded exponential backoff. Once the
// subscription's attempt budget is exhausted the delivery is dead-lettered and
// remains visible to the Observatory as a dead letter rather than disappearing.
func (s *Store) Nack(subscriber, eventID, reason string, now time.Time) (*Delivery, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	sub, exists := s.subscriptions[subscriber]
	if !exists {
		return nil, ErrUnknownSubscriber
	}
	key := deliveryKey{subscriber: subscriber, eventID: eventID}
	d, exists := s.deliveries[key]
	if !exists {
		return nil, ErrUnknownEvent
	}
	if d.State == stateBlocked {
		return nil, ErrDeliveryBlocked
	}
	if d.State != statePending {
		return nil, fmt.Errorf("%w: %s is %s", ErrInvalidState, eventID, d.State)
	}
	updated := *d
	updated.Attempts++
	updated.LastError = truncate(reason, 500)
	updated.UpdatedAt = now.UTC()
	dead := updated.Attempts >= sub.MaxAttempts
	if dead {
		updated.State = stateDead
		updated.NextAttemptAt = time.Time{}
	} else {
		updated.State = statePending
		updated.NextAttemptAt = now.Add(retryDelay(updated.Attempts)).UTC()
	}
	if err := s.appendLine("deliveries.jsonl", updated); err != nil {
		return nil, err
	}
	// Apply only after the transition is durable; dead-lettering releases
	// mailbox capacity so a failed worker does not hold a slot forever.
	s.deliveries[key] = &updated
	if dead {
		s.pending[subscriber]--
	}
	return &updated, nil
}

// Checkpoint persists and returns the subscriber checkpoint. The delivery log
// remains authoritative; the checkpoint is recovery evidence and a resume
// marker for consumers that keep their own processed-ID sets.
func (s *Store) Checkpoint(subscriber string, now time.Time) (*Checkpoint, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	if _, exists := s.subscriptions[subscriber]; !exists {
		return nil, ErrUnknownSubscriber
	}
	ck := s.checkpointLocked(subscriber, now)
	if err := s.saveCheckpoints(); err != nil {
		return nil, err
	}
	return ck, nil
}

type ObservationSet struct {
	Schema                 string        `json:"schema"`
	GeneratedAt            time.Time     `json:"generated_at"`
	FreshnessPolicySeconds int64         `json:"freshness_policy_seconds"`
	Observations           []Observation `json:"observations"`
	Summary                Summary       `json:"summary"`
}

// ObservationSet returns the projection with its schema and freshness policy.
func (s *Store) ObservationSet(now time.Time, policy time.Duration) (*ObservationSet, error) {
	observations, summary, err := s.Observe(now, policy)
	if err != nil {
		return nil, err
	}
	return &ObservationSet{
		Schema:                 ObservationSchema,
		GeneratedAt:            now.UTC(),
		FreshnessPolicySeconds: int64(policy.Seconds()),
		Observations:           observations,
		Summary:                summary,
	}, nil
}

// Summary returns aggregate counts without the per-event projection.
func (s *Store) Summary(now time.Time) (Summary, error) {
	_, summary, err := s.Observe(now, DefaultFreshness)
	return summary, err
}

// Observe builds the read-only projection. Payload and routing metadata are
// excluded by construction, so private prompts, credentials and private
// topology cannot leak through the Observatory.
func (s *Store) Observe(now time.Time, policy time.Duration) ([]Observation, Summary, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	observations := make([]Observation, 0, len(s.events))
	summary := Summary{
		Schema:          Schema,
		GeneratedAt:     now.UTC(),
		Events:          len(s.events),
		Subscribers:     len(s.subscriptions),
		Nodes:           len(s.nodes),
		Topics:          map[string]int{},
		Sources:         map[string]int{},
		Classifications: map[string]int{},
		ByVisibility:    map[string]int{},
		Evidence:        map[string]int{},
	}
	for _, n := range s.nodes {
		if n.Status == "active" {
			summary.ActiveNodes++
		}
	}
	dead := 0
	pending := 0
	oldest := time.Time{}
	newest := time.Time{}
	for _, id := range s.order {
		e := s.events[id]
		evidence, attestations := s.evidenceFor(e)
		age := 0.0
		if now.After(e.ReceivedAt) {
			age = now.Sub(e.ReceivedAt).Seconds()
		}
		observations = append(observations, Observation{
			ID:                e.ID,
			Schema:            e.Schema,
			Topic:             e.Topic,
			Kind:              e.Kind,
			Source:            e.Source,
			SourceSeq:         e.SourceSeq,
			Subject:           e.Subject,
			CorrelationID:     e.CorrelationID,
			Contract:          e.Contract,
			ContractVersion:   e.ContractVersion,
			Classification:    string(e.Classification),
			Visibility:        string(e.Visibility),
			Evidence:          evidence,
			Attestations:      attestations,
			VerificationState: s.evidenceStateLocked(e),
			VerifiedAt:        e.VerifiedAt,
			AttestationID:     e.AttestationID,
			EvidenceReason:    e.EvidenceReason,
			OccurredAt:        e.OccurredAt,
			ReceivedAt:        e.ReceivedAt,
			FreshnessSeconds:  int64(age),
			Stale:             time.Duration(age*float64(time.Second)) > policy,
		})
		summary.Topics[e.Topic]++
		summary.Sources[e.Source]++
		summary.Classifications[string(e.Classification)]++
		summary.ByVisibility[string(e.Visibility)]++
		evidence, _ = s.evidenceFor(e)
		summary.Evidence[evidence]++
		switch s.evidenceStateLocked(e) {
		case EvidencePending:
			summary.PendingVerification++
		case EvidenceVerified:
			summary.Verified++
		case EvidenceRejected:
			summary.Rejected++
		}
		if e.ReceivedAt.After(newest) || newest.IsZero() {
			newest = e.ReceivedAt
		}
		if oldest.IsZero() || e.ReceivedAt.Before(oldest) {
			oldest = e.ReceivedAt
		}
	}
	summary.OldestReceived = oldest
	summary.NewestReceived = newest
	for _, d := range s.deliveries {
		if d.State == stateDead {
			dead++
		}
		if d.State == statePending {
			pending++
		}
	}
	summary.DeadLetters = dead
	summary.Pending = pending
	summary.Blocked = 0
	for _, blocked := range s.blocked {
		summary.Blocked += blocked
	}
	return observations, summary, nil
}

func validateScopes(topics []string, allowed []Visibility) error {
	for _, topic := range topics {
		if !topicPatternRE.MatchString(topic) {
			return ErrInvalidTopicPattern
		}
	}
	for _, visibility := range allowed {
		if !visibilities[visibility] {
			return ErrInvalidVisibility
		}
	}
	return nil
}

func topicMatches(pattern, topic string) bool {
	if pattern == topic {
		return true
	}
	if strings.HasSuffix(pattern, ".*") {
		return strings.HasPrefix(topic, strings.TrimSuffix(pattern, "*"))
	}
	return false
}

func subscriptionMatches(sub Subscription, e Envelope) bool {
	if len(sub.Visibilities) > 0 {
		matched := false
		for _, visibility := range sub.Visibilities {
			if visibility == e.Visibility {
				matched = true
				break
			}
		}
		if !matched {
			return false
		}
	}
	if len(sub.Topics) > 0 {
		matched := false
		for _, pattern := range sub.Topics {
			if topicMatches(pattern, e.Topic) {
				matched = true
				break
			}
		}
		if !matched {
			return false
		}
	}
	return true
}

func (s *Store) recomputeCheckpointLocked(subscriber string, now time.Time) {
	ck := &Checkpoint{Subscriber: subscriber, UpdatedAt: now.UTC()}
	for _, id := range s.order {
		d, exists := s.deliveries[deliveryKey{subscriber: subscriber, eventID: id}]
		if exists && d.State == stateAcked {
			ck.LastAckedEventID = id
			ck.AckedCount++
		}
	}
	if ck.AckedCount > 0 {
		s.checkpoints[subscriber] = ck
	} else {
		delete(s.checkpoints, subscriber)
	}
}

func (s *Store) checkpointLocked(subscriber string, now time.Time) *Checkpoint {
	if _, exists := s.checkpoints[subscriber]; !exists {
		s.recomputeCheckpointLocked(subscriber, now)
	}
	ck := s.checkpoints[subscriber]
	if ck == nil {
		ck = &Checkpoint{Subscriber: subscriber, UpdatedAt: now.UTC()}
		s.checkpoints[subscriber] = ck
	}
	ck.UpdatedAt = now.UTC()
	return ck
}

func (s *Store) evidenceFor(e *Envelope) (string, int) {
	if ids := s.attestationsByEvent[e.ID]; len(ids) > 0 {
		return EvidenceIndependent, len(ids)
	}
	return EvidenceProducerDeclared, 0
}

type PublicObservationSet struct {
	Schema                 string              `json:"schema"`
	GeneratedAt            time.Time           `json:"generated_at"`
	FreshnessPolicySeconds int64               `json:"freshness_policy_seconds"`
	Observations           []PublicObservation `json:"observations"`
	Summary                PublicSummary       `json:"summary"`
}

// ObservePublic builds the sanitized public projection: only intentionally
// public events, with source identifiers, subjects and correlation IDs omitted.
func (s *Store) ObservePublic(now time.Time, policy time.Duration) (*PublicObservationSet, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	observations := make([]PublicObservation, 0)
	summary := PublicSummary{
		Schema:          PublicObservationSchema,
		GeneratedAt:     now.UTC(),
		Topics:          map[string]int{},
		Classifications: map[string]int{},
		Evidence:        map[string]int{},
	}
	oldest := time.Time{}
	newest := time.Time{}
	for _, id := range s.order {
		e := s.events[id]
		if e.Visibility != VisibilityPublic || e.Classification == ClassificationPrivate {
			// Public projection is allowlisted: only public, non-private
			// classifications, and identifiers are replaced by a token.
			continue
		}
		if isHighRiskSignal(e) && s.evidenceStateLocked(e) != EvidenceVerified {
			// Unverified high-risk signals are staged, not public.
			continue
		}
		evidence, attestations := s.evidenceFor(e)
		age := 0.0
		if now.After(e.ReceivedAt) {
			age = now.Sub(e.ReceivedAt).Seconds()
		}
		observations = append(observations, PublicObservation{
			ID:                publicToken(e.ID),
			Schema:            e.Schema,
			Topic:             e.Topic,
			Kind:              e.Kind,
			Contract:          e.Contract,
			ContractVersion:   e.ContractVersion,
			Classification:    string(e.Classification),
			Evidence:          evidence,
			Attestations:      attestations,
			VerificationState: s.evidenceStateLocked(e),
			OccurredAt:        e.OccurredAt,
			ReceivedAt:        e.ReceivedAt,
			FreshnessSeconds:  int64(age),
			Stale:             time.Duration(age*float64(time.Second)) > policy,
		})
		summary.Topics[e.Topic]++
		summary.Classifications[string(e.Classification)]++
		summary.Evidence[evidence]++
		if e.ReceivedAt.After(newest) || newest.IsZero() {
			newest = e.ReceivedAt
		}
		if oldest.IsZero() || e.ReceivedAt.Before(oldest) {
			oldest = e.ReceivedAt
		}
	}
	publicEvents := make(map[string]bool, len(observations))
	for _, observation := range observations {
		publicEvents[observation.ID] = true
	}
	for _, d := range s.deliveries {
		if !publicEvents[d.EventID] {
			continue
		}
		if d.State == stateDead {
			summary.DeadLetters++
		}
		if d.State == statePending {
			summary.Pending++
		}
	}
	summary.Events = len(observations)
	summary.OldestReceived = oldest
	summary.NewestReceived = newest
	return &PublicObservationSet{
		Schema:                 PublicObservationSchema,
		GeneratedAt:            now.UTC(),
		FreshnessPolicySeconds: int64(policy.Seconds()),
		Observations:           observations,
		Summary:                summary,
	}, nil
}

// publicToken replaces an internal event id in the public projection with a
// stable, non-reversible token so public consumers can paginate without
// learning production identifiers.
func publicToken(eventID string) string {
	sum := sha256.Sum256([]byte("public-token:" + eventID))
	return hex.EncodeToString(sum[:])[:32]
}

func retryDelay(attempts int) time.Duration {
	if attempts < 1 {
		attempts = 1
	}
	if attempts > 8 {
		attempts = 8
	}
	// Attempts are clamped so the longest backoff stays below five minutes.
	return time.Duration(1<<uint(attempts)) * time.Second
}

func validateEnvelope(e Envelope, now time.Time) error {
	if !idRE.MatchString(e.ID) {
		return ErrInvalidID
	}
	if e.Schema != EventSchema {
		return fmt.Errorf("%w: schema %q", ErrInvalidEnvelope, e.Schema)
	}
	if !topicRE.MatchString(e.Topic) {
		return ErrInvalidTopic
	}
	if !kindRE.MatchString(e.Kind) {
		return ErrInvalidKind
	}
	if !hostRE.MatchString(e.Source) {
		return fmt.Errorf("%w: invalid source", ErrInvalidEnvelope)
	}
	if e.SourceSeq == 0 {
		return fmt.Errorf("%w: source_seq must be positive", ErrInvalidEnvelope)
	}
	for _, ref := range []struct {
		name  string
		value string
	}{
		{"subject", e.Subject},
		{"correlation_id", e.CorrelationID},
		{"causation_id", e.CausationID},
	} {
		if ref.value != "" && !refRE.MatchString(ref.value) {
			return fmt.Errorf("%w: invalid %s", ErrInvalidEnvelope, ref.name)
		}
	}
	if !contractRE.MatchString(e.Contract) {
		return ErrInvalidContract
	}
	if e.ContractVersion < 1 || e.ContractVersion > 10000 {
		return fmt.Errorf("%w: contract_version out of range", ErrInvalidEnvelope)
	}
	if !classifications[e.Classification] {
		return ErrInvalidClassification
	}
	if !visibilities[e.Visibility] {
		return ErrInvalidVisibility
	}
	if e.OccurredAt.IsZero() {
		return fmt.Errorf("%w: occurred_at is required", ErrInvalidEnvelope)
	}
	if len(e.Headers) > 64 {
		return fmt.Errorf("%w: too many headers", ErrInvalidEnvelope)
	}
	for k, v := range e.Headers {
		if !headerKeyRE.MatchString(k) || len(v) > 512 || containsControl(v) {
			return fmt.Errorf("%w: invalid header %q", ErrInvalidEnvelope, k)
		}
	}
	if len(e.Payload) > MaxPayloadBytes {
		return ErrPayloadTooLarge
	}
	if len(e.Payload) > 0 {
		var probe any
		if err := json.Unmarshal(e.Payload, &probe); err != nil {
			return ErrInvalidPayload
		}
	}
	encoded, err := json.Marshal(e)
	if err != nil {
		return ErrInvalidEnvelope
	}
	if len(encoded) > MaxEnvelopeBytes {
		return ErrEnvelopeTooLarge
	}
	_ = now
	return nil
}

func sameEnvelope(a, b *Envelope) bool {
	aa := *a
	bb := *b
	// Broker metadata and producer clocks are not content identity: a retry
	// with a stable ID and a new clock is the same event.
	aa.ReceivedAt = time.Time{}
	bb.ReceivedAt = time.Time{}
	aa.OccurredAt = time.Time{}
	bb.OccurredAt = time.Time{}
	aa.Subscribers = nil
	bb.Subscribers = nil
	aaJSON, err1 := json.Marshal(aa)
	bbJSON, err2 := json.Marshal(bb)
	if err1 != nil || err2 != nil {
		return false
	}
	return string(aaJSON) == string(bbJSON)
}

func containsControl(s string) bool {
	for _, r := range s {
		if r == '\n' || r == '\r' || r == '\t' {
			return true
		}
		if r < 0x20 {
			return true
		}
	}
	return false
}

func truncate(s string, max int) string {
	if len(s) <= max {
		return s
	}
	return s[:max] + "..."
}
