package nervous

import (
	"encoding/json"
	"errors"
	"fmt"
)

// ErrFetchNotAuthorized is returned when a subscriber asks for the content of
// an event that was not routed to it, or whose delivery is not readable.
var ErrFetchNotAuthorized = errors.New("nervous: event content not authorized for subscriber")

// ContentDigest returns the content digest of an envelope exactly as
// EventDigest computes it for a stored event. Receivers use it to verify the
// integrity of fetched content; broker timestamps, routing targets and
// verification metadata are excluded.
func ContentDigest(e Envelope) string {
	return eventContentDigest(&e)
}

// FetchForSubscriber returns a copy of an event's content and its content
// digest for one subscriber. Content is audience-bound: the event must have
// been routed to that subscriber at intake (a delivery record exists), the
// delivery must be pending or acknowledged (not blocked or dead-lettered),
// events staged pending verification or rejected are never readable, and
// private or workspace content is readable only by its addressee (subject)
// or its source.
// Routing targets are stripped from the returned copy.
func (s *Store) FetchForSubscriber(subscriber, eventID string) (*Envelope, string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.subscriptions[subscriber]; !ok {
		return nil, "", ErrUnknownSubscriber
	}
	event, exists := s.events[eventID]
	if !exists {
		return nil, "", ErrFetchNotAuthorized
	}
	delivery, routed := s.deliveries[deliveryKey{subscriber: subscriber, eventID: eventID}]
	if !routed {
		return nil, "", ErrFetchNotAuthorized
	}
	if delivery.State != statePending && delivery.State != stateAcked {
		return nil, "", fmt.Errorf("%w: delivery state %s", ErrFetchNotAuthorized, delivery.State)
	}
	if event.EvidenceState == EvidencePending || event.EvidenceState == EvidenceRejected {
		return nil, "", fmt.Errorf("%w: evidence state %s", ErrFetchNotAuthorized, event.EvidenceState)
	}
	// Routing alone is not authorization for restricted content: a subscriber
	// chooses its own scopes, so private and workspace content is released
	// only to the node it is addressed to (subject) or to its source.
	if event.Visibility == VisibilityPrivate || event.Visibility == VisibilityWorkspace {
		if event.Subject != subscriber && event.Source != subscriber {
			return nil, "", fmt.Errorf("%w: %s content is addressed to another node", ErrFetchNotAuthorized, event.Visibility)
		}
	}
	out := *event
	out.Subscribers = nil
	if event.Payload != nil {
		out.Payload = append(json.RawMessage(nil), event.Payload...)
	}
	if event.Headers != nil {
		out.Headers = make(map[string]string, len(event.Headers))
		for k, v := range event.Headers {
			out.Headers[k] = v
		}
	}
	return &out, eventContentDigest(event), nil
}
