# Declared repository impact (V12)

Reuse the existing Go graph, repository manifest schema, and graph exports. The graph now projects explicit `.aift/repo.json` repository dependencies as existing `depends_on` edges between Repository nodes. Missing targets remain missing; undeclared and invalid manifests are not treated as an empty verified dependency set. Duplicate local repository names fail closed.

Use `aift graph impact <repository>` to compute a deterministic, advisory producer-to-consumer order from current workspace declarations. Cycles and missing or unverified prerequisites in the affected closure block the plan. The graph cannot prove completeness of undeclared dependencies, remote checkout freshness, CI success, or authorization. Do not use its result as an automatic merge or deployment gate. The App can consume these existing graph exports after independent source and policy verification. No new graph schema, graph database, or scheduler is introduced.

## Capability resolver

`aift graph resolve <capability>` returns JSON candidate providers from the same graph's `provides` edges, in deterministic order. Consumer references cannot overwrite provider declarations. The output intentionally removes executable commands and local paths, downgrades all candidate statuses to declared, and explicitly denies automatic execution and canonical ownership claims. Multiple providers are alternatives for investigation, not evidence of duplicate ownership. Verify the organization catalog, current source and authorized policy before choosing one. Empty results mean no matching declaration in the inspected workspace, not proof a capability is absent across the Federation.

Use `aift graph impact <repository> --json` to emit a machine-readable advisory view of the same graph. It explicitly lists unverified repository declarations and denies execution and canonical ownership authorization. This view is suitable for read-only audit selection, not permission to dispatch arbitrary commands.
