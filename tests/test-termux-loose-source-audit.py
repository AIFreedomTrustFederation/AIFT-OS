"""Offline loose-source audit regressions, using only temporary Git objects."""
import contextlib
import importlib.util
import io
import json
import subprocess
import tempfile
import unittest
from pathlib import Path
from unittest.mock import patch

spec = importlib.util.spec_from_file_location(
    "aift_sync", Path(__file__).resolve().parents[1] / "scripts/aift-sync.py")
sync = importlib.util.module_from_spec(spec)
spec.loader.exec_module(sync)


class LoosePlanTests(unittest.TestCase):
    def setUp(self):
        self.tmp = tempfile.TemporaryDirectory()
        self.addCleanup(self.tmp.cleanup)
        self.home = Path(self.tmp.name)
        self.root = self.home / "repos"
        self.repo = self.root / "Example"
        self.repo.mkdir(parents=True)
        self.git("init", "-q")
        self.git("config", "user.name", "Fixture")
        self.git("config", "user.email", "fixture@example.invalid")
        self.git("config", "commit.gpgsign", "false")
        self.git("remote", "add", "origin", "https://github.com/AIFreedomTrustFederation/Example.git")
        (self.repo / "canonical.sh").write_text("#!/bin/sh\nprintf 'fixture\\n'\n")
        self.git("add", "canonical.sh")
        self.git("commit", "-qm", "fixture")
        self.git("update-ref", "refs/remotes/origin/main", "HEAD")
        self.git("symbolic-ref", "refs/remotes/origin/HEAD", "refs/remotes/origin/main")
        (self.home / "loose.sh").write_bytes((self.repo / "canonical.sh").read_bytes())
        (self.home / "aift-tools").mkdir()
        (self.home / "aift-tools" / "duplicate.sh").write_bytes((self.home / "loose.sh").read_bytes())
        (self.home / "unknown.sh").write_text("#!/bin/sh\necho unique\n")
        (self.home / "large.sh").write_bytes(b"a" * (sync.FILE_LIMIT + 1))
        (self.home / "linked.sh").symlink_to(self.home / "loose.sh")

    def git(self, *args):
        return subprocess.check_output(["git", "-C", str(self.repo), *args])

    def audit(self):
        output = io.StringIO()
        with patch.object(Path, "home", return_value=self.home), contextlib.redirect_stdout(output):
            self.assertEqual(sync.loose_plan(self.root), 0)
        return json.loads(output.getvalue())

    def test_cached_matches_and_duplicate_groups(self):
        data = self.audit()
        found = {item["path"]: item for item in data["candidates"]}
        self.assertEqual(found["loose.sh"]["status"], "CACHED_GIT_MATCH")
        self.assertEqual(found["loose.sh"]["matches"][0]["path"], "canonical.sh")
        self.assertEqual(found["loose.sh"]["same_loose_content"], ["aift-tools/duplicate.sh"])
        self.assertEqual(found["unknown.sh"]["status"], "OWNERSHIP_REVIEW")
        self.assertNotIn("linked.sh", found)
        self.assertIn("large.sh", [item["path"] for item in data["held"]])
        self.assertFalse(data["remote_verified"])
        self.assertFalse(data["files_deleted"])
        self.assertEqual(data["uploads"], 0)
        self.assertTrue((self.home / "loose.sh").is_file())

    def test_partial_clone_held_without_fetch(self):
        self.git("config", "remote.origin.promisor", "true")
        data = self.audit()
        self.assertEqual(data["repos_scanned"], [])
        self.assertEqual(data["repos_skipped"][0]["repo"], "Example")
        self.assertTrue(all(not x["matches"] for x in data["candidates"]))


if __name__ == "__main__":
    unittest.main()
