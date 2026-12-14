# Federation Nervous System — Durable Event Transport v1

Status: implemented on branch `feat/federation-nervous-system`, including V56a
hardening (scoped visibility, public projection redaction, independent
attestations, exclusive store locks, fail-closed writes, dead-letter
accounting, retention/backup/verify) and V56b authenticated native transport
plus a read-only Observatory HTTP API. Covered by unit and executed CLI smoke
tests. Not deployed to production and not an execution authorization system.
See [Non-claims](#non-claims) and
[V56b](V56b-TRANSPORT-OBSERVATORY.md) and [V56c](V56c-SIGNALS.md).

This is the first native implementation of Section II (Federation Nervous System)
and the read-only projection required by Section VII (Event Observatory). It
provides versioned event contracts, stable identities, per-source ordering,
deduplication, bounded delivery, retry/dead-letter handling, consumer
checkpoints and a sanitized Observatory view.

## 1. Reconciliation with existing systems

- **Monolithic0de / ULP-001:** unchanged. ULP-001 remains the execution lease
  authority (600 s parent, 240 s bounded attempts, fencing, revocation). The
  nervous system transports events; it does not grant or renew execution
  authority. The first life-cycle fixture in `federation_automation` still uses
  the controller/worker protocol directly; rewiring that fixture through this
  transport is a separate, testable increment.
- **Identity:** no new identity system. Nodes use the same `node_id` and
  64-hex `key_id` convention as the existing worker key enrollment
  (`federation_automation/hostkey.py`, `capabilities.py`). `key_id` is the
  public-key fingerprint used for identity binding, not a bearer token.
- **Event bus:** `internal/eventbus` remains the diagnostic append-only log.
  It has no delivery contracts, subscribers or checkpoints. The nervous system
  is the contract/delivery layer, not a replacement for producers. Existing
  producers are not auto-migrated; migration must be shadowed and compared
  before cutover.
- **Event mesh:** `internal/eventmesh` describes repository event contracts
  and subscribers statically. The nervous system carries those events
  durably at runtime; the mesh remains the contract registry.
- **Fixtures:** the disposable repository and controlled fixtures from the
  first life-cycle slice are reused by the tests where relevant, but the
  nervous system itself is storage/transport only and does not mutate repos.

## 2. Event envelope contract

Schema: `aift.federation.event.v1` (the only accepted schema at intake).

| Field | Semantics |
|---|---|
| `id` | Stable producer identity. Retries must reuse it. A duplicate with identical content (ignoring broker `received_at`, producer `occurred_at`, and routing targets) is idempotent and returns the stored event. The same id with different content is rejected (`ErrIDConflict`). |
| `schema` | Must be `aift.federation.event.v1`; unknown schemas are rejected, not guessed. |
| `topic` | Namespaced topic, lowercase dot-separated, 2–6 segments. |
| `kind` | Event verb, lowercase and bounded to 128 characters. |
| `source` | Registered, active node id. Unregistered or revoked sources are rejected. |
| `source_seq` | Per-source sequence, starting at 1 and strictly contiguous. This is the only ordering authority for a source. Gaps and replays (even with a new id) are rejected (`ErrSequenceGap`). |
| `subject`, `correlation_id`, `causation_id` | Stable object and causal links, restricted to an identifier charset (no free text). Optional; useful for objectives, leases and receipts. |
| `contract`, `contract_version` | Contract name and integer version. The contract name is validated; this transport does not interpret payload schemas yet. |
| `classification` | One of `documented`, `verified`, `proposed`, `simulated`, `private`. It is a statement about evidence, not proof that an event occurred. |
| `occurred_at` | Producer-clock timestamp. Advisory only: never used for ordering or freshness. Retries may carry a new value. |
| `received_at` | Broker-assigned intake time. Used for Observatory freshness and ordering diagnostics. |
| `payload` | JSON object/value, maximum 256 KiB. Must be valid JSON. Withheld by the Observatory. |
| `headers` | Up to 64 entries, keys `[a-z0-9][a-z0-9_.-]{0,63}`, values up to 512 bytes without control characters. Routing/trace metadata; withheld by the Observatory. |
| `subscribers` | Routing targets captured at intake. Infrastructure metadata, not content; excluded from the Observatory and ignored when comparing idempotent retries. |

Encoded envelope limit: 512 KiB. Payload and encoded-envelope limits are
enforced before append; a rejected publish writes nothing and does not advance
the source sequence.

## 3. Node identity, capability advertisement and revocation

- `RegisterNode` validates node id, 64-hex lowercase `key_id`, at least one
  capability, unique capability names, capability versions (`major.minor.patch`
  with optional pre-release/build metadata) and optional contract names.
- `RevokeNode` marks the node revoked and stamps `revoked_at`. Subsequent
  publishes from that node fail with `ErrNodeRevoked`.
- Nodes are append-only in intent: revocation is a state transition in a
  sidecar file, not a delete. Historical events remain in the log with their
  original source; the Observatory shows the source, not an implied current
  trust status.
- Capability declarations are informative for routing and operator review.
  This transport does not use them to authorize execution.

## 4. Delivery semantics

- **At-least-once.** `deliver` returns due work and does not mark it in flight.
  A process that crashes after delivery and before ack redelivers on reopen.
  Consumers must deduplicate by event id; the tests demonstrate a crash
  redelivery and a consumer that applies the effect once.
- **Bounded per subscriber.** Each subscription has `max_pending` (default
  256, max 100000) and `max_attempts` (default 5, max 100). If a subscriber is
  full, `Publish` rejects the event with `ErrMailboxFull` before writing
  anything, providing explicit backpressure rather than unbounded growth.
- **Ack/nack.** Ack requires a pending delivery and advances the subscriber
  checkpoint (last acked event id, ack count). Nack increments attempts,
  schedules exponential backoff (2 s up to 256 s), and dead-letters when the
  subscription's attempt budget is exhausted. Dead letters remain visible in
  the Observatory summary and are never silently dropped or redelivered.
- **Ordering.** Delivery scans in ingest order per subscriber, so a subscriber
  sees a source's events in `source_seq` order. There is no global order and
  no cross-source guarantees.
- **Checkpoints.** The delivery log remains authoritative. Checkpoints are
  recovery evidence and a resume marker for consumers that keep their own
  processed-id sets. `Checkpoint` requires an existing subscription and
  returns/creates the checkpoint record.
- **Duplicate suppression.** Ingestion is one append per event. On reopen,
  pending deliveries are synthesized from each event's captured routing
  targets unless a delivery transition exists, so an acknowledged event is not
  resurrected and an undelivered event is not lost.

## 5. Persistence and crash behavior

Files under the store directory (default `nervous-state`, or `--dir` /
`AIFT_NERVOUS_DIR`):

- `nodes.json`, `subscriptions.json`, `checkpoints.json` — atomically written
  via temp file, fsync, rename, directory fsync, mode 0600.
- `events.jsonl`, `deliveries.jsonl` — append-only, one JSON object per line,
  fsynced before the append is acknowledged, mode 0600.

Open rebuilds the full view by replaying logs and synthesizing pending
deliveries. A corrupt JSON line fails closed (`Open` returns an error) rather
than skipping data. There is no file locking: one writer per store directory
is assumed. Concurrent writers are not supported in this increment.

## 6. Observatory (Section VII)

`Observe` / `ObservationSet` produce a read-only projection, schema
`aift.federation.nervous.observation.v1`. Each observation includes id, schema,
topic, kind, source, source_seq, subject, correlation id, contract and version,
classification, occurred_at, received_at, freshness_seconds and stale.

Deliberately absent: payload, headers, routing targets. Private prompts,
credentials and private topology cannot leak through this projection because
they are not mapped into it. Every row is a stored event with an identifiable
source and observation time; freshness is measured from `received_at` against
a policy horizon (default 24 h, configurable with `--policy-seconds`). Stale
rows are flagged, not hidden. The summary counts events, subscribers, active
nodes, topics, sources, classifications, pending deliveries and dead letters.

The Observatory never synthesizes activity: an empty or quiet log is reported
as quiet, not as healthy operation.

## 7. CLI

```
aift nervous node register --id node-alpha --key-id <64-hex> \
    --capability compute=1.0.0 --capability verify=1.0.0
aift nervous node revoke --id node-alpha
aift nervous node list
aift nervous subscribe --id worker-a --max-pending 8 --max-attempts 3
aift nervous publish --source node-alpha --seq 1 \
    --topic cortex.objective.submitted --kind objective.submitted \
    --contract aift.event.objective.v1 --payload '{"objective":"smoke"}' \
    --header trace=abc
aift nervous deliver --subscriber worker-a --limit 10
aift nervous ack --subscriber worker-a --id <event-id>
aift nervous nack --subscriber worker-a --id <event-id> --error "worker died"
aift nervous checkpoint --subscriber worker-a
aift nervous observe --policy-seconds 86400
aift nervous summary
aift nervous status
```

`--dir DIR` or `AIFT_NERVOUS_DIR` selects the store; the default is
`nervous-state`. Producer retries must pass the stable `--id`; omitting it
generates a new id and is not idempotent (it will also be rejected if it
reuses a source sequence).

## 8. Executed acceptance

On this branch, with Go 1.22.5:

- `go test ./internal/nervous/` — 39 tests, 85.7% statement coverage,
  including: idempotent duplicates, id/content conflicts, sequence gaps and
  replays, validation limits (payload/header/classification/contract),
  bounded mailboxes, retry backoff and dead letters, crash redelivery with
  idempotent consumers, delivery order and limits, checkpoint persistence,
  scoped routing, public redaction, attestations, backup/verify/restore,
  retention, exclusive locks, fail-closed writes, and corrupt/empty store
  rejection.
- `go test ./...` — full repository suite passes.
- `bash tests/nervous-smoke.sh` — 22 executed CLI checks covering the
  duplicate-retry path, replay rejection, mailbox overflow, delivery/ack,
  Observatory sanitization, dead-lettering, and backup/restore corruption
  handling in isolated stores.
- `bash tests/nervous-hardening-smoke.sh` — 21 executed CLI checks covering
  visibility/topic isolation, public projection redaction, independent
  attestation, integrity verification, retention reporting, backup/restore,
  and corruption recovery.

Not executed: multi-host transport, TLS/mTLS, network partitions, load/soak,
production deployment, independent hosted acceptance, or physical-node proof.

## 9. Failure matrix

| Condition | Behavior | Operator action |
|---|---|---|
| Unknown/revoked source | Publish rejected; nothing written | Verify enrollment/revocation; register or re-authorize |
| Source sequence gap or replay | Publish rejected; sequence unchanged | Producer must resume at the next contiguous sequence; investigate lost producer writes |
| Duplicate id, different content | Rejected (`ErrIDConflict`) | Use a new id for genuinely new content; investigate producer retry logic |
| Duplicate id, same content | Idempotent success; original returned | Safe to retry |
| Subscriber mailbox full | Publish rejected before append; sequence unchanged | Increase `max_pending`, drain/ack, or reduce publication rate |
| Delivery failure/nack | Retries with backoff; dead letter after max attempts | Inspect delivery error; fix worker; requeue only through an explicit operator action (not implemented in v1) |
| Crash before ack | Event redelivered after reopen | Consumer must dedupe by event id |
| Crash after ack | Ack persisted; no redelivery | None |
| Corrupt JSONL/sidecar | `Open`/read fails closed | Restore from an approved backup; do not delete logs to silence the error |
| Clock skew | Ordering uses `source_seq`; freshness uses `received_at` | Correct producer clocks; investigate significant skew |

## 10. V56a hardening: findings and fixes

Each V55 finding has a code fix and a regression test; the hardening smoke
adds executed CLI coverage.

| Finding | Fix | Regression |
|---|---|---|
| Private metadata in public projections | Public projection is allowlisted to visibility `public` and non-`private` classifications; source, subject, correlation IDs and payload are omitted, and event IDs are replaced by a stable 32-hex public token | `TestPublicProjectionRedactsIdentifiers`, `TestPublicProjectionExcludesPrivateClassification`, hardening smoke |
| Subscriber isolation | Subscriptions carry topic allowlists (exact or `prefix.*`) and visibility allowlists; empty lists remain the legacy broad scope. Missing visibility on publish defaults to private. Old logs normalize empty visibility to private on load | `TestVisibilityScopesRouteSelectively`, `TestPublishDefaultsMissingVisibilityToPrivate`, hardening smoke |
| Store concurrency | Exclusive `flock` ownership (`store.lock`); a second open returns `ErrStoreLocked`; close releases | `TestExclusiveStoreLock` |
| Persistence failures | Node/subscription commits swap memory only after the sidecar write succeeds; delivery transitions apply only after the append is durable; checkpoints are derived from the delivery log; failed acks/nacks leave pending state unchanged | `TestAckFailureKeepsStateConsistent`, `TestNackFailureKeepsStateConsistent`, `TestRevokeFailureKeepsStateConsistent` |
| Dead-letter accounting | Dead-lettering decrements the subscriber pending counter and releases capacity; verified by capacity recovery and summary counts | `TestDeadLetterReleasesMailboxCapacity`, hardening smoke |
| Evidence authenticity | `RecordAttestation` requires an active verifier node with the `verification` capability, matching key id and the exact content digest (receipt/routing metadata excluded). Observations expose `independent-attestation` vs `producer-declared` and an attestation count; producer "verified" alone never becomes evidence | `TestAttestationValidationPaths`, `TestAttestationSeparatesEvidenceFromClaim`, hardening smoke |

Supporting hardening already in place: `Verify` checks per-source contiguity,
delivery/subscriber references, pending counters and attestation bindings;
`RetentionReport` reports age/event limits without deleting; `Backup`,
`VerifyBackup` and `RestoreBackup` use a sha256 manifest and refuse to write
into non-empty destinations; restore recovers corrupted logs.

## 11. V56b: authenticated native transport and read-only Observatory

V56b turns the durable store into a network-capable service without replacing
its contracts:

- **Native transport** (`internal/transport`): TLS with mutual
  authentication, ECDSA P-256 enrolled node certificates, a local CRL,
  proof of private-key possession during enrollment/use, sequence and replay
  rejection, bounded frames, per-subscriber topic/visibility scopes, and
  subscriber mailboxes. Per-request failures return an error frame and keep
  the connection open; rejected publishes do not consume a source sequence.
  Dead-lettering is per subscriber and releases only that subscriber's slot.
- **Observatory API** (`internal/observatory`): versioned read-only HTTP with
  operator endpoints (`/v1/observations`, `/v1/summary`, `/v1/status`) that
  include private/org visibility and identifiers, and public endpoints
  (`/v1/public/observations`, `/v1/public/summary`) that use opaque 32-hex
  tokens and omit sources, subjects, correlation IDs, payloads and routing
  metadata. Limits are bounded to 200, cursors are base64url positions,
  filters are exact/prefix, and `/v1/status` includes the store verification
  report.
- **CLI**: `aift transport ca|enroll|revoke|serve` and
  `aift observatory serve`. Enrollment writes node key/certificate files and
  prints the 64-hex key ID for `nervous node register`.

Verification is recorded in `tests/nervous-v56b-smoke.sh` (12 executed checks:
enrollment/key ID, public redaction of private IDs and secrets, operator
metadata visibility, public-only mode, bounded limit 400, public summary
count, revocation serial). The full suite passes, including `-race` for the
nervous, transport and observatory packages. See
[V56b-TRANSPORT-OBSERVATORY.md](V56b-TRANSPORT-OBSERVATORY.md) for the API,
test matrix, limitations and recovery runbook.

## 11a. V56c: signal contracts

`internal/signals` defines 17 versioned signal kinds on `aift.signal.v1`
(node enrollment/availability, capabilities, repository changes, objectives,
lease acquired/renewed/expired/revoked, execution started/interrupted/completed,
testing verified, architecture synchronized, service degraded/restored, and
release authorized). High-risk lease and release signals require an authorized
source plus an independent attestation from a different verification-capable
node with a matching content digest; producer-declared classification is not
sufficient, and a zero policy fails closed. `Store.Attestations` exposes
recorded attestations read-only.

See [V56c-SIGNALS.md](V56c-SIGNALS.md). Verification: 7 signal tests at 86.0%
coverage, 64 passing tests across nervous/transport/observatory/signals, full
suite and `-race` green (commit `15b6dfb`). Producer adapters, shadow
comparison, Symbiosis reconciliation and the Studio AI client remain next.

## 12. Non-claims and next increments

Non-claims for v1:

- Not a network transport: no sockets, HTTP, TLS, mTLS, node-to-node auth or
  roaming. It is a durable single-host log with an intake contract.
- No consensus, distributed coordination, partition tolerance claim or
  multi-writer locking.
- `key_id` binds identity in the store but does not prove possession of the
  private key at transport time.
- No retention/garbage collection, encryption at rest, payload signing, or
  end-to-end encryption.
- No execution authorization, scheduling or release authority; ULP-001 and
  Monolithic0de remain responsible for those.
- No automatic migration of existing producers or the diagnostic event bus.

## V57 slice — trust boundary and one store owner

Implemented and tested in this workspace: policy enforcement at durable ingest
for every producer path; ECDSA P-256 proof-of-possession with verifier
fingerprint binding and explicit producer self-attestation rejection; blocked
pending-verification state for high-risk signals; public projection exclusion
until independent verification; policy/evidence persistence across reopen
(including a fixed signal-policy path defect); per-caller operator/workspace
bearer tokens for the Observatory; and `aift federation serve`, which opens the
store once and shares it with transport and the HTTP Observatory.

Verification: full suite passes; race tests pass; nervous 76.7%, signals
83.7%, transport 66.9%, observatory 75.0% statement coverage; V56b smoke 12/12
and V57 integration 9/9. See `docs/V57-TRUST-BOUNDARY.md` for the correction
table, commands, limits and the remaining production gaps.

No production deployment, independent third-party rerun or distributed-safety
claim is made by this slice.

Next increments, in order:

1. Native transport adapter (length-prefixed or HTTP/2) with mTLS and proof of
   key possession, reusing this envelope and validation.
2. Producer migration with shadow publishing/dual-read comparison and a
   rollback plan; only then retire the diagnostic bus for those topics.
3. Retention/GC policy with explicit privacy and audit constraints, plus
   encrypted payload storage if payloads must remain private at rest.
4. Read-only Observatory API for ALIA/Studio AI and Tree of Life, with its own
   authorization and freshness policy.
5. Cross-node fan-out and partition/failure drills, with acceptance evidence
   before any distributed-operation claim.