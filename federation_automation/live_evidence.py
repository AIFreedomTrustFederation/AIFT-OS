"""Trusted live GitHub evidence collector and Continuity Guardian V2 composition.

This module is read-only.  It builds the exact-candidate evidence that
:class:`federation_automation.continuity.assess` requires, plus the V2-only gates
(rulesets/rules, review eligibility, check sources, workflow conclusions, merge
base, branch freshness, dependency ordering and recovery readiness).  It never
merges, deploys, rewrites history or authorizes a mutation.

The V1 decision function is not replaced.  :func:`guardian_assess` calls it with
the live changed paths and adds the V2 gates.  A true result only means the
supplied evidence satisfies these local rules; the executor must re-read the
candidate, base, rules, checks and reviews immediately before a GitHub mutation.

Fail-closed rules:
* expected head/base/checks come from the durable job, never from the pull request;
* partial pagination, inaccessible rulesets/permissions, missing checks,
  non-exact-head check/workflow evidence and malformed review data are errors;
* missing recovery readiness, unsatisfied dependencies, drafts, stale bases and
  missing ruleset/branch-protection reads are policy rejections;
* unknown evidence never becomes a clean result.
"""
from __future__ import annotations

import base64
import dataclasses
import json
import re
import time
from typing import Any, Callable, Mapping, Sequence

from .continuity import Candidate, Decision, Evidence, assess
from .core import Blocked, OWNER, REPO, ApiError

EVIDENCE_READ = {
    "metadata": "read",
    "contents": "read",
    "pull_requests": "read",
    "checks": "read",
    "actions": "read",
    "administration": "read",
    "members": "read",
    "organization_members": "read",
}

SHA40 = re.compile(r"[0-9a-f]{40}\Z")
CHECK_NAME = re.compile(r"[A-Za-z0-9][A-Za-z0-9 ._/-]{0,199}\Z")
PATH = re.compile(r"[A-Za-z0-9._/-][A-Za-z0-9._/.-]*\Z")
MAX_PAGES = 1000
PAGE_SIZE = 100


class EvidenceUnavailable(Blocked):
    """A collection failure with an actionable, redacted diagnostic."""

    def __init__(self, reason: str, *, classification: str = "incomplete_evidence",
                 stage: str = "", endpoint: str = "", status: int | None = None,
                 retryable: bool = False, missing_scope: str | None = None,
                 candidate_sha: str | None = None, detail: str = "") -> None:
        self.reason = reason
        self.classification = classification
        self.stage = stage
        self.endpoint = endpoint
        self.status = status
        self.retryable = retryable
        self.missing_scope = missing_scope
        self.candidate_sha = candidate_sha
        self.detail = detail
        message = reason or "live evidence unavailable"
        if stage:
            message += f" ({stage})"
        if detail:
            message += f": {detail}"
        super().__init__(message)

    def as_dict(self) -> dict[str, Any]:
        return {
            "status": "blocked",
            "classification": self.classification,
            "reason": self.reason,
            "stage": self.stage,
            "endpoint": self.endpoint,
            "http_status": self.status,
            "retryable": self.retryable,
            "missing_scope": self.missing_scope,
            "candidate_sha": self.candidate_sha,
            "detail": self.detail,
        }


@dataclasses.dataclass(frozen=True)
class DependencyPlan:
    """Deterministic ordering supplied by the executor/graph, not by the candidate."""

    order: tuple[str, ...] = ()
    blocked_by: tuple[str, ...] = ()
    satisfied: bool = False
    reason: str = ""


@dataclasses.dataclass(frozen=True)
class LiveEvidence:
    # Identity and authorized scope.
    repository: str
    repository_id: int
    default_branch: str
    default_tip_sha: str
    installation_id: int
    permissions: Mapping[str, str]
    read_only_verified: bool

    # Exact candidate, trees, merge base and branch freshness.
    head_sha: str
    base_sha: str
    head_tree_sha: str
    base_tree_sha: str
    base_branch: str
    base_branch_tip_sha: str
    base_is_current: bool
    base_branch_is_default: bool
    merge_base_sha: str
    compare_status: str
    trees_verified: bool
    merge_base_verified: bool

    # Complete changed-path inventory.
    changed_paths: tuple[str, ...]
    changed_files_reported: int
    changed_paths_complete: bool

    # Required checks, sources and exact-head workflow conclusions.
    required_checks: Mapping[str, str]
    expected_checks: frozenset[str]
    check_head_sha: str
    check_sources: Mapping[str, Mapping[str, Any]]
    check_runs: tuple[Mapping[str, Any], ...]
    check_sources_verified: bool
    workflow_runs: tuple[Mapping[str, Any], ...]
    workflow_runs_verified: bool

    # Review conditions, eligible identities and current/stale/dismissed states.
    required_reviews_satisfied: bool
    review_conditions: Mapping[str, Any]
    reviews_verified: bool
    eligible_reviewers: tuple[str, ...]
    approvals: tuple[str, ...]
    dismissed_approvals: tuple[str, ...]
    stale_approvals: tuple[str, ...]
    changes_requested: tuple[str, ...]

    # Branch protection and rulesets.
    branch_protection_verified: bool
    branch_protection_enabled: bool
    branch_protection: Mapping[str, Any]
    rulesets_verified: bool
    rulesets: tuple[Mapping[str, Any], ...]

    # Mergeability and draft.
    mergeable: bool
    mergeable_state: str
    draft: bool

    # Dependencies, recovery and trust.
    dependencies_satisfied: bool
    dependency_order: tuple[str, ...]
    blocked_by: tuple[str, ...]
    dependency_reason: str
    recovery_verified: bool
    recovery_readiness: Mapping[str, Any]
    evidence_trusted: bool
    collected_at: float

    # Exact expectations bound by the durable job.
    expected_head_sha: str
    expected_base_sha: str

    def to_dict(self) -> dict[str, Any]:
        return json.loads(json.dumps(dataclasses.asdict(self), default=_json_default))


@dataclasses.dataclass(frozen=True)
class GuardianDecision:
    eligible: bool
    risk: str
    reasons: tuple[str, ...]
    v1: Decision
    live: LiveEvidence

    def to_dict(self) -> dict[str, Any]:
        return {
            "eligible": self.eligible,
            "risk": self.risk,
            "reasons": list(self.reasons),
            "v1": {"eligible": self.v1.eligible, "risk": self.v1.risk,
                   "reasons": list(self.v1.reasons)},
            "evidence": self.live.to_dict(),
        }


def _json_default(value: Any) -> Any:
    if isinstance(value, (frozenset, set)):
        return sorted(value)
    raise TypeError(f"not JSON serializable: {type(value).__name__}")


def _sha(value: Any) -> bool:
    return isinstance(value, str) and bool(SHA40.fullmatch(value))


def _check_name(value: Any) -> bool:
    return isinstance(value, str) and bool(CHECK_NAME.fullmatch(value))


def _path_valid(value: Any) -> bool:
    if not isinstance(value, str) or not value or not PATH.fullmatch(value):
        return False
    if value.startswith("/") or "\\" in value:
        return False
    parts = value.split("/")
    if any(part in ("", ".", "..") for part in parts):
        return False
    return not any(ord(ch) < 32 or ord(ch) == 127 for ch in value)


