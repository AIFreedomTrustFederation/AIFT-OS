"""Sealed authorization decisions, revocation, failure diagnosis and retesting.

Authorization decisions are not a new ledger. They are sealed records appended
to the *existing* receipts ledger (``receipts.Ledger``) under their own schema,
so they inherit the append-only triggers, the per-worker hash chain and the
replay protection already used for execution receipts. ``receipts.verify``
dispatches this schema; ``acceptance.accept`` skips it because it accepts
execution receipts.

A denial is a decision too. Recording denials is what makes a replay, a revoked
principal or a bypassed check visible later, and what lets the existing ledger
prove that a decision was not altered after the fact.
"""
import hashlib
import json
import os
import time

from .policy import (A0, A1, A2, A3, DECISIONS, LEVELS, RESTRICTIONS, UNCLASSIFIED,
                    PolicyError, evaluate, load_evidence, load_operation, load_plan,
                    load_policy, load_verifier)
from .receipts import DECISION_SCHEMA, REVOCATION_SCHEMA, Ledger, seal

DIAGNOSIS_SCHEMA = "aift.failure-diagnosis/v1"
WORKER = "authorization"
MAX_AGE = 30 * 24 * 3600

DECISION_KEYS = {
    "schema", "execution_id", "worker", "record_type", "authorization_id", "operation_nonce",
    "decision", "classification", "restriction", "level", "reasons", "policy_id", "policy_version",
    "plan_id",
    "plan_sha256", "operation_id", "repository", "action", "kind", "source_sha", "requester",
    "actor", "issued_at", "expires_at", "limits", "authorization", "evidence", "credential",
    "financial", "revocation", "prev_digest", "digest",
}
REVOCATION_KEYS = {"schema", "execution_id", "worker", "record_type", "classification",
                  "target_type", "target", "revoker", "reason", "issued_at", "expires_at",
                  "prev_digest", "digest"}
DIAGNOSIS_KEYS = {"schema", "diagnosis_id", "operation_nonce", "operation_id", "plan_id", "level",
                 "decision", "failure_class", "repair_action", "auto_repair_allowed",
                 "retest_allowed", "reasons", "attempts", "max_attempts", "detail"}


class DecisionError(Exception):
    pass


def _stamp(seconds):
    return time.strftime("%Y-%m-%dT%H:%M:%SZ", time.gmtime(seconds))


def _epoch(stamp):
    import calendar
    whole = stamp.split(".")[0].rstrip("Z")
    frac = float("0." + stamp[:-1].split(".")[1]) if "." in stamp else 0.0
    return calendar.timegm(time.strptime(whole, "%Y-%m-%dT%H:%M:%S")) + frac


def _hex64(value):
    return isinstance(value, str) and len(value) == 64 and all(c in "0123456789abcdef" for c in value)


def _sha(value):
    return isinstance(value, str) and len(value) == 40 and all(c in "0123456789abcdef" for c in value)


def _stamp_ok(value):
    return isinstance(value, str) and len(value) >= 20 and value.endswith("Z")


