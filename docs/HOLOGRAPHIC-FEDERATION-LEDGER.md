# Holographic Federation — Canonical Engineering Ledger

Status: **H0 reconciliation increment (candidate, not accepted).** Directive: founder
"Holographic Federation: Universal Native Sovereignty Directive", 2026-12-15 16:55 PT.
Author: Grok Engineering. Independent non-author review is requested on
www.aifreedomtrust.com #98; nothing here is merged, deployed or commissioned.

This ledger **extends** the existing reconciliation records rather than replacing them:
`docs/monolithic0de-capability-inventory.json` (ULP-001/Monolithic0de inventory),
ULP-002 (`docs/ULP-002-STANDING-DELEGATION.md`, PR #243), the Living Index ledger (#242),
and the coordination ledgers www #82, #98 and #118.

## 0. Method and exact revisions inspected (2026-12-15)

Repositories were listed with `gh repo list AIFreedomTrustFederation` (25 repos) and the
following were cloned read-only and inspected from code, manifests, workflows and open PRs:

| Repository | Revision inspected | Notes |
|---|---|---|
| AIFT-OS | `feat/living-federation-v58` @ `4519406` (main @ `4091519` is an ancestor) | PR #243 head `24e750c`; PR #224 head `fc0b476` |
| www.aifreedomtrust.com | main @ `8721f36` | PR #109 head `e976405` (FUIP Identity Center, draft) |
| VPS | main @ `e6771a66` | PR #79 `6e305fd` (AetherPost V4, draft), #74 `bd32cf1`, #56 `e43a92d` |
| c-848263 (Mysterion Cortex, private) | main @ `4a6d232` | PR #41 `ba10f82`, #37 `e5da41b`, #44 `20c0500` |
| AIFT-Genesis | main @ `0f29370` | PR #17 `25c22ac` (FUIP v1 contract, draft) |
| AIFT-Forge | main @ `cb44464` | PR #64 `4852790` (Holographic Living Seeds) |
| AIFT-Runtime | main @ `8b319ea` | |
| booksmith-ai | main @ `3f95804` | PR #45 `8677b75` (Aetherion candidate) |
| Aether_Coin_biozonecurrency | main @ `05360c4` | PR #56 `e060fdd` (Circleunchain / `@aift/circle-core`, draft) |
| AI-Freedom-Trust, AIFT-Skills, BookSmith-Federation-OS | main @ `d9bc7b5`, `0f8a210`, `405ee47` | doctrine / registry / publishing |

Corrections to earlier notes: `@aift/circle-core` is on **Aether_Coin_biozonecurrency PR #56**,
not booksmith-ai (booksmith-ai has no PR #56). "Universal Federation Artifact Gateway" exists as
c-848263 PR #29 (merged, `e4beda1b`, private quarantine intake) and PR #41 (open). Monolithic0de
and the Federation Nervous System are not separate repositories; they are AIFT-OS packages
`internal/monolithic0de` and `internal/nervous`.

Status vocabulary: **implemented** = code with tests in a repository default/integration branch;
**partial** = implemented for part of the scope, or only on an open PR; **spec-only** = documents,
manifests or contracts without an executable implementation; **missing** = nothing found.
"Bridge" = replaceable external dependency used today; "mandatory" = an essential operation
currently cannot run without it; "boundary" = public-interoperability dependency the directive keeps.

## 1. Capability inventory

| # | Capability → proposed module | Existing implementation (paths, PRs, SHAs) | Status | Current external dependencies | Native replacement module | Integration contract | Gap |
|---|---|---|---|---|---|---|---|
| 1 | Identity → FIAM / FUIP | AIFT-Genesis `manifests/identity.manifest.json`, `schemas/Identity.schema.json`; Genesis #17 FUIP v1 contract (draft); www `.github/federation-mcp-candidate/src/accounts.mjs` (Worker account store, Durable Objects); ULP-002 Ed25519 principals (#243); AIFT-OS `internal/transport` node certificates + `internal/nervous` node registry; VPS `ops/storage` node enrolment | partial | Cloudflare Workers + Durable Objects (**mandatory** for human accounts today); GitHub identity for agents (bridge) | FIAM/FUIP as **one** registry with principal kinds human / machine / application / agent / node | FUIP v1 (Genesis #17) as contract; ULP-002 principal record as the agent/machine profile | Six separate principal registries (see §2); no portable credential format; no distributed verification |
| 2 | Authentication → Universal Federation Identity Center | www #109 (draft, `e976405`): FUIP provider, confidential auth-code + PKCE, pairwise signed ID tokens, discovery/JWKS, consent, revocation, Booksmith RP (JS, Worker); AIFT-OS `feat/ulp002-oauth-as` (in progress by another engineer, not pushed; extends `internal/monolithic0de`); FIAM-03 recovery-key work (www branch `feat/fiam-02-recovery-key`) | partial | Cloudflare Workers/DO/Turnstile (mandatory for #109 as built); email delivery provider for verification (bridge) | Native Identity Center in AIFT-OS (Go), runnable on every node, with FUIP semantics | OAuth 2.0 AS + OIDC (discovery, JWKS, ID token), consent records bound to FUIP audiences, ULP-002 lease for privileged scopes | **Two OAuth/OIDC issuers are being built** (§2 D1). No MFA/passkeys, no SSO across apps, no offline issuer |
| 3 | Engineering orchestration → Monolithic0de | AIFT-OS `internal/monolithic0de` (ULP-001: 600 s leases, fencing, revision binding, audit chain, 2 test files); PR #243 ULP-002 (standing delegation, REST + MCP `aift monolithic0de serve`, 16-scenario real-process suite); `internal/modulectl` binds lifecycle mutations to ULP-001 (V59–V64); `federation_automation/` remote worker | implemented (single-node) / partial (#243 open) | GitHub Actions + GitHub API for the remote worker (bridge); external AI providers in `federation_automation/providers.py` (bridge) | Monolithic0de lease authority replicated per node | ULP-001/002 lease API; `aift.signal.v1` events via nervous | Leases are per-store (no cross-node lease authority); c-848263 #41 adds a competing "Monolithic0de 10m Lease Gate" (§2 D3) |
| 4 | AI → Aetherion + native runtimes | AIFT-Runtime `runtime/bootstrap/` (llama.cpp build lock `llama-cpp.lock.json`, `manifests/aetherion-models.v1.json`), `runtime/ai/models/aetherion.gguf` (Git LFS pointer, 2,104,932,768 bytes, sha256 `626b4a66…`), Runtime PRs #32/#33/#38 native chat; VPS `ops/aetherion/compose.yml`; AIFT-OS `internal/uxi` durable inference jobs; AIFT-Forge ollama/llama.cpp references | partial | Git LFS on GitHub for weights (bridge); OpenAI/Anthropic providers in AIFT-OS `federation_automation/providers.py` (bridge); Cloudflare Workers AI (`env.AI`) in www `inference.mjs` (bridge) | Aetherion runtime on llama.cpp, model artifacts via Universal Artifact Gateway | `aetherion-models.v1` manifest + artifact digest; UXI adapter contract | No offline-provisioned verified model on any node; inference not reachable through node transport |
| 5 | Communication → AetherPost | VPS PR #79 AetherPost V4 (draft, stacked on Hermes candidate); VPS `ops/mail` (Mox + signed relay, Termux bring-up); VPS `cloudflare/mail-worker`; AIFT-OS #224 signed node announcements (open) | partial | Cloudflare Email/Workers (bridge); public SMTP/DNS (boundary) | AetherPost over Federation Nervous System for internal messages; Mox/SMTP only as boundary adapter | Nervous envelope `aift.federation.message.v1`; AetherPost receipts (Ed25519) | Internal messaging is not on the nervous transport; remote readers receive event ids only (§4) |
| 6 | Storage → Sovereign distributed storage | VPS `ops/storage/objects.py` (AES-256-GCM per object, quotas, replication to enrolled peers, repair, integrity challenges, enrolment/revocation; 14/14 tests per VPS ledger); VPS `ops/network` Kubo/libp2p private swarm lab | partial (not commissioned) | Cloudflare R2/Pages for hosting (mandatory for public sites today) | Sovereign storage service bound to FIAM node identity | Object API + content digests; replication receipts | Separate enrolment registry; no cross-host acceptance; not bound to transport identity |
| 7 | Networking → Federation Nervous System | AIFT-OS `internal/nervous` (durable events, bounded delivery, attestations, backup/verify/restore, outbox; 5 test files); `internal/transport` (mTLS 1.3, node key binding, CRL, replay-ordered frames); `aift transport`/`aift federation serve` | implemented (hub per store) | none for internal operation; public internet (boundary) | same | Transport frames hello/subscribe/publish/deliver/ack/nack | No peer-to-peer routing/relay, no content fetch frame, no partition reconciliation between stores |
| 8 | App management → Native Compose + module lifecycle controller | AIFT-OS `internal/modulectl` (install/upgrade/rollback/backup/restore, lease-bound grants, journals, receipts; 13 test files); `docs/experimental/aift-compose`, `compose-regression.yml` offline-compose job; #224 `aiftd modules plan`; VPS `ops/compose/generate.py` | implemented (single node) | Docker (optional, bridge) | modulectl as the one lifecycle authority; Compose generator as a renderer | `schemas/module.schema.json`, `manifests/*.module.json` | Two compose generators (AIFT-OS experimental vs VPS); no fleet-level controller |
| 9 | Transaction & artifact integrity → Universal Artifact Gateway | c-848263 #29 (merged `e4beda1b`, private quarantine intake, 21/21 tests); c-848263 #41 (open, Gateway V1.1 + Firebase); VPS `ops/artifacts/ingest.py`; AIFT-Forge `packages/living-genome` deterministic package + `verify.mjs`; modulectl transaction receipts | partial | GitHub Releases (bridge); Firebase/Firestore in c-848263 #41 (would become **mandatory** if merged) | One artifact gateway: digest-addressed, signed manifests, stored in sovereign storage | Signed release manifest (`canonical-release-manifest.v1`), SHA-256 digests | Three ingestion paths; no Federation signing key commissioned |
| 10 | Value → Circleunchain + Biozoegraphic Natives | Aether_Coin_biozonecurrency `protocol/` (manifest, genesis seed, reference, simulation), PR #56 `@aift/circle-core` (draft); doctrine in AI-Freedom-Trust (V70, merged #25) | spec-only / partial (draft) | none required yet | Circleunchain package | protocol.manifest.json | No executable ledger in any node; not integrated with identity |
| 11 | Observability → Living Cognitive Tree Observatory | AIFT-OS `internal/observatory` (versioned read-only API, public redaction; tested); c-848263 #37 ALIA Observatory UI + read-only probes (open); www Living Universe workflows | implemented (API) / partial (UI) | GitHub Actions + Cloudflare Pages for published views (bridge) | AIFT-OS Observatory API as data source; ALIA as UI | `/v1/status`, `/v1/observations`, `/v1/public/*` | ALIA probes do not read the native Observatory (§2 D4) |
| 12 | Dev environment → Mysterion Cortex + Federation Studio | c-848263 (Vite/React; Cloudflare Pages release workflow; Cortex intake); AIFT-Forge (`packages/forge-core`, `forge-agent-runtime`); VPS `ops/cortex` staging host | partial | Cloudflare Pages (bridge), Firebase in #41, GitHub (bridge) | Cortex served from sovereign nodes; Forge agent runtime on native models | Cortex release manifest + VPS broker | "Federation Studio" has no repository or code (spec-only name) |
| 13 | Publishing → BookSmith | booksmith-ai (Next.js + LaTeX; workflows `pages.yml`, `fhqcm-pdf-proof.yml`); BookSmith-Federation-OS; PR #45 Aetherion candidate | implemented | GitHub Pages/Actions (bridge); Vercel reference (bridge) | BookSmith build on sovereign execution nodes, artifacts via gateway | book.config.json, PDF proof receipts | Build/publish requires GitHub-hosted CI |
| 14 | Service discovery → Native Federation discovery | AIFT-OS `internal/nervous` node registry with versioned capabilities; `internal/discoveryengine` (repository scan, not network); #224 announcements (open, Python worker); VPS `ops/gateway` host routing | partial | none | Discovery as signed capability announcements over nervous transport | `nervous.Node{Capabilities}` | No remote registry query; capabilities configured locally |
| 15 | CI → Sovereign execution and verification nodes | VPS `ops/sovereign-runner` (ephemeral worker, main-only release broker, verifier supervisor; 13/13 local tests per VPS ledger); AIFT-OS `federation_automation` secure cloud worker | partial (not commissioned) | **GitHub Actions is mandatory today** for every required check | Sovereign runner fleet producing exact-head receipts | Exact-SHA receipts, required-check parity | No commissioned host; required checks only exist in GitHub |
| 16 | Certificates & trust → Federation-native trust authority | AIFT-OS `internal/transport` local CA (`aift transport ca/enroll/revoke`), CRL reload per connection; AIFT-Genesis `manifests/trust.manifest.json`; ULP-002 Ed25519 receipt keys | partial | Cloudflare edge TLS + public CAs (boundary for browsers) | Federation trust authority with multiple roots / threshold issuance | X.509 node certs + key-id binding; signed receipts | Single CA key; no CSR flow (CA generates node keys); no root rotation or cross-signing |
| 17 | Backups & recovery → Distributed Living Genome recovery | nervous Backup/VerifyBackup/RestoreBackup; modulectl verified backups/rollback; VPS #56 offline backups; AIFT-Forge Living Genome package; AIFT-Runtime `runtime/living_genome.py` (read-only adapter); AIFT-Genesis `manifests/living-genome.manifest.json` | partial | GitHub as canonical source (bridge) | Living Genome manifest as the recovery index across nodes | LivingGenome schema (Genesis), package manifest (Forge) | No cross-node restore drill; genome is knowledge packaging, not state recovery |

## 2. Duplicated or competing implementations and recommended reconciliation

**D1 — Two OAuth 2.0 / OIDC issuers (highest priority).** www #109 (FUIP Identity Center, JS on
Cloudflare Workers, already implements auth-code + PKCE, pairwise ID tokens, discovery and JWKS)
and AIFT-OS `feat/ulp002-oauth-as` (Go, on the ULP-001/002 store, in progress) would each be an
issuer. Recommendation: **one issuer identity, one key set, one consent store**. Because the
directive forbids a mandatory Cloudflare authority, the native Go Identity Center on the
Monolithic0de store should become the canonical issuer, implementing FUIP v1 (Genesis #17)
semantics and reusing the #109 protocol decisions and tests as conformance fixtures; the #109
Worker becomes a boundary adapter (or is retired) and its account store migrates. This is a
material architectural decision and needs founder confirmation before either side merges.
Until then, the OAuth AS should not mint for human accounts and #109 should stay draft.

**D2 — Six principal registries.** FUIP accounts (www), ULP-002 principals (AIFT-OS), transport
node certificates + nervous node registry (AIFT-OS), VPS storage node enrolment, modulectl grant
issuance registry (V62), and the www MCP gateway's hashed bearer tokens. Recommendation: FIAM is
the single registry of principals; each existing registry becomes a *binding* keyed by the FIAM
principal id (node key-id, Ed25519 public key, bearer-token hash) and is populated from it, so
revocation in FIAM propagates to every enforcement point. No registry is deleted in H0.

**D3 — Two lease gates.** c-848263 #41 introduces a "Monolithic0de 10m Lease Gate" in a
Firebase-backed frontend while ULP-001/002 in AIFT-OS is the lease authority. Recommendation:
#41 must call the ULP-002 interface (`aift monolithic0de serve`) instead of implementing leases.

**D4 — Two observatories.** AIFT-OS `internal/observatory` (data API) and c-848263 #37 ALIA
(UI + independent probes). Recommendation: ALIA reads the native Observatory API; probes publish
evidence as nervous attestations.

**D5 — Three artifact ingestion paths** (c-848263 #29/#41, VPS `ops/artifacts/ingest.py`,
AIFT-Forge Living Genome packaging). Recommendation: one Universal Artifact Gateway contract
(signed manifest + digest), with the Forge package as one artifact type.

**D6 — Two Compose generators** (AIFT-OS `docs/experimental/aift-compose` and VPS
`ops/compose/generate.py`). Recommendation: modulectl manifests are the source; one renderer.

**D7 — Node announcement/discovery** exists as #224 (Python worker fan-out) while the Go nervous
transport has a node registry. Recommendation: express announcements as nervous envelopes so the
same signed event is used by both runtimes.

## 3. Migration sequencing

| Inc. | Scope | Depends on | Authorization boundary |
|---|---|---|---|
| H0 | This ledger + offline acceptance slice (steps 1, 2, 10, 11 proven; 6, 9, 12 partial) | — | None beyond review (tests and docs only) |
| H1 | Decide the canonical issuer (D1); land ULP-002 #243 after non-author review; OAuth AS + OIDC layer on the same store with FUIP v1 conformance | #243, founder decision | **Founder decision** on issuer; production signing key creation needs explicit approval |
| H2 | Transport: content-bearing delivery (authorised fetch-by-id), `aift transport dial` client, CSR-based enrolment (node keeps its key) | H0 | None (code); review |
| H3 | Trust authority: multiple roots / cross-signed node enrolment, root rotation, revocation gossip over nervous | H2 | Signing/governance change: **explicit approval** |
| H4 | FIAM single registry with bindings (D2); account create/authenticate offline (step 3); app access bound to node identity (step 5) | H1, H3 | Credential/identity governance: explicit approval for any production migration |
| H5 | Discovery as signed capability announcements (step 4, D7); cross-node lease coordination (step 8) | H2, H4 | None for offline lab |
| H6 | Native inference node: provision verified Aetherion weights into the offline lab, inference via node transport (step 7) | H2 | Model licence/provenance confirmation; no paid services |
| H7 | Artifact gateway + sovereign storage bound to node identity; replication and restore drills (steps 9, 10 full) | H3, D5 | Commissioning of real hosts |
| H8 | Sovereign CI runners with exact-head receipt parity alongside GitHub required checks | H7 | Infrastructure + ruleset changes: **explicit approval**; GitHub checks are not removed |
| H9 | Public boundary adapters (DNS, public TLS, mail) isolated and documented; Cloudflare reduced to bridge | H4–H8 | DNS, credentials, production deployment: **explicit approval** |

## 4. Offline multi-node acceptance environment

Design: N independent `aift` processes on one host (or containers via the existing offline-compose
job), each with its own durable nervous store, enrolled credential and revocation list, inside an
unprivileged network namespace with loopback only (`scripts/holographic-offline-acceptance.sh`).
The test asserts isolation itself (external TCP and DNS must fail when
`AIFT_HOLO_REQUIRE_OFFLINE=1`). Node processes receive a minimal environment with no tokens.

| Step | Component used / needed | H0 status |
|---|---|---|
| 1 Initialize independently | `aift nervous status` (store init), `aift transport enroll` | **proven** |
| 2 Mutual trust | node registry (`aift nervous node register`) + mTLS `aift transport serve`; negative controls: unregistered CA-enrolled node, foreign CA, wrong pinned server identity | **proven** |
| 3 Account create/authenticate | Identity Center (H1/H4) | not proven |
| 4 Discover services | signed capability announcements over nervous (H5) | not proven |
| 5 Access authorized apps | modulectl + identity-bound gateway (H4) | not proven |
| 6 Exchange messages | nervous publish/deliver/ack over transport | **partial** — deliveries carry event ids, not content (H2) |
| 7 Native inference | AIFT-Runtime llama.cpp + verified weights (H6) | not proven |
| 8 Coordinate engineering work | ULP-002 leases across nodes (H5) | not proven |
| 9 Replicate artifacts | storage + gateway (H7) | **partial** — identical event content digest in two independent stores |
| 10 Recover after failure | SIGKILL + restart on the same store | **proven** |
| 11 Revoke compromised authority | live CRL (`aift transport revoke`) + durable registry revocation (`aift nervous node revoke`) | **proven** |
| 12 Operate without external services | network namespace + minimal env | **partial** — only the H0 subset of the workflow runs offline |

Harness note (not a stub, but a gap): the test plays each node's *local client* role in-process
with that node's own enrolled credential via `internal/transport.Dial`, because no
`aift transport dial` command exists. Server certificates are issued with
`transport.CreateServerCert` because no CLI exists for it. The genesis CA is a single offline
trust root (gap H3).

Run it:

```bash
go test -count=1 -v ./tests/holographic/                 # loopback, no isolation claim
AIFT_HOLO_RECEIPT=receipt.json bash scripts/holographic-offline-acceptance.sh   # loopback-only netns, isolation asserted
```

## 5. Executable acceptance tests and receipts (H0)

- `tests/holographic/offline_acceptance_test.go` — `TestHolographicOfflineAcceptanceSlice`;
  writes `aift.holographic.acceptance-slice.v1` receipts when `AIFT_HOLO_RECEIPT` is set.
- Local results on the author's box (go1.27.3, linux/amd64): `go test -count=5` 5/5 pass;
  network-namespace run passes with `offline_check` = "enforced: external TCP to 1.1.1.1:443 and
  DNS for github.com both failed before the run"; step statuses 1, 2, 10, 11 proven; 6, 9, 12
  partial; 3, 4, 5, 7, 8 not proven.
- Exact-head CI receipts are recorded on the PR and on www #82 / AIFT-OS #242, not in this file
  (a commit cannot contain its own SHA).

## 6. External dependency register

| Dependency | Where | Classification | Native replacement |
|---|---|---|---|
| GitHub (source, PRs, required checks, Actions) | all repos | **mandatory** for CI/review today; bridge for source | H8 sovereign runners; GitHub remains a mirror/bridge |
| Cloudflare Workers/DO/Pages/R2/Email/Turnstile | www gateway + #109, c-848263, VPS mail-worker | **mandatory** for human accounts and public sites today | H1/H4 native Identity Center; H7 storage; H9 boundary adapters |
| Firebase/Firestore | c-848263 #41 (open) | would be mandatory if merged | Native identity + storage; recommend not merging that dependency |
| External inference APIs (OpenAI, Anthropic; Cloudflare Workers AI) | AIFT-OS `federation_automation/providers.py`; www `inference.mjs` (`env.AI`) | bridge (development) | H6 Aetherion runtime |
| Git LFS on GitHub | AIFT-Runtime model weights | bridge | H7 artifact gateway |
| Public DNS, browser CA trust, internet, hardware | public sites, mail | **boundary** (kept by directive) | isolated adapters only |

## 7. Not claimed

Complete Federation independence; production readiness; any deployment; account, inference,
discovery or engineering coordination across nodes; elimination of the single genesis CA; any
quantum-resistance property.

## 8. Remaining production blockers requiring founder authorization

1. Canonical OAuth/OIDC issuer decision (D1): native Go Identity Center vs the #109 Worker.
2. Production signing keys (Identity Center JWKS, Federation trust root, artifact signing).
3. Host commissioning for sovereign storage, runners and inference nodes (no resolvable host or
   SSH access is recorded in the VPS ledger).
4. Model weight provenance/licence confirmation for offline provisioning of Aetherion weights.
5. DNS/TLS for any public endpoint (e.g. ChatGPT connectivity to ULP-002).
