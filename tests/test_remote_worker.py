"""Offline end-to-end tests for the authenticated remote worker protocol.

No live GitHub App key, no public network and no real worker host are used.
The controller is exercised over HTTP with a locally generated Ed25519 worker
key, a pinned fake Git object server, and the existing queue, ledger, receipt
and evidence code. These tests prove the protocol and persistence behavior;
they do not prove live App 5861093 installation-token authentication.
"""
import base64
import hashlib
import json
import os
import sqlite3
import threading
import time
import unittest
from pathlib import Path
from tempfile import TemporaryDirectory
from unittest.mock import patch

from federation_automation import remote_worker
from federation_automation.acceptance import accept
from federation_automation.core import Blocked, Queue, READ, WRITE
from federation_automation.evidence import Signer, TrustedKeys, verify_statement
from federation_automation.hostkey import generate as generate_key
from federation_automation.remote_controller import RemoteController, make_server
from federation_automation.remote_protocol import RemoteError, make_signature
from federation_automation.remote_worker import Worker
from federation_automation.receipts import Ledger

REPO = "AIFreedomTrustFederation/AIFT-OS"
HEAD = "a" * 40
TREE = "b" * 40
DATA = b"# AIFT remote worker\n"
BLOB = hashlib.sha1(b"blob " + str(len(DATA)).encode() + b"\0" + DATA).hexdigest()
SHA256 = hashlib.sha256(DATA).hexdigest()
PAYLOAD = {"repo": REPO, "head": HEAD, "path": "README.md", "sha256": SHA256}
OUTCOME = {"outcome": "verified", "source_sha": HEAD, "path": "README.md",
           "blob_sha": BLOB, "size": len(DATA), "expected_sha256": SHA256,
           "actual_sha256": SHA256}


class FakeClock:
    def __init__(self, start=None):
        self.now = time.time() if start is None else start

    def __call__(self):
        return self.now

    def advance(self, seconds):
        self.now += seconds


class FakeGitHub:
    def __init__(self, token="fake-token"):
        self.token = token
        root = "/repos/" + REPO + "/git/"
        self.responses = {
            root + "commits/" + HEAD: {"sha": HEAD, "tree": {"sha": TREE}},
            root + "trees/" + TREE: {"sha": TREE, "truncated": False, "tree": [
                {"path": "README.md", "type": "blob", "mode": "100644",
                 "sha": BLOB, "size": len(DATA)}]},
            root + "blobs/" + BLOB: {"sha": BLOB, "encoding": "base64",
                                     "size": len(DATA),
                                     "content": base64.b64encode(DATA).decode()},
        }

    def request(self, method, path):
        if path not in self.responses:
            raise AssertionError("unexpected GitHub path: " + path)
        return self.responses[path]


