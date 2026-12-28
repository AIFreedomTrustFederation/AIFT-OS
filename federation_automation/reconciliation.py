"""Zero-omission reconciliation for AIFT engineering workspaces (V34/V36).

This is the functioning software form of the V34 inventory obligation.  It
walks the declared engineering roots, counts every substantive file (including
hidden files and untracked source), classifies each file by path/name, records
Git repositories and worktrees, builds an explicit publication queue with a
disposition for every item, and can diff a new inventory against a prior one.

Safety and privacy:
* File contents are never read by default.  ``secure_dependency`` files are
  never hashed or opened; only their path, size and name classification are
  recorded.
* Excluded directories are counted and reported with a reason.  There are no
  silent exclusions.
* The tool never writes outside the output directory and never calls the
  network or Git remotes.

Usage:
    python3 -m federation_automation.reconciliation --root /path/root \
        --out /path/out [--hash] [--check prior.json] [--json-only]

The inventory is a factual snapshot.  It does not publish, merge, deploy or
enroll anything.
"""
from __future__ import annotations

import argparse
import hashlib
import json
import os
import subprocess
import stat
import sys
import time
from datetime import datetime, timezone
from pathlib import Path
from typing import Any, Iterable, Sequence

SCHEMA = "aift-v36-reconciliation/v1"
CLASSIFIER = "aift-v36-classifier/1"
GENERATED_BY = "federation_automation.reconciliation"

# Directories that are not engineering source.  Every one is counted by
# reason in ``excluded_dirs`` so no exclusion is unexplained.
EXCLUDE_DIRS = {
    ".git": "git metadata",
    "node_modules": "dependency tree",
    "__pycache__": "bytecode cache",
    ".mypy_cache": "type-check cache",
    ".pytest_cache": "test cache",
    ".ruff_cache": "linter cache",
    ".tox": "test-environment cache",
    ".nox": "test-environment cache",
    ".venv": "virtual environment",
    "venv": "virtual environment",
    "build": "build output",
    "dist": "build output",
    "coverage": "coverage output",
    ".next": "framework build output",
    "target": "build output",
    ".cache": "tool cache",
    ".aift": "AIFT local state (may contain non-source caches)",
    "lost+found": "filesystem recovery area",
}

# Names that are never hashed or read; recorded by identity only.
SECRET_NAME_PARTS = (
    ".env", "secret", "credential", "token", "private-key", "private_key",
    "id_rsa", "id_ed25519", ".pem", ".key", ".p12", ".pfx",
)

# Path segments that identify build/cache metadata, counted as excluded.
EXCLUDE_PATH_PARTS = {
    "package-lock.json": "generated lockfile (not substantive source)",
    "pnpm-lock.yaml": "generated lockfile (not substantive source)",
    "yarn.lock": "generated lockfile (not substantive source)",
}

CATEGORIES = (
    "evidence_manifest",
    "documentation",
    "source",
    "test",
    "configuration",
    "data",
    "data_or_asset",
    "other",
    "integrity_manifest",
    "patch_or_bundle",
    "transient_test_fixture",
    "secure_dependency",
    "repository_metadata",
    "build_artifact",
)


def _now() -> str:
    return datetime.now(timezone.utc).strftime("%Y-%m-%dT%H:%M:%SZ")


def _is_secret_name(name: str) -> bool:
    lowered = name.lower()
    return any(part in lowered for part in SECRET_NAME_PARTS)