def _validate_inputs(repository: Any, pr_number: Any, expected_head: Any, expected_base: Any,
                     expected_checks: Any) -> frozenset[str]:
    if not isinstance(repository, str) or not REPO.fullmatch(repository):
        raise EvidenceUnavailable("invalid_repository", classification="invalid_identity",
                                 detail="Repository must be AIFreedomTrustFederation/<name>")
    if not isinstance(pr_number, int) or isinstance(pr_number, bool) or pr_number <= 0:
        raise EvidenceUnavailable("invalid_pull_request", classification="invalid_identity",
                                 detail="Pull request number must be a positive integer")
    if not _sha(expected_head) or not _sha(expected_base):
        raise EvidenceUnavailable("invalid_commit_identity", classification="invalid_identity",
                                 detail="Expected head/base must be 40-character lowercase SHAs")
    if not isinstance(expected_checks, (set, frozenset)) or not expected_checks:
        raise EvidenceUnavailable("invalid_expected_checks", classification="invalid_identity",
                                 detail="Expected checks must be a non-empty set")
    if not all(_check_name(check) for check in expected_checks):
        raise EvidenceUnavailable("invalid_expected_checks", classification="invalid_identity",
                                 detail="Expected checks contain an invalid name")
    return frozenset(expected_checks)


def _validate_installation(installation: Any) -> int:
    if not isinstance(installation, dict):
        raise EvidenceUnavailable("invalid_installation", classification="security_rejection",
                                 detail="Installation identity is missing or malformed")
    installation_id = installation.get("id")
    if not isinstance(installation_id, int) or isinstance(installation_id, bool) or installation_id <= 0:
        raise EvidenceUnavailable("invalid_installation", classification="security_rejection",
                                 detail="Installation ID must be a positive integer")
    account = installation.get("account") or {}
    login = account.get("login") if isinstance(account, dict) else None
    if login != OWNER:
        raise EvidenceUnavailable("installation_scope_mismatch", classification="security_rejection",
                                 stage="installation",
                                 detail=f"Authenticated installation owner is {login!r}, expected {OWNER!r}")
    return installation_id


def _validate_permissions(permissions: Any) -> None:
    if not isinstance(permissions, Mapping) or permissions != EVIDENCE_READ:
        missing = sorted(set(EVIDENCE_READ) - set(permissions or {}))
        raise EvidenceUnavailable(
            "unauthorized_scope", classification="security_rejection", stage="app_token",
            missing_scope=", ".join(missing) or ", ".join(EVIDENCE_READ),
            detail="The collector requires the exact read-only App scope; no write or broader scope is accepted")


def _request(api: Any, method: str, path: str, stage: str,
             missing_scope: str | None = None) -> tuple[int, Mapping[str, Any], Any]:
    try:
        if hasattr(api, "request_detail"):
            return api.request_detail(method, path)
        return 200, {}, api.request(method, path)
    except ApiError as error:
        raise _api_error(error, stage, missing_scope, path) from None
    except Blocked as error:
        raise EvidenceUnavailable("api_blocked", classification="api_error", stage=stage,
                                 endpoint=path, missing_scope=missing_scope,
                                 detail=str(error)) from None


def _api_error(error: ApiError, stage: str, missing_scope: str | None,
               endpoint: str) -> EvidenceUnavailable:
    meta = getattr(error, "meta", {}) or {}
    status = meta.get("status")
    if status is None:
        status = getattr(error, "status", None)
    headers = meta.get("headers") or {}
    if status in (403, 429):
        remaining = _header(headers, "x-ratelimit-remaining")
        retry_after = _header(headers, "retry-after")
        if status == 429 or str(remaining) == "0" or retry_after:
            return EvidenceUnavailable(
                "rate_limited", classification="rate_limited", stage=stage, endpoint=endpoint,
                status=status, retryable=True,
                detail="GitHub rate limit; retry after the reset window")
        return EvidenceUnavailable(
            "permission_or_api_forbidden", classification="missing_permission", stage=stage,
            endpoint=endpoint, status=status, retryable=False, missing_scope=missing_scope,
            detail="GitHub permission denied; verify the App 5861093 read-only scopes and repository access")
    if status == 404:
        return EvidenceUnavailable(
            "not_found", classification="incomplete_evidence", stage=stage, endpoint=endpoint,
            status=status, retryable=False, missing_scope=missing_scope,
            detail="GitHub resource not found; fail closed")
    if status is not None and status >= 500:
        return EvidenceUnavailable(
            "api_error", classification="api_error", stage=stage, endpoint=endpoint,
            status=status, retryable=True, missing_scope=missing_scope,
            detail="GitHub server error; retry with backoff")
    return EvidenceUnavailable(
        "api_error", classification="api_error", stage=stage, endpoint=endpoint,
        status=status, retryable=False, missing_scope=missing_scope,
        detail="GitHub API error; fail closed")


def _header(headers: Any, name: str) -> str | None:
    if not isinstance(headers, Mapping):
        return None
    for key, value in headers.items():
        if isinstance(key, str) and key.lower() == name.lower():
            return str(value)
    return None


def _get(api: Any, path: str, *, stage: str, missing_scope: str | None = None,
         allow_not_found: bool = False) -> Any:
    try:
        _status, _headers, payload = _request(api, "GET", path, stage, missing_scope)
        return payload
    except EvidenceUnavailable as error:
        if allow_not_found and error.status == 404 and error.classification == "incomplete_evidence":
            return None
        raise


def _get_all(api: Any, path: str, *, stage: str, key: str | None = None,
             missing_scope: str | None = None) -> list[Any]:
    items: list[Any] = []
    page = 1
    total: int | None = None
    while page <= MAX_PAGES:
        page_path = path if page == 1 else path + f"&page={page}"
        _status, _headers, payload = _request(api, "GET", page_path, stage, missing_scope)
        if isinstance(payload, list):
            batch = payload
            total = None
        elif isinstance(payload, dict) and key is not None:
            batch = payload.get(key)
            total = payload.get("total_count")
            if not isinstance(batch, list):
                raise EvidenceUnavailable(
                    "unexpected_response_shape", classification="incomplete_evidence",
                    stage=stage, endpoint=page_path,
                    detail="List endpoint did not return the expected collection")
        else:
            raise EvidenceUnavailable(
                "unexpected_response_shape", classification="incomplete_evidence",
                stage=stage, endpoint=page_path,
                detail="List endpoint returned an unexpected shape")
        if total is not None and (not isinstance(total, int) or isinstance(total, bool) or total < 0):
            raise EvidenceUnavailable(
                "invalid_total_count", classification="incomplete_evidence", stage=stage,
                endpoint=page_path, detail="List endpoint returned an invalid total_count")
        if not batch:
            break
        items.extend(batch)
        if total is not None and len(items) >= total:
            break
        if len(batch) < PAGE_SIZE:
            break
        page += 1
    else:
        raise EvidenceUnavailable(
            "pagination_limit", classification="incomplete_evidence", stage=stage,
            endpoint=path, detail=f"Exceeded {MAX_PAGES} pages; fail closed")
    if total is not None and len(items) != total:
        raise EvidenceUnavailable(
            "pagination_incomplete", classification="incomplete_evidence", stage=stage,
            endpoint=path, detail=f"Expected {total} items, collected {len(items)}")
    return items


