# Native Federation Scheduler — leased occurrences (increment 1)

Status: engine implemented and locally tested on `feat/living-federation-v58` /
not integrated into `main` / no handler registered / production not authorized
Package: `internal/nativesched`, read-only CLI `aift native-scheduler`
Machine-readable binding: `registry/native-scheduler/intelligence-roles.json`
Design source: AIFT-OS PR #249 (`docs/architecture/native-federation-scheduler/`,
head `ea1e145`), whose `aift.schedule.v1` schema this package enforces.

This document has two parts. The plain-language part says what exists and what
does not. The technical part is the contract a handler author or reviewer needs.

## Plain language

The Federation needs to run recurring work (observatory sweeps, acceptance
checks, Living Genome reconciliation, Living Memory upkeep, research) on its own
machinery instead of depending on outside chat products. This increment adds the
part that decides *when* a piece of work is due, keeps a durable record of each
due run, hands a run to a worker only under a Monolithic0de lease of at most ten
minutes, and refuses to call a run accepted until someone other than the worker
checks its receipt.

What it does today:

- Reads schedule manifests in the `aift.schedule.v1` format and rejects anything
  malformed, unknown or unsafe before it is stored.
- Turns interval, calendar, event, dependency and manual triggers into durable
  "occurrences", each with an identity derived from the schedule and the trigger,
  so the same run is never created twice.
- Gives each run to a worker only after Monolithic0de grants a fenced lease
  (600 seconds maximum). The lease is renewed while the work runs and released
  at the end.
- Checks the lease and the delegation again at every protected change a handler
  makes, records the intent before the change and the outcome after it.
- After a crash, retries runs that never touched anything and quarantines runs
  whose effect is unknown, so nothing is silently applied twice.
- Writes a receipt for every attempt and only moves a run to accepted when an
  independent verifier records PASS against that exact receipt.
- Publishes every state change to the Federation Nervous System outbox.

What it does not do yet:

- No worker process runs it. No handler for the five intelligence roles exists,
  so all five schedules are registered disabled and cannot be enabled.
- Standing delegation (ULP-002) is now on the v58 branch (PR #243, merged
  Dec 19) and the scheduler can use it through `StandingDelegation`. Nothing
  turns it on by default: a scheduler built without a delegation still denies
  every protected step, and no delegation for the scheduler has been granted.
- Receipts are not signed. Production identity binding is pending.
- It is a single-node scheduling root, not a replicated or consensus scheduler.

The five intelligence functions and their schedules:

| Role | Function | Schedule id | State |
|---|---|---|---|
| ALIA | Federation Observatory | `alia.observatory` | registered disabled |
| Hermes | Independent acceptance | `monolithic0de.acceptance` | registered disabled |
| Mysterion | Living Genome and integration intelligence | `living-genome.reconcile` | registered disabled |
| Booksmith | Living Memory | `booksmith.memory.reconcile` | registered disabled |
| Aetherion | Research and evolution | `aetherion.research` | registered disabled |

External ChatGPT and Claude scheduled tasks are transitional intelligence
services. They are not native Federation workers, and nothing in this package or
its registry represents them as running native schedules.

## Technical

### Reuse, not parallel systems

| Concern | Authority reused | Not added |
|---|---|---|
| Leases, fencing, mutation checks | `internal/monolithic0de` (`Acquire`, `Renew`, `Release`, `CheckMutation`) through the `LeaseAuthority` interface | no second lease issuer |
| Delegation | `Delegation` interface, default `DenyAll`; `StandingDelegation` reads ULP-002 grants from the same Monolithic0de store | no second identity issuer or auth system |
| Events | `internal/nervous` durable `Outbox` (envelope schema `nervous.EventSchema`, contract `aift.native-scheduler.event.v1`) | no second queue or bus |
| Schedule format | `aift.schedule.v1` from PR #249, profiles copied unchanged | no second registry format |

The occurrence store (`state.json` under the scheduler directory) is new durable
state, not a duplicate queue: it is the scheduler's own record of what is due,
claimed, executed and accepted. It uses the same write discipline as
Monolithic0de: an `O_EXCL` lockfile with 30 second stale takeover, then temp
file, fsync, rename and directory fsync. A corrupt file fails closed.

### Manifest validation