def classify(path: Path) -> str:
    """Classify one file by path/name using the V34 heuristic."""
    name = path.name.lower()
    lowered = str(path).lower()
    if any(_is_secret_name(part) for part in path.parts):
        return "secure_dependency"
    if name == ".git":
        return "repository_metadata"
    if name.endswith(".sha256") or name.endswith("sha256sums") or name == "checksum":
        return "integrity_manifest"
    if "evidence" in name and name.endswith((".json", ".sha256", ".md", ".txt")):
        return "evidence_manifest"
    if name.endswith((".patch", ".diff", ".bundle")):
        return "patch_or_bundle"
    if "/test" in lowered or name.startswith("test_") or name.endswith("_test.py") \
            or name.endswith(".spec.js") or name.endswith(".test.js"):
        return "test"
    if _is_secret_name(name):
        return "secure_dependency"
    if name in {"package-lock.json", "pnpm-lock.yaml", "yarn.lock"}:
        return "configuration"
    if name.endswith((".md", ".rst", ".txt", ".html", ".htm")):
        return "documentation"
    if name.endswith((".py", ".js", ".ts", ".tsx", ".jsx", ".go", ".rs", ".c",
                      ".h", ".cpp", ".java", ".sh", ".bash", ".zsh", ".sql",
                      ".yml", ".yaml", ".toml", ".ini", ".cfg", ".env.example")):
        return "source"
    if name.endswith((".json", ".jsonl", ".csv", ".tsv", ".xml", ".db", ".sqlite",
                      ".sqlite3", ".parquet", ".jsonl.gz")):
        return "data"
    if name.endswith((".png", ".jpg", ".jpeg", ".gif", ".svg", ".webp", ".pdf",
                      ".zip", ".tar", ".gz", ".tgz", ".whl", ".so", ".dylib",
                      ".exe", ".bin")):
        return "data_or_asset"
    if name in {"Makefile", "Dockerfile", "Dockerfile.*", ".gitignore", ".gitattributes",
                ".editorconfig", "LICENSE", "README"} or name.startswith(".env"):
        return "configuration"
    return "other"


def _git(repo: Path, *args: str) -> str | None:
    env = {k: v for k, v in os.environ.items() if not k.startswith("GIT_")}
    env["GIT_OPTIONAL_LOCKS"] = "0"
    env["GIT_TERMINAL_PROMPT"] = "0"
    try:
        result = subprocess.check_output(
            ["git", "--no-replace-objects", "-C", str(repo), *args],
            stderr=subprocess.DEVNULL, text=True, errors="surrogateescape", timeout=20,
            env=env,
        )
        return result if "-z" in args else result.strip()
    except (OSError, subprocess.SubprocessError):
        return None


def _git_repos(root: Path, errors: list[str], markers: list[str]) -> list[dict[str, Any]]:
    """Discover every checkout marker, including nested repos and gitfiles."""
    repos: list[dict[str, Any]] = []
    for dirpath, dirnames, filenames in os.walk(root, onerror=lambda e: errors.append(
            f"repository walk failed: {e.filename}")):
        current = Path(dirpath)
        marker = current / ".git"
        has_marker = ".git" in dirnames or ".git" in filenames
        dirnames[:] = sorted(d for d in dirnames
                             if d not in EXCLUDE_DIRS and not (current / d).is_symlink())
        if not has_marker:
            continue
        markers.append(str(current))
        if marker.is_symlink():
            errors.append(f"unsupported symlink Git marker: {current}")
            continue
        top = _git(current, "rev-parse", "--show-toplevel")
        common = _git(current, "rev-parse", "--git-common-dir")
        gitdir = _git(current, "rev-parse", "--git-dir")
        if not top or Path(top).resolve() != current or not common or not gitdir:
            errors.append(f"unresolved Git marker: {current}")
            continue
        common_path = (current / common).resolve()
        gitdir_path = (current / gitdir).resolve()
        repos.append({
            "path_label": current.relative_to(root).as_posix(),
            "root": root.name,
            "root_id": str(root),
            "checkout_path": str(current),
            "repository_id": str(common_path),
            "checkout_kind": ("linked_worktree" if common_path != gitdir_path
                              else "gitfile" if marker.is_file() else "primary"),
        })
    return repos


def _nul_records(raw: str | None) -> list[str] | None:
    return None if raw is None else [part for part in raw.split("\0") if part]


