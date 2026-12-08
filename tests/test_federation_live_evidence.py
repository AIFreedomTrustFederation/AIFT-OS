"""Regression tests for the trusted live GitHub evidence collector and V2 guardian."""
import base64
import contextlib
import io
import json
import unittest
from dataclasses import replace
from unittest import mock
from urllib.error import HTTPError
from urllib.parse import parse_qs, urlsplit

from federation_automation import core
from federation_automation import service
from federation_automation.continuity import Candidate
from federation_automation.live_evidence import (
    EVIDENCE_READ, DependencyPlan, EvidenceUnavailable, GuardianDecision, LiveEvidence,
    _api_error, _parse_codeowners, _pattern_regex, collect_evidence, collect_with_app,
    guardian_assess,
)

REPO = "AIFreedomTrustFederation/AIFT-OS"
HEAD = "a" * 40
BASE = "b" * 40
HEAD_TREE = "c" * 40
BASE_TREE = "d" * 40
OTHER = "e" * 40
NOW = 1000.0


class FakeAPI:
    def __init__(self, routes, errors=None):
        self.routes = routes
        self.errors = errors or {}
        self.calls = []

    def request_detail(self, method, path):
        self.calls.append((method, path))
        if method != "GET":
            raise AssertionError(f"non-GET request: {method} {path}")
        parsed = urlsplit(path)
        route = parsed.path
        page = int(parse_qs(parsed.query).get("page", ["1"])[0])
        if route in self.errors:
            raise self.errors[route]
        handler = self.routes.get(route)
        if handler is None:
            raise AssertionError(f"unexpected route {route}")
        if callable(handler):
            return 200, {}, handler(page)
        return 200, {}, handler

    def request(self, method, path):
        _status, _headers, payload = self.request_detail(method, path)
        return payload


def _ruleset(*, required_checks=("test",), required_reviews=1, allowed_reviewers=("reviewer",),
             allowed_teams=(), require_code_owner=False, code_owners=None,
             enforcement="active"):
    rules = [
        {"type": "required_status_checks", "parameters": {
            "required_status_checks": [
                {"context": context, "integration_id": 15368} for context in required_checks
            ]}},
        {"type": "pull_request", "parameters": {
            "required_approving_review_count": required_reviews,
            "dismiss_stale_reviews_on_push": False,
            "require_code_owner_review": require_code_owner,
            "required_review_thread_resolution": False,
            "allowed_reviewers": [{"type": "User", "slug": login} for login in allowed_reviewers],
            "allowed_teams": [{"type": "Team", "slug": team} for team in allowed_teams],
        }},
    ]
    if code_owners is not None:
        content = base64.b64encode(code_owners.encode()).decode()
        # The collector reads CODEOWNERS via the contents API; the route is added by the caller.
    return {
        "id": 1, "name": "Protect main", "target": "branch", "enforcement": enforcement,
        "conditions": {"ref_name": {"include": ["~DEFAULT_BRANCH"], "exclude": []}},
        "rules": rules,
    }


