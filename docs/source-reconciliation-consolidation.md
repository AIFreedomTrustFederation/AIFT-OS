# Source reconciliation consolidation (PR #181)

This records the correspondence between the meaningful capabilities in PR #181 and their canonical implementation after consolidation onto main `18a2aa1d4a94086f1b45408b627cadccd8f8bf46`. PR #181 was a V11 proposal; its obsolete paths are not reintroduced.

| PR #181 capability | Canonical implementation | Disposition |
|---|---|---|
| Checkpoint import requires an enrolled key bound to the claimed source host | `federation_automation/checkpoint.py` `import_checkpoint` (source-host check) | Integrated |
| Destination must be paused and have no running jobs | same | Integrated |
| Unique, non-empty, finite job IDs; duplicate-ID conflict; coalesced active-job conflict; attempt preservation; no revival of completed/dead work | same | Integrated |
| Operator console distinguishes job completion from acceptance; displays recorded evidence and stale handling | `federation_automation/console.html` | Integrated |
| Scheduler discovers the full installation, validates count/pages/duplicates, admits atomically, and does not advance `last_scheduled` on partial failure | `federation_automation/service.py` `schedule` | Integrated |
| Advisory graph observation bridge: exact shapes, no execution/merge authority, audit-only admissions, coalescing, unverified repository count | `federation_automation/service.py` `enqueue_graph_audits` and the `enqueue-graph-audits` CLI (duplicate JSON keys rejected) | Integrated |
| Local operator evidence summary (receipt classifications/credit, checkpoint imports, lease counts, scope/live-acceptance labels) | `federation_automation/core.py` `Queue.operator_summary`; served by `/api/jobs` | Integrated without the obsolete reconciliation-observations field |
| Document-path coalescing and repository-wide exclusion for write-capable `doc_format` proposals while one is running | `federation_automation/core.py` `Queue._enqueue` and `Queue._select_and_claim` | Integrated |
| External attempt cap and interrupted-lease behavior | existing `attempt_limit`, `_expire_leases`, `_cap_bounded` | Reused from main; no parallel cap |
| V11 `reconcile` job, reconcile receipt, V11 `reconciliation.py` (archive/lockfile collector), `candidate_path`, audit-candidate field | V34/V36 `reconciliation.py` inventory/diff/check and `source_verify` | Superseded; not reintroduced |
| V11 `docs/source-reconciliation.md`, `tests/test_dependency_reconciliation.py` | No canonical equivalent; evidence preserved at PR head `5336a8e8a684f90ce6476a6ec6914afab2ac4153` | Superseded; dispositioned |

Non-claims: this consolidation does not add distributed fencing, canonical-ownership verification, source freshness, merge authorization or automatic execution. The graph bridge is advisory discovery-to-audit-queue only. The old V11 branch remains at `5336a8e8a684f90ce6476a6ec6914afab2ac4153` for evidence; it is not the integrated implementation.