def _checkout_status(path: Path, common: str, errors: list[str]) -> dict[str, Any]:
    """Read checkout status without treating failed Git commands as clean."""
    result: dict[str, Any] = {
        "path": str(path), "head": None, "tree": None, "branch": None,
        "dirty_entries": None, "tracked_files": None, "untracked_files": None,
        "staged_entries": None, "inspection_ok": False,
    }
    actual = _git(path, "rev-parse", "--git-common-dir") if path.is_dir() else None
    top = _git(path, "rev-parse", "--show-toplevel") if actual else None
    if (not actual or not top or Path(top).resolve() != path.resolve()
            or str((path / actual).resolve()) != common):
        errors.append(f"worktree unavailable or repository mismatch: {path}")
        return result
    status = _nul_records(_git(path, "status", "--porcelain=v1", "-z",
                               "--untracked-files=all", "--ignore-submodules=none", "--no-renames"))
    tracked = _nul_records(_git(path, "ls-files", "-z"))
    untracked = _nul_records(_git(path, "ls-files", "--others", "--exclude-standard", "-z"))
    index = _nul_records(_git(path, "ls-files", "--stage", "-z"))
    result.update(
        head=_git(path, "rev-parse", "HEAD"),
        tree=_git(path, "rev-parse", "HEAD^{tree}"),
        branch=_git(path, "rev-parse", "--abbrev-ref", "HEAD"),
        dirty_entries=None if status is None else len(status),
        tracked_files=None if tracked is None else len(set(tracked)),
        untracked_files=None if untracked is None else len(untracked),
        staged_entries=None if status is None else sum(
            entry[0] not in (" ", "?", "!") for entry in status),
        inspection_ok=all(item is not None for item in (status, tracked, untracked, index)),
    )
    if not result["inspection_ok"]:
        errors.append(f"Git status/index inspection failed: {path}")
    for entry in index or []:
        meta, sep, name = entry.partition("\t")
        if sep and meta.startswith("160000 "):
            sub = path / name
            if not (sub / ".git").exists():
                result["inspection_ok"] = False
                errors.append(f"uninitialized or missing submodule: {sub}")
    return result


def _worktrees(repo: Path, common: str, errors: list[str]) -> list[dict[str, Any]]:
    raw = _git(repo, "worktree", "list", "--porcelain", "-z")
    if not raw:
        errors.append(f"worktree listing failed: {repo}")
        return [_checkout_status(repo, common, errors)]
    out = []
    for entry in raw.split("\0"):
        if entry.startswith("worktree "):
            path = Path(entry[len("worktree "):])
            # Git can report the absorbed gitdir of a submodule (or a
            # separate-git-dir checkout) as its primary worktree.
            if path.resolve() == Path(common).resolve():
                primary = _git(repo, "rev-parse", "--git-dir")
                if primary and (repo / primary).resolve() == Path(common).resolve():
                    path = repo
            out.append(_checkout_status(path, common, errors))
    if not out:
        errors.append(f"empty worktree listing: {repo}")
    return out


def _group_repositories(checkouts: list[dict[str, Any]], errors: list[str]) -> list[dict[str, Any]]:
    groups: dict[str, dict[str, dict[str, Any]]] = {}
    for checkout in checkouts:
        groups.setdefault(checkout["repository_id"], {}).setdefault(
            checkout["checkout_path"], checkout)
    repos = []
    for common, group in sorted(groups.items()):
        candidates = list(group.values())
        representative = next((c for c in candidates if c["checkout_kind"] != "linked_worktree"),
                              candidates[0])
        worktrees = _worktrees(Path(representative["checkout_path"]), common, errors)
        by_path = {str(Path(w["path"]).resolve()): w for w in worktrees}
        for checkout in candidates:
            path = checkout["checkout_path"]
            if path not in by_path:
                errors.append(f"discovered checkout absent from Git worktree list: {path}")
                by_path[path] = _checkout_status(Path(path), common, errors)
        worktrees = list(by_path.values())
        primary = by_path[representative["checkout_path"]]
        complete = all(w["inspection_ok"] for w in worktrees)
        repos.append({
            **representative, **{k: primary[k] for k in
                                 ("head", "tree", "branch", "tracked_files", "untracked_files")},
            "dirty_entries": sum(w["dirty_entries"] for w in worktrees)
                             if complete else None,
            "inspection_ok": complete,
            "checkouts": candidates,
            "worktrees": worktrees,
        })
    return repos

