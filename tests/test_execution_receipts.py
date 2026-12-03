"""Offline regression tests for V10 execution receipts. No credentials, no network.

Each test names the operational failure it guards against (AIFT V10 brief §1, §15).
"""
import json
from pathlib import Path
from tempfile import TemporaryDirectory
import sqlite3
import unittest

from federation_automation import receipts as R
from federation_automation.core import ApiError, Blocked, Queue
from federation_automation.receipts import GitHubEvidence, Ledger, seal, verify
from federation_automation.service import run_job

REPO = "AIFreedomTrustFederation/AIFT-OS"
SRC, RES, OTHER = "a" * 40, "b" * 40, "c" * 40
ART = "d" * 64
NOW = 1_800_000_000.0


def receipt(**over):
    base = {
        "schema": R.SCHEMA, "execution_id": "eng:19:run-1", "workflow_id": "federation-ce",
        "engine": "federation-continuous-engineering", "provider": "aetherion",
        "worker": "vps-1", "scheduled_window": {"start": R.stamp(NOW - 3600),
                                                 "end": R.stamp(NOW - 3000)},
        "started_at": R.stamp(NOW - 3500), "completed_at": R.stamp(NOW - 3200),
        "repository": REPO, "source_sha": SRC,
        "operation": {"kind": "repo_modification", "action": "git commit (fix scheduler)"},
        "exit_code": 0, "tests": {"total": 12, "passed": 12, "failed": 0, "skipped": 0},
        "changed_files": ["federation_automation/core.py"], "result_sha": RES,
        "ci": {"run_id": 4242, "attempt": 1}, "artifacts": [], "attestations": [],
        "coordination": {"repository": "AIFreedomTrustFederation/www.aifreedomtrust.com",
                         "comment_id": 7333376316},
        "permission_policy": {"decision": "allow", "policy": "routine-main"},
        "recovery": {"state": "none", "attempts": 1},
        "classification": "PASS", "claims_completion": True,
        "prev_digest": None, "digest": None}
    base.update(over)
    return seal(base)


class FakeEvidence:
    """Stands in for GitHub. Defaults describe a real, successful change."""

    def __init__(self, **over):
        self.compare_result = {"status": "ahead", "files": ["federation_automation/core.py"],
                               "truncated": False}
        self.run = {"repository": REPO, "head_sha": RES, "run_attempt": 1,
                    "status": "completed", "conclusion": "success"}
        self.arts = {"apk": {ART}}
        self.attest = 1
        self.comment = True
        self.down = False
        self.__dict__.update(over)

    def _check(self):
        if self.down:
            raise R.EvidenceUnavailable("network")

    def compare(self, repo, base, head):
        self._check()
        return self.compare_result

    def run_attempt(self, repo, run_id, attempt):
        self._check()
        return self.run

    def artifacts(self, repo, run_id):
        return self.arts

    def attestation_count(self, repo, sha):
        return self.attest

    def comment_exists(self, repo, cid):
        return self.comment


