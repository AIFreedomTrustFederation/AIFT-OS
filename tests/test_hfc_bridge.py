import hashlib
import json
from pathlib import Path
import subprocess
import sys
import tempfile
import time
import unittest

from federation_automation.core import Blocked, Queue
from federation_automation.hfc_bridge import (
    DEFAULT_REMOTE,
    LocalFolderTransport,
    MAX_TASK_BYTES,
    MAX_TASK_FILES,
    REPORT_SCHEMA,
    TASK_SCHEMA,
    deliver_report,
    discover_tasks,
    prepare_redacted_report,
)
from federation_automation.receipts import canonical, stamp


def _make_task(task_id="task-001", node_role="cloud", kind="audit",
               repo="AIFreedomTrustFederation/AIFT-OS", payload=None,
               expires_offset=3600, with_digest=True):
    obj = {
        "schema": TASK_SCHEMA,
        "task_id": task_id,
        "node_role": node_role,
        "kind": kind,
        "repository": repo,
        "payload": payload if payload is not None else {"repo": repo, "note": "bounded check"},
        "expires_at": stamp(time.time() + expires_offset),
    }
    if with_digest:
        obj["digest"] = hashlib.sha256(canonical(obj)).hexdigest()
    return obj


class HfcBridgeTest(unittest.TestCase):
    def setUp(self):
        self.temp = tempfile.TemporaryDirectory()
        self.addCleanup(self.temp.cleanup)
        self.root = Path(self.temp.name).resolve()
        self.inbox = self.root / "inbox"
        self.inbox.mkdir()
        self.state = self.root / "state"
        self.out = self.root / "reports"
        self.queue = Queue(str(self.root / "queue.db"))

    def _write_task(self, name, obj):
        path = self.inbox / name
        path.write_text(json.dumps(obj), encoding="utf-8")
        return path

    def test_discover_admits_valid_task_and_deduplicates_in_core_queue(self):
        self._write_task("01.json", _make_task("t-valid-1"))
        first = discover_tasks(self.inbox, queue=self.queue, node_role="cloud")
        self.assertEqual(len(first["admitted"]), 1)
        self.assertEqual(first["duplicates"], [])
        self.assertEqual(first["rejected"], [])

        second = discover_tasks(self.inbox, queue=self.queue, node_role="cloud")
        self.assertEqual(second["admitted"], [])
        self.assertEqual(len(second["duplicates"]), 1)
        self.assertEqual(second["rejected"], [])

    def test_discover_rejects_expired_tampered_disallowed_secret_and_symlink(self):
        self._write_task("01-expired.json", _make_task("t-exp", expires_offset=-60))

        tampered = _make_task("t-tamp")
        tampered["payload"]["note"] = "mutated"
        self._write_task("02-tampered.json", tampered)

        self._write_task("03-shell.json", _make_task("t-badkind", kind="shell_exec", with_digest=False))

        secret_task = _make_task("t-sec", payload={"repo": "AIFreedomTrustFederation/AIFT-OS",
                                                   "note": "ghp_1234567890abcdef1234567890abcdef1234"})
        self._write_task("04-secret.json", secret_task)

        outside = self.root / "outside.json"
        outside.write_text(json.dumps(_make_task("t-sym")), encoding="utf-8")
        (self.inbox / "05-symlink.json").symlink_to(outside)

        (self.inbox / "06-oversized.json").write_bytes(b" " * (MAX_TASK_BYTES + 1))

        res = discover_tasks(self.inbox, queue=self.queue, node_role="cloud")
        self.assertEqual(res["admitted"], [])
        self.assertEqual(len(res["rejected"]), 6)
        reasons = {item["file"]: item["reason"] for item in res["rejected"]}
        self.assertIn("expired", reasons["01-expired.json"].lower())
        self.assertIn("digest", reasons["02-tampered.json"].lower())
        self.assertIn("kind", reasons["03-shell.json"].lower())
        self.assertIn("credential", reasons["04-secret.json"].lower())
        self.assertIn("symlink", reasons["05-symlink.json"].lower())
        self.assertIn("size", reasons["06-oversized.json"].lower())

    def test_discover_enforces_bounded_limit_and_reports_truncation(self):
        for idx in range(MAX_TASK_FILES + 3):
            self._write_task(f"{idx:03d}.json", _make_task(f"t-{idx:03d}"))
        res = discover_tasks(self.inbox, queue=self.queue, limit=MAX_TASK_FILES + 10)
        self.assertTrue(res["truncated"])
        self.assertEqual(res["limit"], MAX_TASK_FILES)
        self.assertEqual(len(res["admitted"]), MAX_TASK_FILES)

    def test_redacted_report_scrubs_secrets_paths_emails_and_deduplicates_delivery(self):
        raw_body = {
            "summary": "Node check at /home/alice/secret-dir and /data/data/com.termux/files/home/.aift/key",
            "contact": "operator@example.com",
            "leak": "ghp_1234567890abcdef1234567890abcdef1234",
            "pem": "-----BEGIN PRIVATE KEY-----\nMIIE...\n-----END PRIVATE KEY-----",
            "ok_count": 4,
        }
        report = prepare_redacted_report("cloud", "source-inventory", raw_body)
        self.assertEqual(report["schema"], REPORT_SCHEMA)
        serialized = json.dumps(report)
        self.assertNotIn("alice", serialized)
        self.assertNotIn("com.termux", serialized)
        self.assertNotIn("operator@example.com", serialized)
        self.assertNotIn("ghp_", serialized)
        self.assertNotIn("BEGIN PRIVATE KEY", serialized)
        self.assertEqual(report["body"]["ok_count"], 4)

        transport = LocalFolderTransport(self.out)
        first = deliver_report(report, state_dir=self.state, transport=transport, tag="20261228T130000Z")
        self.assertEqual(first["status"], "delivered")
        delivered_file = Path(first["destination"])
        self.assertTrue(delivered_file.is_file())
        self.assertEqual(hashlib.sha256(delivered_file.read_bytes()).hexdigest(), first["file_sha256"])

        second = deliver_report(report, state_dir=self.state, transport=transport, tag="20261228T130100Z")
        self.assertEqual(second["status"], "duplicate_skipped")
        self.assertEqual(len(list(self.out.iterdir())), 1)

    def test_deliver_rejects_tampered_digest(self):
        report = prepare_redacted_report("termux", "health", {"status": "ok"})
        report["body"]["status"] = "tampered"
        with self.assertRaises(Blocked):
            deliver_report(report, state_dir=self.state, transport=LocalFolderTransport(self.out))

    def test_cli_discover_and_deliver_flags(self):
        self._write_task("01.json", _make_task("cli-task-1", node_role="cloud"))
        script = Path(__file__).resolve().parents[1] / "scripts/aift_node_handoff.py"
        env = {"PATH": "/usr/bin:/bin", "HOME": str(self.root)}
        proc = subprocess.run(
            [
                sys.executable, str(script),
                "--node", "cloud",
                "--discover-tasks", str(self.inbox),
                "--queue-db", str(self.root / "cli-queue.db"),
                "--deliver-report",
                "--report-target", str(self.out),
            ],
            env=env, capture_output=True, text=True, check=False,
        )
        self.assertEqual(proc.returncode, 0, proc.stderr)
        self.assertIn("TASKS_ADMITTED=1", proc.stdout)
        self.assertIn("REPORT_DELIVERY_STATUS=delivered", proc.stdout)
        self.assertEqual(len(list(self.out.iterdir())), 1)
        self.assertEqual(DEFAULT_REMOTE, "aift-bridge:AIFT-Federation-Bridge")


if __name__ == "__main__":
    unittest.main()