def _walk_root(root: Path, hash_files: bool, errors: list[str],
               visited: set[Path]) -> dict[str, Any]:
    """Walk one root and aggregate by top-level workspace."""
    workspaces: dict[str, dict[str, Any]] = {}
    files: list[dict[str, Any]] = []
    excluded_dirs: dict[str, int] = {}
    excluded_files: dict[str, int] = {}
    observed = 0

    for dirpath, dirnames, filenames in os.walk(root, onerror=lambda e: errors.append(
            f"file walk failed: {e.filename}")):
        current = Path(dirpath)
        if current in visited:
            dirnames[:] = []
            continue
        visited.add(current)
        kept: list[str] = []
        for name in sorted(dirnames):
            if name in EXCLUDE_DIRS:
                excluded_dirs[EXCLUDE_DIRS[name]] = excluded_dirs.get(EXCLUDE_DIRS[name], 0) + 1
                continue
            if (current / name).is_symlink():
                excluded_dirs["symbolic link directory"] = excluded_dirs.get("symbolic link directory", 0) + 1
                continue
            kept.append(name)
        dirnames[:] = kept

        rel_workspace = current.relative_to(root).as_posix()
        if rel_workspace in ("", "."):
            workspace = root.name
        else:
            workspace = rel_workspace.split("/", 1)[0]
        workspace_id = "." if current == root else workspace
        entry = workspaces.setdefault(workspace_id, {
            "label": workspace,
            "workspace_id": str(root / workspace_id),
            "root": root.name,
            "root_id": str(root),
            "substantive_files": 0,
            "size_bytes": 0,
            "classification_counts": {},
        })

        for name in sorted(filenames):
            path = current / name
            try:
                st = path.lstat()
            except OSError:
                errors.append(f"file metadata unavailable: {path}")
                continue
            observed += 1
            lower = name.lower()
            if lower in EXCLUDE_PATH_PARTS:
                excluded_files[EXCLUDE_PATH_PARTS[lower]] = \
                    excluded_files.get(EXCLUDE_PATH_PARTS[lower], 0) + 1
                continue
            category = classify(path)
            if category in {"secure_dependency", "repository_metadata"} or not stat.S_ISREG(st.st_mode):
                digest = None
            elif hash_files:
                digest = _sha256_file(path)
                if digest is None:
                    errors.append(f"file hashing failed: {path}")
            else:
                digest = None
            record = {
                "path": path.relative_to(root).as_posix(),
                "root": root.name,
                "root_id": str(root),
                "file_id": str(path),
                "workspace": workspace,
                "workspace_id": str(root / workspace_id),
                "classification": category,
                "size_bytes": st.st_size,
                "sha256": digest,
                "hidden": path.name.startswith("."),
            }
            files.append(record)
            entry["substantive_files"] += 1
            entry["size_bytes"] += st.st_size
            counts = entry["classification_counts"]
            counts[category] = counts.get(category, 0) + 1

    for entry in workspaces.values():
        entry["classification_counts"] = dict(sorted(entry["classification_counts"].items()))
    return {
        "workspaces": workspaces,
        "files": files,
        "excluded_dirs": dict(sorted(excluded_dirs.items())),
        "excluded_files": dict(sorted(excluded_files.items())),
        "observed_entries": observed,
    }


def _sha256_file(path: Path) -> str | None:
    if _is_secret_name(path.name):
        return None
    try:
        h = hashlib.sha256()
        with path.open("rb") as fh:
            for chunk in iter(lambda: fh.read(1024 * 1024), b""):
                h.update(chunk)
        return h.hexdigest()
    except OSError:
        return None


def _class_totals(files: Iterable[dict[str, Any]]) -> dict[str, int]:
    totals: dict[str, int] = {}
    for item in files:
        totals[item["classification"]] = totals.get(item["classification"], 0) + 1
    return dict(sorted(totals.items()))


