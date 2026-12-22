# ULP-002 — Persistent Federation Engineering Authority (increment 1)

Status: **implemented and locally verified on a real server process; not deployed; not independently accepted; production not authorized.**
Founder authorization: www.aifreedomtrust.com #118 comment 7754272149 (2026-12-16 00:13 UTC).
Base: `feat/living-federation-v58` (ULP-001 lives in `internal/monolithic0de`; it is not on `main`).

## What ULP-002 is

ULP-002 is an extension of the existing ULP-001 store in `internal/monolithic0de`, not a second issuer.
It uses the same `State`, the same `mutate()` critical section (process mutex + cross-process lock +
temp/fsync/rename), the same per-scope monotonic fencing sequence, the same `Acquire/Renew/Release/CheckMutation`
code paths (through unexported hooks) and the same hash-chained audit journal. Old ULP-001 stores load unchanged
(all new state maps are optional).

| Requirement (comment 7754272149) | Implementation |
|---|---|
| Implement within Monolithic0de, not a competing issuer | Same store/journal/fencing; `AcquireAuthenticated` calls ULP-001 `Acquire` |
| Standing mandate, revocable, no mutation authority by itself | `Delegation` bounds scopes + operations; every mutation still requires an active lease that passes the ULP-001 boundary |
| Authenticate each principal | Ed25519 request signatures (durable nonce replay cache, ±120 s skew) or a bearer credential of which only SHA-256 is stored |
| Bind lease to resource, exact revision, permitted operations, fencing | `Lease.Scope/Revision/Operations/Fencing`; `AuthorizeTransaction` checks all of them atomically |
| TTL 600 s, renewal at 300 s only during active work | TTL fixed at 600 s; renew rejected before 300 s since issue/last renewal, rejected unless `executing=true`, bounded by delegation max lifetime |
| Bounded by current authorization and conflict checks | Renewal re-checks principal + delegation coverage under the lock; acquisition rejects any overlapping (ancestor/descendant) active lease |
| Revocation invalidates outstanding grants | Principal, delegation or lease revocation marks leases `revoked` immediately and cascades to child leases |
| Fail closed on unavailable issuer, expired lease, stale fence, changed revision | Missing issuer key → 503 for every lease operation; corrupt store → refuse to start; boundary returns `expired`, `stale_fencing`, `revision_mismatch` |
| Authenticated acquisition/renewal/release interface | `aift monolithic0de serve` (REST + MCP Streamable HTTP) |
| No secrets in public receipts | Receipts/index/whoami never contain credential digests or keys; evidence with credential-like content is rejected (422) |
| Test overlap, revocation, renewal races, restart, partition | `internal/monolithic0de/ulp002_test.go` and `tests/ulp002` (real process) |

Additional: ULP-001 unauthenticated paths can no longer renew, release, check, or acquire over/under an active
ULP-002 lease; parent/child inheritance is bounded (child ops ⊆ parent ops, depth ≤ delegation bound, lifetime ≤
parent); independent acceptance must come from a different principal holding an `accept` delegation; receipts are
Ed25519-signed by a store-local issuer key that only the operator creates (`issuer init`); a hard-killed lock
holder is now detected by PID liveness (unix) instead of failing closed for 30 s.

## Interface

Discovery: `GET /.well-known/aift-ulp`. Operations: enrollment request (pending, no authority), whoami
(identity verification + delegation discovery), lease acquire/inspect/renew/release/revoke, conflicts,
transactions/authorize, evidence publish/readback, acceptances, receipts/verify, Living Index projection,
audit verify, and `POST /mcp` (tools mirror the REST operations). Signed request message:

```
ULP-002/1\nMETHOD\nREQUEST_URI\nRFC3339_TIMESTAMP\nNONCE\nHEX_SHA256(BODY)
```

The server refuses non-loopback plaintext; bind 127.0.0.1 behind a TLS gateway or pass `--tls-cert/--tls-key`.
It runs on any node with the `aift` binary (local, Termux/mobile, VPS); it has no Cloudflare, GitHub Actions,
Hermes or AI-provider dependency.

## Operator commands (owner only; local store access)

```
aift monolithic0de issuer init --dir STORE
aift monolithic0de principal enroll --id agent:chatgpt --kind agent --token-file /secure/path --by founder:zechariah --dir STORE
aift monolithic0de principal enroll --id validator:01 --public-key-file v01.pub --by founder:zechariah --dir STORE
aift monolithic0de delegation grant --principal agent:chatgpt --scope repo:AIFreedomTrustFederation/AIFT-OS/branch:feat/hfs09-1-federation-reconciliation \
    --ops reconcile,registry-remediate,privacy-correct,revision-validate,evidence-publish,test --authority "#118/7754272149" --by founder:zechariah --dir STORE
aift monolithic0de delegation revoke --id DLG --by founder:zechariah --dir STORE
aift monolithic0de serve --addr 127.0.0.1:8790 --dir STORE
```

## ChatGPT connectivity — status: BLOCKED (no authenticated ChatGPT request has occurred)

ChatGPT connects to remote MCP servers over HTTPS (Streamable HTTP or SSE) with **OAuth** or **no authentication**
(developers.openai.com: custom MCP server guide; Apps SDK auth). It requires RFC 9728 protected-resource
metadata, an authorization server with OAuth/OIDC discovery, authorization-code + PKCE S256, and DCR, CIMD
or a predefined client. ULP-002 already serves the MCP endpoint, a `WWW-Authenticate` challenge with
`resource_metadata` and `/.well-known/oauth-protected-resource` when `--public-base-url` and
`--oauth-authorization-server` are configured. What does not exist yet: (1) a public HTTPS deployment of a
ULP-002 node; (2) a real ChatGPT connection. The native authorization server (`serve --oauth`) now exists; see
[ULP-002-OAUTH-AS.md](ULP-002-OAUTH-AS.md), whose acceptance test is a LOCAL EMULATION, not a ChatGPT request.
"No authentication" is not acceptable for a lease authority.

## Not implemented / not claimed

Web-based OAuth owner consent, JWT/introspection validation (see ULP-002-OAUTH-AS.md); public deployment; distributed/replicated authority
(single-store authority only); continuous execution scheduler integration (existing federation_automation queue
still uses ULP-001 leases); Nervous System outbox events for lease transitions; wiring of ULP-002 receipts into
`tools/federation-index`; modulectl consumption of `CheckMutationAuthenticated`; enrollment of real
Federation agents; any actual ChatGPT lease; independent acceptance.
