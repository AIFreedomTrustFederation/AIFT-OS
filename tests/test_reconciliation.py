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


    def test_linked_worktree_as_only_root(self) -> None:
        inv = reconciliation.build_inventory([self.worktree], self.out)
        self.assertEqual(inv["counts"]["git_repositories"], 1)
        self.assertEqual(len(inv["publication_queue"]), 1)
        self.assertEqual(inv["repositories"][0]["checkout_path"], str(self.worktree))
        self.assertEqual(reconciliation.check_inventory(inv), [])

    def test_dirty_linked_worktree_blocks_repository(self) -> None:
        (self.worktree / "dirty.txt").write_text("dirty")
        inv = reconciliation.build_inventory([self.repo], self.out)
        repo = inv["repositories"][0]
        self.assertGreater(repo["dirty_entries"], 0)
        wt = next(w for w in repo["worktrees"] if w["path"] == str(self.worktree))
        self.assertEqual(wt["untracked_files"], 1)
        self.assertEqual(inv["publication_queue"][0]["status"], "blocked_dirty_worktree")

    def test_submodule_and_nested_repository_discovery(self) -> None:
        source = self.root / "sub-source"
        source.mkdir()
        _git(source, "init", "-b", "main")
        _git(source, "config", "user.email", "test@example.com")
        _git(source, "config", "user.name", "AIFT Test")
        (source / "base.txt").write_text("sub")
        _git(source, "add", ".")
        _git(source, "commit", "-m", "base")
        _git(self.repo, "-c", "protocol.file.allow=always", "submodule", "add",
             str(source), "vendor/sub")
        _git(self.repo, "commit", "-am", "submodule")
        sub = self.repo / "vendor/sub"
        (sub / "dirty.txt").write_text("dirty")
        nested = self.repo / "nested"
        _git(self.repo, "clone", str(source), str(nested))
        inv = reconciliation.build_inventory([self.repo], self.out)
        self.assertEqual(inv["counts"]["git_repositories"], 3)
        subrepo = next(r for r in inv["repositories"] if r["checkout_path"] == str(sub))
        self.assertEqual(subrepo["untracked_files"], 1)
        self.assertTrue(subrepo["inspection_ok"])
        self.assertEqual(subrepo["worktrees"][0]["path"], str(sub))
        q = next(q for q in inv["publication_queue"] if q["repository_id"] == subrepo["repository_id"])
        self.assertEqual(q["status"], "blocked_dirty_worktree")
        marker = next(f for f in inv["files"] if f["path"] == "vendor/sub/.git")
        self.assertEqual(marker["classification"], "repository_metadata")
        self.assertEqual(reconciliation.check_inventory(inv), [])

    def test_same_root_basename_and_relative_paths_remain_distinct(self) -> None:
        roots = [self.root / p / "same" for p in ("one", "two")]
        for root in roots:
            root.mkdir(parents=True)
            _git(self.repo, "clone", str(self.repo), str(root / "repo"))
        before = reconciliation.build_inventory(roots, self.out, hash_files=True)
        self.assertEqual(before["counts"]["git_repositories"], 2)
        self.assertEqual(len(before["publication_queue"]), 2)
        self.assertEqual(reconciliation.check_inventory(before), [])
        (roots[1] / "repo/base.txt").unlink()
        after = reconciliation.build_inventory(roots, self.out, hash_files=True)
        self.assertEqual(reconciliation.diff_inventories(before, after)["removed_files"], 1)

    def test_overlapping_roots_do_not_duplicate_files_or_repositories(self) -> None:
        inv = reconciliation.build_inventory([self.repo, self.root, self.root], self.out)
        self.assertEqual(inv["counts"]["git_repositories"], 2)
        self.assertEqual(len({f["file_id"] for f in inv["files"]}), len(inv["files"]))
        self.assertEqual(reconciliation.check_inventory(inv), [])

    def test_invalid_marker_and_missing_root_fail_validation(self) -> None:
        broken = self.root / "broken"
        broken.mkdir()
        (broken / ".git").write_text("gitdir: nowhere")
        inv = reconciliation.build_inventory([broken, self.root / "missing"], self.out)
        self.assertTrue(reconciliation.check_inventory(inv))
        self.assertTrue(inv["scan_errors"])

    def test_queue_omission_and_empty_inventory_rejected(self) -> None:
        inv = reconciliation.build_inventory([self.repo], self.out)
        inv["publication_queue"].clear()
        self.assertTrue(reconciliation.check_inventory(inv))
        empty = self.root / "empty"
        empty.mkdir()
        self.assertTrue(reconciliation.check_inventory(
            reconciliation.build_inventory([empty], self.out)))

    def test_status_failure_never_reports_clean(self) -> None:
        from unittest.mock import patch
        original = reconciliation._git
        def fail_status(repo, *args):
            return None if args[0] == "status" else original(repo, *args)
        with patch.object(reconciliation, "_git", side_effect=fail_status):
            inv = reconciliation.build_inventory([self.repo], self.out)
        self.assertEqual(inv["publication_queue"][0]["status"], "blocked_inspection_incomplete")
        self.assertTrue(reconciliation.check_inventory(inv))

    def test_staged_worktree_entries(self) -> None:
        (self.worktree / "staged.txt").write_text("stage")
        _git(self.worktree, "add", "staged.txt")
        inv = reconciliation.build_inventory([self.repo], self.out)
        wt = next(w for w in inv["worktrees"] if w["path"] == str(self.worktree))
        self.assertEqual(wt["staged_entries"], 1)
        self.assertEqual(inv["publication_queue"][0]["status"], "blocked_dirty_worktree")

    def test_walk_failure_is_explicit(self) -> None:
        from unittest.mock import patch
        original = reconciliation.os.walk
        def failing_walk(root, *args, **kwargs):
            kwargs["onerror"](PermissionError(13, "denied", str(root / "inaccessible")))
            yield from original(root, *args, **kwargs)
        with patch.object(reconciliation.os, "walk", side_effect=failing_walk):
            inv = reconciliation.build_inventory([self.repo], self.out)
        self.assertTrue(any("inaccessible" in e for e in reconciliation.check_inventory(inv)))

    def test_secret_inside_test_directory_is_never_hashed(self) -> None:
        secret = self.repo / "tests" / "credentials" / "fixture.txt"
        secret.parent.mkdir(parents=True)
        secret.write_text("not for hashing")
        inv = reconciliation.build_inventory([self.repo], self.out, hash_files=True)
        record = next(f for f in inv["files"] if f["path"] == "tests/credentials/fixture.txt")
        self.assertEqual(record["classification"], "secure_dependency")
        self.assertIsNone(record["sha256"])

    def test_incomplete_worktree_coverage_detected(self) -> None:
        inv = reconciliation.build_inventory([self.root], self.out)
        repo = next(r for r in inv["repositories"] if r["path_label"] == "repo")
        repo["worktrees"] = [w for w in repo["worktrees"] if w["path"] != str(self.worktree)]
        self.assertTrue(any("coverage incomplete" in p for p in reconciliation.check_inventory(inv)))


if __name__ == "__main__":
    unittest.main()

