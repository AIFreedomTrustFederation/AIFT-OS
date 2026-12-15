import json
import pathlib
import tempfile
import unittest

import reconcile


class ReconciliationTests(unittest.TestCase):
    def census(self, entries):
        return {
            "schema": "aift.hfs09-census/1",
            "generated_at": "2026-12-15T00:00:00Z",
            "repositories": entries,
        }

    def public_entry(self, name, head="a" * 40, branch="main"):
        return {
            "repository": name,
            "visibility": "public",
            "default_branch": branch,
            "head": head,
            "branch_count": 2,
            "open_prs": 1,
            "archived": False,
        }

    def registry_entry(self, name, head, private=False, redacted=False):
        return {
            "name": name,
            "head": head,
            "private": private,
            "redacted": redacted,
            "manifest": "valid",
        }

    def test_current_stale_missing_and_private_redaction(self):
        census = self.census([
            self.public_entry("current-repo", "a" * 40),
            self.public_entry("stale-repo", "b" * 40),
            self.public_entry("missing-repo"),
            {"repository": "private/redacted-1", "visibility": "private", "redacted": True},
            {"repository": "private/redacted-2", "visibility": "private", "redacted": True},
        ])
        registry = {
            "repositories": [
                self.registry_entry("current-repo", "a" * 40),
                self.registry_entry("stale-repo", "old" * 20),
                self.registry_entry("private/redacted-1", "-", redacted=True),
            ]
        }
        report = reconcile.build_reconciliation(
            census, registry, "2026-12-15T00:00:00Z", "c" * 64, "r" * 64
        )
        summary = report["summary"]
        self.assertEqual(summary["census"], 5)
        self.assertEqual(summary["public"], 3)
        self.assertEqual(summary["private"], 2)
        self.assertEqual(summary["public_current"], 1)
        self.assertEqual(summary["public_observed_ahead"], 1)
        self.assertEqual(summary["public_missing"], 1)
        self.assertEqual(summary["private_matched"], 1)
        self.assertEqual(summary["private_unmatched"], 1)

        statuses = {entry["repository"]: entry["status"] for entry in report["entries"] if entry["visibility"] == "public"}
        self.assertEqual(statuses["current-repo"], "present-current")
        self.assertEqual(statuses["stale-repo"], "observed-ahead")
        self.assertEqual(statuses["missing-repo"], "missing")
        self.assertEqual(
            [entry["classification"] for entry in report["entries"] if entry["visibility"] == "private"],
            ["private-redacted", "private-unmatched"],
        )

        serialized = json.dumps(report)
        self.assertNotIn("secret-private", serialized)

    def test_accepted_head_is_preserved_and_observed_revision_is_separate(self):
        census = self.census([
            self.public_entry("accepted-repo", "b" * 40),
        ])
        registry = {
            "repositories": [
                self.registry_entry("accepted-repo", "a" * 40)
                | {"execution": {
                    "status": "executed",
                    "evidence": ["PR #123 merge a" * 40 + "/tree deadbeef"],
                }}
            ]
        }
        report = reconcile.build_reconciliation(
            census, registry, "2026-12-15T00:00:00Z", "c" * 64, "r" * 64
        )
        entry = report["entries"][0]
        self.assertEqual(entry["status"], "observed-ahead-of-accepted")
        self.assertEqual(entry["revision"]["recorded"], "a" * 40)
        self.assertEqual(entry["revision"]["accepted"], "a" * 40)
        self.assertEqual(entry["revision"]["observed"], "b" * 40)
        self.assertEqual(entry["registry"]["head"], "a" * 40)
        self.assertEqual(entry["registry"]["head_role"], "accepted-merged")

    def test_duplicate_census_repositories_are_rejected(self):
        census = self.census([
            self.public_entry("duplicate"),
            self.public_entry("duplicate"),
        ])
        with self.assertRaises(ValueError):
            reconcile.validate_census(census)

    def test_public_entry_requires_exact_head(self):
        census = self.census([
            {"repository": "incomplete", "visibility": "public", "default_branch": "main"},
        ])
        with self.assertRaises(ValueError):
            reconcile.validate_census(census)

    def test_cli_writes_json_and_markdown(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = pathlib.Path(tmp)
            census_path = root / "census.json"
            registry_path = root / "registry.json"
            census_path.write_text(json.dumps(self.census([self.public_entry("cli-repo")])), encoding="utf-8")
            registry_path.write_text(json.dumps({"repositories": [self.registry_entry("cli-repo", "a" * 40)]}), encoding="utf-8")
            out = root / "reconciliation.json"
            report = root / "reconciliation.md"
            code = reconcile.main([
                "--census", str(census_path),
                "--registry", str(registry_path),
                "--out", str(out),
                "--report", str(report),
                "--generated-at", "2026-12-15T00:00:00Z",
            ])
            self.assertEqual(code, 0)
            loaded = json.loads(out.read_text(encoding="utf-8"))
            self.assertEqual(loaded["summary"]["public_current"], 1)
            self.assertIn("HFS-09.1", report.read_text(encoding="utf-8"))


if __name__ == "__main__":
    unittest.main()