def _verify_repo(repository: Any, repo: Any) -> int:
    if not isinstance(repo, dict):
        raise EvidenceUnavailable("invalid_repository_response", classification="invalid_identity",
                                 stage="repository", detail="Repository response is not an object")
    full_name = repo.get("full_name")
    if full_name != repository:
        raise EvidenceUnavailable(
            "repository_identity_mismatch", classification="invalid_identity", stage="repository",
            candidate_sha=None,
            detail=f"Repository response full_name is {full_name!r}, expected {repository!r}")
    repository_id = repo.get("id")
    if not isinstance(repository_id, int) or isinstance(repository_id, bool) or repository_id <= 0:
        raise EvidenceUnavailable("invalid_repository_id", classification="invalid_identity",
                                 stage="repository", detail="Repository ID must be a positive integer")
    default_branch = repo.get("default_branch")
    if not isinstance(default_branch, str) or not default_branch:
        raise EvidenceUnavailable("invalid_default_branch", classification="invalid_identity",
                                 stage="repository", detail="Default branch is missing")
    return repository_id


def _verify_pr(pr: Any, expected_head: str, expected_base: str) -> dict[str, Any]:
    if not isinstance(pr, dict):
        raise EvidenceUnavailable("invalid_pull_request_response", classification="invalid_identity",
                                 stage="pull_request", detail="Pull request response is not an object")
    head = (pr.get("head") or {}).get("sha") if isinstance(pr.get("head"), dict) else None
    base = (pr.get("base") or {}).get("sha") if isinstance(pr.get("base"), dict) else None
    if head != expected_head or base != expected_base:
        raise EvidenceUnavailable(
            "stale_commit_evidence", classification="stale_evidence", stage="pull_request",
            candidate_sha=expected_head,
            detail=f"PR head/base is {head}/{base}, expected {expected_head}/{expected_base}")
    if not isinstance(pr.get("number"), int) or pr.get("number") <= 0:
        raise EvidenceUnavailable("invalid_pull_request_number", classification="invalid_identity",
                                 stage="pull_request", detail="Pull request number is invalid")
    return pr


def _verify_commit(commit: Any, expected_sha: str, label: str) -> str:
    if not isinstance(commit, dict) or commit.get("sha") != expected_sha:
        raise EvidenceUnavailable(
            "stale_commit_evidence", classification="stale_evidence", stage="commit",
            candidate_sha=expected_sha, detail=f"{label} commit SHA does not bind to {expected_sha}")
    tree = commit.get("tree")
    tree_sha = tree.get("sha") if isinstance(tree, dict) else None
    if not _sha(tree_sha):
        raise EvidenceUnavailable("invalid_tree_identity", classification="incomplete_evidence",
                                 stage="commit", candidate_sha=expected_sha,
                                 detail=f"{label} tree SHA is missing or malformed")
    return tree_sha


def _verify_compare(compare: Any, expected_base: str, expected_head: str) -> tuple[str, str]:
    if not isinstance(compare, dict):
        raise EvidenceUnavailable("invalid_compare_response", classification="incomplete_evidence",
                                 stage="compare", detail="Compare response is not an object")
    status = compare.get("status")
    if status not in ("ahead", "identical"):
        raise EvidenceUnavailable(
            "base_not_ancestor", classification="stale_evidence", stage="compare",
            candidate_sha=expected_head,
            detail=f"Compare status is {status!r}; the base is not an ancestor of the candidate")
    merge_base = (compare.get("merge_base_commit") or {}).get("sha") \
        if isinstance(compare.get("merge_base_commit"), dict) else None
    if not _sha(merge_base):
        raise EvidenceUnavailable("invalid_merge_base", classification="incomplete_evidence",
                                 stage="compare", candidate_sha=expected_head,
                                 detail="Merge-base SHA is missing or malformed")
    return status, merge_base


def _changed_paths(files: Sequence[Any], reported: Any) -> tuple[str, ...]:
    if not isinstance(reported, int) or isinstance(reported, bool) or reported < 0:
        raise EvidenceUnavailable("invalid_changed_file_count", classification="incomplete_evidence",
                                 stage="changed_paths", detail="PR changed_files is invalid")
    if len(files) != reported:
        raise EvidenceUnavailable(
            "changed_paths_incomplete", classification="incomplete_evidence",
            stage="changed_paths", detail=f"PR reports {reported} changed files; collected {len(files)}")
    paths: list[str] = []
    seen: set[str] = set()
    for entry in files:
        if not isinstance(entry, dict):
            raise EvidenceUnavailable("invalid_changed_file", classification="incomplete_evidence",
                                     stage="changed_paths", detail="Changed-file entry is not an object")
        filename = entry.get("filename")
        previous = entry.get("previous_filename")
        for path in (filename, previous):
            if path is None:
                continue
            if not _path_valid(path):
                raise EvidenceUnavailable("invalid_changed_path", classification="incomplete_evidence",
                                         stage="changed_paths", detail=f"Invalid changed path {path!r}")
            if path not in seen:
                seen.add(path)
                paths.append(path)
    return tuple(sorted(paths))


def _ruleset_summary(ruleset: Any, applicable: bool) -> dict[str, Any]:
    if not isinstance(ruleset, dict):
        raise EvidenceUnavailable("invalid_ruleset", classification="incomplete_evidence",
                                 stage="rulesets", detail="Ruleset response is not an object")
    return {
        "id": ruleset.get("id"),
        "name": ruleset.get("name"),
        "target": ruleset.get("target"),
        "enforcement": ruleset.get("enforcement"),
        "applicable": applicable,
        "conditions": ruleset.get("conditions") or {},
        "rules": ruleset.get("rules") or [],
    }


def _mapping(value: Any, label: str, stage: str) -> dict[str, Any]:
    if not isinstance(value, dict):
        raise EvidenceUnavailable("unexpected_response_shape", classification="incomplete_evidence",
                                 stage=stage, detail=f"{label} is not an object")
    return value


def _actor_entry(entry: Any) -> tuple[str, str] | None:
    if isinstance(entry, str):
        if not entry:
            return None
        return entry, ("Team" if "/" in entry else "User")
    if isinstance(entry, dict):
        slug = entry.get("slug") or entry.get("login") or entry.get("name")
        kind = entry.get("type")
        if not isinstance(slug, str) or not slug:
            return None
        if kind not in ("User", "Team"):
            kind = "Team" if "/" in slug else "User"
        return slug, kind
    return None


