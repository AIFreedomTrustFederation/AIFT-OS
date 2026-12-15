# HFS-09.1 Federation Source and Branch Reconciliation

Generated: `2026-12-15T23:59:00Z`

This is a reconciliation of the authenticated census against the committed public registry.
It does not claim commissioning, deployment, or independent acceptance.

## Summary

- Census repositories: 25
- Public / private census entries: 20 / 5
- Registry entries: 24 (20 public / 4 redacted private)
- Public current: 6
- Public stale: 0
- Public observed ahead: 13
- Public observed ahead of accepted: 1
- Public revision drift: 0
- Public missing: 0
- Public branches / open PRs recorded: 374 / 219
- Private matched / unmatched: 4 / 1

## Entries

| ID | Visibility | Census | Registry | Status | Next action |
|---|---|---|---|---|---|
| `federation:repo:redacted-1` | private | redacted | redacted | redacted-matched | Retain in authorized private evidence; do not publish names, heads, branches, or dependencies. |
| `federation:repo:redacted-2` | private | redacted | redacted | redacted-matched | Retain in authorized private evidence; do not publish names, heads, branches, or dependencies. |
| `federation:repo:redacted-3` | private | redacted | redacted | redacted-matched | Retain in authorized private evidence; do not publish names, heads, branches, or dependencies. |
| `federation:repo:redacted-4` | private | redacted | redacted | redacted-matched | Retain in authorized private evidence; do not publish names, heads, branches, or dependencies. |
| `federation:repo:redacted-5` | private | redacted | redacted | redacted-unmatched | Retain in authorized private evidence; do not publish names, heads, branches, or dependencies. |
| `federation:repo:github` | public | `9d3e8d1842a9` on `main` | `399a5b6f8881` / `valid` | observed-ahead | Update the observed snapshot or retain it with an explicit authoritative-snapshot rationale; do not treat it as accepted or deployed. |
| `federation:repo:ai-freedom-trust` | public | `d9bc7b58a258` on `main` | `dc2acf6b1bee` / `valid` | observed-ahead | Update the observed snapshot or retain it with an explicit authoritative-snapshot rationale; do not treat it as accepted or deployed. |
| `federation:repo:aift-forge` | public | `cb44464f93be` on `main` | `08c6312c7f25` / `valid` | observed-ahead | Update the observed snapshot or retain it with an explicit authoritative-snapshot rationale; do not treat it as accepted or deployed. |
| `federation:repo:aift-genesis` | public | `0f293706a9d1` on `main` | `78f36a238a45` / `valid` | observed-ahead | Update the observed snapshot or retain it with an explicit authoritative-snapshot rationale; do not treat it as accepted or deployed. |
| `federation:repo:aift-os` | public | `4091519872a7` on `main` | `e58b0bab8a1a` / `valid` | observed-ahead-of-accepted | Do not overwrite the accepted revision. Record the observed revision separately; reconcile acceptance only with independent evidence. |
| `federation:repo:aift-runtime` | public | `8b319ea68edc` on `main` | `bc42fa220db4` / `valid` | observed-ahead | Update the observed snapshot or retain it with an explicit authoritative-snapshot rationale; do not treat it as accepted or deployed. |
| `federation:repo:aift-skills` | public | `0f8a2104e39a` on `main` | `0f8a2104e39a` / `missing` | present-current | No source/branch reconciliation action. |
| `federation:repo:aether_coin_biozonecurrency` | public | `05360c400ecf` on `main` | `f7076b842a73` / `valid` | observed-ahead | Update the observed snapshot or retain it with an explicit authoritative-snapshot rationale; do not treat it as accepted or deployed. |
| `federation:repo:aetheriangovernance` | public | `1ff415c07db4` on `main` | `1ff415c07db4` / `valid` | present-current | No source/branch reconciliation action. |
| `federation:repo:booksmith-federation-os` | public | `405ee470a57c` on `main` | `86fd631d0f2b` / `valid` | observed-ahead | Update the observed snapshot or retain it with an explicit authoritative-snapshot rationale; do not treat it as accepted or deployed. |
| `federation:repo:openmontage` | public | `471f5824d5a0` on `main` | `71c392c9b7c5` / `valid` | observed-ahead | Update the observed snapshot or retain it with an explicit authoritative-snapshot rationale; do not treat it as accepted or deployed. |
| `federation:repo:themindofall` | public | `227eb9fb68de` on `main` | `227eb9fb68de` / `valid` | present-current | No source/branch reconciliation action. |
| `federation:repo:vps` | public | `e6771a663306` on `main` | `ebc2ff6654a8` / `valid` | observed-ahead | Update the observed snapshot or retain it with an explicit authoritative-snapshot rationale; do not treat it as accepted or deployed. |
| `federation:repo:aifreedomtrustfederation.github.io` | public | `039c7901c903` on `main` | `039c7901c903` / `valid` | present-current | No source/branch reconciliation action. |
| `federation:repo:biozone-harmony-boost` | public | `ddb4b81a845c` on `main` | `fc8f56067657` / `valid` | observed-ahead | Update the observed snapshot or retain it with an explicit authoritative-snapshot rationale; do not treat it as accepted or deployed. |
| `federation:repo:booksmith-ai` | public | `3f95804a3db7` on `main` | `8dd918a51917` / `valid` | observed-ahead | Update the observed snapshot or retain it with an explicit authoritative-snapshot rationale; do not treat it as accepted or deployed. |
| `federation:repo:capital-city-provisions` | public | `12dc1835cf25` on `main` | `c1449a8151d9` / `valid` | observed-ahead | Update the observed snapshot or retain it with an explicit authoritative-snapshot rationale; do not treat it as accepted or deployed. |
| `federation:repo:chktex` | public | `ddc266672baf` on `master` | `ddc266672baf` / `valid` | present-current | No source/branch reconciliation action. |
| `federation:repo:mobox` | public | `e7efaa053d2e` on `main` | `e7efaa053d2e` / `valid` | present-current | No source/branch reconciliation action. |
| `federation:repo:www.aifreedomtrust.com` | public | `8721f36fa78d` on `main` | `48a1ee6fdd1d` / `valid` | observed-ahead | Update the observed snapshot or retain it with an explicit authoritative-snapshot rationale; do not treat it as accepted or deployed. |

## Limitations

- The census is access-scoped, not a complete source audit.
- A current source/branch match is not commissioning, deployment, or independent acceptance.
- Private repository details are retained only in authorized private evidence storage.
- Missing entries require an explicit manifest or exclusion decision; absence is not proof of nonexistence.
