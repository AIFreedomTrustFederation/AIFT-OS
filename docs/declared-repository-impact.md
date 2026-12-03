# Declared repository impact (V12)

Reuse the existing Go graph, repository manifest schema, and graph exports. The graph now projects explicit `.aift/repo.json` repository dependencies as existing `depends_on` edges between Repository nodes. Missing targets remain missing; undeclared and invalid manifests are not treated as an empty verified dependency set. Duplicate local repository names fail closed.

Use `aift graph impact <repository>` to compute a deterministic, advisory producer-to-consumer order from current workspace declarations. Cycles and missing or unverified prerequisites in the affected closure block the plan. The graph cannot prove completeness of undeclared dependencies, remote checkout freshness, CI success, or authorization. Do not use its result as an automatic merge or deployment gate. The App can consume these existing graph exports after independent source and policy verification. No new graph schema, graph database, or scheduler is introduced.
