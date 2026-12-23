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
