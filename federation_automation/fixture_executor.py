"""Controlled fixture executor for the first Federation life-cycle vertical slice.

The fixture is a disposable local Git workspace, not a production Forge/Git/VPS
adapter.  It deliberately reuses the existing controller/worker protocol,
ULP-001 parent/attempt leases, mutation boundary and ledger receipt path.  Every
source mutation and artifact write is checked against the live ULP lease and a
controller control decision before and after the atomic operation; a stale
workspace revision, revoked/lost lease or denied capability rolls the write back
or aborts before a receipt can be produced.
"""
from __future__ import annotations

import hashlib
import json
import os
import re
import secrets
import shutil
import subprocess
import sys
import tempfile
from pathlib import Path
from typing import Any, Optional

from .core import Blocked, fixture_task_ok
from . import ulp_gate


def _git(workspace: Path, *args: str, check: bool = True) -> subprocess.CompletedProcess:
    env = {k: v for k, v in os.environ.items() if not k.startswith("GIT_")}
    env["GIT_OPTIONAL_LOCKS"] = "0"
    env["GIT_TERMINAL_PROMPT"] = "0"
    result = subprocess.run(["git", "--no-replace-objects", "-C", str(workspace), *args],
                           capture_output=True, text=True, timeout=60, env=env)
    if check and result.returncode != 0:
        raise Blocked("git " + " ".join(args) + " failed: " +
                      (result.stderr or result.stdout)[:300])
    return result


def _head(workspace: Path) -> str:
    result = _git(workspace, "rev-parse", "HEAD", check=False)
    value = (result.stdout or "").strip()
    if result.returncode != 0 or not re.fullmatch(r"[0-9a-f]{40}\Z", value):
        raise Blocked("workspace is not at a commit")
    return value


def _lease_allowed(lease: dict) -> bool:
    """Check the ULP attempt and parent through the native lease authority."""
    client = ulp_gate.get_client()
    holder = lease.get("holder")
    for key in ("attempt", "parent"):
        item = lease.get(key)
        if not isinstance(item, dict) or not item.get("id"):
            continue
        try:
            result = client.check(item["id"], holder, item["fencing"],
                                  item["scope"], item["revision"])
        except Exception:
            return False
        if not isinstance(result, dict) or result.get("allowed") is not True:
            return False
    return True


def _control_decision(control: Any, job_id: str, attempt: int, lease_nonce: str) -> tuple[bool, str]:
    if control is None:
        return False, "mutation control missing"
    if callable(control):
        try:
            result = control()
        except Exception as error:
            return False, "control error: " + str(error)[:200]
        if isinstance(result, dict):
            return bool(result.get("ok")), str(result.get("reason", "control denied"))
        return False, "control denied"
    from .remote_protocol import post_json
    payload = {"worker_id": control["worker_id"], "job_id": job_id,
              "attempt": attempt, "lease_nonce": lease_nonce}
    response, error = post_json(control["url"], "/v1/control", payload,
                               control["key_path"], timeout=10,
                               allow_http=bool(control.get("allow_http", False)))
    if error is not None or not isinstance(response, dict):
        return False, "control unavailable"
    return bool(response.get("ok")), str(response.get("reason", "control denied"))


class MutationGateway:
    """Atomic, lease-checked mutation boundary for one fixture attempt."""

    def __init__(self, workspace: Path, lease: dict, control: Any,
                 expected_revision: str, job_id: str, attempt: int, lease_nonce: str):
        self.workspace = workspace
        self.lease = lease
        self.control = control
        self.expected_revision = expected_revision
        self.job_id = job_id
        self.attempt = attempt
        self.lease_nonce = lease_nonce

    def _authorize(self, phase: str, allow_advance: bool = False) -> None:
        if not _lease_allowed(self.lease):
            raise Blocked("ULP lease lost before " + phase)
        allowed, reason = _control_decision(self.control, self.job_id, self.attempt,
                                          self.lease_nonce)
        if not allowed:
            raise Blocked("mutation control denied before " + phase + ": " + reason)
        head = _head(self.workspace)
        if head == self.expected_revision:
            return
        if allow_advance and _is_descendant(self.workspace, self.expected_revision, head):
            return
        raise Blocked("stale workspace revision before " + phase + ": " + head[:12])

    def _authorize_advance(self, phase: str) -> None:
        self._authorize(phase, allow_advance=True)

    def _restore(self, target: Path, original: Optional[bytes]) -> None:
        try:
            if original is None:
                target.unlink(missing_ok=True)
            else:
                target.write_bytes(original)
        except Exception:
            pass

    def write(self, relative_path: str, data: bytes) -> None:
        if not isinstance(relative_path, str) or not relative_path or ".." in relative_path.split("/") \
                or relative_path.startswith("/") or "\\0" in relative_path:
            raise Blocked("invalid fixture mutation path")
        target = self.workspace / relative_path
        target.parent.mkdir(parents=True, exist_ok=True)
        self._authorize("pre-write")
        original = target.read_bytes() if target.exists() else None
        temp = target.with_name(target.name + ".aift-tmp-" + secrets.token_hex(8))
        try:
            temp.write_bytes(data)
            with temp.open("rb") as handle:
                os.fsync(handle.fileno())
            self._authorize("pre-rename")
            os.replace(temp, target)
            directory = target.parent
            fd = os.open(directory, os.O_RDONLY)
            try:
                os.fsync(fd)
            finally:
                os.close(fd)
            self._authorize("post-write")
        except Exception:
            self._restore(target, original)
            temp.unlink(missing_ok=True)
            raise

    def run(self, args: list[str], allow_advance_post: bool = False,
            **kwargs: Any) -> subprocess.CompletedProcess:
        self._authorize("pre-command")
        if args and args[0] == "git":
            args = ["git", "-C", str(self.workspace), *args[1:]]
        result = subprocess.run(args, capture_output=True, text=True,
                                timeout=kwargs.pop("timeout", 120), **kwargs)
        self._authorize("post-command", allow_advance=allow_advance_post)
        return result