def structure_decision(decision):
    errors = []
    if not isinstance(decision, dict):
        return ["decision is not an object"]
    if set(decision) != DECISION_KEYS:
        missing = sorted(DECISION_KEYS - set(decision))
        extra = sorted(set(decision) - DECISION_KEYS)
        if missing:
            errors.append("missing fields: " + ", ".join(missing))
        if extra:
            errors.append("unknown fields: " + ", ".join(extra))
        return errors
    if decision["schema"] != DECISION_SCHEMA:
        errors.append("unsupported decision schema")
    if decision["record_type"] != "decision":
        errors.append("record_type must be decision")
    for field in ("execution_id", "authorization_id", "operation_nonce", "policy_id",
                  "policy_version", "plan_id", "operation_id", "repository", "action", "kind",
                  "requester", "actor"):
        if not isinstance(decision[field], str) or not decision[field]:
            errors.append(field + " invalid")
    if decision["worker"] != WORKER:
        errors.append("worker must be authorization")
    if decision["decision"] not in DECISIONS:
        errors.append("decision invalid")
    if decision["classification"] != ("AUTHZ_ALLOW" if decision["decision"] == "allow"
                                     else "AUTHZ_DENY"):
        errors.append("classification does not match the decision")
    if decision["restriction"] not in RESTRICTIONS:
        errors.append("restriction invalid")
    if decision["level"] not in LEVELS:
        errors.append("level invalid")
    if not isinstance(decision["reasons"], list) or not all(isinstance(r, str) and r for r in decision["reasons"]):
        errors.append("reasons invalid")
    if decision["decision"] == "allow" and decision["reasons"]:
        errors.append("allow with reasons")
    if decision["decision"] == "deny" and not decision["reasons"]:
        errors.append("deny without reasons")
    if decision["level"] == UNCLASSIFIED and decision["restriction"] != "read_only":
        errors.append("unclassified decision is not read_only")
    for field in ("issued_at", "expires_at"):
        if not _stamp_ok(decision[field]):
            errors.append(field + " invalid")
    if _stamp_ok(decision["issued_at"]) and _stamp_ok(decision["expires_at"]):
        if _epoch(decision["expires_at"]) < _epoch(decision["issued_at"]):
            errors.append("expires before issued")
    limits = decision["limits"]
    if not isinstance(limits, dict) or set(limits) != {"max_runtime_seconds", "max_attempts",
                                                      "remaining_attempts", "max_operations", "attempt"}:
        errors.append("limits invalid")
    elif any(not isinstance(limits[k], int) or isinstance(limits[k], bool) for k in limits):
        errors.append("limits must be integers")
    auth = decision["authorization"]
    if not isinstance(auth, dict) or set(auth) != {"standing_authorization", "approver",
                                                  "independent_verifier", "sovereign_grant",
                                                  "verifier"}:
        errors.append("authorization invalid")
    evidence = decision["evidence"]
    if not isinstance(evidence, dict) or set(evidence) != {"evidence_id", "evidence_sha256",
                                                          "observed_sha", "observed_at",
                                                          "coverage_complete", "expires_at",
                                                          "checks_passed"}:
        errors.append("evidence invalid")
    elif not isinstance(evidence["checks_passed"], list):
        errors.append("evidence.checks_passed invalid")
    if set(decision["credential"]) != {"permissions", "expires_at"}:
        errors.append("credential invalid")
    if set(decision["financial"]) != {"amount", "currency", "ceiling", "reserve_floor", "spendable"}:
        errors.append("financial invalid")
    if set(decision["revocation"]) != {"checked", "revoked"}:
        errors.append("revocation invalid")
    if not _hex64(decision["plan_sha256"]):
        errors.append("plan_sha256 invalid")
    if not _sha(decision["source_sha"]):
        errors.append("source_sha invalid")
    if not _hex64(decision["prev_digest"] or "") and decision["prev_digest"] is not None:
        errors.append("prev_digest invalid")
    if not _hex64(decision["digest"] or ""):
        errors.append("digest not sealed")
    return errors


def consistency_decision(decision, now, max_age=MAX_AGE):
    errors = []
    issued = _epoch(decision["issued_at"])
    if issued > now + 120:
        errors.append("decision is from the future")
    if now - issued > max_age:
        errors.append("decision is stale")
    if decision["decision"] == "allow":
        if decision["limits"]["remaining_attempts"] < 0:
            errors.append("allow with no remaining attempts")
        if decision["restriction"] != "none":
            errors.append("allow with a restriction")
    if decision["level"] == UNCLASSIFIED and decision["decision"] != "deny":
        errors.append("unclassified operation was allowed")
    if decision["level"] in (A2, A3) and decision["decision"] == "allow":
        if not decision["authorization"]["independent_verifier"]:
            errors.append("allow without an independent verifier")
        if decision["authorization"]["standing_authorization"] is None and not decision["authorization"]["sovereign_grant"]:
            errors.append("allow without a standing or sovereign grant")
    if decision["level"] == A3 and decision["decision"] == "allow" and not decision["authorization"]["sovereign_grant"]:
        errors.append("sovereign level allowed without a sovereign grant")
    if decision["revocation"]["checked"] is not True:
        errors.append("revocation was not checked")
    return errors


