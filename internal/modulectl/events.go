package modulectl

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"time"

	"github.com/AIFreedomTrustFederation/AIFT-OS/internal/nervous"
)

// EventOutbox is optional. When configured, every committed lifecycle state
// write is preceded by a durable Nervous System event, and denial attempts
// append a denial event. If the event cannot be made durable, the mutation
// fails closed rather than committing without its corresponding evidence.
func (m *Manager) SetEventSink(outbox *nervous.Outbox, publisher func(nervous.Envelope) error) {
	m.EventOutbox = outbox
	m.EventPublisher = publisher
}

func (m *Manager) emitCommit(operation string, before, after *State) error {
	if m.EventOutbox == nil {
		return nil
	}
	event := m.lifecycleEvent(operation, "commit", before, after, "")
	if err := m.EventOutbox.Enqueue(event, time.Now().UTC()); err != nil {
		return fmt.Errorf("modulectl: durable lifecycle event: %w", err)
	}
	return m.drainEvents()
}

func (m *Manager) emitDeny(operation, target string, st *State, cause error) error {
	if m.EventOutbox == nil {
		return nil
	}
	event := m.lifecycleEvent(operation, "deny", st, st, target)
	if err := m.EventOutbox.Enqueue(event, time.Now().UTC()); err != nil {
		return fmt.Errorf("modulectl: durable denial event: %w", err)
	}
	return m.drainEvents()
}

func (m *Manager) drainEvents() error {
	if m.EventPublisher == nil || m.EventOutbox == nil {
		return nil
	}
	result, err := m.EventOutbox.Drain(m.EventPublisher, time.Now().UTC())
	if err != nil {
		return err
	}
	if result.Error != "" {
		return fmt.Errorf("modulectl: lifecycle event publish failed: %s", result.Error)
	}
	return nil
}

func (m *Manager) lifecycleEvent(operation, result string, before, after *State, target string) nervous.Envelope {
	payload := map[string]any{
		"module_id":       m.ID,
		"operation":       operation,
		"result":          result,
		"target_revision": target,
		"before":          stateSummary(before),
		"after":           stateSummary(after),
	}
	if after != nil {
		if after.TransactionID != "" {
			payload["transaction_id"] = after.TransactionID
		}
		if after.GrantID != "" {
			payload["grant_id"] = after.GrantID
		}
		if after.Backup != "" {
			payload["backup"] = after.Backup
		}
	}
	raw, _ := json.Marshal(payload)
	sum := sha256.Sum256([]byte(fmt.Sprintf("%s|%s|%s|%s|%s|%s|%s|%s",
		m.ID, operation, result, target, stateFingerprint(before), stateFingerprint(after), operation, result)))
	kind := "module." + operation
	if len(kind) > 127 {
		kind = kind[:127]
	}
	return nervous.Envelope{
		ID:              "evt-" + hex.EncodeToString(sum[:])[:32],
		Schema:          nervous.EventSchema,
		Topic:           "module.lifecycle",
		Kind:            kind,
		Source:          "modulectl-producer",
		Subject:         m.ID,
		Contract:        "aift.module.lifecycle.event.v1",
		ContractVersion: 1,
		Classification:  nervous.ClassificationDocumented,
		Visibility:      nervous.VisibilityPrivate,
		OccurredAt:      time.Now().UTC(),
		Payload:         raw,
		Headers: map[string]string{
			"module":    m.ID,
			"operation": operation,
			"result":    result,
		},
	}
}

func stateSummary(st *State) map[string]any {
	if st == nil {
		return nil
	}
	return map[string]any{
		"revision":       st.Revision,
		"version":        st.Version,
		"digest":         st.Digest,
		"phase":          st.Phase,
		"pid":            st.PID,
		"backup":         st.Backup,
		"transaction_id": st.TransactionID,
		"grant_id":       st.GrantID,
		"last_error":     st.LastError,
	}
}

func stateFingerprint(st *State) string {
	if st == nil {
		return "nil"
	}
	sum := sha256.Sum256([]byte(fmt.Sprintf("%d|%s|%s|%s|%d", st.Revision, st.Version, st.Digest, st.Phase, st.PID)))
	return hex.EncodeToString(sum[:])
}
