"""Bounded HFC node task discovery and redacted report delivery.

Reuses federation_automation.core.Queue and federation_automation.receipts
primitives rather than creating a parallel queue, identity authority, or scheduler.
Never executes discovered task files, never uploads unreviewed private source
capsules, and fails closed on expired, malformed, oversized, symlinked, or
credential-bearing inputs.
"""
from __future__ import annotations

from dataclasses import dataclass
from datetime import datetime, timezone
import hashlib
import json
import os
from pathlib import Path
import re
import shutil
import stat
import subprocess
import tempfile
import time
from typing import Any, Protocol

from .core import Blocked, Queue, doc_ok, repo_ok, source_verify_ok
from .receipts import SECRET, canonical, epoch, redact, seal, stamp

DEFAULT_REMOTE = "aift-bridge:AIFT-Federation-Bridge"
DEFAULT_REPORT_SUBDIR = "reports"
DEFAULT_TASK_SUBDIR = "inbox"

TASK_SCHEMA = "aift.hfc.task-request/v1"
REPORT_SCHEMA = "aift.hfc.redacted-report/v1"

VALID_NODES = frozenset(("termux", "cloud"))
ALLOWED_TASK_KINDS = frozenset(("audit", "doc_format", "source_verify"))

MAX_TASK_FILES = 20
MAX_TASK_BYTES = 64 * 1024
MAX_REPORT_BYTES = 256 * 1024
RCLONE_TIMEOUT_SECONDS = 60

TASK_ID_RE = re.compile(r"[A-Za-z0-9][A-Za-z0-9._-]{0,119}\Z")
HEX64_RE = re.compile(r"[0-9a-f]{64}\Z")
FILENAME_RE = re.compile(r"[A-Za-z0-9][A-Za-z0-9._-]{0,180}\Z")
REMOTE_RE = re.compile(r"[A-Za-z0-9][A-Za-z0-9_.-]{0,63}:[A-Za-z0-9_./-]{0,200}\Z")
SUBDIR_RE = re.compile(r"[A-Za-z0-9][A-Za-z0-9_/-]{0,120}\Z")

_EXTRA_REDACT_PATTERNS = (
    re.compile(r"-----BEGIN [A-Z0-9 ]*PRIVATE KEY-----[\s\S]*?-----END [A-Z0-9 ]*PRIVATE KEY-----"),
    re.compile(r"/data/data/com\.termux/files/home(?:/[^\s\"\',;)]*)?"),
    re.compile(r"/(?:home|Users)/[A-Za-z0-9._-]+(?:/[^\s\"\',;)]*)?"),
    re.compile(r"[A-Za-z0-9._%+-]+@[A-Za-z0-9.-]+\.[A-Za-z]{2,}"),
)


def _walk_strings(value: Any):
    if isinstance(value, str):
        yield value
    elif isinstance(value, dict):
        for key, item in value.items():
            yield str(key)
            yield from _walk_strings(item)
    elif isinstance(value, list):
        for item in value:
            yield from _walk_strings(item)


def redact_text(text: str) -> str:
    """Apply federation_automation secret redaction plus local-path/email scrubbing."""
    cleaned = redact(str(text))
    for pattern in _EXTRA_REDACT_PATTERNS:
        cleaned = pattern.sub("[REDACTED]", cleaned)
    return cleaned


def redact_value(value: Any) -> Any:
    """Recursively redact strings in a JSON-compatible data structure."""
    if isinstance(value, str):
        return redact_text(value)
    if isinstance(value, dict):
        return {redact_text(str(k)): redact_value(v) for k, v in value.items()}
    if isinstance(value, list):
        return [redact_value(v) for v in value]
    return value


def _read_regular_utf8(path: Path, max_bytes: int) -> bytes:
    """Read a regular, non-symlink file within max_bytes using O_NOFOLLOW."""
    if path.is_symlink():
        raise Blocked("Symlink refused")
    if path.parent.is_symlink():
        raise Blocked("Symlink parent refused")
    try:
        fd = os.open(path, os.O_RDONLY | os.O_NOFOLLOW | os.O_NONBLOCK)
    except OSError as exc:
        raise Blocked(f"Unreadable file: {exc.strerror or exc}") from None
    with os.fdopen(fd, "rb") as handle:
        info = os.fstat(handle.fileno())
        if not stat.S_ISREG(info.st_mode):
            raise Blocked("Non-regular file refused")
        if info.st_size > max_bytes:
            raise Blocked("File exceeds size limit")
        data = handle.read(max_bytes + 1)
    if len(data) > max_bytes:
        raise Blocked("File exceeds size limit")
    if b"\x00" in data:
        raise Blocked("Binary content refused")
    return data