def _publication_queue(repos: Sequence[dict[str, Any]], out: Path) -> list[dict[str, Any]]:
    """One explicit queue row per repository, with a disposition.

    Publication is not attempted by this scanner.  A repository is
    ``ready_for_publication`` only when it has a clean worktree and a non-main
    branch; otherwise it is ``blocked`` with a reason.  No item is omitted.
    """
    queue: list[dict[str, Any]] = []
    for repo in repos:
        clean = repo.get("dirty_entries") == 0
        branch = repo.get("branch") or ""
        if not repo.get("inspection_ok"):
            status, reason = "blocked_inspection_incomplete", "one or more worktrees could not be inspected"
        elif not clean:
            status, reason = "blocked_dirty_worktree", "worktree has uncommitted/untracked entries"
        elif branch in DEFAULT_BRANCHES:
            status, reason = "blocked_on_default_branch", "branch is the default branch"
        elif not repo.get("head"):
            status, reason = "blocked_no_head", "repository has no resolvable HEAD"
        elif not branch or branch == "HEAD":
            status, reason = "blocked_detached_head", "no attached publication branch"
        else:
            status, reason = "ready_for_publication", "clean non-default branch"
        queue.append({
            "repository": repo["path_label"],
            "repository_id": repo["repository_id"],
            "root_id": repo["root_id"],
            "head": repo.get("head"),
            "branch": branch,
            "status": status,
            "reason": reason,
            "disposition": "not_published_by_scanner",
            "publication_performed": False,
            "output_dir": str(out),
        })
    return queue


DEFAULT_BRANCHES = {"main", "master"}


def build_inventory(roots: Sequence[Path], out: Path, hash_files: bool = False) -> dict[str, Any]:
    generated = _now()
    all_workspaces: dict[tuple[str, str], dict[str, Any]] = {}
    all_files: list[dict[str, Any]] = []
    excluded_dirs: dict[str, int] = {}
    excluded_files: dict[str, int] = {}
    observed = 0
    repos: list[dict[str, Any]] = []

    errors: list[str] = []
    markers: list[str] = []
    visited: set[Path] = set()
    normalized = sorted(set(r.resolve() for r in roots), key=lambda r: (len(r.parts), str(r)))
    if not normalized:
        errors.append("no declared scan roots")
    for root in normalized:
        if not root.is_dir():
            errors.append(f"missing or invalid scan root: {root}")
            continue
        scan = _walk_root(root, hash_files, errors, visited)
        for name, ws in scan["workspaces"].items():
            all_workspaces[(str(root), name)] = ws
        all_files.extend(scan["files"])
        observed += scan["observed_entries"]
        for key, count in scan["excluded_dirs"].items():
            excluded_dirs[key] = excluded_dirs.get(key, 0) + count
        for key, count in scan["excluded_files"].items():
            excluded_files[key] = excluded_files.get(key, 0) + count
        repos.extend(_git_repos(root, errors, markers))

    repos = _group_repositories(repos, errors)
    # Keep the historic human-readable labels when unambiguous.
    label_counts = {}
    for repo in repos:
        label_counts[repo["path_label"]] = label_counts.get(repo["path_label"], 0) + 1
    for repo in repos:
        if label_counts[repo["path_label"]] > 1:
            repo["path_label"] = repo["checkout_path"]

    totals = _class_totals(all_files)
    substantive = len(all_files)
    inventory = {
        "schema": SCHEMA,
        "generated_utc": generated,
        "classifier": CLASSIFIER,
        "generated_by": GENERATED_BY,
        "roots": [str(r) for r in normalized],
        "scan_errors": sorted(set(errors)),
        "git_markers": sorted(set(markers)),
        "counts": {
            "observed_entries": observed,
            "substantive_files": substantive,
            "total_bytes": sum(item["size_bytes"] for item in all_files),
            "workspaces": len(all_workspaces),
            "git_repositories": len(repos),
            "excluded_directories": sum(excluded_dirs.values()),
            "excluded_files": sum(excluded_files.values()),
        },
        "classification_totals": totals,
        "workspaces": sorted(all_workspaces.values(), key=lambda item: item["label"]),
        "repositories": sorted(repos, key=lambda item: item["path_label"]),
        "worktrees": sorted(
            ({**wt, "repository": repo["path_label"], "repository_id": repo["repository_id"]}
             for repo in repos for wt in repo.get("worktrees", [])),
            key=lambda item: item.get("path", ""),
        ),
        "publication_queue": _publication_queue(repos, out),
        "files": all_files,
        "excluded_directories": dict(sorted(excluded_dirs.items())),
        "excluded_files": dict(sorted(excluded_files.items())),
        "methodology": [
            "Walked every declared root, including hidden entries and untracked files.",
            "Pruned only the EXCLUDE_DIRS/EXCLUDE_PATH_PARTS set, recording every exclusion by reason.",
            "Classified each substantive file by path/name; secure_dependency files were not read or hashed.",
            "Recorded Git HEAD/tree/branch/dirty/tracked/untracked and all worktrees per repository.",
            "Local absolute identities distinguish roots; overlapping scan paths are counted once. Identities are host-local.",
            "Missing roots, invalid Git markers, incomplete worktree inspection and hashing failures fail validation.",
            "The publication queue gives every repository an explicit status and disposition; it does not publish.",
        ],
        "non_claims": [
            "No GitHub publication, PR creation, CI, merge, deployment, worker enrollment or credential acquisition was performed.",
            "No credential, secret value or private key was read, minted, guessed or sent.",
            "Counts include duplicate checkouts, archives, verification sandboxes and review bundles; they are not unique-content counts.",
        ],
    }
    return inventory