class RemoteWorkerTests(unittest.TestCase):
    def setUp(self):
        self.temp = TemporaryDirectory()
        self.addCleanup(self.temp.cleanup)
        self.root = Path(self.temp.name)
        self.keys = self.root / "keys"
        self.keys.mkdir()
        self.key = generate_key(str(self.keys / "worker-a.pem"), "worker-a")
        self.trusted = self.root / "trusted"
        self.trusted.mkdir()
        (self.trusted / "worker-a.pem").write_bytes(self.key["public_pem"].encode())
        self.clock = FakeClock()
        self.github = FakeGitHub()
        self.ulp_state = TemporaryDirectory()
        self.addCleanup(self.ulp_state.cleanup)
        cli = os.environ.get("AIFT_MONOLITHIC0DE_CLI") or (
            "/opt/data/aift/monolithic0de-cli"
            if Path("/opt/data/aift/monolithic0de-cli").exists() else None)
        if cli is None:
            self.skipTest("monolithic0de CLI not available for the ULP-001 lease gate")
        os.environ["AIFT_MONOLITHIC0DE_CLI"] = cli
        os.environ["AIFT_MONOLITHIC0DE_DIR"] = self.ulp_state.name
        self.controller = RemoteController(
            str(self.root / "controller.db"), str(self.trusted),
            github_factory=lambda repo: self.github, job_kinds=("source_verify",),
            repos=(REPO,), lease_seconds=240, max_attempts=3,
            controller_id="test-controller", clock=self.clock)
        self.controller.ledger.db.row_factory = sqlite3.Row
        self.queue = Queue(str(self.root / "controller.db"), clock=self.clock)
        self.queue.set("paused", "0")
        self.assertTrue(self.queue.enqueue("source-1", "source_verify", PAYLOAD))
        self.server = make_server(self.controller, "127.0.0.1", 0)
        self.port = self.server.server_address[1]
        self.thread = threading.Thread(target=self.server.serve_forever, daemon=True)
        self.thread.start()
        self.addCleanup(self.server.shutdown)
        self.addCleanup(self.server.server_close)
        self.url = "http://127.0.0.1:%d" % self.port

    def worker(self, once=True, executor_outcome=None, interval=1):
        outcome = OUTCOME if executor_outcome is None else executor_outcome

        def fake_run_process(command, payload, renew, timeout=300, heartbeat=30):
            renew()
            time.sleep(0.01)
            renew()
            return {"ok": True, "outcome": outcome}

        worker = Worker(self.url, "worker-a", str(self.keys / "worker-a.pem"),
                        repos=(REPO,), job_kinds=("source_verify",),
                        lease_seconds=240, renew_seconds=30, timeout=10,
                        allow_http=True, interval=interval, once=once, clock=self.clock)
        with patch.object(remote_worker, "run_process", fake_run_process):
            result = worker.run_once()
        return result

    def test_end_to_end_source_verify_receipt_and_ledger(self):
        self.assertEqual(self.worker(), 0)
        job = self.queue.db.execute("SELECT * FROM jobs WHERE id='source-1'").fetchone()
        self.assertEqual(job["state"], "done")
        self.assertEqual(job["attempts"], 1)
        self.assertEqual(json.loads(job["result"])["outcome"], "verified")
        ledger = Ledger(str(self.root / "controller.db"), clock=self.clock)
        ledger.db.row_factory = sqlite3.Row
        self.assertTrue(ledger.verify_chain())
        rows = ledger.db.execute("SELECT worker,classification,credit,body FROM receipts").fetchall()
        self.assertEqual(len(rows), 1)
        self.assertEqual(rows[0]["worker"], "worker-a")
        self.assertEqual(rows[0]["classification"], "PASS")
        self.assertEqual(rows[0]["credit"], 0)
        receipt = json.loads(rows[0]["body"])
        statement, signature = self._evidence_for(receipt["execution_id"])
        self.assertEqual(verify_statement(statement, signature, self.controller.trusted, receipt), [])
        self.assertEqual(self.controller.trusted.host_of(statement["key_id"]), "worker-a")
        # Offline evidence is authenticated but not independently accepted.
        report = accept(str(self.root / "controller.db"), self.controller.trusted)
        self.assertEqual(report["verdict"], "UNAUTHENTICATED")
        self.assertTrue(report["authenticated"][0]["independent"] is False)

    def _evidence_for(self, execution_id):
        row = self.controller.ledger.db.execute(
            "SELECT statement,signature FROM operation_evidence WHERE execution_id=?",
            (execution_id,)).fetchone()
        self.assertIsNotNone(row)
        return json.loads(row["statement"]), row["signature"]

    def test_two_jobs_extend_receipt_chain(self):
        self.queue.enqueue("source-2", "source_verify", PAYLOAD)
        self.assertEqual(self.worker(), 0)
        self.assertEqual(self.worker(), 0)
        ledger = Ledger(str(self.root / "controller.db"), clock=self.clock)
        ledger.db.row_factory = sqlite3.Row
        rows = ledger.db.execute(
            "SELECT worker,prev_digest,digest FROM receipts ORDER BY rowid").fetchall()
        self.assertEqual(len(rows), 2)
        self.assertEqual(rows[1]["prev_digest"], rows[0]["digest"])
        self.assertTrue(ledger.verify_chain())

    def test_tampered_result_rejected_and_not_recorded(self):
        worker = Worker(self.url, "worker-a", str(self.keys / "worker-a.pem"),
                        repos=(REPO,), job_kinds=("source_verify",),
                        lease_seconds=240, renew_seconds=30, timeout=10,
                        allow_http=True, interval=1, once=True, clock=self.clock)
        tampered = dict(OUTCOME, size=999)
        original = remote_worker.run_process

        def fake_run_process(command, payload, renew, timeout=300, heartbeat=30):
            renew()
            return {"ok": True, "outcome": tampered}

        with patch.object(remote_worker, "run_process", fake_run_process):
            self.assertEqual(worker.run_once(), 1)
        job = self.queue.db.execute("SELECT * FROM jobs WHERE id='source-1'").fetchone()
        self.assertEqual(job["state"], "running")
        ledger = Ledger(str(self.root / "controller.db"), clock=self.clock)
        self.assertEqual(ledger.db.execute("SELECT COUNT(*) FROM receipts").fetchone()[0], 0)

    def test_duplicate_finish_is_idempotent(self):
        self.assertEqual(self.worker(), 0)
        # A second finish with the same sealed receipt and a stale lease is a
        # no-op duplicate, not a second completion or a ledger write.
        receipt_row = self.controller.ledger.db.execute(
            "SELECT body FROM receipts ORDER BY rowid DESC LIMIT 1").fetchone()
        receipt = json.loads(receipt_row["body"])
        statement, signature = self._evidence_for(receipt["execution_id"])
        job = self.queue.db.execute("SELECT * FROM jobs WHERE id='source-1'").fetchone()
        worker = Worker(self.url, "worker-a", str(self.keys / "worker-a.pem"),
                        repos=(REPO,), job_kinds=("source_verify",),
                        lease_seconds=240, renew_seconds=30, timeout=10,
                        allow_http=True, interval=1, once=True, clock=self.clock)
        # Rebuild the exact signed finish with the old lease nonce is impossible
        # after the lease is consumed, so replay is exercised at the HTTP layer
        # by reusing the same signed request through a direct controller call.
        from federation_automation.remote_protocol import make_signature
        body = json.dumps({"worker_id": "worker-a", "job_id": "source-1",
                           "attempt": 1, "lease_nonce": "0" * 64,
                           "receipt": receipt,
                           "evidence": {"statement": statement, "signature": signature},
                           "result": OUTCOME}, sort_keys=True, separators=(",", ":")).encode()
        timestamp = int(self.clock())
        nonce = "f" * 64
        signature = make_signature(str(self.keys / "worker-a.pem"), "POST", "/v1/finish",
                                  timestamp, nonce, body)
        headers = {"X-AIFT-Timestamp": str(timestamp), "X-AIFT-Nonce": nonce,
                   "X-AIFT-Signature": signature}
        status, response = self.controller.handle("POST", "/v1/finish", body, headers)
        # The lease is gone, but the receipt is recorded; the controller must
        # return duplicate rather than executing or rejecting.
        self.assertIn(response.get("status"), ("duplicate",))
        self.assertEqual(response.get("job_id"), "source-1")

    def test_replayed_nonce_rejected(self):
        worker = Worker(self.url, "worker-a", str(self.keys / "worker-a.pem"),
                        repos=(REPO,), job_kinds=("source_verify",),
                        lease_seconds=240, renew_seconds=30, timeout=10,
                        allow_http=True, interval=1, once=True, clock=self.clock)
        from federation_automation.remote_protocol import make_signature
        body = json.dumps({"worker_id": "worker-a",
                           "public_key": self.key["public_pem"]}).encode()
        timestamp = int(self.clock())
        nonce = "a" * 64
        signature = make_signature(str(self.keys / "worker-a.pem"), "POST", "/v1/enroll",
                                  timestamp, nonce, body)
        headers = {"X-AIFT-Timestamp": str(timestamp), "X-AIFT-Nonce": nonce,
                   "X-AIFT-Signature": signature}
        status, response = self.controller.handle("POST", "/v1/enroll", body, headers)
        self.assertEqual(status, 200)
        with self.assertRaises(RemoteError) as caught:
            self.controller.handle("POST", "/v1/enroll", body, headers)
        self.assertEqual(caught.exception.status, 409)
        self.assertEqual(caught.exception.code, "replayed_request")

    def test_unenrolled_and_revoked_workers_rejected(self):
        other = generate_key(str(self.keys / "other.pem"), "other")
        worker = Worker(self.url, "other", str(self.keys / "other.pem"),
                        repos=(REPO,), job_kinds=("source_verify",),
                        lease_seconds=240, renew_seconds=30, timeout=10,
                        allow_http=True, interval=1, once=True, clock=self.clock)
        self.assertEqual(worker.run_once(), 2)
        os.unlink(self.trusted / "worker-a.pem")
        self.assertEqual(self.worker(), 2)

    def test_reenrollment_cannot_reactivate_revoked_worker(self):
        self.assertEqual(self.worker(), 0)
        with self.controller.queue.db:
            self.controller.queue.db.execute(
                "UPDATE workers SET status='revoked' WHERE worker_id='worker-a'")
        body = json.dumps({"worker_id": "worker-a",
                           "public_key": self.key["public_pem"]}).encode()
        timestamp = int(self.clock())
        nonce = "c" * 64
        signature = make_signature(str(self.keys / "worker-a.pem"),
                                  "POST", "/v1/enroll", timestamp, nonce, body)
        headers = {"X-AIFT-Timestamp": str(timestamp),
                   "X-AIFT-Nonce": nonce,
                   "X-AIFT-Signature": signature}
        with self.assertRaises(RemoteError) as caught:
            self.controller.handle("POST", "/v1/enroll", body, headers)
        self.assertEqual(caught.exception.status, 403)
        self.assertEqual(caught.exception.code, "worker_revoked")
        row = self.controller.queue.db.execute(
            "SELECT status FROM workers WHERE worker_id='worker-a'").fetchone()
        self.assertEqual(row["status"], "revoked")

    def test_signature_is_bound_to_the_request_path(self):
        worker = Worker(self.url, "worker-a", str(self.keys / "worker-a.pem"),
                        repos=(REPO,), job_kinds=("source_verify",),
                        lease_seconds=240, renew_seconds=30, timeout=10,
                        allow_http=True, interval=1, once=True, clock=self.clock)
        response, error = worker.enroll()
        self.assertIsNone(error, error and error.message)
        body = json.dumps({"worker_id": "worker-a",
                           "public_key": self.key["public_pem"]}).encode()
        timestamp = int(self.clock())
        nonce = "d" * 64
        signature = make_signature(str(self.keys / "worker-a.pem"),
                                  "POST", "/v1/enroll", timestamp, nonce, body)
        headers = {"X-AIFT-Timestamp": str(timestamp),
                   "X-AIFT-Nonce": nonce,
                   "X-AIFT-Signature": signature}
        with self.assertRaises(RemoteError) as caught:
            self.controller.handle("POST", "/v1/claim", body, headers)
        self.assertEqual(caught.exception.status, 401)
        self.assertEqual(caught.exception.code, "invalid_signature")

    def test_renew_extends_lease(self):
        response, error = self._claim_for_worker()
        self.assertIsNone(error, error and error.message)
        self.assertEqual(response["status"], "claimed")
        job_id = response["job"]["id"]
        attempt = response["job"]["attempts"] + 1
        lease_nonce = response["lease_nonce"]
        self.clock.advance(100)
        response2, error = self._renew_for_worker(job_id, attempt, lease_nonce)
        self.assertIsNone(error, error and error.message)
        self.assertGreater(response2["lease_expires"], self.clock())
        job = self.queue.db.execute("SELECT * FROM jobs WHERE id=?", (job_id,)).fetchone()
        self.assertEqual(job["state"], "running")

    def test_stale_attempt_and_nonce_rejected(self):
        response, error = self._claim_for_worker()
        self.assertIsNone(error, error and error.message)
        job_id = response["job"]["id"]
        attempt = response["job"]["attempts"] + 1
        lease_nonce = response["lease_nonce"]
        _, error = self._renew_for_worker(job_id, attempt, "0" * 64)
        self.assertIsNotNone(error)
        self.assertEqual(error.status, 409)
        self.clock.advance(241)
        _, error = self._renew_for_worker(job_id, attempt, lease_nonce)
        self.assertIsNotNone(error)
        self.assertEqual(error.status, 409)

    def _claim_for_worker(self):
        worker = self._worker_obj()
        response, error = worker.enroll()
        if error is not None:
            return None, error
        return worker.claim()

    def _renew_for_worker(self, job_id, attempt, lease_nonce):
        worker = self._worker_obj()
        return worker.renew(job_id, attempt, lease_nonce)

    def _worker_obj(self, once=False):
        return Worker(self.url, "worker-a", str(self.keys / "worker-a.pem"),
                      repos=(REPO,), job_kinds=("source_verify",),
                      lease_seconds=240, renew_seconds=30, timeout=10,
                      allow_http=True, interval=1, once=once, clock=self.clock)

    def test_blocked_outcome_finishes_as_fail_without_credit(self):
        self.assertEqual(self.worker(executor_outcome={"outcome": "blocked",
                                                      "error_type": "Blocked"}), 0)
        job = self.queue.db.execute("SELECT * FROM jobs WHERE id='source-1'").fetchone()
        self.assertEqual(job["state"], "done")
        row = self.controller.ledger.db.execute(
            "SELECT body FROM receipts WHERE worker='worker-a' ORDER BY rowid DESC LIMIT 1"
        ).fetchone()
        receipt = json.loads(row["body"])
        self.assertEqual(receipt["classification"], "FAIL")
        self.assertFalse(receipt["claims_completion"])
        ledger = Ledger(str(self.root / "controller.db"), clock=self.clock)
        ledger.db.row_factory = sqlite3.Row
        self.assertTrue(ledger.verify_chain())

    def test_manual_claim_can_be_finished_by_worker(self):
        response, error = self._claim_for_worker()
        self.assertIsNone(error, error and error.message)
        worker = self._worker_obj()

        def fake_run_process(command, payload, renew, timeout=300, heartbeat=30):
            renew()
            return {"ok": True, "outcome": OUTCOME}

        with patch.object(remote_worker, "run_process", fake_run_process):
            outcome, started, finished = worker._execute(response["job"], response)
            result = worker._finish(response["job"], response, outcome, started, finished)
        self.assertEqual(result["status"], "done")
        job = self.queue.db.execute("SELECT * FROM jobs WHERE id='source-1'").fetchone()
        self.assertEqual(job["state"], "done")

    def tearDown(self):
        objects = [getattr(self, "queue", None), getattr(self, "controller", None)]
        for obj in objects:
            if obj is None:
                continue
            databases = [getattr(obj, "db", None), getattr(getattr(obj, "ledger", None), "db", None)]
            for database in databases:
                if database is not None:
                    try:
                        database.close()
                    except Exception:
                        pass

    def test_controller_token_failure_releases_claim_without_consuming_remote_attempt(self):
        original = self.controller._mint_token

        def denied(repo):
            raise Blocked("no app credential")

        self.controller._mint_token = denied
        response, error = self._claim_for_worker()
        self.assertIsNone(response)
        self.assertIsNotNone(error)
        self.assertEqual(error.status, 503)
        job = self.queue.db.execute("SELECT * FROM jobs WHERE id='source-1'").fetchone()
        self.assertEqual(job["state"], "retry")
        claim_row = self.queue.db.execute(
            "SELECT attempts FROM remote_claims WHERE job_id='source-1'").fetchone()
        self.assertEqual(claim_row["attempts"], 0)

        self.controller._mint_token = original
        self.clock.advance(31)
        response, error = self._claim_for_worker()
        self.assertIsNone(error, error and error.message)
        self.assertEqual(response["status"], "claimed")
        claim_row = self.queue.db.execute(
            "SELECT attempts FROM remote_claims WHERE job_id='source-1'").fetchone()
        self.assertEqual(claim_row["attempts"], 1)

    def test_three_controller_token_failures_do_not_exhaust_source_attempt(self):
        # A controller outage during token minting must not burn the queue cap
        # that is meant for remote executions.
        original = self.controller._mint_token
        calls = {"n": 0}

        def deny_until_successful(repo):
            calls["n"] += 1
            if calls["n"] <= 3:
                raise Blocked("no app credential")
            return original(repo)

        self.controller._mint_token = deny_until_successful
        for _ in range(3):
            response, error = self._claim_for_worker()
            self.assertIsNone(response)
            self.assertIsNotNone(error)
            self.assertEqual(error.status, 503)
            job = self.queue.db.execute(
                "SELECT * FROM jobs WHERE id='source-1'").fetchone()
            self.assertEqual(job["state"], "retry")
            self.assertEqual(job["attempts"], 0)
            claim_row = self.queue.db.execute(
                "SELECT attempts FROM remote_claims WHERE job_id='source-1'").fetchone()
            self.assertEqual(claim_row["attempts"], 0)
            self.clock.advance(31)

        self.controller._mint_token = original
        response, error = self._claim_for_worker()
        self.assertIsNone(error, error and error.message)
        self.assertEqual(response["status"], "claimed")
        job = self.queue.db.execute(
            "SELECT * FROM jobs WHERE id='source-1'").fetchone()
        self.assertEqual(job["attempts"], 1)

    def test_release_claim_preserves_prior_queue_attempts(self):
        # A release must undo only the never-executed claim. Prior starts
        # remain counted, and the remote cap still accounts for them.
        self.queue.db.execute(
            "UPDATE jobs SET state='queued', attempts=1, lease=0, due=? WHERE id='source-1'",
            (self.clock(),))
        self.queue.db.execute(
            "INSERT INTO remote_claims(job_id,attempts,first_claimed,last_claimed)"
            " VALUES('source-1',1,?,?)"
            " ON CONFLICT(job_id) DO UPDATE SET attempts=1",
            (self.clock(), self.clock()))
        self.queue.db.commit()
        original = self.controller._mint_token

        def denied(repo):
            raise Blocked("no app credential")

        self.controller._mint_token = denied
        response, error = self._claim_for_worker()
        self.assertIsNone(response)
        self.assertIsNotNone(error)
        self.assertEqual(error.status, 503)
        job = self.queue.db.execute(
            "SELECT * FROM jobs WHERE id='source-1'").fetchone()
        self.assertEqual(job["state"], "retry")
        self.assertEqual(job["attempts"], 1)
        claim_row = self.queue.db.execute(
            "SELECT attempts FROM remote_claims WHERE job_id='source-1'").fetchone()
        self.assertEqual(claim_row["attempts"], 1)

    def test_attempt_cap_dead_letters_unleased_job(self):
        # Pretend this job has already used all three remote attempts and is
        # waiting again; the controller must dead-letter it, not claim it.
        self._worker_obj().enroll()
        self.queue.db.execute(
            "INSERT INTO remote_claims(job_id,attempts,first_claimed,last_claimed)"
            " VALUES('source-1',3,?,?)"
            " ON CONFLICT(job_id) DO UPDATE SET attempts=3",
            (self.clock(), self.clock()))
        self.queue.db.execute(
            "UPDATE jobs SET state='queued',attempts=0,lease=0,due=? WHERE id='source-1'",
            (self.clock(),))
        self.queue.db.commit()
        response, error = self._worker_obj().claim()
        self.assertIsNone(error, error and error.message)
        self.assertEqual(response["status"], "idle")
        job = self.queue.db.execute("SELECT * FROM jobs WHERE id='source-1'").fetchone()
        self.assertEqual(job["state"], "dead")
        self.assertEqual(json.loads(job["result"])["error_type"], "RemoteAttemptLimitReached")

    def test_expired_lease_is_reclaimed_and_stale_finish_rejected(self):
        first, error = self._claim_for_worker()
        self.assertIsNone(error, error and error.message)
        self.clock.advance(241)
        second, error = self._claim_for_worker()
        self.assertIsNone(error, error and error.message)
        self.assertEqual(second["job"]["id"], first["job"]["id"])
        self.assertEqual(second["job"]["attempts"], first["job"]["attempts"] + 1)
        # The old attempt cannot finish after its lease was superseded.
        worker = self._worker_obj()
        response, error = worker.finish(first["job"]["id"], first["job"]["attempts"] + 1,
                                       first["lease_nonce"],
                                       {"worker": "worker-a", "digest": "x" * 64},
                                       {"statement": {}, "signature": ""}, OUTCOME)
        self.assertIsNotNone(error)
        self.assertEqual(error.status, 409)
        # The current attempt can finish.
        original = remote_worker.run_process

        def fake_run_process(command, payload, renew, timeout=300, heartbeat=30):
            renew()
            return {"ok": True, "outcome": OUTCOME}

        with patch.object(remote_worker, "run_process", fake_run_process):
            outcome, started, finished = worker._execute(second["job"], second)
            result = worker._finish(second["job"], second, outcome, started, finished)
        self.assertEqual(result["status"], "done")

    def test_independent_verifier_acceptance_path(self):
        self.assertEqual(self.worker(), 0)
        ledger = Ledger(str(self.root / "controller.db"), clock=self.clock)
        ledger.db.row_factory = sqlite3.Row
        receipt_row = ledger.db.execute(
            "SELECT body FROM receipts ORDER BY rowid DESC LIMIT 1").fetchone()
        receipt = json.loads(receipt_row["body"])
        statement, signature = self._evidence_for(receipt["execution_id"])
        verifier_key = generate_key(str(self.keys / "verifier-a.pem"), "verifier-a")
        verifier_trusted = self.root / "trusted-verifier"
        verifier_trusted.mkdir()
        (verifier_trusted / "worker-a.pem").write_bytes(
            (self.trusted / "worker-a.pem").read_bytes())
        (verifier_trusted / "verifier-a.pem").write_bytes(
            verifier_key["public_pem"].encode())
        receipt_path = self.root / "receipt.json"
        evidence_path = self.root / "evidence.json"
        receipt_path.write_text(json.dumps(receipt))
        evidence_path.write_text(json.dumps({"statement": statement, "signature": signature}))
        from federation_automation.hostkey import attest_receipt
        attestation = attest_receipt(str(self.keys / "verifier-a.pem"), receipt,
                                    {"statement": statement, "signature": signature},
                                    str(verifier_trusted))
        report = accept(str(self.root / "controller.db"), TrustedKeys.from_dir(str(verifier_trusted)),
                        verifier_id="verifier-a", attestations=[attestation])
        self.assertEqual(report["verdict"], "PASS")
        self.assertTrue(any(item["independent"] for item in report["authenticated"]))

    def test_controller_uses_existing_app_token_path_with_read_scope(self):
        class FakeApp:
            def __init__(self, github):
                self.github = github
                self.calls = []

            def token(self, repo, permissions):
                self.calls.append((repo, permissions))
                return self.github

        app = FakeApp(self.github)
        controller = RemoteController(
            str(self.root / "app.db"), str(self.trusted), app=app,
            job_kinds=("source_verify",), repos=(REPO,), lease_seconds=240,
            max_attempts=3, controller_id="app-controller", clock=self.clock)
        queue = Queue(str(self.root / "app.db"), clock=self.clock)
        queue.set("paused", "0")
        queue.enqueue("source-app", "source_verify", PAYLOAD)
        server = make_server(controller, "127.0.0.1", 0)
        port = server.server_address[1]
        thread = threading.Thread(target=server.serve_forever, daemon=True)
        thread.start()
        self.addCleanup(server.shutdown)
        self.addCleanup(server.server_close)
        worker = Worker("http://127.0.0.1:%d" % port, "worker-a",
                        str(self.keys / "worker-a.pem"), repos=(REPO,),
                        job_kinds=("source_verify",), lease_seconds=240, renew_seconds=30,
                        timeout=10, allow_http=True, interval=1, once=True, clock=self.clock)
        with patch.object(remote_worker, "run_process",
                          lambda *a, **k: {"ok": True, "outcome": OUTCOME}):
            self.assertEqual(worker.run_once(), 0)
        self.assertIn((REPO, READ), app.calls)
        self.assertTrue(all(permissions == READ for _, permissions in app.calls))
        job = queue.db.execute("SELECT * FROM jobs WHERE id='source-app'").fetchone()
        self.assertEqual(job["state"], "done")

    def test_controller_does_not_admit_unlisted_job_kinds(self):
        self.queue.enqueue("infer-1", "inference",
                           {"repo": REPO, "prompt": "bounded local prompt",
                            "provider": "aetherion-local", "max_tokens": 16})
        self.assertEqual(self.worker(), 0)  # source-1
        self.assertEqual(self.worker(), 0)  # infer-1 must be skipped, not executed
        job = self.queue.db.execute("SELECT * FROM jobs WHERE id='infer-1'").fetchone()
        self.assertEqual(job["state"], "queued")

    def test_child_token_scope_is_bound_to_repository_and_read(self):
        from federation_automation.remote_child import TokenAuth
        auth = TokenAuth("token", REPO)
        github = auth.token(REPO, READ)
        self.assertEqual(github.token, "token")
        with self.assertRaises(Blocked):
            auth.token("someone/repo", READ)
        with self.assertRaises(Blocked):
            auth.token(REPO, WRITE)

    def test_child_runs_real_source_verify_with_scoped_token(self):
        import io
        import sys
        from federation_automation import remote_child
        calls = []

        def fake_github(token):
            calls.append(token)
            return self.github

        old_in, old_out = sys.stdin, sys.stdout
        sys.stdin = io.StringIO(json.dumps({
            "job": {"id": "source-child", "kind": "source_verify",
                    "payload": json.dumps(PAYLOAD), "attempts": 0},
            "github_token": "scoped-token",
        }))
        sys.stdout = io.StringIO()
        try:
            with patch.object(remote_child, "GitHub", fake_github):
                rc = remote_child.main()
            output = json.loads(sys.stdout.getvalue())
        finally:
            sys.stdin, sys.stdout = old_in, old_out
        self.assertEqual(rc, 0)
        self.assertTrue(output["ok"])
        self.assertEqual(output["outcome"]["outcome"], "verified")
        self.assertEqual(calls, ["scoped-token"])

    def test_remote_child_process_contract(self):
        import io
        import sys
        from federation_automation import remote_child
        calls = {}

        def fake_work(job, auth, write_repos):
            calls["repo"] = job["payload"]["repo"]
            calls["token"] = auth.token(REPO, READ).token
            calls["write_repos"] = write_repos
            return OUTCOME

        body = json.dumps({"job": {"id": "j", "kind": "source_verify",
                                  "payload": PAYLOAD, "attempts": 0},
                           "github_token": "token-123"})
        old_in, old_out = sys.stdin, sys.stdout
        sys.stdin = io.StringIO(body)
        sys.stdout = io.StringIO()
        try:
            with patch.object(remote_child, "work", fake_work):
                rc = remote_child.main()
            output = json.loads(sys.stdout.getvalue())
        finally:
            sys.stdin, sys.stdout = old_in, old_out
        self.assertEqual(rc, 0)
        self.assertTrue(output["ok"])
        self.assertEqual(output["outcome"]["outcome"], "verified")
        self.assertEqual(calls["repo"], REPO)
        self.assertEqual(calls["token"], "token-123")
        self.assertEqual(calls["write_repos"], set())

    def test_remote_child_reports_blocked_as_failed_attempt(self):
        import io
        import sys
        from federation_automation import remote_child

        def blocked_work(job, auth, write_repos):
            raise Blocked("no token")

        old_in, old_out = sys.stdin, sys.stdout
        sys.stdin = io.StringIO(json.dumps({"job": {"id": "j", "kind": "source_verify",
                                                   "payload": PAYLOAD, "attempts": 0},
                                           "github_token": "t"}))
        sys.stdout = io.StringIO()
        try:
            with patch.object(remote_child, "work", blocked_work):
                rc = remote_child.main()
            output = json.loads(sys.stdout.getvalue())
        finally:
            sys.stdin, sys.stdout = old_in, old_out
        self.assertEqual(rc, 0)
        self.assertTrue(output["ok"])
        self.assertEqual(output["outcome"]["outcome"], "blocked")


if __name__ == "__main__":
    unittest.main()