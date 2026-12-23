# HFS17 dependency census and historical snapshot normalization — 2026-12-21

Status: **LOCAL_VERIFIED / PRODUCTION_NOT_AUTHORIZED**. This branch is an
exact-head candidate. It is not merged, deployed, independently accepted, or
covered by a production authorization.

## 1. What the reported 498 actually was

The authenticated Dependabot query for `AIFreedomTrustFederation/AIFT-OS`
returned **2,295 alert records: 1,797 fixed and 498 open**. The 498 open
records collapse to **88 unique advisories** (advisory + package + ecosystem).
The commission's severity table is an alert-instance count, not a count of
distinct production weaknesses:

| Measure | Alert instances | Unique advisories |
|---|---:|---:|
| Open total | 498 | 88 |
| Critical | 60 | 8 |
| High | 157 | 31 |
| Medium | 250 | 42 |
| Low | 31 | 7 |
| Critical + high | 217 | 39 |

The split by manifest surface is the important reconciliation:

| Surface | Open instances | Unique advisories |
|---|---:|---:|
| Archived 2026-06-27 snapshots under `reports/` | 495 | 86 |
| Active `pnpm-lock.yaml` | 3 | 3 |

**495 of the 498 open alert instances (86 of 88 unique advisories) are
historical copies of other repositories' manifests.** They are not AIFT-OS
installable dependencies. The active surface has exactly three open alerts:
`semver` 6.3.1, `zod` 3.25.76, and `esbuild` 0.27.3, all transitive entries in
the root `pnpm-lock.yaml`. The 217 critical/high instances are therefore
historical snapshot records, not 217 live production weaknesses; the only
active high-severity exposure was Zod.

The claimed AIFT-OS source tree `f16444f85a5a0268c899e801b0bb3fe3b9c2a04f`
is **not resolvable** in the canonical clone or the accessible AIFT-OS work
clones (`git cat-file -t` returns not found). The inventory therefore uses the
actual snapshot tarballs and file hashes, and records that the claimed tree is
not present in the accessible object store. This is a source-provisioning gap,
not a reason to reconstruct missing content.

## 2. Root cause

`reports/diagnostics/20260627-174933/repos/<repo>/package.json` and
`reports/introspection/20260627-181154/{modules/aift-os/reports/diagnostics/...,nodes/local/repositories/<repo>/dependencies/package.json}`
contain point-in-time copies of other repositories' manifests. GitHub's
dependency graph treats `package.json` files as live manifests even though
they are archival evidence. The earlier lockfile cleanup
(`905b1cc`, AIFT-SECURITY-01) renamed 24 snapshot `package-lock.json` files to
`.snapshot.txt`, but left the sibling `package.json` files executable by the
dependency graph. That left 495 open alert instances across 30 snapshot files.

The 30 files contain **10 unique contents**, each copied three times (one per
snapshot tree/location). They are not 30 distinct dependency sets.

## 3. Implemented on this branch

1. **Normalized the historical manifests.** Renamed all 30
   `reports/**/package.json` snapshots to `package.json.snapshot.txt` with
   byte-identical content. No live `package.json` remains under `reports/`.
2. **Added an inventory with recoverability.**
   `reports/historical-package-manifest-inventory.json` records every archived
   file's original path, archived path, SHA-256, byte size, snapshot group,
   duplicate count/content ID, and the tarball(s) that contain the exact
   bytes. It records 30 archived manifests, 10 unique contents, zero live
   manifests under `reports/`, and all 30 entries recoverable from the two
   snapshot tarballs. Private repository identifiers are redacted in the
   public inventory (9 entries across three private repositories); the
   original paths remain recoverable from the tarballs and are recorded by
   path digest.
3. **Added the census tool and tests.**
   `tools/hfs17_dependency_census.py` classifies and deduplicates alerts by
   advisory/package, splits active from archived surfaces, inventories and
   verifies snapshots, checks an SBOM for residual vulnerable versions, and
   renders the dashboard. `tests/hfs17/test_dependency_census.py` has seven
   tests covering duplicate snapshot deduplication, mixed active/historical
   advisories, range operators, SBOM residual exposure, inventory hashes and
   duplicates, tarball recovery, live-manifest rejection, and private-path
   redaction.
4. **Added the machine-readable census and SBOM.**
   `security/hfs17/aift-os-dependency-census.json` records the 498/88 split,
   severity counts, active and historical manifest paths (private paths
   redacted), and per-advisory instance counts. `security/hfs17/aift-os.cyclonedx.json`
   is a CycloneDX 1.7 SBOM generated from the remediated lockfile (494
   components).
5. **Added the dashboard projection.** `security/hfs17/index.html` is a
   self-contained, access-controlled-safe projection showing the 498/88 split,
   the three active advisories, historical counts, and SBOM component totals.
   It contains no credentials, private keys, or private repository names.
