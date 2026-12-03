# Historical dependency reconciliation — 2026-12-03

Classification is based on changed-file records and PR metadata, not titles alone. At the audit, 31 open Dependabot PRs modified only archived manifests under reports/introspection or reports/diagnostics. These are not operational update targets. Preserve the original historical bytes and route real exposure to the authoritative repository.

| Snapshot group (as recorded in the public archive) | AIFT-OS PRs | Disposition |
|---|---|---|
| AIFT-Forge | #177 | Hold pending source exposure verification |
| biozone-harmony-boost | #175, #176 | Hold pending source exposure verification |
| repo-brainstorm-backend-forge | #156, #157, #159, #161, #172, #174 | Hold pending source exposure verification |
| tastycutz | #109, #110, #111, #112, #113, #114, #115, #116, #117, #118, #120, #121, #122, #123, #124, #125, #126, #158, #160, #168, #169, #173 | Hold pending source exposure verification |

#178 was closed without merging. Its authoritative follow-up biozone-harmony-boost#17 merged at 35c8fe610d0fd3503c5c24a382bb9829cbd9186b. Do not treat that fix as covering other advisories.

## Prevention and verification

The root npm Dependabot entry excludes only the two historical report trees. All explicit active workspace entries and all security alert settings are preserved. GitHub's dependency graph can still recognize archived manifests; exclusion of updates is not proof that dependency alerts disappear. See https://docs.github.com/en/code-security/reference/supply-chain-security/dependabot-options-reference#exclude-paths and https://docs.github.com/en/code-security/concepts/supply-chain-security/dependency-graph-data.

After integration, observe actual Dependabot behavior. Do not disable security alerts, dismiss vulnerabilities, or bulk-close the backlog until upstream exposure is mapped. For each candidate, re-read the exact head and actual changed files, identify the authoritative repository and dependency version, link any verified remediation, then close only the archive-only PR. Unresolved exposures remain in the engineering queue.

The worker classifier merged in #179 is read-only and bounded to a PR sample. Full pagination, bot-event routing, independent acceptance, overlap detection, live installation and recovery remain separate work. Coordinate with existing V10.1 PRs #170 and #171 rather than introducing competing worker implementations.
