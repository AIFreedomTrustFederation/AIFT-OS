"""Bounded HFC node task discovery and redacted report delivery.

Reuses federation_automation.core.Queue and federation_automation.receipts
primitives rather than creating a parallel queue, identity authority, or scheduler.
Never executes discovered task files, never uploads unreviewed private source
capsules, and fails closed on expired, malformed, oversized, symlinked, or
credential-bearing inputs.
"""
from __future__ import annotations

from contextlib import contextmanager
from dataclasses import dataclass
from datetime import datetime, timezone
import fcntl
import hashlib
import json
import math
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
from .receipts import SECRET, STAMP, canonical, epoch, redact, seal, stamp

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

_PRIVATE_KEY_RE = re.compile(
    r"-----BEGIN [A-Z0-9 ]*PRIVATE KEY(?: BLOCK)?(?:-----)?[\s\S]*?"
    r"(?:-----END [A-Z0-9 ]*PRIVATE KEY(?: BLOCK)?-----|\Z)"
)
_URL_USERINFO_RE = re.compile(r"(?i)\b([a-z][a-z0-9+.-]*://)[^\s/?#]+@")
_AUTH_HEADER_RE = re.compile(
    r"""(?i)\b((?:proxy-)?authorization["']?\s*[:=]\s*["']?)(?:(?:bearer|basic)\s+)?[^\s,;"']+"""
)
_BEARER_RE = re.compile(r"(?i)\bBearer\s+[A-Za-z0-9._~+/=-]+")
_ASSIGNMENT_RE = re.compile(
    r"""(?ix)
    \b((?:password|passwd|passphrase|client[_-]?secret|access[_-]?token|
        refresh[_-]?token|id[_-]?token|api[_-]?key|private[_-]?key|secret)
       ["']?\s*[:=]\s*)
    (?:"(?:\\.|[^"\\])*"|'(?:\\.|[^'\\])*'|[^\s,;&]+)
    """
)
_EXTRA_REDACT_PATTERNS = (
    re.compile(r"/data/data/com\.termux/files/home(?:/[^\s\"\',;)]*)?"),
    re.compile(r"/(?:home|Users)/[A-Za-z0-9._-]+(?:/[^\s\"\',;)]*)?"),
    re.compile(r"[A-Za-z0-9._%+-]+@[A-Za-z0-9.-]+\.[A-Za-z]{2,}"),
)
_SENSITIVE_FIELDS = frozenset((
    "password", "passwd", "passphrase", "secret", "token", "authorization",
    "proxyauthorization", "cookie", "setcookie", "credential", "credentials",
))
_SENSITIVE_SUFFIXES = (
    "password", "passwd", "passphrase", "secret", "privatekey", "apikey",
    "secretkey", "accesstoken", "refreshtoken", "idtoken", "authtoken",
    "oauthtoken", "credential", "credentials",
)
MAX_REPORT_DEPTH = 64


def _sensitive_field(key: str) -> bool:
    normalized = re.sub(r"[^a-z0-9]", "", key.lower())
    return (normalized in _SENSITIVE_FIELDS or normalized.endswith(_SENSITIVE_SUFFIXES)
            or key.lower().endswith(("_token", "-token")))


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
    # Remove complete key material before the generic pattern removes its header.
    cleaned = _PRIVATE_KEY_RE.sub("[REDACTED]", str(text))
    cleaned = _URL_USERINFO_RE.sub(r"\1[REDACTED]@", cleaned)
    cleaned = _AUTH_HEADER_RE.sub(r"\1[REDACTED]", cleaned)
    cleaned = _BEARER_RE.sub("[REDACTED]", cleaned)
    cleaned = _ASSIGNMENT_RE.sub(r"\1[REDACTED]", cleaned)
    cleaned = redact(cleaned)
    for pattern in _EXTRA_REDACT_PATTERNS:
        cleaned = pattern.sub("[REDACTED]", cleaned)
    return cleaned


def redact_value(value: Any, _depth: int = 0) -> Any:
    """Recursively redact a JSON-compatible data structure; refuse unsupported values."""
    if _depth > MAX_REPORT_DEPTH:
        raise Blocked("Report nesting exceeds limit")
    if isinstance(value, str):
        return redact_text(value)
    if isinstance(value, dict):
        result = {}
        for k, v in value.items():
            key = redact_text(str(k))
            if key in result:
                raise Blocked("Report keys collide after redaction")
            result[key] = "[REDACTED]" if _sensitive_field(str(k)) else redact_value(v, _depth + 1)
        return result
    if isinstance(value, (list, tuple)):
        return [redact_value(v, _depth + 1) for v in value]
    if value is None or isinstance(value, (bool, int)):
        return value
    if isinstance(value, float) and math.isfinite(value):
        return value
    raise Blocked("Report contains unsupported or non-finite value")


