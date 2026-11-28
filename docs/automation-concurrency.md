# Automation concurrency and branch ownership (AIFT-OS)

This repository follows the Federation-wide convention proposed in the community-health repository: [`docs/automation-concurrency-convention.md`](https://github.com/AIFreedomTrustFederation/.github/blob/main/docs/automation-concurrency-convention.md). This page records only the AIFT-OS specifics. It documents working rules and changes no setting, ruleset or deployment gate.

## Rules for automation that writes here

- Branch names: `auto/<agent>/<topic>`. Dependabot (`dependabot/...`) and Copilot (`copilot/...`) keep their own prefixes. Branch from the latest `main`; keep one open integration PR per topic and check for an existing PR before pushing.
- Never force-push `main` or another agent's branch.
- Merge with squash. `main` requires the `bootstrap`, `collector` and `test` checks, so enabling auto-merge on a PR waits for them. Do not use administrator bypass flags.
- Read-only CI jobs use `group: ci-${{ github.workflow }}-${{ github.ref }}` with `cancel-in-progress: true` (as `ci.yml` does). Workflows that write to `main`, PR branches, releases or other repositories should use `group: integrate-${{ github.repository }}-${{ github.ref }}` with `cancel-in-progress: false`. Deployment workflows keep their own per-environment group and their existing confirmation inputs and protected environments.
- Declare explicit job-level `permissions:`; the repository default token is read-only.
- The ruleset controller (`scripts/federation_rulesets.py`) is audit-only and refuses `--apply`.

Merging source is not authorization to deploy, restart or change production.
