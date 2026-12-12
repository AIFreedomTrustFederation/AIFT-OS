# Federation Network V46 — repository integration

Status: documentation candidate only; no implementation, deployment, governance change or acceptance implied. Canonical infrastructure design: [V46 architecture (pinned)](https://github.com/AIFreedomTrustFederation/VPS/blob/d2a0b03fc21d631eb5a93170c9842f69fe441576/docs/federation-network-architecture.md). Coordination: [ledger #82](https://github.com/AIFreedomTrustFederation/www.aifreedomtrust.com/issues/82). Existing V45 authority, protected integration and release holds remain binding.

## Existing evidence

Existing main has federation_automation/remote_protocol.py and remote_worker.py: Ed25519 request signing, allowlisted source_verify, supervised child and receipt; scheduler and evidence/continuity source also exist. See docs/federation-automation-worker.md. Source presence is not live multi-host acceptance.

## Repository responsibility and next acceptance

Own Hermes worker/controller, job leases, fencing, signed manifests, capability scheduling, policy and independent receipts. Reuse these interfaces; do not create a new queue or grant arbitrary remote shell. P1: reuse identity/enrollment and read-only health; P3: dispatch one authorized bounded job on another physical host; test lease expiry, cancellation, replay, duplicate effects and resource limits. P4: prove quorum/partition behavior before stateful failover. Existing PR #221 is the staging path; preserve all existing acceptance and policy gates.

## Integration requirements

Use existing interfaces and avoid competing orchestration, identity or storage services. Signed scoped grants; least privilege; finite resource ceilings; independent acceptance at exact commit; negative tests; real physical-node proof before claiming distributed operation. No secrets, personal data or private topology in public evidence. Spending, incentives and reserved release decisions remain A3. No new PR or deploy authorized. Reconcile this note against the current branch before integration. Existing PR checks and reviews must be refreshed at the new head. Rollback: revert this documentation-only commit using the normal protected workflow.
