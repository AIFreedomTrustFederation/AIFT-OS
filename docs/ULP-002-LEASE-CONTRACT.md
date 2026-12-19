# ULP-002 Universal Ten-Minute Lease Contract

Status: **implemented and locally verified in Monolithic0de** on branch
`feat/hfs10-native-mcp` (head recorded in ledger #82). This is a local
enforcement increment, not a production deployment and not external-agent
commissioning. The contract is the architectural invariant; the implementation
is the canonical authority.

This document is the machine-enforceable lease policy for every authenticated
Federation agent: humans, founders/stewards, native agents, external approved
agents, workers, scheduled automations, devices/nodes, application/service
identities, delegated children and temporary execution environments.

---

## 1. Mandatory policy

| Authority policy | Mandatory requirement |
|---|---|
| Standing delegation | Persistent until revoked; bounds what may be requested; never grants mutation by itself |
| Execution lease | 600 seconds (10 minutes) initial TTL, subject to earlier revocation/release |
| Renewal eligibility | After 300 seconds (5 minutes) since issue or last renewal |
| Renewal extension | 600 seconds per renewal, while executing and within max lifetime/renewal bounds |
| Expiration | Automatically enforced; expired leases never become active again |
| Revocation | Immediate for leases, delegations, descendants and OAuth grants when the last delegation is revoked |
| Execution scope | Explicitly authorized scope + operations + exact revision + principal + fencing |
| Missing/expired/revoked lease | Deny every protected operation; no advisory or recorded-after-execution authority |
| Evidence | Issuer-signed receipts and readback; independent acceptance where required |
| OAuth vs lease | Separate layers: a valid OAuth token is never execution authority, and a lease is never an authentication credential |

The default ULP-002 delegation maximum lease lifetime is **2 hours**. Renewals
are bounded by that maximum and by the delegation's renewal count. When a
lease cannot be renewed inside its maximum lifetime, the automatic session
ends and releases it rather than leaving an unrenewable lease dangling. An
operator may grant a different bounded maximum through the existing delegation
grant; the agent cannot expand its own delegation or lease lifetime.

---

## 2. Enforcement layers (all in Monolithic0de)

1. **ULP-001 lease store** — atomic acquire/renew/release under a process
   mutex plus cross-process lock; durable state; monotonic fencing; exact
   revision/scope/principal binding; automatic expiry; stale-fencing and
   duplicate-request rejection; hash-chained audit.
2. **ULP-002 delegation and principal checks** — a lease records its
   delegation; renewal, release, revocation and mutation authorization re-check
   the active principal, delegation coverage (scope/operations), holder,
   fencing and scope fencing. Revoking a delegation revokes its leases and,
   when it is the last delegation, the principal's OAuth grants/tokens.
3. **Lease sessions** — `BeginSession` acquires a 600s lease and starts
   automatic supervision. The supervisor renews after 300s while the session
   is active, the principal/delegation/fencing remain valid, and the lease is
   inside its max lifetime. It ends and releases on session end, revocation,
   expiry, renew failure or max lifetime. A process restart stops renewal;
   the 600s lease then expires rather than being extended by a dead process.
4. **MCP mutation boundary** — protected tools require an active lease,
   current fencing, a delegation-bound operation, and (for repositories) a
   scope exactly equal to `repo:<repo-id>`. `AuthorizeTransaction` is the
   single mutation decision path; the repository adapter adds exact-base,
   conditional-push (`--force-with-lease=<branch>:<base>`) and remote binding.
5. **SDK** — `lease_session()` / `lease_session_begin` + `lease_session_end`
   automate acquisition, renewal supervision and release. Callers never need
   to schedule renewals; a context exit always attempts release (fail closed
   if the lease was already revoked/expired).

Direct ULP-001 calls cannot renew, release or authorize a ULP-002 lease:
those paths return an error. There is no unauthenticated lease mutation, no
wildcard operation, no agent-selected repository remote, and no agent-selected
filesystem path. Protected mutations without a valid lease are denied.

---

## 3. Universal lifecycle

- **Acquire:** TTL exactly 600s; initial fencing from the scope; operations,
  scope, exact revision, principal and delegation recorded; signed receipt.
  Overlapping active leases are refused (exclusive scope).
- **Renew:** only by the holder (or an authorized renewal path), only with
  `executing=true`, only after 300s since issue/last renewal, only while the
  delegation/principal/fencing are valid, and only if the new expiry stays
  within max lifetime/renewals. Each renewal is signed and audited; a repeated
  request ID is idempotent.
- **Release:** holder or revoke-any; releases children/descendants; explicit
  and terminal.
- **Revoke:** immediate; revokes the lease and descendants; a delegation
  revocation revokes all its leases and, if last, the principal's OAuth
  grants/tokens. Revoked/expired leases cannot be renewed or reused.
- **Expire:** automatic on the next lease operation/renewal attempt; expired
  leases are marked and denied. No temporal rollback or restart can revive
  them; state is durable and hash-chained.
- **Session:** automatic renewal at the 300s boundary (100ms supervisor
  tick), max-lifetime stop/release, explicit end/release, and revocation
  stop. The session is an execution-work handle, not a second authority.

OAuth access tokens remain independently enforced (300s lifetime, refresh
rotation, audience/resource binding, revocation per RFC 7009 and RFC 9700
practices). A valid token alone never authorizes a protected mutation; a lease
alone is not authentication.

---

## 4. Tests and local evidence

- Unit (`internal/monolithic0de/ulp002_session_test.go`):
  - auto-renew after 300s and not before;
  - session end releases the lease and denies later authorization;
  - delegation revocation stops the session and denies later authorization;
  - max-lifetime stop/release.
- Acceptance (`tests/ulp002/acceptance_test.go` `13b_lease_session_auto_renew`):
  real MCP over HTTP, test clock, session begin/status/auto-renew at 301s/end,
  and mutation denial after release. Tool count is 20 (17 prior + 3 session
  tools).
- E2E (`tests/hfs10/e2e.py` + `agent.py`): separate client process, real DCR
  authorization code + PKCE, owner approval, lease session, 600s TTL,
  prepare/conditional execute/readback, signed evidence, independent
  acceptance, session end/release, and fail-closed acquisition after
  delegation revocation.
- Full Go suites: `internal/monolithic0de`, `internal/nativerepo`,
  `tests/ulp002` pass; `go vet`/`gofmt` clean.

Local E2E evidence: `/opt/data/aift/reports/hfs10-e2e-20261219e.json` (session
`ended`/`work_complete`, lease TTL 600, candidate/remote head match, receipt
verified, independent acceptance, revocation negative).

---

## 5. What is not claimed

- Not deployed, not commissioned with ChatGPT/Claude/Grok/any external agent.
- Not a GitHub remote write (E2E uses a local bare repository); production
  GitHub App/installation credentials and the exact-revision/conditional-update
  adapter remain owner actions.
- Single-node, single-store implementation. Multi-node replication, partition
 /failover, split-brain prevention and cross-node fencing are design increments,
  not claimed.
- Lease sessions are in-memory for renewal ownership; a server restart stops
  renewal and fail-closed expires the lease within 600s. Durable lease state
  survives restart, but session supervision does not silently resume.
- The visual Knowledge Library archive was not accessible and was not used.

## 6. Federation integration matrix

| Component | Contract status |
|---|---|
| AIFT-OS / Monolithic0de | Implemented: leases, sessions, MCP mutation boundary, repo adapter, receipts, Living Index projection |
| Federation MCP gateway / external clients | Must consume the MCP tools/session contract; local E2E uses the native server, not the website Worker |
| VPS / Mysterion Cortex / AIFT-Runtime / Sovereign Cloud | Required consumers: acquire/renew/release through ULP-002, no direct mutation; not modified in this increment |
| Identity Center / owner consent | Required: expose delegation/lease/session inspection, grant/modify/suspend/revoke, and owner approval; current approval is the operator CLI |
| Federation Mail / Booksmith / Biozoe / CircleUnchain / Aetherion | Required consumers for any protected operation; no direct execution tokens; not modified in this increment |
| Living Genome / Living Index / ledger #82 | Contract published here and in the module manifest; `ulp_index` projects leases/evidence/acceptances; ledger records status and non-claims |

Every listed component that performs a protected operation must authenticate,
resolve delegation, acquire/renew/release a 600s session, and publish signed
evidence through Monolithic0de. Direct API/CLI/GitHub/scheduler/infrastructure
paths that bypass that boundary are out of acceptance. The next increment is
deployment plus these consumer integrations, followed by independent acceptance
and a real external-agent connection.