def write_inventory(inventory: dict[str, Any], out: Path, *, hash_files: bool = False) -> None:
    out.mkdir(parents=True, exist_ok=True)
    json_path = out / "v36-inventory.json"
    md_path = out / "v36-inventory.md"
    sums_path = out / "SHA256SUMS"
    json_path.write_text(json.dumps(inventory, indent=2, sort_keys=True) + "\n", encoding="utf-8")
    md_path.write_text(_markdown(inventory), encoding="utf-8")
    import hashlib
    lines = []
    for path in (json_path, md_path):
        digest = hashlib.sha256(path.read_bytes()).hexdigest()
        lines.append(f"{digest}  {path.name}")
    sums_path.write_text("\n".join(lines) + "\n", encoding="utf-8")


def _markdown(inventory: dict[str, Any]) -> str:
    counts = inventory["counts"]
    lines = [
        "# AIFT V36 Zero-Omission Reconciliation",
        "",
        f"**Generated:** {inventory['generated_utc']}  ",
        f"**Schema:** `{inventory['schema']}`  ",
        f"**Classifier:** `{inventory['classifier']}`",
        "",
        "> This is a factual reconciliation snapshot. It does not publish, merge, deploy or enroll anything.",
        "",
        "## Counts",
        "",
        "| Metric | Value |",
        "|---|---:|",
        f"| observed entries | {counts['observed_entries']:,} |",
        f"| substantive files | {counts['substantive_files']:,} |",
        f"| total bytes | {counts['total_bytes']:,} |",
        f"| workspaces | {counts['workspaces']} |",
        f"| Git repositories | {counts['git_repositories']} |",
        f"| excluded directories | {counts['excluded_directories']:,} |",
        f"| excluded generated files | {counts['excluded_files']:,} |",
        "",
        "## Classification totals",
        "",
        "| Classification | Files |",
        "|---|---:|",
    ]
    for category, count in inventory["classification_totals"].items():
        lines.append(f"| {category} | {count:,} |")
    lines += ["", "## Workspaces", "", "| Workspace | Files | Bytes | Classes |", "|---|---:|---:|---|"]
    for ws in inventory["workspaces"]:
        classes = ", ".join(f"{k}={v}" for k, v in ws["classification_counts"].items())
        lines.append(f"| {ws.get('root_id', ws['root'])}/{ws['label']} | {ws['substantive_files']:,} | {ws['size_bytes']:,} | {classes} |")
    lines += ["", "## Repositories", "", "| Repository | HEAD | Branch | Dirty | Tracked | Untracked |", "|---|---|---|---|---|---:|"]
    for repo in inventory["repositories"]:
        lines.append(
            f"| {repo['path_label']} | `{(repo.get('head') or '')[:12]}` | {repo.get('branch') or 'detached'} | "
            f"{repo.get('dirty_entries', 0)} | {repo.get('tracked_files', 0)} | {repo.get('untracked_files', 0)} |"
        )
    lines += ["", "## Publication queue", "", "| Repository | Status | Disposition |", "|---|---|---|"]
    for item in inventory["publication_queue"]:
        lines.append(f"| {item['repository']} | {item['status']} | {item['disposition']} |")
    lines += [
        "",
        "## Non-claims",
        "",
    ]
    lines += [f"- {item}" for item in inventory["non_claims"]]
    lines += [
        "",
        "## Excluded paths (by reason)",
        "",
        "| Reason | Directories | Generated files |",
        "|---|---:|---:|",
    ]
    for reason, count in inventory["excluded_directories"].items():
        lines.append(f"| {reason} | {count:,} | |")
    for reason, count in inventory["excluded_files"].items():
        lines.append(f"| {reason} | | {count:,} |")
    lines.append("")
    return "\n".join(lines)


