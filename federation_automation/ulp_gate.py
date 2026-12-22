"""ULP-001 lease gate for the existing AIFT-OS automation controller/worker.

The Monolithic0de CLI is the native lease authority. This module is a thin
adapter, not a second lease engine:

- the controller acquires a 600s ULP-001 engineering parent lease per job and
  renews/releases it with the remote lease;
- the worker acquires a 240s attempt child under that parent and runs the
  supervised execution only while the parent/attempt are valid;
- the supervisor renews the attempt every heartbeat and terminates the child
  process group when the parent/attempt become invalid.

Any adapter error fails closed. The existing remote lease remains the
controller/transport lease; the ULP parent/child is the execution authorization.
"""

from __future__ import annotations

import hashlib
import json
import os
import subprocess
from typing import Any, Callable, Optional

DEFAULT_PARENT_TTL = 600
DEFAULT_ATTEMPT_TTL = 240
DEFAULT_PARENT_RENEWALS = 100
DEFAULT_ATTEMPT_RENEWALS = 100
DEFAULT_MAX_LIFETIME = 3600


class LeaseGateError(RuntimeError):
    """Raised when the ULP gate cannot authorize or maintain an execution."""


def get_client(binary: Optional[str] = None, state_dir: Optional[str] = None) -> "Monolithic0deClient":
    return Monolithic0deClient(
        binary=binary or os.environ.get("AIFT_MONOLITHIC0DE_CLI", "aift"),
        state_dir=state_dir or os.environ.get("AIFT_MONOLITHIC0DE_DIR", "monolithic0de-state"),
    )


class Monolithic0deClient:
    def __init__(self, binary: str = "aift", state_dir: str = "monolithic0de-state", timeout: float = 15):
        self.binary = binary
        self.state_dir = state_dir
        self.timeout = timeout

    def _run(self, *args: str) -> dict:
        cmd = [self.binary, "monolithic0de", *args, "--dir", self.state_dir]
        try:
            proc = subprocess.run(cmd, capture_output=True, text=True, timeout=self.timeout)
        except Exception as exc:  # missing binary, timeout, etc.
            raise LeaseGateError(f"monolithic0de invocation failed: {exc}") from exc
        if proc.returncode != 0:
            detail = (proc.stderr or proc.stdout or "").strip()
            raise LeaseGateError(detail or f"monolithic0de exited {proc.returncode}")
        try:
            return json.loads(proc.stdout)
        except ValueError as exc:
            raise LeaseGateError("monolithic0de returned invalid JSON") from exc

    def acquire(self, holder, scope, revision, ttl=DEFAULT_PARENT_TTL, parent=None,
               max_renewals=DEFAULT_PARENT_RENEWALS, max_lifetime=DEFAULT_MAX_LIFETIME,
               request_id=None) -> dict:
        args = [
            "lease", "acquire",
            "--holder", holder,
            "--scope", scope,
            "--revision", revision,
            "--ttl", f"{ttl}s",
            "--max-renewals", str(max_renewals),
            "--max-lifetime", f"{max_lifetime}s",
        ]
        if parent:
            args += ["--parent", parent]
        if request_id:
            args += ["--request-id", request_id]
        return self._run(*args)["lease"]

    def inspect(self, lease_id: str) -> dict:
        return self._run("lease", "inspect", "--id", lease_id)["lease"]

    def status(self) -> dict:
        return self._run("status")["status"]

    def renew(self, lease_id: str, holder: str, fencing: int, ttl: int = DEFAULT_PARENT_TTL,
              request_id=None) -> dict:
        args = ["lease", "renew", "--id", lease_id, "--holder", holder,
                "--fencing", str(fencing), "--ttl", f"{ttl}s"]
        if request_id:
            args += ["--request-id", request_id]
        return self._run(*args)["lease"]

    def release(self, lease_id: str, holder: str, fencing: int, request_id=None) -> dict:
        args = ["lease", "release", "--id", lease_id, "--holder", holder,
                "--fencing", str(fencing)]
        if request_id:
            args += ["--request-id", request_id]
        return self._run(*args)["lease"]

    def check(self, lease_id: str, holder: str, fencing: int, scope: str, revision: str) -> dict:
        return self._run(
            "lease", "check",
            "--id", lease_id, "--holder", holder, "--fencing", str(fencing),
            "--scope", scope, "--revision", revision,
        )


def job_scope(job: dict) -> str:
    return f"job:{job['id']}"


def _payload_dict(job: dict) -> dict:
    payload = job.get("payload")
    if isinstance(payload, str):
        try:
            parsed = json.loads(payload)
        except ValueError:
            return {}
        return parsed if isinstance(parsed, dict) else {}
    return payload if isinstance(payload, dict) else {}


