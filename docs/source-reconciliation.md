# Source reconciliation (V11 read-only slice)

This module extends the existing App 5861093, using its scoped read-only installation tokens and worker SQLite database. An operator can run:

```sh
python3 -m federation_automation.reconciliation --db /var/lib/aift-federation-automation/jobs.db --pr 177
```

Use the existing owner-private App PEM path in AIFT_APP_PRIVATE_KEY_FILE; no keys are generated or enrolled. The command only supports open Dependabot PRs that change exactly one historical npm lockfile at a recognized path for four explicitly mapped source repositories. It reads the exact archive base/head and authoritative default-branch SHA, verifies Git blob identity and bounded JSON structure, then rechecks PR and source freshness. Oversized files, unknown mappings, multiple manifests, root changes and differing entries are not eligible for automatic resolution. No version ordering is inferred.

The comparison records only SHA/digest identities, counts and disposition in a dedicated SQLite table, idempotently. EXACT_TARGET_MATCH is structural evidence only; it does not establish security advisory resolution, test success, removal of every vulnerable dependency, or approval. No repository mutations, secret enrollment, external model dispatch or CI completion credit. The existing audit worker now atomically admits eligible reconciliation jobs to its own queue, with exact revision binding, hourly deduplication, active PR coalescing, shared capacity and three-attempt recovery. Observations commit with the job and receipt. Independent source CI/advisory validation and distributed ownership remain separate. The comparison uses the verified merge base rather than the current base tip. Keep private-source observations local; no automatic public publication.

This PR is stacked on #171 to reuse its durable retry and signed receipt controls. Its tests run in the existing worker workflow; the standalone duplicate workflow is removed. After upstream integration, retarget and reconcile before merge. No secondary scheduler, worker daemon or App registration is added.

### Shared-host coordination

The existing scheduler now validates bounded installation enumeration before any queue admission; count drift, duplicate repository identities, incomplete discovery and capacity failure do not advance the success marker. Eligible non-archived repositories are admitted atomically with the marker. Write-capable documentation proposals coalesce by repository/path and use repository-wide exclusion across SQLite connections. Independent repositories and read-only work can progress. These controls coordinate workers using the same database only; they do not fence independently hosted workers, external agents, or remote writes after lease expiry. A distributed coordinator and independently authorized recovery remain necessary.
