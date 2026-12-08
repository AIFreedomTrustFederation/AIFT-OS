"""V43 Article VI: A0-A3 decision boundaries, scope, evidence, replay, revocation.

Offline. Every test builds a fully consistent policy/plan/evidence/operation and
then changes exactly one thing, so a denial names the control that fired.
"""
import json
import os
import sqlite3
import sys
import unittest

sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))

from authorization_support import NOW, OTHER_REPO, REPO, Fixture
from federation_automation.authorization import (make_revocation, record_decision,
                                                record_revocation, verify_decision,
                                                verify_revocation)
from federation_automation.receipts import Ledger


class DecisionAssertions(unittest.TestCase):
    def assertDenied(self, decision, *reasons):
        self.assertEqual(decision["decision"], "deny")
        for reason in reasons:
            self.assertIn(reason, decision["reasons"])

    def assertAllowed(self, decision):
        self.assertEqual(decision["decision"], "allow", decision["reasons"])
        self.assertEqual(decision["restriction"], "none")


class ClassificationTests(DecisionAssertions):
    def test_unclassified_high_risk_defaults_to_restricted(self):
        fixture = Fixture()
        fixture = fixture.with_operation(action="mystery:run", kind="custom",
                                        permissions=["contents:read"])
        decision = fixture.evaluate()
        self.assertDenied(decision, "unclassified_operation")
        self.assertEqual(decision["level"], "UNCLASSIFIED")
        self.assertEqual(decision["restriction"], "read_only")

    def test_a0_routine_allowed_with_automated_verification(self):
        fixture = Fixture()
        fixture = fixture.with_plan(actions=["audit:read"],
                                   scope={"paths": ["docs/**"],
                                          "permissions": ["contents:read"],
                                          "repositories": [REPO],
                                          "credential_expires_at": "2026-12-09T00:00:00Z"})
        fixture = fixture.with_operation(action="audit:read", kind="audit",
                                        permissions=["contents:read"],
                                        scope={"paths": ["docs/a.md"]})
        decision = fixture.evaluate()
        self.assertAllowed(decision)
        self.assertEqual(decision["level"], "A0")

    def test_a1_requires_commit_and_policy_binding(self):
        fixture = Fixture()
        decision = fixture.evaluate()
        self.assertAllowed(decision)
        self.assertEqual(decision["level"], "A1")

        unbound = Fixture().without_bind()
        denied = unbound.evaluate()
        self.assertDenied(denied, "automated_verification_binding_missing")

        # The same unbound evidence is fine for A0, which requires verification
        # but not the commit/policy bind.
        a0 = unbound.with_plan(actions=["audit:read"],
                              scope={"paths": ["docs/**"],
                                     "permissions": ["contents:read"],
                                     "repositories": [REPO],
                                     "credential_expires_at": "2026-12-09T00:00:00Z"})
        a0 = a0.with_operation(action="audit:read", kind="audit",
                              permissions=["contents:read"],
                              scope={"paths": ["docs/a.md"]})
        a0 = a0.without_bind()
        self.assertAllowed(a0.evaluate())
        self.assertEqual(a0.evaluate()["level"], "A0")

    def test_a2_requires_standing_authorization_and_independent_verifier(self):
        fixture = Fixture().as_a2()
        self.assertAllowed(fixture.evaluate())

        no_grant = Fixture().as_a2().with_plan(standing_authorization=None)
        self.assertDenied(no_grant.evaluate(), "standing_authorization_missing")

        self_verifier = Fixture().as_a2().with_operation(requester="verifier-a")
        denied = self_verifier.evaluate()
        self.assertDenied(denied, "verifier_not_independent")

        no_verifier = Fixture().as_a2()
        no_verifier.verifier = dict(no_verifier.verifier, host_id="verifier-z",
                                   key_id="0" * 64, signature="0" * 88)
        self.assertDenied(no_verifier.evaluate(), "independent_verifier_not_enrolled")

    def test_a2_predefined_limits_are_enforced(self):
        too_long = Fixture().as_a2().with_operation(deadline_seconds=1200)
        self.assertDenied(too_long.evaluate(), "limit_exceeded")
        too_many = Fixture().as_a2().with_operation(attempt=4)
        self.assertDenied(too_many.evaluate(), "attempt_limit_reached")

    def test_a3_fails_closed_without_sovereign_authorization(self):
        # Remove the sovereign grant to prove the gate fails closed.
        fixture = Fixture().with_plan(sovereign_grant=None, actions=["policy:change"])
        fixture = fixture.with_operation(action="policy:change", kind="policy_change",
                                        permissions=["contents:read", "contents:write"],
                                        scope={"paths": ["governance/policy.md"]})
        self.assertDenied(fixture.evaluate(), "sovereign_authorization_required")

    def test_a3_requires_a_sovereign_principal_distinct_from_requester(self):
        fixture = Fixture().with_sovereign(principal="hermes")
        denied = fixture.evaluate()
        self.assertDenied(denied, "sovereign_grant_principal_unknown",
                         "sovereign_grant_self_granted")

    def test_a3_with_valid_sovereign_grant_is_allowed(self):
        fixture = Fixture().with_sovereign(principal="sovereign-custodian")
        decision = fixture.evaluate()
        self.assertAllowed(decision)
        self.assertEqual(decision["level"], "A3")
        self.assertTrue(decision["authorization"]["sovereign_grant"])


