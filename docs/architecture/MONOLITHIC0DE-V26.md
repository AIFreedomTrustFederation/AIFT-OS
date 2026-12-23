# Monolithic0de V26

Status: recovered founder-directed local acceptance register; candidate documentation for owner reconciliation. No runtime or production authority is granted.

## Foundational principle

Monolithic in architectural coherence. Decentralized in authority. Concurrent in execution. Sovereign in operation. Autonomous in recovery.

## Operational policy

- Ordinary local development requires no production lease. Existing local resource permissions remain enforced.
- Protected shared mutations require appropriate authority.
- Standing delegated authority should be managed automatically.
- Unavailable external services must not block unrelated work.
- Recovery must not bypass revocation or duplicate mutations.
- Evidence synchronization should be asynchronous where safe.

## Acceptance register

All requirements remain open until independently verified. An implementation change is not production acceptance.

### Authority and operational freedom

- [ ] M01 Separate standing authority from execution coordination
- [ ] M02 Apply leases only at appropriate protected boundaries
- [ ] M03 Automate authorized renewal
- [ ] M04 Support legitimate workload inactivity
- [ ] M05 Version delegation and revocation policy
- [ ] M06 Recover transient authorization failures
- [ ] M07 Bind immutable revisions at protected commit
- [ ] M08 Scope fencing to actual conflicts
- [ ] M09 Remove unnecessary parent lease dependencies
- [ ] M10 Integrate FIAM identity provisioning

### Computational performance

- [ ] M11 Resource-scoped coordination
- [ ] M12 Move slow operations outside global locks safely
- [ ] M13 Secure local signing contexts
- [ ] M14 Revocation-aware authorization caching
- [ ] M15 Indexed expiration scheduling
- [ ] M16 Incremental durable persistence
- [ ] M17 Concurrent independent execution
- [ ] M18 Bounded scheduling and backpressure
- [ ] M19 Verified archival and retention
- [ ] M20 Efficient durable synchronization

### Transaction integrity and recovery

- [ ] M21 Consistent parameter representation
- [ ] M22 Durable intent independent of temporary credentials
- [ ] M23 Authorized historical readback
- [ ] M24 Complete native Git execution
- [ ] M25 Git-specific outcome reconciliation
- [ ] M26 Deferred receipt issuance
- [ ] M27 Consistent idempotency semantics
- [ ] M28 Resource-enforced conditional mutation
- [ ] M29 Explicit durability error handling
- [ ] M30 Recover uncertain outcomes without duplicate mutation

### Decentralization and sovereignty

- [ ] M31 Resource-local state ownership
- [ ] M32 Delegated node issuers
- [ ] M33 Scoped containment
- [ ] M34 Bounded offline execution
- [ ] M35 Scoped temporal recovery
- [ ] M36 Deterministic partition reconciliation
- [ ] M37 Signed versioned policy distribution
- [ ] M38 Asynchronous local evidence
- [ ] M39 Native repository independence
- [ ] M40 Hosting provider independence

### Engineering and acceptance

- [ ] M41 Separate security tests from development policy
- [ ] M42 Authentic authorization fixtures
- [ ] M43 Positive controls for rejection tests
- [ ] M44 Automated cumulative acceptance
- [ ] M45 Concurrent throughput measurement
- [ ] M46 Disconnected operation acceptance
- [ ] M47 Automatic recovery
- [ ] M48 False rejection measurement
- [ ] M49 Legitimate execution success measurement
- [ ] M50 Versioned compatible interfaces

## Implementation constraints

- Extend the existing Monolithic0de implementation.
- Do not introduce competing authorization frameworks.
- Do not duplicate repository source trees.
- Preserve protected mutation integrity.
- Preserve existing interfaces during migration.
- Measure legitimate execution and false rejection rates.
- Publish only independently accepted candidates.

## Historical recovery and evidence status (CDR-001, 2026-12-23)

The above register was recovered from the Founder-authorized V26.5a execution report, dated 2026-12-23. The original local architecture file already exists in the operator's working tree; reconcile this candidate with that tree rather than overwrite it. Local execution reports are restricted evidence, not public source or independent review. All observed local reports named dirty HEAD `653c69a7bc7479ca84b6d5c1f198ea04d1dbad5b`.

| Checkpoint | Recovered local evidence (operator reports) |
| --- | --- |
| V26.1/1b | Parameter and native authorization/commit-time revalidation remediation reported; V26.1c read-only discovery. |
| V26.2 | Seven regression packages passed; standing-read path plus scope, wrong-principal, mutation and prepare denials reported. |
| V26.3 | Seven regression packages passed; no routine state rewrite, persisted rollback transitions reported. |
| V26.4 | Seven regression packages passed; shared-reader/writer exclusion and revocation reported. Local Android ARM64 benchmarks of 137584, 61917 and 31981 ns/op at 1/2/4 CPUs respectively, not distributed throughput evidence. |
| V26.5a | Read-only census and seven regression packages reported passing; no publication, resource-local writers remain outstanding. |
| V26.5b | Exact-source preflight failed for lock_unix.go and standing_concurrency_test.go; unchanged local HEAD; exit 1. |
| V26.5b.1 | Read-only reconciliation proposed; no execution receipt recovered. |

Observed canonical main on this date: [653c69a](https://github.com/AIFreedomTrustFederation/AIFT-OS/tree/653c69a7bc7479ca84b6d5c1f198ea04d1dbad5b), [ULP002 constants](https://github.com/AIFreedomTrustFederation/AIFT-OS/blob/653c69a7bc7479ca84b6d5c1f198ea04d1dbad5b/internal/monolithic0de/ulp002.go), [repository adapter](https://github.com/AIFreedomTrustFederation/AIFT-OS/blob/653c69a7bc7479ca84b6d5c1f198ea04d1dbad5b/internal/monolithic0de/ulp002_repo.go), [V16 authority status](../V16-authority-status.md) and [HFS-10 native MCP execution](../HFS-10-native-mcp-execution.md). Default/max cumulative protected-operation lease remains 600 seconds. Main still uses an exclusive process-wide file lock and requires lease-bearing authority for native repo prepare/execute/readback; V26 standing-read and concurrency files were not present on that remote main. AuthorizeTransaction precedes external Git execution; do not infer atomic protected Git mutation from the decision path alone.

No clean V26 candidate, independent acceptance, production activation or closure of the 50 items is established by the recovered reports. Reconcile exact local source fingerprints and existing V14/V16 protected-write work before authorizing source integration. The local development policy describes intent and does not weaken current security checks. No new lock, framework, schedule, authority or duplicate runtime is introduced here.
