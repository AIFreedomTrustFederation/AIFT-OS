"""Offline, fail-closed staged update, preflight, activation and rollback.

This module controls a local release pointer. It does not contact the network,
start services, execute manifest commands, or hold production credentials. The
candidate source must already be a checked-out git worktree; the operator or
approved service manager performs the actual service restart and production
cutover. Health/test evidence is supplied as data, never executed, and is bound
by SHA-256 in the manifest. The module is deliberately conservative: it never
guesses a last-known-good release, never deletes a failed release, and marks an
emergency state instead of guessing when recovery is ambiguous.
"""
from __future__ import annotations

import contextlib
import errno
import functools
import hashlib
import json
import os
import shutil
import subprocess
import tempfile
import threading
import time
from pathlib import Path
from typing import Any, Mapping, Sequence

try:
    import fcntl
except ImportError:  # pragma: no cover - non-POSIX platforms fail closed
    fcntl = None  # type: ignore[assignment]

from .core import Blocked

SCHEMA = "aift.update-manifest/v1"
STATE_VERSION = 1
MAX_ATTEMPTS = 3
MAX_MANIFEST_BYTES = 65536
EXCLUDE_DIRS = {".git", "__pycache__", ".aift-maintenance", "node_modules", ".venv", "venv"}
EXCLUDE_SUFFIXES = {".pyc", ".pyo"}
REQUIRED_MANIFEST = {
    "schema", "kind", "repository", "base_commit", "candidate_commit", "candidate_tree",
    "source_digest", "dependency_digest", "dependencies", "health_evidence_sha256",
    "test_evidence_sha256", "rollback_to", "created", "expires",
}
ROLLBACK_KEYS = {"commit", "tree", "source_digest"}
HEX40 = frozenset("0123456789abcdef")
HEX64 = frozenset("0123456789abcdef")


class MaintenanceError(Blocked):
    """A controlled update/rollback operation is refused or cannot proceed safely."""


_TLS = threading.local()


def _depths(state: Path) -> dict[str, int]:
    depths = getattr(_TLS, "depths", None)
    if depths is None:
        depths = {}
        _TLS.depths = depths
    if getattr(_TLS, "lock_fds", None) is None:
        _TLS.lock_fds = {}
    return depths


def _reset_fork_state() -> None:
    """Reset transaction state in a child process after fork(2).

    A child must never inherit its parent's transaction ownership or lock
    descriptors. Clearing the reentrancy depth makes the child take the
    cross-process lock itself; closing inherited descriptors ensures a child
    cannot release or bypass a lock held by its parent.
    """
    lock_fds = getattr(_TLS, "lock_fds", None)
    if lock_fds:
        for fd in list(lock_fds.values()):
            try:
                os.close(fd)
            except OSError:
                pass
    _TLS.lock_fds = {}
    _TLS.depths = {}


if hasattr(os, "register_at_fork"):
    os.register_at_fork(after_in_child=_reset_fork_state)


