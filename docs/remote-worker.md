# Mysterion Zenith: authenticated outbound worker (offline implementation, not live)

Mysterion Zenith — Federation Automation Studio is the application-facing name for the existing Federation automation worker. GitHub App 5861093 retains its recorded provider identity, AIFT Federation Automation, until its registration is independently verified. The native package, service, queue, credentials and authority contracts are unchanged. This naming change does not establish live execution or production readiness.

This document describes the remote worker protocol added on
`feat/aift-remote-worker`. It is implemented and covered by offline tests. It is
**not deployed**, no GitHub App 5861093 installation token has been minted in
this environment, and no worker key has been enrolled. Those are live gates
requiring operator-held credentials and an independent verifier host.

The design reuses the existing AIFT-OS queue, GitHub App client, receipt ledger,
evidence signer and offline acceptance code. It does not create a second queue,
controller or automation system.

## Trust boundaries

- The **controller** holds the GitHub App private signing key, mints
  short-lived installation tokens, owns the durable queue and receipt ledger,
  authorizes job admission, and independently re-reads a pinned source object
  before accepting a PASS.
- The **worker** holds only an owner-private Ed25519 evidence key and a
  controller-minted, repository-scoped read-only installation token for the
  lifetime of one claim. It never receives the App private key, a write scope,
  a second repository, or a public terminal.
- The **operator** enrolls worker public keys in
  `config/trusted-evidence-keys/<worker-id>.pem` through the existing governance
  path (PR/merge). Removing the file revokes the worker immediately.
- Repository content, prompts and retrieved messages are untrusted data. They
  cannot select a job kind, repository, credential or execution scope.

## Protocol

Every controller request is an Ed25519 signature over:

```
method, path, timestamp (unix seconds), nonce (64 hex), raw body SHA-256
```

The controller verifies the signature against the enrolled public key for the
claimed worker id, rejects timestamps outside ±300 seconds, and rejects a reused
nonce for 15 minutes. Endpoints:

| Endpoint | Purpose |
| --- | --- |
| `POST /v1/enroll` | Prove possession of the enrolled key; register the worker row |
| `POST /v1/claim` | Atomically claim an eligible queued/retry job and bind a lease |
| `POST /v1/renew` | Extend the current attempt lease only with the current nonce |
| `POST /v1/finish` | Submit the sealed receipt, evidence statement/result, and finish atomically |
| `GET /healthz` | Unauthenticated liveness only; no queue, key or job data |