def _merge_actors(review_conditions: dict[str, Any], users: Sequence[Any], teams: Sequence[Any]) -> None:
    user_set: set[str] = set(review_conditions.get("allowed_reviewers") or ())
    team_set: set[str] = set(review_conditions.get("allowed_teams") or ())
    for entry in list(users) + list(teams):
        parsed = _actor_entry(entry)
        if parsed is None:
            continue
        slug, kind = parsed
        if kind == "Team":
            team_set.add(slug)
        else:
            user_set.add(slug)
    review_conditions["allowed_reviewers"] = sorted(user_set)
    review_conditions["allowed_teams"] = sorted(team_set)


def _apply_ruleset_rule(rule: Any, required_checks: dict[str, int | None],
                       review_conditions: dict[str, Any]) -> None:
    if not isinstance(rule, dict):
        raise EvidenceUnavailable("invalid_ruleset_rule", classification="incomplete_evidence",
                                 stage="rulesets", detail="Ruleset rule is not an object")
    rule_type = rule.get("type")
    params = _mapping(rule.get("parameters") or {}, "ruleset parameters", "rulesets")
    if rule_type == "required_status_checks":
        entries = params.get("required_status_checks")
        if entries is None:
            entries = []
        if not isinstance(entries, list):
            raise EvidenceUnavailable("invalid_required_checks", classification="incomplete_evidence",
                                     stage="rulesets", detail="required_status_checks is not a list")
        for entry in entries:
            if not isinstance(entry, dict):
                raise EvidenceUnavailable("invalid_required_check", classification="incomplete_evidence",
                                         stage="rulesets", detail="Required check entry is not an object")
            context = entry.get("context")
            app_id = entry.get("integration_id")
            if not isinstance(context, str) or not context:
                raise EvidenceUnavailable("invalid_required_check", classification="incomplete_evidence",
                                         stage="rulesets", detail="Required check has no context")
            if app_id is not None and (not isinstance(app_id, int) or isinstance(app_id, bool)):
                raise EvidenceUnavailable("invalid_required_check", classification="incomplete_evidence",
                                         stage="rulesets", detail="Required check integration_id is invalid")
            _set_check_source(required_checks, context, app_id)
    elif rule_type == "pull_request":
        count = params.get("required_approving_review_count")
        if count is not None:
            if not isinstance(count, int) or isinstance(count, bool) or count < 0:
                raise EvidenceUnavailable("invalid_review_count", classification="incomplete_evidence",
                                         stage="rulesets", detail="Required review count is invalid")
            review_conditions["required_approving_review_count"] = max(
                int(review_conditions.get("required_approving_review_count") or 0), count)
        for flag, key in (
            ("dismiss_stale_reviews_on_push", "dismiss_stale_reviews"),
            ("require_code_owner_review", "require_code_owner_review"),
            ("required_review_thread_resolution", "required_review_thread_resolution"),
        ):
            if params.get(flag) is not None:
                review_conditions[key] = bool(review_conditions.get(key) or params.get(flag))
        _merge_actors(review_conditions,
                     params.get("allowed_reviewers") or [],
                     params.get("allowed_teams") or [])
        if params.get("dismissal_restrictions") is not None:
            review_conditions["dismissal_restrictions"] = params["dismissal_restrictions"]
    elif rule_type in ("branch_name_prefix", "commit_message_prefix", "required_linear_history",
                      "required_signatures", "pull_request", "required_status_checks"):
        # Non-evidence rules are retained in the ruleset summary; they do not add checks.
        return
    else:
        # Unknown rule types are retained; they are not silently treated as no restriction.
        return


def _set_check_source(required_checks: dict[str, int | None], context: str,
                      app_id: int | None) -> None:
    if context in required_checks and required_checks[context] != app_id:
        raise EvidenceUnavailable(
            "required_check_source_conflict", classification="incomplete_evidence",
            stage="rulesets",
            detail=f"Check {context!r} has conflicting app IDs "
                   f"{required_checks[context]!r} and {app_id!r}")
    required_checks[context] = app_id


def _apply_branch_protection(protection: Any, required_checks: dict[str, int | None],
                             review_conditions: dict[str, Any]) -> None:
    protection = _mapping(protection, "branch protection", "branch_protection")
    checks = _mapping(protection.get("required_status_checks") or {},
                      "required_status_checks", "branch_protection")
    contexts = checks.get("contexts") or []
    if not isinstance(contexts, list):
        raise EvidenceUnavailable("invalid_required_checks", classification="incomplete_evidence",
                                 stage="branch_protection", detail="Required check contexts are not a list")
    for context in contexts:
        if not isinstance(context, str) or not context:
            raise EvidenceUnavailable("invalid_required_check", classification="incomplete_evidence",
                                     stage="branch_protection", detail="Required check context is invalid")
        _set_check_source(required_checks, context, None)
    check_entries = checks.get("checks") or []
    if not isinstance(check_entries, list):
        raise EvidenceUnavailable("invalid_required_checks", classification="incomplete_evidence",
                                 stage="branch_protection", detail="Required check entries are not a list")
    for entry in check_entries:
        if not isinstance(entry, dict):
            raise EvidenceUnavailable("invalid_required_check", classification="incomplete_evidence",
                                     stage="branch_protection", detail="Required check entry is not an object")
        context = entry.get("context")
        app_id = entry.get("app_id")
        if not isinstance(context, str) or not context:
            raise EvidenceUnavailable("invalid_required_check", classification="incomplete_evidence",
                                     stage="branch_protection", detail="Required check has no context")
        if app_id is not None and (not isinstance(app_id, int) or isinstance(app_id, bool)):
            raise EvidenceUnavailable("invalid_required_check", classification="incomplete_evidence",
                                     stage="branch_protection", detail="Required check app_id is invalid")
        _set_check_source(required_checks, context, app_id)

    reviews = _mapping(protection.get("required_pull_request_reviews") or {},
                      "required_pull_request_reviews", "branch_protection")
    count = reviews.get("required_approving_review_count")
    if count is not None:
        if not isinstance(count, int) or isinstance(count, bool) or count < 0:
            raise EvidenceUnavailable("invalid_review_count", classification="incomplete_evidence",
                                     stage="branch_protection", detail="Required review count is invalid")
        review_conditions["required_approving_review_count"] = max(
            int(review_conditions.get("required_approving_review_count") or 0), count)
    for flag, key in (
        ("dismiss_stale_reviews_on_push", "dismiss_stale_reviews"),
        ("require_code_owner_reviews", "require_code_owner_review"),
        ("require_last_push_approval", "require_last_push_approval"),
    ):
        if reviews.get(flag) is not None:
            review_conditions[key] = bool(review_conditions.get(key) or reviews.get(flag))
    _merge_actors(review_conditions,
                 reviews.get("allowed_reviewers") or [],
                 reviews.get("allowed_teams") or [])
    if reviews.get("dismissal_restrictions") is not None:
        review_conditions["dismissal_restrictions"] = reviews["dismissal_restrictions"]
    conversation = protection.get("required_conversation_resolution")
    if conversation is not None:
        conversation = _mapping(conversation, "required_conversation_resolution",
                                "branch_protection")
        review_conditions["required_review_thread_resolution"] = bool(
            review_conditions.get("required_review_thread_resolution")
            or conversation.get("enabled") is True)