@contextlib.contextmanager
def _state_transaction(state: Path, *, exclusive: bool = True,
                       allow_unlocked: bool = False):
    """Serialize state transitions across threads and processes for one state.

    The per-state thread-local reentrancy depth prevents the same thread from
    deadlocking on a nested transition (for example reconcile -> activate).
    The advisory file lock is held only for the outermost transaction and is
    released only there, so a crash window cannot leave a child holding a
    stale lock. The lock file is deliberately left in place; deleting it
    while a transition is running would defeat cross-process exclusion.

    The lock file is opened read-only when it exists and created with mode
    0600 when it does not. flock(2) does not require write access, so a
    read-only state directory remains readable. Any open/lock failure is
    reported as MaintenanceError, never as a raw OSError/PermissionError.

    When the state directory is read-only and no lock file exists, status()
    falls back to a best-effort unlocked read and reports
    ``"lock": "unavailable"``. No write operation can make that fallback:
    writers need to create and hold the lock.
    """
    key = str(state)
    depths = _depths(state)
    if depths.get(key, 0) > 0:
        yield
        return
    if fcntl is None:
        raise MaintenanceError("cross-process state locking requires fcntl/flock")

    lock_path = state / ".maintenance.lock"
    fd: int | None = None
    _TLS.lock_unlocked = False
    try:
        # O_RDONLY|O_CREAT creates the lock when absent and opens an
        # existing lock read-only, so writers never need write access to
        # the lock file or (for readers) to the state directory.
        fd = os.open(
            lock_path,
            os.O_RDONLY | os.O_CREAT | getattr(os, "O_CLOEXEC", 0),
            0o600,
        )
    except OSError as exc:
        if (allow_unlocked and not lock_path.exists()
                and exc.errno in (errno.EACCES, errno.EPERM, errno.EROFS)):
            # Read-only state directory with no lock file: no writer can
            # be active, so status may read without the lock.
            _TLS.lock_unlocked = True
            fd = None
        else:
            raise MaintenanceError(
                f"cannot open state lock {lock_path.name}: "
                f"{exc.strerror or exc}"
            ) from exc
    try:
        if fd is not None:
            try:
                fcntl.flock(
                    fd,
                    fcntl.LOCK_EX if exclusive else fcntl.LOCK_SH,
                )
            except OSError as exc:
                raise MaintenanceError(
                    f"cannot acquire state lock {lock_path.name}: "
                    f"{exc.strerror or exc}"
                ) from exc
            _TLS.lock_fds[key] = fd
        depths[key] = depths.get(key, 0) + 1
        try:
            yield
        finally:
            depths[key] -= 1
            if depths[key] == 0:
                depths.pop(key, None)
    finally:
        if fd is not None:
            _TLS.lock_fds.pop(key, None)
            try:
                fcntl.flock(fd, fcntl.LOCK_UN)
            except OSError:
                # Closing the descriptor below releases the lock if the
                # explicit unlock failed; the operation outcome is what
                # matters, not a secondary unlock error.
                pass
            os.close(fd)


def _state_locked(exclusive: bool = True, create: bool = True):
    def decorator(fn):
        @functools.wraps(fn)
        def wrapper(*args, **kwargs):
            state_arg = args[0] if args else kwargs.get("state_dir")
            if state_arg is None:
                raise TypeError(f"{fn.__name__} missing required argument: state_dir")
            state = Path(state_arg).resolve()
            if not state.exists():
                if not create:
                    raise MaintenanceError(f"state directory does not exist: {state}")
                state = _ensure_state(state)
            with _state_transaction(state, exclusive=exclusive):
                return fn(*args, **kwargs)
        return wrapper
    return decorator


def _canonical(value: Any) -> bytes:
    return json.dumps(value, sort_keys=True, separators=(",", ":"), ensure_ascii=False).encode()


def _sha(data: bytes) -> str:
    return hashlib.sha256(data).hexdigest()


def _sha_file(path: Path) -> str:
    h = hashlib.sha256()
    with path.open("rb") as fh:
        for chunk in iter(lambda: fh.read(1024 * 1024), b""):
            h.update(chunk)
    return h.hexdigest()


def _is_hex(value: Any, size: int) -> bool:
    return (isinstance(value, str) and len(value) == size
            and set(value) <= (HEX40 if size == 40 else HEX64))


def _atomic_write(path: Path, data: bytes) -> None:
    path.parent.mkdir(parents=True, exist_ok=True)
    fd, tmp = tempfile.mkstemp(prefix=f".{path.name}.", dir=path.parent)
    try:
        with os.fdopen(fd, "wb") as fh:
            fh.write(data)
            fh.flush()
            os.fsync(fh.fileno())
        os.replace(tmp, path)
        try:
            dir_fd = os.open(path.parent, os.O_RDONLY)
            try:
                os.fsync(dir_fd)
            finally:
                os.close(dir_fd)
        except OSError:
            pass
    except BaseException:
        try:
            os.unlink(tmp)
        except OSError:
            pass
        raise


def _read_json(path: Path) -> Any:
    try:
        return json.loads(path.read_text(encoding="utf-8"))
    except FileNotFoundError as exc:
        raise MaintenanceError(f"missing state file: {path.name}") from exc
    except (UnicodeError, ValueError) as exc:
        raise MaintenanceError(f"invalid state file: {path.name}") from exc


def _write_json(path: Path, value: Any) -> None:
    _atomic_write(path, _canonical(value) + b"\n")


def _now(value: float | None) -> float:
    return time.time() if value is None else float(value)


