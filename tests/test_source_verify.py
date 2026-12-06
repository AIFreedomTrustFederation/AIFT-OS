import base64
import hashlib
import unittest
from copy import deepcopy
from federation_automation.source_verify import validate, verify


class SourceVerifyTests(unittest.TestCase):
    def setUp(self):
        self.data = b"# AIFT\n"
        self.head, self.tree = "a" * 40, "b" * 40
        self.blob = hashlib.sha1(b"blob 7\0" + self.data).hexdigest()
        self.p = {"repo": "AIFreedomTrustFederation/AIFT-OS", "head": self.head,
                  "path": "README.md", "sha256": hashlib.sha256(self.data).hexdigest()}
        root = "/repos/" + self.p["repo"] + "/git/"
        self.paths = [root + "commits/" + self.head, root + "trees/" + self.tree,
                      root + "blobs/" + self.blob]
        self.responses = [{"sha": self.head, "tree": {"sha": self.tree}},
                          {"sha": self.tree, "truncated": False, "tree": [
                              {"path": "README.md", "type": "blob", "mode": "100644",
                               "sha": self.blob, "size": len(self.data)}]},
                          {"sha": self.blob, "encoding": "base64", "size": len(self.data),
                           "content": base64.b64encode(self.data).decode()}]
        self.calls = []

    def request(self, method, path):
        self.assertEqual(method, "GET")
        self.calls.append(path)
        return self.responses[self.paths.index(path)]

    def test_positive_and_wrong_digest(self):
        self.assertEqual(verify(self, self.p)["outcome"], "verified")
        self.assertEqual(self.calls, self.paths)
        result = verify(self, dict(self.p, sha256="0" * 64))
        self.assertEqual(result["outcome"], "digest_mismatch")
        self.assertNotIn("content", result)

    def test_reject_payloads(self):
        for change in ({"head": "main"}, {"path": "../README.md"}, {"path": ".env"},
                       {"sha256": "x"}, {"path": []}, {"extra": 1},
                       {"repo": "other/repo"}, {"repo": "AIFreedomTrustFederation/.."}):
            with self.subTest(change=change), self.assertRaises(ValueError):
                validate(dict(self.p, **change))
        self.assertEqual(self.calls, [])

    def test_wrong_commit_tree_and_blob(self):
        original = deepcopy(self.responses)
        for index, key, value in ((0, "sha", "c" * 40), (1, "truncated", True),
                                  (1, "sha", "c" * 40), (2, "sha", "c" * 40),
                                  (2, "content", "!!!!"), (2, "content", "QUJDREVGRw=="),
                                  (2, "size", True), (2, "size", 200001)):
            with self.subTest(index=index, key=key, value=value):
                self.responses = deepcopy(original)
                self.responses[index][key] = value
                with self.assertRaises(ValueError):
                    verify(self, self.p)

    def test_no_symlink_submodule_or_duplicate(self):
        original = deepcopy(self.responses)
        for mode in ("120000", "160000", "040000"):
            self.responses = deepcopy(original)
            self.responses[1]["tree"][0]["mode"] = mode
            with self.assertRaises(ValueError):
                verify(self, self.p)
        self.responses = deepcopy(original)
        self.responses[1]["tree"] *= 2
        with self.assertRaises(ValueError):
            verify(self, self.p)


