# V64 — Nervous System Lifecycle and Transaction Event Integration

- Integration: `feat/living-federation-v58`
- Main reconciliation: `origin/main` is an ancestor of HEAD; `git merge origin/main` reports already up to date.
- Foundation: V62 PR #241 merge `18454a1`, acceptance fixes `b7a6212`/`dcae3ad`, V63 outbox `61d13d0`.

## Implemented

### Durable lifecycle events

- Added `internal/modulectl/events.go` with an optional outbox sink. Every `withState`/`withStateTarget` commit now:
  1. builds a stable event ID from module/operation/result/before/after fingerprints;
  2. enqueues the event durably before writing lifecycle state;
  3. drains the outbox through the configured Nervous publisher;
  4. refuses to write state if the event cannot be made durable or published.
- Denied authorizations append a durable denial event; authorization failure with a failed denial event fails closed.
- Outbox events now allocate per-source sequence numbers when the producer does not supply one, and idempotent retries compare event content without requiring an identical sequence.
- Recovery path tested: a failing broker blocks the upgrade and leaves the old lifecycle revision and a pending durable event; after the broker recovers, the same event is redriven and the upgrade commits.

### Transaction-wide exclusion

- Added `internal/modulectl/transaction_lock.go`: a non-blocking per-grant lock under `transactions/locks`.
- Upgrade, restore, and destructive removal hold the grant lock for the transaction. A second holder receives `ErrTransactionInProgress` instead of interleaving mutations.
- Lock coverage is per lifecycle root/grant; it is not a cross-module distributed transaction lock.

### Tests

- `TestLifecycleEventsDurableThroughNervous`: install/configure/initialize/start and a transaction upgrade all publish through a real `nervous.Store`; outbox drains and the store observes the events.
- `TestLifecycleDenialIsDurable`: a denied install produces one published denial event.
- `TestLifecycleEventPublishFailureBlocksAndRecovers`: failed publish leaves the old version, retains a pending event, and recovery commits after the broker returns.
- `TestTransactionLockExcludesConcurrentHolder`: same grant cannot be held twice; unrelated grants proceed.
- Outbox zero-sequence allocation test.

## Verification

- `go test ./internal/modulectl/ -count=1`: **55/55 PASS** (~148s).
- `go test ./internal/nervous/ -count=1`: PASS.
- `make verify`: PASS, coverage 59.2% vs baseline 33.3%, 8/8 architecture invariants.

## Non-claims

- Lease acquisition/renewal/expiry/revocation/release events are not yet emitted; Monolithic0de lease operations remain outside this event sink.
- The event sink is library-level; the `aift modules` CLI does not yet expose outbox/store configuration.
- Producer identity is a test-registered Nervous node; production authenticated Identity Center binding, key isolation and caller verification are not implemented.
- Receipts remain local/un-signed; independent attestation, signed receipts and production authorization are not claimed.
- Lifecycle intent is durable before state write. If the process dies after event durability but before state commit, the pending event is an ambiguous intent requiring reconciliation; automatic ambiguous-transaction recovery is not yet implemented.
- Transaction-wide locking covers one grant/root, not cross-module distributed transactions or partition-safe consensus.