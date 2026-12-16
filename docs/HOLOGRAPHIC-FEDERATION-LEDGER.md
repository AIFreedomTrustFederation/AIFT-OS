# Holographic Federation — Canonical Engineering Ledger

Status: **H0 reconciliation (PR #245) + H2 transport increment (PR #246) + H3 signed-trust increment (candidate, not accepted).** Directive: founder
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
| 2 | Authentication → Universal Federation Identity Center | www #109 (draft, `e976405`): FUIP provider, confidential auth-code + PKCE, pairwise signed ID tokens, discovery/JWKS, consent, revocation, Booksmith RP (JS, Worker); AIFT-OS PR #244 (draft, stacked on #243, from `feat/ulp002-oauth-as`; positioned as FUIP's agent lane; extends `internal/monolithic0de`); FIAM-03 recovery-key work (www branch `feat/fiam-02-recovery-key`) | partial | Cloudflare Workers/DO/Turnstile (mandatory for #109 as built); email delivery provider for verification (bridge) | Native Identity Center in AIFT-OS (Go), runnable on every node, with FUIP semantics | OAuth 2.0 AS + OIDC (discovery, JWKS, ID token), consent records bound to FUIP audiences, ULP-002 lease for privileged scopes | **Two OAuth/OIDC issuers are being built** (§2 D1). No MFA/passkeys, no SSO across apps, no offline issuer |
| 3 | Engineering orchestration → Monolithic0de | AIFT-OS `internal/monolithic0de` (ULP-001: 600 s leases, fencing, revision binding, audit chain, 2 test files); PR #243 ULP-002 (standing delegation, REST + MCP `aift monolithic0de serve`, 16-scenario real-process suite); `internal/modulectl` binds lifecycle mutations to ULP-001 (V59–V64); `federation_automation/` remote worker | implemented (single-node) / partial (#243 open) | GitHub Actions + GitHub API for the remote worker (bridge); external AI providers in `federation_automation/providers.py` (bridge) | Monolithic0de lease authority replicated per node | ULP-001/002 lease API; `aift.signal.v1` events via nervous | Leases are per-store (no cross-node lease authority); c-848263 #41 adds a competing "Monolithic0de 10m Lease Gate" (§2 D3) |
| 4 | AI → Aetherion + native runtimes | AIFT-Runtime `runtime/bootstrap/` (llama.cpp build lock `llama-cpp.lock.json`, `manifests/aetherion-models.v1.json`), `runtime/ai/models/aetherion.gguf` (Git LFS pointer, 2,104,932,768 bytes, sha256 `626b4a66…`), Runtime PRs #32/#33/#38 native chat; VPS `ops/aetherion/compose.yml`; AIFT-OS `internal/uxi` durable inference jobs; AIFT-Forge ollama/llama.cpp references | partial | Git LFS on GitHub for weights (bridge); OpenAI/Anthropic providers in AIFT-OS `federation_automation/providers.py` (bridge); Cloudflare Workers AI (`env.AI`) in www `inference.mjs` (bridge) | Aetherion runtime on llama.cpp, model artifacts via Universal Artifact Gateway | `aetherion-models.v1` manifest + artifact digest; UXI adapter contract | No offline-provisioned verified model on any node; inference not reachable through node transport |
| 5 | Communication → AetherPost | VPS PR #79 AetherPost V4 (draft, stacked on Hermes candidate); VPS `ops/mail` (Mox + signed relay, Termux bring-up); VPS `cloudflare/mail-worker`; AIFT-OS #224 signed node announcements (open) | partial | Cloudflare Email/Workers (bridge); public SMTP/DNS (boundary) | AetherPost over Federation Nervous System for internal messages; Mox/SMTP only as boundary adapter | Nervous envelope `aift.federation.message.v1`; AetherPost receipts (Ed25519) | Internal messaging is not on the nervous transport; remote readers receive event ids only (§4) |
| 6 | Storage → Sovereign distributed storage | VPS `ops/storage/objects.py` (AES-256-GCM per object, quotas, replication to enrolled peers, repair, integrity challenges, enrolment/revocation; 14/14 tests per VPS ledger); VPS `ops/network` Kubo/libp2p private swarm lab | partial (not commissioned) | Cloudflare R2/Pages for hosting (mandatory for public sites today) | Sovereign storage service bound to FIAM node identity | Object API + content digests; replication receipts | Separate enrolment registry; no cross-host acceptance; not bound to transport identity |
| 7 | Networking → Federation Nervous System | AIFT-OS `internal/nervous` (durable events, bounded delivery, attestations, backup/verify/restore, outbox; audience-bound `FetchForSubscriber` added in H2); `internal/transport` (TLS 1.3 mutual auth, node key binding, CRL, replay-ordered frames, `fetch` frame and pinned identities added in H2); `aift transport serve/dial`, `aift federation serve` | implemented (hub per store) | none for internal operation; public internet (boundary) | same | Transport frames hello/subscribe/publish/deliver/fetch/ack/nack | No peer-to-peer routing/relay, no partition reconciliation between stores; H3: `aift federation serve --trust pinned` added; trust statements propagate agent-driven (receive then publish), not by an autonomous daemon |
| 8 | App management → Native Compose + module lifecycle controller | AIFT-OS `internal/modulectl` (install/upgrade/rollback/backup/restore, lease-bound grants, journals, receipts; 13 test files); `docs/experimental/aift-compose`, `compose-regression.yml` offline-compose job; #224 `aiftd modules plan`; VPS `ops/compose/generate.py` | implemented (single node) | Docker (optional, bridge) | modulectl as the one lifecycle authority; Compose generator as a renderer | `schemas/module.schema.json`, `manifests/*.module.json` | Two compose generators (AIFT-OS experimental vs VPS); no fleet-level controller |
| 9 | Transaction & artifact integrity → Universal Artifact Gateway | c-848263 #29 (merged `e4beda1b`, private quarantine intake, 21/21 tests); c-848263 #41 (open, Gateway V1.1 + Firebase); VPS `ops/artifacts/ingest.py`; AIFT-Forge `packages/living-genome` deterministic package + `verify.mjs`; modulectl transaction receipts | partial | GitHub Releases (bridge); Firebase/Firestore in c-848263 #41 (would become **mandatory** if merged) | One artifact gateway: digest-addressed, signed manifests, stored in sovereign storage | Signed release manifest (`canonical-release-manifest.v1`), SHA-256 digests | Three ingestion paths; no Federation signing key commissioned |
| 10 | Value → Circleunchain + Biozoegraphic Natives | Aether_Coin_biozonecurrency `protocol/` (manifest, genesis seed, reference, simulation), PR #56 `@aift/circle-core` (draft); doctrine in AI-Freedom-Trust (V70, merged #25) | spec-only / partial (draft) | none required yet | Circleunchain package | protocol.manifest.json | No executable ledger in any node; not integrated with identity |
| 11 | Observability → Living Cognitive Tree Observatory | AIFT-OS `internal/observatory` (versioned read-only API, public redaction; tested); c-848263 #37 ALIA Observatory UI + read-only probes (open); www Living Universe workflows | implemented (API) / partial (UI) | GitHub Actions + Cloudflare Pages for published views (bridge) | AIFT-OS Observatory API as data source; ALIA as UI | `/v1/status`, `/v1/observations`, `/v1/public/*` | ALIA probes do not read the native Observatory (§2 D4) |
| 12 | Dev environment → Mysterion Cortex + Federation Studio | c-848263 (Vite/React; Cloudflare Pages release workflow; Cortex intake); AIFT-Forge (`packages/forge-core`, `forge-agent-runtime`); VPS `ops/cortex` staging host | partial | Cloudflare Pages (bridge), Firebase in #41, GitHub (bridge) | Cortex served from sovereign nodes; Forge agent runtime on native models | Cortex release manifest + VPS broker | "Federation Studio" has no repository or code (spec-only name) |
| 13 | Publishing → BookSmith | booksmith-ai (Next.js + LaTeX; workflows `pages.yml`, `fhqcm-pdf-proof.yml`); BookSmith-Federation-OS; PR #45 Aetherion candidate | implemented | GitHub Pages/Actions (bridge); Vercel reference (bridge) | BookSmith build on sovereign execution nodes, artifacts via gateway | book.config.json, PDF proof receipts | Build/publish requires GitHub-hosted CI |
| 14 | Service discovery → Native Federation discovery | AIFT-OS `internal/nervous` node registry with versioned capabilities; H2 announcements (`federation.node.announced` envelopes carrying the node's own registry record + endpoint, relayed and fetched over transport); `internal/discoveryengine` (repository scan, not network); #224 announcements (open, Python worker); VPS `ops/gateway` host routing | partial (offline lab proven) | none | Discovery as capability announcements over nervous transport | `nervous.Node{Capabilities}` + `aift.federation.node-announcement.v1` | H3: announcements are signed statements (`aift.trust.statement`, kind announcement) verified by every receiving server against its own registry, so relays cannot alter them; #224 not yet expressed as nervous envelopes |
| 15 | CI → Sovereign execution and verification nodes | VPS `ops/sovereign-runner` (ephemeral worker, main-only release broker, verifier supervisor; 13/13 local tests per VPS ledger); AIFT-OS `federation_automation` secure cloud worker | partial (not commissioned) | **GitHub Actions is mandatory today** for every required check | Sovereign runner fleet producing exact-head receipts | Exact-SHA receipts, required-check parity | No commissioned host; required checks only exist in GitHub |
| 16 | Certificates & trust → Federation-native trust authority | AIFT-OS `internal/transport`: CA mode (`aift transport ca/enroll`) and, since H2, pinned node-local identities (`aift transport keygen`, `serve --trust pinned`, `dial --peer-key-id`); CRL reload per connection; AIFT-Genesis `manifests/trust.manifest.json`; ULP-002 Ed25519 receipt keys | partial | Cloudflare edge TLS + public CAs (boundary for browsers) | Federation trust authority: pinned identities + signed introductions / threshold issuance | Key id = SHA-256(SPKI) pinned in the node registry and by dialers | H3: operators pin only trust roots (introducer capability); k-of-n signed introductions, rotation signed by old and new key with an overlap window, propagated signed revocations with replay protection. Remaining: production root keys (founder), introducer-revocation threshold, timed expiry of admissions |
| 17 | Backups & recovery → Distributed Living Genome recovery | nervous Backup/VerifyBackup/RestoreBackup; modulectl verified backups/rollback; VPS #56 offline backups; AIFT-Forge Living Genome package; AIFT-Runtime `runtime/living_genome.py` (read-only adapter); AIFT-Genesis `manifests/living-genome.manifest.json` | partial | GitHub as canonical source (bridge) | Living Genome manifest as the recovery index across nodes | LivingGenome schema (Genesis), package manifest (Forge) | No cross-node restore drill; genome is knowledge packaging, not state recovery |

## 2. Duplicated or competing implementations and recommended reconciliation

**D1 — Two OAuth 2.0 / OIDC issuers (highest priority; founder decision pending, relayed 2026-12-15; the native server is now AIFT-OS #244, positioned as FUIP's agent lane).** www #109 (FUIP Identity Center, JS on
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
| H2 | Transport: audience-bound content delivery (`fetch`), `aift transport dial` client, node-local keys with pinned public identities (no CA) — **implemented, PR stacked on #245** | H0 | None (code); review |
| H3 | Trust authority without manual key exchange: signed introductions (a trusted node vouches for a new key id), key rotation with overlap, revocation gossip over nervous, detached announcement signatures, per-node subscription scope grants, pinned mode for `aift federation serve` — **implemented with temporary test keys, PR stacked on #246** | H2 | Signing/governance change: **explicit approval** for any production root or introduction key |
| H4 | FIAM single registry with bindings (D2); account create/authenticate offline (step 3); app access bound to node identity (step 5) | H1, H3 | Credential/identity governance: explicit approval for any production migration |
| H5 | Discovery as signed capability announcements (step 4, D7); cross-node lease coordination (step 8) | H2, H4 | None for offline lab |
| H6 | Native inference node: provision verified Aetherion weights into the offline lab, inference via node transport (step 7) | H2 | Model licence/provenance confirmation; no paid services |
| H7 | Artifact gateway + sovereign storage bound to node identity; replication and restore drills (steps 9, 10 full) | H3, D5 | Commissioning of real hosts |
| H8 | Sovereign CI runners with exact-head receipt parity alongside GitHub required checks | H7 | Infrastructure + ruleset changes: **explicit approval**; GitHub checks are not removed |
| H9 | Public boundary adapters (DNS, public TLS, mail) isolated and documented; Cloudflare reduced to bridge | H4–H8 | DNS, credentials, production deployment: **explicit approval** |

## 4. Offline multi-node acceptance environment

Design: N independent `aift` processes on one host, each with its own durable nervous store,
node-local key and revocation list, inside an unprivileged network namespace with loopback only
(`scripts/holographic-offline-acceptance.sh`). The test asserts isolation itself (external TCP and
DNS must fail when `AIFT_HOLO_REQUIRE_OFFLINE=1`). Node processes receive a minimal environment
with no tokens. Since H2 every node-to-node action is an `aift transport dial` process using that
node's own credential; the harness only writes envelope files, starts/kills processes and checks
outputs. There is no certificate authority in the lab. Since H3 operators pin only two trust roots;
the other nodes are admitted by signed introductions, and announcements, rotations and revocations
are signed statements (`aift transport sign`) verified by each receiving server.

### Step-status table

| Step | Component used / needed | H0 (#245) | H2 (#246) | H3 |
|---|---|---|---|---|
| 1 Initialize independently | `aift nervous status`; H2: `aift transport keygen` (key generated and kept by the node, 0600) | proven | **proven** | **proven** (4 nodes) |
| 2 Mutual trust | node registry (`aift nervous node register --key-id`) + pinned dial (`--peer-key-id`); H3: roots only + `aift nervous trust-policy --introduction-threshold 2` + signed introductions; negative controls: unregistered self-keyed node, impostor key for a registered id, wrong server pin | proven (CA) | **proven (no CA)** | **proven by 2-of-2 signed introductions**: only the 2 roots are pinned by operators; gamma and delta never exchange keys (12/12 pinned sessions); refused: un-introduced node, single-root introduction, non-introducer co-signer, introducer-capability escalation, relay-altered introduction, impostor key, wrong pin |
| 3 Account create/authenticate | Identity Center (issuer decision pending: #244 vs www #109) | not proven | not proven | not proven |
| 4 Discover services | announcement of the node's own registry record + endpoint, relayed by a seed node, fetched and matched against the receiver's registry, then a pinned session to the discovered endpoint | not proven | **proven** (offline lab) | **proven with signed announcements**: verified by the receiver's own server after relay; refused: relay-altered endpoint, stale announcement, impostor-signed announcement |
| 5 Access authorized apps | modulectl + identity-bound gateway (H4) | not proven | not proven | not proven |
| 6 Exchange messages | publish → recipient `receive` (deliver + fetch + client digest check + ack); replay idempotent; conflicting replay refused; non-recipient refused | partial | **proven** | **proven** |
| 7 Native inference | AIFT-Runtime llama.cpp + verified weights (H6) | not proven | not proven | not proven |
| 8 Coordinate engineering work | ULP-002 leases across nodes (H5) | not proven | not proven | not proven |
| 9 Replicate authorized artifacts | organization-visibility artifact pulled by a subscribed node; transport digest + artifact SHA-256 recomputed by the receiver; private artifact never routed and refused | partial | **proven** (single artifact, payload ≤ 256 KiB) | **proven under owner grants**: organization content requires the publisher's `audience` header; an artifact routed by the subscriber's own broad scope but granted only to another node is refused |
| 10 Recover after failure | SIGKILL + restart on the same store and key; pending content received | proven | **proven** | **proven** |
| 11 Revoke compromised authority | live CRL (`aift transport revoke`) + durable registry revocation (`aift nervous node revoke`) | proven | **proven** | **proven with signed rotation and propagated revocation**: rotation signed by old and new key, old key valid only inside the overlap; root-signed revocation relayed by two nodes into their own servers, delta refused at 3 nodes, replay idempotent, re-introduction refused |
| 12 Operate without external services | network namespace + minimal env | partial | partial (only the steps above run offline) | partial (`aift federation serve --trust pinned` exercised; only the steps above run offline) |

### H2 protocol additions

- `fetch` frame / `Client.Fetch` / `Store.FetchForSubscriber`: content is released only to a subscriber
  the event was routed to at intake, whose delivery is pending or acknowledged (not blocked or
  dead-lettered), never for events pending verification or rejected, and — because subscribers
  choose their own scopes — **private and workspace content only to its addressee (subject) or
  source**. Routing targets are stripped. The server returns the content digest
  (`nervous.ContentDigest`, identical to `EventDigest`); the client recomputes it and rejects a
  mismatch. Replay protection is the existing per-session frame sequence, event-id idempotency
  and per-source sequence.
- Pinned identities: `transport.GenerateIdentity` (refuses to overwrite an existing key),
  `Config.PinnedIdentities` (server accepts exactly one self-signed, in-window client certificate
  with client-auth usage; the existing registry key-id check then authorizes it) and
  `ClientConfig.PinnedKeyID` (client requires the server's key id to equal the pin; with a CA
  configured the pin is checked in addition to the chain). CA mode is unchanged.
- CLI: `aift transport keygen`, `aift transport serve --trust ca|pinned`, `aift transport dial`
  (`hello | publish | subscribe | deliver | fetch | ack | receive`).

### Remaining gaps after H2 (input to H3) — status after H3

1. Manual key exchange — **addressed**: only trust roots are pinned; other nodes are admitted by
   k-of-n signed introductions. The vouching keys here are temporary test keys; production roots
   need founder approval.
2. Key rotation — **addressed**: rotation signed by the old and the new key, old key accepted until
   `overlap_until` (at most 24 h).
3. Revocation per store only — **addressed**: signed revocation statements propagate between nodes
   (agent-driven relay) and are applied by each node's own server.
4. Subscriber-chosen scope for organization content — **addressed**: owner grant via `audience`.
5. Unsigned announcements — **addressed**: detached signatures verified by every receiver.
6. `aift federation serve` CA-only — **addressed**: `--trust pinned`.
7. Artifacts ≤ 256 KiB — open (H7).

### H3 protocol additions

- `internal/nervous/trust.go`: `SignedStatement` = exact statement bytes + PKIX public key + ECDSA
  P-256 signature over `SHA-256("aift.signed-statement.v1\n" || kind || "\n" || signer || "\n" || statement)`;
  the signer key id must equal SHA-256(SPKI). `Store.ApplyTrustBundle` checks every signer against
  **this store's** registry (current key, or previous key inside an overlap), freshness (issued ≤
  now+5 min, expires ≤ issued+7 days, not expired) and applies atomically to `nodes.json`:
  - announcement: signed by the subject's own key; capabilities must already be registered;
    records `endpoint`; older statements are refused (`trust_updated_at`), an identical replay
    reports `already_applied`.
  - introduction: identical bytes signed by ≥ `introduction_threshold` distinct active nodes with
    the `introducer` capability (local `trust-policy.json`, default 1, lab uses 2); the subject id
    and key must be unused; `introducer` can never be granted by introduction; revoked ids need the
    local operator.
  - rotation: signed by the current key and by the new key (proof of possession);
    `previous_key_id`/`previous_key_until` give the overlap.
  - revocation: signed by an introducer or the subject, naming the subject's current or previous
    key; terminal, so late and repeated delivery is idempotent.
- Transport: publish frames with contract `aift.trust.statement` (topic `federation.trust.*`)
  are verified and applied before storage; refused bundles are not stored and consume no source
  sequence. The handshake accepts `Node.AcceptsKey` (current key, or previous key inside the
  overlap). `publish_ok` carries the trust result.
- Owner grants: organization content is released only to its source or to nodes in the
  publisher-set `audience` header (comma-separated ids or `*`). `receive` reports routed-but-not-
  granted items under `refused` without acknowledging them.
- CLI: `aift transport sign`, `aift nervous trust-policy`, `aift federation serve --trust pinned`.

### Remaining gaps after H3 (input to H4)

1. Production trust roots do not exist: the lab's introducer keys are temporary. Creating root /
   introduction keys, choosing k-of-n and their custody is a **founder decision** (signing).
2. A single introducer can revoke another introducer (revocation threshold is 1 for fast
   containment). H4: require a threshold for revoking introducers and for rotating introducer keys.
3. Propagation is agent-driven (receive from a peer, publish into one's own server). H4/H5: a
   bounded relay worker with per-peer cursors, still on `internal/transport`.
4. Admissions do not expire and introductions are not re-checked after a root is revoked. H4:
   decide whether nodes introduced by a revoked root need re-vouching.
5. Revocation does not close sessions that are already open (checked at handshake). H4: re-check
   per frame or close sessions on revocation.
6. Grants are per event (`audience` header); there is no standing grant object or grant
   revocation. H4 (FIAM bindings, D2): owner-issued standing grants bound to node identity.
7. Accounts (step 3) and app access (step 5) remain blocked on the issuer decision (D1).
8. Artifacts ≤ 256 KiB (H7).

Run it:

```bash
go test -count=1 -v ./tests/holographic/                 # loopback, no isolation claim
AIFT_HOLO_RECEIPT=receipt.json bash scripts/holographic-offline-acceptance.sh   # loopback-only netns, isolation asserted
```

## 5. Executable acceptance tests and receipts

- `tests/holographic/offline_acceptance_test.go` — `TestHolographicOfflineAcceptanceSlice`;
  writes `aift.holographic.acceptance-slice.v3` receipts when `AIFT_HOLO_RECEIPT` is set.
- `internal/nervous/fetch_test.go` (audience binding, detached copies, tamper detection, dead
  letters, private addressee binding) and `internal/transport/pinned_test.go` (pinned mutual
  authentication, impersonation, wrong pin, CA chain refused in pinned mode, no-anchor refusal,
  key overwrite refusal, fetch audience binding over the wire).
- H3: `internal/nervous/trust_test.go` (tampering of every signed field, registry-bound
  announcements, introduction threshold/escalation/key reuse/expiry/future, rotation proof of
  possession and overlap expiry, revocation authority/replay/terminality, refused bundles not
  stored), `internal/nervous/fetch_test.go` (owner grants) and `internal/transport/trust_test.go`
  (introduction, rotation with overlap, revocation over the wire).
- H0 local results (#245, CA mode): 1, 2, 10, 11 proven; 6, 9, 12 partial.
- H2 and H3 local results are recorded on their PRs; exact-head CI receipts are recorded on the PRs and
  on www #82 / AIFT-OS #242, not in this file (a commit cannot contain its own SHA).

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
or engineering coordination across nodes; production trust roots (H3 uses temporary test keys);
autonomous gossip (H3 propagation is agent-driven); any quantum-resistance property.

## 8. Remaining production blockers requiring founder authorization

1. Canonical OAuth/OIDC issuer decision (D1): native Go Identity Center vs the #109 Worker.
2. Production signing keys (Identity Center JWKS, Federation trust root, artifact signing), including the H3 introducer root keys, their custody and the k-of-n introduction threshold.
3. Host commissioning for sovereign storage, runners and inference nodes (no resolvable host or
   SSH access is recorded in the VPS ledger).
4. Model weight provenance/licence confirmation for offline provisioning of Aetherion weights.
5. DNS/TLS for any public endpoint (e.g. ChatGPT connectivity to ULP-002).