def source_digest(root: str | Path, exclude: str | Path | None = None) -> str:
    """Hash every regular file (path, mode, SHA-256) excluding VCS/cache dirs."""
    root_path = Path(root).resolve()
    if not root_path.is_dir():
        raise MaintenanceError("source root is not a directory")
    exclude_path = Path(exclude).resolve() if exclude is not None else None
    entries = []
    for path in sorted(root_path.rglob("*")):
        if not path.is_file() or path.is_symlink() or path.name == ".git":
            continue
        rel = path.relative_to(root_path)
        if any(part in EXCLUDE_DIRS for part in rel.parts):
            continue
        if exclude_path is not None and (path == exclude_path or exclude_path in path.parents):
            continue
        if path.suffix in EXCLUDE_SUFFIXES:
            continue
        entries.append(f"{rel.as_posix()}\0{path.stat().st_mode & 0o777}\0{_sha_file(path)}")
    return _sha("\n".join(entries).encode())


def dependency_digest(root: str | Path, dependencies: Sequence[str]) -> str:
    root_path = Path(root).resolve()
    entries = []
    for name in dependencies:
        if not isinstance(name, str) or not name or Path(name).is_absolute():
            raise MaintenanceError("invalid dependency path")
        path = root_path / name
        if path.is_symlink() or not path.is_file():
            raise MaintenanceError(f"missing dependency: {name}")
        entries.append(f"{name}\0{_sha_file(path)}")
    return _sha("\n".join(entries).encode())


def _validate_manifest(manifest: Any) -> dict:
    if not isinstance(manifest, dict) or set(manifest) != REQUIRED_MANIFEST:
        raise MaintenanceError("malformed update manifest schema")
    if manifest["schema"] != SCHEMA:
        raise MaintenanceError("unsupported update manifest schema")
    if manifest["kind"] not in ("baseline", "update"):
        raise MaintenanceError("invalid manifest kind")
    if not isinstance(manifest["repository"], str) or not manifest["repository"]:
        raise MaintenanceError("invalid repository")
    for key in ("base_commit", "candidate_commit", "candidate_tree"):
        if not _is_hex(manifest[key], 40):
            raise MaintenanceError(f"invalid {key}")
    for key in ("source_digest", "dependency_digest", "health_evidence_sha256", "test_evidence_sha256"):
        if not _is_hex(manifest[key], 64):
            raise MaintenanceError(f"invalid {key}")
    deps = manifest["dependencies"]
    if (not isinstance(deps, list) or not deps or any(not isinstance(d, str) or not d for d in deps)
            or len(set(deps)) != len(deps)):
        raise MaintenanceError("invalid dependencies")
    rollback = manifest["rollback_to"]
    if (not isinstance(rollback, dict) or set(rollback) != ROLLBACK_KEYS
            or not _is_hex(rollback["commit"], 40) or not _is_hex(rollback["tree"], 40)
            or not _is_hex(rollback["source_digest"], 64)):
        raise MaintenanceError("invalid rollback_to")
    if manifest["kind"] == "update" and rollback["commit"] == manifest["candidate_commit"]:
        raise MaintenanceError("update rollback target must differ from candidate")
    created, expires = manifest["created"], manifest["expires"]
    if (not isinstance(created, (int, float)) or isinstance(created, bool)
            or not isinstance(expires, (int, float)) or isinstance(expires, bool)
            or expires <= created or expires > created + 86400):
        raise MaintenanceError("invalid manifest validity window")
    snapshot = dict(manifest)
    snapshot["dependencies"] = list(deps)
    snapshot["rollback_to"] = dict(rollback)
    return snapshot


def _clean_git_env() -> dict[str, str]:
    env = {k: v for k, v in os.environ.items() if not k.startswith("GIT_")}
    env["GIT_OPTIONAL_LOCKS"] = "0"
    env["GIT_TERMINAL_PROMPT"] = "0"
    return env


def _git(source_root: Path, *args: str) -> str:
    try:
        return subprocess.run(["git", "--no-replace-objects", "-C", str(source_root), *args], check=True,
                             capture_output=True, text=True, timeout=10,
                             env=_clean_git_env()).stdout.strip()
    except (OSError, subprocess.SubprocessError) as exc:
        raise MaintenanceError("git verification unavailable") from exc


def _verify_git(source_root: Path, manifest: Mapping[str, Any]) -> dict:
    if not (source_root / ".git").exists():
        raise MaintenanceError("source root must be a git worktree with the candidate checked out")
    head = _git(source_root, "rev-parse", "HEAD")
    tree = _git(source_root, "rev-parse", "HEAD^{tree}")
    if head != manifest["candidate_commit"] or tree != manifest["candidate_tree"]:
        raise MaintenanceError("source HEAD does not match the manifest candidate commit/tree")
    return {"verified": True, "head": head, "tree": tree}


