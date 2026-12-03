"""V10.1 offline regressions: local Aetherion path, optional engine dispatch,
operation-bound evidence, idempotent proposal recovery, cross-host checkpoints
and independent host acceptance. No network beyond 127.0.0.1, no credentials."""
import base64
import hashlib
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
import json
import os
from pathlib import Path
import sqlite3
import subprocess
from tempfile import TemporaryDirectory
import threading
import unittest
from unittest.mock import patch

from federation_automation import evidence
from federation_automation.acceptance import accept
from federation_automation.checkpoint import export_checkpoint, import_checkpoint
from federation_automation.core import Blocked, Queue, READ, WRITE, inference_ok, work
from federation_automation.providers import (
    AetherionLocal, ExternalAPI, ProviderUnavailable, Registry, endpoint_ok,
)
from federation_automation import hostkey
from federation_automation.receipts import verify
from test_execution_receipts import NOW as RNOW, FakeEvidence, receipt as engine_receipt
from urllib.error import HTTPError
import io
from federation_automation.receipts import Ledger
from federation_automation.service import run_job
from federation_automation.supervisor import supervised_work

REPO = "AIFreedomTrustFederation/AIFT-OS"
KEY = "local-test-key-0123456789abcdef"


class FakeLlama:
    """Minimal llama-server stand-in bound to 127.0.0.1 on an ephemeral port."""

    def __init__(self, mode="ok", target="http://127.0.0.1:9"):
        self.mode, self.seen, self.target = mode, [], target
        outer = self

        class Handler(BaseHTTPRequestHandler):
            def log_message(self, *_):
                pass

            def _send(self, code, body, extra=()):
                data = body if isinstance(body, bytes) else json.dumps(body).encode()
                self.send_response(code)
                for k, v in extra:
                    self.send_header(k, v)
                self.send_header("Content-Length", str(len(data)))
                self.end_headers()
                self.wfile.write(data)

            def _auth(self):
                outer.seen.append((self.command, self.path, self.headers.get("Authorization")))
                if self.headers.get("Authorization") != "Bearer " + KEY:
                    self._send(401, {"error": "unauthorized"})
                    return False
                return True

            def do_GET(self):
                if self._auth():
                    self._send(200, {"status": "ok"})

            def do_POST(self):
                body = self.rfile.read(int(self.headers.get("Content-Length", "0")))
                if not self._auth():
                    return
                if outer.mode == "malformed":
                    return self._send(200, b"not json")
                if outer.mode == "redirect":
                    return self._send(302, b"", (("Location", outer.target + "/v1/chat/completions"),))
                if outer.mode == "huge":
                    return self._send(200, b"x" * (1024 * 1024 + 10))
                prompt = json.loads(body)["messages"][0]["content"]
                self._send(200, {"model": "qwen-research-eval", "choices": [
                    {"message": {"role": "assistant", "content": "local:" + prompt}}]})

        self.server = ThreadingHTTPServer(("127.0.0.1", 0), Handler)
        self.url = f"http://127.0.0.1:{self.server.server_address[1]}"
        threading.Thread(target=self.server.serve_forever, daemon=True).start()

    def close(self):
        self.server.shutdown()
        self.server.server_close()


class Base(unittest.TestCase):
    def setUp(self):
        temp = TemporaryDirectory()
        self.addCleanup(temp.cleanup)
        self.dir = Path(temp.name)
        self.key_file = self.dir / "api.key"
        self.key_file.write_text(KEY + "\n")
        os.chmod(self.key_file, 0o600)

    def server(self, mode="ok", **kw):
        fake = FakeLlama(mode, **kw)
        self.addCleanup(fake.close)
        return fake

    def ed25519(self, name="host"):
        path = self.dir / (name + ".pem")
        subprocess.run(["openssl", "genpkey", "-algorithm", "ed25519", "-out", str(path)],
                       check=True, stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL)
        os.chmod(path, 0o600)
        return evidence.Signer(str(path))


class EndpointAndProviderTests(Base):
    def test_only_literal_loopback_non_reserved_origins(self):
        self.assertEqual(endpoint_ok("http://127.0.0.1:18080"), "http://127.0.0.1:18080")
        self.assertEqual(endpoint_ok("http://[::1]:18080/"), "http://[::1]:18080")
        for bad in ("http://localhost:18080", "http://0.0.0.0:18080", "http://10.0.0.5:18080",
                    "https://127.0.0.1:18080", "http://127.0.0.1", "http://127.0.0.1:8080",
                    "http://127.0.0.1:8794", "http://127.0.0.1:8796", "http://u:p@127.0.0.1:18080",
                    "http://127.0.0.1:18080/v1", "http://127.0.0.1:18080/?x=1",
                    "http://example.com:18080", "http://127.0.0.1:99999", None, 18080):
            with self.subTest(bad=bad), self.assertRaises(Blocked):
                endpoint_ok(bad)

    def test_local_completion_is_authenticated_and_source_attributed(self):
        fake = self.server()
        result = AetherionLocal(str(self.key_file), fake.url).complete("hello")
        self.assertEqual(result["content"], "local:hello")
        self.assertTrue(result["executed"])
        self.assertEqual(result["model"], "qwen-research-eval")
        self.assertIn(fake.url, result["source"])
        self.assertEqual(len(result["request_sha256"]), 64)
        self.assertEqual(fake.seen[-1][2], "Bearer " + KEY)
        self.assertNotIn(KEY, json.dumps(result))
        self.assertTrue(AetherionLocal(str(self.key_file), fake.url).health()["ready"])

    def test_wrong_key_is_blocked_not_unavailable(self):
        fake = self.server()
        self.key_file.write_text("a-different-wrong-key-123456\n")
        with self.assertRaises(Blocked) as caught:
            AetherionLocal(str(self.key_file), fake.url).complete("hi")
        self.assertNotIsInstance(caught.exception, ProviderUnavailable)

    def test_offline_malformed_and_oversized_are_unavailable(self):
        fake = self.server()
        port = fake.server.server_address[1]
        fake.close()
        with self.assertRaises(ProviderUnavailable) as caught:
            AetherionLocal(str(self.key_file), f"http://127.0.0.1:{port}", timeout=5).complete("hi")
        self.assertIn("network", str(caught.exception))
        for mode in ("malformed", "huge"):
            with self.subTest(mode=mode), self.assertRaises(ProviderUnavailable):
                AetherionLocal(str(self.key_file), self.server(mode).url).complete("hi")

    def test_redirect_is_never_followed_with_the_key(self):
        capture = self.server()
        fake = self.server("redirect", target=capture.url)
        with self.assertRaises(ProviderUnavailable):
            AetherionLocal(str(self.key_file), fake.url).complete("hi")
        self.assertEqual(len(fake.seen), 1)
        self.assertEqual(capture.seen, [])  # the bearer key never reaches another origin

    def test_key_file_must_be_owner_private_and_well_formed(self):
        fake = self.server()
        os.chmod(self.key_file, 0o644)
        with self.assertRaises(Blocked):
            AetherionLocal(str(self.key_file), fake.url).complete("hi")
        os.chmod(self.key_file, 0o600)
        self.key_file.write_text("short\n")
        with self.assertRaises(Blocked):
            AetherionLocal(str(self.key_file), fake.url).complete("hi")
        with self.assertRaises(Blocked):
            AetherionLocal("", fake.url)

    def test_registry_is_local_first_and_engine_dispatch_is_opt_in(self):
        with patch.dict(os.environ, {"OPENAI_API_KEY": "sk-" + "x" * 30,
                                     "ANTHROPIC_API_KEY": "y" * 30}, clear=False):
            empty = Registry.from_env({})  # keys in the environment alone enable nothing
            self.assertEqual(empty.status()["providers"], [])
            self.assertEqual(empty.status()["external_api"], [])
            with self.assertRaises(Blocked):
                empty.get("openai", REPO)
            with self.assertRaises(Blocked):
                empty.get("aetherion-local")
            with self.assertRaises(Blocked):
                empty.get("engine:gpt")
        reg = Registry.from_env({"AIFT_AETHERION_API_KEY_FILE": str(self.key_file),
                                 "AIFT_ENGINE_DISPATCH": "gpt,claude"})
        self.assertEqual(reg.status()["engine_handoff"], ["engine:claude", "engine:gpt"])
        self.assertEqual(reg.status()["external_api"], [])
        handoff = reg.get("engine:claude").complete("review this")
        self.assertFalse(handoff["executed"])
        self.assertIsNone(handoff["content"])
        with self.assertRaises(Blocked):
            Registry.from_env({"AIFT_ENGINE_DISPATCH": "gemini"})
        with self.assertRaises(Blocked):
            Registry.from_env({"AIFT_AETHERION_API_KEY_FILE": str(self.key_file),
                               "AIFT_AETHERION_URL": "http://192.168.1.2:18080"})

    def test_inference_requests_are_bounded_and_allow_listed(self):
        self.assertTrue(inference_ok({"repo": REPO, "prompt": "x"}))
        for bad in ({"repo": REPO, "prompt": ""}, {"repo": REPO, "prompt": "x" * 32769},
                    {"repo": REPO, "prompt": "x", "provider": "http://evil.example"},
                    {"repo": REPO, "prompt": "x", "provider": "engine:gemini"},
                    {"repo": REPO, "prompt": "x", "max_tokens": True},
                    {"repo": REPO, "prompt": "x", "max_tokens": 5000},
                    {"repo": REPO, "prompt": "x", "url": "http://127.0.0.1:1"}, "prompt"):
            with self.subTest(bad=bad), self.assertRaises(Blocked):
                inference_ok(bad)
        q = Queue(str(self.dir / "q.db"))
        with self.assertRaises(Blocked):
            q.enqueue("j", "inference", {"repo": REPO, "prompt": "x", "provider": "remote"})
        with self.assertRaises(Blocked):
            q.enqueue("j", "shell", {"repo": REPO})
        with self.assertRaises(Blocked):
            q.enqueue("j", "inference", {"repo": "other/repo", "prompt": "x"})


