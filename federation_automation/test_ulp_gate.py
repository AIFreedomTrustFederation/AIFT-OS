"""Tests for the ULP-001 lease gate and its controller/worker wiring."""

import os
import tempfile
import unittest
from pathlib import Path
from unittest.mock import patch

from federation_automation import ulp_gate
from federation_automation import remote_worker
from federation_automation.hostkey import generate

CLI = os.environ.get("AIFT_MONOLITHIC0DE_CLI") or (
    "/opt/data/aift/monolithic0de-cli"
    if Path("/opt/data/aift/monolithic0de-cli").exists() else None
)


@unittest.skipUnless(CLI, "monolithic0de CLI not available")
class UlpGateTests(unittest.TestCase):
    def setUp(self):
        self.tmp = tempfile.TemporaryDirectory()
        self.addCleanup(self.tmp.cleanup)
        self.state_dir = str(Path(self.tmp.name) / "state")
        os.environ["AIFT_MONOLITHIC0DE_CLI"] = CLI
        os.environ["AIFT_MONOLITHIC0DE_DIR"] = self.state_dir
        self.client = ulp_gate.get_client()

    def job(self, job_id="job-gate-1", sha="deadbeef"):
        return {"id": job_id, "kind": "test", "attempts": 0, "payload": {"sha": sha}}

    def test_parent_attempt_gate_fails_closed_after_parent_release(self):
        job = self.job()
        parent = ulp_gate.acquire_parent(self.client, "worker-test", job)
        lease = ulp_gate.JobLease.acquire(self.client, "worker-test", job, parent=parent)
        self.assertEqual(lease.attempt["scope"], parent["scope"] + "/worker")
        self.assertTrue(lease.check()["allowed"])
        lease.renew()
        self.assertTrue(lease.check()["allowed"])
        ulp_gate.release_parent(self.client, parent, "worker-test")
        with self.assertRaises(ulp_gate.LeaseGateError):
            lease.renew()
        lease.release_attempt()

    def test_controller_parent_renew_and_release(self):
        job = self.job("job-parent-1")
        parent = ulp_gate.acquire_parent(self.client, "worker-test", job)
        renewed = ulp_gate.renew_parent(self.client, parent, "worker-test")
        self.assertEqual(renewed["id"], parent["id"])
        ulp_gate.release_parent(self.client, parent, "worker-test")
        with self.assertRaises(ulp_gate.LeaseGateError):
            ulp_gate.renew_parent(self.client, parent, "worker-test")

    def test_run_gate_releases_attempt_and_aborts_on_parent_loss(self):
        job = self.job("job-gate-2")
        parent = ulp_gate.acquire_parent(self.client, "worker-test", job)
        sink = []
        seen = []

        def execute(renew):
            renew()
            seen.append("renewed")
            return "ok"

        result = ulp_gate.run_with_ulp_gate(
            self.client, "worker-test", job, execute, parent=parent, lease_sink=sink,
        )
        self.assertEqual(result, "ok")
        self.assertEqual(seen, ["renewed"])
        self.assertEqual(len(sink), 1)
        with self.assertRaises(ulp_gate.LeaseGateError):
            sink[0].renew()  # the helper released the attempt
        ulp_gate.release_parent(self.client, parent, "worker-test")

    def worker_fixture(self, job_id):
        job = {
            "id": job_id, "kind": "source_verify", "attempts": 0,
            "sha": "a" * 40,
            "payload": {"repo": "AIFreedomTrustFederation/AIFT-OS",
                        "head": "a" * 40, "path": "go.mod", "sha256": "b" * 64},
        }
        parent = ulp_gate.acquire_parent(self.client, "worker-test", job)
        claim = {"status": "claimed", "job": job, "ulps_parent": parent,
                 "lease_nonce": "0" * 64, "github": {"token": "fixture-token"}}
        key = str(Path(self.tmp.name) / "key.pem")
        generate(key, "worker-test")
        worker = remote_worker.Worker(
            controller_url="http://127.0.0.1:1", worker_id="worker-test",
            key_path=key, lease_seconds=240, renew_seconds=30, timeout=300,
            once=True,
        )
        worker.enroll = lambda: ({"status": "enrolled"}, None)
        worker.claim = lambda: (claim, None)
        worker.renew = lambda *args: ({"status": "renewed"}, None)
        return worker, claim, parent

    def test_worker_execute_gate_success_and_release(self):
        worker, claim, parent = self.worker_fixture("job-worker-1")
        # A stale reference must never be released instead of the new attempt.
        old_job = self.job("previous-job")
        old_parent = ulp_gate.acquire_parent(self.client, "worker-test", old_job)
        old_lease = ulp_gate.JobLease.acquire(
            self.client, "worker-test", old_job, parent=old_parent)
        self.addCleanup(old_lease.release_parent)
        self.addCleanup(old_lease.release_attempt)
        worker.last_ulps_lease = old_lease
        finish_calls = []

        def fake_finish(job, response, outcome, started, finished):
            self.assertEqual(outcome, {"done": True})
            self.assertTrue(worker.last_ulps_lease.check()["allowed"])
            finish_calls.append(worker.last_ulps_lease.attempt["id"])
            return {"classification": "PASS", "receipt_digest": "fixture"}

        def fake_run(command, payload, renew, *args, **kwargs):
            renew()
            renew()
            return {"ok": True, "outcome": {"done": True}}

        worker._finish = fake_finish
        with patch.object(remote_worker, "run_process", side_effect=fake_run):
            self.assertEqual(worker.run_once(), 0)
        self.assertEqual(len(finish_calls), 1)
        self.assertEqual(claim["github"]["token"], "")
        self.assertTrue(old_lease.check()["allowed"])
        self.assertEqual(self.client.inspect(finish_calls[0])["state"], "released")
        with self.assertRaises(ulp_gate.LeaseGateError):
            worker.last_ulps_lease.renew()
        ulp_gate.release_parent(self.client, parent, "worker-test")

    def test_worker_execute_aborts_when_parent_lost_mid_execution(self):
        worker, claim, parent = self.worker_fixture("job-worker-2")

        def fake_run(command, payload, renew, *args, **kwargs):
            renew()
            ulp_gate.release_parent(self.client, parent, "worker-test")
            renew()  # must fail: parent gone
            self.fail("execution continued after loss of parent authority")

        original_release = ulp_gate.JobLease.release_attempt
        with patch.object(remote_worker, "run_process", side_effect=fake_run), \
                patch.object(worker, "_finish") as finish, \
                patch.object(ulp_gate.JobLease, "release_attempt", autospec=True,
                             side_effect=original_release) as release:
            self.assertEqual(worker.run_once(), 1)
            finish.assert_not_called()
            release.assert_called_once_with(worker.last_ulps_lease)

        self.assertEqual(claim["github"]["token"], "")
        # A revoked parent denies mutation even if child cleanup must await expiry.
        with self.assertRaises(ulp_gate.LeaseGateError):
            worker.last_ulps_lease.check()
        with self.assertRaises(ulp_gate.LeaseGateError):
            worker.last_ulps_lease.renew()


if __name__ == "__main__":
    unittest.main()
