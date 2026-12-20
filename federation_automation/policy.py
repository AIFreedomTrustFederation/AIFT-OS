"""A0-A3 executable authorization: classification, scope, limits and fail-closed gates.

This module extends the existing ``federation_automation`` package. It is a
policy and decision library, not a service: it owns no clock of its own beyond an
injected callable, no queue, no credentials and no network. Every check fails
closed. Unknown inputs, missing evidence, malformed plans, unclassified
operations and any failed required check produce a denial (or a read-only
restriction), never an allow.

Levels (V43 Article VI):

  A0  routine automation; automated verification only
  A1  automated verification bound to the exact commit and policy version
  A2  explicit standing authorization + independent verifier + predefined limits
  A3  sovereign authorization; fails closed without a separate sovereign grant
  UNCLASSIFIED  defaults to restricted: no write, no new authority

The plan is the operator/requester's request. The evidence is an independent
collector's observation. The verifier is a different enrolled host. None of the
three is trusted because it says so: the plan hash is recomputed, the evidence
hash is recomputed, the verifier signature is checked against an enrolled public
key, and every scope is intersected rather than replaced.
"""
import fnmatch
import hashlib
import json
import re
import time

POLICY_SCHEMA = "aift.policy/v1"
PLAN_SCHEMA = "aift.plan/v1"
OPERATION_SCHEMA = "aift.operation/v1"
EVIDENCE_SCHEMA = "aift.authorization-evidence/v1"
VERIFIER_SCHEMA = "aift.independent-verification/v1"

A0, A1, A2, A3 = "A0", "A1", "A2", "A3"
UNCLASSIFIED = "UNCLASSIFIED"
LEVELS = (A0, A1, A2, A3, UNCLASSIFIED)
DECISIONS = ("allow", "deny")
RESTRICTIONS = ("none", "read_only")

SHA = re.compile(r"[0-9a-f]{40}\Z")
HEX64 = re.compile(r"[0-9a-f]{64}\Z")
IDENT = re.compile(r"[A-Za-z0-9][A-Za-z0-9:._/@+=-]{0,199}\Z")
STAMP = re.compile(r"\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}(?:\.\d{1,6})?Z\Z")
REPO = re.compile(r"AIFreedomTrustFederation/[A-Za-z0-9_.-]+\Z")
PERMISSION = re.compile(r"[a-z_][a-z0-9_-]*:(?:read|write|maintain|admin|triage|push)\Z")

A3_ACTIONS = frozenset({
    "policy:change", "constitutional:change", "authorization:change",
    "credential:issue", "credential:escalate", "financial:authority",
    "legal:commit", "archive:destructive", "privacy:disclose",
    "deploy:sovereign", "merge:sovereign", "secret:rotate",
})
A2_ACTIONS = frozenset({
    "merge", "deploy", "rollback", "release:cut", "credential:rotate",
    "repository:write", "branch:protect", "secrets:update", "rollback:cut",
})
A1_ACTIONS = frozenset({
    "docs:format", "docs:proposal", "proposal:create", "test:run",
    "source:verify", "docs:format:proposal",
})
A0_ACTIONS = frozenset({"audit:read", "queue:inspect", "status:read"})

PROTECTED_WRITE_KINDS = frozenset({"push", "merge", "deploy", "rollback"})
FINANCIAL_ACTIONS = frozenset({"deploy", "merge", "rollback", "release:cut",
                             "financial:authority", "purchase"})
A3_PATH_TERMS = ("governan", "doctrin", "constitut", "sovereign", "credential",
                 "secret", "finance", "legal", "privacy", "auth")
A2_PATH_TERMS = ("security", "identity", "trust", "policy", "deploy",
                 "recovery", "release", "backup", "migration")

SENSITIVE_RE = re.compile(
    r"governan|doctrin|constitut|sovereign|trust|identit|secur|credential|"
    r"policy|auth|deploy|finance|legal|secret|release|recovery|migration|backup",
    re.I,
)
A3_RE = re.compile(
    r"governan|doctrin|constitut|sovereign|credential|secret|finance|legal|"
    r"privacy|auth\b", re.I,
)


class PolicyError(Exception):
    """The policy, plan, operation, evidence or verifier is malformed."""


def canonical(value):
    return json.dumps(value, sort_keys=True, separators=(",", ":"),
                      ensure_ascii=False).encode()


def digest_of(value):
    return hashlib.sha256(canonical(value)).hexdigest()


def plan_digest(plan):
    """The plan's self-hash, recomputed over everything but the hash itself."""
    body = {k: v for k, v in plan.items() if k != "plan_sha256"}
    return digest_of(body)


def evidence_digest(evidence):
    body = {k: v for k, v in evidence.items() if k != "evidence_sha256"}
    return digest_of(body)


def verifier_binding(plan, operation, evidence):
    """What an independent verifier must sign and what the gate recomputes."""
    return {
        "plan_sha256": plan["plan_sha256"],
        "operation_nonce": operation["operation_nonce"],
        "source_sha": plan["source_sha"],
        "policy_version": plan["policy_version"],
        "evidence_sha256": evidence["evidence_sha256"],
    }


def _stamp(seconds):
    return time.strftime("%Y-%m-%dT%H:%M:%SZ", time.gmtime(seconds))


def _epoch(stamp):
    import calendar
    whole = stamp.split(".")[0].rstrip("Z")
    frac = float("0." + stamp[:-1].split(".")[1]) if "." in stamp else 0.0
    return calendar.timegm(time.strptime(whole, "%Y-%m-%dT%H:%M:%S")) + frac


def _is_stamp(value):
    return isinstance(value, str) and bool(STAMP.fullmatch(value))


def _is_sha(value):
    return isinstance(value, str) and bool(SHA.fullmatch(value))


def _is_hex64(value):
    return isinstance(value, str) and bool(HEX64.fullmatch(value))


