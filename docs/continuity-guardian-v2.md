# Continuity Guardian V2 — Trusted Live Evidence Collector

Status: Movement Two implementation (trusted live GitHub evidence + V2 guardian composition).
This document describes what is implemented now. It does not implement the protected executor,
dependency-aware merge ordering, remote worker activation, independent acceptance, or console/OS
integration; those are Movements Three through Nine of the V37 directive.

This document complements `docs/continuity-guardian-v1.md` and does not replace it.

## 1. What exists and what this adds

Existing canonical pieces:

- `federation_automation/continuity.py`: the V1 side-effect-free merge eligibility decision
  (`Guardian.assess`, `Evidence`, `Candidate`, `GuardianDecision`).
- `federation_automation/core.py`: the GitHub App client, `ApiError`, response detail access,
  repository/name validation, durable queue, receipts and the rest of the existing
  Federation Automation infrastructure.
- `federation_automation/service.py`: the existing command surface (`check-auth`, `receipts`,
  `providers`, checkpoint, enqueue, etc.).
- `federation_automation/acceptance.py`, `checkpoint.py`, `evidence.py`, `receipts.py`,
  `supervisor.py`: the acceptance, checkpoint, evidence, receipt and supervision contracts
  that later movements must reuse.
- `docs/continuity-guardian-v1.md`, `docs/federation-automation-worker.md`,
  `docs/remote-worker.md`, `docs/BOUNDED-SOURCE-VERIFICATION.md`,
  `docs/PHASE-12-FEDERATION-GRAPH.md` and the website integration ledger.

Added by this movement:

- `federation_automation/live_evidence.py`: the trusted live GitHub evidence collector and the
  V2 guardian composition.
- `federation_automation/service.py`: the `live-evidence` read-only CLI command.
- `tests/test_federation_live_evidence.py`: 24 regression/adversarial tests.
- The #181 worker workflow's path filter and regression step for the new test.
- This document.

The collector is read-only. It performs no merge, no repository write, no receipt, no ledger
synchronization, no worker claim, no external model call and no deployment. It produces a
`LiveEvidence` object and, when evaluated, a `GuardianDecision`. It is an evidence adapter, not
an executor.

## 2. Evidence model

`collect_evidence` builds a `LiveEvidence` from authenticated GitHub responses. The model records:

- repository identity/id, installation id/owner, App permissions, and read-only verification;
- the PR number, exact head/base SHA, base ref, draft state, mergeability/state;
- head/base commit SHAs and tree SHAs, merge-base SHA, compare status, tree and merge-base
  verification;
- the complete changed-path inventory (paginated) with the reported count;
- required checks from the applicable branch rulesets and/or legacy branch protection, their
  source app IDs, the exact-head check-run results and the source verification flag;
- workflow runs for the exact head, for corroboration and exact-head evidence;
- reviews, approvals, eligible reviewers, allowed users/teams, CODEOWNERS-derived owners,
  required review count, dismissed/stale approvals, changes requested and the review verdict;
- the default branch tip, the base branch tip, whether the base is current/default, and the
  default branch;
- the caller-supplied dependency plan and recovery probe result;
- the collection timestamp and the evidence-trust flag.

The V1 `Evidence` remains the V1 projection (`_to_v1`): candidate, required checks, review
satisfaction, branch protection, mergeability, recovery, trust, expected checks, check head and
complete changed paths. The V2 `guardian_assess` composes the V1 decision with the additional
V2 gates. The V1 decision is not replaced or reinterpreted.

`GuardianDecision` is frozen and contains:

- `eligible` (the V2 answer),
- `reasons` (the V1 plus V2 gate reasons),
- `risk` (routine or heightened),
- `v1` (the authoritative V1 decision), and
- `live` (the evidence snapshot).

The evidence-trust rule is binary and fail-closed: `evidence_trusted=True` only if every
required stage completed and every verification passed. A missing, partial, unreadable,
uncertain or unauthorized stage is an error. It is never interpreted as "no restriction".

