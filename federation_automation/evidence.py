"""Authenticated, operation-bound execution evidence (V10.1).

Each finished worker attempt can be bound to an Ed25519 signature made with an
owner-private host key. The signed statement binds the exact queue operation
(job id, attempt, kind, repository, payload digest, source SHA), the sealed
execution receipt digest, and, for inference, the provider request/response
digests. Any host holding only the *public* key can verify it independently.

Completion credit (operator-approved 2026-12-02, t50u) is granted by
`receipts.verify` only when such a statement verifies against a key enrolled
for the producing worker in the trusted-keys registry and the verifier is not
that worker. Signing uses the cryptography library in-process with an owner-private
Ed25519 key, without copying key material to disk or reopening inherited
file descriptors. Verification is done
in-process with the cryptography library so public keys are never written
to a temporary file. Key material never enters arguments, logs or receipts.
"""
from pathlib import Path
import base64
import hashlib
import json
import os
import re
import subprocess

from .core import Blocked, read_private

SCHEMA = "aift.operation-evidence/v1"
VERIFIER_SCHEMA = "aift.verifier-attestation/v1"
ED25519_SPKI_PREFIX = bytes.fromhex("302a300506032b6570032100")
HEX64 = re.compile(r"[0-9a-f]{64}\Z")
HOST = re.compile(r"[A-Za-z0-9][A-Za-z0-9._-]{0,119}\Z")


def canonical(value):
    return json.dumps(value, sort_keys=True, separators=(",", ":"), ensure_ascii=False).encode()


def _openssl(args, data=None, timeout=10, pass_fds=()):
    try:
        return subprocess.run(["openssl"] + args, input=data, stdout=subprocess.PIPE,
                              stderr=subprocess.DEVNULL, check=True, timeout=timeout,
                              pass_fds=pass_fds).stdout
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
        """Sign in-process without reopening inherited descriptors."""
        try:
            from cryptography.hazmat.primitives.serialization import (
                load_pem_private_key, Encoding, PublicFormat
            )
            from cryptography.hazmat.primitives.asymmetric.ed25519 import (
                Ed25519PrivateKey
            )
        except ImportError:
            raise Blocked(
                "The cryptography package is required for evidence signing"
            ) from None

        pem = read_private(self.key_path)

        try:
            key = load_pem_private_key(pem, password=None)
        except (ValueError, TypeError):
            raise Blocked("Invalid evidence signing key") from None
        finally:
            del pem

        if not isinstance(key, Ed25519PrivateKey):
            raise Blocked("Evidence key must be Ed25519")

        public = key.public_key().public_bytes(
            Encoding.PEM, PublicFormat.SubjectPublicKeyInfo
        )

        if public != self.public_pem:
            raise Blocked("Evidence signing key changed")

        raw = key.sign(data)

        if len(raw) != 64:
            raise Blocked("Unexpected Ed25519 signature length")

        return base64.b64encode(raw).decode()


class TrustedKeys:
    """Public keys only. Verification needs no private material."""

    def __init__(self, pems=(), hosts=None):
        self.keys, self.hosts = {}, {}
        for index, pem in enumerate(pems):
            kid = key_id(pem)
            self.keys[kid] = pem
            if hosts is not None:
                self.hosts[kid] = hosts[index]

    @classmethod
    def from_dir(cls, folder):
        """Enrolled registry: one `<host-id>.pem` public key per worker host."""
        pems, hosts = [], []
        for path in sorted(Path(folder).glob("*.pem")):
            if path.is_symlink() or not HOST.fullmatch(path.stem):
                raise Blocked("Invalid trusted-key registry entry: " + path.name[:60])
            data = path.read_bytes()[:4096]
            if b"PRIVATE KEY" in data:
                raise Blocked("Private key material found in trusted-key registry")
            pems.append(data)
            hosts.append(path.stem)
        return cls(pems, hosts)

    def host_of(self, kid):
        return self.hosts.get(kid)

    @classmethod
    def from_files(cls, paths):
        pems = []
        for path in paths:
            with open(path, "rb") as handle:
                pems.append(handle.read(4096))
        return cls(pems)

    def verify(self, data, signature, kid):
        """Verify an Ed25519 signature in-process. The public key never touches disk.

        `cryptography` is imported lazily so a worker with no evidence key starts on the
        standard library alone; verification fails closed (Blocked) when it is missing.
        """
        pem = self.keys.get(kid)
        if pem is None:
            return False
        try:
            raw = base64.b64decode(signature, validate=True)
        except (ValueError, TypeError):
            return False
        if len(raw) != 64:
            return False
        try:
            from cryptography.exceptions import InvalidSignature
            from cryptography.hazmat.primitives.asymmetric.ed25519 import Ed25519PublicKey
            from cryptography.hazmat.primitives.serialization import load_pem_public_key
        except ImportError:
            raise Blocked("The cryptography package is required to verify evidence signatures") from None
        try:
            key = load_pem_public_key(pem)
        except ValueError:
            return False
        if not isinstance(key, Ed25519PublicKey):
            return False
        try:
            key.verify(raw, data)
        except InvalidSignature:
            return False
        return True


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