def _keys(value, required, optional, label):
    if not isinstance(value, dict):
        raise PolicyError(label + " must be an object")
    missing = sorted(set(required) - set(value))
    extra = sorted(set(value) - set(required) - set(optional))
    if missing:
        raise PolicyError(label + " missing fields: " + ", ".join(missing))
    if extra:
        raise PolicyError(label + " unknown fields: " + ", ".join(extra))


def _int(value, low, high, label):
    if isinstance(value, bool) or not isinstance(value, int) or not low <= value <= high:
        raise PolicyError(label + " must be an integer in [" + str(low) + ", " + str(high) + "]")
    return value


def _number(value, low, high, label):
    if isinstance(value, bool) or not isinstance(value, (int, float)) or not low <= value <= high:
        raise PolicyError(label + " must be a number in [" + str(low) + ", " + str(high) + "]")
    return value


def _string(value, label, maximum=400):
    if not isinstance(value, str) or not value or len(value) > maximum:
        raise PolicyError(label + " must be a non-empty string")
    if any(ord(ch) < 32 for ch in value):
        raise PolicyError(label + " contains control characters")
    return value


def _list(value, label, maximum=100):
    if not isinstance(value, list) or not 0 <= len(value) <= maximum:
        raise PolicyError(label + " must be a list")
    return value


def _paths(value, label, maximum=200):
    if not isinstance(value, list) or not 0 < len(value) <= maximum:
        raise PolicyError(label + " must be a non-empty list of paths")
    out = []
    for item in value:
        if (not isinstance(item, str) or not item or item.startswith("/")
                or "\\" in item or ".." in item.split("/")
                or any(ord(ch) < 32 for ch in item)):
            raise PolicyError(label + " contains an invalid path")
        out.append(item)
    if len(set(out)) != len(out):
        raise PolicyError(label + " contains duplicate paths")
    return out


def _permissions(value, label):
    if not isinstance(value, list) or not value:
        raise PolicyError(label + " must be a non-empty list")
    out = []
    for item in value:
        if not isinstance(item, str) or not PERMISSION.fullmatch(item):
            raise PolicyError(label + " contains an invalid permission")
        out.append(item)
    if len(set(out)) != len(out):
        raise PolicyError(label + " contains duplicate permissions")
    return out


def _repositories(value, label):
    if not isinstance(value, list) or not value:
        raise PolicyError(label + " must be a non-empty list")
    out = []
    for item in value:
        if not isinstance(item, str) or not REPO.fullmatch(item):
            raise PolicyError(label + " contains a repository outside the Federation account")
        out.append(item)
    if len(set(out)) != len(out):
        raise PolicyError(label + " contains duplicate repositories")
    return out


def _check(entry, label):
    _keys(entry, {"head_sha", "status", "conclusion"}, set(), label)
    if not _is_sha(entry["head_sha"]):
        raise PolicyError(label + " head_sha must be a full commit SHA")
    if entry["status"] not in ("queued", "in_progress", "completed", "waiting", "requested"):
        raise PolicyError(label + " has an invalid status")
    if entry["conclusion"] not in (None, "success", "failure", "cancelled", "timed_out",
                                   "action_required", "stale", "neutral", "skipped"):
        raise PolicyError(label + " has an invalid conclusion")