def _load_policy(api: Any, repository: str, base_branch: str
                 ) -> tuple[tuple[dict[str, Any], ...], dict[str, Any] | None, dict[str, int | None],
                           dict[str, Any]]:
    ruleset_ids = _get_all(api, f"/repos/{repository}/rulesets?per_page=100", stage="rulesets",
                          missing_scope="administration: read")
    rulesets: list[dict[str, Any]] = []
    required_checks: dict[str, int | None] = {}
    review_conditions: dict[str, Any] = {
        "required_approving_review_count": 0,
        "dismiss_stale_reviews": False,
        "require_code_owner_review": False,
        "require_last_push_approval": False,
        "required_review_thread_resolution": False,
        "allowed_reviewers": [],
        "allowed_teams": [],
    }
    for entry in ruleset_ids:
        if not isinstance(entry, dict) or not isinstance(entry.get("id"), int) \
                or isinstance(entry.get("id"), bool):
            raise EvidenceUnavailable("invalid_ruleset_list", classification="incomplete_evidence",
                                     stage="rulesets",
                                     detail="Ruleset list entry is missing a valid integer ID")
        ruleset_id = entry["id"]
        target = _get(api,
                     f"/repos/{repository}/rulesets/{ruleset_id}/branches/"
                     f"{base_branch.replace('/', '%2F')}",
                     stage="rulesets", missing_scope="administration: read",
                     allow_not_found=True)
        if target is None:
            continue
        applicable = target.get("enforcement") == "active"
        summary = _ruleset_summary(target, applicable)
        rulesets.append(summary)
        if not applicable:
            continue
        for rule in summary["rules"]:
            _apply_ruleset_rule(rule, required_checks, review_conditions)

    protection = _get(api,
                     f"/repos/{repository}/branches/{base_branch.replace('/', '%2F')}/protection",
                     stage="branch_protection", missing_scope="administration: read",
                     allow_not_found=True)
    if protection is not None:
        _apply_branch_protection(protection, required_checks, review_conditions)

    return (tuple(rulesets), protection, required_checks, review_conditions)


def _team_members(api: Any, repository: str, team: str) -> set[str]:
    owner, _, slug = team.partition("/")
    if not slug:
        owner, slug = OWNER, team
    path = f"/orgs/{owner}/teams/{slug.replace('/', '%2F')}/members?per_page=100"
    try:
        members = _get_all(api, path, stage="reviewers",
                           missing_scope="organization_members: read")
    except EvidenceUnavailable as error:
        if error.classification == "missing_permission":
            raise EvidenceUnavailable(
                "team_members_unavailable", classification="missing_permission", stage="reviewers",
                missing_scope="organization_members: read",
                detail=f"Allowed team {team!r} membership cannot be verified; fail closed") from None
        raise
    result: set[str] = set()
    for member in members:
        if not isinstance(member, dict):
            raise EvidenceUnavailable("invalid_team_member", classification="incomplete_evidence",
                                     stage="reviewers", detail="Team member entry is not an object")
        login = member.get("login")
        if isinstance(login, str) and login:
            result.add(login)
    return result


def _load_code_owners(api: Any, repository: str, base_branch: str,
                     changed_paths: Sequence[str]) -> dict[str, frozenset[str]]:
    for path in ("CODEOWNERS", ".github/CODEOWNERS", "docs/CODEOWNERS"):
        try:
            content = _get(api,
                           f"/repos/{repository}/contents/{path}?ref={base_branch.replace('/', '%2F')}",
                           stage="code_owners", missing_scope="contents: read")
        except EvidenceUnavailable as error:
            if error.status == 404 and error.classification == "incomplete_evidence":
                continue
            raise
        if not isinstance(content, dict) or content.get("type") != "file" \
                or not isinstance(content.get("content"), str):
            raise EvidenceUnavailable("invalid_codeowners", classification="incomplete_evidence",
                                     stage="code_owners",
                                     detail="CODEOWNERS entry is not a base64 file")
        try:
            raw = base64.b64decode(content["content"].replace("\n", "").replace("\r", ""),
                                   validate=True).decode("utf-8")
        except (ValueError, UnicodeDecodeError) as error:
            raise EvidenceUnavailable("invalid_codeowners", classification="incomplete_evidence",
                                     stage="code_owners",
                                     detail="CODEOWNERS is not valid base64/UTF-8") from None
        return _parse_codeowners(raw, changed_paths)
    raise EvidenceUnavailable("codeowners_missing", classification="incomplete_evidence",
                             stage="code_owners",
                             detail="CODEOWNERS is required but not found; fail closed")


def _pattern_regex(pattern: str) -> re.Pattern[str]:
    if not pattern:
        raise EvidenceUnavailable("invalid_codeowners", classification="incomplete_evidence",
                                 stage="code_owners", detail="CODEOWNERS has an empty pattern")
    if pattern == "/":
        return re.compile(r"^[^/]+$")
    if "[" in pattern or "{" in pattern or "\\" in pattern:
        raise EvidenceUnavailable("unsupported_codeowners_pattern",
                                 classification="incomplete_evidence", stage="code_owners",
                                 detail=f"Unsupported CODEOWNERS pattern {pattern!r}; fail closed")
    anchored = pattern.startswith("/")
    body = pattern[1:] if anchored else pattern
    directory = body.endswith("/")
    if directory:
        body = body[:-1]
    parts: list[str] = []
    index = 0
    while index < len(body):
        char = body[index]
        if char == "*":
            if index + 1 < len(body) and body[index + 1] == "*":
                parts.append(".*")
                index += 2
                continue
            parts.append("[^/]*")
        elif char == "?":
            parts.append("[^/]")
        else:
            parts.append(re.escape(char))
        index += 1
    regex = "^" + "".join(parts) + ("/.*$" if directory else "$")
    if not anchored:
        regex = "(?s:.*/)?" + regex[1:]
    return re.compile(regex)


def _parse_codeowners(content: str, changed_paths: Sequence[str]) -> dict[str, frozenset[str]]:
    rules: list[tuple[re.Pattern[str], frozenset[str]]] = []
    for raw_line in content.splitlines():
        line = raw_line.strip()
        if not line or line.startswith("#"):
            continue
        tokens = line.split()
        owners: list[str] = []
        patterns: list[str] = []
        for token in tokens:
            if token.startswith("@"):
                owner = token[1:].strip()
                if owner:
                    owners.append(owner)
            else:
                patterns.append(token)
        if not owners or not patterns:
            raise EvidenceUnavailable("invalid_codeowners", classification="incomplete_evidence",
                                     stage="code_owners",
                                     detail="CODEOWNERS line needs owners and a pattern")
        for pattern in patterns:
            rules.append((_pattern_regex(pattern), frozenset(owners)))
    result: dict[str, frozenset[str]] = {}
    for path in changed_paths:
        matched_owners: frozenset[str] = frozenset()
        for regex, rule_owners in rules:
            if regex.match(path):
                matched_owners = rule_owners
        if matched_owners:
            result[path] = matched_owners
    return result


