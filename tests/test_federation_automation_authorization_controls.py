"""V43 Article VI: diagnosis/retest, protected integration, deployment, rollback.

Also covers the shared ledger: authorization records must not disturb execution
receipt acceptance.
"""
import argparse
import copy
import json
import os
import sys
import tempfile
import unittest

sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))

from authorization_support import NOW, REPO, Fixture, sha
from federation_automation.acceptance import accept
from federation_automation import authorization
from federation_automation.authorization import (diagnose, make_revocation, record_decision,
                                                record_revocation, retest)
from federation_automation.evidence import TrustedKeys
from federation_automation.receipts import Ledger

A2 = ["contents:read", "contents:write", "pull_requests:read", "pull_requests:write",
      "checks:read"]


class DiagnosisRetestTests(unittest.TestCase):
    def setUp(self):
        import tempfile
        self.temp = tempfile.TemporaryDirectory()
        self.addCleanup(self.temp.cleanup)
        self.ledger = Ledger(self.temp.name + "/ledger.sqlite3")

    def _failed(self, **operation):
        fixture = Fixture().fail_check("unit").with_operation(**{
            "action": "docs:format", "kind": "proposal",
            "permissions": ["contents:read", "pull_requests:read"],
            "scope": {"paths": ["docs/a.md"]}, **operation})
        return fixture

    def test_check_failure_without_transient_flag_needs_review(self):
        fixture = self._failed()
        decision = fixture.evaluate()
        self.assertEqual(decision["decision"], "deny")
        self.assertIn("check_failed", decision["reasons"])
        diagnosis = diagnose(decision, fixture.plan, fixture.operation, fixture.policy,
                            fixture.evidence, now=fixture.now)
        self.assertEqual(diagnosis["failure_class"], "check")
        self.assertEqual(diagnosis["repair_action"], "repair_pending_review")
        self.assertFalse(diagnosis["auto_repair_allowed"])
        self.assertFalse(diagnosis["retest_allowed"])

    def test_transient_check_failure_allows_a_bounded_retry(self):
        fixture = self._failed(retry_transient=True)
        decision = fixture.evaluate()
        diagnosis = diagnose(decision, fixture.plan, fixture.operation, fixture.policy,
                            fixture.evidence, now=fixture.now)
        self.assertTrue(diagnosis["auto_repair_allowed"])
        self.assertTrue(diagnosis["retest_allowed"])
        self.assertEqual(diagnosis["repair_action"], "bounded_retry")

    def test_retest_with_the_same_evidence_is_refused(self):
        fixture = self._failed(retry_transient=True)
        decision = fixture.evaluate()
        diagnosis = diagnose(decision, fixture.plan, fixture.operation, fixture.policy,
                            fixture.evidence, now=fixture.now)
        retry = fixture.with_operation(operation_nonce="nonce-2", attempt=2)
        result = retest(retry.plan, retry.operation, retry.policy, retry.evidence,
                       retry.verifier, prior=decision, diagnosis=diagnosis, now=fixture.now,
                       ledger=self.ledger)
        self.assertFalse(result["allowed"])
        self.assertIn("evidence_not_fresh", result["reasons"])

    def test_retest_with_fresh_evidence_and_a_new_nonce_is_allowed(self):
        fixture = self._failed(retry_transient=True)
        decision = fixture.evaluate()
        diagnosis = diagnose(decision, fixture.plan, fixture.operation, fixture.policy,
                            fixture.evidence, now=fixture.now)
        retry = fixture.with_operation(operation_nonce="nonce-2", attempt=2)
        retry = (retry.with_check("unit", "success")
                 .with_evidence(observed_at="2026-12-08T10:06:00Z",
                                expires_at="2026-12-08T12:30:00Z"))
        result = retest(retry.plan, retry.operation, retry.policy, retry.evidence,
                       retry.verifier, prior=decision, diagnosis=diagnosis, now=fixture.now,
                       ledger=self.ledger)
        self.assertTrue(result["allowed"], result["decision"]["reasons"] if result["decision"] else None)
        self.assertEqual(result["decision"]["decision"], "allow")

    def test_retest_rejects_the_prior_nonce(self):
        fixture = self._failed(retry_transient=True)
        decision = fixture.evaluate()
        diagnosis = diagnose(decision, fixture.plan, fixture.operation, fixture.policy,
                            fixture.evidence, now=fixture.now)
        retry = fixture.with_operation(operation_nonce="nonce-1", attempt=2)
        retry = retry.with_evidence(observed_at="2026-12-08T10:06:00Z")
        result = retest(retry.plan, retry.operation, retry.policy, retry.evidence,
                       retry.verifier, prior=decision, diagnosis=diagnosis, now=fixture.now)
        self.assertFalse(result["allowed"])
        self.assertIn("replay", result["reasons"])

    def test_retest_does_not_exceed_the_attempt_budget(self):
        fixture = self._failed(retry_transient=True)
        decision = fixture.evaluate()
        diagnosis = diagnose(decision, fixture.plan, fixture.operation, fixture.policy,
                            fixture.evidence, now=fixture.now)
        prior = copy.deepcopy(decision)
        prior["limits"]["attempt"] = 2
        retry = fixture.with_operation(operation_nonce="nonce-2", attempt=3)
        retry = retry.with_check("unit", "success").with_evidence(
            observed_at="2026-12-08T10:06:00Z")
        result = retest(retry.plan, retry.operation, retry.policy, retry.evidence,
                       retry.verifier, prior=prior, diagnosis=diagnosis, now=fixture.now)
        self.assertFalse(result["allowed"])
        self.assertIn("attempt_limit_reached", result["decision"]["reasons"])

    def test_revocation_is_a_diagnosis_with_no_repair(self):
        fixture = Fixture().as_a2()
        decision = fixture.evaluate()
        record = make_revocation("authorization", "sa-docs", "owner", "test", now=NOW,
                                ledger=self.ledger)
        record_revocation(record, self.ledger, now=NOW)
        denied = fixture.evaluate(ledger=self.ledger)
        self.assertEqual(denied["decision"], "deny")
        diagnosis = diagnose(denied, fixture.plan, fixture.operation, fixture.policy,
                            fixture.evidence, now=fixture.now)
        self.assertEqual(diagnosis["failure_class"], "revocation")
        self.assertEqual(diagnosis["repair_action"], "halt_and_escalate")
        self.assertFalse(diagnosis["auto_repair_allowed"])


