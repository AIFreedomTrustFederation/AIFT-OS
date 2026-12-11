"""Opt-in signed node announcements on the existing remote controller database.

Not SMTP, not an executable job, and not a new scheduler. Only a local authorized
publisher can create a campaign. Every active enrolled node gets its own immutable
envelope; a worker verifies it and stores it before acknowledging with its existing
signed remote request. No GitHub token or arbitrary command is involved.
"""
import argparse
import hashlib
import json
import os
import re
import sqlite3
import stat
import time
from pathlib import Path

from .core import Blocked, Queue
from .evidence import Signer, TrustedKeys, canonical

SCHEMA = "aift.node-announcement/v1"
ID = re.compile(r"[A-Za-z0-9][A-Za-z0-9._-]{0,119}\Z")
HEX = re.compile(r"[0-9a-f]{64}\Z")
MAX_TTL = 7 * 86400
MAX_RECIPIENTS = 300
MAX_ATTEMPTS = 8
MAX_ACTIVE = 3000
# Pilot admission ceilings include terminal history. No implicit deletion or
# campaign-ID reuse: authorized archival/retention is a separate operation.
MAX_RETAINED_DELIVERIES = 12000
MAX_INBOX_MESSAGES = 3000


def load_trust(path):
    if not path:
        raise Blocked("Announcement publisher trust is not configured")
    return TrustedKeys.from_files([path])


def digest(envelope):
    return hashlib.sha256(canonical(envelope)).hexdigest()


def validate_text(subject, body):
    """Reject invalid Unicode before canonicalization or persistent storage."""
    if (not isinstance(subject, str) or not 0 < len(subject) <= 160
            or any(ord(c) < 32 for c in subject)
            or not isinstance(body, str) or not body
            or any(ord(c) < 32 and c not in "\n\t" for c in body)):
        raise Blocked("Invalid announcement text")
    try:
        subject.encode("utf-8")
        if len(body.encode("utf-8")) > 8192:
            raise Blocked("Invalid announcement text")
    except UnicodeEncodeError:
        raise Blocked("Invalid announcement text") from None


def verify_envelope(envelope, trusted, worker_id, worker_key_id, now):
    if not isinstance(envelope, dict) or set(envelope) != {"message", "signature"}:
        raise Blocked("Invalid announcement envelope")
    m = envelope["message"]
    fields = {"schema", "campaign_id", "worker_id", "worker_key_id", "publisher_key_id",
              "subject", "body", "created_at", "expires_at"}
    if not isinstance(m, dict) or set(m) != fields or m["schema"] != SCHEMA:
        raise Blocked("Invalid announcement schema")
    if (not isinstance(m["campaign_id"], str) or not ID.fullmatch(m["campaign_id"])
            or m["worker_id"] != worker_id or m["worker_key_id"] != worker_key_id
            or not isinstance(m["publisher_key_id"], str) or not HEX.fullmatch(m["publisher_key_id"])):
        raise Blocked("Announcement is not bound to this enrolled node")
    if (type(m["created_at"]) is not int or type(m["expires_at"]) is not int
            or not 0 < m["expires_at"] - m["created_at"] <= MAX_TTL
            or m["created_at"] > now + 120 or m["expires_at"] <= now):
        raise Blocked("Announcement expired or invalid time")
    validate_text(m["subject"], m["body"])
    if not trusted.verify(canonical(m), envelope["signature"], m["publisher_key_id"]):
        raise Blocked("Announcement publisher signature invalid")
    return m