class DurableSourceVerifyTests(SourceVerifyTests):
    """Actual queue, worker dispatch, atomic receipt and restart; only API transport is fake."""
    def test_durable_admission_receipt_and_recovery(self):
        import json
        from pathlib import Path
        from tempfile import TemporaryDirectory
        from federation_automation.core import Queue, READ, Blocked, work
        from federation_automation.receipts import Ledger
        from federation_automation.service import run_job

        api = self

        class Auth:
            def token(self, repo, permissions):
                api.assertEqual(repo, api.p["repo"])
                api.assertEqual(permissions, READ)
                return api

        with TemporaryDirectory() as temp:
            path = str(Path(temp) / "queue.db")
            now = [1000.0]
            q = Queue(path, clock=lambda: now[0])
            with self.assertRaises(Blocked):
                q.enqueue("invalid", "source_verify", dict(self.p, path=".env"))
            self.assertTrue(q.enqueue("source-1", "source_verify", self.p))
            self.assertFalse(q.enqueue("source-1", "source_verify", self.p))
            q.set("paused", "0")
            stale = q.claim()
            q.db.close()
            now[0] += 241
            q = Queue(path, clock=lambda: now[0])
            fresh = q.claim()
            self.assertEqual(fresh["id"], stale["id"])
            with self.assertRaises(Blocked):
                q.finish(stale, result={"outcome": "verified"})
            ledger = Ledger(path, clock=lambda: now[0])
            state, receipt, verdict = run_job(q, ledger, fresh, Auth(), set(), "fixture-worker",
                                              clock=lambda: now[0])
            self.assertEqual(state, "done")
            self.assertEqual(receipt["classification"], "PASS")
            self.assertEqual(receipt["source_sha"], self.head)
            self.assertFalse(verdict["credit"])
            self.assertEqual(receipt["operation"]["kind"], "api_read")
            result = json.loads(q.db.execute("SELECT result FROM jobs WHERE id='source-1'").fetchone()[0])
            self.assertEqual(result["outcome"], "verified")
            self.assertEqual(result["actual_sha256"], self.p["sha256"])

            self.assertTrue(q.enqueue("source-2", "source_verify", dict(self.p, sha256="0" * 64)))
            state, receipt, verdict = run_job(q, ledger, q.claim(), Auth(), set(), "fixture-worker",
                                              clock=lambda: now[0])
            self.assertEqual(state, "done")  # completed comparison, NOT acceptance
            self.assertEqual(receipt["classification"], "FAIL")
            self.assertFalse(verdict["credit"])
            self.assertTrue(ledger.verify_chain())
            ledger.db.close()
            q.db.close()



class SourceAttemptFenceTests(unittest.TestCase):
    def setUp(self):
        from federation_automation.core import Queue
        from tempfile import TemporaryDirectory
        from pathlib import Path
        self.temp = TemporaryDirectory()
        self.addCleanup(self.temp.cleanup)
        self.path = str(Path(self.temp.name) / "queue.db")
        self.now = 1000.0
        self.queue = Queue(self.path, clock=lambda: self.now)
        self.addCleanup(lambda: self.queue.db.close())
        self.queue.set("paused", "0")
        self.payload = {"repo": "AIFreedomTrustFederation/AIFT-OS",
                        "head": "a" * 40, "path": "README.md", "sha256": "b" * 64}
        self.queue.enqueue("source-fence", "source_verify", self.payload)

    def state(self):
        return tuple(self.queue.db.execute(
            "SELECT state,attempts FROM jobs WHERE id='source-fence'").fetchone())

    def restart(self):
        from federation_automation.core import Queue
        self.queue.db.close()
        self.queue = Queue(self.path, clock=lambda: self.now)

    def test_network_failures_stop_after_three_attempts(self):
        from federation_automation.core import Blocked
        for attempt in range(1, 4):
            job = self.queue.claim()
            self.assertEqual(job["attempts"], attempt - 1)
            self.assertEqual(self.queue.finish(job, error=Blocked("network unavailable")),
                             "retry" if attempt < 3 else "dead")
            self.now += 3601
            self.restart()
        self.assertIsNone(self.queue.claim())
        self.assertEqual(self.state(), ("dead", 3))

    def test_interrupted_leases_stop_after_three_attempts(self):
        from federation_automation.core import Blocked
        for attempt in range(1, 4):
            job = self.queue.claim()
            self.assertEqual(job["attempts"], attempt - 1)
            self.now += 241
            with self.assertRaises(Blocked):
                self.queue.finish(job, result={"outcome": "verified"})
            self.restart()
            self.queue.claim() if attempt == 3 else None
            if attempt < 3:
                # Expiry is processed on claim; make the next retry due.
                if attempt == 1:
                    # The first retry is immediately due; do not consume it here.
                    continue
                self.assertIsNone(self.queue.claim())
                self.now += 3601
        self.assertIsNone(self.queue.claim())
        self.assertEqual(self.state(), ("dead", 3))

    def test_imported_exhausted_job_never_claimed(self):
        with self.queue.db:
            self.queue.db.execute("UPDATE jobs SET attempts=3 WHERE id='source-fence'")
        self.restart()
        self.assertIsNone(self.queue.claim())
        self.assertEqual(self.state(), ("dead", 3))

    def test_non_source_audit_policy_unchanged(self):
        self.queue.enqueue("audit-fence", "audit", {"repo": self.payload["repo"]})
        with self.queue.db:
            self.queue.db.execute("UPDATE jobs SET attempts=3 WHERE id='audit-fence'")
        self.assertEqual(self.queue.claim()["id"], "audit-fence")


if __name__ == "__main__":
    unittest.main()