def _validate_policy(policy):
    _keys(policy, {"schema", "policy_id", "policy_version", "repositories", "default_level",
                  "tiers", "standing_authorizations", "independent_verifiers",
                  "sovereign_principals", "revoked", "financial", "protected_integration",
                  "deployment", "limits"},
          {"decision_ttl_seconds"}, "policy")
    if policy["schema"] != POLICY_SCHEMA:
        raise PolicyError("unsupported policy schema")
    _string(policy["policy_id"], "policy_id", 120)
    _string(policy["policy_version"], "policy_version", 120)
    _repositories(policy["repositories"], "policy.repositories")
    if policy["default_level"] not in LEVELS:
        raise PolicyError("policy.default_level invalid")
    tiers = policy["tiers"]
    if not isinstance(tiers, dict) or set(tiers) != set(LEVELS[:-1]):
        raise PolicyError("policy.tiers must contain exactly A0-A3")
    for level, tier in tiers.items():
        _keys(tier, {"permissions", "max_runtime_seconds", "max_attempts", "max_operations"},
              set(), "policy.tiers." + level)
        _permissions(tier["permissions"], "policy.tiers." + level + ".permissions")
        _int(tier["max_runtime_seconds"], 30, 1800, "policy.tiers." + level + ".max_runtime_seconds")
        _int(tier["max_attempts"], 1, 100, "policy.tiers." + level + ".max_attempts")
        _int(tier["max_operations"], 1, 100, "policy.tiers." + level + ".max_operations")
    _list(policy["standing_authorizations"], "policy.standing_authorizations", 100)
    seen = set()
    for item in policy["standing_authorizations"]:
        _keys(item, {"id", "principal", "approver", "actions", "repositories", "paths",
                    "permissions", "max_runtime_seconds", "max_attempts", "max_amount",
                    "currency", "granted_at", "expires_at"},
              set(), "standing_authorization")
        _string(item["id"], "standing_authorization.id", 120)
        if item["id"] in seen:
            raise PolicyError("duplicate standing_authorization id")
        seen.add(item["id"])
        _string(item["principal"], "standing_authorization.principal", 120)
        _string(item["approver"], "standing_authorization.approver", 120)
        _list(item["actions"], "standing_authorization.actions", 100)
        _repositories(item["repositories"], "standing_authorization.repositories")
        _paths(item["paths"], "standing_authorization.paths")
        _permissions(item["permissions"], "standing_authorization.permissions")
        _int(item["max_runtime_seconds"], 30, 1800, "standing_authorization.max_runtime_seconds")
        _int(item["max_attempts"], 1, 100, "standing_authorization.max_attempts")
        _number(item["max_amount"], 0, 1e15, "standing_authorization.max_amount")
        _string(item["currency"], "standing_authorization.currency", 8)
        _string(item["granted_at"], "standing_authorization.granted_at", 40)
        _string(item["expires_at"], "standing_authorization.expires_at", 40)
        if not _is_stamp(item["granted_at"]) or not _is_stamp(item["expires_at"]):
            raise PolicyError("standing_authorization timestamps invalid")
        if _epoch(item["expires_at"]) <= _epoch(item["granted_at"]):
            raise PolicyError("standing_authorization expires before it was granted")
    _list(policy["independent_verifiers"], "policy.independent_verifiers", 100)
    verifiers = set()
    for item in policy["independent_verifiers"]:
        _keys(item, {"host_id", "key_id", "public_key_pem"}, set(), "independent_verifier")
        _string(item["host_id"], "independent_verifier.host_id", 120)
        _is_hex64(item["key_id"]) or (_ for _ in ()).throw(PolicyError("independent_verifier.key_id invalid"))
        if "PRIVATE KEY" in item["public_key_pem"] or "PUBLIC KEY" not in item["public_key_pem"]:
            raise PolicyError("private key material in independent_verifiers")
        if item["host_id"] in verifiers:
            raise PolicyError("duplicate independent_verifier host_id")
        verifiers.add(item["host_id"])
    _list(policy["sovereign_principals"], "policy.sovereign_principals", 100)
    for item in policy["sovereign_principals"]:
        _string(item, "sovereign_principals entry", 120)
    _list(policy["revoked"], "policy.revoked", 1000)
    for item in policy["revoked"]:
        _keys(item, {"id", "type", "value", "revoked_at", "revoker", "reason"}, set(), "revocation")
        _string(item["id"], "revocation.id", 120)
        if item["type"] not in ("authorization", "principal", "plan"):
            raise PolicyError("revocation.type invalid")
        _string(item["value"], "revocation.value", 200)
        _string(item["revoked_at"], "revocation.revoked_at", 40)
        _string(item["revoker"], "revocation.revoker", 120)
        _string(item["reason"], "revocation.reason", 500)
    fin = policy["financial"]
    _keys(fin, {"enabled", "currency", "ceiling", "reserved", "reserve_floor", "available"},
          set(), "policy.financial")
    if not isinstance(fin["enabled"], bool):
        raise PolicyError("policy.financial.enabled must be boolean")
    _string(fin["currency"], "policy.financial.currency", 8)
    for key in ("ceiling", "reserved", "reserve_floor", "available"):
        _number(fin[key], 0, 1e15, "policy.financial." + key)
    if fin["reserved"] + fin["reserve_floor"] > fin["available"]:
        raise PolicyError("policy.financial reserve does not fit inside available funds")
    prot = policy["protected_integration"]
    _keys(prot, {"required", "required_checks"}, set(), "policy.protected_integration")
    if not isinstance(prot["required"], bool):
        raise PolicyError("protected_integration.required must be boolean")
    _list(prot["required_checks"], "protected_integration.required_checks", 100)
    dep = policy["deployment"]
    _keys(dep, {"enabled", "targets", "required_checks"}, set(), "policy.deployment")
    if not isinstance(dep["enabled"], bool):
        raise PolicyError("deployment.enabled must be boolean")
    _list(dep["targets"], "deployment.targets", 100)
    _list(dep["required_checks"], "deployment.required_checks", 100)
    limits = policy["limits"]
    _keys(limits, {"max_runtime_seconds", "max_attempts", "max_operations"}, set(), "policy.limits")
    _int(limits["max_runtime_seconds"], 30, 1800, "policy.limits.max_runtime_seconds")
    _int(limits["max_attempts"], 1, 100, "policy.limits.max_attempts")
    _int(limits["max_operations"], 1, 100, "policy.limits.max_operations")
    if "decision_ttl_seconds" in policy:
        _int(policy["decision_ttl_seconds"], 60, 86400, "policy.decision_ttl_seconds")
    return policy


def load_policy(data):
    if not isinstance(data, dict):
        raise PolicyError("policy must be an object")
    return _validate_policy(data)