def validate_task_request(raw: Any, *, now: float | None = None) -> dict[str, Any]:
    """Validate a single HFC task-request envelope against federation_automation contracts."""
    if not isinstance(raw, dict):
        raise Blocked("Task request must be a JSON object")
    allowed = {"schema", "task_id", "node_role", "kind", "repository", "payload", "expires_at", "digest"}
    unknown = sorted(set(raw) - allowed)
    if unknown:
        raise Blocked("Unknown task fields: " + ",".join(unknown))
    required = {"schema", "task_id", "node_role", "kind", "repository", "payload", "expires_at"}
    missing = sorted(required - set(raw))
    if missing:
        raise Blocked("Missing task fields: " + ",".join(missing))
    if raw["schema"] != TASK_SCHEMA:
        raise Blocked("Unsupported task schema")
    task_id = raw["task_id"]
    if not isinstance(task_id, str) or not TASK_ID_RE.fullmatch(task_id):
        raise Blocked("Invalid task_id")
    node_role = raw["node_role"]
    if node_role not in VALID_NODES:
        raise Blocked("Invalid node_role")
    kind = raw["kind"]
    if kind not in ALLOWED_TASK_KINDS:
        raise Blocked("Task kind not allowed for HFC bridge discovery")
    repo = repo_ok(raw["repository"])
    if any(SECRET.search(s) for s in _walk_strings(raw)):
        raise Blocked("Task request contains credential-like material")
    expires_at = raw["expires_at"]
    if not isinstance(expires_at, str) or not expires_at.endswith("Z"):
        raise Blocked("expires_at must be UTC ISO-8601 ending in Z")
    try:
        exp_epoch = epoch(expires_at)
    except (ValueError, IndexError):
        raise Blocked("Invalid expires_at timestamp") from None
    current = time.time() if now is None else float(now)
    if exp_epoch <= current:
        raise Blocked("Task request expired")

    computed_digest = hashlib.sha256(canonical(raw)).hexdigest()
    provided_digest = raw.get("digest")
    if provided_digest is not None:
        if not isinstance(provided_digest, str) or not HEX64_RE.fullmatch(provided_digest):
            raise Blocked("Invalid digest format")
        if provided_digest != computed_digest:
            raise Blocked("Task digest mismatch")

    payload = raw["payload"]
    if not isinstance(payload, dict):
        raise Blocked("Task payload must be an object")
    queue_payload = dict(payload)
    queue_payload.setdefault("repo", repo)
    if queue_payload["repo"] != repo:
        raise Blocked("Payload repo disagrees with envelope repository")
    if kind == "source_verify":
        source_verify_ok(queue_payload)
    elif kind == "doc_format":
        doc_ok(queue_payload.get("path"))
    elif kind == "audit":
        if set(queue_payload) - {"repo", "ref", "note"}:
            raise Blocked("Unsupported audit payload fields")

    return {
        "task_id": task_id,
        "node_role": node_role,
        "kind": kind,
        "repository": repo,
        "payload": queue_payload,
        "expires_at": expires_at,
        "digest": computed_digest,
        "queue_id": f"hfc:{task_id}:{computed_digest[:16]}",
    }


