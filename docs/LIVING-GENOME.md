# Federation Module Living Genome

This directory carries the first module-level Living Genome projections for the
Federation. It is a **discovery projection**, not a replacement for existing
module manifests, Compose contracts, package metadata, or the AIFT-Genesis
Aetherion Living Genome.

The schema is `schemas/ModuleLivingGenome.schema.json`. It establishes stable
module identity, observed revisions and content digests, explicit evidence
states, capabilities, requirements, relationships, permissions, lifecycle, and
source provenance. It does not grant execution, deployment, commissioning, or
monetary authority.

## Modules

| Module ID | Source projection | Revision | Status |
| --- | --- | --- | --- |
| `federation:module:aift.os.registry` | `registry/federation-registry.json` | `4091519872a7f7a63def8ebe98d1ff50b5f1b48e` | observed |
| `federation:module:aift.forge.living-genome` | Forge package metadata | `cb44464f93beafbd0eaa76493d5ebea8b626a11e` | observed |
| `federation:module:aift.runtime.adapter` | `AIFT-Runtime/aift.repo.json` | `8b319ea68edc5c33088f9969e4e841fbe5ce072e` | observed |
| `federation:module:aift.genesis.living-genome` | AIFT-Genesis Living Genome manifest | `0f293706a9d1f813f78edf1071eb75f605f9bab7` | observed |

The index is `manifests/living-genomes/index.json`. All four modules are
observed projections only. None is accepted, deployed, commissioned, or
production-certified.

## Adapters

Existing manifests participate through explicit adapters:

- `registry-entry-projection` reads AIFT-OS public registry entries.
- `forge-package-metadata` reads the Forge Living Genome package metadata.
- `runtime-repo-manifest` reads `aift.repo.json`.
- `genesis-living-genome-manifest` reads the AIFT-Genesis Living Genome manifest.

The projection records the source path, commit, and SHA-256 where the source is
available locally. External commit-bound sources set `local: false`; the digest
still identifies the source artifact. A Living Genome must never overwrite an
accepted or deployed revision. New source revisions are `observed` until a
separate acceptance record exists.

## Validation

```sh
python3 tools/living-genome/validate.py --check-index
python3 -m unittest discover -s tools/living-genome -p 'test_*.py'
```

The validator checks the JSON Schema, duplicate module IDs, stable-ID consistency,
relationship endpoints, source digests for local sources, index consistency, and
absence of private repository names. It does not infer relationships or mark
fixtures as live infrastructure.

## Non-claims

This increment does not claim: a Living Genome for every Federation module,
semantic embedding, Aetherion retrieval, Monolithic0de execution integration,
or acceptance of any module. It establishes the common schema and four
projections as the next recoverable increment.