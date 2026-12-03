"""Fail-closed, side-effect-free continuity decision for engineering promotions.

This module does not authenticate, merge, deploy, or infer GitHub branch protection.
Evidence is supplied by an independently verified collector, never by the candidate.
"""
from dataclasses import dataclass
from typing import Mapping
import re

SENSITIVE = frozenset({
    "security", "identity", "trust", "governance", "deployment",
    "infrastructure", "destructive", "safety", "credentials", "recovery",
})
ROUTINE = frozenset({"documentation", "formatting", "tests"})
SHA_HEX = frozenset("0123456789abcdef")


@dataclass(frozen=True)
class Candidate:
    repository: str
    head_sha: str
    base_sha: str
    categories: frozenset[str]
    changed_paths: tuple[str, ...]


@dataclass(frozen=True)
class Evidence:
    observed_head_sha: str
    observed_base_sha: str
    required_checks: Mapping[str, str]
    required_reviews_satisfied: bool
    branch_protection_verified: bool
    mergeable: bool
    recovery_verified: bool
    evidence_trusted: bool
    expected_checks: frozenset[str] = frozenset()
    check_head_sha: str = ""
    changed_paths_complete: bool = False


@dataclass(frozen=True)
class Decision:
    eligible: bool
    risk: str
    reasons: tuple[str, ...]


def _sha(value: str) -> bool:
    return isinstance(value, str) and len(value) == 40 and all(c in SHA_HEX for c in value)


def assess(candidate: Candidate, evidence: Evidence) -> Decision:
    """Determine eligibility for a *merge*, not authorization to deploy.

    A true result only means the supplied evidence satisfies these local rules.
    The executor MUST independently re-read exact-head checks, branch rules,
    approvals, mergeability and base SHA immediately before any GitHub mutation.
    """
    reasons: list[str] = []
    if not isinstance(candidate.repository, str) or not re.fullmatch(r"AIFreedomTrustFederation/[A-Za-z0-9_.-]+", candidate.repository):
        reasons.append("repository_out_of_scope")
    if not _sha(candidate.head_sha) or not _sha(candidate.base_sha):
        reasons.append("invalid_commit_identity")
    paths = candidate.changed_paths
    paths_valid = isinstance(paths, tuple) and bool(paths) and all(
        isinstance(p, str) and p and not p.startswith("/") and "\\" not in p and
        not any(ord(ch) < 32 or ord(ch) == 127 for ch in p) and
        not any(part in ("", ".", "..") for part in p.split("/"))
        for p in paths
    )
    if not paths_valid or (paths_valid and len(set(paths)) != len(paths)):
        reasons.append("invalid_change_paths")
    if evidence.changed_paths_complete is not True:
        reasons.append("change_scope_not_verified")
    categories = candidate.categories
    valid_categories = isinstance(categories, frozenset) and bool(categories) and categories <= (SENSITIVE | ROUTINE)
    if not valid_categories:
        reasons.append("unclassified_change")
    # Restrict automatic eligibility to explicit documentation and test paths.
    # A caller cannot label executable application/configuration changes as docs.
    def routine_path(path):
        if any(term in path.lower() for term in
               ("security", "identity", "trust", "governance", "secret", "credential", "policy", "auth", "release", "recovery")):
            return False
        if path in ("README.md", "CHANGELOG.md"):
            return True
        if path.startswith("docs/") and path.endswith(".md"):
            return True
        if path.startswith("tests/") and path.rsplit("/", 1)[-1].startswith("test_") and path.endswith(".py"):
            return True
        return False
    sensitive_path = not paths_valid or any(not routine_path(p) for p in paths)
    risk = "high" if not valid_categories or categories & SENSITIVE or sensitive_path else "routine"
    if risk == "high":
        reasons.append("human_review_required_for_sensitive_change")
    if candidate.head_sha != evidence.observed_head_sha or candidate.base_sha != evidence.observed_base_sha:
        reasons.append("stale_commit_evidence")
    if evidence.evidence_trusted is not True:
        reasons.append("untrusted_evidence")
    if (not isinstance(evidence.expected_checks, frozenset) or not evidence.expected_checks or
            not isinstance(evidence.required_checks, Mapping) or
            set(evidence.required_checks) != evidence.expected_checks or
            evidence.check_head_sha != candidate.head_sha or
            any(v != "success" for v in evidence.required_checks.values())):
        reasons.append("required_checks_not_verified")
    if evidence.required_reviews_satisfied is not True:
        reasons.append("required_reviews_not_verified")
    if evidence.branch_protection_verified is not True:
        reasons.append("branch_protection_not_verified")
    if evidence.mergeable is not True:
        reasons.append("mergeability_not_verified")
    if evidence.recovery_verified is not True:
        reasons.append("recovery_not_verified")
    return Decision(eligible=not reasons, risk=risk, reasons=tuple(reasons))
