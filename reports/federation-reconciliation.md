# HFS-09.1 Federation Source and Branch Reconciliation

Generated: `2026-12-16T00:25:00Z`

This is a reconciliation of the authenticated census against the committed public registry.
It does not claim commissioning, deployment, or independent acceptance.

## Summary

- Census repositories: 25
- Public / private census entries: 20 / 5
- Registry entries: 24 (20 public / 4 redacted private)
- Public current: 19
- Public stale (old observed snapshot, not accepted/deployed): 0
- Public observed ahead: 0
- Public observed ahead of accepted: 1
- Public observed ahead of deployed: 0
- Public observed behind: 0
- Public revision drift/divergence: 0
- Public ancestry unverified: 0
- Public missing: 0
- Public branches / open PRs recorded: 374 / 219
- Private matched / unmatched / registry-only: 4 / 1 / 0

## Entries

| ID | Visibility | Census | Recorded | Recorded role | Ancestry | Status | Next action |
|---|---|---|---|---|---|---|---|
| `federation:repo:redacted-1` | private | redacted | redacted | redacted | redacted | redacted-matched | Retain in authorized private evidence; do not publish names, heads, branches, or dependencies. |
| `federation:repo:redacted-2` | private | redacted | redacted | redacted | redacted | redacted-matched | Retain in authorized private evidence; do not publish names, heads, branches, or dependencies. |
| `federation:repo:redacted-3` | private | redacted | redacted | redacted | redacted | redacted-matched | Retain in authorized private evidence; do not publish names, heads, branches, or dependencies. |
| `federation:repo:redacted-4` | private | redacted | redacted | redacted | redacted | redacted-matched | Retain in authorized private evidence; do not publish names, heads, branches, or dependencies. |
| `federation:repo:redacted-5` | private | redacted | redacted | redacted | redacted | redacted-unmatched | Retain in authorized private evidence; do not publish names, heads, branches, or dependencies. |
| `federation:repo:github` | public | `9d3e8d1842a9` on `main` | `9d3e8d1842a9` / `valid` | observed-snapshot | n/a | present-current | No source/branch reconciliation action. |
| `federation:repo:ai-freedom-trust` | public | `d9bc7b58a258` on `main` | `d9bc7b58a258` / `valid` | observed-snapshot | n/a | present-current | No source/branch reconciliation action. |
| `federation:repo:aift-forge` | public | `cb44464f93be` on `main` | `cb44464f93be` / `valid` | observed-snapshot | n/a | present-current | No source/branch reconciliation action. |
| `federation:repo:aift-genesis` | public | `0f293706a9d1` on `main` | `0f293706a9d1` / `valid` | observed-snapshot | n/a | present-current | No source/branch reconciliation action. |
| `federation:repo:aift-os` | public | `4091519872a7` on `main` | `e58b0bab8a1a` / `valid` | accepted-merged | ahead (+22/-0) | observed-ahead-of-accepted | Do not overwrite the accepted revision. Record the observed revision separately; reconcile acceptance only with independent evidence. |
| `federation:repo:aift-runtime` | public | `8b319ea68edc` on `main` | `8b319ea68edc` / `valid` | observed-snapshot | n/a | present-current | No source/branch reconciliation action. |
| `federation:repo:aift-skills` | public | `0f8a2104e39a` on `main` | `0f8a2104e39a` / `missing` | observed-snapshot | n/a | present-current | No source/branch reconciliation action. |
| `federation:repo:aether_coin_biozonecurrency` | public | `05360c400ecf` on `main` | `05360c400ecf` / `valid` | observed-snapshot | n/a | present-current | No source/branch reconciliation action. |
| `federation:repo:aetheriangovernance` | public | `1ff415c07db4` on `main` | `1ff415c07db4` / `valid` | observed-snapshot | n/a | present-current | No source/branch reconciliation action. |
| `federation:repo:booksmith-federation-os` | public | `405ee470a57c` on `main` | `405ee470a57c` / `valid` | observed-snapshot | n/a | present-current | No source/branch reconciliation action. |
| `federation:repo:openmontage` | public | `471f5824d5a0` on `main` | `471f5824d5a0` / `valid` | observed-snapshot | n/a | present-current | No source/branch reconciliation action. |
| `federation:repo:themindofall` | public | `227eb9fb68de` on `main` | `227eb9fb68de` / `valid` | observed-snapshot | n/a | present-current | No source/branch reconciliation action. |
| `federation:repo:vps` | public | `e6771a663306` on `main` | `e6771a663306` / `valid` | observed-snapshot | n/a | present-current | No source/branch reconciliation action. |
| `federation:repo:aifreedomtrustfederation.github.io` | public | `039c7901c903` on `main` | `039c7901c903` / `valid` | observed-snapshot | n/a | present-current | No source/branch reconciliation action. |
| `federation:repo:biozone-harmony-boost` | public | `ddb4b81a845c` on `main` | `ddb4b81a845c` / `valid` | observed-snapshot | n/a | present-current | No source/branch reconciliation action. |
| `federation:repo:booksmith-ai` | public | `3f95804a3db7` on `main` | `3f95804a3db7` / `valid` | observed-snapshot | n/a | present-current | No source/branch reconciliation action. |
| `federation:repo:capital-city-provisions` | public | `12dc1835cf25` on `main` | `12dc1835cf25` / `valid` | observed-snapshot | n/a | present-current | No source/branch reconciliation action. |
| `federation:repo:chktex` | public | `ddc266672baf` on `master` | `ddc266672baf` / `valid` | observed-snapshot | n/a | present-current | No source/branch reconciliation action. |
| `federation:repo:mobox` | public | `e7efaa053d2e` on `main` | `e7efaa053d2e` / `valid` | observed-snapshot | n/a | present-current | No source/branch reconciliation action. |
| `federation:repo:www.aifreedomtrust.com` | public | `8721f36fa78d` on `main` | `8721f36fa78d` / `valid` | observed-snapshot | n/a | present-current | No source/branch reconciliation action. |

## Limitations

- The census is access-scoped, not a complete source audit.
- A current source/branch match is not commissioning, deployment, or independent acceptance.
- Ancestry is claimed only for compare results with status ahead and behind_by zero; unverified pairs are not described as ahead or behind.
- Private repository details are retained only in authorized private evidence storage; stable IDs are not public identities.
- Missing entries require an explicit manifest or exclusion decision; absence is not proof of nonexistence.
