# Execution receipts (AIFT V10, work package V10-RECEIPT-01)

**Status:** code and offline regression tests. Not deployed. Since V10.1 (operator approval
2026-12-02), a completion claim earns credit only with signed, operation-bound evidence from a
host key enrolled in `config/trusted-evidence-keys/`, countersigned by an enrolled verifier key of a different host
(`--evidence`, `--trusted-keys-dir`, `--verifier-attestation`; a bare `--verifier-id` earns nothing), and only with live
GitHub evidence including a CI run attempt on the exact SHA and no existence-only
attestation. No host is enrolled yet; credit stays impossible until the operator enrolls one.
Engines never generate, hold or enroll keys. Federation Engineering owns the shared contract.

## Why

Earlier automation reported success without doing the work: acknowledgments instead of
commits, plans instead of changes, reports instead of evidence, and success claims nobody
checked. Stronger prompts did not fix that. A receipt is a claim that a program checks.

## Pieces

| File | Purpose |
|---|---|
| `schemas/execution-receipt.v1.schema.json` | The receipt format, for any language or engine. |
| `federation_automation/receipts.py` | Seal, validate, check GitHub evidence, replay ledger, CLI. Standard library only. |
| `federation_automation/service.py` | The existing worker writes a receipt for every finished job. |
| `tests/test_execution_receipts.py` | 53 offline regression tests, run in `federation-automation-worker-tests.yml`. |

## What a receipt says

Who ran it (`engine`, `provider`, `worker`), when (`scheduled_window`, `started_at`,
`completed_at`), on what (`repository`, exact `source_sha`), what kind of thing happened
(`operation.kind`), and what it produced (`exit_code`, `tests`, `changed_files`,
`result_sha`, `ci` run and attempt, `artifacts` with SHA-256, `attestations`,
`coordination` comment). It also records the permission decision, the recovery state,
one classification (`PASS`, `FAIL`, `BLOCKED`, `SKIPPED`, `UNAVAILABLE`,
`NO_ELIGIBLE_WORK`), whether it claims completion, and a SHA-256 `digest` chained to the
same worker's previous receipt (`prev_digest`).

`operation.kind` keeps apart the things SOP-ALOHA-001 says must not be confused:
`proposal`, `tool_invocation`, `api_read`, `command`, `repo_modification`, `test`,
`artifact`, `acceptance`. Only the last five can earn completion credit.

## How a receipt is judged

1. **Structure.** Every field present, no unknown fields, full 40-hex SHAs, UTC
   timestamps, Federation repositories only, no credential-like strings.
2. **Seal.** The digest must match. Any edit after sealing is rejected.
3. **Consistency.** For example, rejected: PASS with a non-zero exit code or failed
   tests; test totals that don't add up; a PASS test run with zero tests; completion
   claimed for a proposal, tool call or API read; PASS under a denied or
   approval-required policy; PASS after recovery was exhausted; NO_ELIGIBLE_WORK that
   changed files; finishing before starting, in the future, outside the scheduled
   window, or older than the maximum age (72 h by default).
4. **Replay.** In the ledger, the same digest or the same `execution_id` with different
   content is rejected, and so is a receipt that does not extend its worker's chain. The
   ledger is a SQLite table with append-only triggers. It survives restarts.
   `verify_chain()` recomputes every digest.
5. **Independent GitHub evidence**, only for what the operation produced:
   - `result_sha`: GitHub compare must show it **ahead** of `source_sha`, with exactly
     the claimed changed files.
   - `ci`: that run attempt must belong to this repository, test the exact commit, have
     the same attempt number and, for PASS, have concluded `success`.
   - `artifacts`: GitHub must report the same SHA-256 for that artifact name in that run.
   - `attestations`: GitHub must list an attestation for that digest.
   - `coordination`: the comment must exist.

   A documentation commit is never asked for an artifact, and an API read is never asked
   for CI.

Results:

- **ACCEPTED**: every check passed.
- **PENDING**: CI is still running, the evidence source is down, or the check ran
  offline. PENDING never earns credit and is not recorded, so it can be checked again
  later.
- **REJECTED**: anything else. A GitHub 404 for a referenced object means fabricated,
  not an outage.

Credit = ACCEPTED + PASS + `claims_completion` + a credit-eligible kind.

## Use

```sh
# Offline: structure, seal, consistency, replay. External claims stay PENDING.
python3 -m federation_automation.receipts receipt.json --ledger receipts.db

# Independent: also check every reference against GitHub with a read-only token.
GITHUB_TOKEN=... python3 -m federation_automation.receipts receipt.json \
  --ledger receipts.db --github-token-env GITHUB_TOKEN

# Worker ledger (same --db as the worker): recent receipts + chain integrity.
python3 -m federation_automation.service --db jobs.db receipts
```

Exit codes: `0` accepted, `3` pending, `1` rejected.

Set `AIFT_WORKER_ID` on each host. Otherwise the ID is a hash of the hostname.

## Known limits

- The worker's own jobs are read-only audits and draft-PR proposals, so they never
  claim completion credit. Credit receipts come from engines that commit, test or build.
- Artifact `sha256` is the digest GitHub reports for the uploaded artifact archive. A
  file inside the archive needs its own verification step.
- Attestation lookup needs `attestations: read`. The App's `EVIDENCE` grant does not
  include it, and this branch does not widen App permissions. Without it, attestation
  checks stay PENDING or are rejected as not found.
- Compare lists at most 300 files. Larger changes stay PENDING.
- Per-host Ed25519 signatures (`federation_automation/evidence.py`, `hostkey.py`) bind a
  receipt to its operation and host. Unsigned, self-checked, unenrolled, forged or
  handoff-only evidence stays PENDING without credit.
