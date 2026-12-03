# Source reconciliation (V11 read-only slice)

This module extends the existing App 5861093, using its scoped read-only installation tokens and worker SQLite database. An operator can run:

```sh
python3 -m federation_automation.reconciliation --db /var/lib/aift-federation-automation/jobs.db --pr 177
```

Use the existing owner-private App PEM path in AIFT_APP_PRIVATE_KEY_FILE; no keys are generated or enrolled. The command only supports open Dependabot PRs that change exactly one historical npm lockfile at a recognized path for four explicitly mapped source repositories. It reads the exact archive base/head and authoritative default-branch SHA, verifies Git blob identity and bounded JSON structure, then rechecks PR and source freshness. Oversized files, unknown mappings, multiple manifests, root changes and differing entries are not eligible for automatic resolution. No version ordering is inferred.

The comparison records only SHA/digest identities, counts and disposition in a dedicated SQLite table, idempotently. EXACT_TARGET_MATCH is structural evidence only; it does not establish security advisory resolution, test success, removal of every vulnerable dependency, or approval. No repository mutations, secret enrollment, external model dispatch or CI completion credit. The next integration slice must connect this observer to the persistent scheduler, independently validate source CI and advisories, and establish cross-host ownership. Keep private-source observations local; no automatic public publication.
