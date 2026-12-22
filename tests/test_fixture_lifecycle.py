"""First complete life-cycle vertical slice: fixture node -> controller -> ULP
lease -> lease-mediated fixture change -> independent verifier -> receipt.

This is a controlled local fixture, not a production Forge/Git/VPS install.  It
exercises the existing authenticated remote controller/worker protocol, ULP-001
parent/attempt leases, capability admission, the mutation gateway, the separate
verifier key and the existing receipt/ledger path.
"""
import copy
import hashlib
import json
import os
import sqlite3
import subprocess
import sys
import threading
import time
import unittest
from pathlib import Path
from tempfile import TemporaryDirectory
from unittest.mock import patch

from federation_automation import capabilities, fixture_executor, remote_worker
from federation_automation.acceptance import accept
from federation_automation.remote_protocol import post_json
from federation_automation.core import Queue, READ, WRITE
from federation_automation.evidence import Signer, TrustedKeys, canonical
from federation_automation.hostkey import generate as generate_key
from federation_automation.remote_controller import RemoteController, make_server
from federation_automation.remote_worker import Worker
from federation_automation.receipts import Ledger

REPO = "AIFreedomTrustFederation/AIFT-OS"


def iso(epoch):
    return time.strftime("%Y-%m-%dT%H:%M:%SZ", time.gmtime(epoch))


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

    def request(self, method, path):
        raise AssertionError("fixture must not call GitHub: " + path)


