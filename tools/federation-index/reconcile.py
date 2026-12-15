#!/usr/bin/env python3
"""Reconcile the HFS-09 repository census against the public Federation registry.

This is a read-only reconciliation tool: it compares exact census revisions with
the committed registry, reports missing/stale/private-redacted entries, and writes
a deterministic public audit artifact. It never promotes a repository to active,
commissioned, or deployed status.
"""

from __future__ import annotations

import argparse
import hashlib
import json
import pathlib
import sys
from typing import Any


def sha256_file(path: pathlib.Path) -> str:
    digest = hashlib.sha256()
    with path.open("rb") as handle:
        for chunk in iter(lambda: handle.read(1024 * 1024), b""):
            digest.update(chunk)
    return digest.hexdigest()


def load_json(path: pathlib.Path) -> Any:
    with path.open("r", encoding="utf-8") as handle:
        return json.load(handle)


def require(condition: bool, message: str) -> None:
    if not condition:
        raise ValueError(message)


def safe_id(value: str) -> str:
    cleaned = []
    for char in value.lower():
        cleaned.append(char if char.isalnum() or char in "-_." else "-")
    return "".join(cleaned).strip("-.") or "unnamed"


def validate_census(census: dict[str, Any]) -> list[dict[str, Any]]:
    require(isinstance(census, dict), "census must be an object")
    require(census.get("schema") == "aift.hfs09-census/1", "unsupported census schema")
    repositories = census.get("repositories")
    require(isinstance(repositories, list) and repositories, "census repositories must be a non-empty array")
    seen: set[str] = set()
    for entry in repositories:
        require(isinstance(entry, dict), "census entry must be an object")
        repository = entry.get("repository")
        visibility = entry.get("visibility")
        require(isinstance(repository, str) and repository, "census entry requires repository")
        require(visibility in {"public", "private"}, f"census entry {repository} requires public/private visibility")
        require(repository not in seen, f"duplicate census repository: {repository}")
        seen.add(repository)
        if visibility == "public":
            require(isinstance(entry.get("default_branch"), str) and entry["default_branch"], f"{repository} requires default_branch")
            require(isinstance(entry.get("head"), str) and len(entry["head"]) == 40, f"{repository} requires a 40-character head")
        else:
            require(entry.get("redacted") is True or entry.get("head") is None, f"{repository} must be redacted")
    return repositories


def validate_registry(registry: dict[str, Any]) -> list[dict[str, Any]]:
    require(isinstance(registry, dict), "registry must be an object")
    repositories = registry.get("repositories")
    require(isinstance(repositories, list) and repositories, "registry repositories must be a non-empty array")
    seen: set[str] = set()
    for entry in repositories:
        require(isinstance(entry, dict), "registry entry must be an object")
        name = entry.get("name")
        require(isinstance(name, str) and name, "registry entry requires name")
        require(name not in seen, f"duplicate registry repository: {name}")
        seen.add(name)
    return repositories


