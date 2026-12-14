"""Authenticated outbound-worker controller API for AIFT-OS.

This is the controller side of a narrow, outbound-only worker protocol. A
worker proves possession of an operator-enrolled Ed25519 host key, claims a
job from the existing durable queue, renews its lease, and returns a sealed
receipt plus an operation-bound Ed25519 evidence statement. The controller
atomically finishes the queue job and records the receipt in the existing
hash-chained ledger only after verifying the worker key, the evidence binding,
and (for source_verify PASS results) independently re-reading the same pinned
GitHub object.

No new queue, no new controller authority, no public terminal, and no GitHub
App private key on the worker. The controller mints a short-lived, read-only
installation token for the claimed repository; the worker uses it only to
execute the assigned source_verify operation.
"""
import argparse
import functools
import json
import os
import re
import secrets
import sqlite3
import sys
import threading
import time
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer

from .core import JOB_KINDS, READ, App, Blocked, Queue, repo_ok
from . import capabilities, evidence
from . import ulp_gate
from .evidence import TrustedKeys, credit_errors, operation_binding, verify_statement
from .receipts import Ledger, seal, verify as verify_receipt
from .remote_protocol import RemoteError, parse_enrollment, verify_signature
from .source_verify import verify as verify_source

SCHEMA = "aift.remote-controller/v1"
HOST_RE = re.compile(r"[A-Za-z0-9][A-Za-z0-9._-]{0,119}\Z")
NONCE_RE = re.compile(r"[0-9a-f]{64}\Z")


def _loopback(host):
    return host in ("127.0.0.1", "::1", "localhost")


def _locked(method):
    @functools.wraps(method)
    def wrapper(self, *args, **kwargs):
        with self.lock:
            return method(self, *args, **kwargs)
    return wrapper


