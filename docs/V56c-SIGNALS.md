# V56c — Versioned Native Signal Contracts

Status: implemented on branch `feat/federation-nervous-system`.
Signals are events; they do not grant execution or release authority.

## 1. Signal catalog

`internal/signals` defines 17 kinds on contract `aift.signal.v1`, topic
`signals.<kind>`:

- Node lifecycle: `node.enrolled`, `node.available`
- Capability and repository: `capabilities.registered`, `repository.changed`
- Objectives: `objective.defined`
- Leases: `lease.acquired`, `lease.renewed`, `lease.expired`, `lease.revoked`
- Execution: `execution.started`, `execution.interrupted`, `execution.completed`
- Verification and synchronization: `testing.verified`, `architecture.synchronized`
- Service state: `service.degraded`, `service.restored`
- Releases: `release.authorized`

Every envelope carries the existing nervous schema, source, per-source sequence,
classification, visibility, occurred-at and content digest rules. Signals use
the same durable store, delivery, scopes, checkpoints and Observatory
projection; no parallel event log is introduced.

## 2. Authorization and evidence

High-risk signals — `lease.acquired`, `lease.revoked`, `release.authorized` —
require:

1. a source listed in the policy's `AuthorizedSources`, and
2. an independent attestation by a different, active, verification-capable node
   whose digest matches the event content digest.

A producer-declared `verified` classification is not sufficient. A producer
self-attestation is rejected by the store when the producer lacks the
`verification` capability. `DefaultPolicy` fails closed: a zero `Policy`
authorizes nobody and requires an explicit high-risk attestation policy.

`Store.Attestations(eventID)` exposes the recorded independent attestations
(read-only) for Observatory and audit use.

## 3. Verification performed

- `go test ./internal/signals` — 9 tests pass, 83.7% statement coverage.
- `go test ./...` — full suite passes.
- `go test -race ./internal/signals ./internal/transport ./internal/observatory ./internal/nervous` — passes.
- Coverage across the four packages: nervous 76.7%, transport 66.9%,
  observatory 75.0%, signals 83.7%.

Tests cover: all 17 kinds build/publish/deliver/ack; high-risk authorization
and independent attestation; producer-only rejection; non-high-risk no
attestation; unknown kind and topic/kind mismatch; scoped delivery (lease vs
available); and zero-policy fail-closed behavior.

## 4. Limitations and next

- No producer adapters or shadow publishing yet: Aetherion, Monolithic0de,
  worker/controller and Symbiosis are not wired to these contracts.
- No transport-level signal tests beyond reuse of the existing publish/deliver
  path; signal envelopes use the same frames.
- No lease/release authority implementation, scheduler, UI or cross-node
  lifecycle for signals.
- No automatic attestation service, verifier registration workflow or key
  ceremony for verifiers.
## 5. V57 additions: proof of possession and policy at ingest

Attestations now require a PKIX public key and ECDSA P-256 ASN.1 signature
over the exact 32-byte event content digest, with the key fingerprint bound to
the registered verifier. Producer self-attestation, missing proofs, wrong
signatures and key-ID mismatches are rejected; unauthorized sources and
missing independent attestation are rejected at `Store.Publish`, so high-risk
signals are staged blocked and are not deliverable or publicly represented
until verified. Policy and evidence state persist across reopen; a
signal-policy path defect (relative instead of store-scoped write) was found
by that test and fixed.

See `docs/V57-TRUST-BOUNDARY.md` for the full correction table, combined-service
behavior and remaining limits.

- Next: producer adapters with shadow comparison and rollback, then Symbiosis
  reconciliation against repository-change/verification signals, then a
  cross-node signal lifecycle through the transport.
