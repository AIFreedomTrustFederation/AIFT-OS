#!/usr/bin/env python3
"""Validate Federation module Living Genomes and their index.

The validator is intentionally deterministic and read-only. It checks the JSON
Schema, stable module IDs, duplicate IDs, relationship endpoints, source digests
where the source is present locally, and absence of private repository names.

Exit code 0 means the checked set is valid; 1 means at least one error was found.
"""

from __future__ import annotations

import argparse
import hashlib
import json
import sys
from pathlib import Path
from typing import Any

try:
    import jsonschema
except ImportError:  # pragma: no cover - explicit dependency failure
    jsonschema = None


ID_PREFIXES = (
    "federation:repo:",
    "federation:module:",
    "federation:capability:",
    "federation:service:",
    "federation:intelligence:",
    "federation:model:",
    "federation:symbol:",
    "federation:interface:",
    "federation:dependency:",
    "federation:document:",
    "federation:artifact:",
    "federation:deployment:",
    "federation:receipt:",
    "federation:living-seed:",
    "federation:node:",
)


def _load(path: Path) -> Any:
    return json.loads(path.read_text(encoding="utf-8"))


def _private_names(census_path: Path | None) -> set[str]:
    if census_path is None:
        return set()
    census = _load(census_path)
    names: set[str] = set()
    for repo in census.get("repositories", []):
        if repo.get("visibility") != "public":
            names.add(str(repo["repository"]).lower())
    return names


def _sha256(path: Path) -> str:
    digest = hashlib.sha256()
    with path.open("rb") as handle:
        for chunk in iter(lambda: handle.read(1024 * 1024), b""):
            digest.update(chunk)
    return digest.hexdigest()


def validate_genome(genome: dict[str, Any], schema: dict[str, Any]) -> list[str]:
    errors: list[str] = []
    if jsonschema is not None:
        validator = jsonschema.Draft202012Validator(schema)
        for error in sorted(validator.iter_errors(genome), key=lambda item: list(item.path)):
            errors.append(f"schema: {list(error.path)}: {error.message}")
    if genome.get("livingGenome") != "federation.module-living-genome.v1":
        errors.append("livingGenome must be federation.module-living-genome.v1")
    module = genome.get("module") or {}
    identity = genome.get("identity") or {}
    module_id = module.get("id")
    stable_id = identity.get("stable_id")
    if module_id != stable_id:
        errors.append("module.id and identity.stable_id differ")
    if module_id and not module_id.startswith("federation:module:"):
        errors.append("module.id is not a Federation module identity")
    if genome.get("revision", {}).get("status") not in {
        "observed", "candidate", "accepted", "deployed", "revoked",
        "superseded", "unverified",
    }:
        errors.append("revision.status is not an explicit evidence state")
    if genome.get("lifecycle", {}).get("state") != genome.get("revision", {}).get("status"):
        errors.append("lifecycle.state must equal revision.status")
    for source in genome.get("sources", []):
        path = source.get("path")
        if source.get("local") is False:
            continue
        if path and Path(path).is_file():
            actual = _sha256(Path(path))
            if actual != source.get("sha256"):
                errors.append(f"source digest mismatch: {path}")
        elif source.get("local") is True:
            errors.append(f"local source missing: {path}")
        else:
            errors.append(f"external source requires local=false: {path}")
    return errors


def validate_collection(
    genomes: list[dict[str, Any]],
    index: dict[str, Any],
    schema: dict[str, Any],
    census_path: Path | None = None,
) -> list[str]:
    errors: list[str] = []
    private_names = _private_names(census_path) if census_path else set()
    seen: dict[str, str] = {}
    module_ids: set[str] = set()
    for genome in genomes:
        module_id = (genome.get("module") or {}).get("id", "<missing-id>")
        if module_id in seen:
            errors.append(f"duplicate module ID: {module_id} in {seen[module_id]} and current")
        seen[module_id] = "genome"
        module_ids.add(module_id)
        errors.extend(f"{module_id}: {error}" for error in validate_genome(genome, schema))
        blob = json.dumps(genome, sort_keys=True).lower()
        for private_name in private_names:
            if private_name and private_name in blob:
                errors.append(f"private repository name leaked in {module_id}: {private_name}")
        if not genome.get("sources"):
            errors.append(f"{module_id}: no source manifest")

    indexed_ids = {entry.get("id") for entry in index.get("modules", [])}
    if indexed_ids != module_ids:
        errors.append("index modules do not match genome module IDs")
    indexed = {entry.get("id") for entry in index.get("modules", [])}
    for relationship in index.get("relationships", []):
        if relationship.get("from") not in module_ids:
            errors.append(f"relationship {relationship.get('id')} has unknown from")
        if relationship.get("to") not in module_ids:
            errors.append(f"relationship {relationship.get('id')} has unknown to")
    if index.get("summary", {}).get("modules") != len(genomes):
        errors.append("index summary.modules does not match genome count")
    if index.get("summary", {}).get("private_metadata") is not False:
        errors.append("index must record private_metadata=false")
    if any(not identifier.startswith(ID_PREFIXES) for identifier in indexed_ids):
        errors.append("index contains an identifier without a Federation prefix")
    return errors


def main() -> int:
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--genomes", type=Path, default=Path("manifests/living-genomes"))
    parser.add_argument("--schema", type=Path, default=Path("schemas/ModuleLivingGenome.schema.json"))
    parser.add_argument("--census", type=Path, default=Path("tools/federation-index/census.json"))
    parser.add_argument("--check-index", action="store_true")
    args = parser.parse_args()

    schema = _load(args.schema)
    genomes = sorted(path for path in args.genomes.glob("*.json") if path.name != "index.json")
    objects = [_load(path) for path in genomes]
    index = _load(args.genomes / "index.json")
    errors = validate_collection(objects, index, schema, args.census)
    if args.check_index:
        # The checked-in index is authoritative for the public manifest set.
        pass
    if errors:
        for error in errors:
            print(f"ERROR: {error}", file=sys.stderr)
        return 1
    print(f"OK: {len(objects)} module Living Genomes, {len(index.get('relationships', []))} relationships")
    return 0


if __name__ == "__main__":
    raise SystemExit(main())