`DecodeManifests` rejects unknown fields. `Manifest.Validate` enforces every rule
of the schema, including: identifiers, revision ≥ 1, scope and risk enums,
1–32 unique capabilities, 0–64 dependencies, `provider: native`,
`timeoutSeconds` 1–3600, `leaseSecondsMax` 1–600, `maxConcurrent` 1–16 (and
exactly 1 for `controlled_write` and `release`), resource bounds, network policy,
missed-run policy coherence with `maxCatchUp`, `maxAttempts` 1–10,
`receiptRequired: true`, and 1–25 acceptance ids. Trigger fields that belong to
another trigger type are rejected. Calendar time zones must be IANA names
(`Local` is rejected) and are resolved from the embedded `time/tzdata`.
`ValidateSet` rejects duplicate ids, undeclared dependencies and dependency
cycles.

### Registry mutation

`Register`, `Enable` and `Pause` require a `Proof` (principal, lease id,
fencing). Each call asks the delegation for the operation and then checks the
proof with `CheckMutation` against scope `nativesched/registry` at revision
`aift.schedule.v1`. Revisions are immutable: re-registering the same revision
with the same digest is a no-op, a different digest is `ErrConflict`. `Enable`
requires a registered handler and registered dependencies, and sets the
materialization anchor to the current time, so enabling never back-fills runs.

### Occurrence identity and states

Occurrence id = `occ-` + sha256 of the JSON array
`[scheduleId, revision, triggerKind, triggerIdentity]`. Trigger identities:
interval and calendar use the RFC 3339 due instant; events use
`[publisher, eventId]` with a content digest (a replay with different content is
`ErrConflict`); manual runs use `[principal, idempotencyKey]`; dependency runs
use `[acceptedOccurrenceId, receiptHash]`.

States: `waiting` (dependencies not accepted), `queued`, `claimed`, `executing`,
`evidence_pending`, `retry_wait`, `quarantined`, `dead_letter`, `accepted`,
`failed`, `blocked`, `cancelled`. Only `Accept` with PASS reaches `accepted`.
Active (non-terminal) occurrences are capped at 256; admission past the cap is
`ErrBacklogFull`.

### Materialization and missed runs

`Materialize` walks enabled interval and calendar schedules from their cursor to
now. A clock that moves behind the cursor is journaled and never moves the cursor
backwards. Missed runs follow the manifest: `skip` admits none, `coalesce` admits
the latest one, `bounded_catch_up` admits at most `maxCatchUp` latest instants;
the rest are counted in `SkippedTotal`. Calendar gaps (spring-forward) follow
`gapPolicy`: `skip` drops the instant, `next_valid` uses the same distance past
the transition (02:30 in a 02:00→03:00 jump runs at 03:30). Calendar folds
follow `foldPolicy` (`first` or `second` occurrence of the wall time).

### Execution under a lease

`RunNext(ctx, holder, node)` claims the earliest eligible occurrence (respecting
`maxConcurrent` per schedule and skipping schedules without a handler) and
acquires a lease:

- scope `nativesched/<scheduleId>` when `maxConcurrent` is 1, otherwise
  `nativesched/<scheduleId>/<occurrenceId>`;
- TTL `min(leaseSecondsMax, 600)` seconds, renewal every TTL/3 with bounded
  renewals and a maximum lifetime of timeout + TTL;
- revision bound to the manifest digest;
- request ids derived from the occurrence and attempt, so a retried call is
  idempotent.

A lease denial puts the run in `retry_wait` for 30 seconds. A renewal failure
cancels the handler context. The handler runs with the manifest timeout and
panic recovery.

Handlers make protected changes only through `Guard.Mutate(operation, target,
effect)`. `read_only` schedules are denied. Otherwise the guard asks the
delegation, re-runs `CheckMutation` with the current lease and fencing, durably
records the intent, calls the effect with an idempotency key
(`occurrence/attempt/fencing/index`), and records the outcome. `Guard.Fence()`
exposes the lease id and fencing token so a backend that supports conditional
writes can reject stale holders itself.

Attempt outcome: an unresolved intent (recorded but no outcome) quarantines the
run; an attempt that committed a protected effect and then ended in error,
timeout or lease loss is also quarantined, because a retry would carry a new
idempotency key and apply the effect again; a completed handler moves it to `evidence_pending`; an error retries with
backoff (30 seconds doubling, capped at 30 minutes) until `maxAttempts`, then
`dead_letter`.

### Recovery

`Recover` finds `claimed` or `executing` runs whose lease has expired, or that
were never leased for 600 seconds. A run with an unresolved intent or a
committed effect is quarantined; a clean one is retried or dead-lettered by its attempt count.
Live leases are never touched.

### Receipts and acceptance

Every attempt writes a receipt (`aift.native-scheduler.receipt.v1`) with the
occurrence, schedule, revision and digest, attempt, holder, node, lease id,
fencing, timing, outcome, artifacts, tests, mutations and limitations. Its sha256
is stored as `ReceiptHash`. The receipt is unsigned and says so in its
limitations.