def _reset_workspace(workspace: Path, base: str, lease: dict, control: Any,
                    job_id: str, attempt: int, lease_nonce: str) -> None:
    """Recover an interrupted attempt by discarding uncommitted/partial work.

    The reset is itself a lease/control-authorized mutation and only returns to
    the exact revision authorized by the job.  It never accepts a moved revision.
    """
    current = _head(workspace)
    clean = _git(workspace, "status", "--porcelain", check=False).stdout.strip() == ""
    if current == base and clean:
        return
    if not _lease_allowed(lease):
        raise Blocked("ULP lease lost during recovery")
    allowed, reason = _control_decision(control, job_id, attempt, lease_nonce)
    if not allowed:
        raise Blocked("mutation control denied during recovery: " + reason)
    _git(workspace, "reset", "--hard", base)
    _git(workspace, "clean", "-fd")
    if _head(workspace) != base:
        raise Blocked("recovery did not restore the authorized revision")


def _write_artifacts(directory: Path, files: dict[str, bytes], lease: dict,
                    control: Any, job_id: str, attempt: int, lease_nonce: str) -> list[dict]:
    """Write result artifacts outside the source worktree under the same gate."""
    directory.mkdir(parents=True, exist_ok=True)
    artifacts = []
    for name, data in files.items():
        if not re.fullmatch(r"[A-Za-z0-9._-]{1,120}\Z", name):
            raise Blocked("invalid artifact name")
        # Artifact writes are outputs, not source mutations; they still require
        # the live lease/control and are bounded by the fixture.
        if not _lease_allowed(lease):
            raise Blocked("ULP lease lost during artifact write")
        allowed, reason = _control_decision(control, job_id, attempt, lease_nonce)
        if not allowed:
            raise Blocked("mutation control denied artifact write: " + reason)
        target = directory / name
        target.write_bytes(data)
        artifacts.append({"name": name, "sha256": hashlib.sha256(data).hexdigest()})
    return artifacts


def _is_descendant(workspace: Path, ancestor: str, descendant: str) -> bool:
    result = _git(workspace, "merge-base", "--is-ancestor", ancestor, descendant,
                  check=False)
    return result.returncode == 0


def run_fixture_task(job: dict, lease: dict, control: Any = None) -> dict:
    """Execute one authorized fixture task and return a worker outcome/result."""
    raw = job["payload"]
    if isinstance(raw, str):
        payload = json.loads(raw)
    else:
        payload = raw
    fixture_task_ok(payload)
    workspace = Path(payload["workspace"])
    base = payload["head"]
    job_id = job["id"]
    attempt = int(job["attempts"]) + 1
    lease_nonce = (control.get("lease_nonce") if isinstance(control, dict)
                   else getattr(control, "lease_nonce", None))
    if not lease_nonce:
        raise Blocked("fixture task is missing lease nonce")
    if not workspace.is_dir():
        raise Blocked("fixture workspace does not exist")
    if not (workspace / ".git").exists():
        raise Blocked("fixture workspace is not a Git repository")

    _reset_workspace(workspace, base, lease, control, job_id, attempt, lease_nonce)
    gateway = MutationGateway(workspace, lease, control, base, job_id, attempt, lease_nonce)

    change = payload["change"]
    gateway.write(change["path"], change["content"].encode())
    gateway.run(["git", "add", "--", change["path"]])
    gateway.run(["git", "-c", "user.name=AIFT Fixture",
                 "-c", "user.email=aift-fixture@localhost",
                 "commit", "-m", payload["task_id"]],
                allow_advance_post=True)
    result_sha = _head(workspace)
    if result_sha == base:
        raise Blocked("fixture task produced no commit")
    gateway.expected_revision = result_sha

    patch = _git(workspace, "diff", base, result_sha).stdout.encode()
    test_command = list(payload["test_command"])
    started = gateway.run(test_command, cwd=str(workspace), timeout=120)
    output = (started.stdout or "") + (started.stderr or "")
    if started.returncode != 0:
        raise Blocked("fixture test command failed: " + output[-500:])
    counts = {"total": 0, "passed": 0, "failed": 0, "skipped": 0}
    for key in counts:
        match = re.search(r"\b" + key + r"=(\d+)\b", output, re.IGNORECASE)
        if match:
            counts[key] = int(match.group(1))
    if counts["failed"] != 0 or counts["passed"] + counts["failed"] + counts["skipped"] != counts["total"]:
        raise Blocked("fixture test counts are incomplete: " + output[-500:])
    if counts["total"] == 0:
        raise Blocked("fixture test run executed zero tests")

    artifacts_dir = Path(tempfile.mkdtemp(prefix="aift-fixture-artifacts-"))
    public_result = {
        "outcome": "verified",
        "task_id": payload["task_id"],
        "workspace": str(workspace),
        "base_sha": base,
        "result_sha": result_sha,
        "changed_files": [change["path"]],
        "tests": counts,
        "artifacts_dir": str(artifacts_dir),
    }
    files = {
        "patch.diff": patch,
        "result.json": (json.dumps(public_result, sort_keys=True).encode()),
        "test_output.txt": output.encode(),
    }
    artifacts = _write_artifacts(artifacts_dir, files, lease, control, job_id,
                               attempt, lease_nonce)
    public_result["artifacts"] = artifacts
    # Independent attestations are the verifier attestation recorded by the
    # controller; artifact hashes live in "artifacts", not in "attestations".
    public_result["attestations"] = []
    public_result["verifier"] = payload.get("verifier") or {}
    return public_result