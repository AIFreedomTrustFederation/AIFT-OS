# V63 P2 — Nervous System Durable Producer Outbox

- Branch: `feat/living-federation-v58`
- Code: `internal/nervous/outbox.go`
- Tests: `internal/nervous/outbox_test.go` (4 tests)
- Integration: `nervous.Store.Publish` with idempotent event IDs

## Implemented

The outbox is a durable producer-side queue in front of the Nervous System:

- appends event records durably and recovers pending work after a process restart;
- keeps event IDs stable and treats an identical enqueue as idempotent while rejecting an ID reused with different content;
- publishes in order, preserving per-source sequence and stopping before an event that is not yet due;
- retries bounded failures with exponential backoff and dead-letters after the configured attempt limit;
- rewrites state atomically with directory synchronization;
- simulates and survives a crash between a successful broker publish and the outbox rewrite: the redrive is idempotent and the store retains one event.

The integration test publishes through a real `nervous.Store` and verifies that a crash-after-publish redrive does not duplicate the event.

## Status

This is the durable outbox foundation for P2, not the complete producer set. It is not yet wired to `modulectl` lease acquisition/renewal/expiry, transaction authorization/denial, module lifecycle transitions, backups/rollbacks or receipts. Actual Nervous System signals for those boundaries remain outstanding. Signed receipts, independent attestation of high-risk signals, multi-node delivery and operational commissioning are not claimed.