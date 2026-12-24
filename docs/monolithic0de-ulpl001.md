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
- Fail-closed missing state: if `state.json` is gone while the temporal anchor or
  witness shows earlier history, open fails with `ErrStateMissing` instead of
  starting a new genesis state (which would erase the audit log and restart scope
  fencing). Restore the state from backup, or remove state, anchor and witness
  together to start a new store deliberately.
- Temporal witness check: every mutation compares the witness with the state as
  read from disk, before it increments the mutation sequence. A witness ahead of
  the state is a rollback (`ErrTemporalWitnessAhead`); a witness at the same
  sequence whose state hash differs means the state was edited
  (`ErrTemporalWitnessMatch`). Both leave the store restricted. A state one or
  more mutations ahead of the witness is a crash between commits and is
  re-anchored. Witnesses written before the `hashFormat` field existed are not
  hash-compared; the next mutation rewrites them in the current format, so a
  store that has not mutated since the upgrade has a one-mutation window in
  which a same-sequence edit is not caught. The witness is not keyed: someone
  who can rewrite the witness as well as the state can recompute its hash.
  Keeping the witness on separate storage (`OpenOptions.WitnessPath`) limits
  that.
- Unreadable anchor: a `temporal.json` that exists but cannot be parsed may hide
  a higher high-water mark or a restricted flag, so the next mutation restricts
  the store (`temporal_anchor_unreadable`, `ErrRestricted`) and rewrites the
  anchor with that state. `ResolveRecovery` is the way back.
- `ResolveRecovery` acts only on a restricted store (the state or the anchor
  restricted, or the anchor unreadable). On a healthy store it returns
  `ErrNotRestricted` and writes nothing, so it cannot re-anchor the witness to
  a state that was never checked. A missing anchor is
  not treated this way: a new store has none until its first commit, and the
  witness still guards an existing one.
- Append-only, hash-chained audit of every ownership transition (acquire,
  renew, release, expire, recover); tampering is detected by verification.
  Verification also requires the chain to start at the genesis value and the
  state's chain tip and sequence counter to match the newest entry, so entries
  removed from either end of the log are reported. The chain is unkeyed, so a
  consistent rewrite of the whole log and state is outside what verification
  alone can detect.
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
- Cross-node backup/restoration drills and offline acceptance suites (next increments). Single-node verified backup and a restore drill exist; see "Verified backup" below.

These are recorded in the ledger; they are not implied as working.

## Verified backup and restore drill

`aift monolithic0de backup --out DIR [--dir DIR]` (`Store.Backup`) copies
`state.json`, `temporal.json` and the temporal witness into an empty 0700
directory, under the store lock, as 0600 files, and only when the audit chain
verifies. `manifest.json` is written last. It holds the schema
(`aift.monolithic0de.backup.v1`), the mutation sequence, the audit sequence and
tip, and a SHA-256 per file. `aift monolithic0de verify-backup --backup DIR`
(`VerifyBackup`) checks the hashes, opens a scratch copy, verifies its audit
chain, and checks that it matches the manifest and is not restricted.

Restore by opening the backup's own copy in a new directory, after retiring the
old one. Copying an older backup's state and anchor next to a live witness that
has moved on is a rollback. The witness check refuses it
(`ErrTemporalWitnessAhead`, or `ErrTemporalWitnessMatch` when the witness is
one mutation ahead) and leaves the store restricted.
`internal/monolithic0de/backup_test.go` exercises the backup, the
fresh-directory restore, both refusals, tampering, a missing manifest, a
non-empty destination and a broken audit chain.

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

## 1c. PR #239 — attempt cleanup and authenticated lease fixtures (integrated)

PR #239 (`fix/monolithic0de-worker-attempt-cleanup`, head `2ab8b8a94908cf78668090d6ecfe47a65985a3a4`) was reviewed and merged into `feat/monolithic0de-ulpl001` as squash commit `be2c06b783b446989603017ad34f354103374224` (2026-12-15).

Changes:

- `remote_worker.py` resets per-attempt lease/control references before each attempt and releases the lease held for the current attempt in `run_once`'s `finally`, so a previous attempt cannot be released after a new one starts.
- `test_ulp_gate.py` uses generated worker keys and a real lease-gate fixture; it verifies the old attempt remains authorized when a new attempt starts, the current attempt is released after finish, parent loss aborts before finish, and stale child cleanup/revocation behavior is enforced.
- The hosted workflow builds the exact-source native lease CLI with `GOPROXY=off`/`GOSUMDB=off`/`GOTOOLCHAIN=local`, runs `go test ./internal/monolithic0de/`, and runs no-skip Python gates: ULP gate + fixture lifecycle (minimum 10 tests, any skip fails) and the signed remote-worker suite (no skips). App/live producer evidence jobs remain gated to main/dispatch or non-PR contexts; their skip on a pull request is explicit, not a passing acceptance.

Independent local verification on the merged commit:

- `go test ./internal/monolithic0de/` — pass (18/18).
- `go test -race ./internal/monolithic0de/` — pass.
- `go test ./...` — full Go suite pass.
- No-skip ULP gate + fixture lifecycle — 10/10, 0 skipped.
- No-skip remote-worker suite — 24/24, 0 skipped.
- CLI build and Monolithic0de status smoke pass.

The two PR-hosted checks reported `SKIPPED` are the main/dispatch-only app-worker acceptance and live producer evidence jobs; they are not claimed as passes. The no-skip gates that apply to this pull request passed.

Status: integrated / locally verified / not production authorized. Compose lifecycle, distributed execution, Aetherion general-purpose agent work and the full acceptance cycle remain open (see the capability inventory).
