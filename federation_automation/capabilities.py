"""Node capability declarations, admission and independently verified isolation.

This module extends the existing Monolithic0de capability inventory without
creating a second identity or scheduler.  The controller remains the admission
authority; a worker's local check is a second gate, not a replacement.

A declaration is a machine-readable statement of what a node can demonstrate.
A job requirement is the subset of capabilities a specific authorized objective
needs.  Admission succeeds only when every requirement is present, fresh,
authorized and within the node's own limits.  Isolation is not accepted from a
self-declared boolean alone: when a job requires it, the controller verifies a
verifier-signed isolation attestation binding the node key, observation time,
method and evidence digest.
"""
from __future__ import annotations

import hashlib
import json
import re
from datetime import datetime, timezone
from typing import Any, Optional

CAPABILITY_SCHEMA = "aift.node.capabilities.v1"
REQUIREMENT_SCHEMA = "aift.job.requirements.v1"
ISOLATION_SCHEMA = "aift.node.isolation.v1"

HOST_RE = re.compile(r"[A-Za-z0-9][A-Za-z0-9._-]{0,119}\Z")
KEY_RE = re.compile(r"[0-9a-f]{64}\Z")
HEX64_RE = re.compile(r"[0-9a-f]{64}\Z")
STAMP_RE = re.compile(r"\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}(?:\.\d+)?(?:Z|[+-]\d{2}:\d{2})\Z")

DECLARATION_KEYS = {
    "schema", "node_id", "key_id", "trust_status", "owner_consent", "observed_at",
    "os", "arch", "cpu", "memory_mb", "storage_mb", "accelerators", "inference",
    "isolation", "supervision", "persistence", "availability", "recovery",
    "authorized_job_types", "authorized_repos", "resource_limits", "revoked_at",
}
REQUIREMENT_KEYS = {
    "schema", "job_type", "repository", "os", "arch", "cpu", "memory_mb",
    "storage_mb", "accelerators", "inference", "isolation", "supervision",
    "persistence", "availability", "recovery", "resource_limits",
}
RESOURCE_KEYS = {"max_memory_mb", "max_storage_mb", "max_runtime_seconds"}
ISOLATION_KEYS = {"verified", "method", "observed_at", "evidence_sha256", "attestation"}
INFERENCE_KEYS = {"available", "backends", "max_context_tokens"}
SUPERVISION_KEYS = {"systemd", "process_group", "containers"}
PERSISTENCE_KEYS = {"durable_storage", "backup"}
AVAILABILITY_KEYS = {"restart", "health_probe"}
RECOVERY_KEYS = {"checkpoint", "resume"}


class CapabilityError(Exception):
    """Admission was denied; the message is safe to return to an operator."""


def _bool(value: Any) -> bool:
    return isinstance(value, bool)


def _int(value: Any, low: int = 0, high: int = 2 ** 53) -> bool:
    return isinstance(value, int) and not isinstance(value, bool) and low <= value <= high


def _str(value: Any, low: int = 1, high: int = 4096) -> bool:
    return isinstance(value, str) and low <= len(value) <= high


def _hex64(value: Any) -> bool:
    return isinstance(value, str) and bool(HEX64_RE.fullmatch(value))


def _stamp(value: Any) -> Optional[float]:
    if not isinstance(value, str) or not STAMP_RE.fullmatch(value):
        return None
    try:
        parsed = datetime.fromisoformat(value.replace("Z", "+00:00"))
    except ValueError:
        return None
    if parsed.tzinfo is None:
        return None
    return parsed.timestamp()


def _known(mapping: dict, allowed: set, label: str) -> None:
    unknown = sorted(set(mapping) - allowed)
    if unknown:
        raise CapabilityError(f"unknown {label} fields: {', '.join(unknown)[:120]}")


def _require(mapping: dict, keys: set, label: str) -> None:
    missing = sorted(keys - set(mapping))
    if missing:
        raise CapabilityError(f"{label} missing: {', '.join(missing)[:120]}")