class FixtureLifecycleTests(unittest.TestCase):
    def setUp(self):
        self.temp = TemporaryDirectory()
        self.addCleanup(self.temp.cleanup)
        self.root = Path(self.temp.name)
        self.keys = self.root / "keys"
        self.keys.mkdir()
        self.controller_trusted = self.root / "controller-trusted"
        self.worker_trusted = self.root / "worker-trusted"
        self.verifier_trusted = self.root / "verifier-trusted"
        for folder in (self.controller_trusted, self.worker_trusted, self.verifier_trusted):
            folder.mkdir()
        self.worker_key = generate_key(str(self.keys / "worker-a.pem"), "worker-a")
        self.verifier_key = generate_key(str(self.keys / "verifier-a.pem"), "verifier-a")
        (self.controller_trusted / "worker-a.pem").write_bytes(
            self.worker_key["public_pem"].encode())
        (self.controller_trusted / "verifier-a.pem").write_bytes(
            self.verifier_key["public_pem"].encode())
        (self.worker_trusted / "verifier-a.pem").write_bytes(
            self.verifier_key["public_pem"].encode())
        (self.verifier_trusted / "worker-a.pem").write_bytes(
            self.worker_key["public_pem"].encode())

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

        now = self.clock()
        evidence = hashlib.sha256(b"fixture-isolation-evidence").hexdigest()
        declaration = {
            "schema": capabilities.CAPABILITY_SCHEMA,
            "node_id": "fixture-node-a",
            "key_id": self.worker_key["key_id"],
            "trust_status": "trusted",
            "owner_consent": True,
            "observed_at": iso(now),
            "os": "linux",
            "arch": "x86_64",
            "cpu": 4,
            "memory_mb": 8192,
            "storage_mb": 100000,
            "accelerators": [],
            "inference": {"available": True, "backends": ["aetherion-local"],
                          "max_context_tokens": 8192},
            "isolation": {
                "verified": True,
                "method": "namespace+process-group",
                "observed_at": iso(now),
                "evidence_sha256": evidence,
                "attestation": None,
            },
            "supervision": {"systemd": True, "process_group": True, "containers": False},
            "persistence": {"durable_storage": True, "backup": True},
            "availability": {"restart": True, "health_probe": True},
            "recovery": {"checkpoint": True, "resume": True},
            "authorized_job_types": ["source_verify", "fixture_task"],
            "authorized_repos": [REPO],
            "resource_limits": {"max_memory_mb": 4096, "max_storage_mb": 10000,
                                "max_runtime_seconds": 300},
            "revoked_at": None,
        }
        isolation_statement = capabilities.isolation_statement(
            declaration, self.verifier_key["key_id"], "verified")
        declaration["isolation"]["attestation"] = {
            "statement": isolation_statement,
            "signature": Signer(self.verifier_key["private_key"]).sign(canonical(isolation_statement)),
        }
        self.declaration = declaration

        self.controller = RemoteController(
            str(self.root / "controller.db"), str(self.controller_trusted),
            github_factory=lambda repo: self.github,
            job_kinds=("source_verify", "fixture_task"), repos=(REPO,),
            lease_seconds=240, max_attempts=3, controller_id="fixture-controller",
            clock=self.clock)
        self.controller.ledger.db.row_factory = sqlite3.Row
        self.queue = self.controller.queue
        self.queue.set("paused", "0")
        self.server = make_server(self.controller, "127.0.0.1", 0)
        self.port = self.server.server_address[1]
        self.thread = threading.Thread(target=self.server.serve_forever, daemon=True)
        self.thread.start()
        self.addCleanup(self.server.shutdown)
        self.addCleanup(self.server.server_close)
        self.url = "http://127.0.0.1:%d" % self.port

        self.workspace = self.root / "workspace"
        self.workspace.mkdir()
        subprocess.run(["git", "init", "-q"], cwd=self.workspace, check=True)
        subprocess.run(["git", "config", "user.email", "fixture@example.invalid"],
                       cwd=self.workspace, check=True)
        subprocess.run(["git", "config", "user.name", "AIFT Fixture"], cwd=self.workspace, check=True)
        (self.workspace / "check.py").write_text(
            "import pathlib\n"
            "content = pathlib.Path('feature.txt').read_text()\n"
            "assert content == 'fixture\\n', content\n"
            "print('TOTAL=1 PASSED=1 FAILED=0 SKIPPED=0')\n"
        )
        subprocess.run(["git", "add", "check.py"], cwd=self.workspace, check=True)
        subprocess.run(["git", "commit", "-qm", "base"], cwd=self.workspace, check=True)
        self.base = subprocess.check_output(["git", "rev-parse", "HEAD"],
                                           cwd=self.workspace, text=True).strip()
        self.payload = {
            "repo": REPO,
            "head": self.base,
            "workspace": str(self.workspace),
            "task_id": "fixture-1",
            "requirements": {
                "schema": capabilities.REQUIREMENT_SCHEMA,
                "job_type": "fixture_task",
                "repository": REPO,
                "os": "linux",
                "arch": "x86_64",
                "cpu": 1,
                "memory_mb": 256,
                "storage_mb": 64,
                "accelerators": [],
                "inference": False,
                "isolation": True,
                "supervision": ["process_group"],
                "persistence": True,
                "availability": True,
                "recovery": True,
                "resource_limits": {"max_memory_mb": 1024, "max_storage_mb": 1024,
                                    "max_runtime_seconds": 30},
            },
            "change": {"path": "feature.txt", "content": "fixture\n"},
            "test_command": [sys.executable, "check.py"],
            "verifier": {
                "key_path": self.verifier_key["private_key"],
                "trusted_dir": str(self.verifier_trusted),
                "key_id": self.verifier_key["key_id"],
                "host_id": "verifier-a",
            },
        }
        self.assertTrue(self.queue.enqueue("fixture-1", "fixture_task", self.payload))

    def run_fixture_worker(self):
        def fake_run_process(command, payload, renew, timeout=300, heartbeat=30):
            renew()
            outcome = fixture_executor.run_fixture_task(
                payload["job"], payload["lease"], payload["control"])
            return {"ok": True, "outcome": outcome}

        worker = Worker(
            self.url, "worker-a", self.worker_key["private_key"], repos=(REPO,),
            job_kinds=("source_verify", "fixture_task"), lease_seconds=240,
            renew_seconds=30, timeout=30, allow_http=True, interval=1, once=True,
            clock=self.clock, capabilities=self.declaration,
            capabilities_observed_at=self.clock(),
            trusted_keys_dir=str(self.worker_trusted))
        with patch.object(remote_worker, "run_process", fake_run_process):
            return worker.run_once()

    def make_worker(self, worker_id, key, declaration, trusted_dir, observed_at=None):
        return Worker(
            self.url, worker_id, key["private_key"], repos=(REPO,),
            job_kinds=("source_verify", "fixture_task"), lease_seconds=240,
            renew_seconds=30, timeout=30, allow_http=True, interval=1, once=True,
            clock=self.clock, capabilities=declaration,
            capabilities_observed_at=(self.clock() if observed_at is None else observed_at),
            trusted_keys_dir=str(trusted_dir))

    def default_fake(self, command, payload, renew, timeout=300, heartbeat=30):
        renew()
        outcome = fixture_executor.run_fixture_task(
            payload["job"], payload["lease"], payload["control"])
        return {"ok": True, "outcome": outcome}

    def run_worker(self, worker, fake=None):
        if fake is None:
            fake = self.default_fake
        with patch.object(remote_worker, "run_process", fake):
            return worker.run_once()

    def worker_declaration(self, worker_id, key):
        declaration = copy.deepcopy(self.declaration)
        declaration["node_id"] = worker_id
        declaration["key_id"] = key["key_id"]
        statement = capabilities.isolation_statement(
            declaration, self.verifier_key["key_id"], "verified")
        declaration["isolation"]["attestation"] = {
            "statement": statement,
            "signature": Signer(self.verifier_key["private_key"]).sign(canonical(statement)),
        }
        return declaration

    def ledger_pass_workers(self):
        ledger = Ledger(str(self.root / "controller.db"), clock=self.clock)
        ledger.db.row_factory = sqlite3.Row
        workers = []
        for row in ledger.db.execute("SELECT body FROM receipts").fetchall():
            receipt = json.loads(row["body"])
            if receipt.get("classification") == "PASS":
                workers.append(receipt.get("worker"))
        return workers

    def test_unauthorized_or_untrusted_worker_cannot_execute_fixture(self):
        unauthorized = copy.deepcopy(self.declaration)
        unauthorized["authorized_job_types"] = ["source_verify"]
        statement = capabilities.isolation_statement(
            unauthorized, self.verifier_key["key_id"], "verified")
        unauthorized["isolation"]["attestation"] = {
            "statement": statement,
            "signature": Signer(self.verifier_key["private_key"]).sign(canonical(statement)),
        }
        worker = self.make_worker("worker-a", self.worker_key, unauthorized,
                                 self.worker_trusted)
        self.assertEqual(self.run_worker(worker), 0)
        job = self.queue.db.execute("SELECT * FROM jobs WHERE id='fixture-1'").fetchone()
        self.assertEqual(job["state"], "queued")
        self.assertIsNone(job["result"])
        self.assertEqual(self.ledger_pass_workers(), [])

        untrusted_key = generate_key(str(self.keys / "untrusted.pem"), "untrusted")
        untrusted_trusted = self.root / "untrusted-trusted"
        untrusted_trusted.mkdir()
        (untrusted_trusted / "verifier-a.pem").write_bytes(
            self.verifier_key["public_pem"].encode())
        untrusted_declaration = self.worker_declaration("untrusted", untrusted_key)
        untrusted = self.make_worker("untrusted", untrusted_key, untrusted_declaration,
                                    untrusted_trusted)
        self.assertEqual(self.run_worker(untrusted), 2)
        job = self.queue.db.execute("SELECT * FROM jobs WHERE id='fixture-1'").fetchone()
        self.assertEqual(job["state"], "queued")
        self.assertIsNone(job["result"])
        self.assertEqual(self.ledger_pass_workers(), [])

    def test_revoked_worker_midflight_cannot_complete_and_other_node_completes(self):
        def revoked_fake(command, payload, renew, timeout=300, heartbeat=30):
            renew()
            with self.queue.db:
                self.queue.db.execute(
                    "UPDATE workers SET revoked_at=?, status='revoked' WHERE worker_id='worker-a'",
                    (self.clock(),))
            outcome = fixture_executor.run_fixture_task(
                payload["job"], payload["lease"], payload["control"])
            return {"ok": True, "outcome": outcome}

        worker_a = self.make_worker("worker-a", self.worker_key, self.declaration,
                                   self.worker_trusted)
        self.assertEqual(self.run_worker(worker_a, revoked_fake), 1)
        # The failed attempt leaves the job running until the queue lease
        # expires; the recovery pass reclaims it on another eligible node.
        self.clock.advance(241)

        worker_b_key = generate_key(str(self.keys / "worker-b.pem"), "worker-b")
        (self.controller_trusted / "worker-b.pem").write_bytes(
            worker_b_key["public_pem"].encode())
        (self.verifier_trusted / "worker-b.pem").write_bytes(
            worker_b_key["public_pem"].encode())
        self.controller.trusted = TrustedKeys.from_dir(str(self.controller_trusted))
        worker_b_trusted = self.root / "worker-b-trusted"
        worker_b_trusted.mkdir()
        (worker_b_trusted / "verifier-a.pem").write_bytes(
            self.verifier_key["public_pem"].encode())
        worker_b = self.make_worker("worker-b", worker_b_key,
                                   self.worker_declaration("worker-b", worker_b_key),
                                   worker_b_trusted)
        self.assertEqual(self.run_worker(worker_b), 0)
        job = self.queue.db.execute("SELECT * FROM jobs WHERE id='fixture-1'").fetchone()
        self.assertEqual(job["state"], "done")
        self.assertEqual(json.loads(job["result"])["verifier"]["host_id"], "verifier-a")
        self.assertIn("worker-b", self.ledger_pass_workers())
        self.assertNotIn("worker-a", self.ledger_pass_workers())

    def test_stale_revision_at_write_is_rejected_without_receipt(self):
        class StaleControl:
            def __init__(self, lease_nonce, workspace):
                self.lease_nonce = lease_nonce
                self.workspace = workspace
                self.calls = 0

            def __call__(self):
                self.calls += 1
                if self.calls == 1:
                    subprocess.run(["git", "-C", self.workspace, "commit",
                                    "--allow-empty", "-qm", "stale-revision"],
                                   check=True)
                return {"ok": True}

        def stale_fake(command, payload, renew, timeout=300, heartbeat=30):
            renew()
            control = StaleControl(payload["control"]["lease_nonce"], self.workspace)
            outcome = fixture_executor.run_fixture_task(
                payload["job"], payload["lease"], control)
            return {"ok": True, "outcome": outcome}

        worker = self.make_worker("worker-a", self.worker_key, self.declaration,
                                 self.worker_trusted)
        self.assertEqual(self.run_worker(worker, stale_fake), 1)
        job = self.queue.db.execute("SELECT * FROM jobs WHERE id='fixture-1'").fetchone()
        self.assertNotEqual(job["state"], "done")
        self.assertIsNone(job["result"])
        self.assertEqual(self.ledger_pass_workers(), [])

    def test_duplicate_finish_does_not_double_credit(self):
        captured = {}
        original_finish = Worker.finish

        def capturing_finish(self, job_id, attempt, lease_nonce, receipt, evidence,
                             result, verifier_attestation=None):
            captured["body"] = {
                "worker_id": self.worker_id, "job_id": job_id, "attempt": attempt,
                "lease_nonce": lease_nonce, "receipt": receipt, "evidence": evidence,
                "result": result,
            }
            if verifier_attestation is not None:
                captured["body"]["verifier_attestation"] = verifier_attestation
            return original_finish(self, job_id, attempt, lease_nonce, receipt, evidence,
                                   result, verifier_attestation)

        with patch.object(Worker, "finish", capturing_finish):
            self.assertEqual(self.run_fixture_worker(), 0)
        response, error = post_json(self.url, "/v1/finish", captured["body"],
                                   self.worker_key["private_key"], allow_http=True)
        self.assertTrue(error is not None or response.get("status") != "done")
        self.assertEqual(self.ledger_pass_workers(), ["worker-a"])

    def test_complete_fixture_lifecycle_receipt_verifier_and_ledger(self):
        self.assertEqual(self.run_fixture_worker(), 0)
        job = self.queue.db.execute("SELECT * FROM jobs WHERE id='fixture-1'").fetchone()
        self.assertEqual(job["state"], "done")
        result = json.loads(job["result"])
        self.assertEqual(result["outcome"], "verified")
        self.assertNotEqual(result["result_sha"], result["base_sha"])
        self.assertEqual(result["changed_files"], ["feature.txt"])
        self.assertEqual(result["tests"], {"total": 1, "passed": 1, "failed": 0, "skipped": 0})
        self.assertEqual(len(result["artifacts"]), 3)
        self.assertEqual(result["verifier"]["key_id"], self.verifier_key["key_id"])
        self.assertEqual(result["verifier"]["host_id"], "verifier-a")
        self.assertNotIn(self.verifier_key["private_key"], json.dumps(result))
        self.assertEqual((self.workspace / "feature.txt").read_text(), "fixture\n")
        self.assertEqual(
            subprocess.check_output(["git", "rev-parse", "HEAD"], cwd=self.workspace,
                                    text=True).strip(), result["result_sha"])

        ledger = Ledger(str(self.root / "controller.db"), clock=self.clock)
        ledger.db.row_factory = sqlite3.Row
        row = ledger.db.execute("SELECT body FROM receipts ORDER BY rowid DESC LIMIT 1").fetchone()
        self.assertIsNotNone(row)
        receipt = json.loads(row["body"])
        self.assertEqual(receipt["classification"], "PASS")
        self.assertEqual(receipt["operation"]["kind"], "repo_modification")
        self.assertEqual(receipt["source_sha"], self.base)
        self.assertEqual(receipt["result_sha"], result["result_sha"])
        self.assertEqual(receipt["changed_files"], ["feature.txt"])
        self.assertEqual(receipt["tests"], result["tests"])
        self.assertEqual(receipt["artifacts"], result["artifacts"])
        self.assertEqual(receipt["attestations"], result["attestations"])
        self.assertTrue(ledger.verify_chain())

        attestation_row = ledger.db.execute(
            "SELECT * FROM verifier_attestations WHERE receipt_digest=?",
            (receipt["digest"],)).fetchone()
        self.assertIsNotNone(attestation_row)
        self.assertEqual(attestation_row["verifier_key_id"], self.verifier_key["key_id"])
        statement = json.loads(attestation_row["statement"])
        self.assertEqual(statement["outcome"], "PASS")
        self.assertEqual(statement["result_sha"], result["result_sha"])
        self.assertEqual(statement["producer_key_id"], self.worker_key["key_id"])

        report = accept(str(self.root / "controller.db"), self.controller.trusted,
                        verifier_id="verifier-a",
                        attestations=[{"statement": statement,
                                       "signature": attestation_row["signature"]}])
        self.assertEqual(report["verdict"], "PASS")
        self.assertTrue(any(item["independent"] for item in report["authenticated"]))


if __name__ == "__main__":
    unittest.main()
