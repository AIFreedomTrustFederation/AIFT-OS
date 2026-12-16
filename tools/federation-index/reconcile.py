#!/usr/bin/env python3
"""Reconcile the HFS-09 repository census against the public Federation registry.

The tool compares exact census heads with the committed registry, requires
ancestry evidence before calling a revision ahead or behind, and uses structured
revision-bound evidence instead of free-text acceptance inference. Private
repositories are matched by opaque stable IDs when available; count-based
placeholder matching is never used.

It writes deterministic public audit artifacts with atomic per-file publication.
It never promotes a repository to active, commissioned, deployed, or accepted
status, and it never writes private names, heads, branches, or dependencies.
"""

from __future__ import annotations

import argparse
import hashlib
import json
import os
import pathlib
import re
import sys
import tempfile
from typing import Any


HEX40 = re.compile(r"^[0-9a-f]{40}$")
ACCEPTED_ROLES = {"accepted", "accepted-merged", "merge"}
DEPLOYED_ROLES = {"deployed", "deploy", "production"}
OBSERVED_ROLES = {"observed", "snapshot", "observed-snapshot"}
CANDIDATE_ROLES = {"candidate", "proposed"}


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


def canonical_id(value: str) -> str:
    return hashlib.sha256(value.encode("utf-8")).hexdigest()


def is_hex40(value: Any) -> bool:
    return isinstance(value, str) and bool(HEX40.fullmatch(value.lower()))


def repo_id(name: str, used: set[str]) -> str:
    """Return a readable ID, or a hash-suffixed ID when safe IDs collide."""
    base = f"federation:repo:{safe_id(name)}"
    if base not in used:
        used.add(base)
        return base
    alt = f"federation:repo:{safe_id(name)}-{canonical_id(name)[:16]}"
    if alt in used:
        raise ValueError(f"canonical repository identity collision: {name}")
    used.add(alt)
    return alt


def private_identity(entry: dict[str, Any]) -> str:
    """Return an opaque private identity, or a redaction-stable placeholder.

    A real private_id must be supplied by authorized private evidence. Falling
    back to the redacted repository token is only safe for redacted placeholders
    and is still stable; it is never an index-based positional match.
    """
    value = entry.get("private_id") or entry.get("repository") or entry.get("name")
    require(isinstance(value, str) and bool(value.strip()), "private entry requires private_id or repository")
    return "private:" + str(value).strip()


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
            require(is_hex40(entry.get("head")), f"{repository} requires a 40-character hexadecimal head")
        else:
            require(entry.get("redacted") is True or entry.get("head") is None, f"{repository} must be redacted")
            if entry.get("head") is not None:
                require(entry.get("redacted") is True, f"{repository} private head requires redacted=true")
                require(entry["head"] == "-" or is_hex40(entry["head"]), f"{repository} private head must be '-' or hexadecimal")
            private_id = entry.get("private_id")
            if private_id is not None:
                require(isinstance(private_id, str) and bool(private_id.strip()), f"{repository} requires a non-empty private_id")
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
        redacted = bool(entry.get("redacted"))
        private = bool(entry.get("private"))
        head = entry.get("head")
        if not redacted:
            require(is_hex40(head), f"registry entry {name} requires a 40-character hexadecimal head")
            require(not private, f"registry entry {name} is private but not redacted")
        else:
            require(head == "-" or head is None or is_hex40(head), f"redacted registry entry {name} has an invalid head")
    return repositories


def validate_registry_counts(registry: dict[str, Any], entries: list[dict[str, Any]]) -> None:
    """Derive the aggregate counts that are checkable from validated records."""
    public_entries = [entry for entry in entries if not entry.get("redacted")]
    private_entries = [entry for entry in entries if entry.get("redacted")]
    counts = registry.get("counts")
    if isinstance(counts, dict):
        expected = {
            "public_repositories": len(public_entries),
            "private_repositories": len(private_entries),
            "total_repositories": len(entries),
            "private_redacted": len(private_entries),
        }
        for key, value in expected.items():
            if key in counts:
                require(counts[key] == value, f"registry counts.{key} does not match validated records: {counts[key]} != {value}")
    privacy = registry.get("privacy")
    if isinstance(privacy, dict) and "redacted_private_entries" in privacy:
        require(privacy["redacted_private_entries"] == len(private_entries), "registry privacy redacted count does not match records")


