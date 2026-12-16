# HFS-09.1 Federation reconciliation

This tool reconciles the authenticated HFS-09 repository census with the committed
AIFT-OS public Federation registry. It is a read-only comparison and report
generator, not a registry writer, deployment system, or authority.

## Inputs

- `census.json` — 25 accessible, non-archived repositories from the HFS-09 ledger.
  Public entries carry exact default branch, head SHA, branch count, and open PR count.
  Private entries are represented only by redacted placeholders; actual private names,
  heads, branch names, and dependencies remain in authorized private evidence storage.
- `registry/federation-registry.json` — the committed public registry (20 public and
  4 redacted private entries; 24 total).

## Usage

```bash
python3 tools/federation-index/reconcile.py \
  --census tools/federation-index/census.json \
  --registry registry/federation-registry.json \
  --out registry/federation-reconciliation.json \
  --report reports/federation-reconciliation.md \
  --generated-at 2026-12-15T23:50:00Z \
  --ancestry /tmp/ancestry.json
```

Fetch the ancestry map with:

```bash
python3 tools/federation-index/fetch_ancestry.py \
  --census tools/federation-index/census.json \
  --registry registry/federation-registry.json \
  --out /tmp/ancestry.json
```

Without `--ancestry`, differing public revisions are reported as
`ancestry-unverified`; they are never described as ahead or behind. The fetch
fails closed on API errors.

The generated JSON is deterministic except for `--generated-at`; the Markdown report
is derived from it. JSON and Markdown are written through temp files, fsync, and
rename; a failed replacement leaves the prior artifact intact and cleans its temp
file.

## What it reports

- Public entries: `present-current`, `observed-ahead` (registry head is a recorded observed snapshot behind the census), `observed-ahead-of-accepted` (the registry head is evidence-backed accepted/merged, while the census head is newer unaccepted source), `observed-ahead-of-deployed`, `revision-drift`, or `missing`.
- `revision` records `observed`, `candidate`, `accepted`, `deployed`, `recorded`, and `recorded_role` independently. A reconciliation never overwrites an accepted or deployed head.
- Private census entries: `redacted-matched` or `redacted-unmatched` against redacted
  private registry placeholders.
- Stable repository IDs of the form `federation:repo:<safe-name>`.
- Counts, source hashes, limitations, and a next action per entry.

## Branch/PR index

`build_branch_pr_index.py` extends the census into a deterministic public index
of 374 branch pointers and 219 pull requests. PR head branches are resolved to
their census heads when present. Merge, review, and check states are recorded as
`not-in-census`; the tool does not invent evidence. Private repositories are
excluded. The generated artifact is `registry/federation-branch-pr-index.json`.

```bash
python3 tools/federation-index/build_branch_pr_index.py \
  --census tools/federation-index/census.json \
  --out registry/federation-branch-pr-index.json
```

## Living Genomes

`manifests/living-genomes/` contains four module-level projections and
`manifests/identity-conventions.json`. Validate with:

```bash
python3 tools/living-genome/validate.py --check-index
```

The schema is `schemas/ModuleLivingGenome.schema.json`; the guide is
`docs/LIVING-GENOME.md`. This is a discovery projection, not a replacement for
existing manifests or a claim of acceptance.

## Non-claims

A current source/branch match is not commissioning, deployment, production readiness,
or independent acceptance. Missing entries require an explicit manifest or exclusion
decision; absence is not proof that a capability does not exist. Private details are
never written into this public tool's output. The census is access-scoped, not a
complete source audit.

## Tests

```bash
python3 -m unittest discover -s tools/federation-index -p 'test_*.py' -v
```

The tests cover current/stale/missing reconciliation, private redaction, duplicate
rejection, exact-head validation, and CLI output.