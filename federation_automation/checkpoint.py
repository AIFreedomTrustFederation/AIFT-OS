"""Signed cross-host queue checkpoints for recovering unfinished work.

`export_checkpoint` captures queued, retrying and lease-expired jobs from a
*paused* source host (so it stops claiming them) and signs the bundle with
the host's Ed25519 evidence key. `import_checkpoint` on another approved host
verifies the signature against trusted public keys, then admits every job in
one serialized transaction through the normal queue admission rules (job-kind
allowlist, repository scope, inference bounds, 300-job ceiling). Attempt
counts and backoff deadlines are preserved, duplicates are skipped and a
replayed bundle is a no-op. This is recovery of durable intent, not
exactly-once remote execution: remote writes remain idempotent through
deterministic proposal branches.
"""
import hashlib
import json
import math

from .core import Blocked, JOB_KINDS
from .evidence import canonical

SCHEMA = "aift.queue-checkpoint/v1"
MAX_JOBS = 300


def _ensure(db):
    db.execute("CREATE TABLE IF NOT EXISTS checkpoint_imports("
               "digest TEXT PRIMARY KEY, source_host TEXT NOT NULL, imported REAL NOT NULL,"
               " admitted INTEGER NOT NULL, skipped INTEGER NOT NULL)")


def export_checkpoint(queue, signer, host_id):
    now = queue.clock()
    with queue.db:
        queue.db.execute("BEGIN IMMEDIATE")
        if not queue.paused():
            raise Blocked("Pause the source host before exporting its checkpoint")
        if queue.db.execute("SELECT 1 FROM jobs WHERE state='running' AND lease>?",
                            (now,)).fetchone():
            raise Blocked("A job still holds an active lease; wait for it to finish or expire")
        rows = queue.db.execute(
            "SELECT id,kind,payload,attempts,due FROM jobs WHERE state IN ('queued','retry','running')"
            " ORDER BY due,id").fetchall()
    jobs = [{"id": r["id"], "kind": r["kind"], "payload": json.loads(r["payload"]),
             "attempts": int(r["attempts"]), "due": float(r["due"])} for r in rows]
    bundle = {"schema": SCHEMA, "source_host": str(host_id)[:120], "created": now,
              "key_id": signer.key_id, "jobs": jobs}
    return {"bundle": bundle, "signature": signer.sign(canonical(bundle))}


def import_checkpoint(queue, envelope, trusted, max_age=86400):
    if not isinstance(envelope, dict) or set(envelope) != {"bundle", "signature"}:
        raise Blocked("Malformed checkpoint")
    bundle, signature = envelope["bundle"], envelope["signature"]
    if (not isinstance(bundle, dict) or bundle.get("schema") != SCHEMA
            or set(bundle) != {"schema", "source_host", "created", "key_id", "jobs"}
            or not isinstance(bundle["jobs"], list) or len(bundle["jobs"]) > MAX_JOBS
            or not isinstance(bundle["created"], (int, float)) or isinstance(bundle["created"], bool)
            or not isinstance(bundle["key_id"], str) or not isinstance(signature, str)):
        raise Blocked("Malformed checkpoint")
    data = canonical(bundle)
    if (not isinstance(bundle["source_host"], str) or not bundle["source_host"] or
            trusted.host_of(bundle["key_id"]) != bundle["source_host"] or
            not trusted.verify(data, signature, bundle["key_id"])):
        raise Blocked("Checkpoint signature not valid for the enrolled source host")
    now = queue.clock()
    if not -120 <= now - bundle["created"] <= max_age:
        raise Blocked("Checkpoint is stale or from the future")
    digest = hashlib.sha256(data).hexdigest()
    admitted = skipped = 0
    with queue.db:
        queue.db.execute("BEGIN IMMEDIATE")
        if not queue.paused() or queue.db.execute("SELECT 1 FROM jobs WHERE state='running'").fetchone():
            raise Blocked("Destination must be paused and have no running jobs")
        _ensure(queue.db)
        if queue.db.execute("SELECT 1 FROM checkpoint_imports WHERE digest=?", (digest,)).fetchone():
            return {"status": "already_imported", "digest": digest, "admitted": 0, "skipped": 0}
        seen = set()
        for job in bundle["jobs"]:
            if (not isinstance(job, dict) or set(job) != {"id", "kind", "payload", "attempts", "due"}
                    or job["kind"] not in JOB_KINDS or not isinstance(job["payload"], dict)
                    or not isinstance(job["attempts"], int) or isinstance(job["attempts"], bool)
                    or not 0 <= job["attempts"] <= 10000
                    or not isinstance(job["id"], str) or not 0 < len(job["id"]) <= 180
                    or job["id"] in seen
                    or not isinstance(job["due"], (int, float)) or isinstance(job["due"], bool)
                    or not math.isfinite(job["due"])):
                raise Blocked("Malformed checkpoint job")  # rolls back the whole import
            seen.add(job["id"])
            existing = queue.db.execute("SELECT kind,payload,state,attempts,due FROM jobs WHERE id=?",
                                        (job["id"],)).fetchone()
            if existing is not None:
                if existing["kind"] != job["kind"] or json.loads(existing["payload"]) != job["payload"]:
                    raise Blocked("Checkpoint conflicts with existing job identity")
                # Never reset consumed attempts or revive completed/dead work.
                if existing["state"] in ("queued", "retry"):
                    attempts = max(existing["attempts"], job["attempts"])
                    due = max(existing["due"], min(max(now, float(job["due"])), now + 3600))
                    queue.db.execute("UPDATE jobs SET attempts=?,due=?,state=? WHERE id=?",
                                     (attempts, due, "retry" if attempts else "queued", job["id"]))
                skipped += 1
                continue
            if queue._enqueue(job["id"], job["kind"], job["payload"]):
                # Preserve attempt history and bounded backoff (never earlier than now).
                due = min(max(now, float(job["due"])), now + 3600)
                queue.db.execute("UPDATE jobs SET attempts=?,due=?,state=? WHERE id=?",
                                 (job["attempts"], due, "retry" if job["attempts"] else "queued",
                                  job["id"]))
                admitted += 1
            else:
                # A different active job coalesced by queue policy is not proof
                # that this recovered intent or attempt history survived.
                raise Blocked("Checkpoint conflicts with active coalesced work")
        queue.db.execute("INSERT INTO checkpoint_imports VALUES(?,?,?,?,?)",
                         (digest, str(bundle["source_host"])[:120], now, admitted, skipped))
        queue.db.execute("INSERT INTO audit(ts,event,subject,detail) VALUES(?,?,?,?)",
                         (now, "checkpoint_imported", digest[:16],
                          f"admitted={admitted} skipped={skipped}"))
    return {"status": "imported", "digest": digest, "admitted": admitted, "skipped": skipped}
