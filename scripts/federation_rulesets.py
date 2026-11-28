#!/usr/bin/env python3
"""Audit AIFT repository default-branch rulesets (READ-ONLY).

This controller never creates, updates or deletes rulesets. It only issues GET
requests and reports drift so the owner can decide what to change.

What it checks per repository:
  * at least one active branch ruleset targets the default branch and blocks
    deletion and non-fast-forward updates, and requires pull requests;
  * every expected required check is present in the union of the required
    status checks of all active rulesets that target the default branch;
  * no overlapping legacy managed rulesets (``aift-required-pr-check-*``) exist
    next to the canonical ``Protect main`` ruleset, because stacked rulesets
    silently remove the admin bypass of the canonical one;
  * each expected check name was produced on a recent pull-request head
    (PR-head evidence; main-branch runs are never used as evidence).

``--apply`` is intentionally refused. Changing rulesets requires explicit owner
approval and is done outside this script. Requires GH_TOKEN with read access to
repository administration (rulesets).
"""
import argparse
import json
import os
import sys
import urllib.error
import urllib.request

OWNER = "AIFreedomTrustFederation"
CANONICAL_RULESET = "Protect main"
LEGACY_PREFIX = "aift-required-pr-check"

# Expected required checks per repository (exact job names seen on PR heads).
EXPECTED = {
    "AIFT-OS": ["bootstrap", "collector", "test"],
    "VPS": ["local-qa"],
    "www.aifreedomtrust.com": ["validate"],
    "AIFT-Runtime": ["validate"],
    "AI-Freedom-Trust": ["validate"],
    "AIFT-Genesis": ["validate"],
    "TheMindofAll": ["validate"],
    "mobox": ["validate"],
    "BookSmith-Federation-OS": ["verify"],
    "AetherianGovernance": ["verify"],
    "aifreedomtrustfederation.github.io": ["verify"],
    "capital-city-provisions": ["verify"],
    "AIFT-Forge": ["qa"],
    "biozone-harmony-boost": ["qa"],
    "OpenMontage": ["contracts"],
    "booksmith-ai": ["build"],
    "Aether_Coin_biozonecurrency": ["Test"],
}
# Private repositories are excluded: rulesets are unavailable on the free plan.
EXCLUDED = {"chktex", "c-848263", "tastycutz", "repo-brainstorm-backend-forge"}


def api(path):
    token = os.environ.get("GH_TOKEN")
    if not token:
        raise RuntimeError("GH_TOKEN is required")
    req = urllib.request.Request(
        "https://api.github.com" + path,
        method="GET",
        headers={
            "Authorization": "Bearer " + token,
            "Accept": "application/vnd.github+json",
            "X-GitHub-Api-Version": "2022-11-28",
            "User-Agent": "aift-ruleset-audit",
        },
    )
    try:
        with urllib.request.urlopen(req, timeout=25) as res:
            return json.load(res)
    except urllib.error.HTTPError as exc:
        detail = exc.read().decode(errors="replace")[:500]
        raise RuntimeError(f"GET {path}: HTTP {exc.code}: {detail}") from exc


def rule_types(ruleset):
    return {rule["type"] for rule in ruleset.get("rules", [])}


def required_contexts(ruleset):
    contexts = set()
    for rule in ruleset.get("rules", []):
        if rule["type"] == "required_status_checks":
            for item in rule.get("parameters", {}).get("required_status_checks", []):
                contexts.add(item["context"])
    return contexts


def targets_default_branch(ruleset):
    include = ruleset.get("conditions", {}).get("ref_name", {}).get("include", [])
    return ruleset.get("target") == "branch" and ruleset.get("enforcement") == "active" and (
        "~DEFAULT_BRANCH" in include or "~ALL" in include
    )


def evaluate(repo, expected_checks, rulesets):
    """Pure function: return a list of problems for one repository."""
    problems = []
    active = [r for r in rulesets if targets_default_branch(r)]
    if not active:
        return ["no active ruleset targets the default branch"]
    union_types = set().union(*(rule_types(r) for r in active))
    for needed in ("deletion", "non_fast_forward", "pull_request"):
        if needed not in union_types:
            problems.append(f"default branch is missing rule: {needed}")
    contexts = set().union(*(required_contexts(r) for r in active))
    for check in expected_checks:
        if check not in contexts:
            problems.append(f"expected required check not enforced: {check!r}")
    legacy = [r["name"] for r in rulesets if r.get("name", "").startswith(LEGACY_PREFIX)]
    canonical = [r for r in rulesets if r.get("name") == CANONICAL_RULESET]
    if legacy and canonical:
        problems.append(
            "overlapping legacy managed rulesets next to the canonical ruleset: " + ", ".join(sorted(legacy))
        )
    return problems


def pr_head_evidence(base, branch, check):
    """Return True if `check` was seen on a recent non-draft PR head (never main)."""
    prs = api(base + "/pulls?state=all&per_page=100")
    eligible = [p for p in prs if p.get("base", {}).get("ref") == branch and not p.get("draft")]
    for pr in eligible[:30]:
        sha = pr["head"]["sha"]
        checks = api(base + f"/commits/{sha}/check-runs?per_page=100")
        names = {c["name"] for c in checks.get("check_runs", [])}
        statuses = api(base + f"/commits/{sha}/status")
        names.update(s["context"] for s in statuses.get("statuses", []))
        if check in names:
            return True
    return False


def audit_repo(repo, expected_checks):
    base = f"/repos/{OWNER}/{repo}"
    metadata = api(base)
    if metadata.get("private"):
        raise RuntimeError("Private repository excluded from this policy")
    if metadata.get("archived"):
        raise RuntimeError("Archived repository")
    branch = metadata["default_branch"]
    listing = api(base + "/rulesets?per_page=100&includes_parents=true")
    rulesets = [api(base + f"/rulesets/{item['id']}") for item in listing]
    problems = evaluate(repo, expected_checks, rulesets)
    for check in expected_checks:
        if not pr_head_evidence(base, branch, check):
            problems.append(f"no PR-head evidence for check {check!r}; manual validation required")
    return problems


def main():
    parser = argparse.ArgumentParser(description=__doc__.split("\n")[0])
    parser.add_argument("--repo", help="Limit to one repository")
    parser.add_argument("--apply", action="store_true", help="Refused: this tool is audit-only")
    args = parser.parse_args()
    if args.apply:
        print("REFUSED: --apply is disabled. This controller is read-only; ruleset changes need explicit owner approval.", file=sys.stderr)
        return 2
    desired = sorted(EXPECTED.items())
    if args.repo:
        desired = [(r, c) for r, c in desired if r == args.repo]
        if not desired:
            parser.error("Unknown or excluded repository")
    failures = 0
    for repo, checks in desired:
        try:
            problems = audit_repo(repo, checks)
        except Exception as exc:  # report and continue
            failures += 1
            print(f"BLOCKED {repo}: {exc}", file=sys.stderr)
            continue
        if problems:
            failures += 1
            for problem in problems:
                print(f"DRIFT {repo}: {problem}")
        else:
            print(f"OK    {repo}: checks {checks} enforced")
    print(f"Audited {len(desired)} repositories; {failures} with drift or blocked")
    return 1 if failures else 0


if __name__ == "__main__":
    sys.exit(main())