def _validate_plan(plan):
    _keys(plan, {"schema", "plan_id", "policy_id", "policy_version", "plan_sha256", "repository",
                "source_sha", "base_sha", "requester", "requested_at", "valid_from", "valid_until",
                "actions", "scope", "limits", "operation_count", "checks", "standing_authorization",
                "sovereign_grant", "financial"},
          {"rollback"}, "plan")
    if plan["schema"] != PLAN_SCHEMA:
        raise PolicyError("unsupported plan schema")
    _string(plan["plan_id"], "plan.plan_id", 120)
    _string(plan["policy_id"], "plan.policy_id", 120)
    _string(plan["policy_version"], "plan.policy_version", 120)
    if not _is_hex64(plan["plan_sha256"]):
        raise PolicyError("plan.plan_sha256 must be a SHA-256")
    if not _is_sha(plan["source_sha"]):
        raise PolicyError("plan.source_sha must be a full commit SHA")
    if not _is_sha(plan["base_sha"]):
        raise PolicyError("plan.base_sha must be a full commit SHA")
    _string(plan["requester"], "plan.requester", 120)
    for key in ("requested_at", "valid_from", "valid_until"):
        _string(plan[key], "plan." + key, 40)
        if not _is_stamp(plan[key]):
            raise PolicyError("plan." + key + " must be a UTC stamp")
    if _epoch(plan["valid_until"]) < _epoch(plan["valid_from"]):
        raise PolicyError("plan.valid_until precedes valid_from")
    _list(plan["actions"], "plan.actions", 100)
    _keys(plan["scope"], {"paths", "permissions", "repositories", "credential_expires_at"}, set(),
          "plan.scope")
    _paths(plan["scope"]["paths"], "plan.scope.paths")
    _permissions(plan["scope"]["permissions"], "plan.scope.permissions")
    _repositories(plan["scope"]["repositories"], "plan.scope.repositories")
    _string(plan["scope"]["credential_expires_at"], "plan.scope.credential_expires_at", 40)
    if not _is_stamp(plan["scope"]["credential_expires_at"]):
        raise PolicyError("plan.scope.credential_expires_at invalid")
    _keys(plan["limits"], {"max_runtime_seconds", "max_attempts", "max_operations"}, set(),
          "plan.limits")
    _int(plan["limits"]["max_runtime_seconds"], 30, 1800, "plan.limits.max_runtime_seconds")
    _int(plan["limits"]["max_attempts"], 1, 100, "plan.limits.max_attempts")
    _int(plan["limits"]["max_operations"], 1, 100, "plan.limits.max_operations")
    _int(plan["operation_count"], 1, 100, "plan.operation_count")
    _list(plan["checks"], "plan.checks", 100)
    if plan["standing_authorization"] is not None:
        _string(plan["standing_authorization"], "plan.standing_authorization", 120)
    if plan["sovereign_grant"] is not None:
        grant = plan["sovereign_grant"]
        _keys(grant, {"principal", "actions", "repositories", "paths", "permissions",
                     "max_amount", "currency", "granted_at", "expires_at"},
              set(), "sovereign_grant")
        _string(grant["principal"], "sovereign_grant.principal", 120)
        _list(grant["actions"], "sovereign_grant.actions", 100)
        _repositories(grant["repositories"], "sovereign_grant.repositories")
        _paths(grant["paths"], "sovereign_grant.paths")
        _permissions(grant["permissions"], "sovereign_grant.permissions")
        _number(grant["max_amount"], 0, 1e15, "sovereign_grant.max_amount")
        _string(grant["currency"], "sovereign_grant.currency", 8)
        _string(grant["granted_at"], "sovereign_grant.granted_at", 40)
        _string(grant["expires_at"], "sovereign_grant.expires_at", 40)
        if not _is_stamp(grant["granted_at"]) or not _is_stamp(grant["expires_at"]):
            raise PolicyError("sovereign_grant timestamps invalid")
    fin = plan["financial"]
    _keys(fin, {"max_amount", "currency"}, set(), "plan.financial")
    _number(fin["max_amount"], 0, 1e15, "plan.financial.max_amount")
    _string(fin["currency"], "plan.financial.currency", 8)
    if "rollback" in plan:
        rollback = plan["rollback"]
        _keys(rollback, {"of", "target_sha"}, set(), "plan.rollback")
        _string(rollback["of"], "plan.rollback.of", 120)
        if not _is_sha(rollback["target_sha"]):
            raise PolicyError("plan.rollback.target_sha invalid")
    if plan["standing_authorization"] and plan["sovereign_grant"]:
        raise PolicyError("plan cannot claim both a standing and a sovereign grant")
    return plan


def _validate_operation(operation):
    _keys(operation, {"schema", "operation_id", "operation_nonce", "action", "kind", "repository",
                     "source_sha", "plan_sha256", "requester", "requested_at", "attempt",
                     "permissions", "scope", "deadline_seconds", "transport", "bypass",
                     "approver", "amount", "deployment", "rollback_of"},
          {"retry_transient"}, "operation")
    if operation["schema"] != OPERATION_SCHEMA:
        raise PolicyError("unsupported operation schema")
    _string(operation["operation_id"], "operation.operation_id", 120)
    _string(operation["operation_nonce"], "operation.operation_nonce", 120)
    _string(operation["action"], "operation.action", 120)
    _string(operation["kind"], "operation.kind", 120)
    if not REPO.fullmatch(operation["repository"]):
        raise PolicyError("operation.repository outside the Federation account")
    if not _is_sha(operation["source_sha"]):
        raise PolicyError("operation.source_sha must be a full commit SHA")
    _is_hex64(operation["plan_sha256"]) or (_ for _ in ()).throw(PolicyError("operation.plan_sha256 invalid"))
    _string(operation["requester"], "operation.requester", 120)
    _string(operation["requested_at"], "operation.requested_at", 40)
    _int(operation["attempt"], 1, 100, "operation.attempt")
    _permissions(operation["permissions"], "operation.permissions")
    _keys(operation["scope"], {"paths"}, set(), "operation.scope")
    _paths(operation["scope"]["paths"], "operation.scope.paths")
    _int(operation["deadline_seconds"], 1, 1800, "operation.deadline_seconds")
    if operation["transport"] not in ("pull_request", "direct"):
        raise PolicyError("operation.transport invalid")
    if not isinstance(operation["bypass"], bool):
        raise PolicyError("operation.bypass must be boolean")
    if operation["approver"] is not None:
        _string(operation["approver"], "operation.approver", 120)
    if operation["amount"] is not None:
        _keys(operation["amount"], {"value", "currency"}, set(), "operation.amount")
        _number(operation["amount"]["value"], 0, 1e15, "operation.amount.value")
        _string(operation["amount"]["currency"], "operation.amount.currency", 8)
    if operation["deployment"] is not None:
        _keys(operation["deployment"], {"target", "deployed_sha", "verified_sha", "rollback_plan"},
              set(), "operation.deployment")
        _string(operation["deployment"]["target"], "operation.deployment.target", 120)
        if not _is_sha(operation["deployment"]["deployed_sha"]):
            raise PolicyError("operation.deployment.deployed_sha invalid")
        if not _is_sha(operation["deployment"]["verified_sha"]):
            raise PolicyError("operation.deployment.verified_sha invalid")
        _string(operation["deployment"]["rollback_plan"], "operation.deployment.rollback_plan", 500)
    if operation["rollback_of"] is not None:
        _string(operation["rollback_of"], "operation.rollback_of", 120)
    if "retry_transient" in operation and not isinstance(operation["retry_transient"], bool):
        raise PolicyError("operation.retry_transient must be boolean")
    return operation


