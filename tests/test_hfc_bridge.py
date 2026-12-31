import hashlib
import json
import os
from pathlib import Path
import subprocess
import sys
import tempfile
import time
import unittest
from unittest.mock import Mock, patch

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
from federation_automation import hfc_bridge
from federation_automation.receipts import SECRET, canonical, seal, stamp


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
        self.addCleanup(self.queue.db.close)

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
        # Keep the synthetic credential fixture in memory; store only a clean task.
        secret_path = self._write_task("04-secret.json", _make_task("t-sec"))

        outside = self.root / "outside.json"
        outside.write_text(json.dumps(_make_task("t-sym")), encoding="utf-8")
        (self.inbox / "05-symlink.json").symlink_to(outside)

        (self.inbox / "06-oversized.json").write_bytes(b" " * (MAX_TASK_BYTES + 1))

        original_read = hfc_bridge._read_regular_utf8

        def read_fixture(path, max_bytes):
            data = original_read(path, max_bytes)
            if path == secret_path:
                return json.dumps(secret_task).encode("utf-8")
            return data

        with patch.object(hfc_bridge, "_read_regular_utf8", side_effect=read_fixture):
            res = discover_tasks(self.inbox, queue=self.queue, node_role="cloud")
        self.assertEqual(res["admitted"], [])
        self.assertEqual(len(res["rejected"]), 6)
        self.assertEqual(self.queue.db.execute("SELECT COUNT(*) FROM jobs").fetchone()[0], 0)
        self.assertNotIn(secret_task["payload"]["note"], json.dumps(res))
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
            "pem": "-----BEGIN PRIVATE KEY-----\nSYNTHETIC-COMPLETE-KEY-BODY\n-----END PRIVATE KEY-----",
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
        self.assertNotIn("SYNTHETIC-COMPLETE-KEY-BODY", serialized)
        self.assertNotIn("END PRIVATE KEY", serialized)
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
                sys.executable, "-B", str(script),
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


    def test_report_redacts_structured_and_truncated_credentials(self):
        token = "ghp_" + "A1" * 18
        body = {
            "complete": "before -----BEGIN RSA PRIVATE KEY-----\nCOMPLETE-BODY\n-----END RSA PRIVATE KEY----- after",
            "truncated": "-----BEGIN PRIVATE KEY-----\nTRUNCATED-BODY",
            "password": "synthetic-password",
            "nested": [{"accessToken": "synthetic-access", "refresh_token": ["synthetic-refresh"]}],
            "tuple": ("operator@example.com", token),
            "header": "Authorization: Bearer synthetic-bearer-value",
            "url": "https://user:synthetic-url-password@example.com/path",
            "assignment": 'password="synthetic quoted password"',
            token: "dictionary key",
            "status": "healthy",
        }
        self.assertTrue(SECRET.search(token))
        report = prepare_redacted_report("cloud", "health", body)
        serialized = json.dumps(report)
        for value in (
            "COMPLETE-BODY", "TRUNCATED-BODY", "synthetic-password", "synthetic-access",
            "synthetic-refresh", "operator@example.com", token, "synthetic-bearer-value",
            "synthetic-url-password", "synthetic quoted password",
        ):
            self.assertNotIn(value, serialized)
        self.assertEqual(report["body"]["complete"], "before [REDACTED] after")
        self.assertEqual(report["body"]["status"], "healthy")
        result = deliver_report(report, state_dir=self.state, transport=LocalFolderTransport(self.out))
        self.assertEqual(json.loads(Path(result["destination"]).read_text()), report)

    def test_delivery_rechecks_redaction_even_with_recomputed_digest(self):
        transport = Mock()
        for field, value in (
            ("body", {"contact": "operator@example.com"}),
            ("body", {"password": "synthetic-password"}),
            ("observed_at", "/home/alice/private"),
            ("redacted", False),
            ("extra", "unexpected field"),
        ):
            with self.subTest(field=field, value=value):
                report = prepare_redacted_report("cloud", "health", {"status": "ok"})
                report[field] = value
                with self.assertRaises(Blocked):
                    deliver_report(seal(report), state_dir=self.state, transport=transport)
        transport.deliver.assert_not_called()
        with self.assertRaises(Blocked):
            prepare_redacted_report("cloud", "health", {}, observed_at="operator@example.com")
        with self.assertRaises(Blocked):
            prepare_redacted_report("cloud", "health", {"unsupported": {"a", "b"}})

    def test_discovery_isolates_malformed_and_ambiguous_tasks(self):
        invalid = [
            json.dumps(dict(_make_task("bad-kind"), kind=[])),
            json.dumps(dict(_make_task("bad-node"), node_role={})),
            "[" * 10000 + "]" * 10000,
            json.dumps(_make_task("duplicate"))[:-1] + ', "kind": "audit"}',
            json.dumps(_make_task("nonfinite", payload={"note": float("nan")})),
            json.dumps(_make_task("nested", payload={"note": {"unexpected": "value"}})),
            json.dumps(dict(_make_task("null-digest"), digest=None)),
        ]
        for idx, content in enumerate(invalid):
            (self.inbox / f"{idx:02d}.json").write_text(content, encoding="utf-8")
        self._write_task("99-valid.json", _make_task("valid"))
        result = discover_tasks(self.inbox, queue=self.queue, node_role="cloud")
        self.assertEqual(len(result["rejected"]), len(invalid))
        self.assertEqual([item["task_id"] for item in result["admitted"]], ["valid"])

    def test_delivery_creates_private_files_and_refuses_ledger_symlinks(self):
        report = prepare_redacted_report("cloud", "health", {"status": "ok"})
        previous = os.umask(0o022)
        try:
            original_read = hfc_bridge._read_regular_utf8
            modes = []

            def check_mode(path, max_bytes):
                modes.append(path.stat().st_mode & 0o777)
                return original_read(path, max_bytes)

            with patch.object(hfc_bridge, "_read_regular_utf8", side_effect=check_mode):
                result = deliver_report(report, state_dir=self.state, transport=LocalFolderTransport(self.out))
            self.assertEqual(Path(result["destination"]).stat().st_mode & 0o777, 0o600)
            self.assertTrue(modes)
            self.assertEqual(set(modes), {0o600})
            self.assertEqual((self.state / "delivered-digests.json").stat().st_mode & 0o777, 0o600)
        finally:
            os.umask(previous)

        victim = self.root / "victim"
        victim.write_text("unchanged", encoding="utf-8")
        other = prepare_redacted_report("cloud", "health", {"status": "other"})
        legacy_tmp = self.state / "delivered-digests.tmp"
        legacy_tmp.symlink_to(victim)
        deliver_report(other, state_dir=self.state, transport=LocalFolderTransport(self.out))
        self.assertEqual(victim.read_text(encoding="utf-8"), "unchanged")

        for idx, target in enumerate((victim, self.root / "missing")):
            state = self.root / f"unsafe-state-{idx}"
            state.mkdir()
            (state / "delivered-digests.json").symlink_to(target)
            transport = Mock()
            with self.assertRaises(Blocked):
                deliver_report(report, state_dir=state, transport=transport)
            transport.deliver.assert_not_called()

        state = self.root / "unsafe-lock"
        state.mkdir()
        (state / "delivery.lock").symlink_to(victim)
        transport = Mock()
        with self.assertRaises(Blocked):
            deliver_report(report, state_dir=state, transport=transport)
        transport.deliver.assert_not_called()
        self.assertEqual(victim.read_text(encoding="utf-8"), "unchanged")

    def _mock_cat_popen(self, data: bytes, returncode: int = 0):
        import io
        proc = Mock()
        proc.stdout = io.BytesIO(data)
        proc.stderr = io.BytesIO(b"")
        proc.wait.return_value = returncode
        return proc

    def test_rclone_rejects_parent_traversal_and_preserves_existing_objects(self):
        payload = b"redacted report"
        digest = hashlib.sha256(payload).hexdigest()
        with patch("federation_automation.hfc_bridge.shutil.which", return_value="/usr/bin/rclone"), \
                patch("federation_automation.hfc_bridge.subprocess.run") as run, \
                patch("federation_automation.hfc_bridge.subprocess.Popen",
                      side_effect=lambda *a, **kw: self._mock_cat_popen(payload)):
            run.return_value.returncode = 0
            for remote in ("aift-bridge:../outside", "aift-bridge:base/../outside"):
                with self.subTest(remote=remote), self.assertRaises(Blocked):
                    hfc_bridge.RcloneTransport(remote=remote).deliver("report.json", payload, digest)
            run.assert_not_called()
            destination = hfc_bridge.RcloneTransport(node_role="cloud").deliver("report.json", payload, digest)
            self.assertEqual(destination, DEFAULT_REMOTE + "/reports/published/cloud/report.json")
            self.assertIn("--immutable", run.call_args_list[0].args[0])

    def test_same_task_id_conflict_rejected_within_batch_and_across_restart(self):
        self._write_task("01-a.json", _make_task("same-id", payload={"repo": "AIFreedomTrustFederation/AIFT-OS", "note": "first"}))
        self._write_task("02-b.json", _make_task("same-id", payload={"repo": "AIFreedomTrustFederation/AIFT-OS", "note": "second"}))
        first = discover_tasks(self.inbox, queue=self.queue, node_role="cloud")
        self.assertEqual(len(first["admitted"]), 1)
        self.assertEqual(len(first["rejected"]), 1)
        self.assertIn("conflict", first["rejected"][0]["reason"].lower())
        self.assertEqual(self.queue.db.execute("SELECT COUNT(*) FROM jobs").fetchone()[0], 1)

        # Simulate restart by opening a fresh Queue handle on the same SQLite DB
        restarted = Queue(str(self.root / "queue.db"))
        self.addCleanup(restarted.db.close)
        (self.inbox / "02-b.json").unlink()
        self._write_task("03-c.json", _make_task("same-id", payload={"repo": "AIFreedomTrustFederation/AIFT-OS", "note": "third"}))
        second = discover_tasks(self.inbox, queue=restarted, node_role="cloud")
        self.assertEqual(second["admitted"], [])
        self.assertEqual(len(second["duplicates"]), 1)
        self.assertEqual(len(second["rejected"]), 1)
        self.assertIn("conflict", second["rejected"][0]["reason"].lower())
        self.assertEqual(restarted.db.execute("SELECT COUNT(*) FROM jobs").fetchone()[0], 1)

    def test_expiry_preserved_and_revalidated_on_claim_and_retry(self):
        now = [1_700_000_000.0]
        q = Queue(str(self.root / "clock-queue.db"), clock=lambda: now[0])
        self.addCleanup(q.db.close)
        q.set("paused", "0")

        # 1) Admitted with 3s TTL; expires before claim
        t1 = {
            "schema": TASK_SCHEMA,
            "task_id": "exp-claim",
            "node_role": "cloud",
            "kind": "audit",
            "repository": "AIFreedomTrustFederation/AIFT-OS",
            "payload": {"repo": "AIFreedomTrustFederation/AIFT-OS", "note": "short"},
            "expires_at": stamp(now[0] + 3),
        }
        t1["digest"] = hashlib.sha256(canonical(t1)).hexdigest()
        self._write_task("01-exp.json", t1)
        res = discover_tasks(self.inbox, queue=q, node_role="cloud", now=now[0])
        self.assertEqual(len(res["admitted"]), 1)
        now[0] += 10.0
        self.assertIsNone(q.claim())
        row = q.db.execute("SELECT state, result FROM jobs WHERE id='hfc:exp-claim'").fetchone()
        self.assertEqual(row["state"], "dead")
        self.assertIn("TaskExpired", row["result"])

        # 2) Admitted with 300s TTL; claimed, interrupted to retry, then expired before retry claim
        (self.inbox / "01-exp.json").unlink()
        t2 = {
            "schema": TASK_SCHEMA,
            "task_id": "exp-retry",
            "node_role": "cloud",
            "kind": "audit",
            "repository": "AIFreedomTrustFederation/AIFT-OS",
            "payload": {"repo": "AIFreedomTrustFederation/AIFT-OS", "note": "retry-exp"},
            "expires_at": stamp(now[0] + 300),
        }
        t2["digest"] = hashlib.sha256(canonical(t2)).hexdigest()
        self._write_task("02-retry.json", t2)
        res2 = discover_tasks(self.inbox, queue=q, node_role="cloud", now=now[0])
        self.assertEqual(len(res2["admitted"]), 1)
        claimed = q.claim()
        self.assertIsNotNone(claimed)
        self.assertEqual(claimed["id"], "hfc:exp-retry")
        # Advance past both 240s lease and 300s task expiry
        now[0] += 350.0
        self.assertIsNone(q.claim())
        row2 = q.db.execute("SELECT state, result FROM jobs WHERE id='hfc:exp-retry'").fetchone()
        self.assertEqual(row2["state"], "dead")
        self.assertIn("TaskExpired", row2["result"])

    def test_write_capable_doc_format_authorization_boundary(self):
        doc_payload = {"repo": "AIFreedomTrustFederation/AIFT-OS", "path": "docs/guide.md"}
        # Digest-less doc_format must be rejected even with operator_local + authorizer
        self._write_task("01-nodigest.json", _make_task("doc-nodigest", kind="doc_format",
                                                        payload=doc_payload, with_digest=False))
        self._write_task("02-digested.json", _make_task("doc-digested", kind="doc_format",
                                                        payload=doc_payload, with_digest=True))

        # Default untrusted_remote rejects both even if a write_authorizer is supplied
        untrusted = discover_tasks(self.inbox, queue=self.queue, node_role="cloud",
                                   write_authorizer=lambda _t: True)
        self.assertEqual(untrusted["admitted"], [])
        self.assertEqual(len(untrusted["rejected"]), 2)

        # operator_local without write_authorizer rejects both
        no_auth = discover_tasks(self.inbox, queue=self.queue, node_role="cloud",
                                 source_trust="operator_local")
        self.assertEqual(no_auth["admitted"], [])
        self.assertEqual(len(no_auth["rejected"]), 2)

        # operator_local with denying write_authorizer rejects both
        denied = discover_tasks(self.inbox, queue=self.queue, node_role="cloud",
                                source_trust="operator_local", write_authorizer=lambda _t: False)
        self.assertEqual(denied["admitted"], [])
        self.assertEqual(len(denied["rejected"]), 2)

        # operator_local with approving native write_authorizer admits only the digested task
        approved = discover_tasks(self.inbox, queue=self.queue, node_role="cloud",
                                  source_trust="operator_local", write_authorizer=lambda _t: True)
        self.assertEqual([item["task_id"] for item in approved["admitted"]], ["doc-digested"])
        self.assertEqual(len(approved["rejected"]), 1)

    def test_dry_run_without_queue_reports_validated_not_admitted(self):
        for i in range(3):
            self._write_task(f"0{i}.json", _make_task(f"dry-{i}", node_role="cloud"))
        res = discover_tasks(self.inbox, queue=None, node_role="cloud")
        self.assertFalse(res["queue_attached"])
        self.assertEqual(len(res["validated"]), 3)
        self.assertEqual(res["admitted"], [])
        self.assertEqual(self.queue.db.execute("SELECT COUNT(*) FROM jobs").fetchone()[0], 0)

        script = Path(__file__).resolve().parents[1] / "scripts/aift_node_handoff.py"
        env = {"PATH": "/usr/bin:/bin", "HOME": str(self.root)}
        proc = subprocess.run(
            [sys.executable, "-B", str(script), "--node", "cloud", "--discover-tasks", str(self.inbox)],
            env=env, capture_output=True, text=True, check=False,
        )
        self.assertEqual(proc.returncode, 0, proc.stderr)
        self.assertIn("TASKS_VALIDATED=3", proc.stdout)
        self.assertIn("TASKS_ADMITTED=0", proc.stdout)

    def test_rclone_published_role_paths_override_no_duplicates_and_bounded_readback(self):
        for role in ("termux", "cloud"):
            report = prepare_redacted_report(role, "health", {"status": "ok"})
            encoded = (json.dumps(report, indent=2, sort_keys=True, allow_nan=False) + "\n").encode("utf-8")
            with patch("federation_automation.hfc_bridge.shutil.which", return_value="/usr/bin/rclone"), \
                    patch("federation_automation.hfc_bridge.subprocess.run") as run, \
                    patch("federation_automation.hfc_bridge.subprocess.Popen",
                          side_effect=lambda *a, **kw: self._mock_cat_popen(encoded)):
                run.return_value.returncode = 0
                result = deliver_report(
                    report,
                    state_dir=self.root / f"state-{role}",
                    transport=hfc_bridge.RcloneTransport(),
                    tag="20261231T080000Z",
                )
                self.assertTrue(result["destination"].startswith(
                    f"{DEFAULT_REMOTE}/reports/published/{role}/AIFT-HFC-REPORT-{role}-"
                ))

        # Explicit override and no duplicate folders when remote already includes subdir
        payload = b"ok-report"
        digest = hashlib.sha256(payload).hexdigest()
        with patch("federation_automation.hfc_bridge.shutil.which", return_value="/usr/bin/rclone"), \
                patch("federation_automation.hfc_bridge.subprocess.run") as run, \
                patch("federation_automation.hfc_bridge.subprocess.Popen",
                      side_effect=lambda *a, **kw: self._mock_cat_popen(payload)):
            run.return_value.returncode = 0
            override_dest = hfc_bridge.RcloneTransport(
                subdir="/custom/override/", node_role="cloud"
            ).deliver("r.json", payload, digest)
            self.assertEqual(override_dest, f"{DEFAULT_REMOTE}/custom/override/r.json")

            nodup_dest = hfc_bridge.RcloneTransport(
                remote=f"{DEFAULT_REMOTE}/reports/published/cloud", node_role="cloud"
            ).deliver("r.json", payload, digest)
            self.assertEqual(nodup_dest, f"{DEFAULT_REMOTE}/reports/published/cloud/r.json")

        # Oversized readback must be rejected before hashing
        oversized = b"x" * (hfc_bridge.MAX_REPORT_BYTES + 10)
        cat_proc = self._mock_cat_popen(oversized)
        with patch("federation_automation.hfc_bridge.shutil.which", return_value="/usr/bin/rclone"), \
                patch("federation_automation.hfc_bridge.subprocess.run") as run, \
                patch("federation_automation.hfc_bridge.subprocess.Popen", return_value=cat_proc):
            run.return_value.returncode = 0
            with self.assertRaisesRegex(Blocked, "size limit"):
                hfc_bridge.RcloneTransport(node_role="cloud").deliver("r.json", payload, digest)
            cat_proc.kill.assert_called_once()

if __name__ == "__main__":
    unittest.main()