def _verify_source(source_root: Path, manifest: Mapping[str, Any]) -> dict:
    actual_source = source_digest(source_root)
    if actual_source != manifest["source_digest"]:
        raise MaintenanceError("source digest mismatch")
    actual_deps = dependency_digest(source_root, manifest["dependencies"])
    if actual_deps != manifest["dependency_digest"]:
        raise MaintenanceError("dependency digest mismatch")
    return {"source_digest": actual_source, "dependency_digest": actual_deps}


def _verify_evidence(evidence: Any, label: str, expected: str, manifest: Mapping[str, Any]) -> None:
    if (not isinstance(evidence, dict) or evidence.get("status") != "pass"
            or evidence.get("head") != manifest["candidate_commit"]
            or (evidence.get("tree") is not None and evidence["tree"] != manifest["candidate_tree"])):
        raise MaintenanceError(f"{label} evidence is not a passing candidate attestation")
    if _sha(_canonical(evidence)) != expected:
        raise MaintenanceError(f"{label} evidence digest mismatch")


def _verify_release(state_dir: Path, manifest: Mapping[str, Any]) -> None:
    release = state_dir / "releases" / manifest["candidate_commit"]
    if not release.is_dir():
        raise MaintenanceError("release directory is missing")
    actual = source_digest(release)
    if actual != manifest["source_digest"]:
        raise MaintenanceError("installed release source digest mismatch")
    actual_deps = dependency_digest(release, manifest["dependencies"])
    if actual_deps != manifest["dependency_digest"]:
        raise MaintenanceError("installed release dependency digest mismatch")


def _copy_release(state_dir: Path, manifest: Mapping[str, Any], source_root: Path) -> Path:
    release = state_dir / "releases" / manifest["candidate_commit"]
    if release.exists():
        _verify_release(state_dir, manifest)
        return release
    tmp = state_dir / "releases" / f".{manifest['candidate_commit']}.tmp"
    if tmp.exists():
        shutil.rmtree(tmp)
    ignore = shutil.ignore_patterns(
        ".git", "__pycache__", ".aift-maintenance", "node_modules", ".venv", "venv",
        "*.pyc", "*.pyo",
    )
    try:
        shutil.copytree(source_root, tmp, ignore=ignore)
        actual = source_digest(tmp)
        if actual != manifest["source_digest"]:
            raise MaintenanceError("installed release source digest mismatch")
        if dependency_digest(tmp, manifest["dependencies"]) != manifest["dependency_digest"]:
            raise MaintenanceError("installed release dependency digest mismatch")
        os.replace(tmp, release)
    except BaseException:
        shutil.rmtree(tmp, ignore_errors=True)
        raise
    return release


def _ensure_state(state_dir: str | Path) -> Path:
    state = Path(state_dir).resolve()
    state.mkdir(mode=0o700, parents=True, exist_ok=True)
    (state / "releases").mkdir(mode=0o700, exist_ok=True)
    return state


def _read_current(state_dir: Path) -> dict:
    current = _read_json(state_dir / "current.json")
    if not isinstance(current, dict) or current.get("state") != "active":
        raise MaintenanceError("no active current release")
    return current


@_state_locked()
def initialize(state_dir: str | Path, manifest: Mapping[str, Any], source_root: str | Path,
               now: float | None = None) -> dict:
    """Install the first known-good release and make it the active current."""
    state = _ensure_state(state_dir)
    manifest = _validate_manifest(manifest)
    if (state / "current.json").exists():
        raise MaintenanceError("state already initialized; use prepare for updates")
    root = Path(source_root).resolve()
    _verify_git(root, manifest)
    _verify_source(root, manifest)
    _copy_release(state, manifest, root)
    active = dict(manifest)
    active.update({"state": "active", "installed_at": _now(now),
                  "release": f"releases/{manifest['candidate_commit']}"})
    _write_json(state / "current.json", active)
    _write_json(state / "history.json", [dict(active)])
    return {"status": "initialized", "candidate_commit": manifest["candidate_commit"],
            "source_digest": manifest["source_digest"], "release": active["release"]}