class ScopeAndPermissionTests(DecisionAssertions):
    def test_permission_scope_mismatch_is_denied(self):
        fixture = Fixture().with_operation(
            permissions=["contents:read", "pull_requests:read", "contents:write"])
        self.assertDenied(fixture.evaluate(), "permission_scope_mismatch")

    def test_scope_outside_plan_is_denied(self):
        fixture = Fixture().with_operation(scope={"paths": ["src/app.py"]})
        self.assertDenied(fixture.evaluate(), "scope_outside_plan")

    def test_repository_outside_policy_scope_is_denied(self):
        fixture = Fixture()
        fixture = fixture.with_plan(repository=OTHER_REPO,
                                   scope={"paths": ["docs/**"],
                                          "permissions": ["contents:read", "pull_requests:read"],
                                          "repositories": [OTHER_REPO],
                                          "credential_expires_at": "2026-12-09T00:00:00Z"})
        fixture = fixture.with_evidence(repository=OTHER_REPO)
        fixture = fixture.with_operation(repository=OTHER_REPO)
        self.assertDenied(fixture.evaluate(), "repository_outside_scope")


class PlanAndEvidenceBindingTests(DecisionAssertions):
    def test_tampered_plan_hash_is_denied(self):
        fixture = Fixture()
        fixture.plan["plan_sha256"] = "0" * 40
        decision = fixture.evaluate()
        self.assertDenied(decision, "plan_tampered", "plan_binding_mismatch")

    def test_operation_binding_mismatch_is_denied(self):
        fixture = Fixture()
        fixture.operation["plan_sha256"] = "0" * 40
        self.assertDenied(fixture.evaluate(), "plan_binding_mismatch")

    def test_stale_or_drifted_source_is_denied(self):
        other = "f" * 40
        fixture = Fixture().with_plan(source_sha=other)
        self.assertDenied(fixture.evaluate(), "stale_or_drifted_plan", "check_head_mismatch")

    def test_expired_plan_is_denied(self):
        fixture = Fixture().with_plan(valid_until="2026-12-08T09:00:00Z")
        self.assertDenied(fixture.evaluate(), "plan_expired")

    def test_policy_version_drift_is_denied(self):
        fixture = Fixture()
        fixture.policy["policy_version"] = "2026-12-07.9"
        self.assertDenied(fixture.evaluate(), "policy_version_mismatch")

    def test_expired_evidence_is_denied(self):
        fixture = Fixture().with_evidence(expires_at="2026-12-08T09:00:00Z")
        self.assertDenied(fixture.evaluate(), "evidence_expired")

    def test_partial_evidence_is_denied(self):
        fixture = Fixture().with_evidence(coverage_complete=False)
        self.assertDenied(fixture.evaluate(), "evidence_partial")

    def test_evidence_tamper_is_denied(self):
        fixture = Fixture()
        fixture.evidence["checks"]["unit"]["conclusion"] = "failure"
        decision = fixture.evaluate()
        self.assertDenied(decision, "evidence_tampered", "check_failed")

    def test_missing_required_check_is_denied(self):
        fixture = Fixture()
        del fixture.evidence["checks"]["unit"]
        self.assertDenied(fixture.evaluate(), "required_check_missing")

    def test_check_incomplete_is_denied(self):
        fixture = Fixture().with_evidence(**{"checks": {
            **Fixture().evidence["checks"],
            "unit": {"head_sha": Fixture().source, "status": "in_progress",
                     "conclusion": None}}})
        self.assertDenied(fixture.evaluate(), "check_incomplete")