def statement_for_receipt(receipt, signer_key_id):
    """Evidence for an engine-produced receipt that did not come from the worker queue."""
    return {"schema": SCHEMA, "execution_id": receipt["execution_id"],
            "receipt_digest": receipt["digest"], "worker": receipt["worker"],
            "classification": receipt["classification"],
            "operation": {"job_id": receipt["execution_id"], "attempt": None,
                          "kind": receipt["operation"]["kind"],
                          "repository": receipt["repository"], "payload_sha256": None,
                          "source_sha": receipt["source_sha"]},
            "provider": None, "key_id": signer_key_id}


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
        bound = (op.get("job_id") if op.get("attempt") is None else
                 f"{op.get('job_id')}:attempt-{op.get('attempt')}"[-200:].lstrip(":/.@+-"))
        if receipt.get("execution_id") != bound:
            errors.append("evidence operation does not match the receipt execution id")
    return errors


def verifier_statement(receipt, envelope, verifier_key_id, outcome="PASS"):
    """What an independent verifier signs: receipt, operation, exact SHAs, outcome, producer evidence."""
    return {"schema": VERIFIER_SCHEMA, "verifier_key_id": verifier_key_id,
            "receipt_digest": receipt["digest"], "execution_id": receipt["execution_id"],
            "operation_kind": receipt["operation"]["kind"], "repository": receipt["repository"],
            "source_sha": receipt["source_sha"], "result_sha": receipt["result_sha"],
            "producer_key_id": envelope["statement"]["key_id"],
            "evidence_signature_sha256": hashlib.sha256(envelope["signature"].encode()).hexdigest(),
            "outcome": outcome}


def verifier_errors(receipt, envelope, attestation, trusted, verifier_id=None):
    """Credit needs a signature from an enrolled verifier key that is not the producer's."""
    if not attestation:
        return ["no signed verifier attestation supplied"]
    if not isinstance(attestation, dict) or set(attestation) != {"statement", "signature"}:
        return ["malformed verifier attestation"]
    stmt = attestation["statement"]
    if not isinstance(stmt, dict) or stmt.get("schema") != VERIFIER_SCHEMA:
        return ["unsupported verifier attestation"]
    kid = stmt.get("verifier_key_id")
    if not isinstance(kid, str) or not HEX64.fullmatch(kid):
        return ["verifier key id invalid"]
    if not trusted.verify(canonical(stmt), attestation["signature"], kid):
        return ["verifier signature not valid for a trusted key"]
    errors = []
    host = trusted.host_of(kid)
    producer_kid = envelope["statement"]["key_id"]
    if host is None:
        errors.append("verifier key is not enrolled in the trusted-key registry")
    # credit_errors already requires the producer key's enrolled host to equal the worker,
    # so "different host than the producer" is exactly "host != receipt worker".
    if host == receipt["worker"]:
        errors.append("verifier is the producing worker")
    if kid == producer_kid:
        errors.append("verifier signed with the producer's key")
    if verifier_id is not None and verifier_id != host:
        errors.append("claimed verifier id does not match the enrolled verifier host")
    if stmt.get("receipt_digest") != receipt["digest"]:
        errors.append("verifier attestation bound to a different receipt")
    if stmt.get("execution_id") != receipt["execution_id"] \
            or stmt.get("operation_kind") != receipt["operation"]["kind"] \
            or stmt.get("repository") != receipt["repository"]:
        errors.append("verifier attestation bound to a different operation")
    if stmt.get("source_sha") != receipt["source_sha"] or stmt.get("result_sha") != receipt["result_sha"]:
        errors.append("verifier attestation bound to a different SHA")
    if stmt.get("producer_key_id") != producer_kid or stmt.get("evidence_signature_sha256") != \
            hashlib.sha256(envelope["signature"].encode()).hexdigest():
        errors.append("verifier attestation bound to different producer evidence")
    if stmt.get("outcome") != "PASS" or receipt["classification"] != "PASS":
        errors.append("verifier outcome is not PASS")
    return errors


def credit_errors(receipt, envelope, trusted, verifier_id=None, attestation=None):
    """Every reason signed evidence does not (yet) authenticate a completion claim."""
    if not envelope or trusted is None:
        return ["no signed operation evidence supplied"]
    if not isinstance(envelope, dict) or set(envelope) != {"statement", "signature"}:
        return ["malformed evidence envelope"]
    stmt = envelope["statement"]
    errors = verify_statement(stmt, envelope["signature"], trusted, receipt)
    if errors:
        return errors
    host = trusted.host_of(stmt["key_id"])
    if host is None:
        errors.append("evidence key is not enrolled in the trusted-key registry")
    elif host != receipt["worker"]:
        errors.append("evidence key is enrolled for a different host")
    errors += verifier_errors(receipt, envelope, attestation, trusted, verifier_id)
    provider = stmt.get("provider")
    if isinstance(provider, dict) and provider.get("executed") is not True:
        errors.append("handoff-only record was not executed")
    return errors
