#!/usr/bin/env python3
"""Acceptance tests for the public branch/pull-request index."""

from __future__ import annotations

import json
import subprocess
import sys
import tempfile
import unittest
from pathlib import Path

ROOT = Path(__file__).resolve().parents[2]
BUILDER = ROOT / "tools/federation-index/build_branch_pr_index.py"
CENSUS = ROOT / "tools/federation-index/census.json"


class BranchPrIndexTests(unittest.TestCase):
    def build(self, out: Path) -> dict:
        result = subprocess.run(
            [sys.executable, str(BUILDER), "--census", str(CENSUS), "--out", str(out)],
            text=True,
            capture_output=True,
            check=False,
        )
        self.assertEqual(result.returncode, 0, result.stderr)
        return json.loads(out.read_text())

    def test_counts_and_stable_ids(self) -> None:
        with tempfile.TemporaryDirectory() as temp:
            index = self.build(Path(temp) / "index.json")
            summary = index["summary"]
            self.assertEqual(summary["branches"], 374)
            self.assertEqual(summary["pull_requests"], 219)
            self.assertEqual(summary["private_repositories_excluded"], 5)
            self.assertEqual(summary["public_repositories"], 20)
            self.assertEqual(summary["pull_requests_with_resolved_head"], 219)
            branch_ids = [item["id"] for item in index["branches"]]
            pr_ids = [item["id"] for item in index["pull_requests"]]
            self.assertEqual(len(branch_ids), len(set(branch_ids)))
            self.assertEqual(len(pr_ids), len(set(pr_ids)))
            self.assertTrue(all(item["id"].startswith("federation:branch:") for item in index["branches"]))
            self.assertTrue(all(item["id"].startswith("federation:pull-request:") for item in index["pull_requests"]))

    def test_no_evidence_invention_or_private_names(self) -> None:
        with tempfile.TemporaryDirectory() as temp:
            index = self.build(Path(temp) / "index.json")
            for pull in index["pull_requests"]:
                self.assertEqual(pull["status"], "observed")
                self.assertEqual(pull["merge_status"], "not-in-census")
                self.assertEqual(pull["review_status"], "not-in-census")
                self.assertEqual(pull["check_status"], "not-in-census")
            for branch in index["branches"]:
                self.assertEqual(branch["status"], "observed")
            blob = json.dumps(index).lower()
            for repo in json.loads(CENSUS.read_text())["repositories"]:
                if repo.get("visibility") != "public":
                    self.assertNotIn(str(repo["repository"]).lower(), blob)


if __name__ == "__main__":
    unittest.main()