def validate_declaration(decl: Any) -> None:
    if not isinstance(decl, dict):
        raise CapabilityError("capability declaration must be an object")
    _known(decl, DECLARATION_KEYS, "declaration")
    _require(decl, {"schema", "node_id", "key_id", "trust_status", "owner_consent",
                    "observed_at", "os", "arch", "cpu", "memory_mb", "storage_mb",
                    "accelerators", "inference", "isolation", "supervision",
                    "persistence", "availability", "recovery", "authorized_job_types",
                    "authorized_repos", "resource_limits"}, "declaration")
    if decl["schema"] != CAPABILITY_SCHEMA:
        raise CapabilityError("unsupported capability schema")
    if not _str(decl["node_id"], 1, 120) or not HOST_RE.fullmatch(decl["node_id"]):
        raise CapabilityError("invalid node_id")
    if not _hex64(decl["key_id"]):
        raise CapabilityError("invalid node key_id")
    if decl["trust_status"] not in ("trusted", "untrusted", "revoked"):
        raise CapabilityError("invalid trust_status")
    if not _bool(decl["owner_consent"]):
        raise CapabilityError("owner consent must be boolean true")
    observed = _stamp(decl["observed_at"])
    if observed is None:
        raise CapabilityError("invalid observed_at")
    if not _str(decl["os"], 1, 64) or not _str(decl["arch"], 1, 64):
        raise CapabilityError("invalid OS/arch")
    if not _int(decl["cpu"], 1, 102400):
        raise CapabilityError("cpu must be a positive integer")
    if not _int(decl["memory_mb"], 1, 2 ** 63) or not _int(decl["storage_mb"], 0, 2 ** 63):
        raise CapabilityError("invalid memory/storage")
    if not isinstance(decl["accelerators"], list) or not all(
            isinstance(item, str) and _str(item, 1, 120) for item in decl["accelerators"]):
        raise CapabilityError("accelerators must be a list of strings")
    inference = decl["inference"]
    if not isinstance(inference, dict):
        raise CapabilityError("inference must be an object")
    _known(inference, INFERENCE_KEYS, "inference")
    _require(inference, {"available", "backends"}, "inference")
    if not _bool(inference["available"]):
        raise CapabilityError("inference.available must be boolean")
    if not isinstance(inference["backends"], list) or not all(
            isinstance(item, str) and _str(item, 1, 120) for item in inference["backends"]):
        raise CapabilityError("inference.backends must be a list of strings")
    if "max_context_tokens" in inference and not _int(inference["max_context_tokens"], 1, 2 ** 53):
        raise CapabilityError("invalid inference.max_context_tokens")
    isolation = decl["isolation"]
    if not isinstance(isolation, dict):
        raise CapabilityError("isolation must be an object")
    _known(isolation, ISOLATION_KEYS, "isolation")
    _require(isolation, {"verified", "method", "observed_at", "evidence_sha256"}, "isolation")
    if not _bool(isolation["verified"]):
        raise CapabilityError("isolation.verified must be boolean")
    if not _str(isolation["method"], 1, 200):
        raise CapabilityError("invalid isolation.method")
    if _stamp(isolation["observed_at"]) is None:
        raise CapabilityError("invalid isolation.observed_at")
    if not _hex64(isolation["evidence_sha256"]):
        raise CapabilityError("invalid isolation.evidence_sha256")
    if "attestation" in isolation:
        attestation = isolation["attestation"]
        if not isinstance(attestation, dict) or set(attestation) != {"statement", "signature"}:
            raise CapabilityError("invalid isolation attestation")
        if not isinstance(attestation["statement"], dict) or not _str(attestation["signature"], 64, 512):
            raise CapabilityError("invalid isolation attestation content")
    supervision = decl["supervision"]
    if not isinstance(supervision, dict):
        raise CapabilityError("supervision must be an object")
    _known(supervision, SUPERVISION_KEYS, "supervision")
    _require(supervision, {"systemd", "process_group", "containers"}, "supervision")
    for key in SUPERVISION_KEYS:
        if not _bool(supervision[key]):
            raise CapabilityError(f"supervision.{key} must be boolean")
    for section, keys in (("persistence", PERSISTENCE_KEYS), ("availability", AVAILABILITY_KEYS),
                         ("recovery", RECOVERY_KEYS)):
        value = decl[section]
        if not isinstance(value, dict):
            raise CapabilityError(f"{section} must be an object")
        _known(value, keys, section)
        _require(value, keys, section)
        for key in keys:
            if not _bool(value[key]):
                raise CapabilityError(f"{section}.{key} must be boolean")
    if not isinstance(decl["authorized_job_types"], list) or not all(
            isinstance(item, str) and _str(item, 1, 120) for item in decl["authorized_job_types"]):
        raise CapabilityError("authorized_job_types must be a list of strings")
    if not isinstance(decl["authorized_repos"], list) or not all(
            isinstance(item, str) and _str(item, 1, 200) for item in decl["authorized_repos"]):
        raise CapabilityError("authorized_repos must be a list of strings")
    limits = decl["resource_limits"]
    if not isinstance(limits, dict):
        raise CapabilityError("resource_limits must be an object")
    _known(limits, RESOURCE_KEYS, "resource_limits")
    _require(limits, RESOURCE_KEYS, "resource_limits")
    for key in RESOURCE_KEYS:
        if not _int(limits[key], 0, 2 ** 63):
            raise CapabilityError(f"resource_limits.{key} must be a non-negative integer")
    if "revoked_at" in decl and decl["revoked_at"] is not None:
        if _stamp(decl["revoked_at"]) is None:
            raise CapabilityError("invalid revoked_at")