class RemoteController:
    def __init__(self, db_path, trusted_keys_dir, app=None, github_factory=None,
                 job_kinds=("source_verify",), repos=("AIFreedomTrustFederation/AIFT-OS",),
                 lease_seconds=240, max_attempts=3, controller_id="aift-controller",
                 clock=time.time):
        if not isinstance(job_kinds, (tuple, list)) or not job_kinds:
            raise Blocked("At least one remote job kind is required")
        for kind in job_kinds:
            if kind not in JOB_KINDS:
                raise Blocked("Remote job kind is not admitted: " + str(kind)[:40])
        if not isinstance(repos, (tuple, list)) or not repos:
            raise Blocked("At least one remote repository is required")
        clean_repos = []
        for repo in repos:
            repo_ok(str(repo))
            clean_repos.append(str(repo))
        if not (isinstance(lease_seconds, int) and 30 <= lease_seconds <= 1800):
            raise Blocked("Invalid remote lease")
        if not (isinstance(max_attempts, int) and 1 <= max_attempts <= 1000):
            raise Blocked("Invalid remote attempt cap")
        self.db_path = db_path
        self.trusted_keys_dir = trusted_keys_dir
        self.app = app
        self.github_factory = github_factory
        self.job_kinds = tuple(job_kinds)
        self.repos = tuple(clean_repos)
        self.lease_seconds = lease_seconds
        self.max_attempts = max_attempts
        self.controller_id = str(controller_id)[:120]
        self.clock = clock or time.time
        self.queue = Queue(db_path, clock=self.clock, check_same_thread=False)
        self.ledger = Ledger(db_path, check_same_thread=False)
        self.lock = threading.RLock()
        self.trusted = TrustedKeys.from_dir(trusted_keys_dir)
        self._init_schema()

    def _init_schema(self):
        evidence.ensure_table(self.queue.db)
        with self.queue.db:
            self.queue.db.executescript("""
              CREATE TABLE IF NOT EXISTS workers(
                worker_id TEXT PRIMARY KEY, key_id TEXT NOT NULL,
                enrolled_at REAL NOT NULL, last_seen REAL NOT NULL,
                status TEXT NOT NULL,
                capabilities_json TEXT NOT NULL DEFAULT '[]',
                capabilities_observed_at REAL,
                revoked_at REAL,
                trust_status TEXT NOT NULL DEFAULT 'trusted');
              CREATE TABLE IF NOT EXISTS verifier_attestations(
                receipt_digest TEXT NOT NULL,
                execution_id TEXT NOT NULL,
                verifier_key_id TEXT NOT NULL,
                statement TEXT NOT NULL,
                signature TEXT NOT NULL,
                created_at REAL NOT NULL,
                PRIMARY KEY(receipt_digest, verifier_key_id));
              CREATE TABLE IF NOT EXISTS worker_nonces(
                worker_id TEXT NOT NULL, nonce TEXT NOT NULL, expires REAL NOT NULL,
                PRIMARY KEY(worker_id, nonce));
              CREATE INDEX IF NOT EXISTS idx_worker_nonces_expiry
                ON worker_nonces(expires);
              CREATE TABLE IF NOT EXISTS remote_leases(
                job_id TEXT PRIMARY KEY, worker_id TEXT NOT NULL, attempt INTEGER NOT NULL,
                nonce TEXT NOT NULL, expires REAL NOT NULL, claimed_at REAL NOT NULL);
              CREATE TABLE IF NOT EXISTS remote_claims(
                job_id TEXT PRIMARY KEY, attempts INTEGER NOT NULL,
                first_claimed REAL NOT NULL, last_claimed REAL NOT NULL);
            """)
            cols = {row[1] for row in self.queue.db.execute("PRAGMA table_info(remote_leases)").fetchall()}
            for name, ddl in (("ulps_parent", "TEXT"), ("ulps_fencing", "INTEGER")):
                if name not in cols:
                    self.queue.db.execute(f"ALTER TABLE remote_leases ADD COLUMN {name} {ddl}")
            worker_cols = {row[1] for row in self.queue.db.execute("PRAGMA table_info(workers)").fetchall()}
            for name, ddl in (("capabilities_json", "TEXT NOT NULL DEFAULT '[]'"),
                             ("capabilities_observed_at", "REAL"),
                             ("revoked_at", "REAL"),
                             ("trust_status", "TEXT NOT NULL DEFAULT 'trusted'")):
                if name not in worker_cols:
                    self.queue.db.execute(f"ALTER TABLE workers ADD COLUMN {name} {ddl}")

    def _worker_key(self, worker_id):
        if not isinstance(worker_id, str) or not HOST_RE.fullmatch(worker_id):
            return None
        path = os.path.join(self.trusted_keys_dir, worker_id + ".pem")
        try:
            if os.path.islink(path) or not os.path.isfile(path):
                return None
            with open(path, "rb") as handle:
                data = handle.read(4096)
        except OSError:
            return None
        if b"PRIVATE KEY" in data or not data.startswith(b"-----BEGIN PUBLIC KEY-----"):
            return None
        return data

    def _authenticate(self, worker_id, method, path, raw, headers, now=None, require_row=True):
        now = self.clock() if now is None else now
        public_pem = self._worker_key(worker_id)
        if public_pem is None:
            raise RemoteError(403, "worker_not_enrolled", "worker is not enrolled")
        if require_row:
            row = self.queue.db.execute(
                "SELECT key_id,status FROM workers WHERE worker_id=?", (worker_id,)).fetchone()
            if row is None or row["status"] != "active":
                raise RemoteError(403, "worker_not_enrolled", "worker is not enrolled")
            if row["key_id"] != self._key_id(public_pem):
                raise RemoteError(403, "worker_key_mismatch", "enrolled key does not match worker")
        try:
            timestamp = int(headers.get("X-AIFT-Timestamp", ""))
            nonce = headers.get("X-AIFT-Nonce", "")
            signature = headers.get("X-AIFT-Signature", "")
        except (TypeError, ValueError):
            raise RemoteError(400, "invalid_timestamp", "invalid timestamp header")
        ok, reason = verify_signature(public_pem, method, path, timestamp, nonce,
                                     raw, signature)
        if not ok:
            raise RemoteError(401, "invalid_signature", reason)
        if not isinstance(nonce, str) or not NONCE_RE.fullmatch(nonce):
            raise RemoteError(400, "invalid_nonce", "invalid nonce")
        with self.queue.db:
            self.queue.db.execute("BEGIN IMMEDIATE")
            inserted = self.queue.db.execute(
                "INSERT OR IGNORE INTO worker_nonces(worker_id,nonce,expires) VALUES(?,?,?)",
                (worker_id, nonce, now + 900)).rowcount
            if inserted != 1:
                raise RemoteError(409, "replayed_request", "request nonce already used")
            self.queue.db.execute(
                "UPDATE workers SET last_seen=? WHERE worker_id=?", (now, worker_id))
        return {"worker_id": worker_id, "timestamp": timestamp, "nonce": nonce}

    @staticmethod
    def _key_id(public_pem):
        from .evidence import key_id
        return key_id(public_pem)

    def _github_for(self, repo):
        if self.github_factory is not None:
            github = self.github_factory(repo)
            if not hasattr(github, "request") or not hasattr(github, "token"):
                raise Blocked("Invalid GitHub factory result")
            return github
        if self.app is None:
            raise Blocked("controller GitHub App credential not configured")
        return self.app.token(repo, READ)

    def _mint_token(self, repo):
        github = self._github_for(repo)
        token = getattr(github, "token", None)
        if not isinstance(token, str) or not token:
            raise Blocked("controller installation token unavailable")
        return token

    def _sweep_dead_letter(self, now=None):
        now = self.clock() if now is None else now
        rows = self.queue.db.execute(
            "SELECT job_id FROM remote_claims WHERE attempts>=?",
            (self.max_attempts,)).fetchall()
        for (job_id,) in rows:
            job = self.queue.db.execute(
                "SELECT id,kind,payload,attempts FROM jobs WHERE id=? AND state IN ('queued','retry')",
                (job_id,)).fetchone()
            if job is not None:
                self.queue.dead_queued(job_id, {"error_type": "RemoteAttemptLimitReached"},
                                       "remote_attempt_limit")

    def _recorded(self, receipt, job_id, attempt):
        if not isinstance(receipt, dict):
            return False
        try:
            digest = seal(receipt)["digest"]
        except Exception:
            return False
        row = self.ledger.db.execute(
            "SELECT worker,body FROM receipts WHERE digest=?", (digest,)).fetchone()
        if row is None:
            return False
        try:
            body = json.loads(row["body"])
        except ValueError:
            return False
        expected = f"{job_id}:attempt-{attempt}"[-200:].lstrip(":/.@+-")
        return (row["worker"] == body.get("worker") and
                body.get("execution_id") == expected and
                body.get("repository") == receipt.get("repository") and
                body.get("source_sha") == receipt.get("source_sha"))

    def _check_ulp_parent(self, worker_id, job_id, attempt, lease_nonce):
        lease = self.queue.db.execute(
            "SELECT worker_id,attempt,nonce,expires,ulps_parent,ulps_fencing "
            "FROM remote_leases WHERE job_id=?", (job_id,)).fetchone()
        if lease is None or lease["worker_id"] != worker_id or \
                lease["attempt"] != attempt or lease["nonce"] != lease_nonce or \
                lease["expires"] < self.clock():
            return False
        if not lease["ulps_parent"]:
            return False
        try:
            client = ulp_gate.get_client()
            parent = client.inspect(lease["ulps_parent"])
            result = client.check(parent["id"], worker_id, parent["fencing"],
                                  parent["scope"], parent["revision"])
            return isinstance(result, dict) and result.get("allowed") is True
        except Exception:
            return False

    def _verify_fixture_completion(self, worker_id, job, attempt, lease_nonce, payload, now):
        receipt = payload.get("receipt")
        bundle = payload.get("evidence")
        result = payload.get("result")
        attestation = payload.get("verifier_attestation")
        if not isinstance(receipt, dict) or not isinstance(bundle, dict) or \
                not isinstance(result, dict) or not isinstance(attestation, dict):
            raise RemoteError(400, "invalid_fixture_completion", "invalid completion body")
        if receipt.get("claims_completion") is True:
            raise RemoteError(409, "credit_claim_forbidden", "worker receipts cannot claim credit")
        try:
            digest = seal(receipt)["digest"]
        except Exception:
            raise RemoteError(400, "invalid_receipt", "receipt is not sealed") from None
        if receipt.get("worker") != worker_id:
            raise RemoteError(409, "worker_mismatch", "receipt worker mismatch")
        expected = f"{job['id']}:attempt-{attempt}"[-200:].lstrip(":/.@+-")
        if receipt.get("execution_id") != expected:
            raise RemoteError(409, "execution_mismatch", "receipt execution mismatch")
        try:
            source = json.loads(job["payload"])
        except ValueError:
            raise RemoteError(409, "invalid_job_payload", "job payload is not JSON") from None
        if receipt.get("repository") != source.get("repo"):
            raise RemoteError(409, "repository_mismatch", "receipt repository mismatch")
        if receipt.get("source_sha") != source.get("head"):
            raise RemoteError(409, "source_mismatch", "receipt source mismatch")
        if receipt.get("operation", {}).get("kind") not in ("repo_modification", "test"):
            raise RemoteError(409, "operation_mismatch", "receipt operation mismatch")
        if receipt.get("result_sha") != result.get("result_sha") or \
                receipt.get("result_sha") == source.get("head"):
            raise RemoteError(409, "result_mismatch", "receipt/result SHA mismatch")
        if receipt.get("changed_files") != result.get("changed_files") or \
                receipt.get("tests") != result.get("tests") or \
                receipt.get("artifacts") != result.get("artifacts"):
            raise RemoteError(409, "result_mismatch", "receipt/result details mismatch")
        verifier = result.get("verifier") if isinstance(result.get("verifier"), dict) else {}
        statement = attestation.get("statement")
        if not isinstance(statement, dict):
            raise RemoteError(400, "invalid_verifier_attestation", "invalid attestation")
        if verifier.get("key_id") != statement.get("verifier_key_id"):
            raise RemoteError(409, "verifier_key_mismatch", "result/attestation verifier key mismatch")
        if self.trusted.host_of(statement.get("verifier_key_id")) != verifier.get("host_id"):
            raise RemoteError(409, "verifier_host_mismatch", "result/attestation verifier host mismatch")
        verdict = verify_receipt(receipt, None, self.ledger, now=now, record=False)
        # A PENDING offline verdict means the receipt is internally consistent
        # but its external artifacts are not independently checked by the
        # receipt-only verifier.  The independent verifier attestation is
        # checked immediately below and binds those exact artifacts; accept the
        # pending state only when that independent attestation passes.
        pending_offline = (verdict["verdict"] == "PENDING" and
                          not verdict.get("errors") and
                          all("offline" in item for item in verdict.get("pending", [])))
        if verdict["verdict"] not in ("ACCEPTED", "PENDING") or verdict.get("credit"):
            raise RemoteError(409, "receipt_rejected",
                              "receipt failed verification: " + json.dumps(verdict)[:1000])
        if verdict["verdict"] == "PENDING" and not pending_offline:
            raise RemoteError(409, "receipt_pending",
                              "receipt has unresolved non-offline pending evidence")
        errors = credit_errors(receipt, payload.get("evidence"), self.trusted, attestation=attestation)
        if errors:
            raise RemoteError(409, "fixture_verification_failed",
                             "independent verifier rejection: " + "; ".join(errors)[:300])
        if not self._check_ulp_parent(worker_id, job["id"], attempt, lease_nonce):
            raise RemoteError(409, "lease_invalid", "ULP-001 parent lease is not current")
        control = self._control_admission(worker_id, job["id"], attempt, lease_nonce)
        if not control.get("ok"):
            raise RemoteError(409, "capability_denied", control.get("reason", "control denied"))
        return digest, bundle.get("statement"), bundle.get("signature")

    def _verify_completion(self, worker_id, job, attempt, lease_nonce, payload, now):
        receipt = payload.get("receipt")
        bundle = payload.get("evidence")
        result = payload.get("result")
        if job["kind"] == "fixture_task":
            return self._verify_fixture_completion(worker_id, job, attempt, lease_nonce,
                                                 payload, now)
        if not isinstance(receipt, dict) or not isinstance(bundle, dict):
            raise RemoteError(400, "invalid_completion", "invalid completion body")
        if not isinstance(result, dict):
            raise RemoteError(400, "invalid_result", "result must be an object")
        if receipt.get("claims_completion") is True:
            raise RemoteError(409, "credit_claim_forbidden", "worker receipts cannot claim credit")
        try:
            digest = seal(receipt)["digest"]
        except Exception:
            raise RemoteError(400, "invalid_receipt", "receipt is not sealed")
        if receipt.get("worker") != worker_id:
            raise RemoteError(409, "worker_mismatch", "receipt worker mismatch")
        expected = f"{job['id']}:attempt-{attempt}"[-200:].lstrip(":/.@+-")
        if receipt.get("execution_id") != expected:
            raise RemoteError(409, "execution_mismatch", "receipt execution mismatch")
        try:
            source = json.loads(job["payload"])
        except ValueError:
            raise RemoteError(409, "invalid_job_payload", "job payload is not JSON")
        if receipt.get("repository") != source.get("repo"):
            raise RemoteError(409, "repository_mismatch", "receipt repository mismatch")
        if receipt.get("source_sha") != source.get("head"):
            raise RemoteError(409, "source_mismatch", "receipt source mismatch")
        if receipt.get("operation", {}).get("kind") != "api_read":
            raise RemoteError(409, "operation_mismatch", "receipt operation mismatch")
        if receipt.get("classification") not in ("PASS", "FAIL"):
            raise RemoteError(400, "invalid_classification", "invalid receipt classification")
        verdict = verify_receipt(receipt, None, self.ledger, now=now, record=False)
        if verdict["verdict"] != "ACCEPTED" or verdict["credit"]:
            raise RemoteError(409, "receipt_rejected",
                              "receipt failed verification: " + json.dumps(verdict)[:1000])
        statement = bundle.get("statement")
        signature = bundle.get("signature")
        if not isinstance(statement, dict) or not isinstance(signature, str):
            raise RemoteError(400, "invalid_evidence", "invalid evidence bundle")
        errors = verify_statement(statement, signature, self.trusted, receipt)
        if errors:
            raise RemoteError(409, "evidence_invalid", "evidence verification failed")
        if self.trusted.host_of(statement.get("key_id")) != worker_id:
            raise RemoteError(409, "worker_key_mismatch", "evidence key is not enrolled for this worker")
        binding_job = dict(job)
        binding_job["attempts"] = attempt - 1
        if statement.get("operation") != operation_binding(binding_job):
            raise RemoteError(409, "operation_mismatch", "evidence operation mismatch")
        if receipt.get("classification") == "PASS":
            try:
                api = self._github_for(source["repo"])
                actual = verify_source(api, source)
            except Exception:
                raise RemoteError(503, "verification_unavailable",
                                 "controller re-verification unavailable")
            if actual != result:
                raise RemoteError(409, "result_mismatch",
                                 "result does not match controller re-verification")
        return digest, statement, signature

    @_locked
    def enroll(self, payload, raw, headers):
        try:
            worker_id = parse_enrollment(payload)
        except ValueError as error:
            raise RemoteError(400, "invalid_enrollment", str(error))
        public_pem = self._worker_key(worker_id)
        if public_pem is None:
            raise RemoteError(403, "worker_not_enrolled", "worker public key is not enrolled")
        if not isinstance(payload.get("public_key"), str) or \
                payload["public_key"].strip() != public_pem.decode().strip():
            raise RemoteError(403, "key_mismatch", "enrolled key does not match request")
        row = self.queue.db.execute(
            "SELECT status,capabilities_json,capabilities_observed_at,revoked_at "
            "FROM workers WHERE worker_id=?", (worker_id,)).fetchone()
        if row is not None and row["status"] != "active":
            # A revoked worker must not be reactivated by restarting it or
            # resubmitting /v1/enroll. Reinstatement requires an explicit
            # operator action outside this endpoint.
            raise RemoteError(403, "worker_revoked",
                              "worker is revoked; reenrollment is not permitted")
        self._authenticate(worker_id, "POST", "/v1/enroll", raw, headers,
                          require_row=False)
        now = self.clock()
        capabilities_json = row["capabilities_json"] if row else "[]"
        capabilities_observed = row["capabilities_observed_at"] if row else None
        declared = payload.get("capabilities")
        if declared is not None:
            try:
                capabilities.validate_declaration(declared)
            except capabilities.CapabilityError as error:
                raise RemoteError(400, "invalid_capabilities", str(error)) from None
            if declared["key_id"] != self._key_id(public_pem):
                raise RemoteError(403, "capability_key_mismatch",
                                  "capability key_id does not match the worker key")
            capabilities_json = json.dumps(declared, sort_keys=True)
            observed = payload.get("capabilities_observed_at")
            if observed is not None:
                if isinstance(observed, (int, float)) and not isinstance(observed, bool):
                    capabilities_observed = float(observed)
                else:
                    parsed = capabilities._stamp(observed)
                    if parsed is None:
                        raise RemoteError(400, "invalid_capabilities_observed_at",
                                         "capabilities_observed_at must be a timestamp")
                    capabilities_observed = parsed
        with self.queue.db:
            self.queue.db.execute(
                "INSERT INTO workers("
                "worker_id,key_id,enrolled_at,last_seen,status,"
                "capabilities_json,capabilities_observed_at)"
                " VALUES(?,?,?,?, 'active',?,?)"
                " ON CONFLICT(worker_id) DO UPDATE SET key_id=excluded.key_id,"
                " enrolled_at=workers.enrolled_at,last_seen=excluded.last_seen,"
                " status='active',capabilities_json=excluded.capabilities_json,"
                " capabilities_observed_at=excluded.capabilities_observed_at",
                (worker_id, self._key_id(public_pem), now, now,
                 capabilities_json, capabilities_observed))
        return 200, {"status": "enrolled", "worker_id": worker_id,
                    "key_id": self._key_id(public_pem), "controller_id": self.controller_id,
                    "lease_seconds": self.lease_seconds, "max_attempts": self.max_attempts,
                    "job_kinds": list(self.job_kinds), "repos": list(self.repos)}

    def _worker_row(self, worker_id):
        return self.queue.db.execute(
            "SELECT * FROM workers WHERE worker_id=?", (worker_id,)).fetchone()

    def _job_dict(self, job):
        return {"id": job["id"], "kind": job["kind"], "payload": job["payload"],
                "attempts": job["attempts"]}

    def _admit_job(self, worker_id, job, now=None):
        """Controller-side admission: identity, freshness, requirements and isolation."""
        row = self._worker_row(worker_id)
        if row is None or row["status"] != "active":
            raise capabilities.CapabilityError("worker is not active")
        if row["revoked_at"] is not None:
            raise capabilities.CapabilityError("worker is revoked")
        if job["kind"] != "fixture_task":
            # Existing source_verify/inference jobs do not carry node
            # requirements; they remain admitted by the existing protocol.
            return True
        try:
            source = json.loads(job["payload"])
            requirements = source.get("requirements")
        except (ValueError, AttributeError):
            raise capabilities.CapabilityError("invalid fixture job payload") from None
        if not isinstance(requirements, dict):
            raise capabilities.CapabilityError("fixture job is missing requirements")
        if not row["capabilities_json"]:
            raise capabilities.CapabilityError("worker has no capability declaration")
        try:
            declaration = json.loads(row["capabilities_json"])
        except ValueError:
            raise capabilities.CapabilityError("invalid stored capability declaration") from None
        capabilities.admit(declaration, requirements, now=now, trusted=self.trusted,
                          worker_key_id=row["key_id"])
        return True

    def _eligible_for_worker(self, worker_id):
        def eligible(job_row):
            try:
                self._admit_job(worker_id, self._job_dict(job_row), self.clock())
                return True
            except capabilities.CapabilityError:
                return False
        return eligible

    def _control_admission(self, worker_id, job_id, attempt, lease_nonce):
        now = self.clock()
        lease = self.queue.db.execute(
            "SELECT worker_id,attempt,nonce,expires,ulps_parent,ulps_fencing "
            "FROM remote_leases WHERE job_id=?", (job_id,)).fetchone()
        if lease is None:
            return {"ok": False, "reason": "lease_missing"}
        if (lease["worker_id"] != worker_id or lease["attempt"] != attempt or
                lease["nonce"] != lease_nonce or lease["expires"] < now):
            return {"ok": False, "reason": "lease_invalid"}
        job = self.queue.db.execute("SELECT * FROM jobs WHERE id=?", (job_id,)).fetchone()
        if job is None:
            return {"ok": False, "reason": "job_missing"}
        try:
            self._admit_job(worker_id, self._job_dict(job), now)
        except capabilities.CapabilityError as error:
            row = self._worker_row(worker_id)
            return {"ok": False, "reason": str(error), "worker_id": worker_id,
                    "job_id": job_id, "status": row["status"] if row else None,
                    "revoked_at": row["revoked_at"] if row else None,
                    "capabilities_observed_at": row["capabilities_observed_at"] if row else None}
        row = self._worker_row(worker_id)
        return {"ok": True, "worker_id": worker_id, "job_id": job_id,
                "status": row["status"], "revoked_at": row["revoked_at"],
                "capabilities_observed_at": row["capabilities_observed_at"]}

    @_locked
    def control(self, payload, raw, headers):
        if not isinstance(payload, dict):
            raise RemoteError(400, "invalid_control", "request body must be an object")
        worker_id = payload.get("worker_id")
        job_id = payload.get("job_id")
        attempt = payload.get("attempt")
        lease_nonce = payload.get("lease_nonce")
        if not all(isinstance(value, str) for value in (worker_id, job_id, lease_nonce)) or \
                not isinstance(attempt, int) or isinstance(attempt, bool):
            raise RemoteError(400, "invalid_control", "invalid control body")
        self._authenticate(worker_id, "POST", "/v1/control", raw, headers)
        return 200, self._control_admission(worker_id, job_id, attempt, lease_nonce)

    @_locked
    def claim(self, payload, raw, headers):
        if not isinstance(payload, dict):
            raise RemoteError(400, "invalid_claim", "request body must be an object")
        worker_id = payload.get("worker_id")
        if not isinstance(worker_id, str):
            raise RemoteError(400, "invalid_claim", "worker_id is required")
        self._authenticate(worker_id, "POST", "/v1/claim", raw, headers)
        now = self.clock()
        if self.queue.paused():
            raise RemoteError(409, "queue_paused", "queue is paused")
        if self._worker_row(worker_id) is None:
            raise RemoteError(403, "worker_not_enrolled", "worker is not enrolled")
        self._sweep_dead_letter(now)
        eligible = self._eligible_for_worker(worker_id)
        for _ in range(20):
            lease_nonce = secrets.token_hex(32)
            job = self.queue.claim_for(worker_id, self.job_kinds, self.repos,
                                       self.lease_seconds, lease_nonce, eligible=eligible)
            if job is None:
                return 200, {"status": "idle", "controller_id": self.controller_id,
                             "worker_id": worker_id}
            attempts = self.queue.db.execute(
                "SELECT attempts FROM remote_claims WHERE job_id=?", (job["id"],)).fetchone()
            if attempts is not None and attempts["attempts"] >= self.max_attempts:
                self.queue.dead_queued(job["id"], {"error_type": "RemoteAttemptLimitReached"},
                                       "remote_attempt_limit")
                continue
            try:
                source = json.loads(job["payload"])
                token = self._mint_token(source["repo"])
            except Exception:
                self.queue.release_claim(job["id"], worker_id, lease_nonce, delay=30)
                with self.queue.db:
                    self.queue.db.execute(
                        "INSERT INTO audit(ts,event,subject,detail) VALUES(?,?,?,?)",
                        (now, "claim_token_error", job["id"], "controller_token_failure"))
                raise RemoteError(503, "controller_credential_unavailable",
                                 "cannot mint scoped token")
            try:
                # Scope the parent to this lease/claim so a reclaimed job gets a
                # fresh parent instead of colliding with the previous holder's.
                parent_scope = f"job:{job['id']}:{lease_nonce[:16]}"
                parent = ulp_gate.acquire_parent(ulp_gate.get_client(), worker_id,
                                                {"id": job["id"], "payload": source},
                                                scope=parent_scope)
                with self.queue.db:
                    self.queue.db.execute(
                        "UPDATE remote_leases SET ulps_parent=?, ulps_fencing=? WHERE job_id=?",
                        (parent["id"], parent["fencing"], job["id"]))
            except Exception as exc:
                print(f"remote_controller_ulps_claim_failed: {exc}", flush=True)
                self.queue.release_claim(job["id"], worker_id, lease_nonce, delay=30)
                raise RemoteError(503, "engineering_lease_unavailable",
                                 "ULP-001 parent lease unavailable")
            return 200, {
                "status": "claimed",
                "controller_id": self.controller_id,
                "worker_id": worker_id,
                "job": {"id": job["id"], "kind": job["kind"],
                        "payload": json.loads(job["payload"]), "attempts": job["attempts"],
                        "lease_expires": job["lease"]},
                "lease_seconds": self.lease_seconds,
                "lease_nonce": lease_nonce,
                "ulps_parent": parent,
                "prev_digest": self.ledger.head(worker_id),
                "github": {"token": token, "api": "https://api.github.com"},
                "max_attempts": self.max_attempts,
            }
        raise RemoteError(503, "no_claim", "could not claim a job")

    @_locked
    def renew(self, payload, raw, headers):
        if not isinstance(payload, dict):
            raise RemoteError(400, "invalid_renew", "request body must be an object")
        worker_id = payload.get("worker_id")
        job_id = payload.get("job_id")
        attempt = payload.get("attempt")
        lease_nonce = payload.get("lease_nonce")
        if not all(isinstance(value, str) for value in (worker_id, job_id, lease_nonce)) or \
                not isinstance(attempt, int) or isinstance(attempt, bool):
            raise RemoteError(400, "invalid_renew", "invalid renewal body")
        self._authenticate(worker_id, "POST", "/v1/renew", raw, headers)
        now = self.clock()
        lease = self.queue.db.execute(
            "SELECT worker_id,attempt,nonce,expires,ulps_parent,ulps_fencing FROM remote_leases WHERE job_id=?",
            (job_id,)).fetchone()
        if (lease is None or lease["worker_id"] != worker_id or
                lease["attempt"] != attempt or lease["nonce"] != lease_nonce or
                lease["expires"] < now):
            raise RemoteError(409, "lease_invalid", "lease is not current")
        job = self.queue.db.execute("SELECT * FROM jobs WHERE id=?", (job_id,)).fetchone()
        if job is None:
            raise RemoteError(404, "job_not_found", "job does not exist")
        try:
            self._admit_job(worker_id, self._job_dict(job), now)
        except capabilities.CapabilityError as error:
            raise RemoteError(409, "capability_denied", str(error)) from None
        if not lease["ulps_parent"]:
            raise RemoteError(409, "lease_invalid", "engineering lease is not recorded")
        try:
            ulp_gate.renew_parent(ulp_gate.get_client(),
                                  {"id": lease["ulps_parent"], "fencing": lease["ulps_fencing"]},
                                  lease["worker_id"], ttl=600)
        except Exception:
            raise RemoteError(409, "lease_invalid", "engineering lease renewal failed")
        if not self.queue.renew({"id": job_id, "attempts": attempt - 1}, self.lease_seconds):
            raise RemoteError(409, "lease_invalid", "queue lease is not current")
        with self.queue.db:
            self.queue.db.execute(
                "UPDATE remote_leases SET expires=? WHERE job_id=?", (now + self.lease_seconds, job_id))
        return 200, {"status": "renewed", "lease_seconds": self.lease_seconds,
                    "lease_expires": now + self.lease_seconds}

    @_locked
    def finish(self, payload, raw, headers):
        if not isinstance(payload, dict):
            raise RemoteError(400, "invalid_finish", "request body must be an object")
        worker_id = payload.get("worker_id")
        job_id = payload.get("job_id")
        attempt = payload.get("attempt")
        lease_nonce = payload.get("lease_nonce")
        if not all(isinstance(value, str) for value in (worker_id, job_id, lease_nonce)) or \
                not isinstance(attempt, int) or isinstance(attempt, bool):
            raise RemoteError(400, "invalid_finish", "invalid finish body")
        self._authenticate(worker_id, "POST", "/v1/finish", raw, headers)
        now = self.clock()
        receipt = payload.get("receipt") if isinstance(payload.get("receipt"), dict) else {}
        try:
            digest = seal(receipt)["digest"] if receipt else None
        except Exception:
            digest = None
        if digest is not None and self._recorded(receipt, job_id, attempt):
            return 200, {"status": "duplicate", "job_id": job_id, "attempt": attempt,
                         "receipt_digest": digest}
        job = self.queue.db.execute("SELECT * FROM jobs WHERE id=?", (job_id,)).fetchone()
        if job is None:
            raise RemoteError(404, "job_not_found", "job does not exist")
        lease = self.queue.db.execute(
            "SELECT worker_id,attempt,nonce,expires,ulps_parent,ulps_fencing FROM remote_leases WHERE job_id=?",
            (job_id,)).fetchone()
        if lease is None:
            raise RemoteError(409, "lease_missing", "lease is not current")
        if (lease["worker_id"] != worker_id or lease["attempt"] != attempt or
                lease["nonce"] != lease_nonce or lease["expires"] < now):
            raise RemoteError(409, "lease_invalid", "lease is not current")
        try:
            self._admit_job(worker_id, self._job_dict(job), now)
        except capabilities.CapabilityError as error:
            raise RemoteError(409, "capability_denied", str(error)) from None
        digest, statement, signature = self._verify_completion(
            worker_id, job, attempt, lease_nonce, payload, now)

        def persist(connection, state):
            tx_ledger = Ledger(None, clock=lambda: now, connection=connection)
            verdict = verify_receipt(receipt, None, tx_ledger, now=now, record=False)
            if job["kind"] == "fixture_task":
                attestation = payload.get("verifier_attestation")
                errors = credit_errors(receipt, payload.get("evidence"), self.trusted, attestation=attestation)
                if errors:
                    raise Blocked("independent verifier rejection: " + "; ".join(errors)[:300])
                pending_offline = (verdict["verdict"] == "PENDING" and
                                  not verdict.get("errors") and
                                  all("offline" in item for item in verdict.get("pending", [])))
                if verdict["verdict"] not in ("ACCEPTED", "PENDING") or verdict.get("credit"):
                    raise Blocked("receipt not accepted")
                if verdict["verdict"] == "PENDING" and not pending_offline:
                    raise Blocked("receipt has unresolved pending verification")
            else:
                if verdict["verdict"] != "ACCEPTED" or verdict["credit"]:
                    raise Blocked("receipt not accepted")
            tx_ledger.record_in_transaction(receipt, verdict)
            from . import evidence
            evidence.record_in_transaction(connection, statement, signature)
            if job["kind"] == "fixture_task":
                attestation = payload.get("verifier_attestation")
                if not isinstance(attestation, dict) or not isinstance(attestation.get("statement"), dict):
                    raise Blocked("missing verifier attestation")
                connection.execute(
                    "INSERT INTO verifier_attestations("
                    "receipt_digest,execution_id,verifier_key_id,statement,signature,created_at)"
                    " VALUES(?,?,?,?,?,?)",
                    (receipt["digest"], receipt["execution_id"],
                     attestation["statement"]["verifier_key_id"],
                     json.dumps(attestation["statement"], sort_keys=True),
                     attestation["signature"], now))

        finish_job = dict(job)
        finish_job["attempts"] = attempt - 1
        try:
            state = self.queue.finish(finish_job, result=payload.get("result"), on_finish=persist,
                                      lease_nonce=lease_nonce)
        except Blocked:
            raise RemoteError(409, "finish_rejected", "finish was not accepted")
        except Exception as error:
            print("remote_controller_finish_error", type(error).__name__, flush=True)
            raise RemoteError(500, "internal_error", "finish could not be completed")
        if state != "done":
            raise RemoteError(409, "finish_rejected", "finish did not complete")
        try:
            if lease["ulps_parent"]:
                ulp_gate.release_parent(ulp_gate.get_client(),
                                        {"id": lease["ulps_parent"], "fencing": lease["ulps_fencing"]},
                                        lease["worker_id"])
        except Exception:
            print("remote_controller_ulps_release_failed", flush=True)
        return 200, {"status": "done", "job_id": job_id, "attempt": attempt,
                    "classification": receipt.get("classification"),
                    "receipt_digest": digest}

    def handle(self, method, path, raw, headers):
        if path == "/v1/enroll":
            return self.enroll(json.loads(raw), raw, headers)
        if path == "/v1/claim":
            return self.claim(json.loads(raw), raw, headers)
        if path == "/v1/renew":
            return self.renew(json.loads(raw), raw, headers)
        if path == "/v1/finish":
            return self.finish(json.loads(raw), raw, headers)
        if path == "/v1/control":
            return self.control(json.loads(raw), raw, headers)
        raise RemoteError(404, "not_found", "unknown endpoint")