def discover_tasks(
    inbox_dir: Path,
    *,
    queue: Queue | None = None,
    node_role: str | None = None,
    limit: int = MAX_TASK_FILES,
    now: float | None = None,
) -> dict[str, Any]:
    """Bounded, read-only discovery of HFC task requests with optional Queue admission.

    Never executes discovered files. Reuses federation_automation.core.Queue
    for durable admission and deduplication when queue is supplied.
    """
    if node_role is not None and node_role not in VALID_NODES:
        raise Blocked("Invalid node_role filter")
    if not isinstance(limit, int) or isinstance(limit, bool) or limit < 1:
        raise Blocked("limit must be a positive integer")
    bounded_limit = min(limit, MAX_TASK_FILES)

    inbox = Path(inbox_dir)
    if inbox.is_symlink():
        raise Blocked("Inbox directory cannot be a symlink")
    if not inbox.exists():
        return {
            "schema": "aift.hfc.task-discovery/v1",
            "inbox_exists": False,
            "limit": bounded_limit,
            "truncated": False,
            "admitted": [],
            "duplicates": [],
            "rejected": [],
        }
    if not inbox.is_dir():
        raise Blocked("Inbox path is not a directory")

    candidates = sorted(
        entry for entry in inbox.iterdir()
        if entry.name.endswith(".json") and not entry.name.startswith(".")
    )
    truncated = len(candidates) > bounded_limit
    selected = candidates[:bounded_limit]

    admitted: list[dict[str, Any]] = []
    duplicates: list[dict[str, Any]] = []
    rejected: list[dict[str, Any]] = []
    seen_ids: set[str] = set()

    for path in selected:
        try:
            raw_bytes = _read_regular_utf8(path, MAX_TASK_BYTES)
            raw_obj = json.loads(raw_bytes.decode("utf-8"))
            task = validate_task_request(raw_obj, now=now)
            if node_role is not None and task["node_role"] != node_role:
                rejected.append({"file": path.name, "reason": "node_role mismatch"})
                continue
            qid = task["queue_id"]
            if qid in seen_ids:
                duplicates.append({"file": path.name, "task_id": task["task_id"], "queue_id": qid})
                continue
            seen_ids.add(qid)
            if queue is not None:
                inserted = queue.enqueue(qid, task["kind"], task["payload"])
                if not inserted:
                    duplicates.append({"file": path.name, "task_id": task["task_id"], "queue_id": qid})
                    continue
            admitted.append({
                "file": path.name,
                "task_id": task["task_id"],
                "kind": task["kind"],
                "repository": task["repository"],
                "queue_id": qid,
                "digest": task["digest"],
            })
        except (Blocked, json.JSONDecodeError, UnicodeError) as exc:
            rejected.append({"file": path.name, "reason": redact_text(str(exc))[:200]})

    return {
        "schema": "aift.hfc.task-discovery/v1",
        "inbox_exists": True,
        "limit": bounded_limit,
        "truncated": truncated,
        "admitted": admitted,
        "duplicates": duplicates,
        "rejected": rejected,
    }


def prepare_redacted_report(
    node_role: str,
    report_kind: str,
    body: dict[str, Any],
    *,
    observed_at: str | None = None,
) -> dict[str, Any]:
    """Build, recursively redact, and SHA-256-seal a public-safe HFC report."""
    if node_role not in VALID_NODES:
        raise Blocked("Invalid node_role")
    if not isinstance(report_kind, str) or not TASK_ID_RE.fullmatch(report_kind):
        raise Blocked("Invalid report_kind")
    if not isinstance(body, dict):
        raise Blocked("Report body must be an object")

    ts = observed_at or stamp(time.time())
    envelope = {
        "schema": REPORT_SCHEMA,
        "node_role": node_role,
        "report_kind": report_kind,
        "observed_at": ts,
        "redacted": True,
        "body": redact_value(body),
    }
    sealed = seal(envelope)
    encoded = (json.dumps(sealed, indent=2, sort_keys=True) + "\n").encode("utf-8")
    if len(encoded) > MAX_REPORT_BYTES:
        raise Blocked("Redacted report exceeds size limit")
    if any(SECRET.search(s) for s in _walk_strings(sealed)):
        raise Blocked("Credential-like material remained after redaction")
    return sealed


class ReportTransport(Protocol):
    """Pluggable destination for redacted HFC reports."""

    def deliver(self, filename: str, payload: bytes, expected_sha256: str) -> str:
        """Deliver bytes to destination, verify readback SHA-256, and return location."""


@dataclass(frozen=True)
class LocalFolderTransport:
    """Deliver redacted reports to a local folder with readback SHA-256 verification."""

    target_dir: Path

    def deliver(self, filename: str, payload: bytes, expected_sha256: str) -> str:
        if not FILENAME_RE.fullmatch(filename):
            raise Blocked("Invalid report filename")
        target = Path(self.target_dir)
        if target.is_symlink():
            raise Blocked("Target directory cannot be a symlink")
        target.mkdir(mode=0o700, parents=True, exist_ok=True)
        dest = target / filename
        with dest.open("xb") as handle:
            handle.write(payload)
        os.chmod(dest, 0o600)
        readback = _read_regular_utf8(dest, MAX_REPORT_BYTES)
        actual = hashlib.sha256(readback).hexdigest()
        if actual != expected_sha256:
            raise Blocked("Readback SHA-256 verification failed")
        return str(dest)