class ProtectedIntegrationTests(unittest.TestCase):
    def test_direct_push_is_denied(self):
        fixture = Fixture().as_a2().with_operation(transport="direct")
        self.assertEqual(fixture.evaluate()["decision"], "deny")
        self.assertIn("direct_push_not_authorized", fixture.evaluate()["reasons"])

    def test_merge_requires_a_reviewer_other_than_the_requester(self):
        missing = Fixture().as_a2().with_operation(approver=None)
        self.assertIn("review_not_verified", missing.evaluate()["reasons"])
        self_review = Fixture().as_a2().with_operation(requester="reviewer-bot",
                                                      approver="reviewer-bot")
        self.assertIn("self_approval_not_allowed", self_review.evaluate()["reasons"])

    def test_merge_requires_protected_branch_verification(self):
        fixture = Fixture().as_a2().with_evidence(protected_branch_verified=False)
        self.assertIn("protected_branch_not_verified", fixture.evaluate()["reasons"])

    def _deploy(self, **evidence):
        fixture = Fixture()
        fixture = fixture.with_plan(
            actions=["deploy"], standing_authorization="sa-docs",
            scope={"paths": ["dist/**"], "permissions": list(A2), "repositories": [REPO],
                   "credential_expires_at": "2026-12-09T00:00:00Z"},
            limits={"max_runtime_seconds": 900, "max_attempts": 3, "max_operations": 5},
        )
        fixture = fixture.with_operation(
            action="deploy", kind="deploy", approver="reviewer-bot",
            permissions=list(A2), scope={"paths": ["dist/app.py"]},
            deployment={"target": "production", "deployed_sha": fixture.source,
                        "verified_sha": fixture.source, "rollback_plan": "previous-release"},
            deadline_seconds=600,
        )
        fixture.evidence["deployed_sha"] = fixture.source
        fixture.evidence["health_checks"] = {"production": "success"}
        fixture.evidence["checks"]["ci/deploy"] = {"head_sha": fixture.source,
                                                  "status": "completed",
                                                  "conclusion": "success"}
        fixture.plan["checks"] = ["ci/protected", "ci/deploy"]
        fixture.refresh()
        if evidence:
            fixture.evidence.update(evidence)
            fixture.refresh()
        return fixture

    def test_deploy_requires_post_deploy_verification(self):
        allowed = self._deploy()
        self.assertEqual(allowed.evaluate()["decision"], "allow", allowed.evaluate()["reasons"])
        unverified = self._deploy(deployed_sha="c" * 40)
        self.assertIn("deployment_unverified", unverified.evaluate()["reasons"])
        unhealthy = self._deploy(health_checks={"production": "failure"})
        self.assertIn("deployment_health_unverified", unhealthy.evaluate()["reasons"])
        no_rollback = self._deploy()
        no_rollback.operation["deployment"]["rollback_plan"] = ""
        self.assertIn("rollback_plan_missing", no_rollback.evaluate()["reasons"])

    def test_deploy_target_must_be_allowed(self):
        fixture = self._deploy()
        fixture.policy["deployment"]["targets"] = ["staging"]
        self.assertIn("deployment_target_not_allowed", fixture.evaluate()["reasons"])

    def _rollback(self, **evidence):
        target, bad = "d" * 40, "e" * 40
        fixture = Fixture()
        fixture = fixture.with_plan(
            actions=["rollback"], standing_authorization="sa-docs",
            source_sha=target,
            scope={"paths": ["ops/**"], "permissions": list(A2), "repositories": [REPO],
                   "credential_expires_at": "2026-12-09T00:00:00Z"},
            limits={"max_runtime_seconds": 900, "max_attempts": 3, "max_operations": 5},
            rollback={"of": "deploy-1", "target_sha": target},
        )
        fixture = fixture.with_evidence(
            observed_sha=target, deployed_sha=bad, rollback_target_sha=target,
            rollback_target_verified=True,
            checks={name: {"head_sha": target, "status": "completed",
                          "conclusion": "success"}
                    for name in ("ci/protected", "unit")},
        )
        fixture = fixture.with_operation(
            action="rollback", kind="rollback", rollback_of="deploy-1", source_sha=target,
            approver="reviewer-bot", permissions=list(A2),
            scope={"paths": ["ops/rollback.py"]}, deadline_seconds=600,
        )
        if evidence:
            fixture.evidence.update(evidence)
            fixture.refresh()
        return fixture

    def test_rollback_requires_a_preauthorized_verified_target(self):
        allowed = self._rollback()
        self.assertEqual(allowed.evaluate()["decision"], "allow", allowed.evaluate()["reasons"])
        unpreauthorized = self._rollback()
        unpreauthorized.plan.pop("rollback")
        unpreauthorized.refresh()
        self.assertIn("rollback_target_unverified", unpreauthorized.evaluate()["reasons"])
        wrong_target = self._rollback(rollback_target_sha="f" * 40)
        self.assertIn("rollback_target_sha_mismatch", wrong_target.evaluate()["reasons"])
        unverified = self._rollback(rollback_target_verified=False)
        self.assertIn("rollback_target_not_verified", unverified.evaluate()["reasons"])


