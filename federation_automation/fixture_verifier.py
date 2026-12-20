"""Independent verifier for a fixture execution receipt and producer evidence.

The verifier is a separate Ed25519 host/key from the worker.  It checks the live
ULP lease/control, binds the exact receipt/result/evidence/artifacts, and only
then signs its PASS attestation.  The controller verifies that attestation with
its trusted-key registry and records it in the append-only ledger.
"""
from __future__ import annotations

import json
from typing import Any

from .fixture_executor import _control_decision, _lease_allowed
from .hostkey import attest_receipt


def _require(condition: bool, message: str) -> None:
    if not condition:
        raise ValueError(message)


def make_attestation(receipt: dict, envelope: dict, result: dict,
                    verifier_info: dict, lease: dict, control: Any,
                    job: dict, worker_id: str) -> dict:
    """Return a signed verifier attestation, or raise before signing."""
    _require(isinstance(receipt, dict) and isinstance(envelope, dict) and
             isinstance(result, dict) and isinstance(verifier_info, dict),
             "malformed fixture completion inputs")
    _require(receipt.get("worker") == worker_id, "receipt worker mismatch")
    _require(receipt.get("result_sha") == result.get("result_sha"),
             "receipt/result SHA mismatch")
    _require(receipt.get("changed_files") == result.get("changed_files"),
             "receipt/changed files mismatch")
    _require(receipt.get("tests") == result.get("tests"), "receipt/test counts mismatch")
    _require(receipt.get("artifacts") == result.get("artifacts"),
             "receipt/artifact mismatch")
    _require(receipt.get("operation", {}).get("kind") in ("repo_modification", "test"),
             "unexpected fixture operation")
    verifier = result.get("verifier") or {}
    _require(verifier.get("key_id") == verifier_info.get("key_id"),
             "result verifier key mismatch")
    _require(verifier.get("host_id") == verifier_info.get("host_id"),
             "result verifier host mismatch")
    _require(bool(lease.get("attempt") or lease.get("parent")), "missing ULP lease")
    if not _lease_allowed(lease):
        raise ValueError("ULP lease lost during independent verification")
    attempt = int(job["attempts"]) + 1
    lease_nonce = control.get("lease_nonce") if isinstance(control, dict) else None
    if not lease_nonce:
        raise ValueError("missing lease nonce for independent verification")
    allowed, reason = _control_decision(control, job["id"], attempt, lease_nonce)
    if not allowed:
        raise ValueError("control denied independent verification: " + reason)
    # attest_receipt refuses unless the producer evidence verifies against the
    # verifier's trusted producer registry (the worker key), then signs PASS.
    attestation = attest_receipt(verifier_info["key_path"], receipt, envelope,
                                verifier_info["trusted_dir"])
    statement = attestation["statement"]
    _require(statement.get("receipt_digest") == receipt.get("digest"),
             "verifier receipt digest mismatch")
    _require(statement.get("execution_id") == receipt.get("execution_id"),
             "verifier execution id mismatch")
    _require(statement.get("source_sha") == receipt.get("source_sha") and
             statement.get("result_sha") == receipt.get("result_sha"),
             "verifier source/result SHA mismatch")
    _require(statement.get("repository") == receipt.get("repository") and
             statement.get("operation_kind") == receipt.get("operation", {}).get("kind"),
             "verifier operation mismatch")
    _require(statement.get("producer_key_id") == envelope.get("statement", {}).get("key_id"),
             "verifier producer key mismatch")
    _require(statement.get("outcome") == "PASS", "verifier outcome is not PASS")
    _require(statement.get("verifier_key_id") == verifier_info.get("key_id"),
             "verifier key mismatch")
    return attestation
