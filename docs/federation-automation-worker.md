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
- **Engine handoff (opt-in, off by default).** `AIFT_ENGINE_DISPATCH=gpt,claude` enables `engine:gpt` / `engine:claude` handoff adapters that make no network call and read no key; a dispatch is a non-executed `proposal` receipt and never counts as completed. The worker never falls back from local inference to another provider. OpenAI/Anthropic API adapters are a separate stacked PR.
- **Authenticated, operation-bound evidence.** With `AIFT_EVIDENCE_KEY_FILE` (owner-private PKCS#8 Ed25519 key), each finished attempt gets an Ed25519 signature over the exact queue operation (job id, attempt, kind, repository, payload digest, source SHA), the sealed receipt digest and provider digests (local or external). It is written in the same SQLite transaction as job state and receipt; a signing failure rolls everything back and leaves the job recoverable. The `operation_evidence` table is append-only.
- **Completion credit gate (replaces the #166 hard block).** `receipts.verify(..., evidence=, trusted=, verifier_id=)` grants credit only when the receipt is otherwise ACCEPTED against live GitHub evidence, claims completion of a credit-eligible kind, carries a CI run attempt verified on the exact SHA, carries no existence-only attestation, and its evidence verifies against the key enrolled for that receipt's worker, checked by a different verifier id. Offline or self-asserted PASS (GPT Release finding 7334268451), unrelated green CI, existence-only attestation, unsigned, self-check, unenrolled, wrong-host, forged, handoff-only, replayed or pending records get no credit; each is a named regression test. **Credit stays impossible until the operator enrolls a host key himself.** Engines sign their own receipts with `python3 -B -m federation_automation.hostkey sign-receipt`.
- **Per-host key enrollment (operator only).** Engines never generate, hold or enroll keys. The operator, on each host, as the worker user: `python3 -B -m federation_automation.hostkey generate --out /var/lib/aift-federation-automation/evidence-ed25519.pem --host-id HOST` (0600, refuses to overwrite, private key never leaves the host), then `... hostkey enroll --key <that path> --host-id HOST --registry config/trusted-evidence-keys` writes only `config/trusted-evidence-keys/HOST.pem`. The operator opens a PR adding that single public file; after merge set `AIFT_WORKER_ID=HOST` and `AIFT_EVIDENCE_KEY_FILE`. Revoke or rotate by PR. The registry loader refuses private key material. No production key is generated or stored by this repository.
- **Execution before reporting / independent host acceptance.** `python3 -B -m federation_automation.acceptance --db COPY --trusted-keys-dir config/trusted-evidence-keys --verifier-id HOST` verifies the receipt chain, every receipt and every signature against enrolled public keys only. It lists authenticated executions (`completed` only when the key is enrolled for that worker and the verifier is independent; handoffs never complete) and marks every other receipt *unverified*. Verdicts: `PASS`, `SELF_CHECK` (verifier is a producer), `PENDING` (no authenticated execution), `FAIL` (any tampering or mismatch). Scope is offline evidence acceptance, not live host, deployment or physical acceptance.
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