def _validate_evidence(evidence):
    _keys(evidence, {"schema", "evidence_id", "repository", "observed_sha", "base_sha",
                    "coverage_complete", "observed_at", "expires_at", "checks",
                    "protected_branch_verified", "bypass", "evidence_sha256"},
          {"deployed_sha", "health_checks", "rollback_target_sha", "rollback_target_verified",
          "bind"},
          "evidence")
    if evidence.get("bind") is not None:
        bind = evidence["bind"]
        _keys(bind, {"policy_version", "plan_sha256", "source_sha"}, set(), "evidence.bind")
        _string(bind["policy_version"], "evidence.bind.policy_version", 120)
        if not _is_hex64(bind["plan_sha256"]) or not _is_sha(bind["source_sha"]):
            raise PolicyError("evidence.bind SHAs invalid")
    if evidence["schema"] != EVIDENCE_SCHEMA:
        raise PolicyError("unsupported evidence schema")
    _string(evidence["evidence_id"], "evidence.evidence_id", 120)
    if not REPO.fullmatch(evidence["repository"]):
        raise PolicyError("evidence.repository outside the Federation account")
    if not _is_sha(evidence["observed_sha"]):
        raise PolicyError("evidence.observed_sha invalid")
    if not _is_sha(evidence["base_sha"]):
        raise PolicyError("evidence.base_sha invalid")
    if not isinstance(evidence["coverage_complete"], bool):
        raise PolicyError("evidence.coverage_complete must be boolean")
    _string(evidence["observed_at"], "evidence.observed_at", 40)
    _string(evidence["expires_at"], "evidence.expires_at", 40)
    if not _is_stamp(evidence["observed_at"]) or not _is_stamp(evidence["expires_at"]):
        raise PolicyError("evidence timestamps invalid")
    if not isinstance(evidence["checks"], dict):
        raise PolicyError("evidence.checks must be an object")
    for name, check in evidence["checks"].items():
        _check(check, "evidence.checks." + str(name)[:80])
    if not isinstance(evidence["protected_branch_verified"], bool):
        raise PolicyError("evidence.protected_branch_verified must be boolean")
    if not isinstance(evidence["bypass"], bool):
        raise PolicyError("evidence.bypass must be boolean")
    _is_hex64(evidence["evidence_sha256"]) or (_ for _ in ()).throw(PolicyError("evidence.evidence_sha256 invalid"))
    for key in ("deployed_sha", "rollback_target_sha"):
        if key in evidence and evidence[key] is not None and not _is_sha(evidence[key]):
            raise PolicyError("evidence." + key + " invalid")
    if "health_checks" in evidence and evidence["health_checks"] is not None:
        if not isinstance(evidence["health_checks"], dict):
            raise PolicyError("evidence.health_checks must be an object")
        for name, conclusion in evidence["health_checks"].items():
            if conclusion not in ("success", "failure", "pending", "skipped"):
                raise PolicyError("evidence.health_checks has an invalid conclusion")
    if "rollback_target_verified" in evidence and evidence["rollback_target_verified"] is not None:
        if not isinstance(evidence["rollback_target_verified"], bool):
            raise PolicyError("evidence.rollback_target_verified invalid")
    return evidence


def _validate_verifier(verifier):
    _keys(verifier, {"schema", "host_id", "key_id", "binding_sha256", "signature"}, set(),
          "verifier")
    if verifier["schema"] != VERIFIER_SCHEMA:
        raise PolicyError("unsupported verifier schema")
    _string(verifier["host_id"], "verifier.host_id", 120)
    _is_hex64(verifier["key_id"]) or (_ for _ in ()).throw(PolicyError("verifier.key_id invalid"))
    _is_hex64(verifier["binding_sha256"]) or (
        _ for _ in ()).throw(PolicyError("verifier.binding_sha256 invalid"))
    _string(verifier["signature"], "verifier.signature", 1000)
    return verifier


def _verifier_entry(policy, host_id):
    for item in policy["independent_verifiers"]:
        if item["host_id"] == host_id:
            return item
    return None


def _independent_verification_ok(verifier, policy, plan, operation, evidence):
    """Return (ok, host_id, reason). Signature and binding are both checked."""
    from .evidence import TrustedKeys

    host = verifier["host_id"]
    entry = _verifier_entry(policy, host)
    if entry is None:
        return False, None, "independent_verifier_not_enrolled"
    if entry["key_id"] != verifier["key_id"]:
        return False, None, "independent_verifier_key_mismatch"
    binding = verifier_binding(plan, operation, evidence)
    if verifier["binding_sha256"] != digest_of(binding):
        return False, None, "independent_verification_binding_mismatch"
    try:
        trusted = TrustedKeys([entry["public_key_pem"].encode()], [host])
        if not trusted.verify(canonical(binding), verifier["signature"], verifier["key_id"]):
            return False, None, "independent_verification_signature_invalid"
    except Exception:
        return False, None, "verification_unavailable"
    if host in (operation["requester"], plan["requester"]):
        return False, host, "verifier_not_independent"
    return True, host, None


def _sensitive(paths, terms):
    return any(any(term in path.lower() for term in terms) for path in paths)


def _path_allowed(pattern, path):
    """Match a scope pattern. Supports literal paths, ``*`` within a segment,
    ``?`` and ``**`` across segments. Used for every scope intersection."""
    if not isinstance(pattern, str) or not isinstance(path, str):
        return False
    if pattern == path:
        return True
    if pattern.endswith("/**"):
        root = pattern[:-3]
        return path == root or path.startswith(root + "/")
    if "**" in pattern:
        regex = "^" + re.escape(pattern).replace(r"\*\*", ".*").replace(r"\*", "[^/]*") + "$"
        return re.fullmatch(regex, path) is not None
    return fnmatch.fnmatch(path, pattern)


def _paths_allowed(patterns, paths):
    return all(any(_path_allowed(pattern, path) for pattern in patterns) for path in paths)