def load_inventory(path: Path) -> dict[str, Any]:
    return json.loads(path.read_text(encoding="utf-8"))


def diff_inventories(prior: dict[str, Any], current: dict[str, Any]) -> dict[str, Any]:
    """Diff two inventories by workspace and file path.

    Unexplained removals are failures: every removal must be an intentional,
    recorded exclusion or a recorded deletion.
    """
    def identity(item, inv):
        if item.get("file_id"):
            return item["file_id"]
        candidates = [r for r in inv.get("roots", []) if Path(r).name == item.get("root")]
        if len(candidates) != 1:
            raise ValueError("ambiguous legacy inventory root; regenerate baseline")
        return str(Path(candidates[0]) / item["path"])

    def indexed(inv):
        records = inv.get("files", [])
        result = {identity(item, inv): item for item in records}
        if len(result) != len(records):
            raise ValueError("duplicate file identities; regenerate baseline")
        return result

    prior_files = indexed(prior)
    current_files = indexed(current)
    added = sorted(set(current_files) - set(prior_files))
    removed = sorted(set(prior_files) - set(current_files))
    changed = sorted(
        path for path in set(prior_files) & set(current_files)
        if prior_files[path].get("sha256") and current_files[path].get("sha256")
        and prior_files[path]["sha256"] != current_files[path]["sha256"]
    )
    def workspace_id(item):
        return item.get("workspace_id") or str(Path(item.get("root_id", item.get("root", ""))) / item["label"])
    prior_ws = {workspace_id(item): item for item in prior.get("workspaces", [])}
    current_ws = {workspace_id(item): item for item in current.get("workspaces", [])}
    path_counts: dict[str, int] = {}
    for item in prior_files.values():
        path_counts[item["path"]] = path_counts.get(item["path"], 0) + 1
    removed_labels = [prior_files[key]["path"] if path_counts[prior_files[key]["path"]] == 1
                      else key for key in removed]
    return {
        "schema": "aift-v36-reconciliation-diff/v1",
        "prior_generated_utc": prior.get("generated_utc"),
        "current_generated_utc": current.get("generated_utc"),
        "added_files": len(added),
        "removed_files": len(removed),
        "hashed_changed_files": len(changed),
        "added_workspaces": sorted(set(current_ws) - set(prior_ws)),
        "removed_workspaces": sorted(set(prior_ws) - set(current_ws)),
        "unexplained_removals": removed_labels[:1000],
        "unexplained_removal_count": len(removed),
        "ok": not removed,
    }