def _routes(*, files=None, pr=None, check_runs=None, reviews=None, ruleset=None,
            base_tip=BASE, default_tip=BASE, codeowners=None, rulesets=None,
            team_members=None, protection_404=True):
    files = [{"filename": "docs/guide.md", "previous_filename": None}] if files is None else files
    pr = {
        "number": 7,
        "head": {"sha": HEAD},
        "base": {"sha": BASE, "ref": "main"},
        "draft": False,
        "mergeable": True,
        "mergeable_state": "clean",
        "merge_base_sha": BASE,
        "changed_files": len(files),
        "body": "candidate-controlled body must not be used",
    } if pr is None else pr
    ruleset = _ruleset() if ruleset is None else ruleset
    routes = {
        f"/repos/{REPO}": {"id": 42, "full_name": REPO, "default_branch": "main"},
        f"/repos/{REPO}/pulls/7": pr,
        f"/repos/{REPO}/git/commits/{HEAD}": {"sha": HEAD, "tree": {"sha": HEAD_TREE}},
        f"/repos/{REPO}/git/commits/{BASE}": {"sha": BASE, "tree": {"sha": BASE_TREE}},
        f"/repos/{REPO}/compare/{BASE}...{HEAD}": {
            "status": "ahead", "merge_base_commit": {"sha": BASE}, "total_commits": 1,
        },
        f"/repos/{REPO}/pulls/7/files": files,
        f"/repos/{REPO}/rulesets": rulesets if rulesets is not None else [
            {"id": 1, "name": "Protect main", "target": "branch", "enforcement": "active"},
        ],
        f"/repos/{REPO}/rulesets/1/branches/main": ruleset,
        f"/repos/{REPO}/pulls/7/reviews": reviews if reviews is not None else [
            {"id": 301, "user": {"login": "reviewer"}, "state": "APPROVED",
             "submitted_at": "2026-12-08T11:50:00Z", "commit_id": HEAD, "draft": False},
        ],
        f"/repos/{REPO}/commits/{HEAD}/check-runs": check_runs if check_runs is not None else {
            "total_count": 1,
            "check_runs": [{
                "id": 101, "name": "test", "head_sha": HEAD, "conclusion": "success",
                "app": {"id": 15368, "slug": "github-actions"},
                "details_url": "https://example.test/check/101",
                "started_at": "2026-12-08T11:55:00Z",
                "completed_at": "2026-12-08T11:56:00Z",
            }],
        },
        f"/repos/{REPO}/actions/runs": {
            "total_count": 1,
            "workflow_runs": [{
                "id": 201, "name": "CI", "path": ".github/workflows/ci.yml",
                "head_sha": HEAD, "conclusion": "success", "status": "completed",
                "run_started_at": "2026-12-08T11:54:00Z",
                "updated_at": "2026-12-08T11:56:00Z",
            }],
        },
        f"/repos/{REPO}/git/refs/heads/main": {"object": {"sha": default_tip}},
        f"/repos/{REPO}/branches/main": {"commit": {"sha": base_tip}},
    }
    if codeowners is not None:
        import base64 as _base64
        routes[f"/repos/{REPO}/contents/CODEOWNERS"] = {
            "type": "file",
            "content": _base64.b64encode(codeowners.encode()).decode(),
        }
    if team_members is not None:
        routes["/orgs/AIFreedomTrustFederation/teams/team/members"] = team_members
    errors = {}
    if protection_404:
        errors[f"/repos/{REPO}/branches/main/protection"] = core.ApiError(
            404, meta={"status": 404, "headers": {}})
    return routes, errors


def _collect(routes, errors=None, *, expected_checks=("test",), dependency_plan=None,
             recovery_check=None, now=NOW):
    api = FakeAPI(routes, errors)
    return collect_evidence(
        api, repository=REPO, pr_number=7, expected_head_sha=HEAD, expected_base_sha=BASE,
        expected_checks=set(expected_checks),
        installation={"id": 999, "account": {"login": "AIFreedomTrustFederation"}},
        permissions=EVIDENCE_READ, recovery_check=recovery_check,
        dependency_plan=dependency_plan, now=now)


def _eligible_inputs():
    routes, errors = _routes()
    return routes, errors