class EvidenceBase(Base):
    def setUp(self):
        super().setUp()
        self.db = str(self.dir / "jobs.db")
        self.now = [1_800_000_000.0]
        self.q = Queue(self.db, clock=lambda: self.now[0])
        self.ledger = Ledger(self.db, clock=lambda: self.now[0])
        self.q.set("paused", "0")
        self.signer = self.ed25519()
        self.trusted = evidence.TrustedKeys([self.signer.public_pem])

    def inference_job(self, ident="inf", provider="aetherion-local"):
        self.q.enqueue(ident, "inference", {"repo": REPO, "prompt": "status?", "provider": provider})
        return self.q.claim()

    def env(self, url):
        return patch.dict(os.environ, {"AIFT_AETHERION_API_KEY_FILE": str(self.key_file),
                                       "AIFT_AETHERION_URL": url})

    def execute(self, job, executor, signer="default"):
        return run_job(self.q, self.ledger, job, None, frozenset(), "host-a",
                       clock=lambda: self.now[0], executor=executor,
                       signer=self.signer if signer == "default" else signer)



class EvidenceAndRecoveryTests(EvidenceBase):
    def test_local_inference_receipt_and_signed_evidence(self):
        fake = self.server()
        job = self.inference_job()
        with self.env(fake.url):
            state, receipt, verdict = self.execute(job, work)
        self.assertEqual(state, "done")
        self.assertEqual(receipt["provider"], "aetherion-local")
        self.assertEqual(receipt["operation"]["kind"], "tool_invocation")
        self.assertEqual(receipt["classification"], "PASS")
        self.assertFalse(receipt["claims_completion"])
        self.assertFalse(verdict["credit"])  # #166 quarantine preserved
        row = self.q.db.execute("SELECT statement,signature FROM operation_evidence").fetchone()
        stmt = json.loads(row[0])
        self.assertEqual(stmt["provider"]["name"], "aetherion-local")
        self.assertTrue(stmt["provider"]["executed"])
        self.assertEqual(evidence.verify_statement(stmt, row[1], self.trusted, receipt), [])
        forged = dict(stmt, classification="FAIL")
        self.assertTrue(evidence.verify_statement(forged, row[1], self.trusted))
        other = evidence.TrustedKeys([self.ed25519("other").public_pem])
        self.assertTrue(evidence.verify_statement(stmt, row[1], other, receipt))
        self.assertTrue(evidence.verify_statement(stmt, row[1], self.trusted,
                                                  dict(receipt, digest="0" * 64)))
        with self.assertRaises(sqlite3.DatabaseError):
            with self.q.db:
                self.q.db.execute("UPDATE operation_evidence SET signature='x'")

    def test_child_process_executes_local_inference(self):
        fake = self.server()
        job = self.inference_job()

        class Auth:
            key_path = "/nonexistent-app-key"
        with self.env(fake.url):
            outcome = supervised_work(self.q, job, Auth(), set(), timeout=30)
        self.assertEqual(outcome["content"], "local:status?")
        self.assertEqual(fake.seen[-1][1], "/v1/chat/completions")

    def test_offline_inference_is_unavailable_and_retried_with_evidence(self):
        fake = self.server()
        url = fake.url
        fake.close()
        job = self.inference_job()
        with self.env(url):
            state, receipt, _ = self.execute(job, work)
        self.assertEqual(state, "retry")
        self.assertEqual(receipt["classification"], "UNAVAILABLE")
        due = self.q.db.execute("SELECT due FROM jobs WHERE id='inf'").fetchone()[0]
        self.assertGreater(due, self.now[0])  # bounded backoff, not abandonment
        self.assertEqual(self.q.db.execute("SELECT COUNT(*) FROM operation_evidence").fetchone()[0], 1)

    def test_engine_handoff_is_a_non_executed_proposal(self):
        job = self.inference_job(provider="engine:gpt")
        with patch.dict(os.environ, {"AIFT_ENGINE_DISPATCH": "gpt"}):
            _, receipt, verdict = self.execute(job, work)
        self.assertEqual(receipt["operation"]["kind"], "proposal")
        self.assertEqual(receipt["provider"], "engine:gpt")
        self.assertFalse(verdict["credit"])
        job2 = self.inference_job("inf2", provider="engine:claude")
        with patch.dict(os.environ, {"AIFT_ENGINE_DISPATCH": ""}):
            state, receipt, _ = self.execute(job2, work)
        self.assertEqual((state, receipt["classification"]), ("retry", "BLOCKED"))

    def test_signing_failure_rolls_back_and_keeps_job_recoverable(self):
        class Broken:
            key_id = "0" * 64

            def sign(self, _data):
                raise Blocked("OpenSSL evidence operation failed")
        job = self.inference_job()
        with self.assertRaises(Blocked):
            self.execute(job, lambda *_: {"provider": "aetherion-local", "executed": True,
                                      "request_sha256": "a" * 64, "response_sha256": "b" * 64},
                     signer=Broken())
        self.assertEqual(self.q.db.execute("SELECT state FROM jobs").fetchone()[0], "running")
        self.assertEqual(self.q.db.execute("SELECT COUNT(*) FROM receipts").fetchone()[0], 0)
        self.assertEqual(self.q.db.execute("SELECT COUNT(*) FROM operation_evidence").fetchone()[0], 0)
        self.now[0] += 241
        self.assertEqual(self.q.claim()["id"], "inf")  # recovered after lease expiry

    def test_acceptance_without_attestation_is_unauthenticated_not_a_crash(self):
        fake = self.server()
        with self.env(fake.url):
            self.execute(self.inference_job(), work)
        self.q.enqueue("plain", "audit", {"repo": REPO})
        self.execute(self.q.claim(), lambda *_: {"repo": REPO}, signer=None)  # unsigned receipt
        for claimed in (None, "host-b", "host-a"):
            result = accept(self.db, self.trusted, claimed)
            self.assertEqual(result["verdict"], "UNAUTHENTICATED", result)
            self.assertEqual([a["execution_id"] for a in result["authenticated"]], ["inf:attempt-1"])
            self.assertEqual(result["unverified"], ["plain:attempt-1"])
            self.assertFalse(any(a["independent"] or a["completed"] or a["credit"]
                                 for a in result["authenticated"]))
        other = evidence.TrustedKeys([self.ed25519("other").public_pem])
        self.assertEqual(accept(self.db, other, "host-b")["verdict"], "FAIL")

    def test_acceptance_pending_without_evidence_and_fails_on_forgery(self):
        self.q.enqueue("plain", "audit", {"repo": REPO})
        self.execute(self.q.claim(), lambda *_: {"repo": REPO}, signer=None)
        self.assertEqual(accept(self.db, self.trusted, "host-b")["verdict"], "PENDING")
        evidence.ensure_table(self.q.db)
        receipt = json.loads(self.q.db.execute("SELECT body FROM receipts").fetchone()[0])
        stmt = {"schema": evidence.SCHEMA, "execution_id": receipt["execution_id"],
                "receipt_digest": receipt["digest"], "worker": "host-a",
                "classification": receipt["classification"], "operation": {}, "provider": None,
                "key_id": self.signer.key_id}
        with self.q.db:
            self.q.db.execute("BEGIN IMMEDIATE")
            evidence.record_in_transaction(self.q.db, stmt, base64.b64encode(b"\0" * 64).decode())
        result = accept(self.db, self.trusted, "host-b")
        self.assertEqual(result["verdict"], "FAIL")
        self.assertTrue(any("signature" in e for e in result["errors"]))

    def test_acceptance_without_ledger_fails(self):
        empty = str(self.dir / "empty.db")
        sqlite3.connect(empty).close()
        self.assertEqual(accept(empty, self.trusted, "host-b")["verdict"], "FAIL")