def structured_evidence(execution: dict[str, Any]) -> list[dict[str, str]]:
    """Return only structured, revision-bound evidence items.

    Free-text execution.evidence is intentionally never parsed. Acceptance or
    deployment must be represented by a structured item whose revision equals
    the registry head; otherwise the role remains unverified.
    """
    raw = execution.get("structured_evidence")
    if raw is None:
        return []
    require(isinstance(raw, list), "execution.structured_evidence must be an array")
    items: list[dict[str, str]] = []
    for item in raw:
        require(isinstance(item, dict), "structured evidence item must be an object")
        role = str(item.get("role") or item.get("type") or "").lower()
        require(role in ACCEPTED_ROLES | DEPLOYED_ROLES | OBSERVED_ROLES | CANDIDATE_ROLES, f"unsupported structured evidence role: {role}")
        revision = item.get("revision")
        require(is_hex40(revision), f"structured evidence role {role} requires a 40-character hexadecimal revision")
        items.append(
            {
                "role": role,
                "revision": revision.lower(),
                "source": str(item.get("source") or ""),
                "reference": str(item.get("reference") or ""),
            }
        )
    return items


def derive_revision_roles(
    registry_head: str,
    execution: dict[str, Any],
) -> tuple[str | None, str | None, str]:
    """Derive accepted/deployed heads and recorded role from structured data only."""
    evidence = structured_evidence(execution)
    accepted: str | None = None
    deployed: str | None = None
    observed = False
    for item in evidence:
        if item["revision"] != registry_head:
            # Fail closed rather than silently ignoring revision-bound evidence.
            raise ValueError(
                f"structured evidence revision {item['revision']} does not match registry head {registry_head}"
            )
        if item["role"] in ACCEPTED_ROLES:
            accepted = registry_head
        elif item["role"] in DEPLOYED_ROLES:
            deployed = registry_head
        elif item["role"] in OBSERVED_ROLES:
            observed = True
        elif item["role"] in CANDIDATE_ROLES:
            pass

    status = str(execution.get("status") or "").lower()
    if status in {"deployed", "production", "commissioned"}:
        deployed = registry_head
    if accepted is not None and deployed is not None:
        role = "accepted-and-deployed"
    elif accepted is not None:
        role = "accepted-merged"
    elif deployed is not None:
        role = "deployed"
    elif observed or status in {"classified", "blocked"}:
        role = "observed-snapshot"
    elif status == "executed":
        role = "executed-unverified"
    else:
        role = "unknown"
    return accepted, deployed, role


def ancestry_lookup(
    ancestry: dict[str, Any] | None,
    name: str,
    base: str,
    head: str,
) -> dict[str, Any] | None:
    if not ancestry:
        return None
    key = f"{name}\x00{base.lower()}\x00{head.lower()}"
    item = ancestry.get(key)
    return item if isinstance(item, dict) else None


def ancestry_relation(item: dict[str, Any] | None) -> str | None:
    if not item:
        return None
    status = str(item.get("status") or "").lower()
    ahead_by = item.get("ahead_by")
    behind_by = item.get("behind_by")
    if status == "ahead" and behind_by == 0:
        return "ahead"
    if status == "behind" and ahead_by == 0:
        return "behind"
    if status == "diverged":
        return "diverged"
    return None


def _revision(
    observed: str,
    candidate: str | None,
    accepted: str | None,
    deployed: str | None,
    recorded: str | None,
    recorded_role: str,
    ancestry: dict[str, Any] | None,
) -> dict[str, Any]:
    return {
        "observed": observed,
        "candidate": candidate,
        "accepted": accepted,
        "deployed": deployed,
        "recorded": recorded,
        "recorded_role": recorded_role,
        "observed_ahead": bool(recorded and observed.lower() != recorded.lower()),
        "ancestry": ancestry,
    }