def validate_requirements(requirements: Any) -> None:
    if not isinstance(requirements, dict):
        raise CapabilityError("job requirements must be an object")
    _known(requirements, REQUIREMENT_KEYS, "requirements")
    _require(requirements, {"schema", "job_type", "repository", "os", "arch", "cpu",
                           "memory_mb", "storage_mb", "accelerators", "inference",
                           "isolation", "supervision", "persistence", "availability",
                           "recovery", "resource_limits"}, "requirements")
    if requirements["schema"] != REQUIREMENT_SCHEMA:
        raise CapabilityError("unsupported requirement schema")
    if not _str(requirements["job_type"], 1, 120) or not HOST_RE.fullmatch(requirements["job_type"]):
        raise CapabilityError("invalid job_type")
    if not _str(requirements["repository"], 1, 200):
        raise CapabilityError("invalid repository")
    if not _str(requirements["os"], 1, 64) or not _str(requirements["arch"], 1, 64):
        raise CapabilityError("invalid OS/arch")
    if not _int(requirements["cpu"], 0, 102400):
        raise CapabilityError("cpu must be a non-negative integer")
    if not _int(requirements["memory_mb"], 0, 2 ** 63) or not _int(requirements["storage_mb"], 0, 2 ** 63):
        raise CapabilityError("invalid memory/storage")
    if not isinstance(requirements["accelerators"], list) or not all(
            isinstance(item, str) and _str(item, 1, 120) for item in requirements["accelerators"]):
        raise CapabilityError("accelerators must be a list of strings")
    if not _bool(requirements["inference"]):
        raise CapabilityError("requirements.inference must be boolean")
    if not _bool(requirements["isolation"]):
        raise CapabilityError("requirements.isolation must be boolean")
    if not isinstance(requirements["supervision"], list) or not all(
            isinstance(item, str) and _str(item, 1, 120) for item in requirements["supervision"]):
        raise CapabilityError("supervision must be a list of strings")
    for section in ("persistence", "availability", "recovery"):
        if not _bool(requirements[section]):
            raise CapabilityError(f"requirements.{section} must be boolean")
    limits = requirements["resource_limits"]
    if not isinstance(limits, dict):
        raise CapabilityError("resource_limits must be an object")
    _known(limits, RESOURCE_KEYS, "requirements.resource_limits")
    _require(limits, RESOURCE_KEYS, "requirements.resource_limits")
    for key in RESOURCE_KEYS:
        if not _int(limits[key], 0, 2 ** 63):
            raise CapabilityError(f"resource_limits.{key} must be a non-negative integer")


def _fresh(observed: Optional[float], now: float, max_age: int) -> bool:
    return observed is not None and 0 <= now - observed <= max_age and observed <= now + 300


