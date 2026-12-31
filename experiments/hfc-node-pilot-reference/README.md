# HFC pilot source preservation (2026-12-26)

This directory preserves the recovered mobile-node pilot as readable, non-executable reference source for native AIFT integration. It is not an installation package, supported production release, new automation service, or authorization authority. Do not run or install these files directly from this directory; they rely on existing node-local state, tools and configuration.

## Provenance and acceptance

The operator supplied the Termux source capsule and both node inventories. All 14 Termux component byte lengths and SHA-256 digests matched the supplied Termux inventory. Five shared components also match the Cloud inventory: bridge-accept, sync, federated-run, compute-pilot and compute-pilot-python. All 15 distinct shell files passed bash syntax checks and the Python file parsed successfully in the review environment.

Fourteen of the sixteen distinct reference files are byte-for-byte recovered or reconstructed source. The compute-pilot Python source has two deployment-specific public-key fingerprints removed and replaced with explicit node-local environment variables AIFT_TERMUX_FINGERPRINT and AIFT_CLOUD_FINGERPRINT. Unset values do not establish trust. The compute-pilot derivative is syntax-checked but not live-tested. No private keys, OAuth credentials, tokens, raw diagnostic outputs or live fingerprints are included. The original capsule remains private.

The Cloud inventory lists seven components. Five are represented by the shared recovered implementations (one is parameterized as described above). The two remaining role-specific components were reconstructed from their original commissioning scripts and independently matched both the byte lengths and SHA-256 digests in the Cloud inventory before publication. The cloud wrapper is unchanged; the Cloud identity script replaces its deployment-specific expected Termux fingerprint with AIFT_TERMUX_FINGERPRINT, which must be supplied from authorized local configuration. The latter derivative passed bash syntax checking but has not been live-tested. The Cloud source capsule itself was not supplied. All 21 inventoried instances, representing 16 distinct source versions, are therefore accounted for; these are source-provenance checks, not fresh runtime acceptance.

## Before integration or activation

* Reconcile with the existing nervous system, remote worker, receipt ledger, lifecycle and Monolithic0de interfaces described in docs/HFC-NODE-INTEGRATION-STANDARD.md.
* Preserve local private keys and configured trust; implement explicit platform selection and enrolled identity verification rather than treating this pilot as general-purpose authority.
* Keep diagnostics private. Android ADB discovery is local-only and must use the authorized device; do not enable or change debugging policy automatically. No worker starts, ADB connections, memory settings, cloud resources or credentials are modified by this source import.
* Resolve dependencies on the existing lifecycle reporting helper, aift-status and node-local configuration. Those dependencies are not captured by this capsule.
* Review known pilot limitations: unsigned manifest exchange, single outstanding compute request, cached result/replay and interruption handling, unverified startup trigger, and incomplete Android observation coverage. Add negative and recovery tests before any rollout.
* Keep the reference inert. Promote reviewed functionality into existing native modules incrementally with exact-head CI and independent acceptance; do not introduce a mandatory cross-repository gate.

## Git object provenance

The following Git blob IDs identify the reference files at import (the compute-pilot Python and Cloud identity blobs are parameterized derivatives):
- `bridge-accept.sh`: `cfec8f688af413971626a0a5281459b6bf25eb6c`
- `sync.sh`: `34b386fa0224c4977547ce4896249f4b651292fa`
- `federated-run.sh`: `6cefddbb98dd8981f46a52fe7c194462148e08b2`
- `compute-pilot.sh`: `71863e393a73153628e75bca85e9e07cf3c3a4fc`
- `compute-pilot-python.py`: `c4947f0b4e7acb0c704d44801401b253324e5fea`
- `identity.sh`: `ab6ef8fb26c954499530e99e6a624b53f7eda8c0`
- `adb-auto-connect.sh`: `5e80351825c0007ce206cc96e51573c48681634a`
- `adb-guardian.sh`: `ab4fbdd0f76fafaadce3d18ca0b880cf02587377`
- `deferred-forensics.sh`: `bcdac0c875f3907eb6f580b2d6b7e4e465a27988`
- `guardian.sh`: `8ccbbb4f65fc3422d439742b48712a59fc78e3ca`
- `memory-policy-v3.sh`: `288e063d454ade70cad1a6c8b8bf36dddd81bd66`
- `memory-retention-v3.sh`: `9e6a7516937a3e38f3ed12d4d5643e1bb477932b`
- `startup-dispatcher.sh`: `31950f948e27e4f6d6492e7775d7946f60aab286`
- `supervisor.sh`: `8cff87e4431537e1c9cb9c4f8c260387dfca4248`
- `identity-cloud.sh`: `4742a76515d2be89efe5d301d0cc58c401dab362`
- `bridge-cloud.sh`: `136b7e2e13139c0ca06139e56deeff3a5b709fe3`
