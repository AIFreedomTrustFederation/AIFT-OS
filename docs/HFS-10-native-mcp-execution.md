# HFS-10 — Native MCP Authorization and Execution (local vertical slice)

Status: **implemented and locally end-to-end accepted on branch
`feat/hfs10-native-mcp`**. This is not a production deployment, not a
connection from ChatGPT or any commercial agent, and not a sovereign
multi-node authority. The directive's production commissioning steps are
listed in “Remaining production actions”.

This slice completes the highest-risk path the directive names: an external
agent authenticates through the native OAuth authorization server, obtains a
standing-delegation-bounded 600-second lease, prepares a repository candidate,
publishes it with a compare-and-swap push, verifies the exact head, publishes
an issuer-signed receipt, obtains independent acceptance, and releases the
lease — all through MCP.

---

## 1. Reconciled baseline (re-verified before implementation)

| Component | Location / head used | Reuse decision |
|---|---|---|
| Monolithic0de ULP-001 leases (600 s, fencing, expiry, recovery, audit) | `internal/monolithic0de/monolithic0de.go`, branch `feat/monolithic0de-ulpl001` | Reuse; unchanged |
| ULP-002 standing delegation + authenticated lease interface | `internal/monolithic0de/ulp002.go`, `ulp002_http.go`, PR #243/#244 branch | Reuse; extended |
| ULP-002 native OAuth AS (PKCE, DCR, refresh rotation, RFC 7009, issuer receipts) | `internal/monolithic0de/oauth.go`, `oauth_http.go` | Reuse; client E2E added |
| MCP Streamable HTTP surface (`ulp_*`) | `internal/monolithic0de/ulp002_http.go` | Reuse; added three repository tools |
| Monolithic0de V14 atomic authority remediation | `remediation/atomic-authority-v14` / PR #252 | Reuse as the mutation-boundary model; not merged |
| Website Federation MCP candidate (Booksmith app tools) | `www.aifreedomtrust.com/.github/federation-mcp-candidate`, PR #129 | Not duplicated; this slice is the native authorization/lease gateway, not an app-hosting replacement |
| Native lease CLI/operator | `cmd/aift/monolithic0de_ulp002.go` | Reuse; added `--repo-registry` |

No second issuer, lease table, registry, receipt format or evidence store was
created. The repository adapter is a transport/execution adapter, not an
authority: every decision still goes through `Store.AuthorizeTransaction`.

---

## 2. What was added

### 2.1 `internal/nativerepo` — scoped native repository execution

- Operator-registered allowlist (`--repo-registry JSON`) maps a stable repo ID
  to a worktree and a local bare remote. Agents never supply filesystem paths
  or choose remotes.
- `Prepare`: requires a clean worktree, exact base revision, writes files in a
  detached worktree, rejects path traversal, `.git` paths, symlinks escaping
  the worktree, oversized files and credential-looking content, then commits.
  It does not touch the target ref.
- `Execute`: publishes with `git push --force-with-lease=<branch>:<base>`.
  A moved target returns `aborted`; nothing is forced. The commit must descend
  from the expected base. Readback verifies the remote commit/tree digest.
- `Readback`: resolves the remote ref, tree and content digest; mismatch is an
  error (fail closed).
- GitHub/HTTPS remotes are refused unless the operator registers that exact
  remote. The gateway remains the only component that may hold a GitHub App /
  installation credential; agents never receive it.

Tests: prepare/execute/readback, target-move abort without force, unsafe
path/secret rejection, unknown repo rejection.

### 2.2 MCP tools (20 total)

Added to the existing ULP-002 MCP surface:

- `ulp_repository_prepare_candidate`
- `ulp_repository_execute`
- `ulp_repository_readback`
- `ulp_lease_session_begin` / `ulp_lease_session_end` / `ulp_lease_session_status`

Each requires an authenticated principal, an active ULP-002 lease, a current
fencing token, an exact base revision, a delegation covering the operation,
and a lease scope exactly equal to `repo:<repo-id>`. The tool validates the
scope/repo binding before touching git. Non-committed execute outcomes and
readback mismatches are returned as errors (fail closed), while the
authorization decision and receipt are available to the caller.

### 2.3 Python SDK (`sdk/python/aift_ulp`)

Stdlib-only client with:

