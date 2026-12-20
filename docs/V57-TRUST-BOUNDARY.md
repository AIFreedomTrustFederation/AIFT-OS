# V57 — Signal Trust Boundary, Observatory Authorization, and One Store Owner

This document records the V57 slice that closes the four integration gaps named
in the V57 draft before additional producers are connected.

Scope: the native signal trust boundary, per-caller Observatory authorization,
and a combined transport/Observatory process with a single store owner. It is
not a producer integration, Symbiosis engine, memory graph, pulse, Cortex,
digital twin, or distributed-systems implementation.

## 1. Corrections to the reported gaps

| Reported gap | V57 correction | Evidence |
|---|---|---|
| Signal validation bypass | `Store.Publish` enforces the signal policy at the durable ingest boundary for every producer path (transport, CLI/nervous, internal adapters, replay). High-risk signals are staged blocked until independently verified; denied publishes return errors and do not consume sequence. | `internal/nervous/signal_policy.go`, `internal/nervous/nervous.go`; tests: unauthorized source, missing attestation, blocked delivery, all-kinds staged/unblocked. |
| Attestation possession not proven | Attestations now require the verifier's PKIX public key, a 64-hex fingerprint matching the registered verifier, and an ECDSA P-256 ASN.1 signature over the exact 32-byte event content digest. Producer self-attestation is explicitly rejected (`ErrSelfAttestation`), as are unknown verifiers, key-ID mismatches, missing proofs and bad signatures. Revoked verifier authority and replay are handled by the existing store/revocation paths. | `internal/nervous/attest.go`, `internal/nervous/attestation_proof_test.go`; tests for missing proof, wrong signature, key-ID mismatch, correct proof, self-attestation. |
| Observatory endpoints lack per-caller authorization | Operator and workspace endpoints require bearer tokens (constant-time comparison). Public endpoints remain optional-token. Health is unauthenticated. Public-only mode hides operator routes. Workspace routes use a separate token. | `internal/observatory/observatory.go` auth middleware; tests for 401 without/wrong operator token, 200 with token, public access without operator token, public-only behavior. |
| Transport and Observatory open separate exclusive stores | `aift federation serve` opens the store once and passes the same `*nervous.Store` to transport and Observatory. Both libraries support a caller-supplied store and do not close an external owner's store. | `internal/transport/transport.go`, `internal/observatory/observatory.go`; `TestObservatorySharesTransportStore`; `tests/nervous-v57-integration.sh` (9 checks). |

### Policy persistence defect found and fixed

The first persistence test exposed that `SetSignalPolicy` wrote
`signal-policy.json` relative to the process working directory instead of the
store directory, so a reopened store silently fell back to defaults. The write
now uses the store-scoped path. The test reopens the store, republishes a
high-risk signal without reconfiguring policy, and verifies verified evidence
and blocked-delivery unblocking survive restart.

## 2. Combined service and authorization

`aift federation serve` is the first combined entry point:

```text
aift federation serve \
  --store DIR --ca DIR --cert server.crt --key server.key \
  --addr 127.0.0.1:8443 --observatory-addr 127.0.0.1:8080 \
  [--crl DIR] [--policy-seconds 86400] [--public-only] \
  [--operator-token-env AIFT_OBSERVER_OPERATOR_TOKEN] \
  [--public-token-env AIFT_OBSERVER_PUBLIC_TOKEN] \
  [--workspace-token-env AIFT_OBSERVER_WORKSPACE_TOKEN]
```

Behavior:

- One store, one writer owner for the process; transport and HTTP Observatory
  share it. The process closes the store once on shutdown.
- Operator endpoints (`/v1/observations`, `/v1/summary`, `/v1/status`) require
  `Authorization: Bearer <operator token>`; missing or wrong tokens return 401.
- Workspace endpoints (`/v1/workspace/observations`, `/v1/workspace/summary`)
  require the separate workspace token.
- Public endpoints (`/v1/public/observations`, `/v1/public/summary`) are
  readable without the operator token and may optionally require a public
  token. `/v1/healthz` is unauthenticated.
- `--public-only` omits operator/workspace routes and does not require an
  operator token; requests to those routes are refused (401 without a token,
  404 with one because the routes are not registered).
- Transport mTLS, enrollment/revocation, scoped delivery and replay defenses
  remain as implemented in V56b. CRL distribution and token rotation are not
  implemented for the Observatory bearer tokens.

## 3. Verification performed in this workspace

Commands (repo root, branch `feat/federation-nervous-system`):

```text
go test ./...
go test -race ./internal/nervous ./internal/signals ./internal/transport ./internal/observatory
./tests/nervous-v56b-smoke.sh      # 12/12 checks
./tests/nervous-v57-integration.sh # 9/9 checks
```

Observed results:

- Full `go test ./...` passes.
- Race tests pass for nervous, signals, transport and observatory.
- Package coverage: nervous 76.7%, signals 83.7%, transport 66.9%,
  observatory 75.0% statement coverage.
- V56b smoke: 12/12 (including operator projection and bounded limits with
  the operator token).
- V57 integration: 9/9 (public-only health/public observations/operator
  401, public-token denial on operator routes, operator-token 200, public
  token on public endpoint, both public-only and operator-authenticated modes).
- New tests: attestation possession negatives (missing proof, wrong
  signature, key-ID mismatch, self-attestation), all-kinds staged/unblocked
  delivery, public projection exclusion before verification and inclusion
  after, policy/evidence persistence across reopen, Observatory token
  enforcement, shared store while transport is writable.

These are results from this workspace and branch. They have not been
independently rerun by a third party, and no production deployment or
external acceptance has been performed.

## 4. Remaining limits (unchanged by this slice)

- No native producer adapters or shadow publishing: Aetherion, Monolithic0de,
  ULP-001, worker/controller, Symbiosis, Cortex and AIFT-OS modules are not
  yet wired to these signals.
- No AIFT-Symbiosis synchronization engine, Living Memory graph, Living
  Pulse, Cortex integration or digital twin.
- No distributed consensus, cluster fencing, multi-writer safety, token
  rotation/revocation, CRL distribution to the Observatory, encryption at
  rest, or retention/compaction policy.
- The Federation remains a durable single-host log with exclusive ownership,
  not a consensus protocol or execution authority.
- High-risk signals do not grant execution or release authority; ULP-001 and
  Monolithic0de retain those responsibilities.
- No production acceptance claim without independent evidence and the
  controlled lifecycle in the V57 master prompt.

Next implementation order: producer adapters with shadow comparison and
rollback, then Symbiosis reconciliation against repository-change/verification
signals, then cross-node signal lifecycle and continuity drills.
