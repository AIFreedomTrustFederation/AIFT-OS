"""Offline tests for the controlled update, preflight, rollback and recovery state machine."""
from __future__ import annotations

import json
import multiprocessing as mp
import os
import shutil
import subprocess
import tempfile
import time
import unittest
from pathlib import Path
from unittest import mock

from federation_automation import maintenance


def _run_transition(
    kind: str,
    state_dir: str,
    manifest: dict | None,
    source_root: str | None,
    barrier,
    out_queue,
) -> None:
    """Run one state transition after a cross-process start barrier."""
    try:
        barrier.wait(timeout=30)
    except Exception as exc:  # pragma: no cover - only on a broken barrier
        out_queue.put(("error", kind, "barrier", repr(exc)))
        return
    try:
        if kind == "activate":
            result = maintenance.activate(state_dir)
        elif kind == "prepare":
            if manifest is None or source_root is None:
                raise ValueError("prepare requires manifest and source_root")
            result = maintenance.prepare(state_dir, manifest, source_root)
        else:
            raise ValueError(f"unknown transition: {kind}")
        out_queue.put(("ok", kind, result))
    except Exception as exc:
        out_queue.put(("error", kind, type(exc).__name__, str(exc)))


class MaintenanceUpdateTests(unittest.TestCase):
    def setUp(self) -> None:
        self.tmp = tempfile.TemporaryDirectory()
        self.root = Path(self.tmp.name)
        self.repo = self.root / "repo"
        self.repo.mkdir()
        self._git("init", "-b", "main")
        self._git("config", "user.email", "test@example.com")
        self._git("config", "user.name", "AIFT Test")
        (self.repo / "base.txt").write_text("base\n", encoding="utf-8")
        (self.repo / "requirements.txt").write_text("requests==2.32.0\n", encoding="utf-8")
        self._git("add", ".")
        self._git("commit", "-m", "base")
        self.base_commit = self._git("rev-parse", "HEAD")
        self.base_tree = self._git("rev-parse", "HEAD^{tree}")

        self.candidate = self.root / "candidate"
        self._git("-C", self.repo, "worktree", "add", "-b", "candidate", str(self.candidate))
        (self.candidate / "feature.txt").write_text("feature\n", encoding="utf-8")
        (self.candidate / "requirements.txt").write_text("requests==2.32.1\n", encoding="utf-8")
        self._git("-C", self.candidate, "add", ".")
        self._git("-C", self.candidate, "commit", "-m", "candidate")
        self.candidate_commit = self._git("-C", self.candidate, "rev-parse", "HEAD")
        self.candidate_tree = self._git("-C", self.candidate, "rev-parse", "HEAD^{tree}")
        self.state = self.root / "state"

    def tearDown(self) -> None:
        self.tmp.cleanup()

    def _git(self, *args: str) -> str:
        return subprocess.run(["git", *args], cwd=str(self.repo), check=True,
                             capture_output=True, text=True).stdout.strip()

    def _rollback(self, commit: str, tree: str, source: str) -> dict:
        return {"commit": commit, "tree": tree, "source_digest": source}

    def _add_candidate(self, branch: str, parent: str, filename: str, content: str):
        target = self.root / branch
        self._git("-C", str(self.repo), "worktree", "add", "-b", branch, str(target), parent)
        (target / filename).write_text(content, encoding="utf-8")
        self._git("-C", str(target), "add", ".")
        self._git("-C", str(target), "commit", "-m", branch)
        commit = self._git("-C", str(target), "rev-parse", "HEAD")
        tree = self._git("-C", str(target), "rev-parse", "HEAD^{tree}")
        return target, commit, tree

    def _failed_marker(self, commit: str) -> Path:
        return self.state / "failed" / f"{commit}.json"

    def _manifest(self, kind: str, commit: str, tree: str, source_root: Path,
                  rollback: dict, health: dict, tests: dict,
                  dependencies: tuple[str, ...] = ("requirements.txt",),
                  created: float | None = None, expires: float | None = None) -> dict:
        now = time.time()
        return {
            "schema": maintenance.SCHEMA,
            "kind": kind,
            "repository": "AIFreedomTrustFederation/AIFT-OS",
            "base_commit": self.base_commit,
            "candidate_commit": commit,
            "candidate_tree": tree,
            "source_digest": maintenance.source_digest(source_root),
            "dependency_digest": maintenance.dependency_digest(source_root, dependencies),
            "dependencies": list(dependencies),
            "health_evidence_sha256": maintenance._sha(maintenance._canonical(health)),
            "test_evidence_sha256": maintenance._sha(maintenance._canonical(tests)),
            "rollback_to": rollback,
            "created": now if created is None else created,
            "expires": now + 300 if expires is None else expires,
        }

    def _evidence(self, commit: str, tree: str, failures: int = 0) -> tuple[dict, dict]:
        return (
            {"status": "pass", "head": commit, "tree": tree, "checks": 2, "failures": 0},
            {"status": "pass", "head": commit, "tree": tree, "ran": 2, "failures": failures},
        )

    def _run_concurrent(self, specs: list[tuple[str, dict | None, str | None]]) -> list[tuple]:
        ctx = mp.get_context("fork")
        barrier = ctx.Barrier(len(specs))
        out = ctx.Queue()
        processes = [
            ctx.Process(
                target=_run_transition,
                args=(kind, str(self.state), manifest, source_root, barrier, out),
            )
            for kind, manifest, source_root in specs
        ]
        try:
            for process in processes:
                process.start()
            results = [out.get(timeout=30) for _ in specs]
        finally:
            for process in processes:
                process.join(timeout=30)
                if process.is_alive():
                    process.terminate()
            out.close()
        return results

    def _initialize_baseline(self) -> None:
        health, tests = self._evidence(self.base_commit, self.base_tree)
        baseline = self._manifest(
            "baseline", self.base_commit, self.base_tree, self.repo,
            self._rollback(self.base_commit, self.base_tree,
                           maintenance.source_digest(self.repo)),
            health, tests,
        )
        maintenance.initialize(self.state, baseline, self.repo)

    def test_initialize_preflight_activate_rollback(self) -> None:
        base_health, base_tests = self._evidence(self.base_commit, self.base_tree)
        baseline = self._manifest(
            "baseline", self.base_commit, self.base_tree, self.repo,
            self._rollback(self.base_commit, self.base_tree, maintenance.source_digest(self.repo)),
            base_health, base_tests,
        )
        maintenance.initialize(self.state, baseline, self.repo)
        self.assertEqual(maintenance.status(self.state)["current.json"]["candidate_commit"], self.base_commit)

        candidate_health, candidate_tests = self._evidence(self.candidate_commit, self.candidate_tree)
        update = self._manifest(
            "update", self.candidate_commit, self.candidate_tree, self.candidate,
            baseline["rollback_to"], candidate_health, candidate_tests,
        )
        prepared = maintenance.prepare(self.state, update, self.candidate)
        self.assertEqual(prepared["status"], "staged")
        self.assertEqual(maintenance.status(self.state)["current.json"]["candidate_commit"], self.base_commit)

        preflight = maintenance.preflight(self.state, candidate_health, candidate_tests)
        self.assertEqual(preflight["status"], "preflight_ok")
        activated = maintenance.activate(self.state)
        self.assertEqual(activated["status"], "activated")
        current = maintenance.status(self.state)["current.json"]
        self.assertEqual(current["candidate_commit"], self.candidate_commit)
        self.assertEqual(current["state"], "active")

        rolled = maintenance.rollback(self.state, "simulated post-activation failure")
        self.assertEqual(rolled["status"], "rolled_back")
        current = maintenance.status(self.state)["current.json"]
        self.assertEqual(current["candidate_commit"], self.base_commit)
        self.assertEqual(current["rolled_back_from"], self.candidate_commit)
        self.assertTrue(self._failed_marker(self.candidate_commit).exists())
        self.assertTrue((self.state / "releases" / self.candidate_commit / "feature.txt").exists())

    def test_second_update_after_activation_reconcile(self) -> None:
        baseline = self._manifest(
            "baseline", self.base_commit, self.base_tree, self.repo,
            self._rollback(self.base_commit, self.base_tree, maintenance.source_digest(self.repo)),
            *self._evidence(self.base_commit, self.base_tree),
        )
        maintenance.initialize(self.state, baseline, self.repo)

        health, tests = self._evidence(self.candidate_commit, self.candidate_tree)
        update1 = self._manifest(
            "update", self.candidate_commit, self.candidate_tree, self.candidate,
            baseline["rollback_to"], health, tests,
        )
        maintenance.prepare(self.state, update1, self.candidate)
        maintenance.preflight(self.state, health, tests)
        maintenance.activate(self.state)

        # A completed activation must leave no staged record behind.
        reconciled = maintenance.reconcile(self.state)
        self.assertEqual(reconciled["status"], "no_staged_update")
        self.assertNotIn("staged.json", maintenance.status(self.state))

        c2_root, c2, c2_tree = self._add_candidate(
            "candidate2", self.candidate_commit, "feature2.txt", "feature2\n",
        )
        health2, tests2 = self._evidence(c2, c2_tree)
        update2 = self._manifest(
            "update", c2, c2_tree, c2_root,
            self._rollback(self.candidate_commit, self.candidate_tree, maintenance.source_digest(self.candidate)),
            health2, tests2,
        )
        prepared = maintenance.prepare(self.state, update2, c2_root)
        self.assertEqual(prepared["status"], "staged")
        maintenance.preflight(self.state, health2, tests2)
        maintenance.activate(self.state)
        current = maintenance.status(self.state)["current.json"]
        self.assertEqual(current["candidate_commit"], c2)
        history = maintenance.status(self.state)["history.json"]
        self.assertEqual([item["candidate_commit"] for item in history],
                         [self.base_commit, self.candidate_commit, c2])

    def test_two_generation_rollback_restores_baseline(self) -> None:
        baseline = self._manifest(
            "baseline", self.base_commit, self.base_tree, self.repo,
            self._rollback(self.base_commit, self.base_tree, maintenance.source_digest(self.repo)),
            *self._evidence(self.base_commit, self.base_tree),
        )
        maintenance.initialize(self.state, baseline, self.repo)

        health1, tests1 = self._evidence(self.candidate_commit, self.candidate_tree)
        update1 = self._manifest(
            "update", self.candidate_commit, self.candidate_tree, self.candidate,
            baseline["rollback_to"], health1, tests1,
        )
        maintenance.prepare(self.state, update1, self.candidate)
        maintenance.preflight(self.state, health1, tests1)
        maintenance.activate(self.state)

        c2_root, c2, c2_tree = self._add_candidate(
            "candidate2", self.candidate_commit, "feature2.txt", "feature2\n",
        )
        health2, tests2 = self._evidence(c2, c2_tree)
        update2 = self._manifest(
            "update", c2, c2_tree, c2_root,
            self._rollback(self.candidate_commit, self.candidate_tree, maintenance.source_digest(self.candidate)),
            health2, tests2,
        )
        maintenance.prepare(self.state, update2, c2_root)
        maintenance.preflight(self.state, health2, tests2)
        maintenance.activate(self.state)

        first = maintenance.rollback(self.state, "c2 failed")
        self.assertEqual(first["status"], "rolled_back")
        self.assertEqual(maintenance.status(self.state)["current.json"]["candidate_commit"], self.candidate_commit)
        self.assertFalse(self._failed_marker(self.candidate_commit).exists())

        second = maintenance.rollback(self.state, "c1 also failed")
        self.assertEqual(second["status"], "rolled_back")
        current = maintenance.status(self.state)["current.json"]
        self.assertEqual(current["candidate_commit"], self.base_commit)
        self.assertTrue(self._failed_marker(self.candidate_commit).exists())
        self.assertTrue(self._failed_marker(c2).exists())
        history = maintenance.status(self.state)["history.json"]
        self.assertEqual([item["candidate_commit"] for item in history], [self.base_commit])

        # The restored baseline must accept a fresh update again, and the
        # replayed release must be activatable and roll back a third time.
        prepared = maintenance.prepare(self.state, dict(update1), self.candidate)
        self.assertEqual(prepared["status"], "staged")
        self.assertEqual(prepared["candidate_commit"], self.candidate_commit)
        maintenance.preflight(self.state, health1, tests1)
        maintenance.activate(self.state)
        third = maintenance.rollback(self.state, "replayed c1 failed")
        self.assertEqual(third["restored_commit"], self.base_commit)
        self.assertEqual(
            [item["candidate_commit"] for item in maintenance.status(self.state)["history.json"]],
            [self.base_commit],
        )

    def test_missing_last_known_good_writes_emergency(self) -> None:
        baseline = self._manifest(
            "baseline", self.base_commit, self.base_tree, self.repo,
            self._rollback(self.base_commit, self.base_tree, maintenance.source_digest(self.repo)),
            *self._evidence(self.base_commit, self.base_tree),
        )
        maintenance.initialize(self.state, baseline, self.repo)
        health, tests = self._evidence(self.candidate_commit, self.candidate_tree)
        update = self._manifest(
            "update", self.candidate_commit, self.candidate_tree, self.candidate,
            baseline["rollback_to"], health, tests,
        )
        maintenance.prepare(self.state, update, self.candidate)
        maintenance.preflight(self.state, health, tests)
        maintenance.activate(self.state)

        shutil.rmtree(self.state / "releases" / self.base_commit)
        with self.assertRaises(maintenance.MaintenanceError):
            maintenance.rollback(self.state, "baseline release missing")
        emergency = maintenance.status(self.state)["emergency.json"]
        self.assertEqual(emergency["status"], "emergency")
        self.assertEqual(emergency["reason"], "last_known_good_unavailable")
        self.assertEqual(maintenance.status(self.state)["current.json"]["candidate_commit"], self.candidate_commit)

    def test_prepare_rejects_source_digest_mismatch(self) -> None:
        baseline = self._manifest(
            "baseline", self.base_commit, self.base_tree, self.repo,
            self._rollback(self.base_commit, self.base_tree, maintenance.source_digest(self.repo)),
            *self._evidence(self.base_commit, self.base_tree),
        )
        maintenance.initialize(self.state, baseline, self.repo)
        health, tests = self._evidence(self.candidate_commit, self.candidate_tree)
        update = self._manifest(
            "update", self.candidate_commit, self.candidate_tree, self.candidate,
            baseline["rollback_to"], health, tests,
        )
        update["source_digest"] = "0" * 64
        with self.assertRaises(maintenance.MaintenanceError):
            maintenance.prepare(self.state, update, self.candidate)
        self.assertFalse((self.state / "staged.json").exists())
        self.assertEqual(maintenance.status(self.state)["current.json"]["candidate_commit"], self.base_commit)

    def test_prepare_rejects_bad_dependency_digest(self) -> None:
        baseline = self._manifest(
            "baseline", self.base_commit, self.base_tree, self.repo,
            self._rollback(self.base_commit, self.base_tree, maintenance.source_digest(self.repo)),
            *self._evidence(self.base_commit, self.base_tree),
        )
        maintenance.initialize(self.state, baseline, self.repo)
        health, tests = self._evidence(self.candidate_commit, self.candidate_tree)
        update = self._manifest(
            "update", self.candidate_commit, self.candidate_tree, self.candidate,
            baseline["rollback_to"], health, tests,
        )
        update["dependency_digest"] = "0" * 64
        with self.assertRaises(maintenance.MaintenanceError):
            maintenance.prepare(self.state, update, self.candidate)
        self.assertFalse((self.state / "staged.json").exists())

    def test_preflight_rejects_bad_or_tampered_evidence(self) -> None:
        baseline = self._manifest(
            "baseline", self.base_commit, self.base_tree, self.repo,
            self._rollback(self.base_commit, self.base_tree, maintenance.source_digest(self.repo)),
            *self._evidence(self.base_commit, self.base_tree),
        )
        maintenance.initialize(self.state, baseline, self.repo)
        health, tests = self._evidence(self.candidate_commit, self.candidate_tree)
        update = self._manifest(
            "update", self.candidate_commit, self.candidate_tree, self.candidate,
            baseline["rollback_to"], health, tests,
        )
        maintenance.prepare(self.state, update, self.candidate)
        with self.assertRaises(maintenance.MaintenanceError):
            maintenance.preflight(self.state, {**health, "status": "fail"}, tests)
        with self.assertRaises(maintenance.MaintenanceError):
            maintenance.preflight(self.state, {**health, "note": "extra"}, tests)
        with self.assertRaises(maintenance.MaintenanceError):
            maintenance.preflight(self.state, health, {**tests, "ran": 3})
        # The failed evidence attempts must not have marked the update preflight-ok.
        self.assertEqual(maintenance.status(self.state)["staged.json"]["state"], "staged")
        self.assertEqual(maintenance.status(self.state)["current.json"]["candidate_commit"], self.base_commit)

    def test_activate_requires_preflight(self) -> None:
        baseline = self._manifest(
            "baseline", self.base_commit, self.base_tree, self.repo,
            self._rollback(self.base_commit, self.base_tree, maintenance.source_digest(self.repo)),
            *self._evidence(self.base_commit, self.base_tree),
        )
        maintenance.initialize(self.state, baseline, self.repo)
        health, tests = self._evidence(self.candidate_commit, self.candidate_tree)
        update = self._manifest(
            "update", self.candidate_commit, self.candidate_tree, self.candidate,
            baseline["rollback_to"], health, tests,
        )
        maintenance.prepare(self.state, update, self.candidate)
        with self.assertRaises(maintenance.MaintenanceError):
            maintenance.activate(self.state)
        self.assertEqual(maintenance.status(self.state)["current.json"]["candidate_commit"], self.base_commit)

    def test_expired_staged_update_is_not_activated(self) -> None:
        baseline = self._manifest(
            "baseline", self.base_commit, self.base_tree, self.repo,
            self._rollback(self.base_commit, self.base_tree, maintenance.source_digest(self.repo)),
            *self._evidence(self.base_commit, self.base_tree),
        )
        maintenance.initialize(self.state, baseline, self.repo)
        created = time.time()
        health, tests = self._evidence(self.candidate_commit, self.candidate_tree)
        update = self._manifest(
            "update", self.candidate_commit, self.candidate_tree, self.candidate,
            baseline["rollback_to"], health, tests, created=created, expires=created + 30,
        )
        maintenance.prepare(self.state, update, self.candidate)
        result = maintenance.reconcile(self.state, now=created + 31)
        self.assertEqual(result["status"], "no_activation")
        self.assertEqual(result["state"], "expired")
        current = maintenance.status(self.state)["current.json"]
        self.assertEqual(current["candidate_commit"], self.base_commit)
        self.assertNotIn("staged.json", maintenance.status(self.state))
        # A terminal staged record must not block the next update.
        fresh = dict(update)
        fresh["expires"] = time.time() + 300
        prepared = maintenance.prepare(self.state, fresh, self.candidate)
        self.assertEqual(prepared["status"], "staged")

    def test_rollback_history_crash_ahead_restores_previous(self) -> None:
        # Simulate the crash window after rollback wrote current.json but
        # before history.json: current=c1, history=[base,c1,c2]. The next
        # rollback must truncate the ahead history and restore base, not c2.
        baseline = self._manifest(
            "baseline", self.base_commit, self.base_tree, self.repo,
            self._rollback(self.base_commit, self.base_tree, maintenance.source_digest(self.repo)),
            *self._evidence(self.base_commit, self.base_tree),
        )
        maintenance.initialize(self.state, baseline, self.repo)
        health1, tests1 = self._evidence(self.candidate_commit, self.candidate_tree)
        update1 = self._manifest(
            "update", self.candidate_commit, self.candidate_tree, self.candidate,
            baseline["rollback_to"], health1, tests1,
        )
        maintenance.prepare(self.state, update1, self.candidate)
        maintenance.preflight(self.state, health1, tests1)
        maintenance.activate(self.state)
        c2_root, c2, c2_tree = self._add_candidate(
            "candidate2", self.candidate_commit, "feature2.txt", "feature2\n",
        )
        health2, tests2 = self._evidence(c2, c2_tree)
        update2 = self._manifest(
            "update", c2, c2_tree, c2_root,
            self._rollback(self.candidate_commit, self.candidate_tree, maintenance.source_digest(self.candidate)),
            health2, tests2,
        )
        maintenance.prepare(self.state, update2, c2_root)
        maintenance.preflight(self.state, health2, tests2)
        maintenance.activate(self.state)

        original_write = maintenance._write_json
        failed = {"history": False}

        def fail_history(path, value):
            if Path(path).name == "history.json" and not failed["history"]:
                failed["history"] = True
                raise OSError("injected crash before history write")
            return original_write(path, value)

        with mock.patch.object(maintenance, "_write_json", side_effect=fail_history):
            with self.assertRaises(OSError):
                maintenance.rollback(self.state, "c2 failed")

        current = maintenance.status(self.state)["current.json"]
        self.assertEqual(current["candidate_commit"], self.candidate_commit)
        self.assertEqual(
            [item["candidate_commit"] for item in maintenance.status(self.state)["history.json"]],
            [self.base_commit, self.candidate_commit, c2],
        )

        second = maintenance.rollback(self.state, "c1 also failed")
        self.assertEqual(second["restored_commit"], self.base_commit)
        self.assertEqual(
            [item["candidate_commit"] for item in maintenance.status(self.state)["history.json"]],
            [self.base_commit],
        )

    def test_empty_history_falls_back_to_previous(self) -> None:
        baseline = self._manifest(
            "baseline", self.base_commit, self.base_tree, self.repo,
            self._rollback(self.base_commit, self.base_tree, maintenance.source_digest(self.repo)),
            *self._evidence(self.base_commit, self.base_tree),
        )
        maintenance.initialize(self.state, baseline, self.repo)
        health, tests = self._evidence(self.candidate_commit, self.candidate_tree)
        update = self._manifest(
            "update", self.candidate_commit, self.candidate_tree, self.candidate,
            baseline["rollback_to"], health, tests,
        )
        maintenance.prepare(self.state, update, self.candidate)
        maintenance.preflight(self.state, health, tests)
        maintenance.activate(self.state)

        (self.state / "history.json").write_text("[]\n", encoding="utf-8")
        result = maintenance.rollback(self.state, "legacy empty history")
        self.assertEqual(result["restored_commit"], self.base_commit)
        self.assertNotIn("emergency.json", maintenance.status(self.state))
        self.assertEqual(maintenance.status(self.state)["current.json"]["candidate_commit"], self.base_commit)

    def _plant_active_staged(self) -> None:
        current = maintenance.status(self.state)["current.json"]
        staged = dict(current)
        staged["state"] = "preflight_ok"
        staged["attempts"] = 0
        (self.state / "staged.json").write_text(json.dumps(staged), encoding="utf-8")

    def test_reconcile_active_staged_finalizes_current(self) -> None:
        baseline = self._manifest(
            "baseline", self.base_commit, self.base_tree, self.repo,
            self._rollback(self.base_commit, self.base_tree, maintenance.source_digest(self.repo)),
            *self._evidence(self.base_commit, self.base_tree),
        )
        maintenance.initialize(self.state, baseline, self.repo)
        health, tests = self._evidence(self.candidate_commit, self.candidate_tree)
        update = self._manifest(
            "update", self.candidate_commit, self.candidate_tree, self.candidate,
            baseline["rollback_to"], health, tests,
        )
        maintenance.prepare(self.state, update, self.candidate)
        maintenance.preflight(self.state, health, tests)
        maintenance.activate(self.state)
        self._plant_active_staged()

        result = maintenance.reconcile(self.state)
        self.assertEqual(result["status"], "reconciled_active")
        self.assertEqual(maintenance.status(self.state)["current.json"]["candidate_commit"], self.candidate_commit)
        self.assertNotIn("staged.json", maintenance.status(self.state))

    def test_reconcile_active_staged_tamper_rolls_back(self) -> None:
        baseline = self._manifest(
            "baseline", self.base_commit, self.base_tree, self.repo,
            self._rollback(self.base_commit, self.base_tree, maintenance.source_digest(self.repo)),
            *self._evidence(self.base_commit, self.base_tree),
        )
        maintenance.initialize(self.state, baseline, self.repo)
        health, tests = self._evidence(self.candidate_commit, self.candidate_tree)
        update = self._manifest(
            "update", self.candidate_commit, self.candidate_tree, self.candidate,
            baseline["rollback_to"], health, tests,
        )
        maintenance.prepare(self.state, update, self.candidate)
        maintenance.preflight(self.state, health, tests)
        maintenance.activate(self.state)
        self._plant_active_staged()
        release = self.state / "releases" / self.candidate_commit / "feature.txt"
        release.write_text("tampered\n", encoding="utf-8")

        result = maintenance.reconcile(self.state)
        self.assertEqual(result["status"], "rolled_back")
        self.assertEqual(maintenance.status(self.state)["current.json"]["candidate_commit"], self.base_commit)
        self.assertFalse((self.state / "staged.json").exists())
        self.assertTrue(self._failed_marker(self.candidate_commit).exists())

    def test_tampered_active_release_triggers_rollback(self) -> None:
        baseline = self._manifest(
            "baseline", self.base_commit, self.base_tree, self.repo,
            self._rollback(self.base_commit, self.base_tree, maintenance.source_digest(self.repo)),
            *self._evidence(self.base_commit, self.base_tree),
        )
        maintenance.initialize(self.state, baseline, self.repo)
        health, tests = self._evidence(self.candidate_commit, self.candidate_tree)
        update = self._manifest(
            "update", self.candidate_commit, self.candidate_tree, self.candidate,
            baseline["rollback_to"], health, tests,
        )
        maintenance.prepare(self.state, update, self.candidate)
        maintenance.preflight(self.state, health, tests)
        maintenance.activate(self.state)
        release = self.state / "releases" / self.candidate_commit / "feature.txt"
        self.assertEqual(release.read_text(encoding="utf-8"), "feature\n")
        release.write_text("tampered\n", encoding="utf-8")
        result = maintenance.rollback(self.state, "tampered active release")
        self.assertEqual(result["status"], "rolled_back")
        self.assertEqual(maintenance.status(self.state)["current.json"]["candidate_commit"], self.base_commit)
        self.assertTrue(self._failed_marker(self.candidate_commit).exists())

    def test_rollback_without_previous_is_emergency(self) -> None:
        baseline = self._manifest(
            "baseline", self.base_commit, self.base_tree, self.repo,
            self._rollback(self.base_commit, self.base_tree, maintenance.source_digest(self.repo)),
            *self._evidence(self.base_commit, self.base_tree),
        )
        maintenance.initialize(self.state, baseline, self.repo)
        with self.assertRaises(maintenance.MaintenanceError):
            maintenance.rollback(self.state, "no previous release")
        emergency = maintenance.status(self.state)["emergency.json"]
        self.assertEqual(emergency["status"], "emergency")
        self.assertEqual(maintenance.status(self.state)["current.json"]["candidate_commit"], self.base_commit)

    def test_manifest_extra_commands_field_is_rejected(self) -> None:
        baseline = self._manifest(
            "baseline", self.base_commit, self.base_tree, self.repo,
            self._rollback(self.base_commit, self.base_tree, maintenance.source_digest(self.repo)),
            *self._evidence(self.base_commit, self.base_tree),
        )
        maintenance.initialize(self.state, baseline, self.repo)
        health, tests = self._evidence(self.candidate_commit, self.candidate_tree)
        update = self._manifest(
            "update", self.candidate_commit, self.candidate_tree, self.candidate,
            baseline["rollback_to"], health, tests,
        )
        update["commands"] = ["touch", str(self.root / "should_not_exist")]
        with self.assertRaises(maintenance.MaintenanceError):
            maintenance.prepare(self.state, update, self.candidate)
        self.assertFalse((self.root / "should_not_exist").exists())
        self.assertFalse((self.state / "staged.json").exists())

    def test_concurrent_activate_is_serialized(self) -> None:
        baseline = self._manifest(
            "baseline", self.base_commit, self.base_tree, self.repo,
            self._rollback(self.base_commit, self.base_tree, maintenance.source_digest(self.repo)),
            *self._evidence(self.base_commit, self.base_tree),
        )
        maintenance.initialize(self.state, baseline, self.repo)
        health, tests = self._evidence(self.candidate_commit, self.candidate_tree)
        update = self._manifest(
            "update", self.candidate_commit, self.candidate_tree, self.candidate,
            baseline["rollback_to"], health, tests,
        )
        maintenance.prepare(self.state, update, self.candidate)
        maintenance.preflight(self.state, health, tests)

        results = self._run_concurrent([
            ("activate", None, None),
            ("activate", None, None),
        ])
        activated = [r for r in results if r[1] == "activate" and r[0] == "ok"]
        failed = [r for r in results if r[1] == "activate" and r[0] == "error"]
        self.assertEqual(len(activated), 1, results)
        self.assertEqual(len(failed), 1, results)
        self.assertEqual(activated[0][2]["status"], "activated")
        self.assertEqual(failed[0][2], "MaintenanceError")

        final = maintenance.status(self.state)
        self.assertEqual(final["current.json"]["candidate_commit"], self.candidate_commit)
        self.assertEqual(
            [item["candidate_commit"] for item in final["history.json"]],
            [self.base_commit, self.candidate_commit],
        )
        self.assertNotIn("staged.json", final)
        self.assertFalse(self._failed_marker(self.candidate_commit).exists())
        self.assertEqual(
            (self.state / "releases" / self.candidate_commit / "feature.txt").read_text(encoding="utf-8"),
            "feature\n",
        )

    def test_status_readonly_state_with_existing_lock(self) -> None:
        self._initialize_baseline()
        lock = self.state / ".maintenance.lock"
        self.assertTrue(lock.exists())
        dir_mode = self.state.stat().st_mode
        lock_mode = lock.stat().st_mode
        try:
            os.chmod(self.state, 0o555)
            os.chmod(lock, 0o444)
            snapshot = maintenance.status(self.state)
            self.assertEqual(snapshot["current.json"]["candidate_commit"], self.base_commit)
            self.assertNotIn("lock", snapshot)
        finally:
            os.chmod(self.state, dir_mode)
            os.chmod(lock, lock_mode)

    def test_status_readonly_state_without_lock_falls_back_unlocked(self) -> None:
        self._initialize_baseline()
        (self.state / ".maintenance.lock").unlink()
        dir_mode = self.state.stat().st_mode
        try:
            os.chmod(self.state, 0o555)
            snapshot = maintenance.status(self.state)
            self.assertEqual(snapshot["current.json"]["candidate_commit"], self.base_commit)
            self.assertEqual(snapshot.get("lock"), "unavailable")
        finally:
            os.chmod(self.state, dir_mode)

    def test_lock_open_failure_is_maintenance_error(self) -> None:
        self._initialize_baseline()
        with mock.patch.object(
            maintenance.os, "open",
            side_effect=PermissionError(13, "Permission denied"),
        ):
            with self.assertRaises(maintenance.MaintenanceError) as ctx:
                maintenance.status(self.state)
        self.assertIn("cannot open state lock", str(ctx.exception))

    def test_lock_acquire_failure_is_maintenance_error(self) -> None:
        self._initialize_baseline()
        with mock.patch.object(
            maintenance.fcntl, "flock",
            side_effect=OSError(13, "Permission denied"),
        ):
            with self.assertRaises(maintenance.MaintenanceError) as ctx:
                maintenance.status(self.state)
        self.assertIn("cannot acquire state lock", str(ctx.exception))

    def test_fork_during_lock_does_not_inherit_ownership(self) -> None:
        self._initialize_baseline()
        with maintenance._state_transaction(self.state, exclusive=True):
            pid = os.fork()
            if pid == 0:
                # Child: the parent owns the cross-process lock. A correct
                # child must reset fork state and block acquiring its own
                # lock instead of inheriting ownership and returning early.
                try:
                    snapshot = maintenance.status(str(self.state))
                    matched = snapshot["current.json"]["candidate_commit"] == self.base_commit
                except BaseException:
                    matched = False
                os._exit(0 if matched else 3)
            # Parent: the child must not complete while the lock is held.
            time.sleep(0.5)
            waited, _ = os.waitpid(pid, os.WNOHANG)
            self.assertEqual(waited, 0, "child completed while parent held the lock")
        _, status = os.waitpid(pid, 0)
        self.assertEqual(os.waitstatus_to_exitcode(status), 0)

    def test_read_only_operations_do_not_create_state(self) -> None:
        missing = self.root / "missing"
        health, tests = self._evidence(self.base_commit, self.base_tree)
        with self.assertRaises(maintenance.MaintenanceError):
            maintenance.preflight(missing, health, tests)
        with self.assertRaises(maintenance.MaintenanceError):
            maintenance.rollback(missing, "missing state")
        with self.assertRaises(maintenance.MaintenanceError):
            maintenance.reconcile(missing)
        self.assertFalse(missing.exists())

    def test_concurrent_prepare_is_serialized(self) -> None:
        self._initialize_baseline()
        c1_root, c1, c1_tree = self._add_candidate(
            "candidate1", self.base_commit, "feature1.txt", "feature1\n",
        )
        c2_root, c2, c2_tree = self._add_candidate(
            "candidate2", self.base_commit, "feature2.txt", "feature2\n",
        )
        health1, tests1 = self._evidence(c1, c1_tree)
        health2, tests2 = self._evidence(c2, c2_tree)
        update1 = self._manifest(
            "update", c1, c1_tree, c1_root,
            self._rollback(self.base_commit, self.base_tree,
                           maintenance.source_digest(self.repo)),
            health1, tests1,
        )
        update2 = self._manifest(
            "update", c2, c2_tree, c2_root,
            self._rollback(self.base_commit, self.base_tree,
                           maintenance.source_digest(self.repo)),
            health2, tests2,
        )

        results = self._run_concurrent([
            ("prepare", update1, str(c1_root)),
            ("prepare", update2, str(c2_root)),
        ])
        prepared_ok = [r for r in results if r[1] == "prepare" and r[0] == "ok"]
        prepared_err = [r for r in results if r[1] == "prepare" and r[0] == "error"]
        self.assertEqual(len(prepared_ok), 1, results)
        self.assertEqual(len(prepared_err), 1, results)
        self.assertEqual(prepared_err[0][2], "MaintenanceError")
        self.assertIn("active staged update", prepared_err[0][3])

        final = maintenance.status(self.state)
        self.assertEqual(final["current.json"]["candidate_commit"], self.base_commit)
        self.assertEqual(
            final["staged.json"]["candidate_commit"],
            prepared_ok[0][2]["candidate_commit"],
        )
        self.assertNotIn("emergency.json", final)

    def test_concurrent_prepare_and_activate_leaves_consistent_state(self) -> None:
        baseline = self._manifest(
            "baseline", self.base_commit, self.base_tree, self.repo,
            self._rollback(self.base_commit, self.base_tree, maintenance.source_digest(self.repo)),
            *self._evidence(self.base_commit, self.base_tree),
        )
        maintenance.initialize(self.state, baseline, self.repo)
        health1, tests1 = self._evidence(self.candidate_commit, self.candidate_tree)
        update1 = self._manifest(
            "update", self.candidate_commit, self.candidate_tree, self.candidate,
            baseline["rollback_to"], health1, tests1,
        )
        maintenance.prepare(self.state, update1, self.candidate)
        maintenance.preflight(self.state, health1, tests1)

        c2_root, c2, c2_tree = self._add_candidate(
            "candidate2", self.base_commit, "feature2.txt", "feature2\n",
        )
        health2, tests2 = self._evidence(c2, c2_tree)
        update2 = self._manifest(
            "update", c2, c2_tree, c2_root,
            baseline["rollback_to"], health2, tests2,
        )

        results = self._run_concurrent([
            ("activate", None, None),
            ("prepare", update2, str(c2_root)),
        ])
        activated_ok = [r for r in results if r[1] == "activate" and r[0] == "ok"]
        activated_err = [r for r in results if r[1] == "activate" and r[0] == "error"]
        prepared_ok = [r for r in results if r[1] == "prepare" and r[0] == "ok"]
        prepared_err = [r for r in results if r[1] == "prepare" and r[0] == "error"]

        # Both serializations are valid: activation first (competing prepare
        # rejected) or prepare first (activation promotes the new candidate).
        # The invariant is that exactly one linearization occurs and the final
        # state is internally consistent.
        if prepared_ok:
            self.assertEqual(len(prepared_ok), 1, results)
            self.assertEqual(len(activated_ok), 1, results)
            self.assertEqual(prepared_err, [], results)
            self.assertEqual(activated_err, [], results)
        else:
            self.assertEqual(len(activated_ok), 1, results)
            self.assertEqual(len(prepared_ok), 0, results)
            self.assertEqual(len(activated_err), 0, results)
            self.assertEqual(len(prepared_err), 1, results)
            self.assertTrue(
                "active staged update" in prepared_err[0][3]
                or "rollback_to does not match" in prepared_err[0][3],
                prepared_err[0][3],
            )

        final = maintenance.status(self.state)
        current = final["current.json"]
        self.assertIn(current["candidate_commit"], {self.candidate_commit, c2})
        self.assertEqual(
            [item["candidate_commit"] for item in final["history.json"]],
            [self.base_commit, current["candidate_commit"]],
        )
        self.assertNotIn("staged.json", final)
        self.assertNotIn("emergency.json", final)
        release = self.state / "releases" / current["candidate_commit"]
        self.assertTrue(release.is_dir())
        self.assertEqual(maintenance.source_digest(release), current["source_digest"])
        if current["candidate_commit"] == self.candidate_commit:
            self.assertEqual((release / "feature.txt").read_text(encoding="utf-8"), "feature\n")
        else:
            self.assertEqual((release / "feature2.txt").read_text(encoding="utf-8"), "feature2\n")


if __name__ == "__main__":
    unittest.main()