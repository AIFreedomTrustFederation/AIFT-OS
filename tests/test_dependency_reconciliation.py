"""Offline source reconciliation acceptance; no production tokens."""
import base64
import hashlib
import json
import sqlite3
import unittest
from federation_automation.core import Blocked, Queue, READ, work
from federation_automation.receipts import Ledger
from federation_automation.service import run_job
from tempfile import TemporaryDirectory
from federation_automation.reconciliation import (
    ARCHIVE_REPO, collect, compare_locks, load_lock, record, source_for,
)

BASE, HEAD, SOURCE = "a"*40, "b"*40, "c"*40
PATH = "reports/introspection/20260627-181154/nodes/local/repositories/AIFT-Forge/dependencies/package-lock.json"
REPO = "AIFreedomTrustFederation/AIFT-Forge"


def lock(version, old=True):
    packages = {"": {"name": "fixture"}, "node_modules/example": {"version": version}}
    if old:
        packages["node_modules/removed"] = {"version": "1.0.0"}
    return {"lockfileVersion": 3, "packages": packages}


def item(path, obj):
    raw = json.dumps(obj).encode()
    return {"type": "file", "path": path, "size": len(raw), "encoding": "base64",
            "content": base64.b64encode(raw).decode(),
            "sha": hashlib.sha1(b"blob " + str(len(raw)).encode() + b"\0" + raw).hexdigest()}


class FakeAPI:
    def __init__(self, repo, stale=False):
        self.repo, self.stale, self.pr_reads = repo, stale, 0
    def request(self, method, path, body=None):
        assert method == "GET", method
        if path.endswith("/pulls/177"):
            self.pr_reads += 1
            return {"number": 177, "state": "open", "changed_files": 1,
                    "user": {"login": "dependabot[bot]"},
                    "head": {"sha": "d"*40 if self.stale and self.pr_reads > 1 else HEAD},
                    "base": {"sha": BASE}}
        if "/files?" in path:
            return [{"filename": PATH, "status": "modified"}]
        if "/compare/" in path:
            return {"base_commit": {"sha": BASE}, "merge_base_commit": {"sha": BASE}}
        if "/contents/" in path:
            return item(PATH if self.repo == ARCHIVE_REPO else "package-lock.json",
                        lock("1.0.0") if path.endswith(BASE) else lock("1.0.1", False))
        if "/branches/" in path:
            return {"commit": {"sha": SOURCE}}
        if path == "/repos/" + REPO:
            return {"full_name": REPO, "default_branch": "main"}
        raise AssertionError(path)


class FakeAuth:
    def __init__(self, stale=False):
        self.stale, self.tokens = stale, []
    def token(self, repo, permissions):
        assert permissions == READ
        self.tokens.append(repo)
        return FakeAPI(repo, self.stale)


