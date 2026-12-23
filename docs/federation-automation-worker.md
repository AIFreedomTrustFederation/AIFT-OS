# AIFT Federation Automation: existing App worker

This branch implements a **phone-independent worker foundation** for the already registered **AIFT Federation Automation** GitHub App, ID **5861093**. It does **not** register a new App. This is code on an unmerged branch, **not a deployed or operational 24/7 service**. It complements the separate unmerged AIFT-OS controller PR #73 and preserves the existing read-only federation evidence collector.

## Implemented

- 8-minute RS256 JWTs signed from an owner-private PEM using OpenSSL (key contents never enter arguments or logs); authenticated `/app` identity must equal 5861093 and the installed account must equal AIFreedomTrustFederation.
- Short-lived installation tokens restricted to a single repository and exactly requested read or write scopes, with token response readback. No personal GitHub CLI token is used.
- Signature-verified HMAC-SHA256 webhook endpoint on **127.0.0.1 only**; deduplicated delivery and exact-head events; bot and non-default push filtering.
- SQLite WAL-backed durable jobs, bounded queue (300 active), continuous exponential retries capped at one hour, serialized job admission and ownership, coalesced periodic audits, expired lease recovery, structured no-secret audit records, initial paused state, local pause/resume/status CLI, systemd example for independent hosting.
- Read-only operator console and evidence JSON at `http://127.0.0.1:8787/` and `/api/jobs` on an approved running host; live job records are displayed without inferred merge readiness. Remote administrative controls are intentionally absent. Commands can be copied for authorized host-shell execution.
- Read-only, bounded open-PR and exact-head check-run sampling. **Merge readiness is always unverified**: branch rules, review requirements, and conflicts are not independently evaluated.
- Opt-in deterministic whitespace-only formatting of narrowly allowed files under `docs/`, after reading applicable root and nested `AGENTS.md` instructions and pinning their blob SHAs in the draft PR, into isolated branches and **draft PRs only**. Requires both `AIFT_ENABLE_DOC_PROPOSALS=1` and membership in `AIFT_WRITE_REPOS`; never auto-merges.

## V10 execution supervision

- Each claimed job is executed by a fixed Python child module under the existing App identity. The supervisor uses a monotonic hard deadline (default 300 seconds, configurable with `--job-timeout 30..1800` before the `run` subcommand), renews the 240-second lease every 30 seconds, and kills the isolated POSIX child process group on timeout or lost ownership.
- A failed attempt is preserved and retried; a hung child cannot indefinitely renew its own lease. Periodic audits for the same repository are coalesced until the earlier audit completes. The 300-job ceiling remains; this is not a distributed cross-host queue or an exactly-once remote write guarantee.
- Scheduler discovery errors are logged and temporarily backed off without preventing already queued jobs from running.
- Native GitHub Actions runs the offline worker regression suite on PRs, applicable main pushes, manual dispatch and an hourly schedule after merge to the default branch. The exact checkout SHA is checked and published in the run summary. This is independent regression execution, not proof that an external AI agent executed a repair.
- A worker's attempt result, queue transition, audit entry and accepted non-credit receipt are committed in one SQLite transaction. Receipt validation or persistence failure leaves the attempt recoverable after its lease expires. This is local transactional durability, not independent completion authentication or exactly-once external writes.
- Completion credit is gated (V10.1): only an independently verified, signed, operation-bound evidence envelope from an enrolled host key earns it. Worker audits, proposals and inference results never claim engineering completion credit. No new GitHub credentials or App permissions are introduced.

## V10.1 local Aetherion path, operation-bound evidence and cross-host recovery (draft, not deployed)