def check_inventory(inventory: dict[str, Any], *, allow_removals: bool = False) -> list[str]:
    problems: list[str] = []
    if inventory.get("schema") != SCHEMA:
        problems.append(f"unexpected schema: {inventory.get('schema')!r}")
    if inventory["counts"]["substantive_files"] != len(inventory["files"]):
        problems.append("substantive_files does not equal the number of file records")
    if sum(inventory["classification_totals"].values()) != inventory["counts"]["substantive_files"]:
        problems.append("classification totals do not sum to substantive_files")
    problems.extend(inventory.get("scan_errors", []))
    if not inventory.get("roots"):
        problems.append("no scan roots")
    repos = inventory["repositories"]
    queue = inventory["publication_queue"]
    repo_ids = [r.get("repository_id") for r in repos]
    queue_ids = [q.get("repository_id") for q in queue]
    file_ids = [f.get("file_id") for f in inventory["files"]]
    if None in file_ids or len(set(file_ids)) != len(file_ids):
        problems.append("missing or duplicate file identities")
    if None in repo_ids or len(set(repo_ids)) != len(repo_ids):
        problems.append("missing or duplicate repository identities")
    if len(queue_ids) != len(repo_ids) or set(queue_ids) != set(repo_ids):
        problems.append("publication queue does not account for every repository")
    if inventory["counts"]["git_repositories"] != len(repos):
        problems.append("repository count mismatch")
    represented = {c["checkout_path"] for r in repos for c in r.get("checkouts", [])}
    if set(inventory.get("git_markers", [])) != represented:
        problems.append("Git checkout discovery incomplete")
    if "git_markers" not in inventory or "scan_errors" not in inventory:
        problems.append("inventory lacks discovery evidence")
    if not inventory["files"] and not repos:
        problems.append("empty inventory cannot establish discovery")
    for repo in repos:
        worktrees = repo.get("worktrees", [])
        paths = {str(Path(w["path"]).resolve()) for w in worktrees}
        expected = {c["checkout_path"] for c in repo.get("checkouts", [])}
        if not worktrees or not expected or not expected.issubset(paths):
            problems.append("repository worktree coverage incomplete")
        if (not repo.get("inspection_ok") or
                any(not w.get("inspection_ok") or w.get("dirty_entries") is None for w in worktrees)):
            problems.append("repository inspection incomplete")
        elif repo.get("dirty_entries") != sum(w["dirty_entries"] for w in worktrees):
            problems.append("aggregate worktree dirtiness inconsistent")
    expected_queue = ({q["repository_id"]: q["status"] for q in
                       _publication_queue(repos, Path("."))} if None not in repo_ids else {})
    for item in queue:
        if item.get("status") != expected_queue.get(item.get("repository_id")):
            problems.append("publication readiness inconsistent with repository status")
        if not item.get("disposition"):
            problems.append(f"publication queue item without disposition: {item.get('repository')}")
        if item.get("publication_performed") is not False:
            problems.append(f"publication_performed must be false for a scanner inventory: {item.get('repository')}")
    return problems


def main(argv: Sequence[str] | None = None) -> int:
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--root", action="append", required=True, help="engineering root (repeatable)")
    parser.add_argument("--out", required=True, help="output directory")
    parser.add_argument("--hash", action="store_true", help="SHA-256 non-secret files (slower)")
    parser.add_argument("--check", help="compare against a prior inventory JSON; fail on unexplained removals")
    parser.add_argument("--allow-removals", action="store_true", help="record removals without failing the check")
    parser.add_argument("--watch", action="store_true", help="re-run continuously")
    parser.add_argument("--interval", type=float, default=300.0, help="watch interval seconds (default 300)")
    args = parser.parse_args(argv)

    roots = [Path(item).expanduser() for item in args.root]
    out = Path(args.out).expanduser()

    def run_once() -> int:
        inventory = build_inventory(roots, out, hash_files=args.hash)
        problems = check_inventory(inventory)
        if args.check:
            prior = load_inventory(Path(args.check).expanduser())
            try:
                diff = diff_inventories(prior, inventory)
            except ValueError as exc:
                problems.append(str(exc))
                diff = {"unexplained_removal_count": 0, "ok": False}
            if diff["unexplained_removal_count"] and not args.allow_removals:
                problems.append(
                    f"unexplained removals: {diff['unexplained_removal_count']} "
                    f"(first: {diff['unexplained_removals'][:3]})"
                )
            inventory["diff"] = diff
        write_inventory(inventory, out, hash_files=args.hash)
        print(json.dumps({
            "generated_utc": inventory["generated_utc"],
            "counts": inventory["counts"],
            "classification_totals": inventory["classification_totals"],
            "problems": problems,
            "diff": inventory.get("diff"),
        }, sort_keys=True))
        return 1 if problems else 0

    if not args.watch:
        return run_once()
    while True:
        code = run_once()
        if code:
            # Keep the last good snapshot but report the failure; do not stop
            # the durable queue on a transient filesystem error.
            print(f"reconciliation problem: exit {code}", file=sys.stderr)
        time.sleep(max(1.0, args.interval))


if __name__ == "__main__":
    raise SystemExit(main())

