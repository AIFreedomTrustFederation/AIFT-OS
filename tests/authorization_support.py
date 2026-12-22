"""Shared fixtures for the V43 Article VI authorization tests.

Offline only: Ed25519 keys are generated in-process, no credentials and no
network. The fixture keeps every hash and signature consistent so a test can
change exactly one thing (plan, evidence, operation, policy or verifier) and
observe the gate's response.
"""
import base64
import copy
import datetime

from cryptography.hazmat.primitives import serialization
from cryptography.hazmat.primitives.asymmetric.ed25519 import Ed25519PrivateKey

from federation_automation.evidence import canonical, key_id
from federation_automation.policy import (PLAN_SCHEMA, EVIDENCE_SCHEMA, OPERATION_SCHEMA,
                                         POLICY_SCHEMA, VERIFIER_SCHEMA, digest_of,
                                         evidence_digest, plan_digest, verifier_binding)

REPO = "AIFreedomTrustFederation/AIFT-OS"
OTHER_REPO = "AIFreedomTrustFederation/AIFT-Runtime"
A2_PERMISSIONS = ["contents:read", "contents:write", "pull_requests:read",
                  "pull_requests:write", "checks:read"]


def _epoch(stamp):
    import calendar
    import time
    whole = stamp.split(".")[0].rstrip("Z")
    frac = float("0." + stamp[:-1].split(".")[1]) if "." in stamp else 0.0
    return calendar.timegm(time.strptime(whole, "%Y-%m-%dT%H:%M:%S")) + frac


def sha(tag):
    return ("0" * 39) + tag


def stamp(seconds):
    return datetime.datetime.fromtimestamp(seconds, datetime.timezone.utc).strftime(
        "%Y-%m-%dT%H:%M:%SZ")


NOW = _epoch("2026-12-08T10:05:00Z")
OBSERVED = "2026-12-08T10:00:00Z"
EVIDENCE_EXPIRES = "2026-12-08T12:00:00Z"
PLAN_VALID_UNTIL = "2026-12-08T23:59:59Z"


def _policy(verifier_key_id, verifier_pem):
    return {
        "schema": POLICY_SCHEMA,
        "policy_id": "policy-v43-test",
        "policy_version": "2026-12-08.1",
        "repositories": [REPO],
        "default_level": "A0",
        "tiers": {
            "A0": {"permissions": ["contents:read"], "max_runtime_seconds": 300,
                   "max_attempts": 1, "max_operations": 5},
            "A1": {"permissions": ["contents:read", "pull_requests:read"],
                   "max_runtime_seconds": 600, "max_attempts": 2, "max_operations": 5},
            "A2": {"permissions": A2_PERMISSIONS, "max_runtime_seconds": 900,
                   "max_attempts": 3, "max_operations": 5},
            "A3": {"permissions": A2_PERMISSIONS, "max_runtime_seconds": 1800,
                   "max_attempts": 1, "max_operations": 1},
        },
        "standing_authorizations": [{
            "id": "sa-docs", "principal": "operator-bot", "approver": "owner",
            "actions": ["docs:format", "audit:read", "merge", "deploy", "rollback"],
            "repositories": [REPO],
            "paths": ["docs/**", "src/**", "dist/**", "ops/**"],
            "permissions": list(A2_PERMISSIONS),
            "max_runtime_seconds": 900, "max_attempts": 3, "max_amount": 0,
            "currency": "USD", "granted_at": "2026-12-01T00:00:00Z",
            "expires_at": "2027-01-01T00:00:00Z",
        }],
        "independent_verifiers": [{
            "host_id": "verifier-a", "key_id": verifier_key_id,
            "public_key_pem": verifier_pem.decode(),
        }],
        "sovereign_principals": ["sovereign-custodian"],
        "revoked": [],
        "financial": {"enabled": True, "currency": "USD", "ceiling": 1000,
                     "reserved": 0, "reserve_floor": 100, "available": 10000},
        "protected_integration": {"required": True, "required_checks": ["ci/protected"]},
        "deployment": {"enabled": True, "targets": ["production"], "required_checks": []},
        "limits": {"max_runtime_seconds": 1800, "max_attempts": 3, "max_operations": 5},
    }