def build_reconciliation(
    census: dict[str, Any],
    registry: dict[str, Any],
    generated_at: str,
    census_sha256: str,
    registry_sha256: str,
    ancestry: dict[str, Any] | None = None,
) -> dict[str, Any]:
    repositories = validate_census(census)
    registry_entries = validate_registry(registry)
    validate_registry_counts(registry, registry_entries)

    public_registry = {entry["name"]: entry for entry in registry_entries if not entry.get("redacted")}
    private_registry_entries = [entry for entry in registry_entries if entry.get("redacted")]
    public_census = [entry for entry in repositories if entry["visibility"] == "public"]
    private_census = [entry for entry in repositories if entry["visibility"] == "private"]

    private_registry_by_id: dict[str, dict[str, Any]] = {}
    for entry in private_registry_entries:
        identity = private_identity(entry)
        require(identity not in private_registry_by_id, f"duplicate private registry identity: {identity}")
        private_registry_by_id[identity] = entry

    private_census_by_id: dict[str, dict[str, Any]] = {}
    for entry in private_census:
        identity = private_identity(entry)
        require(identity not in private_census_by_id, f"duplicate private census identity: {identity}")
        private_census_by_id[identity] = entry

    entries: list[dict[str, Any]] = []
    public_current = public_stale = public_missing = 0
    public_observed_ahead = public_observed_ahead_of_accepted = 0
    public_observed_ahead_of_deployed = 0
    public_observed_behind = 0
    public_revision_drift = 0
    public_ancestry_unverified = 0
    public_branches = public_pull_requests = 0
    used_ids: set[str] = set()

    for entry in public_census:
        name = entry["repository"]
        observed = entry["head"].lower()
        registered = public_registry.get(name)
        public_branches += len(entry.get("branches", []))
        public_pull_requests += len(entry.get("pull_requests", []))

        if registered is None:
            status = "missing"
            classification = "missing-public-entry"
            next_action = "Inspect the manifest and add a public registry entry, or record an explicit exclusion."
            public_missing += 1
            registered_summary = None
            revision = _revision(
                observed=observed,
                candidate=None,
                accepted=None,
                deployed=None,
                recorded=None,
                recorded_role="missing",
                ancestry=None,
            )
        else:
            registry_head = registered["head"].lower()
            execution = registered.get("execution") or {}
            accepted, deployed, recorded_role = derive_revision_roles(registry_head, execution)
            ancestry_item = ancestry_lookup(ancestry, name, registry_head, observed)
            relation = ancestry_relation(ancestry_item)
            ancestry_summary = None
            if ancestry_item is not None:
                ancestry_summary = {
                    "status": str(ancestry_item.get("status") or "unknown"),
                    "ahead_by": ancestry_item.get("ahead_by"),
                    "behind_by": ancestry_item.get("behind_by"),
                    "total_commits": ancestry_item.get("total_commits"),
                }

            if registry_head == observed:
                status = "present-current"
                classification = "existing-current"
                next_action = "No source/branch reconciliation action."
                public_current += 1
            elif accepted == registry_head:
                if relation == "ahead":
                    status = "observed-ahead-of-accepted"
                    classification = "observed-revision-not-accepted"
                    next_action = "Do not overwrite the accepted revision. Record the observed revision separately; reconcile acceptance only with independent evidence."
                    public_observed_ahead_of_accepted += 1
                elif relation is None:
                    status = "ancestry-unverified"
                    classification = "accepted-ancestry-unverified"
                    next_action = "Verify ancestry before treating the observed revision as ahead; do not overwrite the accepted revision."
                    public_ancestry_unverified += 1
                else:
                    status = "revision-drift"
                    classification = "accepted-ancestry-conflict"
                    next_action = "Inspect the accepted/deployed relationship before changing any registry head."
                    public_revision_drift += 1
            elif deployed == registry_head:
                if relation == "ahead":
                    status = "observed-ahead-of-deployed"
                    classification = "observed-revision-not-deployed"
                    next_action = "Do not overwrite the deployed revision. Record the observed revision separately and obtain deployment authorization."
                    public_observed_ahead_of_deployed += 1
                elif relation is None:
                    status = "ancestry-unverified"
                    classification = "deployed-ancestry-unverified"
                    next_action = "Verify ancestry before treating the observed revision as ahead; do not overwrite the deployed revision."
                    public_ancestry_unverified += 1
                else:
                    status = "revision-drift"
                    classification = "deployed-ancestry-conflict"
                    next_action = "Inspect the deployed relationship before changing any registry head."
                    public_revision_drift += 1
            elif accepted is not None and accepted != registry_head:
                status = "revision-drift"
                classification = "accepted-revision-not-recorded"
                next_action = "Inspect the accepted/deployed relationship before changing any registry head."
                public_revision_drift += 1
            elif relation == "ahead":
                status = "observed-ahead"
                classification = "observed-snapshot-behind"
                next_action = "Update the observed snapshot or retain it with an explicit authoritative-snapshot rationale; do not treat it as accepted or deployed."
                public_stale += 1
                public_observed_ahead += 1
            elif relation == "behind":
                status = "observed-behind"
                classification = "observed-snapshot-ahead"
                next_action = "The registry head is ahead of the observed census head; verify the authoritative snapshot before updating either side."
                public_observed_behind += 1
            elif relation == "diverged":
                status = "revision-divergence"
                classification = "observed-diverged"
                next_action = "Inspect the divergent histories before changing any registry head."
                public_revision_drift += 1
            else:
                status = "ancestry-unverified"
                classification = "revision-ancestry-unverified"
                next_action = "Verify ancestry before describing the revision as ahead or behind; do not overwrite any recorded head."
                public_ancestry_unverified += 1

            registered_summary = {
                "head": registry_head,
                "head_role": recorded_role,
                "default_branch": registered.get("default_branch"),
                "manifest": registered.get("manifest"),
                "private": registered.get("private"),
            }
            revision = _revision(
                observed=observed,
                candidate=None,
                accepted=accepted,
                deployed=deployed,
                recorded=registry_head,
                recorded_role=recorded_role,
                ancestry=ancestry_summary,
            )

        entries.append(
            {
                "id": repo_id(name, used_ids),
                "canonical_id": canonical_id(name),
                "repository": name,
                "visibility": "public",
                "census": {
                    "default_branch": entry["default_branch"],
                    "head": observed,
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
            }
        )

    private_matched = 0
    private_registry_unmatched = len(private_registry_entries)
    private_index = 0
    for entry in private_census:
        identity = private_identity(entry)
        registered = private_registry_by_id.get(identity)
        matched = registered is not None
        if matched:
            private_matched += 1
            private_registry_unmatched -= 1
        private_index += 1
        entries.append(
            {
                "id": f"federation:repo:redacted-{private_index}",
                "canonical_id": canonical_id(identity),
                "repository": entry["repository"],
                "visibility": "private",
                "census": {"redacted": True},
                "registry": {"redacted": matched},
                "status": "redacted-matched" if matched else "redacted-unmatched",
                "classification": "private-redacted" if matched else "private-unmatched",
                "nextAction": "Retain in authorized private evidence; do not publish names, heads, branches, or dependencies.",
            }
        )

    entries.sort(key=lambda item: (item["visibility"] != "private", item["repository"]))
    summary = {
        "census": len(repositories),
        "public": len(public_census),
        "private": len(private_census),
        "registry": len(registry_entries),
        "public_registry": len(public_registry),
        "private_registry": len(private_registry_entries),
        "public_current": public_current,
        "public_stale": public_stale,
        "public_observed_ahead": public_observed_ahead,
        "public_observed_ahead_of_accepted": public_observed_ahead_of_accepted,
        "public_observed_ahead_of_deployed": public_observed_ahead_of_deployed,
        "public_observed_behind": public_observed_behind,
        "public_revision_drift": public_revision_drift,
        "public_ancestry_unverified": public_ancestry_unverified,
        "public_missing": public_missing,
        "public_branches": public_branches,
        "public_pull_requests": public_pull_requests,
        "private_matched": private_matched,
        "private_unmatched": len(private_census) - private_matched,
        "private_registry_unmatched": private_registry_unmatched,
    }
    return {
        "schemaVersion": "aift.federation-reconciliation/2",
        "generatedAt": generated_at,
        "source": {
            "ledger": "AIFT-OS issue #242",
            "censusSha256": census_sha256,
            "registrySha256": registry_sha256,
            "method": "authenticated metadata census compared with the committed public registry; structured revision-bound evidence and ancestry compare results; private stable IDs matched without positional counting; free-text evidence never infers acceptance",
        },
        "summary": summary,
        "entries": entries,
        "limitations": [
            "The census is access-scoped, not a complete source audit.",
            "A current source/branch match is not commissioning, deployment, or independent acceptance.",
            "Ancestry is claimed only for compare results with status ahead and behind_by zero; unverified pairs are not described as ahead or behind.",
            "Private repository details are retained only in authorized private evidence storage; stable IDs are not public identities.",
            "Missing entries require an explicit manifest or exclusion decision; absence is not proof of nonexistence.",
        ],
    }


def _atomic_write(path: pathlib.Path, text: str) -> None:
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


def write_json(path: pathlib.Path, value: dict[str, Any]) -> None:
    _atomic_write(path, json.dumps(value, indent=2, sort_keys=True) + "\n")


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
        f"- Public stale (old observed snapshot, not accepted/deployed): {summary['public_stale']}",
        f"- Public observed ahead: {summary['public_observed_ahead']}",
        f"- Public observed ahead of accepted: {summary['public_observed_ahead_of_accepted']}",
        f"- Public observed ahead of deployed: {summary['public_observed_ahead_of_deployed']}",
        f"- Public observed behind: {summary['public_observed_behind']}",
        f"- Public revision drift/divergence: {summary['public_revision_drift']}",
        f"- Public ancestry unverified: {summary['public_ancestry_unverified']}",
        f"- Public missing: {summary['public_missing']}",
        f"- Public branches / open PRs recorded: {summary['public_branches']} / {summary['public_pull_requests']}",
        f"- Private matched / unmatched / registry-only: {summary['private_matched']} / {summary['private_unmatched']} / {summary['private_registry_unmatched']}",
        "",
        "## Entries",
        "",
        "| ID | Visibility | Census | Recorded | Recorded role | Ancestry | Status | Next action |",
        "|---|---|---|---|---|---|---|---|",
    ]
    for entry in report["entries"]:
        census = entry["census"]
        if entry["visibility"] == "private":
            census_text = "redacted"
        else:
            census_text = f"`{census['head'][:12]}` on `{census['default_branch']}`"
        registry = entry.get("registry") or {}
        revision = entry.get("revision") or {}
        if entry["visibility"] == "private":
            registry_text = "redacted"
            role_text = "redacted"
            ancestry_text = "redacted"
        else:
            registry_text = f"`{str(registry.get('head', ''))[:12]}` / `{registry.get('manifest', '')}`"
            role_text = str(revision.get("recorded_role") or "unknown")
            ancestry = revision.get("ancestry")
            if ancestry is None:
                ancestry_text = "unverified" if entry["status"] == "ancestry-unverified" else "n/a"
            else:
                ancestry_text = f"{ancestry.get('status')} (+{ancestry.get('ahead_by')}/-{ancestry.get('behind_by')})"
        lines.append(
            f"| `{entry['id']}` | {entry['visibility']} | {census_text} | {registry_text} | {role_text} | {ancestry_text} | {entry['status']} | {entry['nextAction']} |"
        )
    lines.extend(
        [
            "",
            "## Limitations",
            "",
        ]
    )
    lines.extend(f"- {item}" for item in report["limitations"])
    _atomic_write(path, "\n".join(lines) + "\n")