class Handler(BaseHTTPRequestHandler):
    protocol_version = "HTTP/1.1"
    controller = None

    def log_message(self, *_args):
        pass  # never log request bodies, tokens or signatures

    def _send(self, status, payload):
        body = json.dumps(payload, sort_keys=True).encode()
        self.send_response(status)
        self.send_header("Content-Type", "application/json")
        self.send_header("Content-Length", str(len(body)))
        self.send_header("Cache-Control", "no-store")
        self.end_headers()
        self.wfile.write(body)

    def do_GET(self):
        if self.path == "/healthz":
            return self._send(200, {"status": "ok", "controller": self.controller.controller_id})
        return self._send(404, {"error": "not_found"})

    def do_POST(self):
        path = self.path.split("?", 1)[0]
        if path not in ("/v1/enroll", "/v1/claim", "/v1/renew", "/v1/finish", "/v1/control"):
            return self._send(404, {"error": "not_found"})
        try:
            length = int(self.headers.get("Content-Length", "0"))
        except ValueError:
            return self._send(400, {"error": "invalid_length"})
        if not 0 < length <= 262144:
            return self._send(413, {"error": "invalid_size"})
        raw = self.rfile.read(length)
        if len(raw) != length:
            return self._send(400, {"error": "invalid_length"})
        try:
            payload = json.loads(raw)
        except ValueError:
            return self._send(400, {"error": "invalid_json"})
        try:
            status, response = self.controller.handle("POST", path, raw, self.headers)
        except RemoteError as error:
            return self._send(error.status, {"error": error.code, "message": error.message})
        except Exception as error:
            print("remote_controller_request_error", type(error).__name__, flush=True)
            return self._send(500, {"error": "internal_error", "message": "request failed"})
        return self._send(status, response)


