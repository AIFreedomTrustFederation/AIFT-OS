"""MZ-009 hardening regression tests for federation_automation."""
from __future__ import annotations

import os
import subprocess
import tempfile
import unittest
from pathlib import Path
from unittest import mock

from federation_automation import core, fixture_executor, maintenance, reconciliation, service


def _init_git_repo(root: Path, filename: str = "README.md", body: str = "v1\n") -> tuple[str, str]:
    env = {k: v for k, v in os.environ.items() if not k.startswith("GIT_")}
    def git(*args: str) -> str:
        return subprocess.run(
            ["git", "-C", str(root), *args],
            check=True, capture_output=True, text=True, env=env,
        ).stdout.strip()
    git("init", "-b", "main")
    git("config", "user.email", "test@example.com")
    git("config", "user.name", "Test")
    (root / filename).write_text(body, encoding="utf-8")
    git("add", filename)
    git("commit", "-m", "initial")
    c1 = git("rev-parse", "HEAD")
    (root / filename).write_text(body + "v2\n", encoding="utf-8")
    git("add", filename)
    git("commit", "-m", "second")
    c2 = git("rev-parse", "HEAD")
    return c1, c2


class ZenithMZ009HardeningTests(unittest.TestCase):
    def test_git_replacement_refs_are_ignored(self):
        with tempfile.TemporaryDirectory() as tmp:
            repo_dir = Path(tmp) / "repo"
            repo_dir.mkdir()
            c1, c2 = _init_git_repo(repo_dir)
            # Replace c2's commit object with c1 via refs/replace/*
            subprocess.run(
                ["git", "-C", str(repo_dir), "replace", c2, c1],
                check=True, capture_output=True, text=True,
            )
            c1_tree = subprocess.run(
                ["git", "--no-replace-objects", "-C", str(repo_dir), "rev-parse", f"{c1}^{{tree}}"],
                check=True, capture_output=True, text=True,
            ).stdout.strip()
            c2_tree = subprocess.run(
                ["git", "--no-replace-objects", "-C", str(repo_dir), "rev-parse", f"{c2}^{{tree}}"],
                check=True, capture_output=True, text=True,
            ).stdout.strip()
            self.assertNotEqual(c1_tree, c2_tree)

            # Without --no-replace-objects, git rev-parse HEAD^{tree} would return c1_tree.
            self.assertEqual(maintenance._git(repo_dir, "rev-parse", "HEAD^{tree}"), c2_tree)
            self.assertEqual(reconciliation._git(repo_dir, "rev-parse", "HEAD^{tree}"), c2_tree)
            self.assertEqual(
                fixture_executor._git(repo_dir, "rev-parse", "HEAD^{tree}").stdout.strip(),
                c2_tree,
            )

    def test_ambient_git_env_is_isolated(self):
        with tempfile.TemporaryDirectory() as tmp:
            target = Path(tmp) / "target"
            decoy = Path(tmp) / "decoy"
            target.mkdir()
            decoy.mkdir()
            _, target_head = _init_git_repo(target, "target.txt", "target\n")
            _, decoy_head = _init_git_repo(decoy, "decoy.txt", "decoy\n")
            self.assertNotEqual(target_head, decoy_head)

            poison = {
                "GIT_DIR": str(decoy / ".git"),
                "GIT_WORK_TREE": str(decoy),
                "GIT_INDEX_FILE": str(decoy / ".git" / "index"),
            }
            with mock.patch.dict(os.environ, poison, clear=False):
                self.assertEqual(maintenance._git(target, "rev-parse", "HEAD"), target_head)
                self.assertEqual(reconciliation._git(target, "rev-parse", "HEAD"), target_head)
                self.assertEqual(
                    fixture_executor._git(target, "rev-parse", "HEAD").stdout.strip(),
                    target_head,
                )

    def test_validated_manifest_returns_isolated_snapshot(self):
        manifest = {
            "schema": maintenance.SCHEMA,
            "kind": "update",
            "repository": "AIFreedomTrustFederation/AIFT-OS",
            "base_commit": "a" * 40,
            "candidate_commit": "b" * 40,
            "candidate_tree": "c" * 40,
            "source_digest": "d" * 64,
            "dependency_digest": "e" * 64,
            "health_evidence_sha256": "1" * 64,
            "test_evidence_sha256": "2" * 64,
            "dependencies": ["go.mod", "go.sum"],
            "rollback_to": {
                "commit": "a" * 40,
                "tree": "f" * 40,
                "source_digest": "3" * 64,
            },
            "created": 1000.0,
            "expires": 2000.0,
        }
        snapshot = maintenance._validate_manifest(manifest)
        # Mutate caller's original dict and nested containers after validation
        manifest["candidate_commit"] = "0" * 40
        manifest["dependencies"].append("tampered.txt")
        manifest["rollback_to"]["commit"] = "9" * 40

        self.assertEqual(snapshot["candidate_commit"], "b" * 40)
        self.assertEqual(snapshot["dependencies"], ["go.mod", "go.sum"])
        self.assertEqual(snapshot["rollback_to"]["commit"], "a" * 40)

    def test_corrupted_queue_records_do_not_block_unrelated_admission(self):
        with tempfile.TemporaryDirectory() as tmp:
            db_path = Path(tmp) / "jobs.db"
            queue = core.Queue(str(db_path), clock=lambda: 1_700_000_000.0)
            try:
                # Inject corrupt JSON and non-object JSON rows into jobs table
                with queue.db:
                    queue.db.execute(
                        "INSERT INTO jobs(id,kind,payload,state,due,updated) VALUES(?,?,?,?,?,?)",
                        ("corrupt-doc", "doc_format", "{not-json", "queued", 1.0, 1.0),
                    )
                    queue.db.execute(
                        "INSERT INTO jobs(id,kind,payload,state,due,updated) VALUES(?,?,?,?,?,?)",
                        ("periodic:corrupt", "audit", "[1,2,3]", "queued", 1.0, 1.0),
                    )
                    queue.db.execute(
                        "INSERT INTO jobs(id,kind,payload,state,due,updated) VALUES(?,?,?,?,?,?)",
                        ("graph-corrupt", "audit", "{bad", "queued", 1.0, 1.0),
                    )

                self.assertTrue(
                    queue.enqueue(
                        "doc-ok-1",
                        "doc_format",
                        {"repo": "AIFreedomTrustFederation/AIFT-OS", "path": "docs/README.md"},
                    )
                )
                self.assertTrue(
                    queue.enqueue(
                        "periodic:2026-12-28:AIFT-OS",
                        "audit",
                        {"repo": "AIFreedomTrustFederation/AIFT-OS"},
                    )
                )
                obs = {
                    "producer": "AIFT-OS",
                    "repositories": ["AIFT-OS", "VPS"],
                    "unverifiedRepositories": [],
                    "coverage": "local workspace declarations only",
                    "executionAuthorized": False,
                    "canonicalOwnerVerified": False,
                }
                res = service.enqueue_graph_audits(queue, obs)
                self.assertEqual(res["selected"], 2)
                self.assertEqual(res["admitted"], 1)  # AIFT-OS coalesced, VPS admitted
                self.assertEqual(res["coalesced"], 1)
            finally:
                queue.db.close()

    def test_advisory_batch_exceeding_queue_limit_performs_zero_mutations(self):
        with tempfile.TemporaryDirectory() as tmp:
            db_path = Path(tmp) / "jobs.db"
            queue = core.Queue(str(db_path), clock=lambda: 1_700_000_000.0)
            try:
                # Pre-fill 299 active jobs so a 2-repo advisory batch exceeds the 300-job cap
                with queue.db:
                    for i in range(299):
                        queue.db.execute(
                            "INSERT INTO jobs(id,kind,payload,state,due,updated) VALUES(?,?,?,?,?,?)",
                            (f"fill-{i}", "audit", '{"repo":"AIFreedomTrustFederation/Other","pr_number":1}', "queued", 1.0, 1.0),
                        )
                before_jobs = queue.db.execute("SELECT COUNT(*) FROM jobs").fetchone()[0]
                before_audit = queue.db.execute("SELECT COUNT(*) FROM audit").fetchone()[0]

                obs = {
                    "producer": "AIFT-OS",
                    "repositories": ["AIFT-OS", "VPS"],
                    "unverifiedRepositories": [],
                    "coverage": "local workspace declarations only",
                    "executionAuthorized": False,
                    "canonicalOwnerVerified": False,
                }
                with self.assertRaises(core.Blocked):
                    service.enqueue_graph_audits(queue, obs)

                after_jobs = queue.db.execute("SELECT COUNT(*) FROM jobs").fetchone()[0]
                after_audit = queue.db.execute("SELECT COUNT(*) FROM audit").fetchone()[0]
                self.assertEqual(after_jobs, before_jobs)
                self.assertEqual(after_audit, before_audit)
            finally:
                queue.db.close()


if __name__ == "__main__":
    unittest.main()