class CheckpointTests(Base):
    def setUp(self):
        super().setUp()
        self.now = [1_800_000_000.0]
        self.a = Queue(str(self.dir / "a.db"), clock=lambda: self.now[0])
        self.b = Queue(str(self.dir / "b.db"), clock=lambda: self.now[0])
        self.signer = self.ed25519("a")
        self.trusted = evidence.TrustedKeys([self.signer.public_pem], ["host-a"])

    def test_roundtrip_preserves_attempts_backoff_and_is_idempotent(self):
        self.a.enqueue("q1", "audit", {"repo": REPO})
        self.a.enqueue("i1", "inference", {"repo": REPO, "prompt": "p"})
        self.a.set("paused", "0")
        job = self.a.claim()
        self.a.finish(job, error=Blocked("network"))  # attempt 1 failed -> retry with backoff
        self.a.set("paused", "1")
        envelope = export_checkpoint(self.a, self.signer, "host-a")
        self.assertEqual({j["id"] for j in envelope["bundle"]["jobs"]}, {"q1", "i1"})
        self.b.enqueue("q1", "audit", {"repo": REPO})  # already present on target
        result = import_checkpoint(self.b, envelope, self.trusted)
        self.assertEqual((result["status"], result["admitted"], result["skipped"]), ("imported", 1, 1))
        self.assertEqual(job["id"], "i1")  # equal due: claim order is by id
        retried = dict(self.b.db.execute("SELECT * FROM jobs WHERE id='i1'").fetchone())
        self.assertEqual((retried["attempts"], retried["state"]), (1, "retry"))
        self.assertGreaterEqual(retried["due"], self.now[0])
        self.assertLessEqual(retried["due"], self.now[0] + 3600)
        self.assertEqual(import_checkpoint(self.b, envelope, self.trusted)["status"], "already_imported")

    def test_checkpoint_requires_bound_host_and_quiescent_destination(self):
        self.a.enqueue("q1", "audit", {"repo": REPO})
        envelope = export_checkpoint(self.a, self.signer, "host-a")
        for trusted in (evidence.TrustedKeys([self.signer.public_pem]),
                        evidence.TrustedKeys([self.signer.public_pem], ["wrong-host"])):
            with self.assertRaises(Blocked):
                import_checkpoint(self.b, envelope, trusted)
        self.b.set("paused", "0")
        with self.assertRaises(Blocked):
            import_checkpoint(self.b, envelope, self.trusted)
        self.b.set("paused", "1")
        self.assertEqual(import_checkpoint(self.b, envelope, self.trusted)["admitted"], 1)

    def test_checkpoint_collision_rolls_back_and_attempts_never_decrease(self):
        self.a.enqueue("a", "audit", {"repo": REPO})
        self.a.enqueue("z", "audit", {"repo": REPO})
        with self.a.db:
            self.a.db.execute("UPDATE jobs SET attempts=3,state='retry' WHERE id='z'")
        envelope = export_checkpoint(self.a, self.signer, "host-a")
        self.b.enqueue("z", "audit", {"repo": "AIFreedomTrustFederation/VPS"})
        with self.assertRaises(Blocked):
            import_checkpoint(self.b, envelope, self.trusted)
        self.assertIsNone(self.b.db.execute("SELECT 1 FROM jobs WHERE id='a'").fetchone())
        with self.b.db:
            self.b.db.execute("DELETE FROM jobs WHERE id='z'")
        self.b.enqueue("z", "audit", {"repo": REPO})
        import_checkpoint(self.b, envelope, self.trusted)
        self.assertEqual(self.b.db.execute("SELECT attempts FROM jobs WHERE id='z'").fetchone()[0], 3)

    def test_export_requires_pause_and_no_active_lease(self):
        self.a.enqueue("q1", "audit", {"repo": REPO})
        self.a.set("paused", "0")
        with self.assertRaises(Blocked):
            export_checkpoint(self.a, self.signer, "host-a")
        self.a.claim()
        self.a.set("paused", "1")
        with self.assertRaises(Blocked):
            export_checkpoint(self.a, self.signer, "host-a")
        self.now[0] += 241  # lease expired: the job is exportable as unfinished work
        self.assertEqual(len(export_checkpoint(self.a, self.signer, "host-a")["bundle"]["jobs"]), 1)

    def test_untrusted_tampered_stale_and_unknown_kind_rejected_atomically(self):
        self.a.enqueue("q1", "audit", {"repo": REPO})
        envelope = export_checkpoint(self.a, self.signer, "host-a")
        other = evidence.TrustedKeys([self.ed25519("x").public_pem])
        with self.assertRaises(Blocked):
            import_checkpoint(self.b, envelope, other)
        tampered = json.loads(json.dumps(envelope))
        tampered["bundle"]["jobs"][0]["payload"]["repo"] = "AIFreedomTrustFederation/VPS"
        with self.assertRaises(Blocked):
            import_checkpoint(self.b, tampered, self.trusted)
        for bad in (None, {}, {"bundle": {}, "signature": "x"}, "x"):
            with self.subTest(bad=bad), self.assertRaises(Blocked):
                import_checkpoint(self.b, bad, self.trusted)
        bundle = dict(envelope["bundle"], jobs=[
            {"id": "ok", "kind": "audit", "payload": {"repo": REPO}, "attempts": 0, "due": 0},
            {"id": "bad", "kind": "shell", "payload": {"repo": REPO}, "attempts": 0, "due": 0}])
        signed = {"bundle": bundle, "signature": self.signer.sign(evidence.canonical(bundle))}
        with self.assertRaises(Blocked):
            import_checkpoint(self.b, signed, self.trusted)
        self.assertIsNone(self.b.db.execute("SELECT 1 FROM jobs WHERE id='ok'").fetchone())
        self.now[0] += 86400 * 2
        with self.assertRaises(Blocked):
            import_checkpoint(self.b, envelope, self.trusted)


