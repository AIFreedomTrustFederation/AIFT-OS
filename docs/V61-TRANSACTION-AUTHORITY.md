# V61 — Native Transaction Authority: Engineering Receipt

- Directive: V61 — Native Transaction Authority, Operational Commissioning and Sovereign Intelligence
- Branch: `feat/living-federation-v58`
- Code HEAD: `596c395` (V60 PR #240 merge: `ad3b3cd`; transaction grant/receipt commit: `1b265b3`; receipt/recovery tests: `596c395`)
- Scope: reconcile V60 PR #240, complete the blocked upgrade/restore/recovery/destructive-removal paths with scoped native transaction grants, and add durable journaling/receipts.

## P0R — V60 PR #240 reconciliation

- PR #240 head: `4409f834d11ee0f2d48dc7bf4e272c4fe28a829b`, state OPEN upstream, base `b1d59f6`.
- The PR was fetched and merged locally as merge commit `ad3b3cd` on `feat/living-federation-v58`; it is not yet merged through GitHub.
- PR #240 correctly made compound operations fail closed on a single-revision ULP lease and tightened scope/operation/revision binding. Its deliberate restrictions were preserved: ULPAuthorizer still denies upgrade/restore/recover/destructive removal.
- The V61 increment adds a separate `TransactionAuthorizer` and durable grant so those paths can proceed without weakening the fail-closed single-lease behavior.

## Transaction authority implemented

- `TransactionGrant` names holder, scope, module, source revision, target revision, operation set, fencing, lease ID/parent, issue/expiry. It is issued only after `CheckMutation` confirms an active lease bound to the exact source revision; expiry is capped by the lease.
- `TransactionAuthorizer` re-checks the underlying lease at every mutation boundary, including holder/scope/fencing/revision, parent/worker checks, operation coverage, source revision, and target revision when supplied.
- Journal: append-only JSONL per transaction with previous-hash chaining, fsync, begin/commit/abort entries and a receipt (`*.jsonl.receipt.json`) containing the transaction ID, grant, source/target, entry count and journal head hash.
- Upgrade: validates source/target and grant before backup/staging; persists a transaction marker before mutation; commits on success; records abort/rollback on failure and restores the verified pre-upgrade backup on post-start failure.
- Restore/recover: validates the grant against current source and backup target, persists a recovering marker, restores into the target state directory, starts the restored revision when authorized, and commits the journal/receipt.
- Destructive removal: requires separate `remove-data` coverage in the same grant; otherwise it fails closed. Backups and software removal records are retained.
- CLI: `aift modules ... --grant <grant.json> --ulp-store <store>` supplies a transaction grant; compound operations without a grant still fail closed. Read-only commands remain lease-free.

## Tests and evidence

Command: `go test ./internal/modulectl/ -count=1`

Result: **48/48 PASS, 0 failures, 0 skips** (about 142 seconds, including real supervised start/stop cycles and transaction drills).

Additional: `go test ./cmd/aift/ -count=1` passes, including a CLI upgrade with a real transaction grant and the existing missing-grant/denial tests.

Covered transaction cases:

- successful upgrade with commit journal and receipt;
- failed post-start upgrade rolling back to a healthy old revision with journal abort/rollback;
- wrong target/operation/revision denied before backup or state mutation;
- restore to old revision with commit;
- interrupted restore marker recovered under a restore/recover grant;
- destructive removal with separate remove-data coverage, data deletion and backup retention;
- single-revision ULP leases still deny compound operations.

## Explicit non-claims

- Not `INTEGRATION_VERIFIED` with production nodes; not `PHYSICALLY_COMMISSIONED`; not `INDEPENDENTLY_VERIFIED`; not `PRODUCTION_AUTHORIZED`; not `PRODUCTION_OPERATIONAL`.
- Transaction authority is local to an AIFT-OS lifecycle root and its Monolithic0de store. It does not by itself provide multi-node quorum, partition safety, cross-node fencing, receipt signing or independent third-party acceptance.
- The upstream PR #240 remains open; this branch contains a local merge and further work, not a GitHub merge.
- P2 Nervous System producer adapters, P3 Aetherion native engineering, P4 Monolithic0de agency, P5 Symbiosis/Living Memory, P6 operational commissioning and P7 experience unification are not completed by this receipt.
