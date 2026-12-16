#!/usr/bin/env python3
"""Build a deterministic public branch/pull-request index from the census.

Branch heads are observed pointers, not permanent identities. PR bases/heads,
draft state, and titles are indexed without inventing merge, review, or check
evidence that the census does not contain.
"""

from __future__ import annotations

import argparse
import json
import re
from pathlib import Path
from typing import Any


def slug(value: str) -> str:
    return re.sub(r"[^a-z0-9._-]+", "-", value.lower()).strip("-") or "unnamed"


def build(census: dict[str, Any], generated_at: str) -> dict[str, Any]:
    branches: list[dict[str, Any]] = []
    pull_requests: list[dict[str, Any]] = []
    private_repositories = 0

    for repo in sorted(census.get("repositories", []), key=lambda item: str(item["repository"]).lower()):
        if repo.get("visibility") != "public":
            private_repositories += 1
            continue
        repository = repo["repository"]
        repo_id = slug(repository)
        branch_heads = {str(branch["name"]): branch["head"] for branch in repo.get("branches", [])}
        for branch in sorted(repo.get("branches", []), key=lambda item: str(item["name"]).lower()):
            name = str(branch["name"])
            branches.append({
                "id": f"federation:branch:{repo_id}:{slug(name)}",
                "repository": repository,
                "name": name,
                "head": branch["head"],
                "is_default": name == repo.get("default_branch"),
                "status": "observed",
                "identity_kind": "branch",
                "note": "Observed branch pointer; not a permanent identity.",
            })
        for pull in sorted(repo.get("pull_requests", []), key=lambda item: int(item["number"])):
            number = int(pull["number"])
            head_branch = str(pull.get("head", ""))
            head_head = branch_heads.get(head_branch)
            pull_requests.append({
                "id": f"federation:pull-request:{repo_id}:{number}",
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
    args.out.parent.mkdir(parents=True, exist_ok=True)
    args.out.write_text(json.dumps(index, indent=2, sort_keys=True) + "\n", encoding="utf-8")
    print(f"Wrote {args.out}: {index['summary']['branches']} branches / {index['summary']['pull_requests']} pull requests")
    return 0


if __name__ == "__main__":
    raise SystemExit(main())