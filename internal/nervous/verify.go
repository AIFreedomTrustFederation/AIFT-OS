package nervous

import (
	"fmt"
	"time"
)

// Verify checks in-memory invariants that the append-only logs must satisfy:
// per-source contiguity, delivery references, pending counters and attestation
// bindings. It does not mutate state.
func (s *Store) Verify() VerifyReport {
	report := VerifyReport{
		Schema:      "aift.federation.nervous.verify.v1",
		GeneratedAt: time.Now().UTC(),
		Status:      "ok",
		Events:      len(s.events),
		Deliveries:  len(s.deliveries),
		Nodes:       len(s.nodes),
		Subscribers: len(s.subscriptions),
	}
	fail := func(format string, args ...any) {
		report.Status = "failed"
		report.Errors = append(report.Errors, fmt.Sprintf(format, args...))
	}

	lastSeq := map[string]uint64{}
	for _, id := range s.order {
		e := s.events[id]
		expected := lastSeq[e.Source] + 1
		if e.SourceSeq != expected {
			fail("sequence gap: event %s source %s expected %d, got %d", id, e.Source, expected, e.SourceSeq)
		}
		lastSeq[e.Source] = e.SourceSeq
	}

	pending := 0
	for key, d := range s.deliveries {
		if _, exists := s.events[key.eventID]; !exists {
			fail("delivery references unknown event %s", key.eventID)
		}
		if _, exists := s.subscriptions[key.subscriber]; !exists {
			fail("delivery references unknown subscriber %s", key.subscriber)
		}
		if d.State == statePending {
			pending++
		}
	}
	totalPending := 0
	for _, count := range s.pending {
		totalPending += count
	}
	if pending != totalPending {
		fail("pending counter mismatch: deliveries %d, counters %d", pending, totalPending)
	}

	for _, attestation := range s.attestations {
		event, exists := s.events[attestation.EventID]
		if !exists {
			fail("attestation references unknown event %s", attestation.EventID)
			continue
		}
		verifier, exists := s.nodes[attestation.VerifierNode]
		if !exists {
			fail("attestation references unknown verifier %s", attestation.VerifierNode)
			continue
		}
		if verifier.Status != "active" {
			fail("attestation verifier %s is revoked", attestation.VerifierNode)
		}
		if verifier.KeyID != attestation.VerifierKeyID {
			fail("attestation verifier key mismatch for %s", attestation.VerifierNode)
		}
		if got := eventContentDigest(event); got != attestation.EventDigest {
			fail("attestation digest mismatch for %s", attestation.EventID)
		}
	}
	return report
}

// RetentionReport applies a retention policy as an observation. It never
// deletes: the append-only log remains the audit and recovery source, and
// deletion/compaction is a separate governed operation with backup.
func (s *Store) RetentionReport(now time.Time, policy RetentionPolicy) RetentionReport {
	report := RetentionReport{
		Schema:      "aift.federation.nervous.retention.v1",
		GeneratedAt: now.UTC(),
		Policy:      policy,
		Events:      len(s.events),
	}
	oldest := time.Time{}
	newest := time.Time{}
	for _, id := range s.order {
		e := s.events[id]
		if policy.MaxAge > 0 && now.Sub(e.ReceivedAt) > policy.MaxAge {
			report.OlderThanMaxAge++
		}
		if oldest.IsZero() || e.ReceivedAt.Before(oldest) {
			oldest = e.ReceivedAt
		}
		if newest.IsZero() || e.ReceivedAt.After(newest) {
			newest = e.ReceivedAt
		}
	}
	report.OldestReceived = oldest
	report.NewestReceived = newest
	if policy.MaxEvents > 0 && len(s.events) > policy.MaxEvents {
		report.OverMaxEvents = len(s.events) - policy.MaxEvents
	}
	return report
}