class Announcements:
    def __init__(self, db, trusted, clock=time.time):
        self.db, self.trusted, self.clock = db, trusted, clock
        self.db.executescript("""
          CREATE TABLE IF NOT EXISTS node_campaigns(
            id TEXT PRIMARY KEY, content_digest TEXT NOT NULL, created INTEGER NOT NULL,
            expires INTEGER NOT NULL, recipient_count INTEGER NOT NULL);
          CREATE TABLE IF NOT EXISTS node_announcements(
            campaign_id TEXT NOT NULL, worker_id TEXT NOT NULL, worker_key_id TEXT NOT NULL,
            envelope TEXT NOT NULL, digest TEXT NOT NULL, expires INTEGER NOT NULL,
            offers INTEGER NOT NULL DEFAULT 0, next_offer REAL NOT NULL DEFAULT 0,
            acknowledged REAL, ack_proof TEXT,
            PRIMARY KEY(campaign_id,worker_id));
          CREATE INDEX IF NOT EXISTS node_announcements_pending
            ON node_announcements(worker_id,acknowledged,expires,next_offer);
        """)

    def publish(self, signer, campaign_id, subject, body, ttl):
        if (not isinstance(campaign_id, str) or not ID.fullmatch(campaign_id)
                or type(ttl) is not int or not 1 <= ttl <= MAX_TTL):
            raise Blocked("Invalid campaign id or TTL")
        if signer.key_id not in self.trusted.keys:
            raise Blocked("Publisher key is not authorized")
        validate_text(subject, body)
        now = int(self.clock())
        content_digest = hashlib.sha256(canonical({"subject": subject, "body": body, "ttl": ttl,
                                                   "publisher_key_id": signer.key_id})).hexdigest()
        with self.db:
            self.db.execute("BEGIN IMMEDIATE")
            old = self.db.execute("SELECT content_digest,recipient_count FROM node_campaigns WHERE id=?",
                                  (campaign_id,)).fetchone()
            if old:
                if old[0] != content_digest:
                    raise Blocked("Campaign id already binds different content")
                return {"campaign_id": campaign_id, "recipients": old[1], "duplicate": True}
            paused = self.db.execute("SELECT value FROM settings WHERE key='paused'").fetchone()
            if not paused or paused[0] != "0":
                raise Blocked("Controller is paused")
            nodes = self.db.execute("SELECT worker_id,key_id FROM workers WHERE status='active' "
                                    "ORDER BY worker_id LIMIT ?", (MAX_RECIPIENTS + 1,)).fetchall()
            if not nodes or len(nodes) > MAX_RECIPIENTS:
                raise Blocked("No eligible nodes or audience exceeds pilot limit")
            active = self.db.execute("SELECT COUNT(*) FROM node_announcements WHERE acknowledged IS NULL "
                                     "AND expires>? AND offers<?", (now, MAX_ATTEMPTS)).fetchone()[0]
            if active + len(nodes) > MAX_ACTIVE:
                raise Blocked("Announcement capacity exceeded")
            retained = self.db.execute("SELECT COUNT(*) FROM node_announcements").fetchone()[0]
            if retained + len(nodes) > MAX_RETAINED_DELIVERIES:
                raise Blocked("Announcement history capacity exceeded; authorized retention review required")
            for worker_id, worker_key in nodes:
                m = {"schema": SCHEMA, "campaign_id": campaign_id, "worker_id": worker_id,
                     "worker_key_id": worker_key, "publisher_key_id": signer.key_id, "subject": subject,
                     "body": body, "created_at": now, "expires_at": now + ttl}
                env = {"message": m, "signature": signer.sign(canonical(m))}
                verify_envelope(env, self.trusted, worker_id, worker_key, now)
                self.db.execute("INSERT INTO node_announcements(campaign_id,worker_id,worker_key_id,"
                                "envelope,digest,expires) VALUES(?,?,?,?,?,?)",
                                (campaign_id, worker_id, worker_key, canonical(env).decode(), digest(env), now+ttl))
            self.db.execute("INSERT INTO node_campaigns VALUES(?,?,?,?,?)",
                            (campaign_id, content_digest, now, now+ttl, len(nodes)))
        return {"campaign_id": campaign_id, "recipients": len(nodes), "duplicate": False}

    def poll(self, worker_id, worker_key_id):
        now = self.clock()
        result = []
        with self.db:
            self.db.execute("BEGIN IMMEDIATE")
            rows = self.db.execute("SELECT campaign_id,envelope,offers FROM node_announcements "
                                   "WHERE worker_id=? AND worker_key_id=? AND acknowledged IS NULL "
                                   "AND expires>? AND offers<? AND next_offer<=? ORDER BY expires,campaign_id LIMIT 10",
                                   (worker_id, worker_key_id, now, MAX_ATTEMPTS, now)).fetchall()
            for campaign, raw, offers in rows:
                env = json.loads(raw)
                verify_envelope(env, self.trusted, worker_id, worker_key_id, now)
                self.db.execute("UPDATE node_announcements SET offers=offers+1,next_offer=? "
                                "WHERE campaign_id=? AND worker_id=?",
                                (now + min(300, 15 * 2**offers), campaign, worker_id))
                result.append(env)
        return result

    def acknowledge(self, worker_id, worker_key_id, campaign_id, expected, proof):
        now = self.clock()
        with self.db:
            self.db.execute("BEGIN IMMEDIATE")
            row = self.db.execute("SELECT digest,expires,offers,acknowledged FROM node_announcements "
                                  "WHERE campaign_id=? AND worker_id=? AND worker_key_id=?",
                                  (campaign_id, worker_id, worker_key_id)).fetchone()
            if not row or row[0] != expected or row[2] == 0:
                raise Blocked("Announcement acknowledgement does not match an offer")
            if row[3] is not None:
                return False
            if row[1] <= now:
                raise Blocked("Announcement acknowledgement expired")
            self.db.execute("UPDATE node_announcements SET acknowledged=?,ack_proof=? "
                            "WHERE campaign_id=? AND worker_id=?",
                            (now, canonical(proof).decode(), campaign_id, worker_id))
        return True

    def status(self, campaign_id):
        rows = self.db.execute("SELECT a.expires,a.offers,a.acknowledged,w.status,w.key_id,a.worker_key_id "
                               "FROM node_announcements a LEFT JOIN workers w ON a.worker_id=w.worker_id "
                               "WHERE a.campaign_id=?", (campaign_id,)).fetchall()
        if not rows:
            raise Blocked("Campaign not found")
        counts = dict(requested=len(rows), acknowledged=0, queued=0, expired=0, exhausted=0, excluded=0)
        now = self.clock()
        for expires, offers, ack, status, key, original in rows:
            state = ("acknowledged" if ack is not None else "excluded" if status != "active" or key != original
                     else "expired" if expires <= now else "exhausted" if offers >= MAX_ATTEMPTS
                     else "queued")
            counts[state] += 1
        return counts