- RFC 9728 protected-resource and RFC 8414 authorization-server discovery.
- DCR registration (public clients, PKCE S256, exact redirect).
- Authorization-code + PKCE flow, owner-approval handoff, refresh rotation,
  RFC 7009 revocation (server-side; SDK exposes the token lifecycle).
- MCP `initialize` / `tools/list` / `tools/call` with structured results and
  `ToolError` on `isError`.
- Lease acquire/renew/release/inspect, receipt verification, and the three
  repository tools, returning the authorization receipts alongside results.
- CLI (`python -m aift_ulp`) for `discover`, `tools`, `call`, `acquire`.

No production credentials are embedded. A token is supplied by the operator or
obtained through the OAuth flow; the SDK never logs it.

### 2.4 Automatic ten-minute lease sessions (HFS-10.2)

Monolithic0de now owns the universal lease lifecycle, not just an acquire
command. `BeginSession` acquires a 600s lease and starts a supervisor that:

- renews automatically only after 300s, only while executing, and only while
  the principal, delegation, fencing, scope and max lifetime remain valid;
- ends and releases the lease (and descendants) on session end, revocation,
  expiry, renew failure or max lifetime (default delegation maximum 2h);
- never renews an expired/revoked lease or extends past its maximum lifetime;
- stops on process restart, so the 600s lease expires fail-closed instead of
  being extended by a dead process.

The SDK exposes `lease_session(...)` as a context manager; the agent E2E uses
it, and the lease is released (`state=ended`, `reason=work_complete`) after
the work. Tests: unit coverage for early/300s renewal, end/release, revocation
and max lifetime; acceptance `13b_lease_session_auto_renew` drives the real
MCP session tools with the test clock and proves auto-renew at 301s plus
mutation denial after release. The canonical policy is in
`docs/ULP-002-LEASE-CONTRACT.md`.

---

## 3. Local end-to-end evidence

Command (from the branch worktree):

```bash
go build -o /tmp/aift-hfs10-bin ./cmd/aift
python3 tests/hfs10/e2e.py \
  --aift /tmp/aift-hfs10-bin \
  --workdir /opt/data/aift/hfs10-e2e-20261219e \
  --evidence /opt/data/aift/reports/hfs10-e2e-20261219e.json
```

Observed result: `LOCAL_END_TO_END_ACCEPTED`.

- Real server process on loopback, real OAuth DCR client, authorization code
  + PKCE S256, owner approval via the operator CLI, token exchange.
- Lease: 600 s TTL, fencing 1, scope `repo:fixture/repo`, revision
  `0441d06c5b54604bb967f5ff09fcab2ab4d39de4`, session `lse-99c83b45b3c4b373`
  ended with `reason=work_complete` and `released=true`.
- Candidate: `7c0419b75c080f4effc3b561cb84852f26baabc1`,
  tree `4cfdcc725cb9507d9af3bb68393b9e0b2d4ddab4`,
  digest `sha256:2eabb21b8a86edbfdaf7c65d097d5f297e0b5f1a4cd220d77133eaa760da7f23`.
- Conditional push: `state=committed`; remote `main` head equals the candidate
  commit (exact-head readback).
- Evidence: `evd-26645fc6c16ff7aa`, kind `repository-execution`, digest equal
  to the candidate tree digest; issuer receipt verified (`valid: true`);
  independent acceptance `acc-8f65f46af3c16682`.
- Independent acceptance by `fixture:verifier` (different principal, `accept`
  delegation) recorded.
- Negative: after revoking the agent delegation, a new lease acquisition with
  the agent token fails closed (`ToolError`).
- Full Go suite: `internal/monolithic0de`, `internal/nativerepo`, and
  `tests/ulp002` pass, including the 20-tool MCP matrix, session auto-renew
  (`13b`), restart, expiry/partition, interruption, corrupt-store fail-closed,
  and the repo-MCP lease-binding test.

The E2E is a separate client process from the server, but it is a local
Python DCR client. It is not ChatGPT, Claude, Grok, or any commercial
connector, and the remote is a local bare repository, not GitHub.

---

## 4. Verified MCP connection URL and authentication procedure (this slice)

Local commissioning URL used by the E2E:

```text
http://127.0.0.1:<port>/mcp
```

The resource is `<public-base-url>/mcp`; the authorization server is the same
origin when `--oauth` is enabled. OAuth metadata:

- `GET /.well-known/oauth-protected-resource/mcp`
- `GET /.well-known/oauth-authorization-server`
- `GET /oauth/authorize` (authorization code + PKCE S256; owner approval page)
- `POST /oauth/token` (authorization_code / refresh_token; RFC 8707 resource)
- `POST /oauth/register` (public clients only)
- `POST /oauth/revoke` (RFC 7009)

Production connection procedure for an approved external agent:

1. Operator starts the ULP-002 node with `--oauth`, a public HTTPS
   `--public-base-url` (e.g. `https://ulp.aifreedomtrust.com`), and a
   `--repo-registry` allowlist. DNS/TLS is an owner action.
2. The agent discovers the protected-resource and authorization-server
   metadata, registers a public DCR client (or uses a predefined client ID),
   and starts the authorization-code + PKCE flow with `resource=<issuer>/mcp`.
3. The owner approves the pending authorization request with the operator CLI
   only after checking the principal, scopes, resource and client. Approval
   is refused without an active delegation covering the request.
4. The agent exchanges the code for a 300 s access token and refresh token,
   calls `initialize`, and acquires a 600 s lease only for the exact scope,
   revision and operations in its standing delegation.
5. The agent performs the operation, publishes evidence, verifies the signed
   receipt, records independent acceptance if it is the verifier, and releases
   the lease. Renewal is allowed only after 300 s, only while executing, and
   only with a currently valid delegation and authority state.

The Founder should treat the URL above as a commissioning procedure, not a
production hostname. No production DNS, TLS, zone route or Worker routing was
changed by this increment.

---

## 5. Production actions still required (not performed)

1. **Deploy the ULP-002 authority** on a Federation-owned host with TLS, and
   route `/mcp` only through the approved gateway. Deployment/routing is
   owner-owned; no Cloudflare zone change was made.
2. **Ratify the issuer lane.** The ULP-002 AS currently issues under the node's
   own issuer key, not `identity.aifreedomtrust.com`. Genesis #17 / FUIP must
   ratify this agent-principal lane or have FUIP issue/validate the grants;
   otherwise this remains an interim lane, not the canonical issuer.
3. **Owner consent UI.** Current approval is the operator CLI. The FUIP
   Identity Center agent-delegation page must expose inspect/grant/modify/
   suspend/revoke with the same policy and audit.
4. **GitHub/native repository adapter credentials.** The local adapter uses a
   registered local bare remote. For GitHub, register a narrowly scoped
   GitHub App/installation in the gateway, implement the exact-revision,
   conditional-update, prepared-intent and reconciliation contract, and keep
   credentials outside agents. Until then, GitHub writes are denied.
5. **Visual Knowledge Library v0.9 archive.** The directive's
   `aloha-visual-library-rc.zip` SHA is reported, but the archive was only in
   the founder's ChatGPT conversation and was not accessible from GitHub or
   this environment. It was not fetched, hashed, integrated or claimed. The
   digest remains unverified against actual bytes.
6. **Sovereign distributed authority.** Multi-node replication, fencing under
   partition, failover and split-brain prevention are design increments; this
   slice is single-store, single-process.
7. **External agent commissioning.** Repeat the E2E for each approved
   environment (ChatGPT, Hermes, Mysterion, Aetherion, etc.) only through its
   supported connection path, and record the exact authenticated connection.
   Do not represent an unconnected client as commissioned.

---

## 6. Security properties and adversarial coverage

- Leases are mandatory for protected tools; delegation alone never mutates.
- Scope/operation/principal/fencing/revision/lease are bound per call; the
  repo tools additionally require `scope == repo:<repo-id>`.
- Stale fencing, changed revision, unbound operation, concurrent acquisition,
  expired/revoked leases, delegation revocation, code/refresh replay, token
  audience mismatch and corrupt-store fail closed. The existing ULP-002 suite
  covers these with a real server, process kill/restart and the test clock.
- Repository execution uses a conditional push (`--force-with-lease`); a moved
  target aborts rather than forcing. Unsafe paths and credential-like content
  are rejected before commit.
- Receipts are Ed25519-signed by the store issuer and bind the audit position;
  verification uses the issuer public key, not a self-signed key in the same
  request.
- The ledger/evidence records are sanitized; no tokens, private keys or
  credentials are written by the tests.

Remaining adversarial cases that need production deployment (not local): real
clock rollback against a trusted time source, network partition between
multiple authority nodes, split-brain prevention, and external-provider
ambiguity for GitHub mutations. These are named as non-claims, not claimed
pass.