def _resolve_eligible_reviewers(api: Any, repository: str, base_branch: str,
                               review_conditions: dict[str, Any],
                               changed_paths: Sequence[str]
                               ) -> tuple[frozenset[str], dict[str, frozenset[str]], dict[str, frozenset[str]]]:
    users = set(review_conditions.get("allowed_reviewers") or ())
    for team in sorted(set(review_conditions.get("allowed_teams") or ())):
        users |= _team_members(api, repository, team)
    code_owners_raw: dict[str, frozenset[str]] = {}
    if review_conditions.get("require_code_owner_review"):
        code_owners_raw = _load_code_owners(api, repository, base_branch, changed_paths)
    code_owner_users: dict[str, frozenset[str]] = {}
    for path, owners in code_owners_raw.items():
        resolved: set[str] = set()
        for owner in owners:
            if "/" in owner:
                resolved |= _team_members(api, repository, owner)
            else:
                resolved.add(owner)
        code_owner_users[path] = frozenset(resolved)
        users |= resolved
    return frozenset(users), code_owner_users, code_owners_raw


def _assess_reviews(reviews: Sequence[Any], review_conditions: Mapping[str, Any],
                   eligible_reviewers: frozenset[str],
                   code_owner_users: Mapping[str, frozenset[str]],
                   expected_head: str, changed_paths: Sequence[str]
                   ) -> dict[str, Any]:
    required_count = int(review_conditions.get("required_approving_review_count") or 0)
    require_code_owner = bool(review_conditions.get("require_code_owner_review"))
    allowed_users = set(review_conditions.get("allowed_reviewers") or ())
    allowed_teams = set(review_conditions.get("allowed_teams") or ())
    reviewers: set[str] = set()
    latest: dict[str, tuple[tuple[str, int], dict[str, Any]]] = {}
    for review in reviews:
        if not isinstance(review, dict):
            raise EvidenceUnavailable("invalid_review", classification="incomplete_evidence",
                                     stage="reviews", detail="Review entry is not an object")
        user = review.get("user") or {}
        login = user.get("login") if isinstance(user, dict) else None
        state = review.get("state")
        if not isinstance(login, str) or not login or state not in (
                "APPROVED", "CHANGES_REQUESTED", "COMMENTED", "DISMISSED", "PENDING"):
            raise EvidenceUnavailable("invalid_review", classification="incomplete_evidence",
                                     stage="reviews", detail="Review has an invalid user/state")
        if state in ("PENDING",) or review.get("draft") is True:
            continue
        if state == "COMMENTED":
            # A comment does not change the review decision.
            continue
        submitted = review.get("submitted_at") or ""
        rank = (submitted, review.get("id") or 0)
        if login not in latest or rank > latest[login][0]:
            latest[login] = (rank, review)
        reviewers.add(login)

    approvers: set[str] = set()
    stale: set[str] = set()
    dismissed: set[str] = set()
    changes: set[str] = set()
    for login, (_rank, review) in latest.items():
        state = review.get("state")
        commit_id = review.get("commit_id") or ""
        if state == "APPROVED":
            if commit_id == expected_head:
                approvers.add(login)
            else:
                stale.add(login)
        elif state == "CHANGES_REQUESTED":
            changes.add(login)
        elif state == "DISMISSED":
            dismissed.add(login)

    if eligible_reviewers:
        eligible = set(eligible_reviewers)
        basis = "resolved_allowed_or_code_owners"
    elif not (allowed_users or allowed_teams or require_code_owner):
        eligible = set(reviewers)
        basis = "review_authors_default"
    else:
        eligible = set(eligible_reviewers)
        basis = "resolved_allowed_or_code_owners"

    eligible_approvals = {login for login in approvers if login in eligible}
    code_owner_required = require_code_owner and bool(code_owner_users)
    code_owner_approvals = {
        login for login in eligible_approvals
        if any(login in owners for owners in code_owner_users.values())
    } if code_owner_required else set()
    satisfied = (
        len(eligible_approvals) >= required_count
        and not changes
        and (not code_owner_required or bool(code_owner_approvals))
    )
    return {
        "required_approving_review_count": required_count,
        "approvals": tuple(sorted(eligible_approvals)),
        "dismissed_approvals": tuple(sorted(dismissed)),
        "stale_approvals": tuple(sorted(stale)),
        "changes_requested": tuple(sorted(changes)),
        "eligible_reviewers": tuple(sorted(eligible)),
        "eligible_basis": basis,
        "code_owner_approvals": tuple(sorted(code_owner_approvals)),
        "code_owner_review_required": code_owner_required,
        "required_reviews_satisfied": satisfied,
        "reviews_verified": True,
    }


def _check_sources(check_runs: Sequence[Any], required_checks: Mapping[str, int | None],
                  expected_head: str
                  ) -> tuple[dict[str, dict[str, Any]], dict[str, str], bool, tuple[Mapping[str, Any], ...]]:
    latest: dict[str, tuple[tuple[Any, ...], Mapping[str, Any]]] = {}
    for run in check_runs:
        if not isinstance(run, dict):
            raise EvidenceUnavailable("invalid_check_run", classification="incomplete_evidence",
                                     stage="check_runs", detail="Check-run entry is not an object")
        if run.get("head_sha") != expected_head:
            raise EvidenceUnavailable(
                "stale_check_evidence", classification="stale_evidence", stage="check_runs",
                candidate_sha=expected_head,
                detail="A check run does not match the exact candidate head")
        name = run.get("name")
        if not isinstance(name, str) or not name:
            raise EvidenceUnavailable("invalid_check_run", classification="incomplete_evidence",
                                     stage="check_runs", detail="Check run has no name")
        rank = (run.get("started_at") or "", run.get("completed_at") or "", run.get("id") or 0)
        if name not in latest or rank > latest[name][0]:
            latest[name] = (rank, run)
    sources: dict[str, dict[str, Any]] = {}
    success: dict[str, str] = {}
    verified = True
    for name in sorted(required_checks):
        run = latest.get(name)
        if run is None:
            raise EvidenceUnavailable(
                "required_check_missing", classification="incomplete_evidence",
                stage="check_runs", candidate_sha=expected_head,
                detail=f"Required check {name!r} has no run for the exact head")
        actual = run[1]
        conclusion = actual.get("conclusion")
        app = actual.get("app") or {}
        app_id = app.get("id") if isinstance(app, dict) else None
        expected_app = required_checks.get(name)
        if expected_app is not None and app_id != expected_app:
            verified = False
        if conclusion != "success":
            verified = False
        sources[name] = {
            "check_run_id": actual.get("id"),
            "name": name,
            "head_sha": actual.get("head_sha"),
            "conclusion": conclusion,
            "app_id": app_id,
            "app_slug": app.get("slug") if isinstance(app, dict) else None,
            "details_url": actual.get("details_url"),
            "started_at": actual.get("started_at"),
            "completed_at": actual.get("completed_at"),
        }
        success[name] = "success" if conclusion == "success" else str(conclusion or "unknown")
    return sources, success, verified, tuple(run for _rank, run in latest.values())


