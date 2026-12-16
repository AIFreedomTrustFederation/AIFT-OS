#!/usr/bin/env python3
"""Executable acceptance tests for Federation module Living Genomes."""

from __future__ import annotations

import json
import shutil
import subprocess
import sys
import tempfile
import unittest
from pathlib import Path

ROOT = Path(__file__).resolve().parents[2]
GENOMES = ROOT / "manifests/living-genomes"
SCHEMA = ROOT / "schemas/ModuleLivingGenome.schema.json"
CENSUS = ROOT / "tools/federation-index/census.json"
VALIDATOR = ROOT / "tools/living-genome/validate.py"


def run_validator(genome_dir: Path, schema: Path = SCHEMA, census: Path = CENSUS) -> subprocess.CompletedProcess[str]:
    return subprocess.run(
        [sys.executable, str(VALIDATOR), "--genomes", str(genome_dir), "--schema", str(schema), "--census", str(census)],
        text=True,
        capture_output=True,
        check=False,
    )


class LivingGenomeTests(unittest.TestCase):
    def setUp(self) -> None:
        self.temp = tempfile.TemporaryDirectory()
        self.root = Path(self.temp.name)
        self.genomes = self.root / "genomes"
        shutil.copytree(GENOMES, self.genomes)
        self.schema = self.root / "schema.json"
        shutil.copy2(SCHEMA, self.schema)
        for path in self.genomes.glob("*.json"):
            if path.name == "index.json":
                continue
            data = json.loads(path.read_text())
            for source in data.get("sources", []):
                source["local"] = False
            path.write_text(json.dumps(data, sort_keys=True))

    def tearDown(self) -> None:
        self.temp.cleanup()

    def _rewrite_index(self) -> None:
        index = json.loads((self.genomes / "index.json").read_text())
        (self.genomes / "index.json").write_text(json.dumps(index, sort_keys=True))

    def test_committed_collection_is_valid(self) -> None:
        result = run_validator(GENOMES, SCHEMA, CENSUS)
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertIn("OK: 4 module Living Genomes", result.stdout)
        index = json.loads((GENOMES / "index.json").read_text())
        self.assertEqual(len(index["modules"]), 4)
        self.assertEqual(len({entry["id"] for entry in index["modules"]}), 4)

    def test_duplicate_module_ids_are_rejected(self) -> None:
        path = self.genomes / "aift-runtime-adapter.json"
        data = json.loads(path.read_text())
        data["module"]["id"] = "federation:module:aift.os.registry"
        data["identity"]["stable_id"] = "federation:module:aift.os.registry"
        path.write_text(json.dumps(data, sort_keys=True))
        result = run_validator(self.genomes, self.schema, CENSUS)
        self.assertNotEqual(result.returncode, 0)
        self.assertIn("duplicate module ID", result.stderr)

    def test_unknown_relationship_endpoint_is_rejected(self) -> None:
        index = json.loads((self.genomes / "index.json").read_text())
        index["relationships"][0]["to"] = "federation:module:missing"
        (self.genomes / "index.json").write_text(json.dumps(index, sort_keys=True))
        result = run_validator(self.genomes, self.schema, CENSUS)
        self.assertNotEqual(result.returncode, 0)
        self.assertIn("unknown to", result.stderr)

    def test_stable_id_survives_revision_change(self) -> None:
        path = self.genomes / "aift-os-registry.json"
        data = json.loads(path.read_text())
        module_id = data["module"]["id"]
        new_head = "f" * 40
        data["module"]["repository"]["observed_head"] = new_head
        data["revision"]["observed"] = new_head
        data["revision"]["content_digest"] = "e" * 64
        data["history"][0]["revision"] = new_head
        path.write_text(json.dumps(data, sort_keys=True))
        index = json.loads((self.genomes / "index.json").read_text())
        for entry in index["modules"]:
            if entry["id"] == module_id:
                entry["observed"] = new_head
                entry["content_digest"] = "e" * 64
        (self.genomes / "index.json").write_text(json.dumps(index, sort_keys=True))
        result = run_validator(self.genomes, self.schema, CENSUS)
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertIn(module_id, (self.genomes / "aift-os-registry.json").read_text())

    def test_private_repository_name_is_rejected(self) -> None:
        census = json.loads(CENSUS.read_text())
        private = next(repo["repository"] for repo in census["repositories"] if repo.get("visibility") != "public")
        path = self.genomes / "aift-runtime-adapter.json"
        data = json.loads(path.read_text())
        data["module"]["name"] = private
        path.write_text(json.dumps(data, sort_keys=True))
        result = run_validator(self.genomes, self.schema, CENSUS)
        self.assertNotEqual(result.returncode, 0)
        self.assertIn("private repository name leaked", result.stderr)

    def test_missing_sources_are_rejected(self) -> None:
        path = self.genomes / "aift-runtime-adapter.json"
        data = json.loads(path.read_text())
        data["sources"] = []
        path.write_text(json.dumps(data, sort_keys=True))
        result = run_validator(self.genomes, self.schema, CENSUS)
        self.assertNotEqual(result.returncode, 0)
        self.assertIn("no source manifest", result.stderr)


if __name__ == "__main__":
    unittest.main()