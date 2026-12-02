"""Deadline-enforced execution for the existing AIFT GitHub App worker.

Only the fixed, repository-owned worker module is invoked in production.
No shell, remote commands, new grants, or completion credit are introduced.
"""
import json
import math
import os
import signal
import subprocess
import sys
import time

from .core import ApiError, App, Blocked, work

MAX_OUTPUT = 2 * 1024 * 1024


class WorkerDeadlineExceeded(Exception):
    pass


class WorkerProcessFailed(Exception):
    pass


class WorkerLeaseLost(Blocked):
    pass


def run_process(command, payload, renew, timeout=300, heartbeat=30):
    """Keep the lease only while a bounded child attempt is actually supervised."""
    if not (math.isfinite(timeout) and math.isfinite(heartbeat)
            and 0 < heartbeat <= 60 and 0 < timeout <= 1800):
        raise ValueError("Invalid execution deadline or heartbeat")
    if not renew():
        raise WorkerLeaseLost("Execution ownership lost")
    deadline = time.monotonic() + timeout
    next_renew = time.monotonic() + heartbeat
    process = subprocess.Popen(
        command, stdin=subprocess.PIPE, stdout=subprocess.PIPE,
        stderr=subprocess.DEVNULL, start_new_session=True)
    completed = False
    try:
        pending = json.dumps(payload, allow_nan=False).encode()
        while True:
            now = time.monotonic()
            if now >= deadline:
                raise WorkerDeadlineExceeded("Execution deadline exceeded")
            if now >= next_renew:
                if not renew():
                    raise WorkerLeaseLost("Execution ownership lost")
                next_renew = time.monotonic() + heartbeat
                continue
            try:
                output, _ = process.communicate(
                    input=pending, timeout=min(deadline - now, next_renew - now))
            except subprocess.TimeoutExpired:
                pending = None  # communicate retains its initial input on retries.
                continue
            if time.monotonic() >= deadline:
                raise WorkerDeadlineExceeded("Execution deadline exceeded")
            if process.returncode != 0 or len(output) > MAX_OUTPUT:
                raise WorkerProcessFailed("Worker exit or output validation failed")
            try:
                result = json.loads(output)
            except (ValueError, UnicodeError):
                raise WorkerProcessFailed("Worker result was not valid JSON") from None
            if not isinstance(result, dict):
                raise WorkerProcessFailed("Worker result must be an object")
            completed = True
            return result
    finally:
        if not completed:
            # The child owns its own POSIX session: never signal the service group.
            try:
                os.killpg(process.pid, signal.SIGKILL)
            except ProcessLookupError:
                pass
            process.communicate(timeout=5)


def supervised_work(queue, job, auth, write_repos, timeout=300):
    result = run_process(
        [sys.executable, "-B", "-m", "federation_automation.supervisor"],
        {"job": job, "key_path": auth.key_path, "write_repos": sorted(write_repos)},
        lambda: queue.renew(job), timeout=timeout)
    if result.get("ok") is True and isinstance(result.get("outcome"), dict):
        return result["outcome"]
    if result.get("ok") is False:
        if type(result.get("http_status")) is int:
            raise ApiError(result["http_status"])
        if result.get("error") == "blocked":
            raise Blocked("Worker operation blocked")
        if result.get("error") == "network":
            raise Blocked("GitHub network or response failure")
    raise WorkerProcessFailed("Worker operation failed")


def child_main():
    """Run the same allow-listed App operation; never return raw exception text."""
    try:
        payload = json.load(sys.stdin)
        outcome = work(payload["job"], App(payload["key_path"]), set(payload["write_repos"]))
        result = {"ok": True, "outcome": outcome}
    except ApiError as error:
        result = {"ok": False, "http_status": error.status}
    except Blocked as error:
        result = {"ok": False, "error": "network" if "network" in str(error).lower() else "blocked"}
    except Exception:
        result = {"ok": False, "error": "failed"}
    raw = json.dumps(result, allow_nan=False).encode()
    if len(raw) > MAX_OUTPUT:
        return 1
    sys.stdout.buffer.write(raw)
    return 0


if __name__ == "__main__":
    raise SystemExit(child_main())