def store_local(folder, envelope, trusted, worker_id, worker_key_id, now):
    """Persist one verified, non-executable message before acknowledging it."""
    m = verify_envelope(envelope, trusted, worker_id, worker_key_id, now)
    root = Path(folder)
    root.mkdir(mode=0o700, parents=False, exist_ok=True)
    s = root.lstat()
    if not stat.S_ISDIR(s.st_mode) or s.st_uid != os.getuid() or s.st_mode & 0o077:
        raise Blocked("Node inbox must be a private owner directory")
    target = root / "announcements.sqlite3"
    if not target.exists():
        fd = os.open(target, os.O_WRONLY | os.O_CREAT | os.O_EXCL | os.O_NOFOLLOW, 0o600)
        os.close(fd)
    s = target.lstat()
    if not stat.S_ISREG(s.st_mode) or s.st_uid != os.getuid() or s.st_mode & 0o077:
        raise Blocked("Node inbox must be a private owner file")
    checksum = digest(envelope)
    db = sqlite3.connect(target)
    try:
        db.execute("PRAGMA synchronous=FULL")
        db.execute("CREATE TABLE IF NOT EXISTS inbox(campaign_id TEXT PRIMARY KEY,digest TEXT NOT NULL,"
                   "envelope TEXT NOT NULL)")
        with db:
            # Serialize capacity check and insert across concurrent writers.
            db.execute("BEGIN IMMEDIATE")
            old = db.execute("SELECT digest FROM inbox WHERE campaign_id=?", (m["campaign_id"],)).fetchone()
            if old and old[0] != checksum:
                raise Blocked("Conflicting announcement in local inbox")
            if not old:
                retained = db.execute("SELECT COUNT(*) FROM inbox").fetchone()[0]
                if retained >= MAX_INBOX_MESSAGES:
                    raise Blocked("Node inbox capacity exceeded; authorized retention review required")
                db.execute("INSERT INTO inbox VALUES(?,?,?)",
                           (m["campaign_id"], checksum, canonical(envelope).decode()))
    finally:
        db.close()
    return m["campaign_id"], checksum


def main(argv=None):
    parser = argparse.ArgumentParser(description=__doc__.split("\n")[0])
    parser.add_argument("--db", required=True)
    parser.add_argument("--publisher-public-key", required=True)
    sub = parser.add_subparsers(dest="action", required=True)
    publish = sub.add_parser("publish")
    publish.add_argument("--publisher-key", required=True)
    publish.add_argument("--campaign-id", required=True)
    publish.add_argument("--subject", required=True)
    publish.add_argument("--body-file", required=True)
    publish.add_argument("--ttl", type=int, default=86400)
    status = sub.add_parser("status")
    status.add_argument("--campaign-id", required=True)
    args = parser.parse_args(argv)
    if not Path(args.db).is_file():
        raise Blocked("Existing controller database required")
    queue = Queue(args.db)
    try:
        store = Announcements(queue.db, load_trust(args.publisher_public_key))
        if args.action == "publish":
            with open(args.body_file, "rb") as handle:
                body = handle.read(8193).decode("utf-8")
            result = store.publish(Signer(args.publisher_key), args.campaign_id, args.subject, body, args.ttl)
        else:
            result = store.status(args.campaign_id)
        print(json.dumps(result, sort_keys=True))
    finally:
        queue.db.close()
    return 0


if __name__ == "__main__":
    try:
        raise SystemExit(main())
    except (Blocked, OSError, ValueError, sqlite3.Error):
        print("Announcement operation refused or unavailable", file=__import__("sys").stderr)
        raise SystemExit(2)
