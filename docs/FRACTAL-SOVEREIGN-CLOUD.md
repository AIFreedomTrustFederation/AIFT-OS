# FractalHub — Sovereign Living Cloud roadmap

Status: founder-directed architectural plan, not production acceptance. Extend existing repositories and native services; no duplicate control plane, identity store, ledger or deployment engine.

## Mission
Federation members voluntarily contribute bounded, revocable storage, compute and network capacity. FractalHub coordinates distributed file sharing and resource discovery; AIFT-OS discovers and orchestrates capabilities without absorbing repository authority. VPS retains node, relay and deployment ownership. Aetherion provides network coordination through verified interfaces; economic authority remains separate.

## Service capabilities
- Fractal Storage: encrypted content-addressed objects, manifests, replication, integrity checks, repair and deletion policy.
- Fractal VPN: authenticated encrypted overlay, peer discovery, NAT traversal and governed relays; no implicit trust between nodes.
- Fractal VPS: isolated workloads, explicit CPU/RAM/storage/network quotas, compatible runtime discovery, image provenance, recovery and portable state where supported.
- Fractal Compute: consent-based scheduling of CPU/GPU capacity, metering, cancellation and resource isolation.
- Fractal Domains: sovereign naming, authoritative DNS for owned zones, automated provisioning, identity-bound ownership and revocation.
- Fractal Cloud: unified user experience for the above, not a parallel infrastructure stack.

## Naming sovereignty
Phase 1: provision subdomains of Federation-controlled public domains, subject to capacity and abuse controls. Phase 2: private Federation namespace with native resolvers, explicit collision handling and no claim of public DNS recognition. Phase 3: evaluate registrar accreditation or registry operation through applicable ICANN processes, costs and approvals. Native names can be free at point of use subject to quotas and fair use; external registrations have external costs. Do not advertise unlimited physical resources or globally recognized unapproved TLDs.

## Existing implementation baseline (CDR-001, 2026-12-23)

Reuse the public owner source at VPS commit `74060540ee8813d4fe56dc393b190ec1101b7116`:

- [Object store](https://github.com/AIFreedomTrustFederation/VPS/blob/74060540ee8813d4fe56dc393b190ec1101b7116/ops/storage/objects.py): encrypted object/chunk storage, scoped identities, quotas, retention, repair and replication with per-node X25519 sealed keys. The older shared-master description predates the newer per-node implementation; see [existing cloud evidence](https://github.com/AIFreedomTrustFederation/VPS/blob/74060540ee8813d4fe56dc393b190ec1101b7116/ops/federation-cloud.md). Historical [VPS #71](https://github.com/AIFreedomTrustFederation/VPS/pull/71) reports same-host two-process replica/repair and local Kubo read-through, not independent physical-node redundancy or production activation.
- [Immutable snapshot origin](https://github.com/AIFreedomTrustFederation/VPS/blob/74060540ee8813d4fe56dc393b190ec1101b7116/ops/cortex/serve.py), [gateway](https://github.com/AIFreedomTrustFederation/VPS/blob/74060540ee8813d4fe56dc393b190ec1101b7116/ops/gateway/gateway.py) and [acceptance runner](https://github.com/AIFreedomTrustFederation/VPS/blob/74060540ee8813d4fe56dc393b190ec1101b7116/ops/acceptance/run.py) are existing implementation surfaces. Gateway origin relay is not proof of public TLS; trusted TLS ingress remains a distinct requirement.
- [Native site registry](https://github.com/AIFreedomTrustFederation/VPS/blob/74060540ee8813d4fe56dc393b190ec1101b7116/docs/aft-site-registry.md) supplies browser-safe /s/<slug> routing and the intended internal .aft naming bridge. Reuse it. Registry labels and constructed URLs are not proof of public DNS resolution or TLS.
- [Signed peer discovery #273](https://github.com/AIFreedomTrustFederation/AIFT-OS/pull/273) at `e72c543de1c1e37bd5139adf59ffa4ba2a01eee8` and [VPS node probe #86](https://github.com/AIFreedomTrustFederation/VPS/pull/86) at `ebb43db7270a47608d2cf9e9cb25d3fd473c8604` are complementary unintegrated candidates. Distinguish signed discovery assertions from authenticated encrypted transport, actual inbound reachability and physical failover. Reconcile their credential profiles with existing transport and Nervous System contracts, rather than adopting competing trust registries.
- Native mail is part of migration, not a duplicate service: VPS [#78](https://github.com/AIFreedomTrustFederation/VPS/pull/78) and [#81](https://github.com/AIFreedomTrustFederation/VPS/pull/81) are merged with isolated protocol and loopback SMTP/MIME evidence. Existing [#84](https://github.com/AIFreedomTrustFederation/VPS/pull/84), [#85](https://github.com/AIFreedomTrustFederation/VPS/pull/85) and [website #132](https://github.com/AIFreedomTrustFederation/www.aifreedomtrust.com/pull/132) remain integration paths. Native SMTP should interoperate with external recipients, including Gmail, without broadly sharing external mailbox authentication. Public mail DNS, deliverability, TLS and commissioned operation remain unverified here.

This is exact-source and historical evidence discovery, not a claim of new test execution, runtime availability or independent acceptance. The above references guide the roadmap's acceptance sequence. CDR-001 lives in the doctrine owner; do not duplicate its full register here.

## Existing authority boundaries
FIAM authenticates identity and ownership; Monolithic0de authorizes scoped mutations and preserves revocation/fencing; Qrypt supplies verified cryptographic interfaces; CircleUnchain records privacy-preserving provenance, never plaintext secrets; Biozoe contribution recognition is a separate proposed economic policy requiring consent and review. Mysterion maintains relationships and documentation; ALIA observes availability. Discover actual interfaces before integration.

## Acceptance sequence
1. Inventory existing native node, storage, network and DNS interfaces; identify exact revisions and gaps.
2. Demonstrate encrypted peer connectivity across distinct networks, including NAT and relay failure.
3. Demonstrate object replication, corruption rejection, node-loss recovery, quota and deletion behavior.
4. Demonstrate resource scheduling and isolated workload execution, hostile tenant containment and revocation.
5. Serve a verified website revision from native ingress on a test subdomain; verify DNS, trusted TLS, routing, access controls and monitoring.
6. Demonstrate independent multi-node failover, restore, load and abuse protection, with explicit SLOs and rollback rehearsal.
7. Migrate production traffic only with human approval and exact-revision independent acceptance. Retain Cloudflare until equivalent capabilities are demonstrated; retire dependencies incrementally.

## Security and interoperability
Use reviewed standard protocols and cryptographic primitives rather than inventing cryptography. Keep keys local or in authorized custody, enforce least privilege and tenant isolation, obtain contributor consent, avoid exposing private nodes as public ingress without permission, and document abuse handling. Public browser access still requires globally interoperable DNS, connectivity and trusted TLS. Mobile nodes are optional contributors, not sole production ingress.

## Evidence and coordination
Use SOP-ALOHA-001, existing acceptance gates and canonical website issue #82. Record exact commit, test commands, observed outcomes, failure modes and remaining blockers. No readiness claims from documentation alone. No new dependencies without demonstrated need and review.
