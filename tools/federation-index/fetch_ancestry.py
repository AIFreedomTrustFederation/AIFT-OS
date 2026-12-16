#!/usr/bin/env python3
"""Fetch GitHub compare ancestry for public registry/census revision pairs.

Output is a JSON object keyed by ``repository\\0registry-head\\0census-head``.
Only pairs with status ``ahead`` and ``behind_by == 0`` are treated as ancestry
verified by reconcile.py; behind/diverged pairs are preserved for classification
without being called stale. Any API error is a hard failure so a caller cannot
silently publish an unverified ahead/behind claim.
"""

from __future__ import annotations

import argparse
import json
import subprocess
import sys
from pathlib import Path
from typing import Any


def compare(repo: str, base: str, head: str) -> dict[str, Any]:
    result = subprocess.run(
        ["gh", "api", f"repos/{repo}/compare/{base}...{head}"],
        check=False,
        capture_output=True,
        text=True,
    )
    if result.returncode != 0:
        raise RuntimeError(f"gh api compare failed for {repo} {base}...{head}: {result.stderr.strip()}")
    data = json.loads(result.stdout)
    return {
        "status": data.get("status"),
        "ahead_by": data.get("ahead_by"),
        "behind_by": data.get("behind_by"),
        "total_commits": data.get("total_commits"),
    }


def main() -> int:
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--census", type=Path, required=True)
    parser.add_argument("--registry", type=Path, required=True)
    parser.add_argument("--out", type=Path, required=True)
    args = parser.parse_args()

    census = json.loads(args.census.read_text(encoding="utf-8"))["repositories"]
    registry = json.loads(args.registry.read_text(encoding="utf-8"))["repositories"]
    public_registry = {entry["name"]: entry for entry in registry if not entry.get("redacted")}
    output: dict[str, Any] = {}
    for entry in census:
        if entry.get("visibility") != "public":
            continue
        registered = public_registry.get(entry["repository"])
        if registered is None:
            continue
        base = str(registered.get("head", "")).lower()
        head = str(entry["head"]).lower()
        if base == head:
            continue
        repo = registered.get("full_name") or f"AIFreedomTrustFederation/{entry['repository']}"
        output[f"{entry['repository']}\x00{base}\x00{head}"] = compare(repo, base, head)
    args.out.parent.mkdir(parents=True, exist_ok=True)
    args.out.write_text(json.dumps(output, indent=2, sort_keys=True) + "\n", encoding="utf-8")
    print(f"Wrote {args.out}: {len(output)} ancestry pair(s)")
    return 0


if __name__ == "__main__":
    try:
        raise SystemExit(main())
    except (OSError, RuntimeError, json.JSONDecodeError) as error:
        print(f"ancestry fetch failed: {error}", file=sys.stderr)
        raise SystemExit(1)