def job_revision(job: dict) -> str:
    """The exact source revision bound to the lease.

    Prefers an explicit commit/sha in the job or its payload (PR head sha,
    commit, revision). Falls back to a deterministic digest of the job so the
    lease still binds the exact job payload rather than a wildcard.
    """
    candidates = [job.get("sha"), job.get("commit"), job.get("revision")]
    payload = _payload_dict(job)
    candidates += [
        payload.get("sha"),
        payload.get("commit"),
        payload.get("revision"),
        ((payload.get("pull_request") or {}).get("head") or {}).get("sha"),
    ]
    for value in candidates:
        if isinstance(value, str) and value:
            return value
    canonical = json.dumps(job, sort_keys=True, separators=(",", ":"), default=str).encode()
    return "sha256:" + hashlib.sha256(canonical).hexdigest()


class JobLease:
    """A ULP parent + attempt child pair for one job execution."""

    def __init__(self, client: Monolithic0deClient, holder: str, parent: dict, attempt: dict):
        self.client = client
        self.holder = holder
        self.parent = parent
        self.attempt = attempt

    @classmethod
    def acquire(cls, client: Monolithic0deClient, holder: str, job: dict, parent: Optional[dict] = None,
               parent_ttl: int = DEFAULT_PARENT_TTL, attempt_ttl: int = DEFAULT_ATTEMPT_TTL,
               parent_renewals: int = DEFAULT_PARENT_RENEWALS,
               attempt_renewals: int = DEFAULT_ATTEMPT_RENEWALS,
               max_lifetime: int = DEFAULT_MAX_LIFETIME) -> "JobLease":
        if parent is None:
            parent = client.acquire(
                holder, job_scope(job), job_revision(job), ttl=parent_ttl,
                max_renewals=parent_renewals, max_lifetime=max_lifetime,
            )
        revision = parent.get("revision") or job_revision(job)
        scope = parent.get("scope") or job_scope(job)
        attempt = client.acquire(
            holder, scope + "/worker", revision, ttl=attempt_ttl, parent=parent["id"],
            max_renewals=attempt_renewals, max_lifetime=max_lifetime,
        )
        return cls(client, holder, parent, attempt)

    def renew(self) -> dict:
        # The store revalidates the parent and caps by its remaining lifetime.
        self.attempt = self.client.renew(
            self.attempt["id"], self.holder, self.attempt["fencing"], ttl=DEFAULT_ATTEMPT_TTL,
        )
        return self.attempt

    def check(self) -> dict:
        return self.client.check(
            self.attempt["id"], self.holder, self.attempt["fencing"],
            self.attempt["scope"], self.attempt["revision"],
        )

    def release_attempt(self) -> None:
        try:
            self.client.release(self.attempt["id"], self.holder, self.attempt["fencing"])
        except LeaseGateError:
            pass

    def release_parent(self) -> None:
        try:
            self.client.release(self.parent["id"], self.holder, self.parent["fencing"])
        except LeaseGateError:
            pass


# Controller-side parent operations (the controller owns the engineering parent).
def acquire_parent(client: Monolithic0deClient, holder: str, job: dict, ttl: int = DEFAULT_PARENT_TTL,
                  max_renewals: int = DEFAULT_PARENT_RENEWALS,
                  max_lifetime: int = DEFAULT_MAX_LIFETIME,
                  scope: Optional[str] = None) -> dict:
    return client.acquire(holder, scope or job_scope(job), job_revision(job), ttl=ttl,
                        max_renewals=max_renewals, max_lifetime=max_lifetime)


def renew_parent(client: Monolithic0deClient, parent: dict, holder: str, ttl: int = DEFAULT_PARENT_TTL) -> dict:
    return client.renew(parent["id"], holder, parent["fencing"], ttl=ttl)


def release_parent(client: Monolithic0deClient, parent: dict, holder: str) -> None:
    client.release(parent["id"], holder, parent["fencing"])


def run_with_ulp_gate(client: Monolithic0deClient, holder: str, job: dict,
                     execute: Callable[[Callable[[], None]], Any],
                     parent: Optional[dict] = None, renew_controller: Optional[Callable[[], None]] = None,
                     lease_sink: Optional[list] = None, **kwargs) -> Any:
    """Run an execution under a ULP parent/attempt pair.

    The execute callable receives a renewal callback that renews the controller
    lease (if supplied) and then the ULP attempt. Any failure propagates and the
    attempt (and a worker-acquired parent) is released in finally.
    """
    lease = JobLease.acquire(client, holder, job, parent=parent, **kwargs)
    if lease_sink is not None:
        lease_sink.append(lease)
    owns_parent = parent is None

    def renewal() -> None:
        if renew_controller is not None:
            renew_controller()
        lease.renew()

    try:
        return execute(renewal)
    finally:
        lease.release_attempt()
        if owns_parent:
            lease.release_parent()
