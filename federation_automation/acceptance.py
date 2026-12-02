"""Independent host acceptance and execution-before-reporting.

Run on a *different* host from the worker, against a copy of the worker's
SQLite database and only the worker's public evidence key(s):

    python3 -B -m federation_automation.acceptance --db copy.sqlite3 \
        --trusted-key worker-evidence.pub.pem --verifier-id <this host>

Verdicts:
  PASS        ledger chain intact, every receipt structurally valid, every
              evidence row authentic and bound to its receipt, at least one
              authenticated execution, and the verifier is not a producer.
  SELF_CHECK  all checks passed, but the verifier is one of the producers, so
              this is not independent acceptance.
  PENDING     nothing failed, but no authenticated execution exists yet.
  FAIL        any tampering, broken chain, invalid signature or mismatch.

Scope: offline evidence acceptance of recorded executions only. It is not a
live-host, deployment, physical-device or completion-credit acceptance, and
reports list only executions with authenticated evidence (execution before
reporting); everything else is listed as unverified, never as done.
"""
import argparse
import json
import sqlite3
import sys

from .evidence import TrustedKeys, verify_statement
from .receipts import seal, structure


def accept(db_path, trusted, verifier_id):
    db = sqlite3.connect(f"file:{db_path}?mode=ro", uri=True)
    out = {"verdict": "FAIL", "scope": "offline evidence acceptance; not live host, deployment, "
           "physical or completion-credit acceptance", "verifier": verifier_id,
           "errors": [], "authenticated": [], "unverified": [], "producers": []}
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
        if structure(r) or seal(r)["digest"] != digest or prev != heads.get(worker) \
                or r.get("worker") != worker or r.get("prev_digest") != prev:
            out["errors"].append("receipt chain or structure invalid at " + str(digest)[:12])
        heads[worker] = digest
        producers.add(worker)
        receipts[r.get("execution_id")] = r
    out["producers"] = sorted(producers)
    evidenced = set()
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
            out["authenticated"].append({
                "execution_id": execution_id, "classification": receipt["classification"],
                "operation": receipt["operation"]["kind"], "provider": receipt["provider"],
                "repository": receipt["repository"], "receipt_digest": receipt["digest"],
                "key_id": kid, "credit": False})
    out["unverified"] = sorted(e for e in receipts if e not in evidenced)
    if out["errors"]:
        return out
    if not out["authenticated"]:
        out["verdict"] = "PENDING"
    elif verifier_id in producers:
        out["verdict"] = "SELF_CHECK"
    else:
        out["verdict"] = "PASS"
    return out


def main(argv=None):
    parser = argparse.ArgumentParser(description=__doc__.split("\n")[0])
    parser.add_argument("--db", required=True)
    parser.add_argument("--trusted-key", action="append", required=True,
                        help="public Ed25519 evidence key PEM (repeatable)")
    parser.add_argument("--verifier-id", required=True)
    args = parser.parse_args(argv)
    result = accept(args.db, TrustedKeys.from_files(args.trusted_key), args.verifier_id[:120])
    print(json.dumps(result, sort_keys=True))
    return {"PASS": 0, "SELF_CHECK": 4, "PENDING": 3}.get(result["verdict"], 1)


if __name__ == "__main__":
    sys.exit(main())
