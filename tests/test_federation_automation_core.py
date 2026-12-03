"""Offline tests: no GitHub credentials and no network calls."""
import base64
import hashlib
import hmac
import json
import os
from pathlib import Path
from tempfile import TemporaryDirectory
import unittest
from unittest.mock import patch

from federation_automation.core import (
    App, Blocked, Queue, READ, WRITE, doc_ok, receive, repo_ok, signature_ok, work
)


class WorkerSafetyTests(unittest.TestCase):
    def setUp(self):
        temp = TemporaryDirectory()
        self.addCleanup(temp.cleanup)
        self.path = str(Path(temp.name) / "jobs.db")
        self.now = [1000.]
        self.q = Queue(self.path, clock=lambda: self.now[0])
        self.repo = "AIFreedomTrustFederation/AIFT-OS"

    def job(self, kind="audit", **extra):
        self.q.enqueue("job", kind, {"repo": self.repo, **extra})
        return dict(self.q.db.execute("SELECT * FROM jobs WHERE id='job'").fetchone())

    def test_webhook_signature_hmac_sha256(self):
        secret, body = b"secret" * 8, b'{"test":true}'
        header = "sha256=" + hmac.new(secret, body, hashlib.sha256).hexdigest()
        self.assertTrue(signature_ok(secret, body, header))
        self.assertFalse(signature_ok(secret, body + b"x", header))
        self.assertFalse(signature_ok(secret, body, "sha1=" + header[7:]))
        self.assertFalse(signature_ok(b"", body, header))

    def test_fail_closed_pause_and_resume(self):
        self.assertTrue(self.q.paused())
        self.job()
        self.assertIsNone(self.q.claim())
        self.q.set("paused", "0")
        self.assertEqual(self.q.claim()["id"], "job")
        self.q.set("paused", "1")
        self.assertIsNone(self.q.claim())

    def test_queue_duplicate_and_delivery_idempotence(self):
        self.assertTrue(self.q.enqueue("one", "audit", {"repo": self.repo}))
        self.assertFalse(self.q.enqueue("one", "audit", {"repo": self.repo}))
        delivery_id = "11223344-5566-7788-9900-aabbccddeeff"
        self.assertTrue(self.q.delivery(delivery_id))
        self.assertFalse(self.q.delivery(delivery_id))

    def test_periodic_audits_coalesce_without_losing_manual_or_head_jobs(self):
        self.q.set("paused", "0")
        self.assertTrue(self.q.enqueue("periodic:1:" + self.repo, "audit", {"repo": self.repo}))
        self.assertFalse(self.q.enqueue("periodic:2:" + self.repo, "audit", {"repo": self.repo}))
        self.assertTrue(self.q.enqueue("manual:audit:one", "audit", {"repo": self.repo}))
        self.assertTrue(self.q.enqueue("audit:head", "audit", {"repo": self.repo, "head": "a" * 40}))
        periodic = self.q.db.execute("SELECT id FROM jobs WHERE id LIKE 'periodic:%'").fetchall()
        self.assertEqual(len(periodic), 1)

    def test_full_queue_duplicate_remains_idempotent(self):
        for index in range(300):
            self.assertTrue(self.q.enqueue(str(index), "audit", {"repo": self.repo}))
        self.assertFalse(self.q.enqueue("0", "audit", {"repo": self.repo}))
        with self.assertRaises(Blocked):
            self.q.enqueue("new", "audit", {"repo": self.repo})

    def test_worker_restart_lease_recovery(self):
        self.q.set("paused", "0")
        self.job()
        self.assertEqual(self.q.claim()["id"], "job")
        self.assertIsNone(self.q.claim())
        self.now[0] += 241
        recovered = Queue(self.path, clock=lambda: self.now[0]).claim()
        self.assertEqual(recovered["id"], "job")
        self.assertEqual(recovered["attempts"], 1)

    def test_crash_recovery_never_abandons_work(self):
        self.q.set("paused", "0")
        self.job()
        job = self.q.claim()
        for attempt in range(8):
            self.assertEqual(job["attempts"], attempt)
            self.now[0] += 241
            restarted = Queue(self.path, clock=lambda: self.now[0])
            job = restarted.claim()
            if job is None:
                self.now[0] += 3601
                job = restarted.claim()
            restarted.db.close()
        self.assertEqual(job["attempts"], 8)
        self.assertEqual(self.q.finish(job, result={}), "done")

    def test_heartbeat_keeps_long_running_worker_current(self):
        self.q.set("paused", "0")
        self.job()
        job = self.q.claim()
        for _ in range(20):
            self.now[0] += 30
            self.assertTrue(self.q.renew(job))
            self.assertIsNone(self.q.claim())
        self.assertEqual(self.q.finish(job, result={}), "done")

    def test_stale_worker_cannot_overwrite_recovered_attempt(self):
        self.q.set("paused", "0")
        self.job()
        stale = self.q.claim()
        self.now[0] += 241
        other = Queue(self.path, clock=lambda: self.now[0])
        self.addCleanup(other.db.close)
        current = other.claim()
        with self.assertRaises(Blocked):
            self.q.finish(stale, result={"stale": True})
        self.assertEqual(other.finish(current, result={"current": True}), "done")
        with self.assertRaises(Blocked):
            self.q.finish(stale, result={"stale": True})
        self.assertEqual(self.q.recent()[0]["result"], {"current": True})

    def test_expired_worker_cannot_finish_before_reclaim(self):
        self.q.set("paused", "0")
        self.job()
        job = self.q.claim()
        self.now[0] += 240
        with self.assertRaises(Blocked):
            self.q.finish(job, result={})
        self.assertEqual(self.q.claim()["attempts"], 1)

    def test_retry_backoff_without_abandonment(self):
        self.q.set("paused", "0")
        self.job()
        for attempt in range(4):
            job = self.q.claim()
            self.assertEqual(self.q.finish(job, error=Blocked("secret must not leak")),
                             "retry")
            self.now[0] += 4000
        self.assertIsNotNone(self.q.claim())
        stored = self.q.db.execute("SELECT result FROM jobs WHERE id='job'").fetchone()[0]
        self.assertNotIn("secret must not leak", stored)
        self.assertEqual(json.loads(stored)["error_type"], "Blocked")

    def test_repository_proposals_coalesce_and_serialize_across_connections(self):
        self.q.set("paused", "0")
        other = Queue(self.path, clock=lambda: self.now[0])
        self.addCleanup(other.db.close)
        def payload(path, repo=self.repo):
            return {"repo": repo, "path": path}
        self.assertTrue(self.q.enqueue("a", "doc_format", payload("docs/a.md")))
        self.assertFalse(other.enqueue("duplicate", "doc_format", payload("docs/a.md")))
        self.assertTrue(other.enqueue("b", "doc_format", payload("docs/b.md")))
        self.assertTrue(other.enqueue("c", "doc_format", payload("docs/c.md", "AIFreedomTrustFederation/AIFT-Forge")))
        first = self.q.claim()
        self.assertEqual(first["id"], "a")
        independent = other.claim()
        self.assertEqual(independent["id"], "c")
        self.assertIsNone(other.claim())
        self.q.finish(first, result={"outcome": "no_change"})
        self.assertEqual(other.claim()["id"], "b")

    def test_scheduler_complete_discovery_is_atomic_and_coalesced(self):
        from federation_automation.service import schedule
        self.now[0] = 7200.
        self.q.set("paused", "0")
        repo = self.repo
        class Auth:
            def discovery_api(self):
                return self
            def request(self, method, path):
                assert method == "GET"
                return {"total_count": 2, "repositories": [
                    {"full_name": repo}, {"full_name": "AIFreedomTrustFederation/old", "archived": True}]}
        schedule(self.q, Auth(), 3600)
        self.assertEqual(self.q.status()["jobs"]["queued"], 1)
        self.assertEqual(self.q.status()["last_scheduled"], 7200.)
        self.now[0] += 3600
        schedule(self.q, Auth(), 3600)
        self.assertEqual(self.q.status()["jobs"]["queued"], 1)
        self.assertEqual(self.q.status()["last_scheduled"], 10800.)

    def test_scheduler_partial_or_duplicate_discovery_never_claims_success(self):
        from federation_automation.service import schedule
        self.now[0] = 7200.
        self.q.set("paused", "0")
        repo = self.repo
        class Auth:
            def __init__(self, result):
                self.result = result
            def discovery_api(self):
                return self
            def request(self, method, path):
                return self.result
        for result in ({"total_count": 2, "repositories": [{"full_name": repo}]},
                       {"total_count": 2, "repositories": [{"full_name": repo}, {"full_name": repo}]}):
            with self.assertRaises(Blocked):
                schedule(self.q, Auth(result), 3600)
            self.assertEqual(self.q.status()["jobs"], {})
            self.assertEqual(self.q.status()["last_scheduled"], 0.)

    def test_scheduler_capacity_failure_rolls_back_partial_batch(self):
        from federation_automation.service import schedule
        self.now[0] = 7200.
        self.q.set("paused", "0")
        for i in range(299):
            self.q.enqueue("test:" + str(i), "audit", {"repo": self.repo})
        class Auth:
            def discovery_api(self):
                return self
            def request(self, method, path):
                return {"total_count": 2, "repositories": [
                    {"full_name": "AIFreedomTrustFederation/AIFT-Forge"},
                    {"full_name": "AIFreedomTrustFederation/AIFT-Runtime"}]}
        with self.assertRaises(Blocked):
            schedule(self.q, Auth(), 3600)
        self.assertEqual(self.q.status()["jobs"]["queued"], 299)
        self.assertEqual(self.q.status()["last_scheduled"], 0.)

    def test_reject_unsafe_repo_and_path(self):
        repo_ok(self.repo)
        doc_ok("docs/developer-guide.md")
        for value in ("somebody/repo", self.repo + "/../bad"):
            with self.assertRaises(Blocked):
                repo_ok(value)
        for value in ("README.md", "docs/../README.md", "docs/governance.md",
                      "docs/identity/a.md", ".github/ci.md", "docs/security.md"):
            with self.assertRaises(Blocked):
                doc_ok(value)

    def test_signed_event_dedup_by_delivery_and_head(self):
        sha = "a" * 40
        payload = {"repository": {"full_name": self.repo, "default_branch": "main"},
                   "sender": {"type": "User"}, "ref": "refs/heads/main", "after": sha}
        d1 = "11223344-5566-7788-9900-aabbccddeeff"
        d2 = "aabbccdd-5566-7788-9900-aabbccddeeff"
        self.assertEqual(receive(self.q, "push", payload, d1), "queued")
        self.assertEqual(receive(self.q, "push", payload, d1), "duplicate_delivery")
        self.assertEqual(receive(self.q, "push", payload, d2), "duplicate_head")

    def test_full_queue_webhook_can_be_redelivered_after_capacity_recovers(self):
        for index in range(300):
            self.q.enqueue(str(index), "audit", {"repo": self.repo})
        sha = "b" * 40
        payload = {"repository": {"full_name": self.repo, "default_branch": "main"},
                   "sender": {"type": "User"}, "ref": "refs/heads/main", "after": sha}
        delivery = "11223344-5566-7788-9900-aabbccddeeff"
        with self.assertRaises(Blocked):
            receive(self.q, "push", payload, delivery)
        self.assertIsNone(self.q.db.execute(
            "SELECT id FROM deliveries WHERE id=?", (delivery,)).fetchone())
        self.q.set("paused", "0")
        self.q.finish(self.q.claim(), result={})
        restarted = Queue(self.path, clock=lambda: self.now[0])
        self.addCleanup(restarted.db.close)
        self.assertEqual(receive(restarted, "push", payload, delivery), "queued")
        self.assertEqual(receive(self.q, "push", payload, delivery), "duplicate_delivery")
        row = self.q.db.execute("SELECT payload FROM jobs WHERE id=?",
                                ("audit:" + self.repo + ":" + sha,)).fetchone()
        self.assertEqual(json.loads(row["payload"])["head"], sha)

    def test_webhook_admission_rolls_back_job_and_delivery_on_audit_failure(self):
        self.q.db.execute("CREATE TRIGGER fail_enqueue BEFORE INSERT ON audit "
                          "WHEN NEW.event='enqueued' BEGIN SELECT RAISE(ABORT, 'fault'); END")
        self.q.db.commit()
        sha = "c" * 40
        delivery = "aabbccdd-5566-7788-9900-aabbccddeeff"
        payload = {"repository": {"full_name": self.repo, "default_branch": "main"},
                   "sender": {"type": "User"}, "ref": "refs/heads/main", "after": sha}
        import sqlite3
        with self.assertRaises(sqlite3.IntegrityError):
            receive(self.q, "push", payload, delivery)
        self.assertEqual(self.q.db.execute("SELECT COUNT(*) FROM jobs").fetchone()[0], 0)
        self.assertEqual(self.q.db.execute("SELECT COUNT(*) FROM deliveries").fetchone()[0], 0)
        self.q.db.execute("DROP TRIGGER fail_enqueue")
        self.q.db.commit()
        self.assertEqual(receive(self.q, "push", payload, delivery), "queued")

    def test_bot_and_nondefault_events_do_not_queue(self):
        payload = {"repository": {"full_name": self.repo, "default_branch": "main"},
                   "sender": {"type": "Bot"}, "ref": "refs/heads/main", "after": "a" * 40}
        self.assertEqual(receive(self.q, "push", payload,
                         "11223344-5566-7788-9900-aabbccddeeff"), "bot_ignored")
        payload["sender"] = {"type": "User"}
        payload["ref"] = "refs/heads/feature"
        self.assertEqual(receive(self.q, "push", payload,
                         "aabbccdd-5566-7788-9900-aabbccddeeff"), "non_default_push")

    def test_audit_exact_head_never_claims_merge_readiness(self):
        requested = []
        class FakeAPI:
            def request(self, method, path, body=None):
                requested.append((method, path))
                if path.endswith("/AIFT-OS"):
                    return {"full_name": "AIFreedomTrustFederation/AIFT-OS"}
                if "/pulls?" in path:
                    return [{"number": 9, "draft": True, "head": {"sha": "a" * 40},
                             "base": {"sha": "b" * 40}}]
                return {"check_runs": [{"head_sha": "a" * 40, "status": "completed",
                                        "conclusion": "success", "name": "test"}]}
        class FakeAuth:
            def token(self, repo, permissions):
                assert repo == "AIFreedomTrustFederation/AIFT-OS"
                assert permissions == READ
                return FakeAPI()
        report = work(self.job(), FakeAuth())
        self.assertIsNone(report["open_pr_sample"][0]["merge_ready"])
        self.assertEqual(report["merge_ready"], "unverified")
        self.assertEqual(len(requested), 3)


    def test_dependency_scope_fail_closed(self):
        from federation_automation.dependency_scope import classify
        def f(path):
            return {"filename": path, "status": "modified"}
        checks = [{"status": "completed", "conclusion": "success"}]
        archived = f("reports/introspection/20260627-181154/nodes/local/repositories/biozone-harmony-boost/dependencies/package-lock.json")
        active = f("artifacts/api-server/package.json")
        self.assertEqual(classify(self.repo, [archived], True, checks), "STALE_SCOPE")
        self.assertEqual(classify(self.repo, [archived, active], True, checks), "MIXED_SCOPE_REVIEW")
        self.assertEqual(classify(self.repo, [active], True, checks), "ACTIVE_REVIEW_REQUIRED")
        self.assertEqual(classify(self.repo, [active], True, []), "CI_BLOCKED")
        self.assertEqual(classify(self.repo, [active], False, checks), "UNKNOWN_SCOPE")
        self.assertEqual(classify(self.repo, [f("other/package.json")], True, checks), "UNKNOWN_SCOPE")
        self.assertEqual(classify(self.repo, [f("lib/identity/package.json")], True, checks), "SECURITY_REVIEW_REQUIRED")
        self.assertEqual(classify(self.repo, [f("reports/introspection/../package.json")], True, checks), "UNKNOWN_SCOPE")
        self.assertEqual(classify(self.repo, [f("reports/diagnostics/old/log.txt")], True, checks), "UNKNOWN_SCOPE")

    def test_dependency_audit_uses_exact_head_and_files(self):
        sha, base = "a" * 40, "b" * 40
        pr = {"number": 178, "state": "open", "changed_files": 1,
              "user": {"login": "dependabot[bot]"},
              "head": {"sha": sha}, "base": {"sha": base}}
        class FakeAPI:
            def request(self, method, path, body=None):
                if method != "GET":
                    raise AssertionError("Unexpected write")
                if path.endswith("/AIFT-OS"):
                    return {"full_name": "AIFreedomTrustFederation/AIFT-OS"}
                if "/pulls?" in path:
                    return [pr]
                if "/check-runs?" in path:
                    return {"check_runs": [{"head_sha": "c" * 40, "status": "completed", "conclusion": "success", "name": "test"}]}
                if "/files?" in path:
                    return [{"filename": "reports/introspection/old/dependencies/package-lock.json", "status": "modified"}]
                return pr
        class FakeAuth:
            def token(self, repo, permissions):
                return FakeAPI()
        result = work(self.job(), FakeAuth())["open_pr_sample"][0]
        self.assertEqual(result["dependency_scope"], "STALE_SCOPE")
        self.assertEqual(result["checks"], [])
        self.assertIsNone(result["merge_ready"])


    def test_dependabot_event_routes_exact_pr_without_enabling_other_bots(self):
        sha = "a" * 40
        payload = {"repository": {"full_name": self.repo, "default_branch": "main"},
                   "sender": {"login": "dependabot[bot]", "type": "Bot"},
                   "action": "opened", "pull_request": {"number": 178,
                       "user": {"login": "dependabot[bot]"}, "head": {"sha": sha}}}
        delivery = "11223344-5566-7788-9900-aabbccddeeff"
        self.assertEqual(receive(self.q, "pull_request", payload, delivery), "queued")
        row = self.q.db.execute("SELECT payload FROM jobs").fetchone()
        self.assertEqual(json.loads(row[0]), {"repo": self.repo, "head": sha, "pr_number": 178})
        self.assertEqual(receive(self.q, "pull_request", payload, delivery), "duplicate_delivery")
        payload["sender"]["login"] = "other[bot]"
        self.assertEqual(receive(self.q, "pull_request", payload,
                         "aabbccdd-5566-7788-9900-aabbccddeeff"), "bot_ignored")

    def test_audit_paginates_beyond_first_fifteen(self):
        class FakeAPI:
            def request(self, method, path, body=None):
                if path.endswith("/AIFT-OS"):
                    return {"full_name": "AIFreedomTrustFederation/AIFT-OS"}
                if "/pulls?" in path:
                    numbers = [16] if "&page=2" in path else range(1, 16)
                    return [{"number": n, "head": {"sha": "a" * 40}} for n in numbers]
                return {"check_runs": []}
        class FakeAuth:
            def token(self, repo, permissions):
                return FakeAPI()
        result = work(self.job(), FakeAuth())
        self.assertTrue(result["coverage_complete"])
        self.assertEqual([p["number"] for p in result["open_pr_sample"]], list(range(1, 17)))
        self.assertEqual(result["merge_ready"], "unverified")

    def test_targeted_dependency_audit_does_not_claim_superseded_head(self):
        class FakeAPI:
            def request(self, method, path, body=None):
                if path.endswith("/AIFT-OS"):
                    return {"full_name": "AIFreedomTrustFederation/AIFT-OS"}
                self.assert_path(path)
                return {"number": 178, "state": "open", "head": {"sha": "b" * 40}}
            def assert_path(self, path):
                if not path.endswith("/pulls/178"):
                    raise AssertionError(path)
        class FakeAuth:
            def token(self, repo, permissions):
                return FakeAPI()
        result = work(self.job(head="a" * 40, pr_number=178), FakeAuth())
        self.assertEqual(result["audit_status"], "superseded")
        self.assertEqual(result["open_pr_sample"], [])
        self.assertFalse(result["coverage_complete"])

    def test_proposals_off_until_explicit_opt_in(self):
        with patch.dict(os.environ, {"AIFT_ENABLE_DOC_PROPOSALS": "0"}):
            with self.assertRaises(Blocked):
                work(self.job("doc_format", path="docs/readme.md"),
                     object(), {self.repo})

    def test_scope_is_exact_and_rejects_admin_grant(self):
        with self.assertRaises(Blocked):
            App("/nonexistent").token(self.repo, {"administration": "write"})
        self.assertNotEqual(READ, WRITE)

    def test_draft_proposal_creates_only_isolated_branch(self):
        original = "# Title  \nBody\n"
        writes = []
        class FakeAPI:
            def request(self, method, path, body=None):
                writes.append((method, path, body))
                if path.endswith("/AIFT-OS"):
                    return {"default_branch": "main"}
                if "/branches/" in path:
                    return {"commit": {"sha": "c" * 40}}
                if "/contents/" in path and method == "GET":
                    return {"encoding": "base64", "size": len(original),
                            "content": base64.b64encode(original.encode()).decode(),
                            "sha": "d" * 40}
                if method == "POST" and path.endswith("/pulls"):
                    return {"draft": True, "html_url": "https://github.com/AIFreedomTrustFederation/AIFT-OS/pull/999",
                            "number": 999}
                return {}
        class FakeAuth:
            def token(self, repo, permissions):
                assert permissions in (READ, WRITE)
                return FakeAPI()
        with patch.dict(os.environ, {"AIFT_ENABLE_DOC_PROPOSALS": "1"}):
            report = work(self.job("doc_format", path="docs/format-guide.md"),
                          FakeAuth(), {self.repo})
        self.assertEqual(report["outcome"], "draft_pr")
        self.assertEqual([entry[0] for entry in writes].count("PUT"), 1)
        self.assertTrue([entry for entry in writes if entry[0] == "POST" and
                         entry[1].endswith("/pulls")][0][2]["draft"])
        self.assertFalse(any(entry[1].endswith("/merges") for entry in writes))

    def test_operator_recent_jobs_and_schedule_evidence(self):
        self.job()
        self.q.set("last_scheduled", "1000")
        self.assertEqual(self.q.status()["last_scheduled"], 1000.)
        recent = self.q.recent()
        self.assertEqual(recent[0]["repo"], self.repo)
        self.assertEqual(recent[0]["state"], "queued")
        self.assertIsNone(recent[0]["result"])

    def test_metadata_only_installation_discovery_refuses_extra_scope(self):
        responses = []
        class FakeAPI:
            def __init__(self, token):
                self.token = token
            def request(self, method, path, body=None):
                responses.append(body)
                return {"token": "ephemeral", "permissions": {"metadata": "read"}}
        auth = App("synthetic-not-read", factory=FakeAPI)
        with patch.object(auth, "identify", return_value=({}, {"id": 123})), patch.object(
                auth, "jwt", return_value="synthetic-jwt"):
            self.assertIsInstance(auth.discovery_api(), FakeAPI)
        self.assertEqual(responses[0]["permissions"], {"metadata": "read"})

    def test_graph_advisory_reuses_audit_queue_and_coalesces(self):
        from federation_automation.service import enqueue_graph_audits
        self.q.enqueue("periodic:1:" + self.repo, "audit", {"repo": self.repo})
        plan = {"producer": "AIFT-OS", "repositories": ["AIFT-OS", "AIFT-Forge"],
                "unverifiedRepositories": ["VPS"], "coverage": "local workspace declarations only",
                "executionAuthorized": False, "canonicalOwnerVerified": False}
        result = enqueue_graph_audits(self.q, plan)
        self.assertEqual((result["admitted"], result["coalesced"], result["unverified_repositories"]), (1, 1, 1))
        self.assertFalse(result["merge_authorized"])
        self.assertEqual(enqueue_graph_audits(self.q, plan)["admitted"], 0)
        self.assertEqual(self.q.status()["jobs"]["queued"], 2)
        for bad in (dict(plan, executionAuthorized=True),
                    dict(plan, repositories=["AIFT-OS", "other/repo"]),
                    dict(plan, repositories=["AIFT-OS", "AIFT-OS"]),
                    dict(plan, command="not an authorized operation")):
            with self.assertRaises(Blocked):
                enqueue_graph_audits(self.q, bad)
        self.assertEqual(self.q.status()["jobs"]["queued"], 2)

    def test_graph_capability_candidates_are_only_read_only_audits(self):
        from federation_automation.service import enqueue_graph_audits
        node = {"id": "capability:AIFT-Forge:verify", "type": "Capability",
                "name": "verify", "repo": "AIFT-Forge", "status": "declared",
                "evidence": ".aift/capabilities.json provides edge"}
        plan = {"capability": "verify", "candidates": [node],
                "coverage": "local workspace declarations only",
                "executionAuthorized": False, "canonicalOwnerVerified": False}
        self.assertEqual(enqueue_graph_audits(self.q, plan)["admitted"], 1)
        self.assertIsNone(enqueue_graph_audits(self.q, plan)["unverified_repositories"])
        with self.assertRaises(Blocked):
            enqueue_graph_audits(self.q, dict(plan, candidates=[dict(node, command="arbitrary")]))
        self.assertEqual(self.q.db.execute("SELECT kind FROM jobs").fetchone()[0], "audit")

    def test_operator_summary_distinguishes_queue_state_from_evidence(self):
        self.q.set("paused", "0")
        self.job()
        self.q.claim()
        report = self.q.operator_summary()
        self.assertEqual(report["active_leases"], 1)
        self.assertIsNone(report["recorded_credit_count"])
        self.assertEqual(report["live_acceptance"], "unverified")
        self.now[0] += 241
        self.assertEqual(self.q.operator_summary()["expired_leases"], 1)
        from federation_automation.receipts import Ledger
        ledger = Ledger(self.path)
        self.addCleanup(ledger.db.close)
        self.assertEqual(self.q.operator_summary()["recorded_credit_count"], 0)
        self.assertEqual(self.q.operator_summary()["receipt_classifications"], {})

    def test_readonly_console_is_local_and_offers_no_public_mutations(self):
        html = (Path(__file__).parents[1] / "federation_automation" /
                "console.html").read_text(encoding="utf-8")
        self.assertIn("PAUSED", html)
        self.assertIn("/api/jobs", html)
        self.assertIn("No inferred merge readiness", html)
        self.assertNotIn('fetch("/control/', html)


if __name__ == "__main__":
    unittest.main()