def build_reconciliation(
    census: dict[str, Any],
    registry: dict[str, Any],
    generated_at: str,
    census_sha256: str,
    registry_sha256: str,
) -> dict[str, Any]:
    repositories = validate_census(census)
    registry_entries = validate_registry(registry)
    public_registry = {entry["name"]: entry for entry in registry_entries if not entry.get("redacted")}
    private_registry = [entry for entry in registry_entries if entry.get("redacted")]
    public_census = [entry for entry in repositories if entry["visibility"] == "public"]
    private_census = [entry for entry in repositories if entry["visibility"] == "private"]

    entries: list[dict[str, Any]] = []
    public_current = public_stale = public_missing = 0
    public_observed_ahead = public_observed_ahead_of_accepted = public_revision_drift = 0
    public_branches = public_pull_requests = 0
    for entry in public_census:
        name = entry["repository"]
        registered = public_registry.get(name)
        if registered is None:
            status = "missing"
            classification = "missing-public-entry"
            next_action = "Inspect the manifest and add a public registry entry, or record an explicit exclusion."
            public_missing += 1
            registered_summary = None
            revision = None
        else:
            registry_head = registered.get("head")
            execution = registered.get("execution") or {}
            evidence_text = " ".join(str(item) for item in (execution.get("evidence") or [])).lower()
            accepted_head = None
            deployed_head = None
            if execution.get("status") == "executed" and ("merge" in evidence_text or "accepted" in evidence_text):
                accepted_head = registry_head
                recorded_role = "accepted-merged"
            elif execution.get("status") in {"deployed", "production", "commissioned"}:
                deployed_head = registry_head
                recorded_role = "deployed"
            elif execution.get("status") in {"classified", "blocked"}:
                recorded_role = "observed-snapshot"
            else:
                recorded_role = "unknown"

            if registry_head == entry["head"]:
                status = "present-current"
                classification = "existing-current"
                next_action = "No source/branch reconciliation action."
                public_current += 1
            elif accepted_head == registry_head:
                status = "observed-ahead-of-accepted"
                classification = "observed-revision-not-accepted"
                next_action = "Do not overwrite the accepted revision. Record the observed revision separately; reconcile acceptance only with independent evidence."
                public_observed_ahead_of_accepted += 1
            elif deployed_head == registry_head:
                status = "observed-ahead-of-deployed"
                classification = "observed-revision-not-deployed"
                next_action = "Do not overwrite the deployed revision. Record the observed revision separately and obtain deployment authorization."
                public_observed_ahead += 1
            elif accepted_head is not None and accepted_head != registry_head:
                status = "revision-drift"
                classification = "accepted-revision-not-recorded"
                next_action = "Inspect the accepted/deployed relationship before changing any registry head."
                public_revision_drift += 1
            else:
                status = "observed-ahead"
                classification = "observed-snapshot-behind"
                next_action = "Update the observed snapshot or retain it with an explicit authoritative-snapshot rationale; do not treat it as accepted or deployed."
                public_observed_ahead += 1
            registered_summary = {
                "head": registry_head,
                "head_role": recorded_role,
                "default_branch": registered.get("default_branch"),
                "manifest": registered.get("manifest"),
                "private": registered.get("private"),
            }
            revision = {
                "observed": entry["head"],
                "candidate": None,
                "accepted": accepted_head,
                "deployed": deployed_head,
                "recorded": registry_head,
                "recorded_role": recorded_role,
                "observed_ahead": entry["head"] != registry_head,
            }
        public_branches += len(entry.get("branches", []))
        public_pull_requests += len(entry.get("pull_requests", []))
        entries.append({
            "id": f"federation:repo:{safe_id(name)}",
            "repository": name,
            "visibility": "public",
            "census": {
                "default_branch": entry["default_branch"],
                "head": entry["head"],
                "branch_count": entry.get("branch_count"),
                "open_prs": entry.get("open_prs"),
                "branches": entry.get("branches", []),
                "pull_requests": entry.get("pull_requests", []),
                "archived": entry.get("archived", False),
            },
            "registry": registered_summary,
            "revision": revision,
            "status": status,
            "classification": classification,
            "nextAction": next_action,
        })

    private_matched = min(len(private_census), len(private_registry))
    private_unmatched = len(private_census) - private_matched
    for index, entry in enumerate(private_census, start=1):
        status = "redacted-matched" if index <= private_matched else "redacted-unmatched"
        entries.append({
            "id": f"federation:repo:redacted-{index}",
            "repository": entry["repository"],
            "visibility": "private",
            "census": {"redacted": True},
            "registry": {"redacted": index <= len(private_registry)},
            "status": status,
            "classification": "private-redacted" if status == "redacted-matched" else "private-unmatched",
            "nextAction": "Retain in authorized private evidence; do not publish names, heads, branches, or dependencies.",
        })

    entries.sort(key=lambda item: (item["visibility"] != "private", item["repository"]))
    summary = {
        "census": len(repositories),
        "public": len(public_census),
        "private": len(private_census),
        "registry": len(registry_entries),
        "public_registry": len(public_registry),
        "private_registry": len(private_registry),
        "public_current": public_current,
        "public_stale": public_stale,
        "public_observed_ahead": public_observed_ahead,
        "public_observed_ahead_of_accepted": public_observed_ahead_of_accepted,
        "public_revision_drift": public_revision_drift,
        "public_missing": public_missing,
        "public_branches": public_branches,
        "public_pull_requests": public_pull_requests,
        "private_matched": private_matched,
        "private_unmatched": private_unmatched,
    }
    return {
        "schemaVersion": "aift.federation-reconciliation/1",
        "generatedAt": generated_at,
        "source": {
            "ledger": "AIFT-OS issue #242",
            "censusSha256": census_sha256,
            "registrySha256": registry_sha256,
            "method": "authenticated metadata census compared with the committed public registry; private names/heads redacted",
        },
        "summary": summary,
        "entries": entries,
        "limitations": [
            "The census is access-scoped, not a complete source audit.",
            "A current source/branch match is not commissioning, deployment, or independent acceptance.",
            "Private repository details are retained only in authorized private evidence storage.",
            "Missing entries require an explicit manifest or exclusion decision; absence is not proof of nonexistence.",
        ],
    }