class FailedCheckAndBypassTests(DecisionAssertions):
    def test_failed_check_is_never_bypassed(self):
        fixture = Fixture()
        fixture.evidence["checks"]["unit"]["conclusion"] = "failure"
        denied = fixture.evaluate()
        self.assertDenied(denied, "check_failed")

        bypassed = fixture.with_operation(bypass=True).evaluate()
        self.assertDenied(bypassed, "check_failed", "bypass_attempted")

        evidence_bypassed = Fixture().with_evidence(bypass=True)
        evidence_bypassed.evidence["checks"]["unit"]["conclusion"] = "failure"
        self.assertDenied(evidence_bypassed.evaluate(), "bypass_attempted")

    def test_check_on_the_wrong_commit_is_denied(self):
        fixture = Fixture().with_evidence(**{"checks": {
            **Fixture().evidence["checks"],
            "unit": {"head_sha": "e" * 40, "status": "completed",
                     "conclusion": "success"}}})
        self.assertDenied(fixture.evaluate(), "check_head_mismatch")


class ReplayAndTamperTests(DecisionAssertions):
    def setUp(self):
        self.temp = __import__("tempfile").TemporaryDirectory()
        self.addCleanup(self.temp.cleanup)
        self.ledger = Ledger(self.temp.name + "/ledger.sqlite3")

    def test_same_operation_nonce_is_a_replay(self):
        fixture = Fixture()
        first = fixture.evaluate(ledger=self.ledger)
        self.assertAllowed(first)
        ok, _ = record_decision(first, self.ledger)
        self.assertTrue(ok)
        again = fixture.evaluate(ledger=self.ledger)
        self.assertDenied(again, "replay")

    def test_recording_the_same_decision_twice_is_rejected(self):
        fixture = Fixture()
        decision = fixture.evaluate(ledger=self.ledger)
        ok, _ = record_decision(decision, self.ledger)
        self.assertTrue(ok)
        ok, result = record_decision(decision, self.ledger)
        self.assertFalse(ok)
        self.assertEqual(result["verdict"], "REJECTED")
        self.assertTrue(any("replay" in e for e in result["errors"]))

    def test_altered_decision_is_rejected(self):
        fixture = Fixture()
        decision = fixture.evaluate(ledger=self.ledger)
        altered = json.loads(json.dumps(decision))
        altered["limits"]["max_runtime_seconds"] = 1
        result = verify_decision(altered, ledger=self.ledger, now=NOW)
        self.assertEqual(result["verdict"], "REJECTED")
        self.assertTrue(any("digest mismatch" in e for e in result["errors"]))

    def test_ledger_is_append_only_and_chain_senses_forged_rows(self):
        fixture = Fixture()
        decision = fixture.evaluate(ledger=self.ledger)
        ok, _ = record_decision(decision, self.ledger)
        self.assertTrue(ok)
        db = sqlite3.connect(self.temp.name + "/ledger.sqlite3")
        try:
            with self.assertRaises(sqlite3.IntegrityError):
                db.execute("UPDATE receipts SET body=? WHERE execution_id=?",
                           (json.dumps({"tampered": True}), decision["execution_id"]))
                db.commit()
            # A direct insert bypasses triggers but cannot join the chain.
            db.execute(
                "INSERT INTO receipts VALUES(?,?,?,?,?,?,?,?,?)",
                ("forged", "0" * 64, "authorization", decision["prev_digest"], "REJECTED",
                 0, "AUTHZ_DENY", 0, json.dumps({"tampered": True})))
            db.commit()
        finally:
            db.close()
        self.assertFalse(self.ledger.verify_chain())
        self.assertEqual(verify_decision(decision, ledger=self.ledger, now=NOW)["verdict"],
                         "REJECTED")


