# Archived dependency snapshots

The `package-lock.json` files captured in the 2026-06-27 diagnostics and
introspection snapshots under `reports/` were renamed to
`package-lock.json.snapshot.txt` (AIFT-SECURITY-01). Content is unchanged and
kept as historical record.

They were point-in-time copies of other repositories' lockfiles, not
installable manifests of this repository, but GitHub's dependency graph
treated them as live lockfiles. That produced ~1,400 Dependabot alerts and
dozens of Dependabot PRs that could never be meaningfully applied here. The
source repositories carry their own current lockfiles and alerts.

The sibling `package.json` snapshots are unchanged.
