# HFC — Federation node integration standard (candidate v1)

Recorded 2026-12-26. Scope: incremental adoption by sovereign Federation repositories. AIFT-OS coordinates; it does not absorb their authority. ALO’ha guides voluntary participation. This is a proposed standard, not a claim of federation-wide installation or production readiness.

## Evidence baseline

Operator-supplied acceptance reports record the following two-node pilot. They are historical observations, not independently fetched signed receipts or current liveness. Raw reports, account details, device paths, live public-key fingerprints and credentials are intentionally omitted from this public repository.

| Stage | Observed acceptance | Remaining work |
|---|---|---|
| HFC-001 | Dedicated Google Drive OAuth transport, both nodes | Renewal and outage testing |
| HFC-002 | Bidirectional publication, readback, peer download and SHA-256 integrity | Native transport migration |
| HFC-003 | Synchronization installation and manual tests on both nodes; Termux startup hook installed | Actual startup-trigger, periodic and outage acceptance |
| HFC-004 | Ed25519 local signatures, fingerprint comparison and reciprocal persistent peer pins | Native enrollment, revocation and rotation acceptance |
| HFC-005 | One Termux-signed fixed SHA-256 workload, cloud verification/execution/result signature, Termux verification and independent recomputation | Replay, duplicate, crash, expiry and negative tests; durable queue |
| Android | Existing lifecycle workers preserved; ADB reconnecting | Restore and separately verify ADB and app continuity |

Evidence report families: AIFT-INTEGRATED-BRIDGE-V4, AIFT-AUTONOMOUS-SYNC-V2, AIFT-IDENTITY-V1, AIFT-MUTUAL-TRUST-V1, AIFT-COMPUTE-PILOT-V1. The successful end-to-end compute pilot concluded at 08:21 UTC on 2026-12-26. It was manually triggered; no always-on worker, native authorization or distributed inference was demonstrated.

## One control plane, multiple interchangeable providers

- GitHub: canonical reviewed source and versioned release manifests; branch-local proposals, exact-head checks and independent acceptance. No raw node diagnostics or credentials in public source or Actions logs.
- AIFT-OS: reuse the existing CLI, Federation Nervous System, automation queue, remote worker, receipt ledger and evidence signer. Do not build a second permanent queue, identity authority or scheduler.
- Termux: mobile operator/edge node; preserve existing supervisor, guardian, ADB guardian and startup dispatcher. Do not increase swap or restart workers as a side effect of adoption.
- Google Cloud Shell: optional intermittent development/compute node; persistent local state when available, not an always-on executor. Use the already commissioned private Drive transport as a transitional adapter, not the canonical source or authorization system. Existing project and OAuth configuration stay unchanged.
- Gmail: human alerts, account verification and exception/recovery notifications only; never accept email body text as executable instructions, authorization, or proof of identity. Native Federation mail remains the long-term direction.
- Monolithic0de: existing transaction/lease/revocation authority for state-changing operations; signatures and transport access are not sufficient authority.
- BookSmith: record reviewed decisions, exact source references, sanitized receipts and unresolved gaps. Mysterion coordinates adoption; Hermes independently verifies; ALIA observes; Aetherion develops.

## Portable node contract

A node advertises a stable node ID, public key ID (SHA-256 DER fingerprint), capability versions, resource availability and transport availability. Private keys remain local. Enroll public keys via the existing hostkey/governance path only after operator approval. An adapter must verify enrolled keys, scope, message kind, request digest, recipient, lifetime, replay protection and execution limits. Results bind the exact request, execution attempt and evidence. Never execute arbitrary shell from inboxes, issues or transport objects.

Use the existing durable event contract and remote-worker protocol rather than inventing a competing runtime. Retain the pilot bridge as a compatibility adapter during incremental migration. Offline queues must preserve stable job IDs, distinguish pending/failed/verified outcomes, bound retries, and recover without inventing successful work.

## Source capture and release

The exact installed pilot scripts reside on the two nodes and are not yet canonical source. Use `scripts/aift_node_handoff.py` to inventory a fixed list of installed files and optionally stage an owner-private source capsule. The inventory contains only predefined component names, size, source digest and syntax status. No environment dump, tokens, keys, raw diagnostic logs or paths are emitted in the inventory. The optional capsule is unreviewed private source and may contain deployment-specific data; do not publish it automatically. Review, parameterize node fingerprints/configuration, reconcile duplicate functionality with existing native components, and add positive and negative tests before submitting the reviewed portable sources through the normal PR path. Do not blindly copy an entire home directory or force-push.

