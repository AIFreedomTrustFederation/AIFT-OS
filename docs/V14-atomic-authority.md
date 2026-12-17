# V14 — Atomic Sovereign Authority: remediation candidate

Status: executable remediation candidate on branch `remediation/atomic-authority-v14`.
This is **not** independent acceptance, a merge, a production deployment, or a
commissioned authority. PR #243 remains unaccepted at `24e750c1150ffa0da6bec81d91662bb219ed801c`;
the original vulnerable candidate and its V13 evidence are preserved.

## Problem

V13 proved that a signed authorization decision is not a commit. `AuthorizeTransaction`
could return a receipt, the caller could revoke or expire the lease, and a later
external write could still succeed. A backward clock jump could also reactivate an
expired lease because expiry depended on the current wall clock and no durable
high-water mark existed.

## Execution classes

| Class | Enforcement implemented here | Atomicity claim |
|---|---|---|
| Native transactional resource | Lease validation, exact revision, operation/scope/principal checks, resource mutation, transaction record and receipt are written in one store critical section | Full atomicity for resources governed by this store |
| External conditional resource | Durable prepared intent, resource compare-and-swap (revision/value), commit under the store lock, reconciliation from the actual resource state | Atomic only where the resource enforces the conditional write; the store lock is the linearization point for a single issuer |
| External non-compatible | Denied with an explicit `non_atomic_resource` result; no mutation and no atomicity claim | None; explicit limitation |

GitHub, external APIs and remote deployment systems are not automatically
participants in an AIFT-OS transaction. They must expose conditional writes,
fencing or equivalent resource enforcement. A caller-supplied identity, a signed
authorization response, or a cached decision is not a commit permission.

## Transaction linearization

`POST /ulp/v2/transactions/execute` (HTTP) and the `ulp_transaction_execute` MCP
tool are the mutation path. The handler:

1. Authenticates the principal.
2. Validates the lease under the store lock: active, unexpired, holder, fencing,
   scope, exact revision, scope fencing, parent delegation, delegation operations
   and the requested operation.
3. Resolves idempotency before the current resource revision, so a replay of a
   committed intent does not fail as a stale revision.
4. For native resources, applies the mutation and writes the transaction,
   receipt and audit entry in the same state write.
5. For external conditional resources, writes a prepared intent, revalidates under
   the lock, performs a resource CAS, and commits the receipt. A crash after the
   CAS but before the state write leaves a prepared intent; `ReconcileTransaction`
   resolves it from the resource's actual revision/value (committed, aborted, or
   unknown).
6. For non-compatible resources, records an aborted transaction and denies without
   mutation.

A mutation that linearizes before revocation may complete under its transaction
contract. A mutation that has not linearized must not commit after effective
revocation. The store critical section is the linearization point for a single
issuer. Remote APIs without a conditional/fencing interface remain outside the
atomic guarantee.

## Temporal integrity

- Durable `maxSeenAt` high-water mark and authority epoch in the state and in a
  separate `temporal.json` anchor.
- Before every transition, the anchor and high-water mark are aligned. A backwards
  jump beyond the 2-minute skew enters restricted recovery: every active lease is
  revoked, the epoch increments, and the issuer denies new leases and executions
  until an operator explicitly acknowledges a trusted clock correction.
- Expired and revoked leases are terminal. They are never moved back to active by
  a rollback, restart or state restore. `ResolveRecovery(true)` clears the
  restricted flag and re-anchors time but never reactivates leases.
- `mutate` persists terminal transitions and the anchor even when a transition is
  denied (for example expiry), so a later restart cannot undo it or trust an older
  clock.
- The anchor is a separate file from the state. Restoring an older `state.json`
  while preserving the newer anchor is detected and fails closed. A backup that
  restores both the state and the anchor to an older pair must be treated as a
  trusted-state restoration incident, not a normal rollback.

## Crash consistency

- Native: one state write contains the resource mutation, transaction, receipt and
  audit entry. Crash before the write = no mutation; crash after = committed with
  a verifiable receipt.
- External: prepared intent is durable before the CAS; the CAS and commit are in a
  second critical section. A crash between the CAS and the state write leaves a
  prepared intent and a resource at the new revision; reconciliation distinguishes
  committed, aborted (resource still at expected revision) and unknown (neither).
- Duplicate idempotency keys return the original outcome; the same key with
  different parameters is rejected.

## Tests

`internal/monolithic0de/execution_test.go` adds 14 executable test functions covering:

1. native atomic commit, receipt verification and idempotent replay;
2. execution after revocation denied without mutation;
3. expiry before commit denied without mutation;
4. clock rollback after expiry fails closed and recovery does not resurrect the lease;
5. parent revocation denies the delegated child;
6. driver substitution denied;
7. external conditional commit, stale revision rejection and file state;
8. non-atomic external resource denied without mutation;
9. concurrent commits and revocation, including denials after revocation;
10. stale fencing and concurrent lease issuance;
11. external crash reconciliation for a committed and an aborted prepared intent;
12. stale state restoration guarded by the temporal anchor;
13. revocation during concurrent commits (no commit after effective revocation);
14. the full regression set under `-race`.

Run:

```sh
go test ./internal/monolithic0de/ -count=1
go test -race ./internal/monolithic0de/ -count=1
go vet ./internal/monolithic0de/
go test ./...
```

## Residual limitations and required decisions

- This is a single-store implementation. It is not distributed consensus, quorum
  issuance or partition-safe multi-node authority; cross-issuer rejection is not
  consensus.
- Remote APIs must support conditional writes/fencing. The store cannot make a
  non-conditional external service atomic.
- The anchor must be protected from state-snapshot restoration. Backups that
  restore state and anchor together need an operational trust procedure.
- Independent non-author acceptance, VPS broker repair, FUIP negative tests,
  sovereign-node commissioning, distributed-authority testing and WinNation
  recovery are separate V14 workstreams and are not claimed here.
- Monetary eligibility remains disabled. No wallet, capital, approval, issuance or
  monetary activation was performed.