## 3. What is collected

### 3.1 Repository and installation scope

The collector verifies the repository `full_name` and id, the authenticated installation id and
owner (`AIFreedomTrustFederation`), and that the App token carries exactly the read-only
`EVIDENCE_READ` scopes. A broader or different scope, or a different installation owner, is a
security rejection. The token is not used to write.

### 3.2 Exact candidate identity

The PR head SHA must equal the caller-supplied expected head, and the PR base SHA must equal the
expected base. The head/base commit and tree SHAs are fetched and compared; the merge base and
compare status are verified. A stale PR head is rejected before commit/tree reads. Candidate
body, title, comments and labels are not used as authorization. The caller's expected head/base
are the authenticated inputs; candidate-controlled data cannot authorize its own integration.

### 3.3 Complete changed-path inventory

The changed paths are read with pagination. The reported `changed_files` count must equal the
collected count; a short page, a mismatched total or an unexpected shape fails closed. The
inventory is used for the scope/sensitivity check and for the duplicate/overlap analysis in later
movements. The collector does not silently accept a partial list.

### 3.4 Branch policies: rulesets and legacy protection

Both the repository rulesets and the legacy branch protection are collected for the base branch.
The applicable rulesets are the active branch rulesets whose ref conditions include the default
branch; the legacy protection is collected when accessible. The union is used for the required
checks, required reviews, code-owner review, thread resolution and other policy inputs.

Rulesets and protection are treated as policy, not optional. An inaccessible ruleset/protection
endpoint is a missing permission or incomplete evidence and fails closed. A 403/404 is never
interpreted as "no restriction". A ruleset/protection whose required checks do not match the
caller's expected checks is a fail-closed mismatch. The collector records which policy sources
applied and verifies the check-run source app IDs.

### 3.5 Reviews and eligibility

The review list is paginated. The collector records approvals, dismissed approvals, stale
approvals (against the current head), changes requested, and the required review count.
Eligible reviewers are resolved from the ruleset/protection allowed users and allowed teams
(team membership is read from the organization members API when a team is allowed), plus CODEOWNERS
owners when code-owner review is required. An approval from an ineligible reviewer does not count.
The review verdict is based on the live review API, not on a self-assertion by the candidate.

CODEOWNERS parsing is a bounded, explicit subset. It supports directory, file, glob (`*`, `**`, `?`)
and unanchored patterns, with owners resolved as users or `org/team` teams. Bracket, brace and
backslash patterns are rejected as unsupported rather than guessed. The root `/` pattern is
root-only: it does not own nested paths. A required code-owner rule with an unsupported pattern
fails closed.

### 3.6 Checks and workflows

Required check sources come from the applicable rulesets/protection. Check runs are read for the
exact head SHA; a check run from another SHA is stale evidence and fails closed. The required
check context must be present with a successful conclusion and a source app ID. A failed required
check is a valid policy rejection, not a collection failure. Workflow runs for the exact head are
read for corroboration and exact-head evidence; they are not a substitute for the required
checks.

### 3.7 Base, draft and mergeability

The default branch tip and the base branch tip are read. The base must equal the expected base and
be current unless the caller explicitly does not require it; the base branch must be the default
branch unless the caller explicitly does not require it. A draft PR is rejected. Mergeability must
be true and not dirty/blocked/draft/unknown; an unknown mergeability is not proof of mergeability.

### 3.8 Recovery and dependency inputs

The collector accepts an explicit recovery probe and an explicit dependency plan from the executor
(or graph) layer. It does not implement the executor's probes. The V2 requires the dependency plan
to be satisfied and the recovery probe to verify; missing inputs are not eligible. The probes are
trusted caller code, not candidate input; their failures are recorded and fail closed.

### 3.9 Evidence age and trust

The collector records the collection time. The V2 applies a maximum evidence age; stale evidence
is rejected. The evidence-trust flag is only true when the collection completed with all required
verifications. A signature, if later attached, would establish who made the statement, not that
the underlying engineering claim is true; independent live verification remains required for
completion claims.