class ProposalRecoveryTests(Base):
    def setUp(self):
        super().setUp()
        self.q = Queue(str(self.dir / "jobs.db"))
        self.original = "# Title  \nBody\n"
        self.fixed = "# Title\nBody\n"

    def run_case(self, tip, pulls=(), compare=None, branch_content=None):
        writes = []
        original, fixed = self.original, self.fixed

        class API:
            def request(self, method, path, body=None):
                writes.append((method, path))
                if path.endswith("/AIFT-OS"):
                    return {"default_branch": "main"}
                if "/branches/" in path:
                    return {"commit": {"sha": "c" * 40}}
                if method == "POST" and path.endswith("/git/refs"):
                    from federation_automation.core import ApiError
                    raise ApiError(422)
                if "/pulls?" in path:
                    return list(pulls)
                if "/git/ref/heads/" in path:
                    return {"object": {"sha": tip}}
                if "/compare/" in path:
                    return compare
                if "/contents/" in path and method == "GET":
                    text = branch_content if "ref=" + tip in path and tip != "c" * 40 else original
                    return {"encoding": "base64", "size": len(text), "sha": "d" * 40,
                            "content": base64.b64encode(text.encode()).decode()}
                if method == "POST" and path.endswith("/pulls"):
                    return {"draft": True, "number": 7,
                            "html_url": "https://github.com/AIFreedomTrustFederation/AIFT-OS/pull/7"}
                return {}

        class Auth:
            def token(self, repo, permissions):
                assert permissions in (READ, WRITE)
                return API()
        self.q.enqueue("d", "doc_format", {"repo": REPO, "path": "docs/format-guide.md"})
        job = dict(self.q.db.execute("SELECT * FROM jobs WHERE id='d'").fetchone())
        with patch.dict(os.environ, {"AIFT_ENABLE_DOC_PROPOSALS": "1"}):
            return work(job, Auth(), {REPO}), writes

    def test_ref_without_commit_is_completed(self):
        out, writes = self.run_case("c" * 40)
        self.assertEqual(out["outcome"], "draft_pr_recovered")
        self.assertEqual([w[0] for w in writes].count("PUT"), 1)

    def test_committed_branch_without_pr_opens_draft_only(self):
        out, writes = self.run_case("e" * 40, compare={"status": "ahead", "ahead_by": 1, "files": [
            {"filename": "docs/format-guide.md"}]}, branch_content=self.fixed)
        self.assertEqual(out["outcome"], "draft_pr_recovered")
        self.assertNotIn("PUT", [w[0] for w in writes])

    def test_existing_pr_is_reported_never_recreated(self):
        branch = "aift-automation/docfmt-" + hashlib.sha256(
            (REPO + ":docs/format-guide.md:" + "c" * 40).encode()).hexdigest()[:16]
        out, writes = self.run_case("e" * 40, pulls=[
            {"head": {"ref": "unrelated"}, "state": "open"},
            {"head": {"ref": branch}, "state": "closed", "number": 3, "html_url": "u"}])
        self.assertEqual((out["outcome"], out["state"]), ("already_proposed", "closed"))
        self.assertFalse([w for w in writes if w[0] in ("PUT",) or
                          (w[0] == "POST" and w[1].endswith("/pulls"))])

    def test_divergent_branch_is_never_overwritten(self):
        for compare, content in (
                ({"status": "ahead", "ahead_by": 2, "files": [{"filename": "docs/format-guide.md"}]}, self.fixed),
                ({"status": "ahead", "ahead_by": 1, "files": [{"filename": "docs/other.md"}]}, self.fixed),
                ({"status": "diverged", "ahead_by": 1, "files": [{"filename": "docs/format-guide.md"}]}, self.fixed),
                ({"status": "ahead", "ahead_by": 1, "files": [{"filename": "docs/format-guide.md"}]}, "tampered\n")):
            with self.subTest(compare=compare):
                self.q.db.execute("DELETE FROM jobs")
                self.q.db.commit()
                with self.assertRaises(Blocked):
                    self.run_case("e" * 40, compare=compare, branch_content=content)


OPENAI_KEY = "sk-test-" + "o" * 32
ANTHROPIC_KEY = "anthropic-test-" + "a" * 32


class FakeResponse(io.BytesIO):
    def __enter__(self):
        return self

    def __exit__(self, *_):
        return False


class FakeOpener:
    """Scripted HTTPS responses; records requests without network access."""

    def __init__(self, *script):
        self.script, self.requests = list(script), []

    def open(self, request, timeout=None):
        self.requests.append((request.full_url, dict(request.header_items()), request.data, timeout))
        step = self.script.pop(0)
        if isinstance(step, int):
            raise HTTPError(request.full_url, step, "err", {}, None)
        if isinstance(step, Exception):
            raise step
        return FakeResponse(json.dumps(step).encode() if not isinstance(step, bytes) else step)


def ext_env(**over):
    env = {"AIFT_EXTERNAL_PROVIDERS": "openai,anthropic", "AIFT_EXTERNAL_REPOS": REPO,
           "OPENAI_API_KEY": OPENAI_KEY, "ANTHROPIC_API_KEY": ANTHROPIC_KEY,
           "AIFT_OPENAI_MODEL": "gpt-test-model", "AIFT_ANTHROPIC_MODEL": "claude-test-model"}
    env.update(over)
    return env


OPENAI_OK = {"model": "gpt-test-model", "choices": [{"message": {"content": "openai says hi"}}]}
ANTHROPIC_OK = {"model": "claude-test-model", "content": [
    {"type": "text", "text": "claude "}, {"type": "text", "text": "says hi"}]}


class ExternalDispatchTests(Base):
    def test_openai_and_anthropic_requests_are_exact_and_keys_never_leak(self):
        opener = FakeOpener(OPENAI_OK)
        out = ExternalAPI("openai", ext_env(), opener=opener).complete("hello", 64)
        url, headers, body, timeout = opener.requests[0]
        self.assertEqual(url, "https://api.openai.com/v1/chat/completions")
        self.assertEqual(headers["Authorization"], "Bearer " + OPENAI_KEY)
        self.assertEqual(json.loads(body)["max_completion_tokens"], 64)
        self.assertEqual((out["content"], out["executed"]), ("openai says hi", True))
        self.assertLessEqual(timeout, 300)
        self.assertNotIn(OPENAI_KEY, json.dumps(out))
        opener = FakeOpener(ANTHROPIC_OK)
        out = ExternalAPI("anthropic", ext_env(), opener=opener).complete("hello")
        url, headers, body, _ = opener.requests[0]
        self.assertEqual(url, "https://api.anthropic.com/v1/messages")
        self.assertEqual(headers["X-api-key"], ANTHROPIC_KEY)
        self.assertEqual(headers["Anthropic-version"], "2023-06-01")
        self.assertEqual(out["content"], "claude says hi")
        self.assertNotIn(ANTHROPIC_KEY, json.dumps(out))

    def test_bounded_retries_then_unavailable(self):
        sleeps = []
        opener = FakeOpener(429, 503, OPENAI_OK)
        out = ExternalAPI("openai", ext_env(), opener=opener, sleep=sleeps.append).complete("x")
        self.assertEqual((out["content"], len(opener.requests), sleeps), ("openai says hi", 3, [2, 4]))
        opener = FakeOpener(500, OSError("down"), 502)
        with self.assertRaises(ProviderUnavailable) as caught:
            ExternalAPI("openai", ext_env(), opener=opener, sleep=lambda _: None).complete("x")
        self.assertEqual(len(opener.requests), 3)
        self.assertIn("network", str(caught.exception))
        self.assertNotIn(OPENAI_KEY, str(caught.exception))

    def test_auth_client_errors_and_redirects_are_not_retried(self):
        for code in (401, 403, 400, 404, 302):
            opener = FakeOpener(code, OPENAI_OK)
            with self.subTest(code=code), self.assertRaises(Blocked) as caught:
                ExternalAPI("openai", ext_env(), opener=opener, sleep=lambda _: None).complete("x")
            self.assertNotIsInstance(caught.exception, ProviderUnavailable)
            self.assertEqual(len(opener.requests), 1)
        with self.assertRaises(Blocked) as caught:
            ExternalAPI("anthropic", ext_env(), opener=FakeOpener({"content": "bad"})).complete("x")
        self.assertNotIsInstance(caught.exception, ProviderUnavailable)

    def test_configuration_scope_and_prompt_guards(self):
        with self.assertRaises(Blocked):
            ExternalAPI("openai", ext_env(AIFT_OPENAI_MODEL=""))
        with self.assertRaises(Blocked):
            ExternalAPI("anthropic", ext_env(ANTHROPIC_API_KEY=""))
        with self.assertRaises(Blocked):
            ExternalAPI("gemini", ext_env())
        opener = FakeOpener(OPENAI_OK)
        with self.assertRaises(Blocked):
            ExternalAPI("openai", ext_env(), opener=opener).complete("token ghp_" + "x" * 30)
        for prompt in ("Authorization: Bearer synthetic-example", "OPENAI_API_KEY=example",
                       "DB_PASSWORD: example", "service_token=example", "client_secret=example"):
            with self.subTest(prompt=prompt), self.assertRaises(Blocked):
                ExternalAPI("openai", ext_env(), opener=opener).complete(prompt)
        self.assertEqual(opener.requests, [])
        reg = Registry.from_env(ext_env())
        self.assertEqual(reg.status()["external_api"], ["anthropic", "openai"])
        self.assertNotIn(OPENAI_KEY, json.dumps(reg.status()))
        with self.assertRaises(Blocked):
            reg.get("openai", "AIFreedomTrustFederation/VPS")  # outside external scope
        with self.assertRaises(Blocked):
            Registry.from_env(ext_env(AIFT_EXTERNAL_PROVIDERS="openai")).get("anthropic", REPO)
        key_file = self.dir / "openai.key"
        key_file.write_text(OPENAI_KEY)
        os.chmod(key_file, 0o644)
        api = ExternalAPI("openai", ext_env(OPENAI_API_KEY="", OPENAI_API_KEY_FILE=str(key_file)),
                          opener=FakeOpener(OPENAI_OK))
        with self.assertRaises(Blocked):
            api.complete("x")
        os.chmod(key_file, 0o600)
        self.assertEqual(api.complete("x")["content"], "openai says hi")