class ReceiptTests(unittest.TestCase):
    def setUp(self):
        temp = TemporaryDirectory()
        self.addCleanup(temp.cleanup)
        self.db = str(Path(temp.name) / "ledger.db")
        self.ledger = Ledger(self.db, clock=lambda: NOW)

    def check(self, r, src=None, ledger=None, **kw):
        return verify(r, FakeEvidence() if src is None else src, ledger, now=NOW, **kw)

    def rejected(self, r, needle, **kw):
        out = self.check(r, **kw)
        self.assertEqual(out["verdict"], "REJECTED", out)
        self.assertFalse(out["credit"])
        self.assertTrue(any(needle in e for e in out["errors"]), out["errors"])

    # --- genuine work is accepted and credited ----------------------------
    def test_verified_change_stays_pending_without_authentication(self):
        out = self.check(receipt(), ledger=self.ledger)
        self.assertEqual((out["verdict"], out["credit"]), ("PENDING", False), out)

    def test_schema_file_matches_validator(self):
        schema = json.loads(Path("schemas/execution-receipt.v1.schema.json").read_text())
        self.assertEqual(schema["required"], list(R.FIELDS))
        props = schema["properties"]
        self.assertEqual(props["classification"]["enum"], list(R.CLASSIFICATIONS))
        self.assertEqual(props["operation"]["properties"]["kind"]["enum"], list(R.KINDS))
        self.assertEqual(props["schema"]["const"], R.SCHEMA)

    def test_fabricated_offline_test_cannot_earn_credit(self):
        r = receipt(operation={"kind": "test", "action": "pytest"},
                    result_sha=None, changed_files=[], ci=None, coordination=None)
        out = verify(r, None, now=NOW)
        self.assertEqual((out["verdict"], out["credit"]), ("PENDING", False), out)

    def test_unrelated_green_ci_cannot_earn_credit(self):
        r = receipt(operation={"kind": "test", "action": "pytest"},
                    result_sha=None, changed_files=[], coordination=None)
        src = FakeEvidence()
        src.run["head_sha"] = SRC
        out = self.check(r, src=src, ledger=self.ledger)
        self.assertEqual((out["verdict"], out["credit"]), ("PENDING", False), out)
        self.assertIsNone(self.ledger.head("vps-1"))

    # --- missing receipts / termination without execution -----------------
    def test_missing_or_empty_receipt_rejected(self):
        for bad in (None, {}, [], "PASS"):
            self.assertEqual(verify(bad, None, now=NOW)["verdict"], "REJECTED")
        r = receipt()
        del r["exit_code"]
        self.rejected(r, "missing fields")

    def test_unsealed_receipt_rejected(self):
        r = receipt()
        r["digest"] = None
        self.rejected(r, "not sealed")

    # --- acknowledgment / plan / API read is not execution ----------------
    def test_proposal_cannot_claim_completion(self):
        r = receipt(operation={"kind": "proposal", "action": "plan"}, result_sha=None,
                    changed_files=[], ci=None)
        self.rejected(r, "completion claimed for a proposal")

    def test_api_read_accepted_but_never_credited(self):
        r = receipt(operation={"kind": "api_read", "action": "GET /pulls"}, result_sha=None,
                    changed_files=[], ci=None, claims_completion=False, exit_code=None, tests=None)
        out = self.check(r)
        self.assertEqual((out["verdict"], out["credit"]), ("ACCEPTED", False), out)

    def test_tool_invocation_cannot_claim_completion(self):
        r = receipt(operation={"kind": "tool_invocation", "action": "github.search"},
                    result_sha=None, changed_files=[], ci=None)
        self.rejected(r, "completion claimed for a tool_invocation")

    # --- fabricated success claims ----------------------------------------
    def test_pass_with_nonzero_exit_rejected(self):
        self.rejected(receipt(exit_code=1), "non-zero exit")

    def test_pass_with_failed_tests_rejected(self):
        self.rejected(receipt(tests={"total": 3, "passed": 2, "failed": 1, "skipped": 0}),
                      "failed tests")

    def test_test_counts_must_add_up(self):
        self.rejected(receipt(tests={"total": 50, "passed": 12, "failed": 0, "skipped": 0}),
                      "do not add up")

    def test_zero_test_pass_rejected(self):
        r = receipt(operation={"kind": "test", "action": "pytest"}, result_sha=None,
                    changed_files=[], tests={"total": 0, "passed": 0, "failed": 0, "skipped": 0})
        self.rejected(r, "zero tests")

    def test_commit_not_on_github_rejected(self):
        self.rejected(receipt(), "not found on GitHub", src=FakeEvidence(compare_result=None))

    def test_changed_files_must_match_github(self):
        src = FakeEvidence(compare_result={"status": "ahead", "files": ["README.md"],
                                           "truncated": False})
        self.rejected(receipt(), "differ from GitHub", src=src)

    def test_ci_failure_cannot_be_reported_as_pass(self):
        src = FakeEvidence(run={"repository": REPO, "head_sha": RES, "run_attempt": 1,
                                "status": "completed", "conclusion": "failure"})
        self.rejected(receipt(), "CI concluded failure", src=src)

    def test_missing_coordination_comment_rejected(self):
        self.rejected(receipt(), "coordination comment", src=FakeEvidence(comment=False))

    # --- stale commit references ------------------------------------------
    def test_ci_on_different_commit_rejected(self):
        src = FakeEvidence(run={"repository": REPO, "head_sha": OTHER, "run_attempt": 1,
                                "status": "completed", "conclusion": "success"})
        self.rejected(receipt(), "different commit", src=src)

    def test_result_not_descendant_of_source_rejected(self):
        src = FakeEvidence(compare_result={"status": "diverged", "files": [], "truncated": False})
        self.rejected(receipt(), "not a descendant", src=src)

    def test_short_sha_rejected(self):
        self.rejected(receipt(source_sha="abc1234"), "40-hex")

    def test_ci_attempt_mismatch_rejected(self):
        src = FakeEvidence(run={"repository": REPO, "head_sha": RES, "run_attempt": 2,
                                "status": "completed", "conclusion": "success"})
        self.rejected(receipt(), "attempt mismatch", src=src)

    def test_ci_from_other_repository_rejected(self):
        src = FakeEvidence(run={"repository": "AIFreedomTrustFederation/VPS", "head_sha": RES,
                                "run_attempt": 1, "status": "completed", "conclusion": "success"})
        self.rejected(receipt(), "different repository", src=src)

    # --- stale / future / out-of-window receipts --------------------------
    def test_stale_receipt_rejected(self):
        self.rejected(receipt(), "stale", max_age=600)

    def test_future_completion_rejected(self):
        self.rejected(receipt(completed_at=R.stamp(NOW + 3600)), "future")

    def test_completed_before_started_rejected(self):
        self.rejected(receipt(completed_at=R.stamp(NOW - 3600)), "before it started")

    def test_missed_window_detected(self):
        self.rejected(receipt(started_at=R.stamp(NOW - 900), completed_at=R.stamp(NOW - 800)),
                      "outside its scheduled window")

    # --- tampering and replay ---------------------------------------------
    def test_tampered_receipt_rejected(self):
        r = receipt(classification="FAIL", claims_completion=False)
        r["classification"], r["claims_completion"] = "PASS", True
        self.rejected(r, "altered after sealing")

    def test_replay_rejected(self):
        r = receipt(claims_completion=False)
        self.assertEqual(self.check(r, ledger=self.ledger)["verdict"], "ACCEPTED")
        self.rejected(r, "replayed", ledger=self.ledger)

    def test_same_execution_id_different_content_rejected(self):
        first = receipt(claims_completion=False)
        self.check(first, ledger=self.ledger)
        second = receipt(claims_completion=False, prev_digest=first["digest"], exit_code=0,
                         operation={"kind": "repo_modification", "action": "other"})
        self.rejected(second, "already recorded", ledger=self.ledger)

    def test_broken_chain_rejected(self):
        self.check(receipt(claims_completion=False), ledger=self.ledger)
        self.rejected(receipt(claims_completion=False, execution_id="eng:19:run-2"), "ledger chain", ledger=self.ledger)

    def test_replay_protection_persists_across_restart(self):
        r = receipt(claims_completion=False)
        self.check(r, ledger=self.ledger)
        self.ledger.db.close()
        reopened = Ledger(self.db, clock=lambda: NOW)
        self.rejected(r, "replayed", ledger=reopened)
        self.assertTrue(reopened.verify_chain())

    def test_ledger_is_append_only(self):
        self.check(receipt(claims_completion=False), ledger=self.ledger)
        with self.assertRaises(sqlite3.DatabaseError):
            with self.ledger.db:
                self.ledger.db.execute("UPDATE receipts SET verdict='ACCEPTED'")
        with self.assertRaises(sqlite3.DatabaseError):
            with self.ledger.db:
                self.ledger.db.execute("DELETE FROM receipts")

    # --- artifacts and attestations ---------------------------------------
    def artifact_receipt(self, **over):
        fields = {"operation": {"kind": "artifact", "action": "assembleDebug"},
                  "artifacts": [{"name": "apk", "sha256": ART}], "attestations": [ART]}
        fields.update(over)
        return receipt(**fields)

    def test_verified_artifact_accepted(self):
        out = self.check(self.artifact_receipt())
        self.assertEqual((out["verdict"], out["credit"]), ("PENDING", False), out)

    def test_artifact_corruption_rejected(self):
        self.rejected(self.artifact_receipt(), "artifact digest",
                      src=FakeEvidence(arts={"apk": {"e" * 64}}))

    def test_failed_attestation_rejected(self):
        self.rejected(self.artifact_receipt(), "no attestation", src=FakeEvidence(attest=0))

    def test_attestation_must_cover_listed_artifact(self):
        self.rejected(self.artifact_receipt(attestations=["f" * 64]), "not a listed artifact")

    def test_irrelevant_evidence_not_required(self):
        # A documentation commit produces no artifact and no attestation; none are demanded.
        out = self.check(receipt(exit_code=None, tests=None, ci=None, coordination=None))
        self.assertEqual((out["verdict"], out["credit"]), ("PENDING", False), out)

    # --- pending CI, network and provider outages -------------------------
    def test_pending_ci_is_not_success(self):
        src = FakeEvidence(run={"repository": REPO, "head_sha": RES, "run_attempt": 1,
                                "status": "in_progress", "conclusion": None})
        out = self.check(receipt(), src=src, ledger=self.ledger)
        self.assertEqual((out["verdict"], out["credit"]), ("PENDING", False), out)
        # Pending receipts are not recorded, so they can be re-verified later.
        self.assertIsNone(self.ledger.head("vps-1"))

    def test_network_interruption_is_pending_not_rejected(self):
        out = self.check(receipt(), src=FakeEvidence(down=True))
        self.assertEqual((out["verdict"], out["credit"]), ("PENDING", False), out)

    def test_github_5xx_maps_to_unavailable_evidence(self):
        class Api:
            def request(self, method, path):
                raise ApiError(502)
        out = verify(receipt(), GitHubEvidence(Api()), now=NOW)
        self.assertEqual(out["verdict"], "PENDING", out)

    def test_github_404_is_fabrication_not_outage(self):
        class Api:
            def request(self, method, path):
                raise ApiError(404)
        out = verify(receipt(coordination=None), GitHubEvidence(Api()), now=NOW)
        self.assertEqual(out["verdict"], "REJECTED", out)

    def test_offline_mode_never_accepts_external_claims(self):
        out = verify(receipt(), None, now=NOW)
        self.assertEqual((out["verdict"], out["credit"]), ("PENDING", False), out)

    def test_provider_unavailable_is_a_valid_honest_receipt(self):
        r = receipt(classification="UNAVAILABLE", claims_completion=False, result_sha=None,
                    changed_files=[], ci=None, coordination=None, exit_code=None, tests=None,
                    operation={"kind": "tool_invocation", "action": "aetherion.plan"},
                    recovery={"state": "escalated", "attempts": 3})
        out = verify(r, None, now=NOW)
        self.assertEqual((out["verdict"], out["credit"]), ("ACCEPTED", False), out)

    # --- permissions, approvals, recovery, secrets ------------------------
    def test_pass_under_denied_policy_rejected(self):
        self.rejected(receipt(permission_policy={"decision": "deny", "policy": "prod-deploy"}),
                      "did not allow")

    def test_human_approval_required_cannot_pass(self):
        self.rejected(receipt(permission_policy={"decision": "approval_required",
                                                 "policy": "governance"}), "did not allow")

    def test_recovery_exhaustion_cannot_pass(self):
        self.rejected(receipt(recovery={"state": "exhausted", "attempts": 4}), "exhausted")

    def test_no_eligible_work_cannot_carry_changes(self):
        self.rejected(receipt(classification="NO_ELIGIBLE_WORK", claims_completion=False),
                      "NO_ELIGIBLE_WORK with produced work")

    def test_credentials_in_receipt_rejected(self):
        token = "ghs_" + "A" * 36
        self.rejected(receipt(operation={"kind": "command", "action": "curl -H " + token}),
                      "credential-like")
        self.assertNotIn(token, R.redact("x " + token))

    def test_foreign_repository_rejected(self):
        self.rejected(receipt(repository="someone-else/AIFT-OS"), "outside the Federation")


