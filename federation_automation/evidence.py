"""Authenticated, operation-bound execution evidence (V10.1, shadow mode).

Each finished worker attempt can be bound to an Ed25519 signature made with an
owner-private host key. The signed statement binds the exact queue operation
(job id, attempt, kind, repository, payload digest, source SHA), the sealed
execution receipt digest, and, for inference, the provider request/response
digests. Any host holding only the *public* key can verify it independently.

This does not lift the #166 completion-credit quarantine: receipts still never
receive completion credit until the operator approves enabling it. Signing uses
the OpenSSL CLI already required by the worker; key material never enters
arguments, logs or receipts.
"""
import base64
import hashlib
import json
import os
import re
import subprocess
import tempfile

from .core import Blocked, read_private

SCHEMA = "aift.operation-evidence/v1"
ED25519_SPKI_PREFIX = bytes.fromhex("302a300506032b6570032100")
HEX64 = re.compile(r"[0-9a-f]{64}\Z")


def canonical(value):
    return json.dumps(value, sort_keys=True, separators=(",", ":"), ensure_ascii=False).encode()


def _openssl(args, data=None, timeout=10):
    try:
        return subprocess.run(["openssl"] + args, input=data, stdout=subprocess.PIPE,
                              stderr=subprocess.DEVNULL, check=True, timeout=timeout).stdout
    except (OSError, subprocess.SubprocessError):
        raise Blocked("OpenSSL evidence operation failed") from None


def key_id(public_pem):
    der = _openssl(["pkey", "-pubin", "-outform", "DER"], public_pem)
    if len(der) != 44 or not der.startswith(ED25519_SPKI_PREFIX):
        raise Blocked("Evidence key must be Ed25519")
    return hashlib.sha256(der).hexdigest()


class Signer:
    """Owner-private Ed25519 host key (0600 regular file, never a symlink)."""

    def __init__(self, key_path):
        pem = read_private(key_path)
        if not pem.startswith(b"-----BEGIN PRIVATE KEY-----"):
            raise Blocked("Expected PKCS#8 Ed25519 evidence key")
        del pem
        self.key_path = key_path
        self.public_pem = _openssl(["pkey", "-in", key_path, "-pubout"])
        self.key_id = key_id(self.public_pem)

    def sign(self, data):
        with tempfile.TemporaryDirectory() as folder:
            message = os.path.join(folder, "m")
            with open(message, "wb") as handle:
                handle.write(data)
            raw = _openssl(["pkeyutl", "-sign", "-inkey", self.key_path, "-rawin", "-in", message])
        if len(raw) != 64:
            raise Blocked("Unexpected Ed25519 signature length")
        return base64.b64encode(raw).decode()


class TrustedKeys:
    """Public keys only. Verification needs no private material."""

    def __init__(self, pems=()):
        self.keys = {}
        for pem in pems:
            self.keys[key_id(pem)] = pem

    @classmethod
    def from_files(cls, paths):
        pems = []
        for path in paths:
            with open(path, "rb") as handle:
                pems.append(handle.read(4096))
        return cls(pems)

    def verify(self, data, signature, kid):
        pem = self.keys.get(kid)
        if pem is None:
            return False
        try:
            raw = base64.b64decode(signature, validate=True)
        except (ValueError, TypeError):
            return False
        if len(raw) != 64:
            return False
        with tempfile.TemporaryDirectory() as folder:
            paths = {}
            for name, content in (("m", data), ("s", raw), ("k", pem)):
                paths[name] = os.path.join(folder, name)
                with open(paths[name], "wb") as handle:
                    handle.write(content)
            result = subprocess.run(
                ["openssl", "pkeyutl", "-verify", "-pubin", "-inkey", paths["k"], "-rawin",
                 "-in", paths["m"], "-sigfile", paths["s"]],
                stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL, timeout=10, check=False)
        return result.returncode == 0


def operation_binding(job):
    """The exact queue operation one attempt executed (claim returns pre-increment attempts)."""
    payload = json.loads(job["payload"])
    head = payload.get("head")
    return {"job_id": job["id"], "attempt": int(job["attempts"]) + 1, "kind": job["kind"],
            "repository": payload.get("repo"),
            "payload_sha256": hashlib.sha256(canonical(payload)).hexdigest(),
            "source_sha": head if isinstance(head, str) and re.fullmatch(r"[0-9a-f]{40}", head) else None}


def provider_binding(outcome):
    if not isinstance(outcome, dict) or "request_sha256" not in outcome:
        return None
    return {"name": outcome.get("provider"), "executed": outcome.get("executed") is True,
            "request_sha256": outcome.get("request_sha256"),
            "response_sha256": outcome.get("response_sha256")}


def statement(receipt, job, outcome, signer_key_id):
    return {"schema": SCHEMA, "execution_id": receipt["execution_id"],
            "receipt_digest": receipt["digest"], "worker": receipt["worker"],
            "classification": receipt["classification"],
            "operation": operation_binding(job), "provider": provider_binding(outcome),
            "key_id": signer_key_id}


def ensure_table(db):
    db.executescript("""
      CREATE TABLE IF NOT EXISTS operation_evidence(
        execution_id TEXT PRIMARY KEY, receipt_digest TEXT NOT NULL UNIQUE,
        key_id TEXT NOT NULL, statement TEXT NOT NULL, signature TEXT NOT NULL);
      CREATE TRIGGER IF NOT EXISTS evidence_append_only BEFORE UPDATE ON operation_evidence
        BEGIN SELECT RAISE(ABORT, 'operation evidence is append-only'); END;
      CREATE TRIGGER IF NOT EXISTS evidence_no_delete BEFORE DELETE ON operation_evidence
        BEGIN SELECT RAISE(ABORT, 'operation evidence is append-only'); END;
    """)


def record_in_transaction(db, stmt, signature):
    if not db.in_transaction:
        raise ValueError("Evidence transaction must already be active")
    db.execute("INSERT INTO operation_evidence VALUES(?,?,?,?,?)",
               (stmt["execution_id"], stmt["receipt_digest"], stmt["key_id"],
                canonical(stmt).decode(), signature))


def verify_statement(stmt, signature, trusted, receipt=None):
    """Return a list of errors; empty means authentic and bound to the receipt."""
    errors = []
    if not isinstance(stmt, dict) or stmt.get("schema") != SCHEMA:
        return ["unsupported evidence statement"]
    kid = stmt.get("key_id")
    if not isinstance(kid, str) or not HEX64.fullmatch(kid):
        return ["evidence key id invalid"]
    if not trusted.verify(canonical(stmt), signature, kid):
        return ["evidence signature not valid for a trusted key"]
    op = stmt.get("operation") or {}
    if receipt is not None:
        if stmt.get("receipt_digest") != receipt.get("digest"):
            errors.append("evidence bound to a different receipt")
        if stmt.get("execution_id") != receipt.get("execution_id"):
            errors.append("evidence execution id differs from receipt")
        if stmt.get("worker") != receipt.get("worker"):
            errors.append("evidence worker differs from receipt")
        if stmt.get("classification") != receipt.get("classification"):
            errors.append("evidence classification differs from receipt")
        if op.get("repository") != receipt.get("repository"):
            errors.append("evidence repository differs from receipt")
        if op.get("source_sha") != receipt.get("source_sha"):
            errors.append("evidence source SHA differs from receipt")
        if receipt.get("execution_id") != f"{op.get('job_id')}:attempt-{op.get('attempt')}"[-200:].lstrip(":/.@+-"):
            errors.append("evidence operation does not match the receipt execution id")
    return errors