def _ledger_record_errors(ledger, record):
    """A recorded record verifies when the whole chain is intact and contains it.

    ``replay_errors`` is for evaluating a *new* record before it is appended: it
    requires the record to extend the current tip. Re-verifying a stored record
    must instead walk the chain from the beginning.
    """
    errors, heads, found = [], {}, False
    for digest, worker, body in ledger.db.execute(
            "SELECT digest,worker,body FROM receipts ORDER BY rowid"):
        try:
            stored = json.loads(body)
        except ValueError:
            errors.append("receipt ledger contains an unreadable row")
            continue
        if not isinstance(stored, dict) or seal(stored)["digest"] != digest:
            errors.append("receipt digest mismatch at " + str(digest)[:12])
            continue
        if stored.get("prev_digest") != heads.get(worker):
            errors.append("receipt chain break at " + str(digest)[:12])
        heads[worker] = digest
        if digest == record["digest"]:
            found = True
    if not found:
        errors.append("record is not recorded in this ledger")
    return errors


def _ledger_errors(ledger, record):
    if ledger.contains(record["digest"]):
        return _ledger_record_errors(ledger, record)
    return ledger.replay_errors(record)


def verify_decision(decision, ledger=None, now=None):
    """Verify one sealed decision: structure, seal, consistency, chain and replay."""
    now = time.time() if now is None else float(now)
    out = {"verdict": "REJECTED", "credit": False, "errors": [], "pending": []}
    errors = structure_decision(decision)
    if errors:
        out["errors"] = errors
        return out
    if seal(decision)["digest"] != decision["digest"]:
        out["errors"].append("digest mismatch: decision was altered after sealing")
        return out
    errors = consistency_decision(decision, now)
    if ledger is not None:
        errors += _ledger_errors(ledger, decision)
    if errors:
        out["errors"] = errors
        return out
    out["verdict"] = "ACCEPTED"
    out["authorization_id"] = decision["authorization_id"]
    out["decision"] = decision["decision"]
    out["level"] = decision["level"]
    return out


def record_decision(decision, ledger, now=None):
    """Seal-check and append a decision to the existing ledger. Never overwrites."""
    if ledger is None:
        raise DecisionError("a ledger is required to record a decision")
    errors = verify_decision(decision, ledger=ledger, now=now)
    if errors["verdict"] != "ACCEPTED":
        return False, errors
    try:
        ledger.record(decision, {"verdict": "ACCEPTED", "credit": False})
    except ValueError as error:
        return False, {"verdict": "REJECTED", "errors": [str(error)]}
    return True, {"verdict": "ACCEPTED", "credit": False,
                  "authorization_id": decision["authorization_id"]}


# ---------------------------------------------------------------------------
# Revocation
# ---------------------------------------------------------------------------

def structure_revocation(record):
    errors = []
    if not isinstance(record, dict) or set(record) != REVOCATION_KEYS:
        return ["revocation fields invalid"]
    if record["schema"] != REVOCATION_SCHEMA:
        errors.append("unsupported revocation schema")
    if record["record_type"] != "revocation":
        errors.append("record_type must be revocation")
    if record["classification"] != "AUTHZ_REVOKED":
        errors.append("classification invalid")
    if record["target_type"] not in ("authorization", "principal", "plan"):
        errors.append("target_type invalid")
    for field in ("target", "revoker", "reason"):
        if not isinstance(record[field], str) or not record[field]:
            errors.append(field + " invalid")
    for field in ("issued_at", "expires_at"):
        if not _stamp_ok(record[field]):
            errors.append(field + " invalid")
    if not _hex64(record["prev_digest"] or "") and record["prev_digest"] is not None:
        errors.append("prev_digest invalid")
    if not _hex64(record["digest"] or ""):
        errors.append("digest not sealed")
    return errors


def consistency_revocation(record, now, max_age=MAX_AGE):
    errors = []
    if _epoch(record["issued_at"]) > now + 120:
        errors.append("revocation is from the future")
    if _epoch(record["expires_at"]) < _epoch(record["issued_at"]):
        errors.append("revocation expires before it was issued")
    if now - _epoch(record["issued_at"]) > max_age:
        errors.append("revocation is stale")
    return errors