def classify(plan, operation, policy):
    """Classify the *operation* (never the plan label). Fails closed to UNCLASSIFIED."""
    action = operation["action"]
    kind = operation["kind"]
    paths = list(operation["scope"]["paths"])
    amount = float((operation.get("amount") or {}).get("value") or 0)
    if action in A3_ACTIONS or kind in ("policy_change", "credential_issue"):
        return A3, ["sovereign_action"]
    if action in A2_ACTIONS or kind in PROTECTED_WRITE_KINDS:
        return A2, ["protected_or_sensitive_action"]
    if _sensitive(paths, A3_PATH_TERMS):
        return A3, ["sovereign_path"]
    if _sensitive(paths, A2_PATH_TERMS) or amount > 0:
        return A2, ["sensitive_path_or_financial"]
    if action in A1_ACTIONS or any(p.endswith(":write") for p in operation["permissions"]):
        return A1, ["automated_verification_required"]
    if action in A0_ACTIONS:
        return A0, ["routine"]
    return UNCLASSIFIED, ["unclassified_operation"]


def _check_required(evidence, plan, now):
    """Every required check must be completed, successful and on the exact commit."""
    reasons = []
    for name in plan["checks"]:
        check = evidence["checks"].get(name)
        if check is None:
            reasons.append("required_check_missing")
            continue
        if check["head_sha"] != plan["source_sha"]:
            reasons.append("check_head_mismatch")
        if check["status"] != "completed":
            reasons.append("check_incomplete")
        elif check["conclusion"] != "success":
            reasons.append("check_failed")
    return reasons


def _limit_reasons(plan, operation, policy, level):
    tier = policy["tiers"][level] if level in policy["tiers"] else policy["tiers"][A2]
    max_runtime = min(policy["limits"]["max_runtime_seconds"],
                     plan["limits"]["max_runtime_seconds"],
                     tier["max_runtime_seconds"])
    max_attempts = min(policy["limits"]["max_attempts"],
                      plan["limits"]["max_attempts"], tier["max_attempts"])
    max_operations = min(policy["limits"]["max_operations"],
                        plan["limits"]["max_operations"], tier["max_operations"])
    reasons = []
    if operation["deadline_seconds"] > max_runtime:
        reasons.append("limit_exceeded")
    if operation["attempt"] > max_attempts:
        reasons.append("attempt_limit_reached")
    if plan["operation_count"] > max_operations:
        reasons.append("plan_operation_limit")
    return {
        "max_runtime_seconds": max_runtime,
        "max_attempts": max_attempts,
        "remaining_attempts": max(0, max_attempts - operation["attempt"]),
        "max_operations": max_operations,
    }, reasons


def _revocations(policy, ledger):
    """Static revocations plus revocation records in the existing receipt ledger."""
    out = [{"id": item["id"], "type": item["type"], "value": item["value"]}
           for item in policy.get("revoked", [])]
    if ledger is not None:
        for record in ledger.authorization_records():
            if record.get("record_type") == "revocation":
                out.append({"id": record["execution_id"], "type": record["target_type"],
                            "value": record["target"]})
    return out


def _revocation_reasons(plan, operation, evidence, verifier, policy, ledger, revocations):
    """A live authorization, principal or plan may be revoked at any time."""
    live = {
        plan["plan_id"]: "plan",
        plan.get("standing_authorization"): "authorization",
        operation["requester"]: "principal",
        plan["requester"]: "principal",
        (verifier or {}).get("host_id"): "principal",
    }
    reasons = []
    for item in revocations:
        target = item.get("value")
        if not target or target not in live:
            continue
        kind = live[target]
        if item.get("type") != kind:
            continue
        reasons.append("authorization_revoked" if kind == "authorization"
                       else "plan_revoked" if kind == "plan" else "principal_revoked")
    return sorted(set(reasons))


def _financial_reasons(plan, operation, policy, standing, sovereign):
    amount = float((operation.get("amount") or {}).get("value") or 0)
    currency = (operation.get("amount") or {}).get("currency")
    fin = policy["financial"]
    plan_fin = plan["financial"]
    if amount <= 0 and plan_fin["max_amount"] <= 0 and operation["action"] not in FINANCIAL_ACTIONS:
        return [], {"amount": 0.0, "currency": currency or fin["currency"],
                    "ceiling": min(fin["ceiling"], plan_fin["max_amount"]),
                    "reserve_floor": fin["reserve_floor"],
                    "spendable": fin["available"] - fin["reserved"] - fin["reserve_floor"]}
    reasons = []
    if not fin["enabled"]:
        reasons.append("financial_operations_not_authorized")
    if amount > 0 and currency != fin["currency"]:
        reasons.append("financial_currency_mismatch")
    ceiling = min(fin["ceiling"], plan_fin["max_amount"])
    if standing is not None:
        ceiling = min(ceiling, standing["max_amount"])
    if sovereign is not None:
        ceiling = min(ceiling, sovereign["max_amount"])
    if amount > ceiling:
        reasons.append("financial_ceiling_exceeded")
    spendable = fin["available"] - fin["reserved"] - fin["reserve_floor"]
    if amount > spendable:
        reasons.append("reserve_guard_violated")
    return reasons, {"amount": amount, "currency": currency or fin["currency"],
                    "ceiling": ceiling, "reserve_floor": fin["reserve_floor"],
                    "spendable": spendable}


def _standing(plan, policy):
    if not plan.get("standing_authorization"):
        return None
    for item in policy["standing_authorizations"]:
        if item["id"] == plan["standing_authorization"]:
            return item
    return None