class CredentialAndFinancialTests(DecisionAssertions):
    def test_financial_ceiling_is_enforced(self):
        fixture = Fixture().as_a2().with_plan(
            financial={"max_amount": 100, "currency": "USD"},
        ).with_operation(amount={"value": 150, "currency": "USD"})
        self.assertDenied(fixture.evaluate(), "financial_ceiling_exceeded")

    def test_reserve_guard_is_enforced(self):
        fixture = Fixture().with_plan(
            financial={"max_amount": 1000, "currency": "USD"},
        ).as_a2().with_operation(amount={"value": 100, "currency": "USD"})
        fixture.policy["financial"].update({"available": 1000, "reserved": 0,
                                           "reserve_floor": 950})
        self.assertDenied(fixture.evaluate(), "reserve_guard_violated")

    def test_financial_operations_require_an_enabled_financial_authority(self):
        fixture = Fixture()
        fixture.policy["financial"]["enabled"] = False
        fixture = fixture.as_a2().with_operation(amount={"value": 10, "currency": "USD"})
        self.assertDenied(fixture.evaluate(), "financial_operations_not_authorized")


class RevocationTests(DecisionAssertions):
    def setUp(self):
        import tempfile
        self.temp = tempfile.TemporaryDirectory()
        self.addCleanup(self.temp.cleanup)
        self.ledger = Ledger(self.temp.name + "/ledger.sqlite3")

    def _record(self, fixture):
        decision = fixture.evaluate(ledger=self.ledger)
        ok, _ = record_decision(decision, self.ledger)
        self.assertTrue(ok)
        return decision

    def test_revoking_a_standing_authorization_denies_live_operations(self):
        fixture = Fixture().as_a2()
        self._record(fixture)
        record = make_revocation("authorization", "sa-docs", "owner", "compromised scope",
                                now=NOW, ledger=self.ledger)
        ok, _ = record_revocation(record, self.ledger, now=NOW)
        self.assertTrue(ok)
        self.assertDenied(fixture.evaluate(ledger=self.ledger), "authorization_revoked")

    def test_revoking_the_requester_denies_live_operations(self):
        fixture = Fixture().as_a2()
        self._record(fixture)
        record = make_revocation("principal", "hermes", "owner", "key rotation",
                                now=NOW, ledger=self.ledger)
        record_revocation(record, self.ledger, now=NOW)
        self.assertDenied(fixture.evaluate(ledger=self.ledger), "principal_revoked")

    def test_revoking_a_plan_denies_that_plan_only(self):
        fixture = Fixture().as_a2()
        self._record(fixture)
        record = make_revocation("plan", "plan-1", "owner", "superseded", now=NOW,
                                ledger=self.ledger)
        record_revocation(record, self.ledger, now=NOW)
        self.assertDenied(fixture.evaluate(ledger=self.ledger), "plan_revoked")
        other = Fixture().with_plan(plan_id="plan-2").as_a2().with_operation(
            operation_nonce="nonce-2")
        self.assertAllowed(other.evaluate(ledger=self.ledger))

    def test_revocation_is_sealed_and_chain_checked(self):
        record = make_revocation("principal", "hermes", "owner", "test", now=NOW,
                                ledger=self.ledger)
        # It extends the current head, so it verifies before it is appended.
        self.assertEqual(verify_revocation(record, ledger=self.ledger, now=NOW)["verdict"],
                         "ACCEPTED")
        ok, _ = record_revocation(record, self.ledger, now=NOW)
        self.assertTrue(ok)
        altered = json.loads(json.dumps(record))
        altered["reason"] = "altered"
        self.assertEqual(verify_decision(altered, ledger=self.ledger, now=NOW)["verdict"],
                         "REJECTED")


if __name__ == "__main__":
    unittest.main()