@_state_locked()
def prepare(state_dir: str | Path, manifest: Mapping[str, Any], source_root: str | Path,
            now: float | None = None) -> dict:
    """Validate and stage a candidate release without switching the active pointer."""
    state = _ensure_state(state_dir)
    manifest = _validate_manifest(manifest)
    current = _read_current(state)
    rollback = manifest["rollback_to"]
    if (rollback["commit"] != current["candidate_commit"]
            or rollback["tree"] != current["candidate_tree"]
            or rollback["source_digest"] != current["source_digest"]):
        raise MaintenanceError("manifest rollback_to does not match the active release")
    staged_path = state / "staged.json"
    if staged_path.exists():
        existing = _read_json(staged_path)
        if isinstance(existing, dict) and existing.get("state") in ("rolled_back", "expired", "abandoned"):
            _remove_staged(state)
        else:
            raise MaintenanceError("an active staged update exists; run reconcile or use a new state directory")
    root = Path(source_root).resolve()
    _verify_git(root, manifest)
    _verify_source(root, manifest)
    release = _copy_release(state, manifest, root)
    staged = dict(manifest)
    staged.update({
        "state": "staged",
        "previous_commit": current["candidate_commit"],
        "previous_source_digest": current["source_digest"],
        "previous_release": current.get("release"),
        "attempts": 0,
        "release": f"releases/{manifest['candidate_commit']}",
        "installed_at": _now(now),
    })
    _write_json(state / "staged.json", staged)
    return {"status": "staged", "candidate_commit": manifest["candidate_commit"],
            "release": staged["release"], "previous_commit": current["candidate_commit"],
            "expires": manifest["expires"]}


@_state_locked(create=False)
def preflight(state_dir: str | Path, health: Mapping[str, Any], tests: Mapping[str, Any],
             now: float | None = None) -> dict:
    """Verify supplied health/test evidence and the staged release; do not switch."""
    state = Path(state_dir).resolve()
    staged = _read_json(state / "staged.json")
    if staged.get("state") not in ("staged", "preflight_ok"):
        raise MaintenanceError("staged update is not in a preflightable state")
    now_value = _now(now)
    if now_value >= staged["expires"]:
        raise MaintenanceError("staged update has expired")
    if int(staged.get("attempts", 0)) >= MAX_ATTEMPTS:
        raise MaintenanceError("staged update has exhausted bounded attempts")
    _verify_release(state, staged)
    _verify_evidence(health, "health", staged["health_evidence_sha256"], staged)
    _verify_evidence(tests, "test", staged["test_evidence_sha256"], staged)
    if staged["state"] == "staged":
        staged["state"] = "preflight_ok"
        staged["preflight_at"] = now_value
        _write_json(state / "staged.json", staged)
    return {"status": "preflight_ok", "candidate_commit": staged["candidate_commit"],
            "release": staged["release"], "expires": staged["expires"]}


@_state_locked()
def activate(state_dir: str | Path, now: float | None = None) -> dict:
    """Atomically move the active pointer to the preflighted candidate release."""
    state = Path(state_dir).resolve()
    staged = _read_json(state / "staged.json")
    current = _read_current(state)
    if staged.get("state") != "preflight_ok":
        raise MaintenanceError("staged update has not passed preflight")
    now_value = _now(now)
    if now_value >= staged["expires"]:
        raise MaintenanceError("staged update has expired")
    if int(staged.get("attempts", 0)) >= MAX_ATTEMPTS:
        raise MaintenanceError("staged update has exhausted bounded attempts")
    _verify_release(state, staged)
    previous = dict(current)
    _write_json(state / "previous.json", previous)
    active = dict(staged)
    active.update({
        "state": "active",
        "activated_at": now_value,
        "previous_commit": previous["candidate_commit"],
        "previous_source_digest": previous["source_digest"],
        "previous_release": previous.get("release"),
    })
    _write_json(state / "current.json", active)
    _write_json(state / "activation.json", {
        "from_commit": previous["candidate_commit"], "to_commit": staged["candidate_commit"],
        "at": now_value, "release": active["release"],
    })
    _record_history(state, active)
    _remove_staged(state)
    return {"status": "activated", "candidate_commit": active["candidate_commit"],
            "previous_commit": previous["candidate_commit"], "release": active["release"]}


def _remove_staged(state: Path) -> None:
    try:
        (state / "staged.json").unlink()
    except FileNotFoundError:
        pass