## 4. Fail-closed behavior and classifications

Every collection failure raises `EvidenceUnavailable` with a stable reason, classification,
stage, endpoint, HTTP status, retryability, missing scope (when known), candidate SHA and a
redacted detail. The classification taxonomy includes authentication failure, authorization/
missing permission, unavailable connectivity, API error, incomplete evidence, stale evidence,
rate limiting, invalid identity, unsupported pattern and security rejection. The V2 reasons add
the guardian gates (`base_not_current`, `base_branch_not_default`, `dependency_order_not_satisfied`,
`recovery_not_verified`, `evidence_stale`, `untrusted_evidence`, `change_scope_mismatch`,
`human_review_required_for_sensitive_change`, `draft_candidate`, `required_checks_not_verified`,
`required_reviews_not_satisfied`, `branch_protection_not_verified`, `not_mergeable`, `recovery_not_verified`,
and the V1 reasons).

Rules:

- Pagination is bounded and must complete; a partial inventory is not accepted.
- A 403 with a zero remaining rate limit is a rate limit (retryable); a 403 without one is a
  missing permission (not retryable); a 404 on a policy endpoint is incomplete evidence; a 5xx is
  an API error (retryable).
- Missing ruleset/protection information, missing required checks, missing reviews, missing
  workflow/check evidence and unknown mergeability all fail closed.
- The candidate cannot widen its own scope, choose its own reviewers, change its own required
  checks, or ignore an inaccessible policy source.
- A failed required check is a policy rejection; a missing required check is a collection
  failure. Both result in no integration.
- The collector never guesses a ruleset, protection, reviewer, check or base when the API is
  unavailable.

## 5. App scopes and trust boundary

The collector requires the exact read-only `EVIDENCE_READ` scope set (contents, metadata,
pull requests, checks, actions, administration and organization members as applicable to the
policy/review resolution). It rejects broader or write scopes. The App installation owner must be
`AIFreedomTrustFederation`. The collector does not create tokens, does not write to GitHub, and
does not expose credentials.

The executor (Movement Three) must use a separate, narrowly scoped, revalidated authorization for
any merge. It must revalidate the candidate SHA, base, permissions, branch protections, required
checks/reviews, authorization, dependency order and recovery procedure immediately before the
mutation, and must use GitHub-native protected mechanisms. The collector's read-only evidence is
not a merge authorization and is not a signed completion receipt. The executor must produce the
existing signed receipt/evidence and independent verification; this movement does not implement
those.

## 6. CLI

The existing service command surface exposes a read-only collector:

```sh
python3 -B -m federation_automation.service live-evidence \
  --repo AIFreedomTrustFederation/AIFT-OS \
  --pr 191 \
  --head <candidate-sha> \
  --base <base-sha> \
  --checks test,unit \
  --path docs/guide.md \
  --category documentation \
  [--require-current-base] [--require-default-base]
```

The command uses the existing `AIFT_APP_PRIVATE_KEY_FILE`/App environment and the same installation
identity as `check-auth`. It prints a JSON `GuardianDecision` (including the V1 and V2 reasons) and
returns 0 when the collection and evaluation complete, even if the result is not eligible. It
prints the `EvidenceUnavailable` JSON and exits 2 when live evidence cannot be collected. The
manual CLI does not supply the recovery probe or dependency plan, so those V2 gates will normally
be unsatisfied for a manual invocation; the executor will supply them through the Python API.

The executor should call `collect_with_app(app, ...)` and `guardian_assess(candidate, live, ...)`
directly; the CLI is for controlled manual inspection and for demonstrating the read-only path.

## 7. Tests and verification

`tests/test_federation_live_evidence.py` contains 24 tests covering:

- complete exact evidence and a V1/V2 allow with dependency/recovery inputs;
- stale PR head rejected before commit reads;
- incomplete changed-path inventory;
- missing required check (collection failure) and failed required check (policy rejection);
- check run from the wrong head (stale evidence);
- ruleset/expected-check mismatch;
- inaccessible rulesets (missing permission, not "no restriction");
- rate limit (retryable) and server error (retryable);
- exact permissions/installation scope (write scope and wrong owner rejected before any read);
- pagination completing a 101-item inventory;
- draft, missing recovery and missing dependency plan rejections;
- candidate hiding a sensitive path (scope mismatch and heightened review);
- base-not-current, base-branch-not-default, evidence staleness and untrusted evidence gates;
- CODEOWNERS and team eligibility, plus the unsupported-pattern and root-pattern behavior;
- V1 authority and determinism, and the CLI JSON/exit behavior.

The full local suite was run with `python3 -B -m unittest discover -s tests -q` (549 tests, all
passing) on the V37 branch. The hosted #181 workflow runs the regression modules and the
new test file through the #181 worker workflow; the new test is added to its path filter and step.

The tests use an in-memory fake GitHub API, not live credentials. They verify the collector's
decision logic, fail-closed behavior and CLI contract. They do not prove a live GitHub App
installation, a real installation token, an enrolled remote worker, a controller, a verifier or a
live merge. Those are the Movement Five/Six prerequisites.

## 8. Reused components and non-goals

Reused: the existing GitHub App client and `ApiError`, `repo_ok`, the V1 `Candidate`/`Guardian`/
`Evidence`, the existing service command conventions, the #181 workflow and the existing test
harness. No new evidence format, ledger, state machine, queue, scheduler, identity registry or
acceptance engine was introduced. The collector does not merge, deploy, schedule, enroll a worker,
or create a receipt.

## 9. Known limitations

- CODEOWNERS is a bounded subset (no bracket/brace/backslash patterns); the root `/` is root-only;
  unanchored patterns are supported; team membership requires the organization members scope.
- The collector reads CODEOWNERS from the base branch; a candidate's own CODEOWNERS change is not
  applied to the current candidate's code-owner resolution.
- Ruleset/protection union, required-check app IDs, dismissal/staleness and mergeability are
  evaluated from the available API fields; merge-queue state and some ruleset parameters may not
  be fully exposed. The executor must revalidate with GitHub-native protections before any merge.
- Workflow runs are corroboration/exact-head evidence; the authoritative required checks are the
  check runs tied to the expected source app.
- Recovery and dependency probes are caller-supplied; the collector/guardian do not implement the
  executor's probes or graph traversal.
- The manual CLI does not supply recovery/dependency inputs; it will report those V2 gates as
  unsatisfied. The executor will supply them.
- The tests are fixture-based. The live GitHub App installation, installation token, enrolled
  worker, controller, independent verifier, live merge and cross-host recovery are not proven by
  this movement. The exact missing prerequisites are the live installation/token with the evidence
  scopes, an enrolled worker/controller/verifier, an authorized low-risk test candidate, and the
  independent review/acceptance.
- This movement does not implement the protected executor, dependency ordering, independent
  acceptance, remote worker activation, console/OS integration or persistent automation.

## 10. Next movements

Movement Three: dependency ordering, evidence freshness and the protected executor over the
existing durable queue, using `collect_with_app`/`guardian_assess` and adding revalidation and
GitHub-native merge authorization.

Movement Four: independent acceptance, signed receipts and post-integration verification using the
existing `acceptance.py`, `receipts.py`, `evidence.py` and verifier infrastructure.

Movement Five: activate the existing controller/worker/protocol infrastructure and prove
authenticated read-only execution (Scenario A).

Movement Six: the controlled interruption/recovery (Scenario C) and stale/protection enforcement
(Scenario D) exercises.

Movement Seven: the unified console/OS operational view using the existing console, CLI, registry
and Aetherion interface.

Movement Eight: persistent, bounded automation and restart continuity.

Movement Nine: integrate the verified movements into main and complete the canonical record.

Movement Two is complete as the trusted collector/guardian. The remaining movements are not
implemented here and must not be claimed by this change.