def isolation_statement(decl: dict, verifier_key_id: str, result: str = "verified") -> dict:
    """Build the verifier-signed isolation statement bound to a declaration."""
    isolation = decl["isolation"]
    return {
        "schema": ISOLATION_SCHEMA,
        "node_id": decl["node_id"],
        "key_id": decl["key_id"],
        "verifier_key_id": verifier_key_id,
        "observed_at": isolation["observed_at"],
        "method": isolation["method"],
        "evidence_sha256": isolation["evidence_sha256"],
        "result": result,
    }


def verify_isolation(attestation: Any, trusted: Any, decl: dict,
                     worker_key_id: str, now: Optional[float] = None,
                     max_age: int = 300) -> None:
    """Verify a verifier-signed isolation attestation; raises on any gap."""
    if not isinstance(attestation, dict) or set(attestation) != {"statement", "signature"}:
        raise CapabilityError("missing isolation attestation")
    statement = attestation["statement"]
    if not isinstance(statement, dict) or statement.get("schema") != ISOLATION_SCHEMA:
        raise CapabilityError("unsupported isolation attestation")
    kid = statement.get("verifier_key_id")
    if not _hex64(kid):
        raise CapabilityError("invalid isolation verifier key_id")
    if kid == worker_key_id:
        raise CapabilityError("isolation attestation is not independently signed")
    isolation = decl["isolation"]
    expected = {
        "node_id": decl["node_id"], "key_id": decl["key_id"],
        "observed_at": isolation["observed_at"], "method": isolation["method"],
        "evidence_sha256": isolation["evidence_sha256"], "result": "verified",
    }
    for key, value in expected.items():
        if statement.get(key) != value:
            raise CapabilityError(f"isolation attestation {key} mismatch")
    if not trusted.verify(canonical(statement), attestation["signature"], kid):
        raise CapabilityError("isolation attestation signature invalid")
    observed = _stamp(statement.get("observed_at"))
    reference = now if now is not None else _stamp(decl["observed_at"])
    if reference is None or not _fresh(observed, reference, max_age):
        raise CapabilityError("isolation attestation is stale")


def admit(decl: dict, requirements: dict, now: Optional[float] = None,
          max_age: int = 300, trusted: Any = None,
          worker_key_id: Optional[str] = None) -> None:
    """Raise CapabilityError unless the declaration fully admits the requirements."""
    validate_declaration(decl)
    validate_requirements(requirements)
    if now is None:
        now = datetime.now(timezone.utc).timestamp()
    if worker_key_id is not None and decl["key_id"] != worker_key_id:
        raise CapabilityError("node key_id does not match the authenticated worker")
    if decl["trust_status"] != "trusted":
        raise CapabilityError("node is not trusted")
    if decl["revoked_at"] is not None:
        raise CapabilityError("node is revoked")
    observed = _stamp(decl["observed_at"])
    if not _fresh(observed, now, max_age):
        raise CapabilityError("node capability observation is stale")
    if decl["os"] != requirements["os"] or decl["arch"] != requirements["arch"]:
        raise CapabilityError("node OS/arch does not match the job")
    if decl["cpu"] < requirements["cpu"]:
        raise CapabilityError("insufficient CPU")
    if decl["memory_mb"] < requirements["memory_mb"]:
        raise CapabilityError("insufficient memory")
    if decl["storage_mb"] < requirements["storage_mb"]:
        raise CapabilityError("insufficient storage")
    if not set(requirements["accelerators"]).issubset(set(decl["accelerators"])):
        raise CapabilityError("required accelerator is unavailable")
    if requirements["inference"] and not (
            decl["inference"]["available"] and
            "aetherion-local" in decl["inference"]["backends"]):
        raise CapabilityError("required local Aetherion inference is unavailable")
    if requirements["isolation"]:
        isolation = decl["isolation"]
        if not isolation["verified"]:
            raise CapabilityError("isolation is not verified")
        attestation = isolation.get("attestation")
        if trusted is None:
            raise CapabilityError("isolation requires an independently signed attestation")
        if not isinstance(attestation, dict):
            raise CapabilityError("isolation attestation missing")
        verify_isolation(attestation, trusted, decl, worker_key_id or decl["key_id"], now, max_age)
    for item in requirements["supervision"]:
        if item not in ("systemd", "process_group", "containers"):
            raise CapabilityError("unknown supervision requirement")
        if not decl["supervision"].get(item):
            raise CapabilityError(f"supervision {item} is not supported")
    for section in ("persistence", "availability", "recovery"):
        if requirements[section] and not decl[section].get(
                {"persistence": "durable_storage", "availability": "restart",
                 "recovery": "checkpoint"}[section]):
            raise CapabilityError(f"required {section} capability is unavailable")
    if requirements["job_type"] not in decl["authorized_job_types"]:
        raise CapabilityError("job type is not authorized for this node")
    if requirements["repository"] not in decl["authorized_repos"]:
        raise CapabilityError("repository is not authorized for this node")
    limits = decl["resource_limits"]
    req_limits = requirements["resource_limits"]
    if limits["max_memory_mb"] < req_limits["max_memory_mb"]:
        raise CapabilityError("node memory limit is below the job limit")
    if limits["max_storage_mb"] < req_limits["max_storage_mb"]:
        raise CapabilityError("node storage limit is below the job limit")
    if limits["max_runtime_seconds"] < req_limits["max_runtime_seconds"]:
        raise CapabilityError("node runtime limit is below the job limit")


