# V56b — Authenticated Native Transport and Read-Only Observatory

Status: implemented on branch `feat/federation-nervous-system`.
Implementation commit: `975e0c5`; verification commit: `77f9076`.
Not deployed to production. The transport is a single-process service backed by
the exclusive nervous store; production exposure requires the operational and
security review recorded in "Limitations".

## 1. Scope and invariants

V56b extends, and does not replace, the V56 durable envelope and delivery
semantics:

- The nervous store remains the source of truth; the transport only carries
  authenticated publish/deliver/ack/nack/subscribe frames.
- Event identity, source ordering, deduplication, visibility, checkpoints and
  retention behavior are unchanged.
- The nervous system delivers events; Monolithic0de/ULP-001 still govern
  execution authority. A delivered event is not execution permission.
- Multi-writer consensus and distributed coordination are out of scope. The
  store uses an OS-level exclusive lock per directory, so multiple processes
  cannot write the same store concurrently.

## 2. Transport

`internal/transport` implements a small length-prefixed TLS protocol:

- TLS 1.2+ with mutual certificate authentication. Servers verify client
  certificates against the enrollment CA; clients verify the server against
  the same CA and use SNI/ServerName.
- Enrollment issues an ECDSA P-256 leaf certificate bound to a node ID and a
  64-hex key ID (SPKI SHA-256). The private key is generated client-side in
  the documented flow; the CA never sees it.
- Revocation uses a local CRL file (`revoked.json` with serials). Each hello
  checks the full chain and revocation state; revoked nodes are rejected.
- Every frame after hello carries a strictly increasing sequence number.
  Replays, gaps and out-of-order frames close the connection.
- Frames are bounded by `MaxFrameBytes` (default 512 KiB); oversized or
  malformed frames are rejected without allocating unbounded buffers.
- Publish requires the envelope source to equal the authenticated node ID.
  Subscribe requires the subscription ID to equal the authenticated node ID.
  Subscriptions carry topic patterns, visibility, max pending and max attempts.
- Publishing to a full mailbox returns `ErrMailboxFull` as an error frame and
  keeps the connection open. A rejected publish does not advance the source
  sequence, so the producer can retry the same sequence.
- Nack is per subscriber. Retry decrements no slot; dead-lettering releases
  that subscriber's slot and increments the dead-letter count. A dead
  delivery is not redelivered.
- Ack/nack persistence is fail-closed: in-memory transitions occur only after
  the append succeeds. Store locks are exclusive per directory.

## 3. Observatory API

`internal/observatory` serves a read-only HTTP API over one store.

| Endpoint | Purpose |
| --- | --- |
| `GET /v1/healthz` | liveness |
| `GET /v1/observations?limit&cursor&topic&source&classification&stale_only` | operator observations, including private/org visibility and identifiers |
| `GET /v1/summary` | operator counts |
| `GET /v1/status` | store path, policy, uptime, verification report and summary |
| `GET /v1/public/observations?limit&cursor&topic&classification&stale_only` | public projection with opaque token IDs |
| `GET /v1/public/summary` | public counts |

- `limit` defaults to 50 and is capped at 200; values outside 0–200 return 400.
- `cursor` is base64url of the last observation ID/token; invalid cursors
  return 400. Pages are stable and do not duplicate or skip observations.
- `topic` supports exact values or a trailing `*` prefix; `source`,
  `classification` and `stale_only` are filters. `stale_only` uses broker
  receipt time, not producer clocks.
- Public observations omit source, subject, correlation ID, payload, headers,
  subscriber lists and raw event IDs. IDs are 32-hex tokens derived
  deterministically from the event ID.
- `/v1/status` includes the verification report; a damaged store is visible
  there rather than being hidden by a successful read.

## 4. CLI

```text
aift transport ca --dir DIR
aift transport enroll --ca DIR --node ID --out DIR [--ttl 24h]
aift transport revoke --cert PATH --crl DIR
aift transport serve --store DIR --ca DIR --cert PATH --key PATH --addr ADDR [--crl DIR]

aift observatory serve --dir DIR --addr ADDR [--policy-seconds 86400] [--public-only]
```

Enrolled key IDs must be registered with the nervous store before use:

```text
aift nervous node register --id node-alpha --key-id <64-hex> --capability compute=1.0.0
```

## 5. Verification performed

Command: `go test ./...` — full suite passes.
Command: `go test -race ./internal/transport ./internal/observatory ./internal/nervous` — passes.
Executed smoke: `bash tests/nervous-v56b-smoke.sh` — 12/12 checks, covering
CA/enrollment key IDs, public redaction of private IDs/secrets/operators,
operator metadata visibility, public-only mode, 400 on `limit=201`, public
summary count, and revocation serial recording.

Test counts (passing `--- PASS` lines): nervous 39, transport 12, observatory 6
(57 total). Statement coverage: nervous 85.1%, transport 66.8%, observatory
77.9% (79.2% combined).

Commit `77f9076` adds the cross-node scoped lifecycle (including interruption,
idempotent redelivery, scoped delivery and Observatory operator/public
checks), oversized-frame rejection, and per-subscriber mailbox-capacity
regressions.

Transport regressions cover: wrong private key, revoked certificate, forged
source, unauthorized subscription ID, replay/out-of-order frame, mailbox
backpressure, rejected publish not consuming a sequence, and dead-letter
release of per-subscriber mailbox capacity.

Observatory regressions cover: stable pagination without duplicates/skips,
bounded limits and bad cursors, public redaction and token IDs, public summary
counts, operator/private visibility separation, filters, status verification,
public-only mode, and stale filtering by broker receipt time.

## 6. Limitations and non-claims

- Not production-deployed. No firewall, TLS hardening review, key ceremony,
  backup/restore drill, monitoring or capacity test has been performed on a
  live network.
- CRL/revocation is a local file; there is no CRL distribution, short-lived
  certificate automation or key-rotation workflow yet.
- The store lock is per-directory and OS-advisory within this machine. It is
  not a distributed lease or cross-host fencing token.
- No consensus, multi-writer authority, partition tolerance or cluster
  membership claim.
- No end-to-end encryption of payloads, payload signing, or encrypted at-rest
  storage. Transport protects the wire; store encryption is a separate
  increment.
- No production Observatory authorization model (operator vs public is
  configured by endpoint exposure, not per-caller scopes).
- No producer migration, shadow publishing, Symbiosis signal integration or
  cross-node lifecycle execution yet. Existing producers remain authoritative
  until equivalence and rollback are demonstrated.
- Dead-letter/retry behavior is bounded by the existing store policy; there is
  no automatic DLQ replay tool in this increment.

## 7. Recovery runbook

1. Stop clients and the server. Do not delete the store.
2. Start the server and check `/v1/status`; `verify.status` must be `ok`.
3. If a node is revoked, remove/rotate its enrollment and update the CRL before
   reconnecting. A revoked node cannot reconnect until the revocation is
   removed or a new certificate is enrolled.
4. For an interrupted subscriber, reconnect and re-deliver; consumers must be
   idempotent by event ID. Accepted but unacked events are redelivered.
5. If the store reports corruption, stop, copy the store directory, restore
   from the documented backup, and run verification before restarting traffic.
6. If a certificate is lost, enroll a new certificate for the node ID and
   register the new key ID; revoke the old serial to prevent reuse.