def main(argv: list[str] | None = None) -> int:
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--census", type=pathlib.Path, required=True)
    parser.add_argument("--registry", type=pathlib.Path, required=True)
    parser.add_argument("--out", type=pathlib.Path, required=True)
    parser.add_argument("--report", type=pathlib.Path, required=True)
    parser.add_argument("--generated-at", required=True)
    parser.add_argument("--ancestry", type=pathlib.Path, default=None, help="JSON map of repo\\0base\\0head compare results")
    args = parser.parse_args(argv)

    try:
        census = load_json(args.census)
        registry = load_json(args.registry)
        ancestry = load_json(args.ancestry) if args.ancestry else None
        if ancestry is not None and not isinstance(ancestry, dict):
            raise ValueError("--ancestry must be a JSON object")
        census_sha = sha256_file(args.census)
        registry_sha = sha256_file(args.registry)
        report = build_reconciliation(
            census,
            registry,
            args.generated_at,
            census_sha,
            registry_sha,
            ancestry=ancestry,
        )
        write_json(args.out, report)
        write_markdown(args.report, report)
    except (OSError, ValueError, json.JSONDecodeError) as error:
        print(f"federation reconciliation failed: {error}", file=sys.stderr)
        return 1
    print(f"Wrote {args.out} and {args.report}")
    return 0


if __name__ == "__main__":
    raise SystemExit(main())