def admit_local(decl: dict, requirements: dict, now: Optional[float] = None,
                max_age: int = 300) -> None:
    """Worker-side pre-check: no trusted verifier registry is assumed here.

    The controller independently verifies isolation signatures and revocation.
    This local check still denies missing/stale/unknown capabilities and
    unverified isolation before a worker accepts work.
    """
    validate_declaration(decl)
    validate_requirements(requirements)
    if now is None:
        now = datetime.now(timezone.utc).timestamp()
    if decl["trust_status"] != "trusted" or decl["revoked_at"] is not None:
        raise CapabilityError("node is not trusted/active")
    observed = _stamp(decl["observed_at"])
    if not _fresh(observed, now, max_age):
        raise CapabilityError("node capability observation is stale")
    if decl["os"] != requirements["os"] or decl["arch"] != requirements["arch"]:
        raise CapabilityError("node OS/arch does not match the job")
    if decl["cpu"] < requirements["cpu"] or decl["memory_mb"] < requirements["memory_mb"] \
            or decl["storage_mb"] < requirements["storage_mb"]:
        raise CapabilityError("insufficient resources")
    if not set(requirements["accelerators"]).issubset(set(decl["accelerators"])):
        raise CapabilityError("required accelerator is unavailable")
    if requirements["inference"] and not (
            decl["inference"]["available"] and "aetherion-local" in decl["inference"]["backends"]):
        raise CapabilityError("required local Aetherion inference is unavailable")
    if requirements["isolation"] and not decl["isolation"]["verified"]:
        raise CapabilityError("isolation is not verified")
    for item in requirements["supervision"]:
        if not decl["supervision"].get(item):
            raise CapabilityError(f"supervision {item} is not supported")
    for section, key in (("persistence", "durable_storage"), ("availability", "restart"),
                        ("recovery", "checkpoint")):
        if requirements[section] and not decl[section].get(key):
            raise CapabilityError(f"required {section} capability is unavailable")
    if requirements["job_type"] not in decl["authorized_job_types"]:
        raise CapabilityError("job type is not authorized for this node")
    if requirements["repository"] not in decl["authorized_repos"]:
        raise CapabilityError("repository is not authorized for this node")
    limits = decl["resource_limits"]
    req_limits = requirements["resource_limits"]
    if limits["max_memory_mb"] < req_limits["max_memory_mb"] \
            or limits["max_storage_mb"] < req_limits["max_storage_mb"] \
            or limits["max_runtime_seconds"] < req_limits["max_runtime_seconds"]:
        raise CapabilityError("node resource limit is below the job limit")


def canonical(value: Any) -> bytes:
    return json.dumps(value, sort_keys=True, separators=(",", ":"), default=str).encode()


def digest(value: Any) -> str:
    return hashlib.sha256(canonical(value)).hexdigest()