def _scope_reasons(plan, operation, policy, level):
    tier = policy["tiers"].get(level, policy["tiers"][A2])
    reasons = []
    if operation["repository"] != plan["repository"]:
        reasons.append("plan_repository_mismatch")
    if operation["repository"] not in plan["scope"]["repositories"]:
        reasons.append("repository_outside_plan")
    if operation["repository"] not in policy["repositories"]:
        reasons.append("repository_outside_scope")
    if operation["action"] not in plan["actions"]:
        reasons.append("action_not_in_plan")
    if not _paths_allowed(plan["scope"]["paths"], operation["scope"]["paths"]):
        reasons.append("scope_outside_plan")
    if set(operation["permissions"]) != set(plan["scope"]["permissions"]):
        reasons.append("permission_scope_mismatch")
    if not set(plan["scope"]["permissions"]) <= set(tier["permissions"]):
        reasons.append("permission_not_in_tier")
    return reasons


def _binding_reasons(plan, operation, evidence, policy, ledger, now):
    reasons = []
    if plan["policy_id"] != policy["policy_id"]:
        reasons.append("policy_id_mismatch")
    if plan["policy_version"] != policy["policy_version"]:
        reasons.append("policy_version_mismatch")
    if plan["plan_sha256"] != plan_digest(plan):
        reasons.append("plan_tampered")
    if operation["plan_sha256"] != plan["plan_sha256"]:
        reasons.append("plan_binding_mismatch")
    if operation["source_sha"] != plan["source_sha"]:
        reasons.append("source_sha_drift")
    if evidence["observed_sha"] != plan["source_sha"]:
        reasons.append("stale_or_drifted_plan")
    if evidence["evidence_sha256"] != evidence_digest(evidence):
        reasons.append("evidence_tampered")
    if evidence["repository"] != plan["repository"]:
        reasons.append("evidence_repository_mismatch")
    if evidence["base_sha"] != plan["base_sha"]:
        reasons.append("base_sha_drift")
    if _epoch(evidence["expires_at"]) < now:
        reasons.append("evidence_expired")
    if not evidence["coverage_complete"]:
        reasons.append("evidence_partial")
    reasons.extend(_check_required(evidence, plan, now))
    if evidence["bypass"] or operation["bypass"]:
        reasons.append("bypass_attempted")
    # A1 (and above) binds the exact commit and policy version in the evidence.
    if level_of(plan, operation, policy) in (A1, A2, A3):
        bind = evidence.get("bind")
        if (not isinstance(bind, dict)
                or bind.get("policy_version") != plan["policy_version"]
                or bind.get("plan_sha256") != plan["plan_sha256"]
                or bind.get("source_sha") != plan["source_sha"]):
            reasons.append("automated_verification_binding_missing")
    return sorted(set(reasons))


def level_of(plan, operation, policy):
    return classify(plan, operation, policy)[0]


def _protected_integration_reasons(plan, operation, evidence, policy, level):
    """Protected integration, deployment verification and rollback controls.

    A merge or push is not an ordinary write: it needs the protected branch to
    have been verified at the exact base, a pull request (never a direct push),
    a reviewer who is not the requester, and the required checks. A deployment
    needs post-deploy evidence on the exact SHA and a verified rollback plan.
    A rollback needs a pre-authorized target that the collector verified.
    """
    reasons = []
    kind = operation["kind"]
    if kind in ("push", "merge", "deploy"):
        for name in policy["protected_integration"]["required_checks"]:
            check = evidence["checks"].get(name)
            if (check is None or check["head_sha"] != plan["source_sha"]
                    or check["status"] != "completed" or check["conclusion"] != "success"):
                reasons.append("protected_check_missing")
    if kind in ("push", "merge"):
        if not evidence["protected_branch_verified"]:
            reasons.append("protected_branch_not_verified")
        if operation["transport"] != "pull_request":
            reasons.append("direct_push_not_authorized")
        if kind == "merge":
            if not operation.get("approver"):
                reasons.append("review_not_verified")
            elif operation["approver"] == operation["requester"]:
                reasons.append("self_approval_not_allowed")
    if kind == "deploy":
        if not policy["deployment"]["enabled"]:
            reasons.append("deployment_not_authorized")
        if (operation.get("deployment") or {}).get("target") not in policy["deployment"]["targets"]:
            reasons.append("deployment_target_not_allowed")
        if evidence.get("deployed_sha") != plan["source_sha"]:
            reasons.append("deployment_unverified")
        health = evidence.get("health_checks") or {}
        if not health or any(value != "success" for value in health.values()):
            reasons.append("deployment_health_unverified")
        if not (operation.get("deployment") or {}).get("rollback_plan"):
            reasons.append("rollback_plan_missing")
    if kind == "rollback":
        rollback = plan.get("rollback") or {}
        if not rollback or rollback.get("of") != operation.get("rollback_of"):
            reasons.append("rollback_target_unverified")
        if evidence.get("rollback_target_sha") != rollback.get("target_sha"):
            reasons.append("rollback_target_sha_mismatch")
        if evidence.get("rollback_target_verified") is not True:
            reasons.append("rollback_target_not_verified")
        if evidence.get("deployed_sha") == plan["source_sha"]:
            reasons.append("rollback_target_is_current_deploy")
    return sorted(set(reasons))