class WorkerReceiptTests(unittest.TestCase):
    """The existing worker now leaves a verified receipt for every finished job."""

    def setUp(self):
        temp = TemporaryDirectory()
        self.addCleanup(temp.cleanup)
        self.path = str(Path(temp.name) / "jobs.db")
        self.now = [NOW]
        self.q = Queue(self.path, clock=lambda: self.now[0])
        self.q.set("paused", "0")
        self.ledger = Ledger(self.path, clock=lambda: self.now[0])

    def run_one(self, outcome=None, error=None, ident="job"):
        self.q.enqueue(ident, "audit", {"repo": REPO, "head": SRC})
        job = self.q.claim()

        def fake_work(job, auth, write_repos):
            if error:
                raise error
            return outcome

        import federation_automation.service as service
        original = service.work
        service.work = fake_work
        try:
            return run_job(self.q, self.ledger, job, None, frozenset(), "vps-1",
                           clock=lambda: self.now[0])
        finally:
            service.work = original

    def test_successful_audit_recorded_without_credit(self):
        state, r, v = self.run_one(outcome={"repo": REPO})
        self.assertEqual(state, "done")
        self.assertEqual((r["classification"], r["operation"]["kind"]), ("PASS", "api_read"))
        self.assertEqual((v["verdict"], v["credit"]), ("ACCEPTED", False))
        self.assertEqual(r["source_sha"], SRC)

    def test_worker_crash_is_fail_not_success(self):
        state, r, v = self.run_one(error=RuntimeError("worker crashed"))
        self.assertEqual(state, "retry")
        self.assertEqual((r["classification"], r["recovery"]["state"]), ("FAIL", "retried"))
        self.assertEqual(v["verdict"], "ACCEPTED")

    def test_github_outage_is_unavailable(self):
        _, r, _ = self.run_one(error=Blocked("GitHub network or response failure"))
        self.assertEqual(r["classification"], "UNAVAILABLE")

    def test_policy_block_is_blocked(self):
        _, r, _ = self.run_one(error=Blocked("Draft-PR proposals not enabled"))
        self.assertEqual(r["classification"], "BLOCKED")

    def test_receipts_chain_across_jobs_and_restart(self):
        self.run_one(outcome={}, ident="one")
        self.run_one(outcome={}, ident="two")
        self.ledger.db.close()
        reopened = Ledger(self.path)
        self.assertTrue(reopened.verify_chain())
        self.assertEqual(reopened.db.execute("SELECT COUNT(*) FROM receipts").fetchone()[0], 2)

    def test_receipt_write_failure_preserves_unfinished_job_for_recovery(self):
        self.ledger.db.execute(
            "CREATE TRIGGER fail_receipt BEFORE INSERT ON receipts "
            "BEGIN SELECT RAISE(ABORT, 'fault'); END")
        self.ledger.db.commit()
        with self.assertRaises(sqlite3.IntegrityError):
            self.run_one(outcome={"repo": REPO})
        self.assertEqual(self.q.status()["jobs"], {"running": 1})
        self.assertEqual(self.ledger.db.execute("SELECT COUNT(*) FROM receipts").fetchone()[0], 0)
        self.assertEqual(self.q.db.execute(
            "SELECT COUNT(*) FROM audit WHERE event='done'").fetchone()[0], 0)
        self.ledger.db.execute("DROP TRIGGER fail_receipt")
        self.ledger.db.commit()
        self.now[0] += 241
        restarted = Queue(self.path, clock=lambda: self.now[0])
        self.addCleanup(restarted.db.close)
        job = restarted.claim()
        self.assertIsNotNone(job)
        state, receipt, verdict = run_job(
            restarted, self.ledger, job, None, frozenset(), "vps-1",
            clock=lambda: self.now[0], executor=lambda *args: {"repo": REPO})
        self.assertEqual(state, "done")
        self.assertEqual(receipt["recovery"]["state"], "recovered")
        self.assertFalse(verdict["credit"])
        self.assertTrue(self.ledger.verify_chain())
        self.assertEqual(self.ledger.db.execute("SELECT COUNT(*) FROM receipts").fetchone()[0], 1)

    def test_rejected_receipt_cannot_mark_job_done(self):
        from unittest.mock import patch
        with patch("federation_automation.service.verify",
                   return_value={"verdict": "REJECTED", "credit": False}):
            with self.assertRaises(Blocked):
                self.run_one(outcome={})
        self.assertEqual(self.q.status()["jobs"], {"running": 1})
        self.assertEqual(self.ledger.db.execute("SELECT COUNT(*) FROM receipts").fetchone()[0], 0)

    def test_retried_job_gets_distinct_execution_ids(self):
        _, first, _ = self.run_one(error=RuntimeError("x"))
        self.now[0] += 100
        job = self.q.claim()
        self.assertIsNotNone(job)
        import federation_automation.service as service
        original = service.work
        service.work = lambda *a: {}
        try:
            _, second, v = run_job(self.q, self.ledger, job, None, frozenset(), "vps-1",
                                   clock=lambda: self.now[0])
        finally:
            service.work = original
        self.assertNotEqual(first["execution_id"], second["execution_id"])
        self.assertEqual((second["recovery"]["state"], v["verdict"]), ("recovered", "ACCEPTED"))


if __name__ == "__main__":
    unittest.main()
