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
    AetherionLocal, ProviderUnavailable, Registry, endpoint_ok,
)
from federation_automation import hostkey
from federation_automation.receipts import verify
from test_execution_receipts import NOW as RNOW, FakeEvidence, receipt as engine_receipt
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

    def test_independent_acceptance_verdicts(self):
        fake = self.server()
        with self.env(fake.url):
            self.execute(self.inference_job(), work)
        self.q.enqueue("plain", "audit", {"repo": REPO})
        self.execute(self.q.claim(), lambda *_: {"repo": REPO}, signer=None)  # unsigned receipt
        result = accept(self.db, self.trusted, "host-b")
        self.assertEqual(result["verdict"], "PASS", result)
        self.assertEqual([a["execution_id"] for a in result["authenticated"]], ["inf:attempt-1"])
        self.assertEqual(result["unverified"], ["plain:attempt-1"])
        self.assertFalse(any(a["credit"] for a in result["authenticated"]))
        self.assertEqual(accept(self.db, self.trusted, "host-a")["verdict"], "SELF_CHECK")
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
        self.trusted = evidence.TrustedKeys([self.signer.public_pem])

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


class EnrolledAcceptanceTests(EvidenceBase):
    def test_completed_only_for_enrolled_independent_execution(self):
        registry = self.dir / "registry"
        registry.mkdir()
        (registry / "host-a.pem").write_bytes(self.signer.public_pem)
        trusted = evidence.TrustedKeys.from_dir(registry)
        fake = self.server()
        with self.env(fake.url):
            self.execute(self.inference_job(), work)
        with patch.dict(os.environ, {"AIFT_ENGINE_DISPATCH": "gpt"}):
            self.execute(self.inference_job("h", provider="engine:gpt"), work)
        result = accept(self.db, trusted, "host-b")
        entries = {a["execution_id"]: a for a in result["authenticated"]}
        self.assertEqual(result["verdict"], "PASS")
        self.assertTrue(entries["inf:attempt-1"]["completed"])
        self.assertFalse(entries["h:attempt-1"]["completed"])  # handoff never completes
        self.assertFalse(any(a["credit"] for a in result["authenticated"]))  # no claim made
        self_check = accept(self.db, trusted, "host-a")
        self.assertFalse(any(a["completed"] for a in self_check["authenticated"]))
        unenrolled = accept(self.db, self.trusted, "host-b")
        self.assertFalse(any(a["completed"] for a in unenrolled["authenticated"]))


if __name__ == "__main__":
    unittest.main()