def _write_private_new(path: Path, payload: bytes) -> None:
    """Create a private file exclusively, without following a final symlink."""
    fd = os.open(path, os.O_WRONLY | os.O_CREAT | os.O_EXCL | os.O_NOFOLLOW, 0o600)
    try:
        with os.fdopen(fd, "wb") as handle:
            os.fchmod(handle.fileno(), 0o600)
            handle.write(payload)
    except BaseException:
        path.unlink(missing_ok=True)
        raise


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
    if not isinstance(node_role, str) or node_role not in VALID_NODES:
        raise Blocked("Invalid node_role")
    kind = raw["kind"]
    if not isinstance(kind, str) or kind not in ALLOWED_TASK_KINDS:
        raise Blocked("Task kind not allowed for HFC bridge discovery")
    repo = repo_ok(raw["repository"])
    credential_patterns = (SECRET, _PRIVATE_KEY_RE, _URL_USERINFO_RE,
                           _AUTH_HEADER_RE, _BEARER_RE, _ASSIGNMENT_RE)
    if any(pattern.search(s) for s in _walk_strings(raw) for pattern in credential_patterns):
        raise Blocked("Task request contains credential-like material")
    expires_at = raw["expires_at"]
    if not isinstance(expires_at, str) or not STAMP.fullmatch(expires_at):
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
    if "digest" in raw:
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
        if set(queue_payload) - {"repo", "path"}:
            raise Blocked("Unsupported doc_format payload fields")
        doc_ok(queue_payload.get("path"))
    elif kind == "audit":
        if set(queue_payload) - {"repo", "ref", "note"}:
            raise Blocked("Unsupported audit payload fields")
        for field in ("ref", "note"):
            if field in queue_payload and not isinstance(queue_payload[field], str):
                raise Blocked(f"Audit {field} must be a string")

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


def _unique_object(pairs):
    result = {}
    for key, value in pairs:
        if key in result:
            raise Blocked("Duplicate JSON field")
        result[key] = value
    return result


def _reject_constant(value):
    raise Blocked("Non-finite JSON value")


def _parse_json(data: bytes) -> Any:
    return json.loads(data.decode("utf-8"), object_pairs_hook=_unique_object,
                      parse_constant=_reject_constant)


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
            raw_obj = _parse_json(raw_bytes)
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
        except (Blocked, ValueError, UnicodeError) as exc:
            rejected.append({"file": path.name, "reason": redact_text(str(exc))[:200]})
        except RecursionError:
            rejected.append({"file": path.name, "reason": "Task nesting exceeds limit"})

    return {
        "schema": "aift.hfc.task-discovery/v1",
        "inbox_exists": True,
        "limit": bounded_limit,
        "truncated": truncated,
        "admitted": admitted,
        "duplicates": duplicates,
        "rejected": rejected,
    }


def _validate_report_metadata(node_role: Any, report_kind: Any, observed_at: Any) -> None:
    if not isinstance(node_role, str) or node_role not in VALID_NODES:
        raise Blocked("Invalid node_role")
    if not isinstance(report_kind, str) or not TASK_ID_RE.fullmatch(report_kind):
        raise Blocked("Invalid report_kind")
    if redact_text(report_kind) != report_kind:
        raise Blocked("Report kind contains sensitive material")
    if not isinstance(observed_at, str) or not STAMP.fullmatch(observed_at):
        raise Blocked("observed_at must be UTC ISO-8601 ending in Z")
    try:
        epoch(observed_at)
    except (ValueError, IndexError):
        raise Blocked("Invalid observed_at timestamp") from None