def _read_history(state: Path, current: dict) -> list[dict]:
    """Return the ordered active-release history, with the current last.

    A missing, empty, or legacy history is reconstructed from previous/current
    so the rollback chain still works for states created before the history
    file. When the history is ahead of current (a crash between the current
    and history writes), it is truncated at the last occurrence of current so
    rollback can never restore the release that was just rolled back from.
    """
    path = state / "history.json"
    if path.exists():
        history = _read_json(path)
        if isinstance(history, list):
            cleaned = [dict(item) for item in history
                       if isinstance(item, dict) and item.get("state") == "active"]
            if cleaned:
                try:
                    index = max(i for i, item in enumerate(cleaned)
                               if item.get("candidate_commit") == current.get("candidate_commit"))
                except ValueError:
                    index = -1
                if index >= 0:
                    cleaned = cleaned[:index + 1]
                    cleaned[-1] = dict(current)
                    return cleaned
                cleaned.append(dict(current))
                return cleaned
    previous_path = state / "previous.json"
    if previous_path.exists():
        try:
            previous = _read_json(previous_path)
        except MaintenanceError:
            previous = None
        if (isinstance(previous, dict) and previous.get("state") == "active"
                and previous.get("candidate_commit") != current.get("candidate_commit")):
            return [dict(previous), dict(current)]
    return [dict(current)]


def _record_history(state: Path, active: dict) -> None:
    history = _read_history(state, active)
    if history and history[-1].get("candidate_commit") == active.get("candidate_commit"):
        history[-1] = dict(active)
    else:
        history.append(dict(active))
    _write_json(state / "history.json", history)


@_state_locked(create=False)
def rollback(state_dir: str | Path, reason: str, now: float | None = None) -> dict:
    """Restore the earliest available earlier known-good release and preserve the failed release.

    The active-release history, not merely previous.json, defines the rollback
    chain. This is what allows a second rollback to reach the baseline instead
    of restoring the same release again.
    """
    state = Path(state_dir).resolve()
    current = _read_current(state)
    history = _read_history(state, current)
    try:
        index = max(i for i, item in enumerate(history)
                   if item.get("candidate_commit") == current.get("candidate_commit"))
    except ValueError:
        _write_json(state / "emergency.json", {
            "status": "emergency", "reason": "history_missing_current", "at": _now(now),
            "current_commit": current.get("candidate_commit"),
        })
        raise MaintenanceError("rollback history is missing the current release; manual recovery required")
    if index <= 0:
        _write_json(state / "emergency.json", {
            "status": "emergency", "reason": "no_rollback_target", "at": _now(now),
            "current_commit": current.get("candidate_commit"),
        })
        raise MaintenanceError("no earlier known-good release; manual recovery required")
    target = dict(history[index - 1])
    try:
        _verify_release(state, target)
    except MaintenanceError as exc:
        _write_json(state / "emergency.json", {
            "status": "emergency", "reason": "last_known_good_unavailable", "at": _now(now),
            "current_commit": current.get("candidate_commit"),
            "previous_commit": target.get("candidate_commit"), "error": str(exc),
        })
        raise
    restored = dict(target)
    restored.update({
        "state": "active",
        "rolled_back_from": current["candidate_commit"],
        "rollback_reason": reason,
        "rolled_back_at": _now(now),
        "previous_commit": history[index - 2].get("candidate_commit") if index >= 2 else None,
        "previous_source_digest": history[index - 2].get("source_digest") if index >= 2 else None,
    })
    new_history = history[:index]
    _write_json(state / "current.json", restored)
    _write_json(state / "history.json", new_history)
    if len(new_history) >= 2:
        _write_json(state / "previous.json", dict(new_history[-2]))
    else:
        try:
            (state / "previous.json").unlink()
        except FileNotFoundError:
            pass
    # The release directory is immutable evidence: mark failures outside it so
    # the installed source digest remains verifiable after a rollback.
    failed_dir = state / "failed"
    failed_dir.mkdir(exist_ok=True)
    _write_json(failed_dir / f"{current['candidate_commit']}.json", {
        "commit": current["candidate_commit"], "reason": reason, "at": _now(now),
    })
    _write_json(state / "rollback.json", {
        "restored_commit": restored["candidate_commit"], "failed_commit": current["candidate_commit"],
        "reason": reason, "at": _now(now), "history_depth": len(new_history),
    })
    staged_path = state / "staged.json"
    if staged_path.exists():
        staged = _read_json(staged_path)
        if isinstance(staged, dict) and staged.get("candidate_commit") == current["candidate_commit"]:
            _remove_staged(state)
    return {"status": "rolled_back", "restored_commit": restored["candidate_commit"],
            "failed_commit": current["candidate_commit"], "reason": reason}


