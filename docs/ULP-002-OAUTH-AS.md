# ULP-002 native OAuth authorization server

Status: implemented and tested locally. It has **not** been deployed, and **no ChatGPT request has ever reached it**.
The end-to-end acceptance test (`tests/ulp002/oauth_acceptance_test.go`) is a **LOCAL EMULATION, NOT A REAL
CHATGPT REQUEST**. In that test a Go client plays the role of ChatGPT's connector against the real `aift` process on 127.0.0.1.

## Where it lives, and its relationship to FIAM (FIAM-03)

The authorization server is part of the existing ULP-002 node: `aift monolithic0de serve --oauth`. It is not a new service.

* **No second identity database.** OAuth tokens are issued only to principals that are already enrolled in the ULP-002
  store, and only while they hold an active delegation. Clients (CIMD/DCR/predefined), pending requests, grants and token
  digests are stored in the same `state.json`, under the same writer lock, atomic persistence and hash-chained audit as
  ULP-001 leases and ULP-002 delegations.
* **Same issuer key lineage.** Every endpoint fails closed (HTTP 503 `temporarily_unavailable`) unless the
  operator-initialised `issuer.ed25519` key is present. Each owner consent creates an `oauth-grant` receipt signed by that
  key. The AS metadata advertises its `aift_issuer_key_id`.
* **No new authority.** An access token only authenticates the request *as the principal*. Every ULP-002
  delegation check and every ULP-001 fencing, revision and boundary check still applies, so a token can never grant more
  than the principal's delegation. When a principal or its last delegation is revoked, all of its OAuth grants and tokens
  are revoked immediately.
* **Relation to FIAM.** The FIAM AccountStore (`aift-mcp-gateway` Worker, www repo) holds *human* Booksmith author
  accounts and has no OAuth. Agent identities, including `agent:chatgpt`, are ULP-002 principals. Per
  `docs/living-trust-protocol.md`, the canonical human authority target remains `id.aifreedomtrust.com`
  (WebAuthn/TOTP/OIDC on the existing AccountStore). When that exists, the owner-consent step below can be fronted
  by a FIAM login without changing the token model. Until then, owner consent is the local operator CLI, the same trust
  root that already enrolls principals and grants delegations.

## FUIP v1 conformance and convergence (www #109, AIFT-Genesis #17)

**Canonical issuer: FUIP.** The FUIP account authority is the single native identity authority. It is proposed at
`https://identity.aifreedomtrust.com` and is not commissioned. It extends the existing website account store: www #109
(V84–V88 provider, Identity Center, restricted OIDC, Booksmith relying party) implements AIFT-Genesis #17
(`aift.fuip.authorization.v1`, V83). Human accounts, passwords, MFA, memberships and human consent belong only there.

**This AS is FUIP's agent-principal lane.** It is the token endpoint for ULP-002 enrolled agents. It never issues for
human accounts. Its grants carry FUIP v1 semantics:

| FUIP v1 field | Agent lane value |
| --- | --- |
| audience | `aift-os` (FUIP application `os`); every grant without it is rejected |
| subject | `agt_<32 hex>`: opaque, stable per (issuer key, audience, principal), never the principal id |
| client_id | DCR `dcr-…` or predefined id (CIMD URL ids are a known gap, see below) |
| tenant / resource | `federation` / `ulp-lease-authority`, plus the RFC 8707 resource URL (`<issuer>/mcp`) |
| role / scopes | `agent` / `os:ulp:<op>` for each operation in the principal's active delegations, never more |
| consent | owner approval that maps the client to the enrolled principal (operator CLI) |
| credential | PKCE S256, exact redirect, single-use 60 s code, 300 s access, refresh rotation, replay revokes family, digests only |

`Store.FUIPGrantView` projects a token's grant onto the inputs of the #17 reference decision
(`tools/validation/fuip-authorization.mjs`). On 2026-12-15 the reference decision at #17 head
`25c22ac3c926ce7c92b102759d8a08c20395f1df` was run locally against grant views from this branch. This was a one-off
check that is not in CI, and the registry variants below are hypothetical:

| Registry | DCR client | CIMD client |
| --- | --- | --- |
| #17 as proposed | deny `issuer-disabled` | deny `issuer-disabled` |
| issuer commissioned + `os` enabled | deny `invalid-scopes` (no agent role) | deny `invalid-grant` |
| + `agent` role on `os` (separate agent contract) | **allowed** | deny `invalid-grant` (URL client_id) |

**Gaps (why this PR stays a draft).**
1. *Issuer.* The lane issues under the node's own `iss` and issuer key, not under `identity.aifreedomtrust.com`. #17
   dependency 2 requires "no second issuer", so this lane must not be commissioned until FUIP ratifies it as a delegated
   lane or replaces it.
2. *Agent contract.* #17 defers agents to "a separate bounded delegation" contract. Its `os` application has no `agent`
   role or `os:ulp:*` scopes. That contract (role, scopes, tenant) still has to be ratified in Genesis.
3. *CIMD client ids* are URLs, which fail FUIP's identifier rule. A FUIP-conformant ChatGPT connection would use DCR, or
   #17 would have to admit CIMD URLs.
4. *Introspection.* The node is both AS and resource server in-process. It has no authenticated introspection endpoint
   for other FUIP resource servers.