class ExternalJobTests(EvidenceBase):
    def test_external_job_runs_with_signed_evidence(self):
        opener = FakeOpener(OPENAI_OK)
        self.q.enqueue("ext", "inference", {"repo": REPO, "prompt": "summarize", "provider": "openai"})
        job = self.q.claim()
        with patch.dict(os.environ, ext_env()), \
                patch("federation_automation.providers.build_opener", return_value=opener):
            state, receipt, verdict = self.execute(job, work)
        self.assertEqual((state, receipt["provider"], receipt["operation"]["kind"]),
                         ("done", "openai", "tool_invocation"))
        self.assertFalse(verdict["credit"])
        stmt = json.loads(self.q.db.execute("SELECT statement FROM operation_evidence").fetchone()[0])
        self.assertEqual(stmt["provider"]["name"], "openai")
        self.assertTrue(stmt["provider"]["executed"])
        body = self.q.db.execute("SELECT body FROM receipts").fetchone()[0]
        self.assertNotIn(OPENAI_KEY, body)

    def test_local_default_never_falls_back_to_external(self):
        fake = self.server()
        url = fake.url
        fake.close()
        job = self.inference_job()  # names no provider beyond the local default
        with patch.dict(os.environ, {**ext_env(), "AIFT_AETHERION_API_KEY_FILE": str(self.key_file),
                                     "AIFT_AETHERION_URL": url}), \
                patch.object(ExternalAPI, "complete") as external:
            state, receipt, _ = self.execute(job, work)
        self.assertEqual((state, receipt["classification"]), ("retry", "UNAVAILABLE"))
        external.assert_not_called()

    def test_external_job_out_of_scope_is_blocked(self):
        self.q.enqueue("ext", "inference", {"repo": REPO, "prompt": "x", "provider": "anthropic"})
        job = self.q.claim()
        with patch.dict(os.environ, ext_env(AIFT_EXTERNAL_REPOS="AIFreedomTrustFederation/VPS")):
            state, receipt, _ = self.execute(job, work)
        self.assertEqual((state, receipt["classification"]), ("dead", "BLOCKED"))
        self.assertEqual(receipt["recovery"]["state"], "exhausted")

    def test_malformed_external_reply_terminal_and_no_credit(self):
        opener = FakeOpener({"choices": []})
        job = self.inference_job(provider="openai")
        with patch.dict(os.environ, ext_env()), patch("federation_automation.providers.build_opener", return_value=opener):
            state, receipt, verdict = self.execute(job, work)
        self.assertEqual((state, receipt["classification"], receipt["recovery"]["state"]),
                         ("dead", "BLOCKED", "exhausted"))
        self.assertFalse(verdict["credit"])
        self.now[0] += 7200
        self.assertIsNone(self.q.claim())
        self.assertEqual(len(opener.requests), 1)

    def test_transient_external_attempt_cap_survives_restart(self):
        job = self.inference_job(provider="openai")
        for attempt in range(1, 4):
            def fail(*_):
                raise ProviderUnavailable("network failure")
            state, receipt, verdict = self.execute(job, fail)
            self.assertEqual(state, "dead" if attempt == 3 else "retry")
            self.assertEqual(receipt["recovery"]["attempts"], attempt)
            self.assertFalse(verdict["credit"])
            self.now[0] += 7200
            self.q.db.close()
            self.q = Queue(self.db, clock=lambda: self.now[0])
            job = self.q.claim()
        self.assertIsNone(job)
        self.assertEqual(self.q.status()["jobs"]["dead"], 1)
        self.assertEqual(self.q.db.execute("SELECT COUNT(*) FROM receipts").fetchone()[0], 3)

    def test_expired_external_lease_cannot_reset_attempt_cap(self):
        job = self.inference_job(provider="anthropic")
        for _ in range(3):
            self.assertIsNotNone(job)
            self.now[0] += 7200
            job = self.q.claim()
            if job is None and self.q.status()["jobs"].get("retry"):
                self.now[0] += 7200
                job = self.q.claim()
        self.assertIsNone(job)
        self.assertEqual(self.q.status()["jobs"]["dead"], 1)
        self.assertEqual(self.q.db.execute("SELECT COUNT(*) FROM receipts").fetchone()[0], 0)

    def test_already_exhausted_imported_job_never_dispatches(self):
        self.q.enqueue("imported", "inference", {"repo": REPO, "prompt": "x", "provider": "openai"})
        with self.q.db:
            self.q.db.execute("UPDATE jobs SET attempts=3,state='retry' WHERE id='imported'")
        self.assertIsNone(self.q.claim())
        self.assertEqual(self.q.status()["jobs"]["dead"], 1)


class HostKeyBase(Base):
    """Test-only keys in a temporary directory; never production keys."""

    def setUp(self):
        super().setUp()
        self.registry = self.dir / "trusted"
        self.key = self.dir / "hosts" / "vps-1.pem"
        self.info = hostkey.generate(str(self.key), "vps-1")
        hostkey.enroll(str(self.key), "vps-1", str(self.registry))
        # Test-only independent verifier host key (temporary directory, never production).
        self.vkey = self.dir / "hosts" / "ci-verifier.pem"
        hostkey.generate(str(self.vkey), "ci-verifier")
        hostkey.enroll(str(self.vkey), "ci-verifier", str(self.registry))
        self.trusted = evidence.TrustedKeys.from_dir(self.registry)

    def attest(self, r, envelope, key=None, **changes):
        """Verifier attestation signed with `key` (default: the enrolled independent verifier)."""
        signer = evidence.Signer(str(key or self.vkey))
        stmt = dict(evidence.verifier_statement(r, envelope, signer.key_id), **changes)
        return {"statement": stmt, "signature": signer.sign(evidence.canonical(stmt))}

    def credit(self, r, envelope, trusted=None, verifier="ci-verifier", attestation="auto"):
        if attestation == "auto":  # only the enrolled verifier id yields a real attestation
            attestation = (self.attest(r, envelope) if verifier in ("ci-verifier", None)
                           and isinstance(envelope, dict) and "signature" in envelope else None)
        return verify(r, FakeEvidence(), None, now=RNOW, evidence=envelope,
                      trusted=self.trusted if trusted is None else trusted, verifier_id=verifier,
                      verifier_attestation=attestation)