@_state_locked(create=False)
def reconcile(state_dir: str | Path, now: float | None = None) -> dict:
    """Bound recovery for crashed/abandoned updates; never guess an unknown release."""
    state = Path(state_dir).resolve()
    staged_path = state / "staged.json"
    if not staged_path.exists():
        return {"status": "no_staged_update"}
    staged = _read_json(staged_path)
    current = _read_current(state)
    if staged.get("state") in ("rolled_back", "expired", "abandoned"):
        _remove_staged(state)
        return {"status": "no_activation", "state": staged["state"],
                "current_commit": current["candidate_commit"], "staged": "discarded"}
    # An "active" staged record is the crash window after current.json was
    # written but before history/staged finalization. Fall through so the
    # current==staged path can finalize it or roll it back if the release is
    # tampered. A mismatched active record falls through to the terminal path
    # below and is discarded.
    attempts = int(staged.get("attempts", 0)) + 1
    staged["attempts"] = attempts
    if attempts > MAX_ATTEMPTS:
        _write_json(state / "emergency.json", {
            "status": "emergency", "reason": "attempt_limit", "attempts": attempts,
            "at": _now(now), "current_commit": current["candidate_commit"],
            "candidate_commit": staged["candidate_commit"],
        })
        raise MaintenanceError("bounded recovery attempts exhausted; manual recovery required")
    if current["candidate_commit"] == staged["candidate_commit"]:
        try:
            _verify_release(state, staged)
            _verify_release(state, current)
        except MaintenanceError:
            return _rollback_locked(state, "reconcile: release digest mismatch", now, staged)
        active = dict(staged)
        active.update({
            "state": "active",
            "activated_at": current.get("activated_at", _now(now)),
            "previous_commit": current.get("previous_commit", staged.get("previous_commit")),
            "previous_source_digest": current.get("previous_source_digest", staged.get("previous_source_digest")),
            "previous_release": current.get("previous_release", staged.get("previous_release")),
        })
        _write_json(state / "current.json", active)
        _record_history(state, active)
        _remove_staged(state)
        return {"status": "reconciled_active", "candidate_commit": staged["candidate_commit"]}
    if staged.get("state") == "preflight_ok" and now_value(now) <= staged["expires"]:
        activate(state, now)
        return {"status": "activated_by_reconcile", "candidate_commit": staged["candidate_commit"]}
    staged["state"] = "expired" if now_value(now) >= staged["expires"] else "abandoned"
    _write_json(staged_path, staged)
    _remove_staged(state)
    return {"status": "no_activation", "state": staged["state"],
            "current_commit": current["candidate_commit"], "staged": "discarded"}


def now_value(value: float | None) -> float:
    return _now(value)


def _rollback_locked(state: Path, reason: str, now: float | None, staged: dict) -> dict:
    # Rollback owns staged finalization; do not recreate a cleared staged.json.
    result = rollback(state, reason, now)
    staged_path = state / "staged.json"
    if staged_path.exists():
        current_staged = _read_json(staged_path)
        if isinstance(current_staged, dict) and current_staged.get("candidate_commit") == staged.get("candidate_commit"):
            current_staged["state"] = "rolled_back"
            _write_json(staged_path, current_staged)
    return result


def status(state_dir: str | Path) -> dict:
    """Return the maintenance state without changing it.

    status takes a shared lock so it cannot observe a transition halfway
    through. It never requires write permission: an existing lock file is
    opened read-only. If the state directory is read-only and no lock file
    exists, it performs a best-effort unlocked read and reports
    ``"lock": "unavailable"``. Lock failures are reported as
    MaintenanceError, never as raw OSError/PermissionError.
    """
    state = Path(state_dir).resolve()
    if not state.exists():
        return {"state_dir": str(state)}
    with _state_transaction(state, exclusive=False, allow_unlocked=True):
        result: dict[str, Any] = {"state_dir": str(state)}
        for name in ("current.json", "previous.json", "staged.json", "emergency.json", "history.json"):
            path = state / name
            if path.exists():
                result[name] = _read_json(path)
    if getattr(_TLS, "lock_unlocked", False):
        _TLS.lock_unlocked = False
        result["lock"] = "unavailable"
    return result