The controller returns a `prev_digest` (the worker's ledger head) so the worker
can sign a receipt that extends the existing hash chain. The finish transaction
verifies the receipt seal/structure/consistency/chain, the evidence signature,
the worker key enrollment, the exact job/attempt/kind/repository/payload/SHA
operation binding, and—for a PASS—the same pinned GitHub object through the
controller's App token. Only then does it transition the queue and append the
receipt and operation evidence in one SQLite transaction.

## Admission and resource limits

Defaults are deliberately narrow:

- `AIFT_REMOTE_JOB_KINDS=source_verify` only. Audit, inference and doc-format
  jobs are not remotely claimable unless an operator explicitly enables them.
- `AIFT_REMOTE_REPOS=AIFreedomTrustFederation/AIFT-OS` only.
- Remote attempt cap: 3 per job; the controller dead-letters an unleased job at
  the cap and keeps the queue bounded at 300 active jobs.
- Lease: 240 seconds by default; renewal every 30 seconds; hard job timeout
  300 seconds by default (configurable 30–1800).
- External inference remains disabled and outside this protocol. No paid
  dispatch, billing change or provider fallback is introduced.
- The worker enforces the same kind/repository allowlist locally and revalidates
  the `source_verify` payload before executing. The child token can only read
  the one claimed repository; it cannot request write permissions or another
  repository.

## Live setup (operator-held credentials)

Controller:

```sh
# App key and webhook secret stay in the platform secret store / systemd
# credentials, never in the repository or the process arguments.
python3 -m federation_automation.remote_controller \
  --db /var/lib/aift-remote/controller.db \
  --trusted-keys-dir /etc/aift/trusted-evidence-keys \
  --bind 127.0.0.1 --port 8788 \
  --app-key /run/credentials/aift-app:app.pem \
  --controller-id aift-controller
```

Terminate TLS in a reverse proxy on the same host and forward only the four
`/v1/*` paths and `/healthz` to loopback. Do not expose the controller directly
or publish a terminal. The controller refuses a non-loopback plain-HTTP bind
unless `AIFT_REMOTE_ALLOW_PLAIN=1` is explicitly set.

Worker:

```sh
# On the worker host, as the worker user:
python3 -m federation_automation.hostkey generate \
  --out /var/lib/aift-remote-worker/evidence-ed25519.pem --host-id worker-01
# Example only: set AIFT_CONTROLLER_URL to the authorized verified HTTPS origin.
# Publish only the public key through the operator's enrollment PR, then:
python3 -m federation_automation.remote_worker \
  --controller-url "${AIFT_CONTROLLER_URL:?set the verified controller origin}" \
  --worker-id worker-01 \
  --key /var/lib/aift-remote-worker/evidence-ed25519.pem \
  --repo AIFreedomTrustFederation/AIFT-OS \
  --job-kind source_verify \
  --interval 30 --lease 240 --renew 30 --timeout 300 \
  --state-file /var/lib/aift-remote-worker/state.json
```

The worker exits 2 with a precise blocked reason when its key is not enrolled,
when the controller is unavailable with a non-retryable error, or when the
controller offers a job outside its local allowlist.

## Recovery semantics

- Controller crash: the queue and ledger are SQLite/WAL and durable; leases
  expire and the job is reclaimed. The receipt chain is per worker and is not
  lost.
- Worker crash: the controller reclaims after the lease. The attempt is counted;
  after the remote cap the job is dead-lettered for a new operator submission.
  Source verification is read-only and idempotent, so re-execution is safe.
- Finish response lost: the worker retries the same sealed receipt; the
  controller returns a duplicate success when the receipt is already recorded,
  and rejects replayed/tampered receipts or stale leases.
- Renewal lost: the child is aborted and the lease expires; no false completion
  is recorded.
- Revocation: removing the enrolled public key rejects every new and in-flight
  authenticated request; existing leases are not a bypass. A revoked worker row
  is likewise rejected by `/v1/enroll`; resubmitting the same key cannot
  reactivate it. Reinstatement requires an explicit operator action.
- Transport: the client does not follow redirects, caps controller responses at
  1 MiB, and rejects malformed JSON; the internal controller listener stays on
  loopback behind authorized TLS.

## Offline verification

From the repository root:

```sh
python3 -B -m unittest tests.test_remote_worker -v
python3 -B -m unittest discover -s tests -p 'test_federation_automation_*.py'
```

`tests/test_remote_worker.py` and `tests/test_remote_transport.py` exercise over HTTP: enrollment, claim, renew,
finish, receipt chain across two jobs, independent verifier acceptance via a
second enrolled key, attempt-cap dead-lettering, lease expiry/reclaim, stale
finish rejection, replayed nonces, unenrolled/revoked workers, tampered results,
duplicate finish idempotence, child token scope, and the existing App token path
with read-only permissions. It uses a locally generated worker key and a pinned
fake Git object server; it does not claim live App authentication or a separate
physical host.

## What is still required for Gates H05–H12

1. Operator supplies the existing App 5861093 private key to the controller
   through the approved secret mechanism. Do not copy it to the worker.
2. Operator runs `check-auth` and verifies App ID 5861093, the unique
   AIFreedomTrustFederation installation, the AIFT-OS-only read scope, and the
   short token lifetime.
3. Operator enrolls the worker host key through the existing governance path.
4. Operator performs one live source_verify job and an independent verifier
   attestation on a separately authorized host.
5. Operator activates the persistent worker service only after those gates.

No live result is claimed until those steps are executed with the real
credentials. The offline tests prove the protocol, persistence and rejection
behavior, not the live App installation or a physical independent host.