# Monolithic0de — ULP-001 Universal Lease Protocol (increment 1)

Status: integrated / locally verified / production not authorized
Version: 0.1.0
Module: AIFT-OS `internal/monolithic0de` + `aift monolithic0de` CLI
Manifest: `manifests/monolithic0de.module.json`

## What is implemented

ULP-001 is the first operational capability of Monolithic0de. Every protected
engineering operation must present an authenticated, scope-bound, fenced lease
at the mutation boundary. The lease is enforced by code, not by an automation
prompt.

- Atomic, exclusive lease acquisition per resource scope; concurrent acquirers
  produce exactly one winner (verified with 32 goroutines).
- Standard lease duration exactly 600 seconds; explicit shorter TTLs are allowed,
  longer TTLs are rejected.
- Monotonically increasing fencing tokens per scope; tokens are never reused,
  including after expiry, release or recovery.
- Source-revision binding: a lease records the revision and the mutation boundary
  rejects a mismatch.
- Explicit bounded renewal (default 3 renewals) and maximum absolute lifetime
  (default 3600s); renewals beyond either bound are rejected.
- Automatic expiry and recovery: elapsed leases are terminal, their scopes are
  free, and new leases receive a fresh fencing token. Recovery is idempotent and
  durable across process restart.
- Idempotent acquisition by request id (identical parameters return the original
  lease); replay with different parameters under the same request id is rejected.
  Renew/release are likewise idempotent by request id.
- Stale-holder rejection: wrong holder, stale fencing, released/expired leases,
  superseded scopes and expired-at-boundary mutations are all denied.
- Fail-closed corrupt store: a corrupt or truncated state fails closed on open.
- Append-only, hash-chained audit of every ownership transition (acquire,
  renew, release, expire, recover); tampering is detected by verification.
- Read-only status/inspect/audit do not require a lease.
- Durable state with atomic writes (temp + fsync + rename + directory fsync) and
  a cross-process lock with stale takeover for hard-killed workers.

## Mutation boundary

`Store.CheckMutation` is the enforcement point: it re-evaluates expiry and requires
an active, unexpired, correctly held, correctly scoped lease whose fencing token
equals the current scope fencing and whose revision matches. A non-allowed decision
must stop the mutation. The native boundary enforces this; enforcement over
external systems is not claimed until their direct bypass paths are demonstrably
restricted.

## Verification evidence

- `go test ./internal/monolithic0de/` — 12/12 pass, covering: exactly 600s,
  concurrent exclusivity, expiry during execution/stale fencing, bounded renewal
  and lifetime, wrong holder/scope/revision/stale fencing, duplicate request
  idempotency, replay conflicts, release idempotency, durable recovery across
  restart, corrupt-store fail-closed, audit chain/tamper detection, idempotent
  expiry recovery, and read-only operations without a lease.
- CLI smoke (`/opt/data/aift/monolithic0de-cli`): acquire/check valid, stale
  fencing denial, renew, conflicting acquisition denial, early release, reacquire
  fencing 2, status counts, audit verification with renew/release entries, short
  TTL expiry denial, recover, and corrupt-store fail-closed — all pass.
- `go build ./...` and `go vet` clean.

## CLI

```
aift monolithic0de status
aift monolithic0de node list
aift monolithic0de lease acquire --holder validator:alice --scope repo:astra --revision rev1
aift monolithic0de lease inspect --id ID
aift monolithic0de lease renew --id ID --holder validator:alice --fencing N
aift monolithic0de lease release --id ID --holder validator:alice --fencing N
aift monolithic0de lease check --id ID --holder H --fencing N --scope S --revision R
aift monolithic0de recover
aift monolithic0de audit --limit 50
```

State directory: `--dir DIR` or `AIFT_MONOLITHIC0DE_DIR` (default
`monolithic0de-state`). The directory is tightened to 0700; state is 0600.

## Deliberately not claimed in this increment

- Distributed replicated authority, consensus membership, partition tolerance and
  quorum behavior (single-node durable authority only).
- The native work queue, identity integration, UXI, and Compose
  install/config/upgrade/rollback/backup/restoration/removal lifecycle.
- Lease-aware integration with the VPS sovereign broker/worker (the next
  gateway increment) and enforcement over external systems whose bypass paths
  are not yet restricted.
- Backup/rollback/restoration drills and offline acceptance suites (next increments).

These are recorded in the ledger; they are not implied as working.

## 1b. Worker lease reconciliation (increment 1b)

The existing AIFT-OS automation/remote-worker lease (240s attempt, 30s renewal,
300s hard timeout, SQLite WAL queue, controller-authoritative protocol) is
reconciled under ULP-001 rather than left as a competing authority. A worker
attempt is now a **child lease** of a 600s ULP engineering lease:

- The attempt scope must be a child scope (`parent.Scope + "/..."`), the holder
  and revision must match the parent, and the parent must be active, unexpired
  and at the recorded fencing token.
- Attempt TTL is capped by `min(requested, 240s, parent remaining)`; renewals are
  capped the same way, so an attempt can never outlive its engineering lease.
- Renew, release and mutation checks on a child revalidate the parent; a released,
  expired, superseded or fencing-moved parent denies with
  `parent_not_active`/`parent_stale`/`parent_expired`/etc. A plain lease without a
  parent is not a valid worker attempt (`CheckWorkerMutation` → `missing_parent`).
- The parent remains the single authorization authority; the attempt is execution
  ownership only. The controller/worker wiring is the next increment; the policy,
  CLI (`lease acquire --parent ...`, which derives `<parent scope>/worker`) and
  enforcement are implemented and tested.

Evidence: 18/18 `go test ./internal/monolithic0de/` (12 ULP gates + 6 worker
reconciliation gates: 240s cap, parent-remaining cap, parent fencing/revision
gating, stale/expired parent denial, child-scope enforcement, missing-parent
rejection, renewal cap); CLI parent/child smoke passes. Canonical inventory:
`docs/monolithic0de-capability-inventory.json` (repository ownership, exact
revisions, paths, interfaces, tests, status, dependencies, gaps, reuse mapping,
and the acceptance-cycle plan).