class CollectorTests(unittest.TestCase):
    def test_complete_exact_evidence_and_guardian_allows(self):
        routes, errors = _eligible_inputs()
        live = _collect(
            routes, errors,
            dependency_plan=DependencyPlan(order=("pr-7",), blocked_by=(), satisfied=True,
                                           reason="ready"),
            recovery_check=lambda repo, head, base: {
                "verified": True, "paused": True, "running_jobs": 0,
            },
        )
        self.assertEqual(live.repository, REPO)
        self.assertEqual(live.repository_id, 42)
        self.assertEqual(live.installation_id, 999)
        self.assertEqual(live.permissions, EVIDENCE_READ)
        self.assertTrue(live.read_only_verified)
        self.assertEqual(live.head_sha, HEAD)
        self.assertEqual(live.base_sha, BASE)
        self.assertEqual(live.head_tree_sha, HEAD_TREE)
        self.assertEqual(live.base_tree_sha, BASE_TREE)
        self.assertEqual(live.merge_base_sha, BASE)
        self.assertEqual(live.compare_status, "ahead")
        self.assertTrue(live.trees_verified)
        self.assertTrue(live.merge_base_verified)
        self.assertEqual(live.changed_paths, ("docs/guide.md",))
        self.assertEqual(live.changed_files_reported, 1)
        self.assertTrue(live.changed_paths_complete)
        self.assertEqual(live.required_checks, {"test": "success"})
        self.assertEqual(live.expected_checks, frozenset({"test"}))
        self.assertEqual(live.check_head_sha, HEAD)
        self.assertEqual(live.check_sources["test"]["check_run_id"], 101)
        self.assertEqual(live.check_sources["test"]["app_id"], 15368)
        self.assertTrue(live.check_sources_verified)
        self.assertEqual(len(live.workflow_runs), 1)
        self.assertEqual(live.workflow_runs[0]["id"], 201)
        self.assertTrue(live.workflow_runs_verified)
        self.assertTrue(live.required_reviews_satisfied)
        self.assertEqual(live.approvals, ("reviewer",))
        self.assertEqual(live.eligible_reviewers, ("reviewer",))
        self.assertEqual(live.dismissed_approvals, ())
        self.assertEqual(live.stale_approvals, ())
        self.assertEqual(live.changes_requested, ())
        self.assertTrue(live.reviews_verified)
        self.assertFalse(live.branch_protection_enabled)
        self.assertTrue(live.branch_protection_verified)
        self.assertTrue(live.rulesets_verified)
        self.assertEqual(len(live.rulesets), 1)
        self.assertTrue(live.rulesets[0]["applicable"])
        self.assertTrue(live.mergeable)
        self.assertEqual(live.mergeable_state, "clean")
        self.assertFalse(live.draft)
        self.assertTrue(live.dependencies_satisfied)
        self.assertEqual(live.dependency_order, ("pr-7",))
        self.assertTrue(live.recovery_verified)
        self.assertTrue(live.recovery_readiness["verified"])
        self.assertTrue(live.evidence_trusted)
        self.assertEqual(live.collected_at, NOW)
        self.assertEqual(live.expected_head_sha, HEAD)
        self.assertEqual(live.expected_base_sha, BASE)
        json.dumps(live.to_dict())

        candidate = Candidate(REPO, HEAD, BASE, frozenset({"documentation"}), ("docs/guide.md",))
        decision = guardian_assess(
            candidate, live, require_current_base=True, require_default_base=True,
            now=NOW + 5, max_evidence_age_seconds=30)
        self.assertTrue(decision.eligible, decision.reasons)
        self.assertEqual(decision.risk, "routine")
        self.assertEqual(decision.reasons, ())
        self.assertTrue(decision.v1.eligible)

    def test_stale_pr_head_fails_closed_before_commits(self):
        routes, errors = _routes(pr={"number": 7, "head": {"sha": OTHER},
                                    "base": {"sha": BASE, "ref": "main"},
                                    "draft": False, "mergeable": True,
                                    "mergeable_state": "clean", "changed_files": 1})
        api = FakeAPI(routes, errors)
        with self.assertRaises(EvidenceUnavailable) as caught:
            collect_evidence(
                api, repository=REPO, pr_number=7, expected_head_sha=HEAD,
                expected_base_sha=BASE, expected_checks={"test"},
                installation={"id": 999, "account": {"login": "AIFreedomTrustFederation"}},
                permissions=EVIDENCE_READ, now=NOW)
        self.assertEqual(caught.exception.reason, "stale_commit_evidence")
        self.assertEqual(caught.exception.classification, "stale_evidence")
        self.assertTrue(any("/pulls/7" in path for _method, path in api.calls))
        self.assertFalse(any("git/commits" in path for _method, path in api.calls))

    def test_incomplete_changed_path_inventory_fails_closed(self):
        routes, errors = _routes(files=[{"filename": "docs/one.md", "previous_filename": None}],
                                pr={"number": 7, "head": {"sha": HEAD},
                                    "base": {"sha": BASE, "ref": "main"}, "draft": False,
                                    "mergeable": True, "mergeable_state": "clean",
                                    "changed_files": 2})
        with self.assertRaises(EvidenceUnavailable) as caught:
            _collect(routes, errors)
        self.assertEqual(caught.exception.reason, "changed_paths_incomplete")
        self.assertEqual(caught.exception.classification, "incomplete_evidence")

    def test_missing_required_check_fails_closed(self):
        routes, errors = _routes(check_runs={
            "total_count": 1,
            "check_runs": [{"id": 102, "name": "other", "head_sha": HEAD,
                           "conclusion": "success", "app": {"id": 15368}}],
        })
        with self.assertRaises(EvidenceUnavailable) as caught:
            _collect(routes, errors)
        self.assertEqual(caught.exception.reason, "required_check_missing")
        self.assertEqual(caught.exception.classification, "incomplete_evidence")

    def test_failed_required_check_is_policy_rejection(self):
        routes, errors = _routes(check_runs={
            "total_count": 1,
            "check_runs": [{"id": 101, "name": "test", "head_sha": HEAD,
                           "conclusion": "failure", "app": {"id": 15368}}],
        })
        live = _collect(routes, errors)
        self.assertEqual(live.required_checks, {"test": "failure"})
        self.assertFalse(live.check_sources_verified)
        candidate = Candidate(REPO, HEAD, BASE, frozenset({"documentation"}), ("docs/guide.md",))
        decision = guardian_assess(candidate, live)
        self.assertFalse(decision.eligible)
        self.assertIn("required_checks_not_verified", decision.reasons)
        self.assertIn("check_sources_not_verified", decision.reasons)

    def test_check_from_wrong_head_is_stale(self):
        routes, errors = _routes(check_runs={
            "total_count": 1,
            "check_runs": [{"id": 101, "name": "test", "head_sha": OTHER,
                           "conclusion": "success", "app": {"id": 15368}}],
        })
        with self.assertRaises(EvidenceUnavailable) as caught:
            _collect(routes, errors)
        self.assertEqual(caught.exception.reason, "stale_check_evidence")
        self.assertEqual(caught.exception.classification, "stale_evidence")

    def test_ruleset_expected_checks_mismatch_fails_closed(self):
        routes, errors = _routes(ruleset=_ruleset(required_checks=("test", "bootstrap")))
        with self.assertRaises(EvidenceUnavailable) as caught:
            _collect(routes, errors, expected_checks=("test",))
        self.assertEqual(caught.exception.reason, "required_checks_mismatch")
        self.assertEqual(caught.exception.classification, "incomplete_evidence")

    def test_inaccessible_rulesets_are_missing_permission_not_no_restriction(self):
        routes, errors = _routes()
        errors[f"/repos/{REPO}/rulesets"] = core.ApiError(
            403, meta={"status": 403, "headers": {}})
        with self.assertRaises(EvidenceUnavailable) as caught:
            _collect(routes, errors)
        self.assertEqual(caught.exception.classification, "missing_permission")
        self.assertEqual(caught.exception.reason, "permission_or_api_forbidden")
        self.assertEqual(caught.exception.missing_scope, "administration: read")
        self.assertFalse(caught.exception.retryable)

    def test_rate_limit_is_distinguished_and_retryable(self):
        routes, errors = _routes()
        errors[f"/repos/{REPO}/rulesets"] = core.ApiError(
            403, meta={"status": 403,
                       "headers": {"X-RateLimit-Remaining": "0"}})
        with self.assertRaises(EvidenceUnavailable) as caught:
            _collect(routes, errors)
        self.assertEqual(caught.exception.classification, "rate_limited")
        self.assertEqual(caught.exception.reason, "rate_limited")
        self.assertTrue(caught.exception.retryable)

    def test_server_error_is_retryable(self):
        routes, errors = _routes()
        errors[f"/repos/{REPO}/rulesets"] = core.ApiError(
            500, meta={"status": 500, "headers": {}})
        with self.assertRaises(EvidenceUnavailable) as caught:
            _collect(routes, errors)
        self.assertEqual(caught.exception.classification, "api_error")
        self.assertTrue(caught.exception.retryable)

    def test_permissions_and_installation_must_be_exact(self):
        routes, errors = _routes()
        api = FakeAPI(routes, errors)
        with self.assertRaises(EvidenceUnavailable) as caught:
            collect_evidence(
                api, repository=REPO, pr_number=7, expected_head_sha=HEAD,
                expected_base_sha=BASE, expected_checks={"test"},
                installation={"id": 999, "account": {"login": "AIFreedomTrustFederation"}},
                permissions={"contents": "write"}, now=NOW)
        self.assertEqual(caught.exception.reason, "unauthorized_scope")
        self.assertEqual(caught.exception.classification, "security_rejection")
        self.assertEqual(api.calls, [])

        with self.assertRaises(EvidenceUnavailable) as caught:
            collect_evidence(
                api, repository=REPO, pr_number=7, expected_head_sha=HEAD,
                expected_base_sha=BASE, expected_checks={"test"},
                installation={"id": 999, "account": {"login": "OtherOrg"}},
                permissions=EVIDENCE_READ, now=NOW)
        self.assertEqual(caught.exception.reason, "installation_scope_mismatch")
        self.assertEqual(caught.exception.classification, "security_rejection")

    def test_pagination_completes_inventory(self):
        files = [{"filename": f"docs/file-{index:03d}.md", "previous_filename": None}
                 for index in range(1, 101)]
        files.append({"filename": "docs/file-101.md", "previous_filename": None})
        routes, errors = _routes(
            files=files,
            pr={"number": 7, "head": {"sha": HEAD}, "base": {"sha": BASE, "ref": "main"},
               "draft": False, "mergeable": True, "mergeable_state": "clean",
               "changed_files": 101},
        )
        api = FakeAPI(routes, errors)
        routes[f"/repos/{REPO}/pulls/7/files"] = lambda page: (
            files[:100] if page == 1 else files[100:]
        )
        live = _collect(routes, errors)
        self.assertEqual(len(live.changed_paths), 101)
        self.assertTrue(live.changed_paths_complete)
        self.assertEqual(live.changed_paths[-1], "docs/file-101.md")

    def test_draft_and_missing_dependencies_or_recovery_are_rejections(self):
        routes, errors = _routes(pr={"number": 7, "head": {"sha": HEAD},
                                    "base": {"sha": BASE, "ref": "main"}, "draft": True,
                                    "mergeable": True, "mergeable_state": "clean",
                                    "changed_files": 1})
        live = _collect(routes, errors)
        self.assertTrue(live.draft)
        candidate = Candidate(REPO, HEAD, BASE, frozenset({"documentation"}), ("docs/guide.md",))
        self.assertIn("draft_candidate", guardian_assess(candidate, live).reasons)

        live = _collect(routes, errors,
                        dependency_plan=DependencyPlan(order=("pr-7",), satisfied=True,
                                                       reason="ready"))
        self.assertFalse(live.recovery_verified)
        self.assertIn("recovery_not_verified", guardian_assess(candidate, live).reasons)

        live = _collect(routes, errors, recovery_check=lambda *args: {"verified": True})
        self.assertFalse(live.dependencies_satisfied)
        self.assertIn("dependency_order_not_satisfied", guardian_assess(candidate, live).reasons)

    def test_candidate_cannot_hide_a_sensitive_path(self):
        routes, errors = _routes(files=[
            {"filename": "docs/guide.md", "previous_filename": None},
            {"filename": "federation_automation/core.py", "previous_filename": None},
        ])
        live = _collect(routes, errors)
        candidate = Candidate(REPO, HEAD, BASE, frozenset({"documentation"}),
                              ("docs/guide.md",))
        decision = guardian_assess(candidate, live)
        self.assertFalse(decision.eligible)
        self.assertIn("change_scope_mismatch", decision.reasons)
        self.assertIn("human_review_required_for_sensitive_change", decision.reasons)

    def test_guardian_base_and_evidence_age_gates(self):
        routes, errors = _routes()
        live = _collect(routes, errors,
                        dependency_plan=DependencyPlan(order=("pr-7",), satisfied=True,
                                                       reason="ready"),
                        recovery_check=lambda *args: {"verified": True})
        candidate = Candidate(REPO, HEAD, BASE, frozenset({"documentation"}), ("docs/guide.md",))
        self.assertTrue(guardian_assess(candidate, live, require_current_base=True,
                                       require_default_base=True).eligible)
        self.assertIn("base_not_current",
                      guardian_assess(candidate, replace(live, base_is_current=False),
                                     require_current_base=True).reasons)
        self.assertIn("base_branch_not_default",
                      guardian_assess(candidate, replace(live, base_branch_is_default=False),
                                     require_default_base=True).reasons)
        self.assertIn("evidence_stale",
                      guardian_assess(candidate, live, now=NOW + 31,
                                      max_evidence_age_seconds=30).reasons)
        self.assertIn("untrusted_evidence",
                      guardian_assess(candidate, replace(live, evidence_trusted=False)).reasons)

    def test_code_owner_and_team_eligibility(self):
        routes, errors = _routes(
            ruleset=_ruleset(required_reviews=1, require_code_owner=True),
            codeowners="# owners\n/docs/ @reviewer\n",
        )
        live = _collect(routes, errors)
        self.assertTrue(live.required_reviews_satisfied)
        self.assertEqual(live.approvals, ("reviewer",))
        self.assertEqual(live.review_conditions["code_owner_approvals"], ["reviewer"])
        self.assertTrue(live.review_conditions["code_owner_review_required"])

        routes, errors = _routes(
            ruleset=_ruleset(allowed_reviewers=(), allowed_teams=("AIFreedomTrustFederation/team",)),
            team_members=[{"login": "reviewer", "type": "User"}],
        )
        live = _collect(routes, errors)
        self.assertIn("reviewer", live.eligible_reviewers)
        self.assertTrue(live.required_reviews_satisfied)

    def test_unsupported_codeowners_pattern_fails_closed(self):
        with self.assertRaises(EvidenceUnavailable) as caught:
            _parse_codeowners("/docs/[ab] @reviewer\n", ["docs/one.md"])
        self.assertEqual(caught.exception.reason, "unsupported_codeowners_pattern")

    def test_codeowners_patterns(self):
        self.assertIsNotNone(_pattern_regex("/docs/").match("docs/guide.md"))
        self.assertIsNotNone(_pattern_regex("*.py").match("src/app.py"))
        self.assertIsNotNone(_pattern_regex("/").match("README.md"))
        self.assertIsNone(_pattern_regex("/").match("src/app.py"))
        self.assertIsNone(_pattern_regex("/docs/").match("src/docs/guide.md"))


