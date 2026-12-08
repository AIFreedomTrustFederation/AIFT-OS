"""Independent host acceptance and execution-before-reporting.

Run on a *different* host from the worker, against a copy of the worker's
SQLite database, the enrolled public keys, and signed verifier attestations
(made on an independent enrolled host with `hostkey attest-receipt`):

    python3 -B -m federation_automation.acceptance --db copy.sqlite3 \
        --trusted-keys-dir config/trusted-evidence-keys \
        --verifier-attestations attestations.json

Independence is never taken from a claimed identifier. An execution is
independent only when an attestation signed by an enrolled verifier key, bound
to its receipt, operation, exact SHA and producer evidence, passes the same
`evidence.verifier_errors` rules the receipt credit gate uses.

Verdicts:
  PASS            ledger chain intact, every evidence row authentic, and at least one
                  execution carries a valid independent verifier attestation.
  SELF_CHECK      attestations exist but were made by the producer (its key or host).
  UNAUTHENTICATED structurally valid and producer-signed, but no valid independent
                  attestation: nothing is `completed` and nothing earns credit.
  PENDING         nothing failed, but no authenticated execution exists yet.
  FAIL            any tampering, broken chain, invalid signature or mismatch.

Scope: offline evidence acceptance of recorded executions only. It is not a
live-host, deployment or physical-device acceptance. Reports list only
executions with authenticated evidence (execution before reporting); an entry
is `completed` only when signed by a key enrolled for its worker and verified
here independently, but engineering completion claims remain pending live verification.
This offline command never awards engineering credit. Everything else is listed as unverified, never as done.
"""
import argparse
import json
import sqlite3
import sys

from .evidence import TrustedKeys, verifier_errors, verify_statement
from .receipts import DECISION_SCHEMA, REVOCATION_SCHEMA, seal, structure


