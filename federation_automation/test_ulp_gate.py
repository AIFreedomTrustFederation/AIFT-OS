"""Tests for the ULP-001 lease gate and its controller/worker wiring."""

import os
import tempfile
import unittest
from pathlib import Path

from federation_automation import ulp_gate
from federation_automation import remote_worker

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

    def test_worker_execute_gate_success_and_release(self):
        job = self.job("job-worker-1")
        parent = ulp_gate.acquire_parent(self.client, "worker-test", job)
        claim = {"ulps_parent": parent, "lease_nonce": "0" * 64, "github": {"token": "secret"}}
        worker = remote_worker.Worker(
            controller_url="http://127.0.0.1:1", worker_id="worker-test",
            key_path=str(Path(self.tmp.name) / "key.pem"),
            lease_seconds=240, renew_seconds=30, timeout=300,
        )
        worker.renew = lambda job_id, attempt, nonce: ({"status": "renewed"}, None)
        finish_calls = {"n": 0}

        def fake_finish(*args, **kwargs):
            finish_calls["n"] += 1
            return ({"status": "done"}, None)

        worker.finish = fake_finish
        original = remote_worker.run_process

        def fake_run(command, payload, renew, *args, **kwargs):
            renew()
            renew()
            return {"ok": True, "outcome": {"done": True}}

        remote_worker.run_process = fake_run
        self.addCleanup(setattr, remote_worker, "run_process", original)
        outcome, started, finished = worker._execute(job, claim)
        self.assertEqual(outcome, {"done": True})
        self.assertEqual(claim["github"]["token"], "")
        with self.assertRaises(ulp_gate.LeaseGateError):
            worker.last_ulps_lease.renew()  # attempt released after execution
        ulp_gate.release_parent(self.client, parent, "worker-test")

    def test_worker_execute_aborts_when_parent_lost_mid_execution(self):
        job = self.job("job-worker-2")
        parent = ulp_gate.acquire_parent(self.client, "worker-test", job)
        claim = {"ulps_parent": parent, "lease_nonce": "0" * 64, "github": {"token": "secret"}}
        worker = remote_worker.Worker(
            controller_url="http://127.0.0.1:1", worker_id="worker-test",
            key_path=str(Path(self.tmp.name) / "key.pem"),
            lease_seconds=240, renew_seconds=30, timeout=300,
        )
        worker.renew = lambda job_id, attempt, nonce: ({"status": "renewed"}, None)
        worker.finish = lambda *args, **kwargs: ({"status": "done"}, None)
        original = remote_worker.run_process

        def fake_run(command, payload, renew, *args, **kwargs):
            renew()
            ulp_gate.release_parent(self.client, parent, "worker-test")
            renew()  # must fail: parent gone
            return {"ok": True, "outcome": {"done": True}}

        remote_worker.run_process = fake_run
        self.addCleanup(setattr, remote_worker, "run_process", original)
        with self.assertRaises(remote_worker.Blocked):
            worker._execute(job, claim)
        with self.assertRaises(ulp_gate.LeaseGateError):
            worker.last_ulps_lease.renew()  # attempt released by the abort path
        try:
            ulp_gate.release_parent(self.client, parent, "worker-test")
        except ulp_gate.LeaseGateError:
            pass  # the fake already released it


if __name__ == "__main__":
    unittest.main()