def verify_revocation(record, ledger=None, now=None):
    now = time.time() if now is None else float(now)
    out = {"verdict": "REJECTED", "credit": False, "errors": [], "pending": []}
    errors = structure_revocation(record)
    if errors:
        out["errors"] = errors
        return out
    if seal(record)["digest"] != record["digest"]:
        out["errors"].append("digest mismatch: revocation was altered after sealing")
        return out
    errors = consistency_revocation(record, now)
    if ledger is not None:
        errors += _ledger_errors(ledger, record)
    if errors:
        out["errors"] = errors
        return out
    out["verdict"] = "ACCEPTED"
    out["target_type"] = record["target_type"]
    out["target"] = record["target"]
    return out


def make_revocation(target_type, target, revoker, reason, *, now=None, ledger=None,
                    ttl_seconds=365 * 24 * 3600):
    now = time.time() if now is None else float(now)
    if target_type not in ("authorization", "principal", "plan"):
        raise PolicyError("target_type invalid")
    if not all(isinstance(value, str) and value for value in (target, revoker, reason)):
        raise PolicyError("target, revoker and reason are required")
    body = {
        "schema": REVOCATION_SCHEMA,
        "execution_id": "revocation-" + hashlib.sha256(
            f"{target_type}:{target}:{revoker}:{reason}:{int(now)}".encode()).hexdigest()[:32],
        "worker": WORKER,
        "record_type": "revocation",
        "classification": "AUTHZ_REVOKED",
        "target_type": target_type,
        "target": target,
        "revoker": revoker,
        "reason": reason,
        "issued_at": _stamp(now),
        "expires_at": _stamp(now + ttl_seconds),
        "prev_digest": ledger.head(WORKER) if ledger is not None else None,
        "digest": None,
    }
    return seal(body)


def record_revocation(record, ledger, now=None):
    if ledger is None:
        raise DecisionError("a ledger is required to record a revocation")
    errors = verify_revocation(record, ledger=ledger, now=now)
    if errors["verdict"] != "ACCEPTED":
        return False, errors
    try:
        ledger.record(record, {"verdict": "ACCEPTED", "credit": False})
    except ValueError as error:
        return False, {"verdict": "REJECTED", "errors": [str(error)]}
    return True, {"verdict": "ACCEPTED", "credit": False,
                  "target": record["target"]}


# ---------------------------------------------------------------------------
# Failure diagnosis, repair classification and retesting
# ---------------------------------------------------------------------------

def _classify_failure(reasons, level, operation, attempts, max_attempts):
    """Map gate reasons to one failure class, a repair action and whether the
    gate may itself retry. Nothing here can lower a ceiling, waive a check or
    re-authorize: at most a bounded retest with fresh evidence."""
    if "replay" in reasons:
        return "replay", "reject_and_alert", False, False
    if "bypass_attempted" in reasons:
        return "bypass", "halt_and_escalate", False, False
    if any(r.endswith("_revoked") for r in reasons):
        return "revocation", "halt_and_escalate", False, False
    if any(r in ("sovereign_authorization_required", "standing_authorization_missing",
                "independent_verification_missing", "verifier_not_independent",
                "independent_verifier_not_enrolled", "independent_verification_binding_mismatch",
                "independent_verification_signature_invalid", "verification_unavailable",
                "standing_authorization_scope_mismatch", "standing_authorization_self_granted",
                "standing_authorization_expired", "standing_authorization_limit_exceeded",
                "sovereign_grant_principal_unknown", "sovereign_grant_self_granted",
                "sovereign_grant_expired", "sovereign_grant_scope_mismatch")
           for r in reasons):
        return "authorization", "request_new_authorization", False, False
    if any(r in ("evidence_expired", "evidence_partial", "evidence_tampered",
                "stale_or_drifted_plan", "evidence_repository_mismatch",
                "check_head_mismatch") for r in reasons):
        return "evidence", "renew_evidence", False, False
    if any(r in ("check_failed", "check_incomplete", "required_check_missing",
                "protected_check_missing") for r in reasons):
        transient = bool(operation.get("retry_transient")) and level in (A0, A1)
        budget = attempts < max_attempts
        allowed = transient and budget
        action = "bounded_retry" if allowed else "repair_pending_review"
        return "check", action, allowed, allowed
    if any(r in ("limit_exceeded", "attempt_limit_reached", "plan_operation_limit",
                "standing_authorization_limit_exceeded") for r in reasons):
        return "limit", "request_new_authorization", False, False
    if any(r in ("credential_expired", "permission_scope_mismatch", "permission_not_in_tier",
                "scope_outside_plan", "action_not_in_plan",
                "standing_authorization_scope_mismatch") for r in reasons):
        return "credential", "rotate_or_reauthorize_credentials", False, False
    if any(r in ("plan_expired", "plan_not_yet_valid", "plan_tampered", "plan_binding_mismatch",
                "policy_version_mismatch", "policy_id_mismatch", "source_sha_drift",
                "plan_repository_mismatch", "repository_outside_scope",
                "repository_outside_plan") for r in reasons):
        return "plan", "reissue_plan", False, False
    if any(r.startswith("financial_") or r == "reserve_guard_violated" for r in reasons):
        return "financial", "financial_review", False, False
    if any(r.startswith(("deployment_", "rollback_", "protected_", "review_not_verified",
                         "self_approval_not_allowed", "direct_push_not_authorized"))
           for r in reasons):
        return "integration", "verify_or_repair_integration", False, False
    return "unknown", "manual_triage", False, False


