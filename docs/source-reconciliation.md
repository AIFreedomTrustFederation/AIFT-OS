# Source reconciliation (V11 read-only slice)

This module extends the existing App 5861093, using its scoped read-only installation tokens and worker SQLite database. An operator can run:

```sh
python3 -m federation_automation.reconciliation --db /var/lib/aift-federation-automation/jobs.db --pr 177
```

Use the existing owner-private App PEM path in AIFT_APP_PRIVATE_KEY_FILE; no keys are generated or enrolled. The command only supports open Dependabot PRs that change exactly one historical npm lockfile at a recognized path for four explicitly mapped source repositories. It reads the exact archive base/head and authoritative default-branch SHA, verifies Git blob identity and bounded JSON structure, then rechecks PR and source freshness. Oversized files, unknown mappings, multiple manifests, root changes and differing entries are not eligible for automatic resolution. No version ordering is inferred.

The comparison records only SHA/digest identities, counts and disposition in a dedicated SQLite table, idempotently. EXACT_TARGET_MATCH is structural evidence only; it does not establish security advisory resolution, test success, removal of every vulnerable dependency, or approval. No repository mutations, secret enrollment, external model dispatch or CI completion credit. The existing audit worker now atomically admits eligible reconciliation jobs to its own queue, with exact revision binding, hourly deduplication, active PR coalescing, shared capacity and three-attempt recovery. Observations commit with the job and receipt. Independent source CI/advisory validation and distributed ownership remain separate. The comparison uses the verified merge base rather than the current base tip. Keep private-source observations local; no automatic public publication.

This PR is stacked on #171 to reuse its durable retry and signed receipt controls. Its tests run in the existing worker workflow; the standalone duplicate workflow is removed. After upstream integration, retarget and reconcile before merge. No secondary scheduler, worker daemon or App registration is added.