5. *Consent UI.* Owner consent is the operator CLI, not the FUIP Identity Center (#109 V86) "agent delegation" page.

**Convergence plan.**
1. Ratify #17 and an agent-delegation addendum that defines the `agent` role, the `os:ulp:*` scopes, the tenant and
   the resource, and decides on CIMD.
2. FUIP (#109) gains the agent lane. Either (preferred) FUIP issues `aift-os` agent grants itself after checking ULP-002
   enrolment/delegation through an authenticated call to the node, and the node serves FUIP in
   `authorization_servers` (`--oauth-authorization-server`, already supported) and validates by FUIP introspection;
   or FUIP formally registers this node's issuer key as a delegated agent-lane signer.
3. Once either is in place, `--oauth` is retired or reduced to that delegated role. No grant semantics change, because
   they already match the table above.

## Protocol surface

| Endpoint | Standard | Notes |
| --- | --- | --- |
| `GET /.well-known/oauth-protected-resource[/mcp]` | RFC 9728 | `authorization_servers` = the node's own issuer |
| `WWW-Authenticate: Bearer resource_metadata=...` | RFC 9728 §5 | on every 401 |
| `GET /.well-known/oauth-authorization-server` | RFC 8414 | S256 only, `token_endpoint_auth_methods_supported: [none]`, `client_id_metadata_document_supported: true`, `authorization_response_iss_parameter_supported: true` (RFC 9207) |
| `GET /oauth/authorize` | RFC 6749 + PKCE (RFC 7636) | code + S256 only; exact `redirect_uri` match; errors are shown, never redirected |
| `GET /oauth/authorize/continue` | | 302 with `code`, `state`, `iss` once the owner approves |
| `POST /oauth/token` | RFC 6749, RFC 8707 | `authorization_code` and `refresh_token`; audience bound to `resource` |
| `POST /oauth/register` | RFC 7591 | public clients only (`token_endpoint_auth_method: none`) |
| `POST /oauth/revoke` | RFC 7009 | revoking a refresh token revokes the whole grant |

* **Clients.** A CIMD client (`client_id` is an HTTPS URL) is fetched through an SSRF-guarded dialer: public IPs only,
  no redirects, 16 KiB limit, 5 s timeout, and `client_id` must equal the URL. Clients can also come from DCR or be
  predefined (`oauth client-add`).
* **Tokens.** Tokens are opaque random values, and only their SHA-256 digests are persisted. An access token lasts 300 s (FUIP v1 `access_ttl_seconds`)
  and is bound to `<issuer>` or `<issuer>/mcp`. A refresh token lasts 14 days, rotates on every use, and a replayed refresh
  token revokes its family. Codes last 60 s and are single use: a failed attempt consumes the code, and replaying a code
  revokes its grant.
* **Owner consent.** The browser sees a pending page with no secrets. The owner runs
  `aift monolithic0de oauth pending` and then `oauth approve --request ID --principal agent:chatgpt --by founder:...`.
  The approval is refused unless the principal is active and holds an active delegation.
* **Transport.** `--oauth` requires `--public-base-url`, which must be `https://`. The only exception is a loopback
  issuer, and `--oauth-allow-loopback-cimd` is accepted only with one. The node itself listens on loopback; TLS
  terminates in front of it.
* **OAuth-only principals.** `principal enroll --oauth-only` enrolls a principal with no direct key or bearer secret.
  Such a principal can act only through owner-approved grants.

## Founder steps to a real ChatGPT lease (none of these have been performed)

Precondition: the founder explicitly accepts gap 1 above (an interim agent-lane issuer) or it is closed first. To stay
closest to FUIP, prefer DCR over CIMD when ChatGPT offers the choice.


1. Choose a host you control, e.g. `ulp.aifreedomtrust.com`. Arrange TLS termination that proxies to `127.0.0.1:8790`.
   DNS and TLS changes are founder actions.
2. On that host: `aift monolithic0de issuer init` (this creates `issuer.ed25519`, mode 0600, in the store directory).
3. `aift monolithic0de principal enroll --id agent:chatgpt --kind agent --oauth-only --by founder:zechariah`
4. `aift monolithic0de delegation grant --principal agent:chatgpt --scope repo:AIFreedomTrustFederation/AIFT-OS/branch:feat/hfs09-1-federation-reconciliation --ops reconcile,registry-remediate,privacy-correct,revision-validate,evidence-publish,test --authority "#118/7754272149" --by founder:zechariah`
5. `aift monolithic0de serve --addr 127.0.0.1:8790 --public-base-url https://ulp.aifreedomtrust.com --oauth`
6. In ChatGPT (web): Plugins → **+** → *Add custom MCP server*. Set Server URL `https://ulp.aifreedomtrust.com/mcp` and
   Authentication **OAuth**. ChatGPT discovers the AS and uses CIMD or DCR. Accept the warning and create it, then click Connect.
7. When the browser shows "Owner approval required", run `aift monolithic0de oauth pending` on the host and then
   `aift monolithic0de oauth approve --request <id> --principal agent:chatgpt --by founder:zechariah`.
   The page continues automatically.
8. In ChatGPT, ask it to call `ulp_whoami`, then `ulp_lease_acquire` with the HFS-09 scope and revision `240b52beb713cb0994e86a93f0934828821b5743`.
   This counts as a real, authenticated ChatGPT lease only if that request succeeds and appears in `aift monolithic0de audit`.

Revoke at any time with `oauth revoke-grant --id ... --by ...`, `delegation revoke` or `principal revoke`.

## Not implemented

* Web-based owner login and consent (FIAM/`id.aifreedomtrust.com`). Consent is CLI-only.
* `private_key_jwt` CIMD clients, confidential DCR clients, OIDC/ID tokens, JWT access tokens and introspection.
* Multi-node or replicated AS state (single store, as with ULP-002).
* Any deployment, hostname, TLS or DNS. No real ChatGPT connection has been attempted.