class GuardianUnitTests(unittest.TestCase):
    def test_v1_remains_authoritative_and_side_effect_free(self):
        routes, errors = _eligible_inputs()
        live = _collect(
            routes, errors,
            dependency_plan=DependencyPlan(order=("pr-7",), satisfied=True, reason="ready"),
            recovery_check=lambda *args: {"verified": True},
        )
        candidate = Candidate(REPO, HEAD, BASE, frozenset({"documentation"}), ("docs/guide.md",))
        first = guardian_assess(candidate, live)
        second = guardian_assess(candidate, live)
        self.assertTrue(first.eligible)
        self.assertEqual(first, second)
        self.assertTrue(first.v1.eligible)
        self.assertIsInstance(decision := first, GuardianDecision)

    def test_guardian_decision_is_frozen_and_serializable(self):
        routes, errors = _eligible_inputs()
        live = _collect(routes, errors)
        decision = guardian_assess(Candidate(REPO, HEAD, BASE, frozenset({"documentation"}),
                                            ("docs/guide.md",)), live)
        self.assertIsInstance(decision, GuardianDecision)
        payload = decision.to_dict()
        self.assertEqual(payload["eligible"], False)
        self.assertIn("recovery_not_verified", payload["reasons"])
        json.dumps(payload)


class ServiceCliTests(unittest.TestCase):
    def test_cli_live_evidence_reports_guardian_decision(self):
        routes, errors = _eligible_inputs()
        api = FakeAPI(routes, errors)
        app = FakeApp(api)
        output = io.StringIO()
        with mock.patch("federation_automation.service.App", lambda key: app):
            with contextlib.redirect_stdout(output):
                result = service.main([
                    "live-evidence", "--repo", REPO, "--pr", "7", "--head", HEAD,
                    "--base", BASE, "--checks", "test", "--path", "docs/guide.md",
                ])
        self.assertEqual(result, 0)
        payload = json.loads(output.getvalue())
        self.assertFalse(payload["eligible"])
        self.assertIn("recovery_not_verified", payload["reasons"])
        self.assertIn("dependency_order_not_satisfied", payload["reasons"])
        self.assertEqual(app.permissions, EVIDENCE_READ)

    def test_cli_live_evidence_rejects_missing_permission(self):
        routes, errors = _routes()
        errors[f"/repos/{REPO}/rulesets"] = core.ApiError(
            403, meta={"status": 403, "headers": {}})
        app = FakeApp(FakeAPI(routes, errors))
        output = io.StringIO()
        with mock.patch("federation_automation.service.App", lambda key: app):
            with contextlib.redirect_stdout(output):
                with self.assertRaises(SystemExit) as caught:
                    service.main([
                        "live-evidence", "--repo", REPO, "--pr", "7", "--head", HEAD,
                        "--base", BASE, "--checks", "test", "--path", "docs/guide.md",
                    ])
        self.assertEqual(caught.exception.code, 2)
        payload = json.loads(output.getvalue())
        self.assertEqual(payload["classification"], "missing_permission")
        self.assertEqual(payload["missing_scope"], "administration: read")