def diagnose(decision, plan, operation, policy, evidence, now=None):
    """Diagnose a denied (or allowed) operation without changing any control."""
    now = time.time() if now is None else float(now)
    attempts = int((decision.get("limits") or {}).get("attempt", operation["attempt"]))
    max_attempts = int((decision.get("limits") or {}).get("max_attempts", 0))
    failure_class, action, auto_allowed, retest_allowed = _classify_failure(
        list(decision.get("reasons") or []), decision.get("level"), operation, attempts, max_attempts)
    return {
        "schema": DIAGNOSIS_SCHEMA,
        "diagnosis_id": "diagnosis-" + hashlib.sha256(
            (decision["authorization_id"] + ":" + action + ":" + str(int(now))).encode()).hexdigest()[:32],
        "operation_nonce": decision["operation_nonce"],
        "operation_id": decision["operation_id"],
        "plan_id": decision["plan_id"],
        "level": decision["level"],
        "decision": decision["decision"],
        "failure_class": failure_class,
        "repair_action": action,
        "auto_repair_allowed": bool(auto_allowed),
        "retest_allowed": bool(retest_allowed),
        "reasons": list(decision.get("reasons") or []),
        "attempts": attempts,
        "max_attempts": max_attempts,
        "detail": ("automatic repair is limited to a bounded retry of a "
                   "collector-declared transient check failure on A0/A1 with attempts remaining"
                   if auto_allowed else
                   "no automatic repair; a human, the collector or a new authorization is required"),
    }


def retest(plan, operation, policy, evidence, verifier, *, prior, diagnosis, now=None, ledger=None):
    """Retest a denied operation with fresh evidence, a new nonce and budget left.

    Returns {"allowed": bool, "decision": <sealed decision or None>, "reasons": [...]}.
    It never reuses the prior nonce (that is a replay), never reuses prior
    evidence (that is a stale retest), never exceeds the prior attempt budget,
    and never widens the plan or the ceilings.
    """
    now = time.time() if now is None else float(now)
    reasons = []
    if diagnosis.get("retest_allowed") is not True:
        reasons.append("retest_not_allowed")
    if prior.get("decision") != "deny":
        reasons.append("prior_decision_is_not_denial")
    if prior.get("plan_sha256") != plan["plan_sha256"]:
        reasons.append("plan_drift")
    if prior.get("source_sha") != plan["source_sha"]:
        reasons.append("source_sha_drift")
    if operation["operation_nonce"] == prior["operation_nonce"]:
        reasons.append("replay")
    if operation["attempt"] != int((prior.get("limits") or {}).get("attempt", 0)) + 1:
        reasons.append("attempt_budget_violation")
    if _epoch(evidence["observed_at"]) <= _epoch(prior["evidence"]["observed_at"]):
        reasons.append("evidence_not_fresh")
    if _epoch(evidence["expires_at"]) < now:
        reasons.append("evidence_expired")
    if not evidence["coverage_complete"]:
        reasons.append("evidence_partial")
    if reasons:
        return {"allowed": False, "decision": None, "reasons": sorted(set(reasons))}
    decision = evaluate(plan, operation, policy, evidence, verifier, now=now, ledger=ledger)
    return {"allowed": decision["decision"] == "allow", "decision": decision, "reasons": []}


# ---------------------------------------------------------------------------
# CLI helpers (wired into the existing service CLI)
# ---------------------------------------------------------------------------