class ReconciliationTests(unittest.TestCase):
    def test_exact_match_and_removed_entry(self):
        result = compare_locks(lock("1.0.0"), lock("1.0.1", False), lock("1.0.1", False))
        self.assertEqual(result, {"status": "EXACT_TARGET_MATCH", "changed_entries": 2, "matched_entries": 2})
    def test_different_source_version_or_retained_entry_requires_review(self):
        for current in (lock("1.0.2", False), lock("1.0.1", True)):
            self.assertEqual(compare_locks(lock("1.0.0"), lock("1.0.1", False), current)["status"],
                             "SOURCE_REVIEW_REQUIRED")
    def test_root_changes_not_treated_as_dependency_match(self):
        candidate = lock("1.0.1", False)
        candidate["packages"][""]["name"] = "changed"
        self.assertEqual(compare_locks(lock("1.0.0"), candidate, candidate)["status"], "MANUAL_REVIEW")
    def test_source_mapping_is_explicit(self):
        self.assertEqual(source_for(PATH), REPO)
        for path in (PATH.replace("AIFT-Forge", "unknown"), PATH.replace("AIFT-Forge", ".."),
                     PATH.replace("package-lock.json", "package.json"), "package-lock.json"):
            with self.assertRaises(Blocked):
                source_for(path)
    def test_exact_head_read_only_observation_and_idempotent_ledger(self):
        auth = FakeAuth()
        out = collect(auth, 177)
        self.assertEqual(auth.tokens, [ARCHIVE_REPO, REPO])
        self.assertEqual(out["status"], "EXACT_TARGET_MATCH")
        self.assertFalse(any(out[k] for k in ("merge_authorized", "close_authorized", "advisory_resolved")))
        with sqlite3.connect(":memory:") as db:
            self.assertEqual(record(db, out), record(db, out))
            self.assertEqual(db.execute("SELECT count(*) FROM dependency_reconciliation").fetchone()[0], 1)
    def test_changed_head_never_accepts(self):
        with self.assertRaises(Blocked):
            collect(FakeAuth(stale=True), 177)
    def test_expected_head_superseded(self):
        with self.assertRaises(Blocked):
            collect(FakeAuth(), 177, "e"*40, BASE)

    def test_audit_to_durable_reconciliation_no_duplicate_no_credit(self):
        with TemporaryDirectory() as directory:
            path = directory + "/worker.db"
            now = [1800000000.0]
            q = Queue(path, clock=lambda: now[0])
            ledger = Ledger(path, clock=lambda: now[0])
            q.set("paused", "0")
            observed = {"repo": ARCHIVE_REPO, "open_pr_sample": [
                {"number": 177, "head_sha": HEAD, "base_sha": BASE,
                 "reconciliation_candidate": True}]}
            for index in range(2):
                q.enqueue("audit:" + str(index), "audit", {"repo": ARCHIVE_REPO})
                job = q.claim()
                self.assertEqual(job["kind"], "audit")
                run_job(q, ledger, job, FakeAuth(), set(), "host",
                        clock=lambda: now[0], executor=lambda *_: observed)
            self.assertEqual(q.status()["jobs"]["queued"], 1)
            job = q.claim()
            self.assertEqual(job["kind"], "reconcile")
            state, receipt, verdict = run_job(q, ledger, job, FakeAuth(), set(), "host",
                                              clock=lambda: now[0], executor=work)
            self.assertEqual(state, "done")
            self.assertEqual(receipt["operation"]["kind"], "api_read")
            self.assertFalse(verdict["credit"])
            self.assertEqual(q.db.execute("SELECT count(*) FROM dependency_reconciliation").fetchone()[0], 1)
            with self.assertRaises(sqlite3.DatabaseError):
                with q.db:
                    q.db.execute("DELETE FROM dependency_reconciliation")
            q.db.close()
            q = Queue(path, clock=lambda: now[0])
            self.assertIsNone(q.claim())
            q.db.close()
            ledger.db.close()

    def test_superseded_job_is_terminal_no_observation(self):
        with TemporaryDirectory() as directory:
            path = directory + "/worker.db"
            now = lambda: 1800000000.0
            q, ledger = Queue(path, clock=now), Ledger(path, clock=now)
            q.set("paused", "0")
            q.enqueue("reconcile:test", "reconcile", {"repo": ARCHIVE_REPO, "pr_number": 177,
                      "head": "e"*40, "base": BASE})
            state, receipt, verdict = run_job(q, ledger, q.claim(), FakeAuth(), set(), "host",
                                              clock=now, executor=work)
            self.assertEqual((state, receipt["classification"]), ("dead", "BLOCKED"))
            self.assertFalse(verdict["credit"])
            self.assertIsNone(q.claim())
            q.db.close()
            ledger.db.close()

    def test_invalid_blob_never_accepts(self):
        class Bad:
            def request(self, *_):
                return dict(item(PATH, lock("1.0.0")), sha="0"*40)
        with self.assertRaises(Blocked):
            load_lock(Bad(), ARCHIVE_REPO, PATH, BASE)


if __name__ == "__main__":
    unittest.main()