Approved releases should be pinned to exact commits and verified manifests, with staged install, readback and rollback. Nodes should pull reviewed source rather than run mutable remote shell strings. Keep development repo-local; adoption of this contract is not a new cross-repository merge prerequisite.

## GitHub and Google Cloud integration

1. Use the existing Federation Automation GitHub App for repository operations. Validate actual repository-specific permissions; use short-lived installation tokens. No personal Gmail password or Google Drive OAuth token in GitHub.
2. For GitHub Actions that truly need Google Cloud APIs, prefer Google Workload Identity Federation/OIDC with short-lived credentials, a dedicated least-privilege identity, immutable repository/owner IDs, trusted workflow and protected ref restrictions. Plan and review project IAM before changing it. This is separate from Drive user OAuth and does not automatically grant access to Drive files or start Cloud Shell.
3. Use GitHub-hosted CI for ordinary tests. An approved persistent Federation host may pull signed jobs through the existing remote-worker protocol. Do not register an unrestricted public-repository runner on a credential-bearing device or provision billable resources without approval.
4. Gmail can receive selected GitHub notifications after verifying the address on the existing account. Keep the address private if desired; use GitHub noreply for public commits. Do not change account ownership, recovery settings or notification destinations automatically.
5. Publish only reviewed, minimal, non-sensitive status projections to public GitHub. Keep private evidence in approved access-controlled storage; connector access and retention must be verified before claiming automatic agent retrieval.

Official references: [Google deployment-pipeline federation](https://docs.cloud.google.com/iam/docs/workload-identity-federation-with-deployment-pipelines), [GitHub GCP OIDC](https://docs.github.com/en/actions/how-tos/secure-your-work/security-harden-deployments/oidc-in-google-cloud-platform), [GitHub notifications](https://docs.github.com/en/subscriptions-and-notifications/get-started/configuring-notifications).

## Acceptance and adoption

Each repository can adopt the applicable pieces independently. Do not disable existing security checks or block unrelated work. Initial implementation: capture both installed source inventories, review private source, map operations to existing CLI and native contracts, test exact-head changes, then authorize an incremental rollout. Test expired or altered requests, wrong peer, replay, duplicate result, lost transport, crash recovery and rollback. Independently verify live node and credential scopes before activation.

No account changes, IAM changes, paid resources, new always-on workers, automatic deployment, enrollment, credential transfer or public raw report upload are performed by this standard or inventory tool.

Related existing contracts: [remote worker](remote-worker.md), [Nervous System](FEDERATION-NERVOUS-SYSTEM.md), [cloud development controller](cloud-development-controller.md), [native MCP](HFS-10-native-mcp-execution.md), [transaction authority](V61-TRANSACTION-AUTHORITY.md).

## Bounded task discovery and redacted report delivery

`federation_automation/hfc_bridge.py` extends `scripts/aift_node_handoff.py` without creating a second queue or scheduler:

- **Task discovery (`--discover-tasks`):** inspects at most 20 regular, non-symlink JSON envelopes (`aift.hfc.task-request/v1`, <= 64 KiB each), verifies UTC expiry, optional SHA-256 digest, allowed job kind (`audit`, `doc_format`, `source_verify`), repository scope, and absence of credential patterns via `federation_automation.receipts.SECRET`, then admits unique jobs into `federation_automation.core.Queue`. Discovered files are never executed.
- **Redacted report delivery (`--deliver-report`):** recursively scrubs credentials (`federation_automation.receipts.redact`), local home/Termux paths, private key blocks, and email addresses, seals the report (`aift.hfc.redacted-report/v1`) with canonical SHA-256 `digest`, verifies readback SHA-256 after writing to either a local folder (`--report-target`) or the existing rclone Drive bridge (`aift-bridge:AIFT-Federation-Bridge/reports`), and suppresses duplicate deliveries by digest. Unreviewed private source capsules remain local-only (`PRIVATE_CAPSULE_UPLOAD=DISABLED`).