@dataclass(frozen=True)
class RcloneTransport:
    """Deliver redacted reports to an existing rclone remote folder (e.g. Drive bridge)."""

    remote: str = DEFAULT_REMOTE
    subdir: str = DEFAULT_REPORT_SUBDIR
    rclone_bin: str = "rclone"

    def deliver(self, filename: str, payload: bytes, expected_sha256: str) -> str:
        if not FILENAME_RE.fullmatch(filename):
            raise Blocked("Invalid report filename")
        if not REMOTE_RE.fullmatch(self.remote) or ".." in self.remote.split("/"):
            raise Blocked("Invalid rclone remote specification")
        if self.subdir and (not SUBDIR_RE.fullmatch(self.subdir) or ".." in self.subdir.split("/")):
            raise Blocked("Invalid report subdirectory")
        binary = shutil.which(self.rclone_bin)
        if not binary:
            raise Blocked("rclone binary not available")
        base = self.remote.rstrip("/")
        remote_target = f"{base}/{self.subdir}/{filename}" if self.subdir else f"{base}/{filename}"

        with tempfile.TemporaryDirectory(prefix="aift-hfc-deliver-") as tmp:
            os.chmod(tmp, 0o700)
            local_file = Path(tmp) / filename
            with local_file.open("xb") as handle:
                handle.write(payload)
            os.chmod(local_file, 0o600)
            copy_proc = subprocess.run(
                [binary, "copyto", "--", str(local_file), remote_target],
                stdout=subprocess.DEVNULL,
                stderr=subprocess.PIPE,
                timeout=RCLONE_TIMEOUT_SECONDS,
                check=False,
            )
            if copy_proc.returncode != 0:
                raise Blocked("rclone copyto failed")
            cat_proc = subprocess.run(
                [binary, "cat", "--", remote_target],
                stdout=subprocess.PIPE,
                stderr=subprocess.PIPE,
                timeout=RCLONE_TIMEOUT_SECONDS,
                check=False,
            )
            if cat_proc.returncode != 0:
                raise Blocked("rclone readback failed")
            actual = hashlib.sha256(cat_proc.stdout).hexdigest()
            if actual != expected_sha256:
                raise Blocked("Remote readback SHA-256 mismatch")
        return remote_target


def _load_delivered_digests(ledger_path: Path) -> set[str]:
    if not ledger_path.exists():
        return set()
    data = _read_regular_utf8(ledger_path, MAX_REPORT_BYTES)
    obj = json.loads(data.decode("utf-8"))
    if not isinstance(obj, dict) or not isinstance(obj.get("digests"), list):
        raise Blocked("Corrupt delivery ledger")
    return {str(item) for item in obj["digests"] if isinstance(item, str)}


def _save_delivered_digests(ledger_path: Path, digests: set[str]) -> None:
    ledger_path.parent.mkdir(mode=0o700, parents=True, exist_ok=True)
    tmp = ledger_path.with_suffix(".tmp")
    payload = (json.dumps({"digests": sorted(digests)}, indent=2) + "\n").encode("utf-8")
    with tmp.open("wb") as handle:
        handle.write(payload)
    os.chmod(tmp, 0o600)
    os.replace(tmp, ledger_path)


def deliver_report(
    report: dict[str, Any],
    *,
    state_dir: Path,
    transport: ReportTransport,
    tag: str | None = None,
) -> dict[str, Any]:
    """Deliver a sealed redacted report with SHA-256 verification and duplicate suppression."""
    if not isinstance(report, dict) or report.get("schema") != REPORT_SCHEMA:
        raise Blocked("Expected sealed redacted HFC report")
    digest = report.get("digest")
    if not isinstance(digest, str) or not HEX64_RE.fullmatch(digest):
        raise Blocked("Missing or invalid report digest")
    if hashlib.sha256(canonical(report)).hexdigest() != digest:
        raise Blocked("Report digest mismatch")
    if any(SECRET.search(s) for s in _walk_strings(report)):
        raise Blocked("Report contains credential-like material")

    state = Path(state_dir)
    if state.is_symlink():
        raise Blocked("State directory cannot be a symlink")
    state.mkdir(mode=0o700, parents=True, exist_ok=True)
    ledger_path = state / "delivered-digests.json"
    delivered = _load_delivered_digests(ledger_path)
    if digest in delivered:
        return {
            "status": "duplicate_skipped",
            "digest": digest,
            "filename": None,
            "destination": None,
        }

    stamp_tag = tag or datetime.now(timezone.utc).strftime("%Y%m%dT%H%M%SZ")
    filename = f"AIFT-HFC-REPORT-{report['node_role']}-{stamp_tag}-{digest[:12]}.json"
    if not FILENAME_RE.fullmatch(filename):
        raise Blocked("Generated report filename invalid")
    encoded = (json.dumps(report, indent=2, sort_keys=True) + "\n").encode("utf-8")
    if len(encoded) > MAX_REPORT_BYTES:
        raise Blocked("Encoded report exceeds size limit")
    file_sha256 = hashlib.sha256(encoded).hexdigest()

    destination = transport.deliver(filename, encoded, file_sha256)
    delivered.add(digest)
    _save_delivered_digests(ledger_path, delivered)

    return {
        "status": "delivered",
        "digest": digest,
        "file_sha256": file_sha256,
        "filename": filename,
        "destination": destination,
    }