class Fixture:
    def __init__(self, now=NOW):
        self.now = now
        self.private = Ed25519PrivateKey.generate()
        self.public_pem = self.private.public_key().public_bytes(
            serialization.Encoding.PEM, serialization.PublicFormat.SubjectPublicKeyInfo)
        self.key_id = key_id(self.public_pem)
        self.policy = _policy(self.key_id, self.public_pem)
        self.source = sha("1")
        self.base = sha("2")
        self.plan = {
            "schema": PLAN_SCHEMA, "plan_id": "plan-1", "policy_id": self.policy["policy_id"],
            "policy_version": self.policy["policy_version"],
            "repository": REPO, "source_sha": self.source, "base_sha": self.base,
            "requester": "hermes", "requested_at": "2026-12-08T09:00:00Z",
            "valid_from": "2026-12-08T09:00:00Z", "valid_until": PLAN_VALID_UNTIL,
            "actions": ["docs:format"], "standing_authorization": None,
            "sovereign_grant": None, "checks": ["ci/protected", "unit"],
            "scope": {"paths": ["docs/**"],
                      "permissions": ["contents:read", "pull_requests:read"],
                      "repositories": [REPO],
                      "credential_expires_at": "2026-12-09T00:00:00Z"},
            "limits": {"max_runtime_seconds": 600, "max_attempts": 2, "max_operations": 5},
            "operation_count": 1, "financial": {"max_amount": 0, "currency": "USD"},
        }
        self.evidence = {
            "schema": EVIDENCE_SCHEMA, "evidence_id": "evidence-1", "repository": REPO,
            "observed_sha": self.source, "base_sha": self.base,
            "coverage_complete": True, "observed_at": OBSERVED,
            "expires_at": EVIDENCE_EXPIRES,
            "checks": {
                "ci/protected": {"head_sha": self.source, "status": "completed",
                                 "conclusion": "success"},
                "unit": {"head_sha": self.source, "status": "completed",
                         "conclusion": "success"},
            },
            "protected_branch_verified": True, "bypass": False,
        }
        self.operation = {
            "schema": OPERATION_SCHEMA, "operation_id": "op-1", "operation_nonce": "nonce-1",
            "action": "docs:format", "kind": "proposal", "repository": REPO,
            "source_sha": self.source, "requester": "hermes",
            "requested_at": "2026-12-08T09:30:00Z", "attempt": 1,
            "permissions": ["contents:read", "pull_requests:read"],
            "scope": {"paths": ["docs/a.md"]}, "deadline_seconds": 300,
            "transport": "pull_request", "bypass": False, "approver": None,
            "amount": None, "deployment": None, "rollback_of": None,
        }
        self.verifier = {"schema": VERIFIER_SCHEMA, "host_id": "verifier-a",
                         "key_id": self.key_id}
        self.refresh()

    def refresh(self):
        """Recompute every hash and signature that depends on the current parts."""
        self.plan["plan_sha256"] = plan_digest(self.plan)
        self.operation["plan_sha256"] = self.plan["plan_sha256"]
        self.evidence["bind"] = {
            "policy_version": self.policy["policy_version"],
            "plan_sha256": self.plan["plan_sha256"],
            "source_sha": self.plan["source_sha"],
        }
        self.evidence["evidence_sha256"] = evidence_digest(self.evidence)
        binding = verifier_binding(self.plan, self.operation, self.evidence)
        self.verifier["key_id"] = self.key_id
        self.verifier["binding_sha256"] = digest_of(binding)
        self.verifier["signature"] = base64.b64encode(
            self.private.sign(canonical(binding))).decode()
        return self

    def clone(self):
        other = object.__new__(Fixture)
        other.now = self.now
        other.source = self.source
        other.base = self.base
        other.private = self.private
        other.public_pem = self.public_pem
        other.key_id = self.key_id
        other.policy = copy.deepcopy(self.policy)
        other.plan = copy.deepcopy(self.plan)
        other.evidence = copy.deepcopy(self.evidence)
        other.operation = copy.deepcopy(self.operation)
        other.verifier = copy.deepcopy(self.verifier)
        return other

    def with_plan(self, **changes):
        item = self.clone()
        item.plan.update(changes)
        return item.refresh()

    def with_evidence(self, **changes):
        item = self.clone()
        item.evidence.update(changes)
        return item.refresh()

    def with_operation(self, **changes):
        item = self.clone()
        item.operation.update(changes)
        return item.refresh()

    def with_policy(self, **changes):
        item = self.clone()
        item.policy.update(changes)
        if "policy_version" in changes:
            item.plan["policy_version"] = changes["policy_version"]
            item.evidence["bind"]["policy_version"] = changes["policy_version"]
        return item.refresh()

    def with_standing(self, **changes):
        item = self.clone()
        item.policy["standing_authorizations"][0].update(changes)
        return item

    def as_a2(self):
        item = self.clone()
        item.plan.update({
            "actions": ["merge"],
            "scope": {"paths": ["src/**"], "permissions": list(A2_PERMISSIONS),
                      "repositories": [REPO],
                      "credential_expires_at": "2026-12-09T00:00:00Z"},
            "limits": {"max_runtime_seconds": 900, "max_attempts": 3, "max_operations": 5},
            "standing_authorization": "sa-docs",
        })
        item.operation.update({
            "action": "merge", "kind": "merge", "approver": "reviewer-bot",
            "permissions": list(A2_PERMISSIONS), "scope": {"paths": ["src/app.py"]},
            "deadline_seconds": 600,
        })
        return item.refresh()

    def with_sovereign(self, principal="sovereign-custodian", **changes):
        item = self.clone()
        item.plan["sovereign_grant"] = {
            "principal": principal,
            "actions": ["policy:change"],
            "repositories": [REPO],
            "paths": ["governance/**"],
            "permissions": ["contents:read", "contents:write"],
            "max_amount": 0, "currency": "USD",
            "granted_at": "2026-12-01T00:00:00Z", "expires_at": "2027-01-01T00:00:00Z",
        }
        item.plan["actions"] = ["policy:change"]
        item.plan["scope"]["paths"] = ["governance/**"]
        item.plan["scope"]["permissions"] = ["contents:read", "contents:write"]
        item.plan["limits"] = {"max_runtime_seconds": 1800, "max_attempts": 1,
                              "max_operations": 1}
        item.operation.update({
            "action": "policy:change", "kind": "policy_change",
            "permissions": ["contents:read", "contents:write"],
            "scope": {"paths": ["governance/policy.md"]},
            "deadline_seconds": 600,
        })
        return item.refresh()

    def with_check(self, name, conclusion="success", status="completed"):
        item = self.clone()
        item.evidence["checks"][name] = {"head_sha": item.plan["source_sha"], "status": status,
                                        "conclusion": conclusion}
        return item.refresh()

    def fail_check(self, name="unit"):
        return self.with_check(name, "failure")

    def resign(self):
        binding = verifier_binding(self.plan, self.operation, self.evidence)
        self.verifier["key_id"] = self.key_id
        self.verifier["binding_sha256"] = digest_of(binding)
        self.verifier["signature"] = base64.b64encode(
            self.private.sign(canonical(binding))).decode()
        return self

    def without_bind(self):
        """Evidence that is internally hashed and signed but carries no A1 bind."""
        item = self.clone()
        item.evidence.pop("bind", None)
        item.evidence["evidence_sha256"] = evidence_digest(item.evidence)
        return item.resign()

    def parts(self):
        return (self.policy, self.plan, self.evidence, self.operation, self.verifier)

    def evaluate(self, ledger=None, now=None):
        from federation_automation.policy import evaluate
        return evaluate(self.plan, self.operation, self.policy, self.evidence,
                        self.verifier, now=self.now if now is None else now, ledger=ledger)