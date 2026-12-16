# Living Identity Conventions

These conventions extend the existing repository identity
`federation:repo:<id>`. They are **proposed** until reconciled with existing
identity contracts; they are not authorization credentials or evidence of
operational status.

Stable identifiers must be independent of mutable names and paths. Rename a
repository, module, or capability by adding an alias/migration while preserving
the stable ID. Superseded identities remain discoverable through
`supersedes`/`superseded_by`, not by deleting history.

| Kind | Convention | Example |
| --- | --- | --- |
| Repository | `federation:repo:<id>` | `federation:repo:aift-os` |
| Module | `federation:module:<id>` | `federation:module:aift.os.registry` |
| Capability | `federation:capability:<id>` | `federation:capability:aift.os.registry.reconcile` |
| Service | `federation:service:<id>` | `federation:service:aift-OS-registry` |
| Intelligence | `federation:intelligence:<id>` | `federation:intelligence:aetherion` |
| Model | `federation:model:<id>` | `federation:model:local-embedding` |
| Source-code symbol | `federation:symbol:<repo-id>:<symbol>` | `federation:symbol:aift-os:reconcile` |
| Interface | `federation:interface:<id>` | `federation:interface:registry-read` |
| Dependency | `federation:dependency:<id>` | `federation:dependency:aift-genesis` |
| Document | `federation:document:<id>` | `federation:document:living-genome-spec` |
| Artifact | `federation:artifact:<id>` | `federation:artifact:aift-living-genome-0.1.0` |
| Deployment | `federation:deployment:<id>` | `federation:deployment:vps-sovereign-node` |
| Verification receipt | `federation:receipt:<id>` | `federation:receipt:hfs09-2-living-genome-smoke` |
| Living Seed | `federation:living-seed:<id>` | `federation:living-seed:termux-001` |
| Sovereign node | `federation:node:<id>` | `federation:node:vps-001` |
| Branch | `federation:branch:<repo-id>:<branch>` | `federation:branch:aift-os:main` |
| Pull request | `federation:pull-request:<repo-id>:<number>` | `federation:pull-request:aift-os:227` |

Rules:

1. Use lowercase, URL-safe segments separated by dots or hyphens; avoid names,
   paths, branch names, and PR titles as stable IDs.
2. Bind a revision to an exact source revision and a content digest. A moving
   branch head is an observed pointer, not a permanent identity.
3. Record `observed`, `candidate`, `accepted`, `deployed`, `revoked`,
   `superseded`, or `unverified` explicitly. Never collapse these states.
4. Never include private repository names, private revisions, private branches,
   private PR metadata, credentials, balances, or protected relationships in a
   public projection. Authorized private evidence stays in authorized storage.
5. Preserve aliases, migrations, and supersession records; do not reuse a
   retired stable ID for a different entity.
6. Do not represent test fixtures, inferred relationships, or unmerged candidates
   as accepted, deployed, or verified live infrastructure.

The first module genomes use `federation:module:` and
`federation:capability:` identities; the reconciliation uses
`federation:repo:` identities. Branch/PR indexing extends the same scheme with
`federation:branch:` and `federation:pull-request:`.