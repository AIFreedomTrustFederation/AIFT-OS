"""Tests for the V34/V36 zero-omission reconciliation software."""
from __future__ import annotations

import json
import os
import subprocess
import tempfile
import unittest
from pathlib import Path

from federation_automation import reconciliation


def _git(repo: Path, *args: str) -> str:
    return subprocess.check_output(["git", "-C", str(repo), *args], text=True).strip()


class ReconciliationTests(unittest.TestCase):
    def setUp(self) -> None:
        self.tmp = tempfile.TemporaryDirectory()
        self.root = Path(self.tmp.name)
        self.repo = self.root / "repo"
        self.repo.mkdir()
        _git(self.repo, "init", "-b", "main")
        _git(self.repo, "config", "user.email", "test@example.com")
        _git(self.repo, "config", "user.name", "AIFT Test")
        (self.repo / "base.txt").write_text("base\n", encoding="utf-8")
        _git(self.repo, "add", ".")
        _git(self.repo, "commit", "-m", "base")

        # A clean non-default branch with substantive files of each class.
        _git(self.repo, "checkout", "-b", "feature")
        (self.repo / "notes.md").write_text("# notes\n", encoding="utf-8")
        (self.repo / "script.py").write_text("print('x')\n", encoding="utf-8")
        (self.repo / "data.json").write_text('{"a": 1}\n', encoding="utf-8")
        (self.repo / "SHA256SUMS").write_text("00  base.txt\n", encoding="utf-8")
        (self.repo / "change.diff").write_text("diff --git a/a b/a\n", encoding="utf-8")
        (self.repo / "test_script.py").write_text("def test_x():\n    assert True\n", encoding="utf-8")
        (self.repo / ".env").write_text("AIFT_FAKE_SECRET_DO_NOT_READ=value\n", encoding="utf-8")
        (self.repo / ".hidden").write_text("hidden\n", encoding="utf-8")
        (self.repo / "node_modules").mkdir()
        (self.repo / "node_modules" / "cache.txt").write_text("cache\n", encoding="utf-8")
        _git(self.repo, "add", ".")
        _git(self.repo, "commit", "-m", "feature")

        # A second, dirty repository exercises the blocked queue disposition.
        self.dirty = self.root / "dirty"
        self.dirty.mkdir()
        _git(self.dirty, "init", "-b", "main")
        _git(self.dirty, "config", "user.email", "test@example.com")
        _git(self.dirty, "config", "user.name", "AIFT Test")
        (self.dirty / "a.txt").write_text("a\n", encoding="utf-8")
        _git(self.dirty, "add", ".")
        _git(self.dirty, "commit", "-m", "base")
        (self.dirty / "untracked.txt").write_text("u\n", encoding="utf-8")

        # A linked worktree of the clean repository.
        self.worktree = self.root / "repo-wt"
        _git(self.repo, "worktree", "add", "-b", "worktree", str(self.worktree))
        (self.worktree / "wt.txt").write_text("wt\n", encoding="utf-8")
        _git(self.worktree, "add", ".")
        _git(self.worktree, "commit", "-m", "worktree")

        self.out = self.root / "out"

    def tearDown(self) -> None:
        self.tmp.cleanup()

    def test_scan_counts_hidden_files_excludes_caches_and_skips_secret_values(self) -> None:
        inventory = reconciliation.build_inventory([self.root], self.out, hash_files=True)
        paths = {item["path"]: item for item in inventory["files"]}
        self.assertIn("repo/.env", paths)
        self.assertEqual(paths["repo/.env"]["classification"], "secure_dependency")
        self.assertIsNone(paths["repo/.env"]["sha256"])
        self.assertNotIn("AIFT_FAKE_SECRET_DO_NOT_READ", json.dumps(inventory))
        self.assertIn("repo/.hidden", paths)
        self.assertTrue(paths["repo/.hidden"]["hidden"])
        self.assertNotIn("repo/node_modules/cache.txt", paths)
        self.assertIn("dependency tree", inventory["excluded_directories"])
        self.assertEqual(inventory["counts"]["substantive_files"], len(inventory["files"]))
        self.assertEqual(
            sum(inventory["classification_totals"].values()),
            inventory["counts"]["substantive_files"],
        )

    def test_scan_records_repo_worktree_and_publication_dispositions(self) -> None:
        inventory = reconciliation.build_inventory([self.root], self.out, hash_files=False)
        repos = {item["path_label"]: item for item in inventory["repositories"]}
        self.assertIn("repo", repos)
        self.assertIn("dirty", repos)
        self.assertTrue(any(wt["path"] == str(self.worktree) for wt in inventory["worktrees"]))
        queue = {item["repository"]: item for item in inventory["publication_queue"]}
        self.assertEqual(queue["repo"]["status"], "ready_for_publication")
        self.assertEqual(queue["dirty"]["status"], "blocked_dirty_worktree")
        self.assertTrue(all(item["publication_performed"] is False for item in inventory["publication_queue"]))
        problems = reconciliation.check_inventory(inventory)
        self.assertEqual(problems, [])

    def test_diff_detects_additions_removals_and_changes(self) -> None:
        before = reconciliation.build_inventory([self.root], self.out, hash_files=True)
        (self.repo / "added.txt").write_text("new\n", encoding="utf-8")
        after = reconciliation.build_inventory([self.root], self.out, hash_files=True)
        diff = reconciliation.diff_inventories(before, after)
        self.assertEqual(diff["added_files"], 1)
        self.assertEqual(diff["removed_files"], 0)
        self.assertTrue(diff["ok"])
        (self.repo / "added.txt").unlink()
        (self.repo / "notes.md").write_text("# changed\n", encoding="utf-8")
        after2 = reconciliation.build_inventory([self.root], self.out, hash_files=True)
        diff2 = reconciliation.diff_inventories(after, after2)
        self.assertEqual(diff2["removed_files"], 1)
        self.assertFalse(diff2["ok"])
        self.assertIn("repo/added.txt", diff2["unexplained_removals"])

    def test_write_inventory_and_sums(self) -> None:
        inventory = reconciliation.build_inventory([self.root], self.out, hash_files=True)
        reconciliation.write_inventory(inventory, self.out)
        self.assertTrue((self.out / "v36-inventory.json").exists())
        self.assertTrue((self.out / "v36-inventory.md").exists())
        self.assertTrue((self.out / "SHA256SUMS").exists())
        loaded = reconciliation.load_inventory(self.out / "v36-inventory.json")
        self.assertEqual(loaded["schema"], reconciliation.SCHEMA)
        problems = reconciliation.check_inventory(loaded)
        self.assertEqual(problems, [])

    def test_check_rejects_schema_or_queue_omissions(self) -> None:
        inventory = reconciliation.build_inventory([self.root], self.out, hash_files=False)
        inventory["publication_queue"][0].pop("disposition")
        problems = reconciliation.check_inventory(inventory)
        self.assertTrue(any("without disposition" in item for item in problems))


if __name__ == "__main__":
    unittest.main()