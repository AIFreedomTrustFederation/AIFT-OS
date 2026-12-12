"""Hosted smoke: real signed protocol, subprocess and GitHub read; one runner only."""
import hashlib
import json
import os
from pathlib import Path
import subprocess
import sys
import threading
from tempfile import TemporaryDirectory
import unittest

from federation_automation.core import APP_ID, App, GitHub, Queue
from federation_automation.evidence import verify_statement
from federation_automation.hostkey import generate
from federation_automation.remote_controller import RemoteController, make_server

REPO = "AIFreedomTrustFederation/AIFT-OS"


class HostedRemoteWorker(unittest.TestCase):
    def test_live_source_read_signed_receipt_and_revocation(self):
        mode = os.environ.get("AIFT_HOSTED_AUTH_MODE", "workflow")
        self.assertIn(mode, ("workflow", "app"))
        token = os.environ.pop("AIFT_HOSTED_GITHUB_TOKEN", "")
        pem = os.environ.pop("AIFT_HOSTED_APP_PEM", "")
        if mode == "app":
            self.assertTrue(pem, "Existing Federation App credential required")
            self.assertFalse(token, "App acceptance must not fall back to workflow credentials")
        else:
            self.assertTrue(token, "Read-only hosted workflow token required")
            self.assertFalse(pem, "Workflow acceptance must not receive the App private key")
        self.assertEqual(os.environ.get("GITHUB_REPOSITORY"), REPO)
        head = subprocess.check_output(["git", "rev-parse", "HEAD"], text=True).strip()
        self.assertEqual(head, os.environ.get("EXPECTED_SHA"))
        data = subprocess.check_output(["git", "show", "HEAD:README.md"])
        payload = {"repo": REPO, "head": head, "path": "README.md",
                   "sha256": hashlib.sha256(data).hexdigest()}

        def github_for(repo):
            if repo != REPO:
                raise ValueError("Unexpected repository")
            return GitHub(token)

        with TemporaryDirectory() as directory:
            root = Path(directory)
            trusted = root / "trusted"
            trusted.mkdir(mode=0o700)
            key = root / "worker.pem"
            public = trusted / "ci-worker.pem"
            public.write_text(generate(str(key), "ci-worker")["public_pem"])
            db = str(root / "controller.db")
            app = None
            if mode == "app":
                self.assertEqual(os.environ.get("GITHUB_REF"), "refs/heads/main")
                self.assertIn(os.environ.get("GITHUB_EVENT_NAME"), ("push", "workflow_dispatch"))
                app_key = root / "app.pem"
                fd = os.open(app_key, os.O_WRONLY | os.O_CREAT | os.O_EXCL, 0o600)
                with os.fdopen(fd, "w") as stream:
                    stream.write(pem)
                    if not pem.endswith("\n"):
                        stream.write("\n")
                del pem
                app = App(str(app_key))
                meta, installation = app.identify()
                self.assertEqual(meta.get("id"), APP_ID)
                self.assertEqual(installation.get("account", {}).get("login"),
                                 "AIFreedomTrustFederation")
            controller = RemoteController(db, str(trusted), app=app,
                                          github_factory=github_for if mode == "workflow" else None,
                                          repos=(REPO,), controller_id="ci-controller")
            queue = Queue(db)
            queue.set("paused", "0")
            self.assertTrue(queue.enqueue("hosted-source", "source_verify", payload))
            server = make_server(controller, "127.0.0.1", 0)
            thread = threading.Thread(target=server.serve_forever, daemon=True)
            thread.start()
            command = [
                sys.executable, "-B", "-m", "federation_automation.remote_worker",
                "--controller-url", f"http://127.0.0.1:{server.server_address[1]}",
                "--worker-id", "ci-worker", "--key", str(key), "--repo", REPO,
                "--once", "--allow-http", "--timeout", "90",
            ]
            try:
                self.assertEqual(subprocess.run(command, timeout=120).returncode, 0)
                job = queue.db.execute("SELECT * FROM jobs WHERE id='hosted-source'").fetchone()
                self.assertEqual(job["state"], "done")
                self.assertEqual(job["attempts"], 1)
                self.assertEqual(json.loads(job["result"])["outcome"], "verified")
                self.assertTrue(controller.ledger.verify_chain())
                receipt_row = controller.ledger.db.execute(
                    "SELECT classification, body FROM receipts").fetchone()
                self.assertEqual(receipt_row[0], "PASS")
                receipt = json.loads(receipt_row[1])
                evidence = controller.ledger.db.execute(
                    "SELECT statement, signature FROM operation_evidence WHERE execution_id=?",
                    (receipt["execution_id"],)).fetchone()
                self.assertIsNotNone(evidence)
                self.assertEqual(verify_statement(json.loads(evidence[0]), evidence[1],
                                                  controller.trusted, receipt), [])
                public.unlink()
                self.assertEqual(subprocess.run(command, timeout=30).returncode, 2)
                self.assertEqual(controller.ledger.db.execute(
                    "SELECT count(*) FROM receipts").fetchone()[0], 1)
                print("HOSTED_SIGNED_WORKER_LIVE_GITHUB_READ: PASS")
                print("HOSTED_WORKER_REVOCATION: PASS")
                print("APP_5861093_AUTH: " + ("PASS" if mode == "app" else "NOT_TESTED"))
                print("CROSS_HOST: NOT_TESTED")
            finally:
                server.shutdown()
                server.server_close()
                thread.join(timeout=5)
                queue.db.close()
                controller.queue.db.close()
                controller.ledger.db.close()


if __name__ == "__main__":
    unittest.main()
