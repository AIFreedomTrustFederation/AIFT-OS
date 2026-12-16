#!/usr/bin/env python3
"""Build a deterministic public branch/pull-request index from the census.

Branch heads are observed pointers, not permanent identities. PR bases/heads,
draft state, and titles are indexed without inventing merge, review, or check
evidence that the census does not contain.

Canonical repository/branch/PR IDs are collision-checked; readable IDs are kept
when unique and hash-suffixed only when safe-ID sanitization would collide.
Artifacts are written with temp-file, fsync, and rename publication.
"""

from __future__ import annotations

import argparse
import hashlib
import json
import os
import re
import tempfile
from pathlib import Path
from typing import Any


def slug(value: str) -> str:
    return re.sub(r"[^a-z0-9._-]+", "-", value.lower()).strip("-") or "unnamed"


def canonical_id(value: str) -> str:
    return hashlib.sha256(value.encode("utf-8")).hexdigest()


def repo_id(name: str, used: set[str]) -> str:
    base = f"federation:repo:{slug(name)}"
    if base not in used:
        used.add(base)
        return base
    alt = f"federation:repo:{slug(name)}-{canonical_id(name)[:16]}"
    if alt in used:
        raise ValueError(f"canonical repository identity collision: {name}")
    used.add(alt)
    return alt


def branch_id(repo: str, name: str, used: set[str]) -> str:
    base = f"federation:branch:{repo}:{slug(name)}"
    if base not in used:
        used.add(base)
        return base
    alt = f"federation:branch:{repo}:{slug(name)}-{canonical_id(repo + '\0' + name)[:16]}"
    if alt in used:
        raise ValueError(f"canonical branch identity collision: {repo}/{name}")
    used.add(alt)
    return alt


def pull_request_id(repo: str, number: int, used: set[str]) -> str:
    base = f"federation:pull-request:{repo}:{number}"
    if base not in used:
        used.add(base)
        return base
    alt = f"federation:pull-request:{repo}:{number}-{canonical_id(repo + '\0' + str(number))[:16]}"
    if alt in used:
        raise ValueError(f"canonical pull-request identity collision: {repo}/{number}")
    used.add(alt)
    return alt


def atomic_write(path: Path, text: str) -> None:
    path.parent.mkdir(parents=True, exist_ok=True)
    fd, temporary = tempfile.mkstemp(prefix=f".{path.name}.", suffix=".tmp", dir=path.parent)
    try:
        with os.fdopen(fd, "w", encoding="utf-8") as handle:
            handle.write(text)
            handle.flush()
            os.fsync(handle.fileno())
        os.replace(temporary, path)
        directory_fd = os.open(path.parent, os.O_RDONLY)
        try:
            os.fsync(directory_fd)
        finally:
            os.close(directory_fd)
    except BaseException:
        try:
            os.unlink(temporary)
        except OSError:
            pass
        raise


def build(census: dict[str, Any], generated_at: str) -> dict[str, Any]:
    branches: list[dict[str, Any]] = []
    pull_requests: list[dict[str, Any]] = []
    private_repositories = 0
    repository_ids: set[str] = set()
    branch_ids: set[str] = set()
    pull_request_ids: set[str] = set()

    for repo in sorted(census.get("repositories", []), key=lambda item: str(item["repository"]).lower()):
        if repo.get("visibility") != "public":
            private_repositories += 1
            continue
        repository = repo["repository"]
        repo_uid = repo_id(repository, repository_ids)
        branches_in_repo = repo.get("branches", [])
        pulls_in_repo = repo.get("pull_requests", [])
        branch_names = [str(branch["name"]) for branch in branches_in_repo]
        if len(branch_names) != len(set(branch_names)):
            raise ValueError(f"duplicate branch name in public repository {repository}")
        pull_numbers = [int(pull["number"]) for pull in pulls_in_repo]
        if len(pull_numbers) != len(set(pull_numbers)):
            raise ValueError(f"duplicate pull request number in public repository {repository}")
        branch_heads = {name: next(branch["head"] for branch in branches_in_repo if str(branch["name"]) == name) for name in branch_names}

        for branch in sorted(branches_in_repo, key=lambda item: str(item["name"]).lower()):
            name = str(branch["name"])
            branches.append({
                "id": branch_id(repository, name, branch_ids),
                "canonical_id": canonical_id(repository + "\0" + name + "\0" + str(branch["head"])),
                "repository": repository,
                "name": name,
                "head": branch["head"],
                "is_default": name == repo.get("default_branch"),
                "status": "observed",
                "identity_kind": "branch",
                "note": "Observed branch pointer; not a permanent identity.",
            })
        for pull in sorted(pulls_in_repo, key=lambda item: int(item["number"])):
            number = int(pull["number"])
            head_branch = str(pull.get("head", ""))
            head_head = branch_heads.get(head_branch)
            pull_requests.append({
                "id": pull_request_id(repository, number, pull_request_ids),
                "canonical_id": canonical_id(repository + "\0pull-request\0" + str(number)),
                "repository": repository,
                "number": number,
                "title": pull.get("title", ""),
                "base": pull.get("base"),
                "head_branch": head_branch,
                "head_head": head_head,
                "head_resolved": head_head is not None,
                "draft": bool(pull.get("draft", False)),
                "status": "observed",
                "merge_status": "not-in-census",
                "review_status": "not-in-census",
                "check_status": "not-in-census",
                "note": "PR relationship is indexed from the census; merge/review/check evidence is not asserted.",
            })

    branches.sort(key=lambda item: (item["repository"].lower(), item["name"].lower()))
    pull_requests.sort(key=lambda item: (item["repository"].lower(), item["number"]))
    return {
        "schema": "aift.hfs09-branch-pr-index/1",
        "generated_at": generated_at,
        "source": {"census": "tools/federation-index/census.json", "census_generated_at": census.get("generated_at")},
        "summary": {
            "public_repositories": sum(1 for repo in census.get("repositories", []) if repo.get("visibility") == "public"),
            "private_repositories_excluded": private_repositories,
            "branches": len(branches),
            "pull_requests": len(pull_requests),
            "pull_requests_with_resolved_head": sum(1 for pull in pull_requests if pull["head_resolved"]),
        },
        "branches": branches,
        "pull_requests": pull_requests,
        "non_claims": [
            "Branch heads are observed pointers, not permanent identities.",
            "Merge, review, and check evidence is not in the census and is not fabricated.",
            "Private repositories and private metadata are excluded.",
        ],
    }


def main() -> int:
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--census", type=Path, default=Path("tools/federation-index/census.json"))
    parser.add_argument("--out", type=Path, default=Path("registry/federation-branch-pr-index.json"))
    parser.add_argument("--generated-at", default=None)
    args = parser.parse_args()
    census = json.loads(args.census.read_text(encoding="utf-8"))
    generated_at = args.generated_at or census.get("generated_at") or "1970-01-01T00:00:00Z"
    index = build(census, generated_at)
    atomic_write(args.out, json.dumps(index, indent=2, sort_keys=True) + "\n")
    print(f"Wrote {args.out}: {index['summary']['branches']} branches / {index['summary']['pull_requests']} pull requests")
    return 0


if __name__ == "__main__":
    raise SystemExit(main())