6. **Remediated the three active alerts** with dependency overrides in
   `pnpm-workspace.yaml` and a regenerated `pnpm-lock.yaml`:

   | Package | Before | After | Advisory | Justification |
   |---|---|---|---|---|
   | `esbuild` | 0.27.3 | 0.28.1 | GHSA-g7r4-m6w7-qqqr (low, Windows dev-server path traversal) | Patch release; build tooling only. The existing `@esbuild-kit/esm-loader` indirection is retained. |
   | `semver` | 6.3.1 | 6.3.2 | GHSA-rfgr-cjwv-66j6 (medium, ReDoS in range parsing) | Patch release in the same major; build-time Babel dependency. |
   | `zod` | 3.25.76 | 4.6.7 | GHSA-mrhx-c7xc-m3w5 (high, memory exhaustion in array validation) | No 3.x patched release exists (first patched is 4.6.6); the workspace already uses Zod 4 for generated clients. `drizzle-zod` 0.8.3 remains and typechecks/builds against Zod 4.6.7. |

   No new dependencies were introduced. Mature external components
   (`drizzle-zod`, `orval`, `drizzle-kit`, Vite) are retained; the changes are
   version overrides within the existing graph.
7. **Wired the gate.** `scripts/dev.sh` now runs the seven HFS17 unit tests and
   the snapshot/SBOM consistency check inside `verify_fast`, so the canonical
   `make verify` gate covers them. A scheduled
   `.github/workflows/hfs17-dependency-census.yml` runs the check, unit tests,
   and dashboard reproducibility weekly and on manual dispatch.

## 4. Verification actually run

From the branch worktree at the exact head:

- `python3 -B -m unittest tests.hfs17.test_dependency_census -v` — **7 tests, 0 failures**.
- `python3 tools/hfs17_dependency_census.py check --repo . --sbom security/hfs17/aift-os.cyclonedx.json --advisories security/hfs17/aift-os-dependency-census.json` — **PASS**: no live `package.json` under `reports/`, all 30 archived entries present with matching digests and tarball recovery, and no SBOM component in the three active vulnerable ranges.
- `pnpm install --frozen-lockfile --ignore-scripts` — passes the lockfile/supply-chain policy check (495 entries).
- `pnpm run typecheck` — passes (all workspace projects).
- `pnpm build` — passes (mockup sandbox, api-server, and aift-os-landing builds).
- `make verify` — **passes**, including the new HFS17 tests/check, Go coverage
  59.2% against a 33.3% baseline, 8/8 architecture invariants, MoBox UXI
  smoke, and the full repository artifact policy.
- Inventory regeneration: 30 archived manifests, 10 unique contents, 0 live
  manifests, 30/30 recoverable, 9 private-redacted entries.

**Hosted CI:** not yet run on this branch. Local green results are source
verification, not hosted CI. The branch has no hosted run until it is pushed
and an existing dispatchable workflow is run (or the owner's protected process
hands it to CI).

## 5. Dependabot readback status

The three active advisories are remediated in this branch's lockfile, but
Dependabot alert state is tied to the default branch. The alerts are **not
closed on the default branch yet**, and none were dismissed, disabled, or
bulk-closed. After the candidate is merged and the default branch rescans, the
three active alerts should move to fixed; the 495 snapshot alerts should stop
producing new instances and the historical inventory remains the evidence
record. Re-read the alerts at the merged head before claiming closure. This
document does not claim alert closure.

## 6. Non-claims

- No merge, deploy, Cloudflare/Pages/DNS/TLS change, or production
  commissioning.
- No independent acceptance; this branch was authored and verified by the
  engineering session, not by a separate verifier.
- No claim that the 495 historical alerts are "fixed" in Dependabot; they are
  normalized out of the active surface and preserved as inventory evidence.
- No claim that the missing `f16444f...` tree exists or was reconstructed.
- No claim of physical redundancy, multi-node execution, or production
  availability from local tests.

## 7. Next actions

1. Owner/protected process: merge this exact head, or open/accept a PR if the
   no-new-PR rule is lifted for this increment. Do not merge a moving head.
2. Re-read Dependabot alerts at the merged default head; record the new counts
   and any residual alert in the coordination ledger.
3. Independent verifier (ALO'ha or another non-author) runs the same check and
   full gate at the merged head, then posts acceptance with the exact SHA.
4. Refresh the census with the owner's authenticated GitHub token if the alert
   count changes; regenerate the SBOM/dashboard only with a reviewed lockfile.
5. Provide the `f16444f...` object or its source repository if the claimed
   historical tree must be reconciled; otherwise record the provisioning gap.