class HostKeyAndCreditTests(HostKeyBase):

    def test_generate_is_private_atomic_and_never_overwrites(self):
        self.assertEqual(os.stat(self.key).st_mode & 0o777, 0o600)
        self.assertNotIn("PRIVATE", self.info["public_pem"])
        with self.assertRaises(Blocked):
            hostkey.generate(str(self.key), "vps-1")
        for bad in ("", "../x", "a b", "-x"):
            with self.subTest(bad=bad), self.assertRaises(Blocked):
                hostkey.generate(str(self.dir / "n.pem"), bad)
        self.assertEqual(hostkey.main(["generate", "--out", str(self.key), "--host-id", "vps-1"]), 2)

    def test_enroll_writes_public_key_only_and_is_idempotent(self):
        entry = self.registry / "vps-1.pem"
        self.assertNotIn(b"PRIVATE", entry.read_bytes())
        self.assertEqual(hostkey.enroll(str(self.key), "vps-1", str(self.registry))["status"],
                         "already_enrolled")
        other = self.dir / "other.pem"
        hostkey.generate(str(other), "vps-2")
        with self.assertRaises(Blocked):
            hostkey.enroll(str(other), "vps-1", str(self.registry))
        self.assertEqual(self.trusted.host_of(self.info["key_id"]), "vps-1")
        (self.registry / "leak.pem").write_bytes(self.key.read_bytes())
        with self.assertRaises(Blocked):
            evidence.TrustedKeys.from_dir(self.registry)

    def test_credit_granted_only_for_enrolled_independently_verified_evidence(self):
        r = engine_receipt()  # worker vps-1, verified repo_modification claiming completion
        envelope = hostkey.sign_receipt(str(self.key), r)
        out = self.credit(r, envelope)
        self.assertEqual((out["verdict"], out["credit"]), ("ACCEPTED", True), out)

    def test_no_credit_without_valid_trusted_independent_evidence(self):
        r = engine_receipt()
        envelope = hostkey.sign_receipt(str(self.key), r)
        unenrolled = evidence.TrustedKeys([evidence.Signer(str(self.key)).public_pem])
        other_key = self.dir / "vps-2.pem"
        hostkey.generate(str(other_key), "vps-2")
        hostkey.enroll(str(other_key), "vps-2", str(self.registry))
        wrong_host = hostkey.sign_receipt(str(other_key), r)
        forged = {"statement": dict(envelope["statement"], classification="FAIL"),
                  "signature": envelope["signature"]}
        handoff = dict(envelope["statement"], provider={"name": "engine:gpt", "executed": False,
                                                        "request_sha256": "a" * 64,
                                                        "response_sha256": None})
        handoff_env = {"statement": handoff, "signature": evidence.Signer(str(self.key)).sign(
            evidence.canonical(handoff))}
        cases = {"unsigned": (None, None, "ci-verifier"), "self_check": (envelope, None, "vps-1"),
                 "no_verifier": (envelope, None, ""),
                 "unenrolled": (envelope, unenrolled, "ci-verifier"),
                 "wrong_host": (wrong_host, evidence.TrustedKeys.from_dir(self.registry),
                                "ci-verifier"),
                 "forged": (forged, None, "ci-verifier"), "handoff": (handoff_env, None, "ci-verifier"),
                 "other_receipt": (hostkey.sign_receipt(str(self.key), engine_receipt(
                     execution_id="eng:19:run-2")), None, "ci-verifier"),
                 "malformed": ({"statement": {}}, None, "ci-verifier")}
        for name, (env, trusted, verifier) in cases.items():
            with self.subTest(name=name):
                out = self.credit(r, env, trusted, verifier)
                self.assertEqual((out["verdict"], out["credit"]), ("PENDING", False), out)
        accepted = self.credit(engine_receipt(), envelope)
        self.assertEqual(accepted["verdict"], "ACCEPTED")
        offline = verify(r, None, None, now=RNOW, evidence=envelope, trusted=self.trusted,
                         verifier_id="ci-verifier", verifier_attestation=self.attest(r, envelope))
        self.assertEqual((offline["verdict"], offline["credit"]), ("PENDING", False))

    def test_non_credit_kinds_never_earn_credit_even_when_signed(self):
        r = engine_receipt(operation={"kind": "api_read", "action": "GET"}, claims_completion=False,
                           changed_files=[], result_sha=None, ci=None)
        out = self.credit(r, hostkey.sign_receipt(str(self.key), r))
        self.assertFalse(out["credit"])


class LazyCryptographyTests(HostKeyBase):
    """A worker with no evidence key must start on the standard library alone."""

    BLOCK = ("import sys\nfor n in ('cryptography', 'cryptography.exceptions', "
             "'cryptography.hazmat', 'cryptography.hazmat.primitives', "
             "'cryptography.hazmat.primitives.asymmetric', "
             "'cryptography.hazmat.primitives.asymmetric.ed25519', "
             "'cryptography.hazmat.primitives.serialization'):\n    sys.modules[n] = None\n")

    def run_blocked(self, code):
        return subprocess.run(["python3", "-B", "-c", self.BLOCK + code], cwd=Path(__file__).parent.parent,
                              capture_output=True, text=True, timeout=60)

    def test_service_and_core_modules_import_without_cryptography(self):
        out = self.run_blocked("import federation_automation.service, federation_automation.evidence, "
                               "federation_automation.hostkey, federation_automation.acceptance, "
                               "federation_automation.receipts, federation_automation.checkpoint\n"
                               "print('imported')")
        self.assertEqual((out.returncode, out.stdout.strip()), (0, "imported"), out.stderr)

    def test_verification_fails_closed_without_cryptography(self):
        r = engine_receipt()
        envelope = hostkey.sign_receipt(str(self.key), r)
        att = self.attest(r, envelope)
        env_file, att_file = self.dir / "env.json", self.dir / "att.json"
        env_file.write_text(json.dumps(envelope))
        att_file.write_text(json.dumps(att))
        out = self.run_blocked(
            "import json\nfrom federation_automation import evidence\n"
            f"t = evidence.TrustedKeys.from_dir({str(self.registry)!r})\n"
            f"e = json.load(open({str(env_file)!r}))\n"
            "try:\n    ok = t.verify(evidence.canonical(e['statement']), e['signature'], "
            "e['statement']['key_id'])\nexcept evidence.Blocked as error:\n    print('blocked', error)\n"
            "else:\n    print('verified' if ok else 'rejected')")
        self.assertEqual(out.returncode, 0, out.stderr)
        self.assertTrue(out.stdout.startswith("blocked"), out.stdout)
        # With the library available the very same signature verifies.
        self.assertTrue(self.trusted.verify(evidence.canonical(envelope["statement"]),
                                            envelope["signature"], envelope["statement"]["key_id"]))


class CreditGateMustFailRegressions(HostKeyBase):
    """Named regressions that must never earn completion credit (operator rule 2026-12-02)."""

    def signed(self, r, key=None):
        return hostkey.sign_receipt(str(key or self.key), r)

    def assertNoCredit(self, out):
        self.assertFalse(out["credit"], out)
        self.assertNotEqual(out["verdict"], "ACCEPTED", out)

    def test_positive_control_enrolled_independent_online_ci(self):
        r = engine_receipt()
        out = self.credit(r, self.signed(r))
        self.assertEqual((out["verdict"], out["credit"]), ("ACCEPTED", True), out)

    def test_must_fail_credit_gpt_release_offline_fabricated_pass(self):
        r = engine_receipt(operation={"kind": "test", "action": "pytest (self-reported)"},
                           exit_code=0, tests={"total": 999, "passed": 999, "failed": 0, "skipped": 0},
                           changed_files=[], result_sha=None, ci=None, artifacts=[],
                           attestations=[], coordination=None)
        envelope = self.signed(r)  # even validly signed by the enrolled host
        self.assertNoCredit(verify(r, None, None, now=RNOW, evidence=envelope,
                                   trusted=self.trusted, verifier_id="ci-verifier",
                                   verifier_attestation=self.attest(r, envelope)))
        self.assertNoCredit(self.credit(r, envelope))

    def test_must_fail_credit_unrelated_green_ci(self):
        r = engine_receipt()
        envelope = self.signed(r)
        out = verify(r, FakeEvidence(run={"repository": REPO, "head_sha": "c" * 40,
                                          "run_attempt": 1, "status": "completed",
                                          "conclusion": "success"}),
                     None, now=RNOW, evidence=envelope, trusted=self.trusted,
                     verifier_id="ci-verifier", verifier_attestation=self.attest(r, envelope))
        self.assertNoCredit(out)

    def test_must_fail_credit_existence_only_attestation(self):
        digest = "d" * 64
        r = engine_receipt(operation={"kind": "artifact", "action": "build apk"},
                           changed_files=[], result_sha=None,
                           artifacts=[{"name": "apk", "sha256": digest}], attestations=[digest])
        envelope = self.signed(r)
        out = verify(r, FakeEvidence(run={"repository": REPO, "head_sha": "a" * 40,
                                          "run_attempt": 1, "status": "completed",
                                          "conclusion": "success"}, attest=1),
                     None, now=RNOW, evidence=envelope, trusted=self.trusted,
                     verifier_id="ci-verifier", verifier_attestation=self.attest(r, envelope))
        self.assertNoCredit(out)

    def test_must_fail_credit_unenrolled_key(self):
        r = engine_receipt()
        unenrolled = evidence.TrustedKeys([evidence.Signer(str(self.key)).public_pem])
        self.assertNoCredit(self.credit(r, self.signed(r), unenrolled))

    def test_must_fail_credit_wrong_host_key(self):
        other = self.dir / "vps-2.pem"
        hostkey.generate(str(other), "vps-2")
        hostkey.enroll(str(other), "vps-2", str(self.registry))
        r = engine_receipt()  # produced by vps-1, signed with vps-2's enrolled key
        self.assertNoCredit(self.credit(r, self.signed(r, other),
                                        evidence.TrustedKeys.from_dir(self.registry)))

    def test_must_fail_credit_self_signed_check(self):
        r = engine_receipt()
        self.assertNoCredit(self.credit(r, self.signed(r), verifier="vps-1"))

    def test_must_fail_credit_handoff_only_receipt(self):
        r = engine_receipt()
        stmt = dict(self.signed(r)["statement"], provider={
            "name": "engine:claude", "executed": False, "request_sha256": "a" * 64,
            "response_sha256": None})
        signer = evidence.Signer(str(self.key))
        self.assertNoCredit(self.credit(r, {"statement": stmt,
                                            "signature": signer.sign(evidence.canonical(stmt))}))

    def test_must_fail_credit_replay(self):
        ledger = Ledger(str(self.dir / "ledger.db"), clock=lambda: RNOW)
        r = engine_receipt()
        envelope = self.signed(r)
        att = self.attest(r, envelope)
        first = verify(r, FakeEvidence(), ledger, now=RNOW, evidence=envelope,
                       trusted=self.trusted, verifier_id="ci-verifier", verifier_attestation=att)
        self.assertEqual((first["verdict"], first["credit"]), ("ACCEPTED", True), first)
        again = verify(r, FakeEvidence(), ledger, now=RNOW, evidence=envelope,
                       trusted=self.trusted, verifier_id="ci-verifier", verifier_attestation=att)
        self.assertNoCredit(again)
        self.assertTrue(any("replayed" in e for e in again["errors"]), again)


