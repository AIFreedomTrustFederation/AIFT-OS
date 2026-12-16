import json
import pathlib
import tempfile
import unittest
from unittest import mock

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

    def registry_entry(self, name, head, private=False, redacted=False, private_id=None, execution=None):
        entry = {
            "name": name,
            "head": head,
            "private": private,
            "redacted": redacted,
            "manifest": "valid",
        }
        if private_id is not None:
            entry["private_id"] = private_id
        if execution is not None:
            entry["execution"] = execution
        return entry

    def ancestry(self, name, base, head, status="ahead", ahead_by=1, behind_by=0):
        return {f"{name}\x00{base}\x00{head}": {"status": status, "ahead_by": ahead_by, "behind_by": behind_by}}

    def test_current_stale_missing_private_ids_and_ancestry(self):
        old = "1" * 40
        new = "b" * 40
        census = self.census([
            self.public_entry("current-repo", "a" * 40),
            self.public_entry("stale-repo", new),
            self.public_entry("missing-repo", "c" * 40),
            {"repository": "private/redacted-1", "visibility": "private", "redacted": True, "private_id": "secret-private-1"},
            {"repository": "private/redacted-2", "visibility": "private", "redacted": True, "private_id": "secret-private-2"},
        ])
        registry = {
            "repositories": [
                self.registry_entry("current-repo", "a" * 40),
                self.registry_entry("stale-repo", old),
                self.registry_entry("private/redacted-1", "-", redacted=True, private_id="secret-private-1"),
                self.registry_entry("private/redacted-3", "-", redacted=True, private_id="secret-private-3"),
            ]
        }
        report = reconcile.build_reconciliation(
            census,
            registry,
            "2026-12-15T00:00:00Z",
            "c" * 64,
            "r" * 64,
            ancestry=self.ancestry("stale-repo", old, new),
        )
        summary = report["summary"]
        self.assertEqual(summary["census"], 5)
        self.assertEqual(summary["public"], 3)
        self.assertEqual(summary["private"], 2)
        self.assertEqual(summary["public_current"], 1)
        self.assertEqual(summary["public_stale"], 1)
        self.assertEqual(summary["public_observed_ahead"], 1)
        self.assertEqual(summary["public_missing"], 1)
        self.assertEqual(summary["private_matched"], 1)
        self.assertEqual(summary["private_unmatched"], 1)
        self.assertEqual(summary["private_registry_unmatched"], 1)

        statuses = {entry["repository"]: entry["status"] for entry in report["entries"] if entry["visibility"] == "public"}
        self.assertEqual(statuses["current-repo"], "present-current")
        self.assertEqual(statuses["stale-repo"], "observed-ahead")
        self.assertEqual(statuses["missing-repo"], "missing")
        missing = next(entry for entry in report["entries"] if entry["repository"] == "missing-repo")
        self.assertEqual(missing["revision"]["observed"], "c" * 40)
        self.assertIsNone(missing["revision"]["recorded"])
        self.assertEqual(
            [entry["classification"] for entry in report["entries"] if entry["visibility"] == "private"],
            ["private-redacted", "private-unmatched"],
        )

        serialized = json.dumps(report)
        self.assertNotIn("secret-private-1", serialized)
        self.assertNotIn("secret-private-2", serialized)

    def test_free_text_evidence_does_not_infer_acceptance(self):
        census = self.census([self.public_entry("accepted-repo", "b" * 40)])
        registry = {
            "repositories": [
                self.registry_entry(
                    "accepted-repo",
                    "a" * 40,
                    execution={
                        "status": "executed",
                        "evidence": ["PR #123 merge " + "a" * 40 + "/tree deadbeef"],
                    },
                )
            ]
        }
        report = reconcile.build_reconciliation(
            census,
            registry,
            "2026-12-15T00:00:00Z",
            "c" * 64,
            "r" * 64,
            ancestry=self.ancestry("accepted-repo", "a" * 40, "b" * 40),
        )
        entry = report["entries"][0]
        self.assertEqual(entry["status"], "observed-ahead")
        self.assertIsNone(entry["revision"]["accepted"])
        self.assertEqual(entry["revision"]["recorded_role"], "executed-unverified")

    def test_structured_accepted_evidence_is_revision_bound(self):
        census = self.census([self.public_entry("accepted-repo", "b" * 40)])
        registry = {
            "repositories": [
                self.registry_entry(
                    "accepted-repo",
                    "a" * 40,
                    execution={
                        "status": "executed",
                        "structured_evidence": [
                            {
                                "role": "accepted-merged",
                                "revision": "a" * 40,
                                "source": "PR #123",
                                "reference": "merge commit",
                            }
                        ],
                    },
                )
            ]
        }
        report = reconcile.build_reconciliation(
            census,
            registry,
            "2026-12-15T00:00:00Z",
            "c" * 64,
            "r" * 64,
            ancestry=self.ancestry("accepted-repo", "a" * 40, "b" * 40),
        )
        entry = report["entries"][0]
        self.assertEqual(entry["status"], "observed-ahead-of-accepted")
        self.assertEqual(entry["revision"]["recorded"], "a" * 40)
        self.assertEqual(entry["revision"]["accepted"], "a" * 40)
        self.assertEqual(entry["revision"]["observed"], "b" * 40)
        self.assertEqual(entry["registry"]["head_role"], "accepted-merged")

    def test_structured_evidence_with_foreign_revision_fails_closed(self):
        census = self.census([self.public_entry("accepted-repo", "b" * 40)])
        registry = {
            "repositories": [
                self.registry_entry(
                    "accepted-repo",
                    "a" * 40,
                    execution={
                        "status": "executed",
                        "structured_evidence": [
                            {"role": "accepted-merged", "revision": "b" * 40}
                        ],
                    },
                )
            ]
        }
        with self.assertRaises(ValueError):
            reconcile.build_reconciliation(census, registry, "t", "c" * 64, "r" * 64)

    def test_ancestry_behind_and_diverged_are_not_called_stale(self):
        behind_census = self.census([self.public_entry("behind-repo", "a" * 40)])
        behind_registry = {"repositories": [self.registry_entry("behind-repo", "b" * 40)]}
        behind = reconcile.build_reconciliation(
            behind_census,
            behind_registry,
            "t",
            "c" * 64,
            "r" * 64,
            ancestry=self.ancestry("behind-repo", "b" * 40, "a" * 40, status="behind", ahead_by=0, behind_by=1),
        )
        self.assertEqual(behind["entries"][0]["status"], "observed-behind")
        self.assertEqual(behind["summary"]["public_observed_behind"], 1)
        self.assertEqual(behind["summary"]["public_stale"], 0)

        diverged_census = self.census([self.public_entry("diverged-repo", "a" * 40)])
        diverged_registry = {"repositories": [self.registry_entry("diverged-repo", "b" * 40)]}
        diverged = reconcile.build_reconciliation(
            diverged_census,
            diverged_registry,
            "t",
            "c" * 64,
            "r" * 64,
            ancestry=self.ancestry("diverged-repo", "b" * 40, "a" * 40, status="diverged", ahead_by=1, behind_by=1),
        )
        self.assertEqual(diverged["entries"][0]["status"], "revision-divergence")
        self.assertEqual(diverged["summary"]["public_revision_drift"], 1)

    def test_duplicate_and_hex_identity_validation(self):
        with self.assertRaises(ValueError):
            reconcile.validate_census(self.census([self.public_entry("bad-length", "a" * 39)]))
        with self.assertRaises(ValueError):
            reconcile.validate_census(self.census([self.public_entry("bad-hex", "g" * 40)]))
        with self.assertRaises(ValueError):
            reconcile.validate_census(self.census([self.public_entry("bad-length-2", "a" * 41)]))

        used: set[str] = set()
        first = reconcile.repo_id("a/b", used)
        second = reconcile.repo_id("a-b", used)
        self.assertNotEqual(first, second)
        self.assertEqual(first, "federation:repo:a-b")
        self.assertTrue(second.startswith("federation:repo:a-b-"))

        used_with_alt = {first}
        used_with_alt.add(f"federation:repo:a-b-{reconcile.canonical_id('a/b')[:16]}")
        with self.assertRaises(ValueError):
            reconcile.repo_id("a/b", used_with_alt)

    def test_duplicate_private_identities_are_rejected(self):
        census = self.census([
            {"repository": "private/redacted-1", "visibility": "private", "redacted": True, "private_id": "same"},
            {"repository": "private/redacted-2", "visibility": "private", "redacted": True, "private_id": "same"},
        ])
        registry = {"repositories": []}
        with self.assertRaises(ValueError):
            reconcile.build_reconciliation(census, registry, "t", "c" * 64, "r" * 64)

    def test_registry_counts_are_derived_from_validated_records(self):
        census = self.census([self.public_entry("one-repo")])
        registry = {
            "repositories": [self.registry_entry("one-repo", "a" * 40)],
            "counts": {"public_repositories": 2, "private_repositories": 0, "total_repositories": 1, "private_redacted": 0},
        }
        with self.assertRaises(ValueError):
            reconcile.build_reconciliation(census, registry, "t", "c" * 64, "r" * 64)

    def test_atomic_write_preserves_old_output_and_cleans_temp_on_failure(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = pathlib.Path(tmp)
            target = root / "out.json"
            target.write_text("OLD", encoding="utf-8")
            with mock.patch.object(reconcile.os, "replace", side_effect=OSError("simulated interruption")):
                with self.assertRaises(OSError):
                    reconcile.write_json(target, {"new": True})
            self.assertEqual(target.read_text(encoding="utf-8"), "OLD")
            self.assertEqual(list(root.glob(".*.tmp")), [])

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