def _workflow_runs(workflow_runs: Sequence[Any], expected_head: str
                  ) -> tuple[tuple[Mapping[str, Any], ...], bool]:
    runs: list[dict[str, Any]] = []
    for run in workflow_runs:
        if not isinstance(run, dict):
            raise EvidenceUnavailable("invalid_workflow_run", classification="incomplete_evidence",
                                     stage="workflow_runs", detail="Workflow run entry is not an object")
        if run.get("head_sha") != expected_head:
            raise EvidenceUnavailable(
                "stale_workflow_evidence", classification="stale_evidence",
                stage="workflow_runs", candidate_sha=expected_head,
                detail="A workflow run does not match the exact candidate head")
        runs.append({
            "id": run.get("id"),
            "name": run.get("name"),
            "path": run.get("path"),
            "head_sha": run.get("head_sha"),
            "conclusion": run.get("conclusion"),
            "status": run.get("status"),
            "run_started_at": run.get("run_started_at"),
            "updated_at": run.get("updated_at"),
        })
    return tuple(runs), True


def collect_evidence(api: Any, *, repository: str, pr_number: int, expected_head_sha: str,
                    expected_base_sha: str, expected_checks: Any, installation: Any,
                    permissions: Any, recovery_check: Callable[[str, str, str], Mapping[str, Any]] | None = None,
                    dependency_plan: DependencyPlan | None = None, now: float | None = None
                    ) -> LiveEvidence:
    """Collect complete, exact-candidate GitHub evidence; fail closed on any gap."""
    expected_checks = _validate_inputs(repository, pr_number, expected_head_sha, expected_base_sha,
                                      expected_checks)
    installation_id = _validate_installation(installation)
    _validate_permissions(permissions)
    collected_at = time.time() if now is None else float(now)

    repo = _get(api, f"/repos/{repository}", stage="repository",
                missing_scope="metadata: read")
    repository_id = _verify_repo(repository, repo)
    default_branch = repo["default_branch"]
    pr = _verify_pr(_get(api, f"/repos/{repository}/pulls/{pr_number}", stage="pull_request",
                        missing_scope="pull_requests: read"),
                   expected_head_sha, expected_base_sha)
    base_branch = pr["base"].get("ref") if isinstance(pr.get("base"), dict) else None
    if not isinstance(base_branch, str) or not base_branch:
        raise EvidenceUnavailable("invalid_base_branch", classification="invalid_identity",
                                 stage="pull_request", detail="Pull request base branch is missing")

    head_commit = _get(api, f"/repos/{repository}/git/commits/{expected_head_sha}",
                      stage="commit", missing_scope="contents: read")
    base_commit = _get(api, f"/repos/{repository}/git/commits/{expected_base_sha}",
                      stage="commit", missing_scope="contents: read")
    head_tree = _verify_commit(head_commit, expected_head_sha, "head")
    base_tree = _verify_commit(base_commit, expected_base_sha, "base")

    compare = _get(api, f"/repos/{repository}/compare/{expected_base_sha}...{expected_head_sha}",
                  stage="compare", missing_scope="contents: read")
    compare_status, merge_base = _verify_compare(compare, expected_base_sha, expected_head_sha)

    files = _get_all(api, f"/repos/{repository}/pulls/{pr_number}/files?per_page=100",
                    stage="changed_paths", missing_scope="pull_requests: read")
    changed_paths = _changed_paths(files, pr.get("changed_files"))

    rulesets, protection, required_check_sources, review_conditions = _load_policy(
        api, repository, base_branch)
    required_check_names = frozenset(required_check_sources)
    if required_check_names != expected_checks:
        raise EvidenceUnavailable(
            "required_checks_mismatch", classification="incomplete_evidence", stage="rulesets",
            candidate_sha=expected_head_sha,
            detail=(f"Rulesets/protection require {sorted(required_check_names)!r}; "
                    f"job expects {sorted(expected_checks)!r}"))

    eligible, code_owner_users, code_owners_raw = _resolve_eligible_reviewers(
        api, repository, base_branch, review_conditions, changed_paths)
    reviews = _get_all(api, f"/repos/{repository}/pulls/{pr_number}/reviews?per_page=100",
                      stage="reviews", missing_scope="pull_requests: read")
    review_result = _assess_reviews(reviews, review_conditions, eligible, code_owner_users,
                                   expected_head_sha, changed_paths)
    review_conditions = dict(review_conditions)
    review_conditions.update({
        "eligible_basis": review_result["eligible_basis"],
        "code_owner_review_required": review_result["code_owner_review_required"],
        "code_owner_approvals": list(review_result["code_owner_approvals"]),
        "code_owners": {path: sorted(owners) for path, owners in code_owners_raw.items()},
    })

    check_runs = _get_all(
        api, f"/repos/{repository}/commits/{expected_head_sha}/check-runs?per_page=100",
        stage="check_runs", key="check_runs", missing_scope="checks: read")
    check_sources, required_checks, check_sources_verified, _latest_runs = _check_sources(
        check_runs, required_check_sources, expected_head_sha)
    workflow_runs, workflow_runs_verified = _workflow_runs(
        _get_all(api, f"/repos/{repository}/actions/runs?head_sha={expected_head_sha}&per_page=100",
                 stage="workflow_runs", key="workflow_runs", missing_scope="actions: read"),
        expected_head_sha)

    default_tip = _get(api, f"/repos/{repository}/git/refs/heads/{default_branch.replace('/', '%2F')}",
                      stage="branch", missing_scope="metadata: read")
    default_tip_sha = (default_tip.get("object") or {}).get("sha") \
        if isinstance(default_tip, dict) else None
    if not _sha(default_tip_sha):
        raise EvidenceUnavailable("invalid_default_tip", classification="incomplete_evidence",
                                 stage="branch", detail="Default branch tip is missing or malformed")
    assert isinstance(default_tip_sha, str)
    base_branch_tip = _get(api, f"/repos/{repository}/branches/{base_branch.replace('/', '%2F')}",
                          stage="branch", missing_scope="contents: read")
    base_branch_tip_sha = (base_branch_tip.get("commit") or {}).get("sha") \
        if isinstance(base_branch_tip, dict) else None
    if not _sha(base_branch_tip_sha):
        raise EvidenceUnavailable("invalid_base_tip", classification="incomplete_evidence",
                                 stage="branch", detail="Base branch tip is missing or malformed")
    assert isinstance(base_branch_tip_sha, str)

    if recovery_check is None:
        recovery_verified = False
        recovery_readiness: dict[str, Any] = {"verified": False, "reason": "no_recovery_check"}
    else:
        try:
            recovery_result = recovery_check(repository, expected_head_sha, expected_base_sha)
        except Exception as error:  # the probe is trusted code; fail closed without its details
            recovery_verified = False
            recovery_readiness = {"verified": False, "reason": "recovery_check_failed",
                                 "error_type": type(error).__name__}
        else:
            if not isinstance(recovery_result, Mapping) or recovery_result.get("verified") is not True:
                recovery_verified = False
                recovery_readiness = dict(recovery_result) if isinstance(recovery_result, Mapping) \
                    else {"verified": False, "reason": "recovery_check_result_invalid"}
            else:
                recovery_verified = True
                recovery_readiness = dict(recovery_result)

    if dependency_plan is None:
        dependencies_satisfied = False
        dependency_order: tuple[str, ...] = ()
        blocked_by: tuple[str, ...] = ()
        dependency_reason = "no_dependency_plan"
    else:
        dependencies_satisfied = bool(dependency_plan.satisfied)
        dependency_order = tuple(dependency_plan.order)
        blocked_by = tuple(dependency_plan.blocked_by)
        dependency_reason = dependency_plan.reason

    mergeable = pr.get("mergeable") is True and pr.get("mergeable_state") not in (
        "dirty", "blocked", "draft", "unknown")
    return LiveEvidence(
        repository=repository,
        repository_id=repository_id,
        default_branch=default_branch,
        default_tip_sha=default_tip_sha,
        installation_id=installation_id,
        permissions=dict(permissions),
        read_only_verified=True,
        head_sha=expected_head_sha,
        base_sha=expected_base_sha,
        head_tree_sha=head_tree,
        base_tree_sha=base_tree,
        base_branch=base_branch,
        base_branch_tip_sha=base_branch_tip_sha,
        base_is_current=base_branch_tip_sha == expected_base_sha,
        base_branch_is_default=base_branch == default_branch,
        merge_base_sha=merge_base,
        compare_status=compare_status,
        trees_verified=True,
        merge_base_verified=True,
        changed_paths=changed_paths,
        changed_files_reported=int(pr.get("changed_files") or 0),
        changed_paths_complete=True,
        required_checks=required_checks,
        expected_checks=frozenset(expected_checks),
        check_head_sha=expected_head_sha,
        check_sources=check_sources,
        check_runs=tuple(check_runs),
        check_sources_verified=check_sources_verified,
        workflow_runs=workflow_runs,
        workflow_runs_verified=workflow_runs_verified,
        required_reviews_satisfied=bool(review_result["required_reviews_satisfied"]),
        review_conditions=review_conditions,
        reviews_verified=bool(review_result["reviews_verified"]),
        eligible_reviewers=review_result["eligible_reviewers"],
        approvals=review_result["approvals"],
        dismissed_approvals=review_result["dismissed_approvals"],
        stale_approvals=review_result["stale_approvals"],
        changes_requested=review_result["changes_requested"],
        branch_protection_verified=True,
        branch_protection_enabled=protection is not None,
        branch_protection=protection or {},
        rulesets_verified=True,
        rulesets=rulesets,
        mergeable=mergeable,
        mergeable_state=str(pr.get("mergeable_state") or ""),
        draft=pr.get("draft") is True,
        dependencies_satisfied=dependencies_satisfied,
        dependency_order=dependency_order,
        blocked_by=blocked_by,
        dependency_reason=dependency_reason,
        recovery_verified=recovery_verified,
        recovery_readiness=recovery_readiness,
        evidence_trusted=True,
        collected_at=collected_at,
        expected_head_sha=expected_head_sha,
        expected_base_sha=expected_base_sha,
    )