class VerifierSignatureMustFailRegressions(HostKeyBase):
    """GPT Release finding 7361555148: a bare verifier id must never authenticate a verifier."""

    def assertNoCredit(self, out):
        self.assertFalse(out["credit"], out)
        self.assertNotEqual(out["verdict"], "ACCEPTED", out)

    def reasons(self, out):
        return " | ".join(out["pending"] + out["errors"])

    def setUp(self):
        super().setUp()
        self.r = engine_receipt()
        self.env = hostkey.sign_receipt(str(self.key), self.r)

    def test_positive_control_enrolled_independent_verifier(self):
        out = self.credit(self.r, self.env)
        self.assertEqual((out["verdict"], out["credit"]), ("ACCEPTED", True), out)
        self.assertEqual(self.credit(self.r, self.env, verifier=None)["credit"], True)

    def test_must_fail_invented_verifier_id_without_signature(self):
        for invented in ("ci-verifier", "made-up-host", "x"):
            with self.subTest(invented=invented):
                out = self.credit(self.r, self.env, verifier=invented, attestation=None)
                self.assertNoCredit(out)
                self.assertIn("no signed verifier attestation", self.reasons(out))

    def test_must_fail_verification_signed_with_producer_key(self):
        out = self.credit(self.r, self.env, attestation=self.attest(self.r, self.env, self.key))
        self.assertNoCredit(out)
        self.assertIn("producing worker", self.reasons(out))
        self.assertIn("producer's key", self.reasons(out))

    def test_must_fail_producer_host_second_key_as_verifier(self):
        # A different key file registered under the producer's own host is still the producer.
        second = self.dir / "hosts" / "vps-1-b.pem"
        hostkey.generate(str(second), "vps-1-b")
        hostkey.enroll(str(second), "vps-1-b", str(self.registry))
        trusted = evidence.TrustedKeys.from_dir(self.registry)
        trusted.hosts[evidence.Signer(str(second)).key_id] = "vps-1"
        out = self.credit(self.r, self.env, trusted,
                          attestation=self.attest(self.r, self.env, second), verifier=None)
        self.assertNoCredit(out)

    def test_must_fail_unenrolled_verifier_key(self):
        rogue = self.dir / "hosts" / "rogue.pem"
        hostkey.generate(str(rogue), "rogue")  # generated, never enrolled
        out = self.credit(self.r, self.env, verifier=None,
                          attestation=self.attest(self.r, self.env, rogue))
        self.assertNoCredit(out)
        self.assertIn("verifier signature not valid", self.reasons(out))
        # Present in memory only, with no enrolled host: still no credit.
        loose = evidence.TrustedKeys(list(self.trusted.keys.values())
                                     + [evidence.Signer(str(rogue)).public_pem])
        loose.hosts.update(self.trusted.hosts)
        out = self.credit(self.r, self.env, loose, verifier=None,
                          attestation=self.attest(self.r, self.env, rogue))
        self.assertNoCredit(out)
        self.assertIn("not enrolled", self.reasons(out))

    def test_must_fail_verifier_signature_replayed_across_operations(self):
        other = engine_receipt(execution_id="eng:19:run-2",
                               operation={"kind": "test", "action": "pytest"})
        other_env = hostkey.sign_receipt(str(self.key), other)
        stolen = self.attest(self.r, self.env)
        out = self.credit(other, other_env, attestation=stolen)
        self.assertNoCredit(out)
        self.assertIn("different receipt", self.reasons(out))
        # Same receipt digest but a re-labelled operation: signature breaks or binding differs.
        for field, value in (("execution_id", "eng:19:run-2"), ("operation_kind", "test"),
                             ("repository", "AIFreedomTrustFederation/other")):
            with self.subTest(field=field):
                forged = {"statement": dict(stolen["statement"], **{field: value}),
                          "signature": stolen["signature"]}
                self.assertNoCredit(self.credit(self.r, self.env, attestation=forged))
                resigned = self.attest(self.r, self.env, **{field: value})
                out = self.credit(self.r, self.env, attestation=resigned)
                self.assertNoCredit(out)
                self.assertIn("different operation", self.reasons(out))

    def test_must_fail_verifier_signature_replayed_onto_other_sha_or_outcome(self):
        stolen = self.attest(self.r, self.env)
        for field, value in (("source_sha", "f" * 40), ("result_sha", "e" * 40)):
            with self.subTest(field=field):
                out = self.credit(self.r, self.env,
                                  attestation=self.attest(self.r, self.env, **{field: value}))
                self.assertNoCredit(out)
                self.assertIn("different SHA", self.reasons(out))
                tampered = {"statement": dict(stolen["statement"], **{field: value}),
                            "signature": stolen["signature"]}
                self.assertNoCredit(self.credit(self.r, self.env, attestation=tampered))
        failed = self.attest(self.r, self.env, outcome="FAIL")
        out = self.credit(self.r, self.env, attestation=failed)
        self.assertNoCredit(out)
        self.assertIn("outcome is not PASS", self.reasons(out))
        flipped = {"statement": dict(failed["statement"], outcome="PASS"),
                   "signature": failed["signature"]}
        self.assertNoCredit(self.credit(self.r, self.env, attestation=flipped))
        other_producer = hostkey.sign_receipt(str(self.vkey), self.r)  # other evidence signature
        out = self.credit(self.r, self.env, attestation=self.attest(self.r, other_producer))
        self.assertNoCredit(out)
        self.assertIn("different producer evidence", self.reasons(out))

    def test_claimed_verifier_id_must_match_enrolled_host(self):
        out = self.credit(self.r, self.env, verifier="someone-else",
                          attestation=self.attest(self.r, self.env))
        self.assertNoCredit(out)
        self.assertIn("claimed verifier id", self.reasons(out))

    def test_attest_receipt_tool_refuses_unverified_producer_evidence_and_roundtrips(self):
        att = hostkey.attest_receipt(str(self.vkey), self.r, self.env, str(self.registry))
        out = self.credit(self.r, self.env, attestation=att)
        self.assertEqual((out["verdict"], out["credit"]), ("ACCEPTED", True), out)
        bad = {"statement": dict(self.env["statement"], classification="FAIL"),
               "signature": self.env["signature"]}
        with self.assertRaises(Blocked):
            hostkey.attest_receipt(str(self.vkey), self.r, bad, str(self.registry))