class FakeApp:
    def __init__(self, api):
        self.api = api
        self.permissions = None

    def identify(self):
        return {"id": 1}, {"id": 999, "account": {"login": "AIFreedomTrustFederation"}}

    def token(self, repository, permissions):
        self.permissions = permissions
        return self.api


class CoreClientTests(unittest.TestCase):
    def test_request_detail_exposes_status_headers_and_payload(self):
        class Response:
            status = 200
            headers = {"X-RateLimit-Remaining": "49"}

            def read(self, _limit):
                return b'{"ok": true}'

            def __enter__(self):
                return self

            def __exit__(self, *args):
                return False

        original = core.urlopen
        def fake(request, timeout=20):
            return Response()

        core.urlopen = fake
        try:
            status, headers, payload = core.GitHub("token").request_detail("GET", "/x")
        finally:
            core.urlopen = original
        self.assertEqual((status, headers["X-RateLimit-Remaining"], payload), (200, "49", {"ok": True}))

    def test_request_detail_classifies_forbidden_with_rate_limit(self):
        error = HTTPError("https://api.github.com/x", 403, "Forbidden",
                         {"X-RateLimit-Remaining": "0"}, None)
        original = core.urlopen
        def forbidden(request, timeout=20):
            raise error

        core.urlopen = forbidden
        try:
            with self.assertRaises(core.ApiError) as caught:
                core.GitHub("token").request_detail("GET", "/x")
        finally:
            core.urlopen = original
        self.assertEqual(caught.exception.status, 403)
        self.assertEqual(caught.exception.meta["headers"]["X-RateLimit-Remaining"], "0")


if __name__ == "__main__":
    unittest.main()