def make_server(controller, bind, port):
    Handler.controller = controller
    return ThreadingHTTPServer((bind, port), Handler)


def main(argv=None):
    parser = argparse.ArgumentParser(description=__doc__.split("\n")[0])
    parser.add_argument("--db", default="aift-remote.sqlite3")
    parser.add_argument("--trusted-keys-dir", default="config/trusted-evidence-keys")
    parser.add_argument("--bind", default=os.getenv("AIFT_REMOTE_BIND", "127.0.0.1"))
    parser.add_argument("--port", type=int, default=int(os.getenv("AIFT_REMOTE_PORT", "8788")))
    parser.add_argument("--controller-id", default=os.getenv("AIFT_CONTROLLER_ID", "aift-controller"))
    parser.add_argument("--lease", type=int, default=int(os.getenv("AIFT_REMOTE_LEASE", "240")))
    parser.add_argument("--max-attempts", type=int,
                        default=int(os.getenv("AIFT_REMOTE_MAX_ATTEMPTS", "3")))
    parser.add_argument("--job-kinds", default=os.getenv("AIFT_REMOTE_JOB_KINDS", "source_verify"))
    parser.add_argument("--repos", default=os.getenv(
        "AIFT_REMOTE_REPOS", "AIFreedomTrustFederation/AIFT-OS"))
    parser.add_argument("--app-key", default=os.getenv("AIFT_APP_PRIVATE_KEY_FILE", ""))
    args = parser.parse_args(argv)
    kinds = tuple(item.strip() for item in args.job_kinds.split(",") if item.strip())
    repos = tuple(item.strip() for item in args.repos.split(",") if item.strip())
    app = None
    if args.app_key:
        app = App(args.app_key)
        app.identify()
    controller = RemoteController(
        args.db, args.trusted_keys_dir, app=app, job_kinds=kinds, repos=repos,
        lease_seconds=args.lease, max_attempts=args.max_attempts,
        controller_id=args.controller_id)
    if not _loopback(args.bind) and os.getenv("AIFT_REMOTE_ALLOW_PLAIN") != "1":
        print("refusing to bind a plain HTTP controller off-loopback; "
              "terminate TLS in a reverse proxy or set AIFT_REMOTE_ALLOW_PLAIN=1",
              file=sys.stderr)
        return 2
    server = make_server(controller, args.bind, args.port)
    print(json.dumps({"event": "remote_controller_started", "controller_id": controller.controller_id,
                     "bind": args.bind, "port": args.port, "paused": controller.queue.paused(),
                     "job_kinds": list(controller.job_kinds), "repos": list(controller.repos)}),
          flush=True)
    try:
        server.serve_forever()
    except KeyboardInterrupt:
        pass
    finally:
        server.server_close()
    return 0


if __name__ == "__main__":
    sys.exit(main())