def _read_json(path, limit=262144):
    with open(path, encoding="utf-8") as handle:
        raw = handle.read(limit + 1)
    if len(raw) > limit:
        raise PolicyError("input too large: " + os.path.basename(path)[:80])
    return json.loads(raw)


def _write_json(path, value):
    temporary = path + ".tmp"
    with open(temporary, "w", encoding="utf-8") as handle:
        json.dump(value, handle, indent=2, sort_keys=True)
        handle.write("\n")
    os.replace(temporary, path)


def cli_authorize(args):
    try:
        policy = load_policy(_read_json(args.policy))
        plan = load_plan(_read_json(args.plan))
        operation = load_operation(_read_json(args.operation))
        evidence = load_evidence(_read_json(args.evidence))
        verifier = load_verifier(_read_json(args.verifier))
    except (PolicyError, ValueError, OSError) as error:
        print(json.dumps({"status": "blocked", "reason": str(error)}))
        return 2
    now = args.now and _epoch(args.now) or None
    ledger = Ledger(args.db) if args.db else None
    decision = evaluate(plan, operation, policy, evidence, verifier, now=now, ledger=ledger)
    if args.db:
        ok, result = record_decision(decision, ledger, now=now)
        if not ok:
            print(json.dumps({"status": "blocked", "reason": "decision could not be recorded",
                             "verification": result}))
            return 2
    if args.out:
        _write_json(args.out, decision)
    print(json.dumps(decision, sort_keys=True))
    return 0 if decision["decision"] == "allow" else 1


def cli_retest(args):
    now = args.now and _epoch(args.now) or None
    try:
        policy = load_policy(_read_json(args.policy))
        plan = load_plan(_read_json(args.plan))
        operation = load_operation(_read_json(args.operation))
        evidence = load_evidence(_read_json(args.evidence))
        verifier = load_verifier(_read_json(args.verifier))
        prior = _read_json(args.prior)
        if args.diagnosis:
            diagnosis = _read_json(args.diagnosis)
        else:
            diagnosis = diagnose(prior, plan, operation, policy, evidence, now=now)
    except (PolicyError, ValueError, OSError) as error:
        print(json.dumps({"status": "blocked", "reason": str(error)}))
        return 2
    ledger = Ledger(args.db) if args.db else None
    result = retest(plan, operation, policy, evidence, verifier, prior=prior,
                   diagnosis=diagnosis, now=now, ledger=ledger)
    if args.db and result["decision"] is not None:
        ok, record = record_decision(result["decision"], ledger, now=now)
        if not ok:
            print(json.dumps({"status": "blocked", "reason": "retest decision not recorded",
                             "verification": record}))
            return 2
    print(json.dumps(result, sort_keys=True, default=str))
    return 0 if result["allowed"] else 1


def cli_revoke(args):
    try:
        ledger = Ledger(args.db)
        record = make_revocation(args.target_type, args.target, args.revoker, args.reason,
                                now=args.now and _epoch(args.now) or None, ledger=ledger)
    except (PolicyError, ValueError, OSError) as error:
        print(json.dumps({"status": "blocked", "reason": str(error)}))
        return 2
    ok, result = record_revocation(record, ledger, now=args.now and _epoch(args.now) or None)
    if not ok:
        print(json.dumps({"status": "blocked", "reason": "revocation not recorded",
                         "verification": result}))
        return 2
    print(json.dumps(record, sort_keys=True))
    return 0


def cli_verify(args):
    try:
        record = _read_json(args.decision)
    except (PolicyError, ValueError, OSError) as error:
        print(json.dumps({"status": "blocked", "reason": str(error)}))
        return 2
    if not isinstance(record, dict):
        print(json.dumps({"verdict": "REJECTED", "errors": ["not an object"]}))
        return 1
    if record.get("schema") == REVOCATION_SCHEMA:
        result = verify_revocation(record, Ledger(args.db) if args.db else None,
                                  now=args.now and _epoch(args.now) or None)
    else:
        from .receipts import verify
        result = verify(record, ledger=Ledger(args.db) if args.db else None,
                        now=args.now and _epoch(args.now) or None)
    print(json.dumps(result, sort_keys=True))
    return 0 if result["verdict"] == "ACCEPTED" else 1