def collect_with_app(app: Any, *, repository: str, pr_number: int, expected_head_sha: str,
                    expected_base_sha: str, expected_checks: Any,
                    recovery_check: Callable[[str, str, str], Mapping[str, Any]] | None = None,
                    dependency_plan: DependencyPlan | None = None,
                    now: float | None = None) -> LiveEvidence:
    """Authenticate with the existing GitHub App and collect exact-candidate evidence."""
    try:
        _app, installation = app.identify()
    except Blocked as error:
        raise EvidenceUnavailable(
            "app_authentication", classification="authentication_failure", stage="app_identify",
            detail=str(error)) from None
    try:
        api = app.token(repository, EVIDENCE_READ)
    except Blocked as error:
        raise EvidenceUnavailable(
            "app_token_permissions", classification="missing_permission", stage="app_token",
            missing_scope=", ".join(sorted(EVIDENCE_READ)), detail=str(error)) from None
    return collect_evidence(
        api, repository=repository, pr_number=pr_number,
        expected_head_sha=expected_head_sha, expected_base_sha=expected_base_sha,
        expected_checks=expected_checks, installation=installation,
        permissions=EVIDENCE_READ, recovery_check=recovery_check,
        dependency_plan=dependency_plan, now=now)


def _to_v1(live: LiveEvidence) -> Evidence:
    return Evidence(
        live.head_sha, live.base_sha, dict(live.required_checks),
        live.required_reviews_satisfied, live.branch_protection_verified,
        live.mergeable, live.recovery_verified, live.evidence_trusted,
        live.expected_checks, live.check_head_sha, live.changed_paths_complete)


def guardian_assess(candidate: Candidate, live: LiveEvidence, *,
                   require_current_base: bool = False,
                   require_default_base: bool = False,
                   require_workflow_evidence: bool = True,
                   require_dependencies: bool = True,
                   require_recovery: bool = True,
                   now: float | None = None,
                   max_evidence_age_seconds: float | None = None) -> GuardianDecision:
    """Compose the V1 side-effect-free eligibility decision with the V2 live gates.

    The V1 decision is evaluated on the live changed paths, never on candidate-only
    paths.  The candidate must name exactly the live inventory; otherwise the
    candidate could hide a sensitive path from its own classification.
    """
    reasons: list[str] = []
    live_candidate = Candidate(candidate.repository, candidate.head_sha, candidate.base_sha,
                              candidate.categories, live.changed_paths)
    v1 = assess(live_candidate, _to_v1(live))
    if not v1.eligible:
        reasons.extend(v1.reasons)
    if set(candidate.changed_paths) != set(live.changed_paths):
        reasons.append("change_scope_mismatch")
    if live.draft:
        reasons.append("draft_candidate")
    if not live.read_only_verified:
        reasons.append("authorized_scope_not_verified")
    if not live.rulesets_verified:
        reasons.append("rulesets_not_verified")
    if not live.reviews_verified:
        reasons.append("review_conditions_not_verified")
    if not live.check_sources_verified:
        reasons.append("check_sources_not_verified")
    if require_workflow_evidence and not live.workflow_runs_verified:
        reasons.append("workflow_conclusions_not_verified")
    if not live.trees_verified:
        reasons.append("tree_identity_not_verified")
    if not live.merge_base_verified:
        reasons.append("merge_base_not_verified")
    if live.compare_status not in ("ahead", "identical"):
        reasons.append("base_not_ancestor")
    if require_current_base and not live.base_is_current:
        reasons.append("base_not_current")
    if require_default_base and not live.base_branch_is_default:
        reasons.append("base_branch_not_default")
    if require_dependencies and not live.dependencies_satisfied:
        reasons.append("dependency_order_not_satisfied")
    if require_recovery and not live.recovery_verified:
        reasons.append("recovery_not_verified")
    if now is not None and max_evidence_age_seconds is not None:
        if float(now) - live.collected_at > float(max_evidence_age_seconds):
            reasons.append("evidence_stale")
    # V1 also requires recovery and exact checks; dedupe while preserving order.
    return GuardianDecision(
        eligible=not reasons,
        risk=v1.risk,
        reasons=tuple(dict.fromkeys(reasons)),
        v1=v1,
        live=live,
    )