`Accept(occurrence, verifier, decision, receiptHash, evidenceHash, note)`
requires delegation `acceptance.record`, state `evidence_pending`, a verifier
that held none of the run's attempts, and an exact receipt hash match. PASS sets
`accepted`, fires dependency triggers and promotes waiting runs; FAIL and
BLOCKED set `failed` and `blocked`.

### CLI (read-only)

```
aift native-scheduler validate [--file PATH]   # default: the role registry's schedules
aift native-scheduler roles [--file PATH]      # role bindings, validated
aift native-scheduler status --dir DIR         # occurrence counts, journal check; never creates a store
```

Registration, enabling, dispatch and acceptance stay library operations that
need delegation and a lease; the CLI does not expose them yet.

### Standing delegation (ULP-002)

`StandingDelegation{Source: store}` allows an operation only when the principal
holds an active ULP-002 delegation that lists the operation and whose scope
covers `aift-os/nativesched/<resource>`. The resource is the schedule id for
registry and manual-run operations, the occurrence id for acceptance, and the
handler's target for `Guard.Mutate`. A grant for `aift-os/nativesched` covers
everything; a grant for `aift-os/nativesched/alia.observatory` covers one
schedule. Operations: `schedule.register`, `schedule.enable`, `schedule.pause`,
`schedule.run`, `acceptance.record`, and whatever operation names handlers pass
to `Guard.Mutate`.

### Journal

Every state transition appends a hash-chained journal entry.
`Store.VerifyJournal` detects tampering or reordering.

### Tests

`go test ./internal/nativesched/` covers: registered roles validate and stay
disabled, fail-closed manifests, unambiguous identities, registry mutations
needing delegation and a current lease, durable idempotent bounded
materialization, clock rollback, calendar gap and fold, dispatch under a
600 second fenced lease with independent acceptance, mutation boundary rechecks,
crash recovery (quarantine vs clean retry), event/manual/dependency triggers,
`dependsOn` waiting for acceptance, retries to dead letter and the backlog cap,
and durable Nervous System events. Tests use a real Monolithic0de store and a
real Nervous outbox in temporary directories.

### V14 authority reconciliation (required before commissioning)

AIFT-OS PR #252 (V14 atomic authority, open draft against `main`) establishes
that an authorization decision is not a commit. Against that standard, this
increment stands as follows. The scheduler merges onto the #252 head (e748ad1)
without conflict and its tests pass there; that is a compatibility check, not a
reconciliation.

| V14 requirement | This increment | Gap |
|---|---|---|
| Atomic protected mutation | `Guard.Mutate` calls `CheckMutation`, then the effect | Check-then-effect: a revocation between the check and the effect is not caught. Route `Guard.Mutate` through `ExecuteTransaction` (native or external-conditional) and use `ReconcileTransaction` for prepared intents |
| Durable temporal integrity | Cursor never moves backwards; lease expiry is Monolithic0de's | The occurrence store has no separate high-water anchor; adopt the V14 `maxSeenAt` / anchor discipline or read it from the lease store |
| Fencing | Fenced leases, fencing in every idempotency key | None known |
| Revocation | `StandingDelegation` denies the next check after a ULP-002 delegation or principal is revoked; renewal failure cancels the handler | Scheduler leases are ULP-001 leases without a delegation id, so revoking a delegation does not revoke a lease already held; acquiring through `AcquireAuthenticated` and executing through transactions closes this |
| Restart recovery | Orphans quarantined or retried by intent record | Map prepared V14 transactions into the quarantine decision |
| Idempotent occurrence identity | Deterministic occurrence ids | None known |
| Independent acceptance | Verifier must differ from every attempt holder, exact receipt hash | None known |
| Signed receipts | Unsigned | Carry the signed V14 transaction receipts and sign the attempt receipt |

No existing schedule, native or external, is disabled by this change.

### Known limits and next eligible steps

1. Grant scheduler delegations and acquire leases through ULP-002 (`AcquireAuthenticated`) so a revoked delegation also revokes held leases.
2. Add a daemon loop (`Materialize`, `Recover`, `RunNext`, `DrainEvents`) in
   `aiftd`, and mutation commands once delegation is wired.
3. Register a first read-only handler (ALIA observatory) and its independent
   acceptance path before any write-risk handler.
4. Sign receipts with the production identity once it exists.
5. Bound retention of terminal occurrences (currently kept indefinitely).
6. Integrate into `main` through the normal v58 integration review.
7. Complete the V14 reconciliation above once #252 is independently accepted.
