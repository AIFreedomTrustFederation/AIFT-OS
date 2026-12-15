# V62/V63 — Native Transaction Authority Hardening Receipt

- V62 candidate: `e634e48a521a64def17090531a5ab0f772ee45fa` (8 commits, 5 files, +373/-47)
- PR #241: draft, base `feat/living-federation-v58`
- Integration: merge `18454a1` plus acceptance fixes `b7a6212`
- Final integration head: `61d13d0` (includes V63 P2 durable producer outbox)

## Candidate changes

1. `VerifyIssuedTransactionGrant` compares a presented grant with the durable issuance record and rejects mismatches, missing records and invalid identities.
2. `New` binds a `TransactionAuthorizer` to the actual lifecycle root; the CLI passes the selected root; authorization rechecks the issuance record on every mutation boundary.
3. Compound grant issuance enforces lifecycle operation families and uses authoritative lease fields, including parent/worker lease checks.
4. Journals verify hashes, transaction identity, chain links and begin/terminal transitions; reads and appends use file locks and re-read under lock.
5. Grants and receipts are published through temporary files, fsync, atomic rename and directory sync; receipts carry the actual journal head hash.
6. Regression tests: tampered journals, partial records, concurrent terminal entries, cross-transaction writes, grant registry/tamper/scope and altered target rejection.

## Executable acceptance

Commands run in the candidate worktree at `e634e48`:

| Check | Result |
| --- | --- |
| `go test ./internal/modulectl/ -count=1` | PASS — 51/51, ~142s |
| `go test ./internal/monolithic0de/ -count=1` | PASS |
| `go test ./cmd/aift/ -count=1` | PASS |
| `go test -race ./internal/modulectl/` | PASS — ~143s |
| `go build ./cmd/aift/` | PASS |
| `make verify` on exact candidate | FAIL — candidate test file was not gofmt'd |

The exact-candidate `make verify` failure was a formatting defect in the new test file plus a pre-existing architecture root omission: `internal/signals` was not declared in `architecture-roots.txt`. Both are fixed on the integration branch.

Integration acceptance at `b7a6212`:

| Check | Result |
| --- | --- |
| `make verify` | PASS — all suites, coverage 58.8% vs baseline 33.3%, 8/8 architecture invariants |
| `go test -race ./internal/modulectl/` | PASS — ~143s |
| `go test ./internal/modulectl/ -count=1` | PASS — 51/51 |
| `python3 -B -m unittest discover -s tests -p test_reconciliation.py -v` | PASS — 17/17 |

Repository reconciliation coverage includes the four previously reported categories: linked worktree as only root, dirty linked worktree blocking publication, submodule/nested repository discovery, and same-basename roots with relative paths. All 17 reconciliation tests pass locally; the hosted four-test failure was not reproducible at the reconciled revision.

## Security boundaries and non-claims

- The issuance registry is a trusted local filesystem record. It does not provide remote identity authentication, signature verification, replay consumption, revocation, signed receipts or distributed consensus.
- Grant identity is bound to a lifecycle root and a Monolithic0de store, but the caller still selects the root/store; there is no trusted root/store provisioning or prevention of caller-controlled substitute stores.
- Service-specification binding currently uses version/digest strings, not complete immutable specifications including configuration, commands, artifact manifests and dependency identities.
- The file lock protects journal terminal-entry ordering and evidence sequencing. It does not provide transaction-wide concurrency exclusion or atomic multi-resource state/ledger recovery.
- No production authorization, independent verification, physical commissioning or distributed authority is claimed.
- P2 Nervous System producer/outbox integration is not implemented by this receipt; P3–P7 remain outstanding.