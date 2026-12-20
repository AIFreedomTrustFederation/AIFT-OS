# V16 — Native Federation Authority: temporal witness and crash recovery

Status: candidate implementation, local verification only. Not independently accepted, deployed, commissioned or activated.

## 600-second authorization ceiling

Monolithic0de ULP-002 issues standard leases of exactly 600 seconds. Acquisition, delegation and renewal paths enforce the cumulative lease cap; a delegated/child lease cannot exceed the parent's remaining lifetime, and renewal cannot extend cumulative lifetime beyond 600 seconds. A validation decision is informational and is not a transferable execution capability.

Verified by the ULP-002 acquisition/renewal/delegation tests and the corrected 600s error text. This is the lease-authority invariant; infrastructure deployment, scheduled execution and delegated-agent actions must continue to route through the same lease-bearing execution path.

## Independent temporal witness

`temporal-witness.json` is separate from `state.json` and `temporal.json`. It records the witness max time, epoch, mutation sequence and SHA-256 of the committed state. Under the store lock, every mutation re-anchors the witness after the state/anchor commit.

- Witness ahead of state (higher seq/time/epoch): the store enters restricted recovery, revokes active leases and rejects mutations. This detects a simultaneous rollback of state and anchor while the witness survives.
- State ahead of witness (higher seq): treated as a crash between state and witness commit; the next successful mutation re-anchors the witness.
- Missing witness with `RequireWitness` (default): `Open` fails closed; an existing state without a witness is not silently trusted. Explicit migration requires `OpenWithOptions(..., AdoptMissingWitness:true)`.
- Corrupted/unreadable witness: restricted recovery / fail closed.

Threat model and limit: the witness must be stored on independent, operator-controlled storage. If an attacker can roll back the entire volume including the witness, this local witness cannot detect it; that requires the replicated/quorum witness described in V16 §3. The implementation does not claim rollback resistance beyond the single-node independent-witness threat model.

## Real process termination and recovery

`TestRealProcessTerminationRecovery` builds a helper test binary with the `aift_crash_test` tag and kills the real helper process with SIGKILL at three external-conditional transaction boundaries:

1. after the durable prepared intent, before the external resource write;
2. after the external conditional write but before the state/receipt commit;
3. after the state/receipt commit.

The parent reopens the store, reconciles the prepared intent, and verifies the resource revision and receipt:

- before the external write: transaction aborts, resource unchanged, no receipt;
- after the external write: reconciliation commits the resource and now issues a signed receipt (this fixed a real gap where recovery committed without a receipt);
- after the state/receipt commit: the committed transaction and verified receipt are preserved.

The helper uses a genuine `SIGKILL`, not an injected error. Remaining gap: every native/atomic and other durable boundary is not individually terminated in this test; the external-conditional prepare/write/commit boundaries are covered.

## Remaining V16 work

- Distributed witness/quorum, replicated journals and partition-aware fencing across independent nodes.
- VPS broker/worker enrollment, exact-revision execution, signed receipts and remote acceptance integration.
- FUIP/FIAM/Identity Center authorization matrix and cross-tenant isolation tests.
- Node commissioning software for Termux/Linux/desktop with the five-state evidence distinction.
- Independent non-author acceptance, production commissioning and separate monetary authorization (still disabled).