class SharedLedgerTests(unittest.TestCase):
    def test_acceptance_lists_but_does_not_accept_authorization_records(self):
        import tempfile
        temp = tempfile.TemporaryDirectory()
        self.addCleanup(temp.cleanup)
        path = temp.name + "/ledger.sqlite3"
        ledger = Ledger(path)
        fixture = Fixture()
        decision = fixture.evaluate(ledger=ledger)
        ok, _ = record_decision(decision, ledger)
        self.assertTrue(ok)
        result = accept(path, TrustedKeys([fixture.public_pem], ["verifier-a"]))
        self.assertEqual(result["verdict"], "PENDING")
        self.assertEqual(len(result["decisions"]), 1)
        self.assertEqual(result["decisions"][0]["decision"], "allow")
        self.assertEqual(result["unverified"], [])


if __name__ == "__main__":
    unittest.main()
class CliTests(unittest.TestCase):
    NOW = "2026-12-08T10:05:00Z"

    def _write(self, tmp, fixture, tag):
        paths = {}
        for name in ("policy", "plan", "evidence", "verifier"):
            path = os.path.join(tmp, tag + "-" + name + ".json")
            with open(path, "w") as handle:
                json.dump(getattr(fixture, name), handle)
            paths[name] = path
        operation = os.path.join(tmp, tag + "-operation.json")
        with open(operation, "w") as handle:
            json.dump(fixture.operation, handle)
        paths["operation"] = operation
        return paths

    def _authorize(self, paths, db, out):
        return authorization.cli_authorize(argparse.Namespace(
            policy=paths["policy"], plan=paths["plan"], operation=paths["operation"],
            evidence=paths["evidence"], verifier=paths["verifier"], db=db, out=out,
            now=self.NOW))

    def test_authorize_verify_revoke_and_replay_via_cli(self):
        with tempfile.TemporaryDirectory() as tmp:
            db = os.path.join(tmp, "ledger.sqlite3")
            out = os.path.join(tmp, "decision.json")
            fixture = Fixture().as_a2()
            paths = self._write(tmp, fixture, "a2")
            self.assertEqual(self._authorize(paths, db, out), 0)
            with open(out) as handle:
                decision = json.load(handle)
            self.assertEqual(decision["decision"], "allow")
            verify = argparse.Namespace(decision=out, db=db, now=self.NOW)
            self.assertEqual(authorization.cli_verify(verify), 0)
            # The same operation nonce is a replay, not a second grant.
            self.assertEqual(self._authorize(paths, db, out), 1)
            self.assertEqual(authorization.cli_revoke(argparse.Namespace(
                db=db, target_type="authorization", target="sa-docs", revoker="owner",
                reason="rotation", now=self.NOW)), 0)
            # A new operation under the revoked authorization is denied.
            fixture.operation["operation_nonce"] = "nonce-2"
            fixture.refresh()
            paths = self._write(tmp, fixture, "a2b")
            self.assertEqual(self._authorize(paths, db, out), 1)
            with open(out) as handle:
                self.assertIn("authorization_revoked", json.load(handle)["reasons"])