def evaluate(plan, operation, policy, evidence, verifier, *, now=None, ledger=None):
    """Evaluate one operation against one plan and return a sealed decision body.

    Every failure is recorded, never raised for a denied operation: a denied
    operation is itself auditable. Malformed *inputs* raise PolicyError because
    they are not an authorization request at all.
    """
    now = time.time() if now is None else float(now)
    level, classification_notes = classify(plan, operation, policy)
    reasons = list(classification_notes) if level == UNCLASSIFIED else []
    reasons.extend(_scope_reasons(plan, operation, policy, level))
    reasons.extend(_binding_reasons(plan, operation, evidence, policy, ledger, now))
    limits, limit_reasons = _limit_reasons(plan, operation, policy, level)
    reasons.extend(limit_reasons)
    if _epoch(plan["valid_until"]) < now:
        reasons.append("plan_expired")
    if _epoch(plan["valid_from"]) > now:
        reasons.append("plan_not_yet_valid")

    standing = _standing(plan, policy)
    sovereign = plan.get("sovereign_grant")
    tier = policy["tiers"].get(level, policy["tiers"][A2])

    if level == A3:
        if sovereign is None:
            reasons.append("sovereign_authorization_required")
        else:
            if sovereign["principal"] not in policy["sovereign_principals"]:
                reasons.append("sovereign_grant_principal_unknown")
            if sovereign["principal"] in (operation["requester"], plan["requester"]):
                reasons.append("sovereign_grant_self_granted")
            if _epoch(sovereign["expires_at"]) < now:
                reasons.append("sovereign_grant_expired")
            if (operation["action"] not in sovereign["actions"]
                    or operation["repository"] not in sovereign["repositories"]
                    or not _paths_allowed(sovereign["paths"], operation["scope"]["paths"])
                    or not set(operation["permissions"]) <= set(sovereign["permissions"])):
                reasons.append("sovereign_grant_scope_mismatch")
    elif level == A2:
        if standing is None:
            reasons.append("standing_authorization_missing")
        else:
            if standing["principal"] == operation["requester"]:
                reasons.append("standing_authorization_self_granted")
            if _epoch(standing["expires_at"]) < now:
                reasons.append("standing_authorization_expired")
            if (operation["action"] not in standing["actions"]
                    or operation["repository"] not in standing["repositories"]
                    or not _paths_allowed(standing["paths"], operation["scope"]["paths"])
                    or not set(operation["permissions"]) <= set(standing["permissions"])):
                reasons.append("standing_authorization_scope_mismatch")
            if operation["attempt"] > standing["max_attempts"]:
                reasons.append("standing_authorization_limit_exceeded")
            if operation["deadline_seconds"] > standing["max_runtime_seconds"]:
                reasons.append("standing_authorization_limit_exceeded")
    if level in (A2, A3):
        ok, host, reason = _independent_verification_ok(verifier, policy, plan, operation, evidence)
        if not ok:
            reasons.append(reason)

    reasons.extend(_protected_integration_reasons(plan, operation, evidence, policy, level))
    reasons.extend(_financial_reasons(plan, operation, policy, standing, sovereign)[0])

    revocations = _revocations(policy, ledger)
    reasons.extend(_revocation_reasons(plan, operation, evidence, verifier, policy, ledger, revocations))

    # Replay is keyed on the operation nonce, not on the verdict.
    replay = False
    if ledger is not None:
        for record in ledger.authorization_records():
            if (record.get("operation_nonce") == operation["operation_nonce"]
                    and record.get("record_type") == "decision"):
                replay = True
                break
    if replay:
        reasons.append("replay")

    reasons = sorted(set(reasons))
    decision = "allow" if not reasons else "deny"
    restriction = "none" if decision == "allow" else ("read_only" if level == UNCLASSIFIED else "none")
    if decision == "deny" and level == UNCLASSIFIED:
        restriction = "read_only"
    authorization_id = "authz-" + digest_of({
        "operation_nonce": operation["operation_nonce"],
        "plan_sha256": plan["plan_sha256"],
        "operation_id": operation["operation_id"],
        "decision": decision,
        "reasons": reasons,
        "replay": replay,
    })[:32]
    body = {
        "schema": "aift.authorization-decision/v1",
        "execution_id": authorization_id,
        "worker": "authorization",
        "record_type": "decision",
        "authorization_id": authorization_id,
        "operation_nonce": operation["operation_nonce"],
        "decision": decision,
        "classification": "AUTHZ_ALLOW" if decision == "allow" else "AUTHZ_DENY",
        "restriction": restriction,
        "level": level,
        "reasons": reasons,
        "policy_id": policy["policy_id"],
        "policy_version": policy["policy_version"],
        "plan_id": plan["plan_id"],
        "plan_sha256": plan["plan_sha256"],
        "operation_id": operation["operation_id"],
        "repository": operation["repository"],
        "action": operation["action"],
        "kind": operation["kind"],
        "source_sha": operation["source_sha"],
        "requester": operation["requester"],
        "actor": "authorization-policy",
        "issued_at": _stamp(now),
        "expires_at": _stamp(now + min(policy.get("decision_ttl_seconds", 3600),
                                      (_epoch(plan["valid_until"]) - now)
                                      if _epoch(plan["valid_until"]) > now
                                      else policy.get("decision_ttl_seconds", 3600))),
        "limits": dict(limits, attempt=operation["attempt"]),
        "authorization": {
            "standing_authorization": plan.get("standing_authorization"),
            "approver": (standing or {}).get("approver"),
            "independent_verifier": (verifier or {}).get("host_id"),
            "sovereign_grant": bool(plan.get("sovereign_grant")),
            "verifier": {key: verifier[key] for key in ("host_id", "key_id", "binding_sha256")}
            if verifier else None,
        },
        "evidence": {
            "evidence_id": evidence["evidence_id"],
            "evidence_sha256": evidence["evidence_sha256"],
            "observed_sha": evidence["observed_sha"],
            "observed_at": evidence["observed_at"],
            "coverage_complete": evidence["coverage_complete"],
            "expires_at": evidence["expires_at"],
            "checks_passed": [name for name in plan["checks"]
                              if evidence["checks"].get(name, {}).get("conclusion") == "success"],
        },
        "credential": {
            "permissions": list(operation["permissions"]),
            "expires_at": plan["scope"]["credential_expires_at"],
        },
        "financial": _financial_reasons(plan, operation, policy, standing, sovereign)[1],
        "revocation": {"checked": True, "revoked": sorted({r for r in reasons if r.endswith("_revoked")})},
        "prev_digest": ledger.head("authorization") if ledger is not None else None,
        "digest": None,
    }
    from .receipts import seal
    return seal(body)


def load_plan(data):
    return _validate_plan(data)


def load_operation(data):
    return _validate_operation(data)


def load_evidence(data):
    return _validate_evidence(data)


def load_verifier(data):
    return _validate_verifier(data)