class AcceptanceAttestationTests(EvidenceBase):
    """GPT Release V10.1-ACCEPTANCE-AUTH-01: independence only from signed, enrolled attestations."""

    def setUp(self):
        super().setUp()
        self.registry = self.dir / "registry"
        self.registry.mkdir()
        self.vsigner = self.ed25519("verifier")
        (self.registry / "host-a.pem").write_bytes(self.signer.public_pem)
        (self.registry / "host-b.pem").write_bytes(self.vsigner.public_pem)
        self.enrolled = evidence.TrustedKeys.from_dir(self.registry)
        fake = self.server()
        with self.env(fake.url):
            self.execute(self.inference_job(), work)
        with patch.dict(os.environ, {"AIFT_ENGINE_DISPATCH": "gpt"}):
            self.execute(self.inference_job("h", provider="engine:gpt"), work)

    def rows(self):
        con = sqlite3.connect(self.db)
        receipts = {json.loads(b)["execution_id"]: json.loads(b)
                    for (b,) in con.execute("SELECT body FROM receipts")}
        out = [(receipts[e], {"statement": json.loads(s), "signature": g})
               for e, s, g in con.execute("SELECT execution_id,statement,signature FROM operation_evidence")]
        con.close()
        return out

    def attestations(self, signer=None, **changes):
        signer = signer or self.vsigner
        out = {}
        for receipt, env in self.rows():
            stmt = dict(evidence.verifier_statement(receipt, env, signer.key_id), **changes)
            out[receipt["execution_id"]] = {"statement": stmt,
                                            "signature": signer.sign(evidence.canonical(stmt))}
        return out

    def entries(self, result):
        return {a["execution_id"]: a for a in result["authenticated"]}

    def assertNotAuthenticated(self, result):
        self.assertNotEqual(result["verdict"], "PASS", result)
        self.assertFalse(any(a["independent"] or a["completed"] or a["credit"]
                             for a in result["authenticated"]), result)

    def test_positive_enrolled_independent_attestation_passes(self):
        result = accept(self.db, self.enrolled, None, self.attestations())
        entries = self.entries(result)
        self.assertEqual(result["verdict"], "PASS", result)
        self.assertTrue(entries["inf:attempt-1"]["independent"])
        self.assertTrue(entries["inf:attempt-1"]["completed"])
        self.assertFalse(entries["h:attempt-1"]["completed"])  # handoff never completes
        self.assertFalse(any(a["credit"] for a in result["authenticated"]))  # no claim made
        listed = list(self.attestations().values())  # CLI-style list input
        self.assertEqual(accept(self.db, self.enrolled, "host-b", listed)["verdict"], "PASS")

    def test_must_fail_claimed_only_identity(self):
        for claimed in ("host-b", "host-c", "anything"):
            with self.subTest(claimed=claimed):
                self.assertNotAuthenticated(accept(self.db, self.enrolled, claimed, ()))
        wrong_claim = accept(self.db, self.enrolled, "host-c", self.attestations())
        self.assertNotAuthenticated(wrong_claim)  # claim must equal the enrolled attester host

    def test_must_fail_self_verification(self):
        result = accept(self.db, self.enrolled, None, self.attestations(self.signer))
        self.assertEqual(result["verdict"], "SELF_CHECK", result)
        self.assertNotAuthenticated(result)

    def test_must_fail_unenrolled_verifier(self):
        rogue = self.ed25519("rogue")
        result = accept(self.db, self.enrolled, None, self.attestations(rogue))
        self.assertNotAuthenticated(result)
        loose = evidence.TrustedKeys(list(self.enrolled.keys.values()) + [rogue.public_pem])
        loose.hosts.update(self.enrolled.hosts)
        self.assertNotAuthenticated(accept(self.db, loose, None, self.attestations(rogue)))

    def test_must_fail_producer_key_not_enrolled_for_its_worker(self):
        elsewhere = self.dir / "elsewhere"
        elsewhere.mkdir()
        (elsewhere / "host-z.pem").write_bytes(self.signer.public_pem)  # wrong host for host-a
        (elsewhere / "host-b.pem").write_bytes(self.vsigner.public_pem)
        trusted = evidence.TrustedKeys.from_dir(elsewhere)
        result = accept(self.db, trusted, None, self.attestations())
        self.assertNotAuthenticated(result)
        self.assertFalse(any(a["enrolled_for_worker"] for a in result["authenticated"]))

    def test_must_fail_replay_to_another_operation(self):
        mine = self.attestations()
        swapped = {"inf:attempt-1": mine["h:attempt-1"], "h:attempt-1": mine["inf:attempt-1"]}
        result = accept(self.db, self.enrolled, None, swapped)
        self.assertNotAuthenticated(result)
        self.assertTrue(all(a["attestation_errors"] for a in result["authenticated"]), result)
        relabeled = {}
        for eid, att in mine.items():
            other = "h:attempt-1" if eid == "inf:attempt-1" else "inf:attempt-1"
            relabeled[eid] = {"statement": dict(att["statement"], execution_id=other),
                              "signature": att["signature"]}
        self.assertNotAuthenticated(accept(self.db, self.enrolled, None, relabeled))
        resigned = accept(self.db, self.enrolled, None,
                          self.attestations(operation_kind="test"))
        self.assertNotAuthenticated(resigned)

    def test_must_fail_replay_to_another_sha(self):
        for field in ("source_sha", "result_sha"):
            with self.subTest(field=field):
                self.assertNotAuthenticated(accept(
                    self.db, self.enrolled, None, self.attestations(**{field: "f" * 40})))
        mine = self.attestations()
        tampered = {e: {"statement": dict(a["statement"], source_sha="f" * 40),
                        "signature": a["signature"]} for e, a in mine.items()}
        self.assertNotAuthenticated(accept(self.db, self.enrolled, None, tampered))
        self.assertNotAuthenticated(accept(
            self.db, self.enrolled, None, self.attestations(evidence_signature_sha256="0" * 64)))

    def test_offline_recovery_still_reports_not_authenticated(self):
        # Copy of the worker database with no attestation file: reads fine, earns nothing.
        copy = str(self.dir / "copy.db")
        src = sqlite3.connect(self.db)
        dst = sqlite3.connect(copy)
        src.backup(dst)
        src.close(); dst.close()
        result = accept(copy, self.enrolled, "host-b")
        self.assertEqual(result["verdict"], "UNAUTHENTICATED", result)
        self.assertFalse(any(a["completed"] or a["credit"] for a in result["authenticated"]))
        self.assertEqual(result["errors"], [])
        self.assertEqual(
            accept(copy, self.enrolled, None, [{"statement": "junk"}, 5, None])["verdict"],
            "UNAUTHENTICATED")  # malformed attestations never crash acceptance

    def test_offline_acceptance_never_awards_engineering_credit(self):
        db = str(self.dir / "credit.db")
        ledger = Ledger(db, clock=lambda: RNOW)
        r = engine_receipt()  # worker vps-1, repo_modification, claims completion
        (self.registry / "vps-1.pem").write_bytes(self.signer.public_pem)
        trusted = evidence.TrustedKeys.from_dir(self.registry)
        stmt = evidence.statement_for_receipt(r, self.signer.key_id)
        env = {"statement": stmt, "signature": self.signer.sign(evidence.canonical(stmt))}
        evidence.ensure_table(ledger.db)
        ledger.db.commit()
        ledger.db.execute("BEGIN IMMEDIATE")
        ledger.record_in_transaction(r, {"verdict": "ACCEPTED", "credit": False})
        evidence.record_in_transaction(ledger.db, stmt, env["signature"])
        ledger.db.commit()
        vstmt = evidence.verifier_statement(r, env, self.vsigner.key_id)
        att = {"statement": vstmt, "signature": self.vsigner.sign(evidence.canonical(vstmt))}
        good = accept(db, trusted, None, [att])
        self.assertEqual((good["verdict"], good["authenticated"][0]["credit"]), ("PASS", False), good)
        self.assertTrue(good["authenticated"][0]["requires_live_verification"])
        self.assertFalse(good["authenticated"][0]["completed"])
        for claimed, atts in (("host-b", ()), (None, [])):
            bad = accept(db, trusted, claimed, atts)
            self.assertEqual(bad["verdict"], "UNAUTHENTICATED", bad)
            self.assertFalse(bad["authenticated"][0]["credit"])
        self_signed = evidence.verifier_statement(r, env, self.signer.key_id)
        mine = {"statement": self_signed,
                "signature": self.signer.sign(evidence.canonical(self_signed))}
        out = accept(db, trusted, None, [mine])
        self.assertEqual(out["verdict"], "SELF_CHECK", out)
        self.assertFalse(out["authenticated"][0]["credit"])

    def test_cli_requires_attestation_file_for_pass(self):
        from federation_automation import acceptance
        att = self.dir / "att.json"
        att.write_text(json.dumps(list(self.attestations().values())))
        base = ["--db", self.db, "--trusted-keys-dir", str(self.registry)]
        self.assertEqual(acceptance.main(base + ["--verifier-id", "host-b"]), 5)
        self.assertEqual(acceptance.main(base + ["--verifier-attestations", str(att)]), 0)


if __name__ == "__main__":
    unittest.main()