def accept(db_path, trusted, verifier_id=None, attestations=()):
    db = sqlite3.connect(f"file:{db_path}?mode=ro", uri=True)
    if isinstance(attestations, dict):  # explicit execution id -> attestation mapping
        by_execution = dict(attestations)
    else:
        by_execution = {}
        for item in attestations or ():
            stmt = item.get("statement") if isinstance(item, dict) else None
            if isinstance(stmt, dict) and isinstance(stmt.get("execution_id"), str):
                by_execution[stmt["execution_id"]] = item
    out = {"verdict": "FAIL", "scope": "offline evidence acceptance; not live host, deployment "
           "or physical acceptance", "claimed_verifier": verifier_id,
           "errors": [], "authenticated": [], "unverified": [], "producers": [],
           "decisions": []}
    tables = {r[0] for r in db.execute("SELECT name FROM sqlite_master WHERE type='table'")}
    if "receipts" not in tables:
        out["errors"].append("no receipt ledger")
        return out
    receipts, heads, producers = {}, {}, set()
    for worker, prev, digest, body in db.execute(
            "SELECT worker,prev_digest,digest,body FROM receipts ORDER BY rowid"):
        try:
            r = json.loads(body)
        except ValueError:
            out["errors"].append("unreadable receipt row")
            continue
        if r.get("schema") in (DECISION_SCHEMA, REVOCATION_SCHEMA):
            # Authorization/revocation records share the ledger but are not
            # execution receipts; list them without treating them as executions.
            out["decisions"].append({
                "execution_id": r.get("execution_id"),
                "record_type": r.get("record_type"),
                "decision": r.get("decision"),
                "target_type": r.get("target_type"),
                "target": r.get("target"),
                "level": r.get("level"),
            })
            continue
        if structure(r) or seal(r)["digest"] != digest or prev != heads.get(worker) \
                or r.get("worker") != worker or r.get("prev_digest") != prev:
            out["errors"].append("receipt chain or structure invalid at " + str(digest)[:12])
        heads[worker] = digest
        producers.add(worker)
        receipts[r.get("execution_id")] = r
    out["producers"] = sorted(producers)
    evidenced, self_check = set(), False
    if "operation_evidence" in tables:
        for execution_id, rdigest, kid, stmt_text, signature in db.execute(
                "SELECT execution_id,receipt_digest,key_id,statement,signature FROM operation_evidence"):
            try:
                stmt = json.loads(stmt_text)
            except ValueError:
                out["errors"].append("unreadable evidence row")
                continue
            receipt = receipts.get(execution_id)
            if receipt is None:
                out["errors"].append("evidence for an unknown execution " + str(execution_id)[:60])
                continue
            errors = verify_statement(stmt, signature, trusted, receipt)
            if stmt.get("key_id") != kid or stmt.get("receipt_digest") != rdigest \
                    or stmt.get("execution_id") != execution_id:
                errors.append("evidence row columns differ from the signed statement")
            if errors:
                out["errors"] += [f"{execution_id[:60]}: {e}" for e in errors]
                continue
            evidenced.add(execution_id)
            provider = stmt.get("provider")
            executed = not isinstance(provider, dict) or provider.get("executed") is True
            enrolled = trusted.host_of(kid) == receipt["worker"]
            attestation_errors = verifier_errors(
                receipt, {"statement": stmt, "signature": signature},
                by_execution.get(execution_id), trusted, verifier_id)
            independent = enrolled and not attestation_errors
            if any("producing worker" in e or "producer's key" in e for e in attestation_errors):
                self_check = True
            out["authenticated"].append({
                "execution_id": execution_id, "classification": receipt["classification"],
                "operation": receipt["operation"]["kind"], "provider": receipt["provider"],
                "repository": receipt["repository"], "receipt_digest": receipt["digest"],
                "key_id": kid, "enrolled_for_worker": enrolled,
                # Never from a claimed id: only an enrolled, signed, bound attestation.
                "independent": independent, "attestation_errors": attestation_errors,
                # An executed result counts as completed only when signed, enrolled and
                # independently attested; handoffs never do.
                "completed": receipt["classification"] == "PASS" and executed and independent
                             and not receipt["claims_completion"],
                # This command is offline. A signature authenticates a claim,
                # not the live GitHub commit/CI evidence. Only receipts.verify
                # with a live source can award engineering completion credit.
                "credit": False,
                "requires_live_verification": receipt["claims_completion"] is True})
    out["unverified"] = sorted(e for e in receipts if e not in evidenced)
    if out["errors"]:
        return out
    if not out["authenticated"]:
        out["verdict"] = "PENDING"
    elif any(a["independent"] for a in out["authenticated"]):
        out["verdict"] = "PASS"
    elif self_check:
        out["verdict"] = "SELF_CHECK"
    else:
        out["verdict"] = "UNAUTHENTICATED"
    return out


def main(argv=None):
    parser = argparse.ArgumentParser(description=__doc__.split("\n")[0])
    parser.add_argument("--db", required=True)
    parser.add_argument("--trusted-keys-dir", required=True,
                        help="enrolled registry of <host-id>.pem public keys")
    parser.add_argument("--verifier-id", help="optional claimed host id; must equal the enrolled "
                        "host of each attestation key, and never grants independence by itself")
    parser.add_argument("--verifier-attestations",
                        help="JSON list of signed verifier attestation envelopes")
    args = parser.parse_args(argv)
    attestations = []
    if args.verifier_attestations:
        with open(args.verifier_attestations, encoding="utf-8") as handle:
            attestations = json.loads(handle.read(4 * 1024 * 1024))
        if not isinstance(attestations, list):
            attestations = [attestations]
    result = accept(args.db, TrustedKeys.from_dir(args.trusted_keys_dir),
                    args.verifier_id[:120] if args.verifier_id else None, attestations)
    print(json.dumps(result, sort_keys=True))
    return {"PASS": 0, "SELF_CHECK": 4, "PENDING": 3, "UNAUTHENTICATED": 5}.get(result["verdict"], 1)


if __name__ == "__main__":
    sys.exit(main())