def write_json(path: pathlib.Path, value: dict[str, Any]) -> None:
    path.parent.mkdir(parents=True, exist_ok=True)
    path.write_text(json.dumps(value, indent=2, sort_keys=True) + "\n", encoding="utf-8")


def write_markdown(path: pathlib.Path, report: dict[str, Any]) -> None:
    path.parent.mkdir(parents=True, exist_ok=True)
    summary = report["summary"]
    lines = [
        "# HFS-09.1 Federation Source and Branch Reconciliation",
        "",
        f"Generated: `{report['generatedAt']}`",
        "",
        "This is a reconciliation of the authenticated census against the committed public registry.",
        "It does not claim commissioning, deployment, or independent acceptance.",
        "",
        "## Summary",
        "",
        f"- Census repositories: {summary['census']}",
        f"- Public / private census entries: {summary['public']} / {summary['private']}",
        f"- Registry entries: {summary['registry']} ({summary['public_registry']} public / {summary['private_registry']} redacted private)",
        f"- Public current: {summary['public_current']}",
        f"- Public stale: {summary['public_stale']}",
        f"- Public observed ahead: {summary['public_observed_ahead']}",
        f"- Public observed ahead of accepted: {summary['public_observed_ahead_of_accepted']}",
        f"- Public revision drift: {summary['public_revision_drift']}",
        f"- Public missing: {summary['public_missing']}",
        f"- Public branches / open PRs recorded: {summary['public_branches']} / {summary['public_pull_requests']}",
        f"- Private matched / unmatched: {summary['private_matched']} / {summary['private_unmatched']}",
        "",
        "## Entries",
        "",
        "| ID | Visibility | Census | Registry | Status | Next action |",
        "|---|---|---|---|---|---|",
    ]
    for entry in report["entries"]:
        census = entry["census"]
        census_text = "redacted" if entry["visibility"] == "private" else f"`{census['head'][:12]}` on `{census['default_branch']}`"
        registry = entry.get("registry") or {}
        registry_text = "redacted" if entry["visibility"] == "private" else f"`{str(registry.get('head', ''))[:12]}` / `{registry.get('manifest', '')}`"
        lines.append(
            f"| `{entry['id']}` | {entry['visibility']} | {census_text} | {registry_text} | {entry['status']} | {entry['nextAction']} |"
        )
    lines.extend([
        "",
        "## Limitations",
        "",
    ])
    lines.extend(f"- {item}" for item in report["limitations"])
    path.write_text("\n".join(lines) + "\n", encoding="utf-8")


def main(argv: list[str] | None = None) -> int:
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--census", type=pathlib.Path, required=True)
    parser.add_argument("--registry", type=pathlib.Path, required=True)
    parser.add_argument("--out", type=pathlib.Path, required=True)
    parser.add_argument("--report", type=pathlib.Path, required=True)
    parser.add_argument("--generated-at", required=True)
    args = parser.parse_args(argv)

    try:
        census = load_json(args.census)
        registry = load_json(args.registry)
        census_sha = sha256_file(args.census)
        registry_sha = sha256_file(args.registry)
        report = build_reconciliation(census, registry, args.generated_at, census_sha, registry_sha)
        write_json(args.out, report)
        write_markdown(args.report, report)
    except (OSError, ValueError, json.JSONDecodeError) as error:
        print(f"federation reconciliation failed: {error}", file=sys.stderr)
        return 1
    print(f"Wrote {args.out} and {args.report}")
    return 0


if __name__ == "__main__":
    raise SystemExit(main())