- **Local inference only by default.** `inference` jobs (`enqueue-inference --repo R --prompt-file F`) run in the supervised child through `federation_automation/providers.py`. The only executing provider is `aetherion-local`: llama-server at a literal loopback origin (default `http://127.0.0.1:18080`, `AIFT_AETHERION_URL`), authenticated with an owner-private 0600 key file (`AIFT_AETHERION_API_KEY_FILE`). `localhost`, non-loopback hosts, HTTPS, paths, credentials in URLs and the reserved legacy `8080`/`8794` and gateway `8796` ports are refused. Redirects are never followed, so the key cannot reach another origin. Offline, malformed or oversized responses are UNAVAILABLE and retried with the existing bounded backoff; a rejected key is BLOCKED. Results carry request/response SHA-256 digests and a source attribution; content is bounded to 8 KiB.
- **External GPT/Claude dispatch (operator-approved 2026-12-02 9:04 and 10:47 AM PT; approval record on www #82).** Off by default; needs all three opt-ins: `AIFT_EXTERNAL_PROVIDERS=openai,anthropic`, the repository in `AIFT_EXTERNAL_REPOS`, and the job naming `--provider openai|anthropic`. Requires `AIFT_OPENAI_MODEL` / `AIFT_ANTHROPIC_MODEL` and a key from `OPENAI_API_KEY` / `ANTHROPIC_API_KEY` (or an owner-private `*_FILE`). Calls only `https://api.openai.com/v1/chat/completions` and `https://api.anthropic.com/v1/messages`, never follows redirects, refuses prompts with credential-like material, 60 s timeout, at most 2 in-call retries on 408/409/425/429/5xx/529 or network errors, then the queue's bounded backoff. 401/403/other 4xx are BLOCKED, not retried. Keys never enter results, receipts, logs or errors. No engine provisions keys: only the operator adds them, on the worker host. The worker never falls back from local to external: a job runs only on the provider it names. `engine:gpt` / `engine:claude` handoff adapters (`AIFT_ENGINE_DISPATCH`) remain and make no network call; they never count as completed.
- **Authenticated, operation-bound evidence.** With `AIFT_EVIDENCE_KEY_FILE` (owner-private PKCS#8 Ed25519 key), each finished attempt gets an Ed25519 signature over the exact queue operation (job id, attempt, kind, repository, payload digest, source SHA), the sealed receipt digest and provider digests (local or external). It is written in the same SQLite transaction as job state and receipt; a signing failure rolls everything back and leaves the job recoverable. The `operation_evidence` table is append-only. Producer and verifier signatures are verified in-process with the `cryptography` library so public keys are never written to a temporary file (signing uses in-process Ed25519 against the existing protected host key).
- **Completion credit gate (replaces the #166 hard block).** `receipts.verify(..., evidence=, trusted=, verifier_id=)` grants credit only when the receipt is otherwise ACCEPTED against live GitHub evidence, claims completion of a credit-eligible kind, carries a CI run attempt verified on the exact SHA, carries no existence-only attestation, and its evidence verifies against the key enrolled for that receipt's worker, checked by a different verifier id. Offline or self-asserted PASS (GPT Release finding 7334268451), unrelated green CI, existence-only attestation, unsigned, self-check, unenrolled, wrong-host, forged, handoff-only, replayed or pending records get no credit; each is a named regression test. **Credit stays impossible until the operator enrolls a host key himself.** Engines sign their own receipts with `python3 -B -m federation_automation.hostkey sign-receipt`.
- **Per-host key enrollment (operator only).** Engines never generate, hold or enroll keys. The operator, on each host, as the worker user: `python3 -B -m federation_automation.hostkey generate --out /var/lib/aift-federation-automation/evidence-ed25519.pem --host-id HOST` (0600, refuses to overwrite, private key never leaves the host), then `... hostkey enroll --key <that path> --host-id HOST --registry config/trusted-evidence-keys` writes only `config/trusted-evidence-keys/HOST.pem`. The operator opens a PR adding that single public file; after merge set `AIFT_WORKER_ID=HOST` and `AIFT_EVIDENCE_KEY_FILE`. Revoke or rotate by PR. The registry loader refuses private key material. No production key is generated or stored by this repository.
- **Verifier attestation (credit gate).** Credit needs a second Ed25519 signature from an enrolled verifier host key (`python3 -B -m federation_automation.hostkey attest-receipt --key VERIFIER_KEY --receipt R.json --evidence E.json`) bound to the receipt digest, operation, exact source/result SHA, producer evidence and a `PASS` outcome. The verifier key must be enrolled, must not be the producer key, and must belong to a different host than the producing worker; a bare verifier id is rejected.
- **Execution before reporting / independent host acceptance.** `python3 -B -m federation_automation.acceptance --db COPY --trusted-keys-dir config/trusted-evidence-keys --verifier-attestations FILE` (a JSON list of attestation envelopes from `hostkey attest-receipt`) verifies the receipt chain, every receipt and every signature against enrolled public keys. Independence comes only from the same signed, enrolled, bound attestation rules as the credit gate (`evidence.verifier_errors`); `--verifier-id` is an optional claim that must equal the attester's enrolled host and never grants independence by itself. An execution is `completed` only when its producer key is enrolled for its worker, it was executed (handoffs never complete) and it carries a valid independent attestation; `credit` additionally needs a completion claim of a credit-eligible kind. Verdicts: `PASS` (at least one independently attested execution), `SELF_CHECK` (attestation made with the producer's key or host), `UNAUTHENTICATED` (producer-signed but no valid independent attestation: structural check only, nothing completed, no credit, exit code 5), `PENDING` (no authenticated execution), `FAIL` (any tampering or mismatch). Offline recovery without attestations keeps working and reports `UNAUTHENTICATED`. Scope is offline evidence acceptance, not live host, deployment or physical acceptance.
- **Cross-host recovery.** `checkpoint-export --out F` (source must be paused, no active lease) writes a signed bundle of queued, retrying and lease-expired jobs; `checkpoint-import --file F [--trusted-keys-dir config/trusted-evidence-keys]` on another approved host verifies it and admits all jobs atomically through normal admission (kind allowlist, repository scope, inference bounds, 300-job ceiling), preserving attempts and backoff (capped at one hour). Duplicates are skipped, replays are no-ops, stale (>24 h), tampered or untrusted bundles are refused. Do not resume the source host after export. This is durable-intent recovery, not exactly-once execution.
- **Idempotent draft-proposal recovery.** If a deterministic proposal branch already exists, the worker reports an existing PR (open or closed, never reopened), finishes a branch whose ref exists at the base without the commit, or opens the draft PR for a branch with exactly the expected one-file fix. Any other branch state is BLOCKED for human review and never overwritten.

## Not yet implemented or verified

No AI model or autonomous arbitrary code-writing agent, remote administrative console/approvals, cross-repository dependency solver, browser acceptance, production deployment, live App authentication, or live webhook verification is present. A scheduled audit is not equivalent to an operational AI coding system. Exact-head CI and a real draft PR created by this worker require live verification. There is no uptime claim.

## Safe operator runbook

1. Review the branch, run the offline regression workflow, and verify full AIFT-OS canonical tests. Do not merge without review.
2. On an **approved independent host**, install Python 3.13+, OpenSSL, and a reviewed working tree at `/opt/aift/AIFT-OS`. Preserve existing files and key backups. The Android key is not accessible to this worker or ChatGPT; securely provision the already downloaded PEM using an approved method and set permissions to 0600. The revised `scripts/bootstrap_local_app_key.py --apply` searches accessible Downloads, cryptographically checks App ID 5861093, discovers Client ID, and requires `.github` plus `AIFT-Runtime` read-only producer API access before configuring the existing Actions evidence secret and variable. Pass `--downloads-dir` when Android storage is not automatically visible; no private key is pasted or uploaded to chat. Do not paste or upload it into chat.
3. Set `AIFT_APP_PRIVATE_KEY_FILE` to a private path and execute `python3 -m federation_automation.service check-auth`; review the returned App ID, Client ID, installation ID, and permission names. GitHub App metadata cannot be read by a personal token. If permissions are missing, obtain approval before changing the App configuration.
4. Configure `AIFT_WEBHOOK_SECRET_FILE` with a private random 32–256 byte secret, and an HTTPS reverse proxy forwarding authenticated webhook POSTs to the loopback-only `/webhook`. Do not expose `/healthz` publicly. Configure push and pull_request subscriptions in the existing App only after authorization.
5. Optionally adapt `deploy/aift-federation-worker.service` and manage the PEM and webhook secret using systemd credentials or another approved secret store. This file is an **example, not an installed service**. Set monitored restart policies, backup/encryption of the SQLite DB, alerting, TLS verification, and tested recovery procedures.
6. Initially the queue is **paused**. Resume through the local CLI, not a public endpoint. Use the same `--db` for service and controls:

```sh
python3 -m federation_automation.service --db /var/lib/aift-federation-automation/jobs.db status
python3 -m federation_automation.service --db /var/lib/aift-federation-automation/jobs.db resume
python3 -m federation_automation.service --db /var/lib/aift-federation-automation/jobs.db enqueue-audit --repo AIFreedomTrustFederation/AIFT-OS
python3 -m federation_automation.service --db /var/lib/aift-federation-automation/jobs.db pause
python3 -B -m unittest discover -s tests -p test_federation_automation_core.py -v
```

7. To opt in to one safe formatting test, explicitly configure `AIFT_ENABLE_DOC_PROPOSALS=1` and an appropriate `AIFT_WRITE_REPOS` allowlist, resume, then enqueue a `docs/<non-sensitive>.md` formatting job. No supported operation merges or deploys.

## Acceptance evidence still required

- [ ] `/app` authenticates as App 5861093 and installation ID/repository coverage is verified.
- [ ] Collector separately validates read-only `contents:read`/`actions:read` scopes on `.github` and `AIFT-Runtime`.
- [ ] Approved independent host remains running after Android disconnects.
- [ ] Webhook signature negative tests, delivery and dedup, recovery and pause/resume work on host.
- [ ] A safe worker job produces a **real draft PR**, with validated exact-head CI; no merge/deployment.
- [ ] Branch protection, rulesets, reviews, approval gating, logs and restoration verified.

**No changes to GitHub App registration, branch protections, secrets, production routes or public deployments are performed in this branch.**

## Dependency scope triage

Read-only audit reports now classify Dependabot changes using actual changed-file paths, bounded file counts and before/after PR head/base readback. Historical `reports/introspection/` and `reports/diagnostics/` manifests are `STALE_SCOPE` and must be preserved; mixed scopes require review. Unknown or incomplete scopes fail closed. Active manifests are only candidates for review, not permission to merge: required checks, dependency version changes, base freshness and sensitive dependency identity still need independent verification. The worker never automatically closes or merges PRs. Dependabot PR webhooks route to a targeted exact-head audit; other bot webhooks remain ignored. Periodic discovery scans up to five pages of fifteen PRs, and explicitly records whether the bounded scan reached its end. A targeted event or incomplete scan never claims full coverage. Duplicate page records fail closed. PR #178 is the regression example.

### Offline acceptance boundary

Independent host signatures authenticate the recorded operation, but do not independently prove GitHub state. The offline acceptance command never awards engineering completion credit, even for a signed and countersigned completion claim. Such claims stay pending live verification through `receipts.verify` with an independent GitHub evidence source; existing signed-credit positive and negative tests remain in place.

### External retry and disclosure boundary

External inference jobs have a durable maximum of three claimed attempts, with at most three HTTP requests per attempt (initial plus two retries). Deterministic blocked errors, including malformed/oversized replies, authorization or prompt-policy failures, terminate immediately. Expired leases and imported/pre-upgrade retry jobs cannot bypass the attempt cap. A terminal completed attempt records an exhausted recovery receipt without credit; an interrupted attempt with no verified outcome records a durable queue audit event, not a fabricated receipt. Other local and audit retry behavior is unchanged. An operator must explicitly submit new work after exhaustion; this is a per-job cap, not a global provider spend budget. The external prompt guard rejects common Bearer and credential-assignment forms in addition to known token shapes; this heuristic is not proof of absence of sensitive data. External dispatch remains off by default.

### Dependabot alert discovery (opt-in)

Set `AIFT_ENABLE_DEPENDABOT_DISCOVERY=1` only after App 5861093 has the approved repository-level Dependabot alerts **read** permission (`vulnerability_alerts: read`). Existing periodic repository audits then acquire a separate repository-scoped read-only installation token. They read up to 15 open alerts per severity, critical first, capture advisory/package/manifest/range/first-patched-version metadata and never dismiss, repair or merge. A full page sets `coverage_complete: false`; no empty result proves remediation. Missing permission, malformed response or duplicate alerts blocks the audit instead of reporting a false clean state. Targeted PR audits and disabled deployments retain their existing behavior. Pagination beyond the sample cap, alert-to-repair queue admission, isolated dependency updates, independent alert closure readback and live deployment verification remain follow-up work. Do not enable against production until the permission, regression tests and operator review are verified.

### Recovery admission hardening

Checkpoint import requires an enrolled key bound to the claimed source host, a paused destination with no running jobs, and unique job identities. Same-identity unfinished jobs retain the maximum attempts and latest backoff; completed/dead jobs are not revived. Different payloads at the same ID or coalesced different IDs block the entire import. This is not distributed fencing: operators must stop/fence the old host independently before resuming the new one. Signed checkpoints may contain private prompt data; transport and store only within authorized protected hosts.

The existing loopback operator console now displays recorded receipt counts and credit, checkpoint imports, lease counts and completed discovery separately from job state. Missing ledger tables are shown as not recorded. Failed refreshes clear stale displayed job results. This is a local snapshot, not proof of live engineering acceptance or distributed health; no new control endpoint or public data feed.

### Graph-to-worker advisory bridge

After #182 is integrated, the existing Go graph can emit `aift graph impact AIFT-Runtime --json` or `aift graph resolve verify`. Save the advisory JSON on the approved host and use `python3 -m federation_automation.service --db /var/lib/aift-federation-automation/jobs.db enqueue-graph-audits --file FILE`. The worker validates exact advisory shapes, rejects executable fields, out-of-organization identities and ambiguous entries, admits only existing read-only audit jobs atomically and coalesces already pending full audits. The existing App installation still enforces access at execution. No source freshness, graph completeness, canonical ownership, CI dispatch, dependency-ordered execution or merge authorization is inferred from this file. This is a narrow discovery-to-queue bridge, not an automatic engineering executor.

### Android and Termux worker compatibility

Evidence signing uses in-process Ed25519 through the
cryptography package. Existing signature formats, key
identifiers, independent verifier requirements and
operation-bound evidence contracts are preserved.

Private-key publication retains atomic no-overwrite
semantics. Where Python does not expose os.link,
the implementation requires renameat2 with
RENAME_NOREPLACE. Unsupported operations fail closed.

The cryptography dependency is required for evidence
signing and verification, but remains lazily imported.

The Android compatibility regression suite covers
signature interoperability, changed-key rejection,
existing-file protection and symlink protection.
Passing offline tests does not constitute production
deployment or independent execution acceptance.

### V43 Article VI executable authorization (A0-A3)

This increment adds a policy module and a decision gate to the existing
`federation_automation` package. It does not start a service, a queue, a second
ledger or a registry. Decisions are sealed records appended to the **existing**
receipts ledger (`receipts.Ledger`, table `receipts`) under their own schema, so
they inherit the append-only triggers, the per-worker hash chain and the replay
protection already used for execution receipts. `receipts.verify` dispatches
them; `acceptance.accept` lists them but never treats them as executions.

Schemas:

* `aift.policy/v1` — the trusted policy (repositories, A0-A3 tiers, standing
  authorizations, enrolled independent verifier public keys, sovereign
  principals, static revocations, financial ceilings and reserve floor,
  protected-integration/deployment settings, global limits).
* `aift.plan/v1` — the request: exact source/base commit, actions, path and
  permission scope, attempt/runtime/operation limits, validity window, an
  optional standing-authorization reference and/or a sovereign grant. The plan
  carries its own SHA-256 (`plan_sha256`) over the plan without that field.
* `aift.operation/v1` — one action to perform: exact plan binding, source SHA,
  requester, attempt, permissions, paths, deadline, transport, optional
  approver/amount/deployment/rollback context.
* `aift.authorization-evidence/v1` — the independent collector's observation:
  exact observed/base SHA, coverage completeness, observation/expiry, per-check
  head SHA/status/conclusion, protected-branch flag, optional deployment/rollback
  facts and an `evidence_sha256` self-hash. For A1 and above the evidence must
  also carry a `bind` of policy version, plan hash and source SHA.
* `aift.independent-verification/v1` — a signature by an enrolled verifier host
  over the binding of plan hash, operation nonce, source SHA, policy version and
  evidence hash.
* `aift.authorization-decision/v1` / `aift.authorization-revocation/v1` — the
  sealed gate outcome (or revocation) appended to the ledger.

Classification is computed from the **operation**, never from a plan label:
unknown actions, unknown repositories or missing tier context are `UNCLASSIFIED`
and resolve to a read-only denial. A0 needs passing automated verification;
A1 additionally binds the exact commit and policy version; A2 requires an
explicit, unexpired, scoped standing authorization plus an independent verifier
plus predefined limits; A3 requires a separate sovereign grant from a principal
on the sovereign allowlist, distinct from the requester, and still fails closed
without it. Scope is intersected, not replaced: operation permissions must
equal the plan permissions, plan permissions must equal the tier grant, every
operation path must match a plan/grant pattern, and the repository must be in
both the plan and the policy. Any extra permission, out-of-plan path, unknown
action or failed required check is a denial. Financial amounts are checked
against the policy ceiling, the plan ceiling and the standing/sovereign ceiling,
and against spendable funds after the reserve floor; a disabled financial
authority denies any financial action. Protected integration requires
pull-request transport (never a direct push), verified protected-branch state at
the exact base, a reviewer who is not the requester and passing protected
checks. Deployment requires post-deploy evidence on the exact SHA, healthy
checks and a rollback plan; rollback requires a pre-authorized target the
collector verified and that is not the current deploy. All of these are
evaluated before any effect, and a failed check can never be overridden by a
bypass flag.

CLI (offline; no GitHub call is made by the gate):

```sh
python3 -m federation_automation.service authorize \
  --policy policy.json --plan plan.json --operation operation.json \
  --evidence evidence.json --verifier verification.json \
  --db /var/lib/aift-federation-automation/jobs.db --now 2026-12-08T10:05:00Z
# exit 0 = allow, 1 = deny, 2 = malformed input/not recorded

python3 -m federation_automation.service verify-decision \
  --decision decision.json --db jobs.db

python3 -m federation_automation.service revoke \
  --db jobs.db --target-type authorization --target sa-docs \
  --revoker owner --reason "key rotation"

python3 -m federation_automation.service retest \
  --plan plan.json --operation operation.json --policy policy.json \
  --evidence evidence.json --verifier verification.json \
  --prior decision.json --db jobs.db
# (add --diagnosis diagnosis.json to supply a pre-computed diagnosis; otherwise
# the gate diagnoses the prior denial itself)
```

`retest` refuses the prior nonce (replay), prior evidence (not fresh), a plan or
source drift, an attempt-budget violation and any diagnosis that does not
explicitly allow a retest. A failed check is only retried when the collector
declared the failure transient, the level is A0/A1, attempts remain and the
evidence is new; the gate never lowers a ceiling, waives a check or re-authorizes
an A2/A3 operation. Revocation records are append-only and take effect for every
later evaluation, including operations that were previously allowed.

Tests: `tests/test_federation_automation_authorization.py` (34 tests) and
`tests/test_federation_automation_authorization_controls.py` (15 tests) cover
unclassified defaults, every A0-A3 boundary, explicit A2 authorization and
independent verification, A3 failure closed, scope/permission mismatches, stale
or drifted plans, replay, expired and partial evidence, failed checks with and
without bypass, credential scope mismatches, financial ceiling and reserve
guards, revocation of a live authorization/principal/plan, decision and ledger
tamper/replay, diagnosis and bounded retesting, protected integration,
deployment verification and rollback. The full `tests` discovery run is green (574 tests: 111 s on CPython 3.14.9,
100 s on CPython 3.13.5); the hosted job runs the focused suites on 3.13 plus
`compileall` and a clean-tree check.

Non-claims: this is an offline policy and evidence gate. It does not call
GitHub, does not perform the operation, does not hold or rotate credentials, and
does not move money. The policy, plan, evidence and verifier files are
operator-supplied; a real deployment must enroll verifier keys on independent
hosts, collect evidence from the trusted collector, and store the ledger with
the same custody as the worker. Independent acceptance, live GitHub evidence,
deployment, production activation and any merge remain separate evidence and are
not claimed here.