def prepare_redacted_report(
    node_role: str,
    report_kind: str,
    body: dict[str, Any],
    *,
    observed_at: str | None = None,
) -> dict[str, Any]:
    """Build, recursively redact, and SHA-256-seal a public-safe HFC report."""
    ts = stamp(time.time()) if observed_at is None else observed_at
    _validate_report_metadata(node_role, report_kind, ts)
    if not isinstance(body, dict):
        raise Blocked("Report body must be an object")

    envelope = {
        "schema": REPORT_SCHEMA,
        "node_role": node_role,
        "report_kind": report_kind,
        "observed_at": ts,
        "redacted": True,
        "body": redact_value(body),
    }
    try:
        sealed = seal(envelope)
        encoded = (json.dumps(sealed, indent=2, sort_keys=True, allow_nan=False) + "\n").encode("utf-8")
    except (TypeError, ValueError, UnicodeError, RecursionError):
        raise Blocked("Report is not valid JSON") from None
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
        _write_private_new(dest, payload)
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
        if (not isinstance(self.remote, str) or not REMOTE_RE.fullmatch(self.remote)
                or ".." in self.remote.split(":", 1)[1].split("/")):
            raise Blocked("Invalid rclone remote specification")
        if not isinstance(self.subdir, str) or (self.subdir and (
                not SUBDIR_RE.fullmatch(self.subdir) or ".." in self.subdir.split("/"))):
            raise Blocked("Invalid report subdirectory")
        binary = shutil.which(self.rclone_bin)
        if not binary:
            raise Blocked("rclone binary not available")
        base = self.remote.rstrip("/")
        remote_target = f"{base}/{self.subdir}/{filename}" if self.subdir else f"{base}/{filename}"

        with tempfile.TemporaryDirectory(prefix="aift-hfc-deliver-") as tmp:
            os.chmod(tmp, 0o700)
            local_file = Path(tmp) / filename
            _write_private_new(local_file, payload)
            copy_proc = subprocess.run(
                [binary, "copyto", "--immutable", "--", str(local_file), remote_target],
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
    try:
        ledger_path.lstat()
    except FileNotFoundError:
        return set()
    data = _read_regular_utf8(ledger_path, MAX_REPORT_BYTES)
    try:
        obj = _parse_json(data)
    except (ValueError, UnicodeError, RecursionError):
        raise Blocked("Corrupt delivery ledger") from None
    if not isinstance(obj, dict) or not isinstance(obj.get("digests"), list):
        raise Blocked("Corrupt delivery ledger")
    if any(not isinstance(item, str) or not HEX64_RE.fullmatch(item) for item in obj["digests"]):
        raise Blocked("Corrupt delivery ledger")
    return set(obj["digests"])


def _save_delivered_digests(ledger_path: Path, digests: set[str]) -> None:
    ledger_path.parent.mkdir(mode=0o700, parents=True, exist_ok=True)
    payload = (json.dumps({"digests": sorted(digests)}, indent=2) + "\n").encode("utf-8")
    if len(payload) > MAX_REPORT_BYTES:
        raise Blocked("Delivery ledger exceeds size limit")
    fd, name = tempfile.mkstemp(prefix=".delivered-digests-", suffix=".tmp", dir=ledger_path.parent)
    tmp = Path(name)
    try:
        with os.fdopen(fd, "wb") as handle:
            os.fchmod(handle.fileno(), 0o600)
            handle.write(payload)
            handle.flush()
            os.fsync(handle.fileno())
        os.replace(tmp, ledger_path)
    finally:
        tmp.unlink(missing_ok=True)


@contextmanager
def _delivery_lock(state: Path):
    path = state / "delivery.lock"
    try:
        fd = os.open(path, os.O_RDWR | os.O_CREAT | os.O_NOFOLLOW | os.O_NONBLOCK, 0o600)
    except OSError as exc:
        raise Blocked(f"Unsafe delivery lock: {exc.strerror or exc}") from None
    try:
        info = os.fstat(fd)
        if not stat.S_ISREG(info.st_mode) or info.st_nlink != 1:
            raise Blocked("Unsafe delivery lock")
        fcntl.flock(fd, fcntl.LOCK_EX)
        yield
    finally:
        os.close(fd)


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
    # Freeze the caller's object before checking and delivering it.
    try:
        encoded = (json.dumps(report, indent=2, sort_keys=True, allow_nan=False) + "\n").encode("utf-8")
        if len(encoded) > MAX_REPORT_BYTES:
            raise Blocked("Encoded report exceeds size limit")
        report = _parse_json(encoded)
        actual_digest = hashlib.sha256(canonical(report)).hexdigest()
    except (TypeError, ValueError, UnicodeError, RecursionError):
        raise Blocked("Report is not valid JSON") from None
    if actual_digest != digest:
        raise Blocked("Report digest mismatch")
    expected_fields = {"schema", "node_role", "report_kind", "observed_at", "redacted", "body", "digest"}
    if set(report) != expected_fields or report.get("redacted") is not True:
        raise Blocked("Expected sealed redacted HFC report")
    _validate_report_metadata(report["node_role"], report["report_kind"], report["observed_at"])
    if not isinstance(report["body"], dict):
        raise Blocked("Report body must be an object")
    if any(SECRET.search(s) for s in _walk_strings(report)):
        raise Blocked("Report contains credential-like material")
    if redact_value(report["body"]) != report["body"]:
        raise Blocked("Report contains unredacted sensitive material")

    state = Path(state_dir)
    if state.is_symlink():
        raise Blocked("State directory cannot be a symlink")
    state.mkdir(mode=0o700, parents=True, exist_ok=True)
    with _delivery_lock(state):
        return _deliver_locked(report, digest, encoded, state, transport, tag)


def _deliver_locked(
    report: dict[str, Any],
    digest: str,
    encoded: bytes,
    state: Path,
    transport: ReportTransport,
    tag: str | None,
) -> dict[str, Any]:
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
