"""Read-only source reconciliation for archived npm lockfile proposals.

A comparison record is not an advisory resolution, CI acceptance, or permission
to close or merge a PR. No repository writes or inference calls occur here.
"""
import argparse
import base64
import hashlib
import json
import os
import re
import sqlite3
import time
from urllib.parse import quote

from .core import App, Blocked, READ
from .dependency_scope import classify

ARCHIVE_REPO = "AIFreedomTrustFederation/AIFT-OS"
SOURCE_NAMES = frozenset(("AIFT-Forge", "biozone-harmony-boost",
                          "repo-brainstorm-backend-forge", "tastycutz"))
STAMP = r"[0-9]{8}-[0-9]{6}"
ARCHIVE_PATHS = (
    re.compile(rf"reports/introspection/{STAMP}/nodes/local/repositories/([^/]+)/dependencies/package-lock\.json"),
    re.compile(rf"reports/diagnostics/{STAMP}/repos/([^/]+)/package-lock\.json"),
    re.compile(rf"reports/introspection/{STAMP}/modules/aift-os/reports/diagnostics/{STAMP}/repos/([^/]+)/package-lock\.json"),
)
SHA = re.compile(r"[0-9a-f]{40}")
MAX_BYTES = 600_000  # base64 response fits the existing GitHub API read limit


def source_for(path):
    for pattern in ARCHIVE_PATHS:
        match = pattern.fullmatch(path)
        if match and match[1] in SOURCE_NAMES:
            return "AIFreedomTrustFederation/" + match[1]
    raise Blocked("Archive-to-source mapping not approved")


def sha_ok(value):
    if not isinstance(value, str) or not SHA.fullmatch(value):
        raise Blocked("Invalid commit identity")
    return value


def unique_object(pairs):
    result = {}
    for key, value in pairs:
        if key in result:
            raise ValueError("Duplicate JSON key")
        result[key] = value
    return result


def load_lock(api, repo, path, ref):
    ref = sha_ok(ref)
    item = api.request("GET", f"/repos/{repo}/contents/{quote(path)}?ref={ref}")
    if (item.get("type") != "file" or item.get("path") != path or
            item.get("encoding") != "base64" or type(item.get("size")) is not int or
            not 0 < item["size"] <= MAX_BYTES):
        raise Blocked("Unsupported or oversized lockfile")
    try:
        raw = base64.b64decode("".join(item["content"].split()), validate=True)
        if len(raw) != item["size"]:
            raise ValueError
        blob = hashlib.sha1(b"blob " + str(len(raw)).encode() + b"\0" + raw).hexdigest()
        if blob != item.get("sha"):
            raise ValueError
        lock = json.loads(raw, object_pairs_hook=unique_object)
        if (not isinstance(lock, dict) or lock.get("lockfileVersion") not in (2, 3)
                or not isinstance(lock.get("packages"), dict)
                or any(not isinstance(v, dict) for v in lock["packages"].values())):
            raise ValueError
    except (KeyError, TypeError, ValueError, UnicodeError):
        raise Blocked("Lockfile content or Git blob identity not verified") from None
    return lock, hashlib.sha256(raw).hexdigest()


def compare_locks(before, proposed, source):
    """Strict structural match only, including removed entries. No semver guess."""
    if any(not isinstance(x, dict) or not isinstance(x.get("packages"), dict)
           for x in (before, proposed, source)):
        raise Blocked("Unsupported lockfile structure")
    if {k: v for k, v in before.items() if k != "packages"} != {
            k: v for k, v in proposed.items() if k != "packages"}:
        return {"status": "MANUAL_REVIEW", "changed_entries": 0, "matched_entries": 0}
    old, new, current = (x["packages"] for x in (before, proposed, source))
    changed = sorted(k for k in old.keys() | new.keys() if old.get(k) != new.get(k))
    if not changed or "" in changed:
        return {"status": "MANUAL_REVIEW", "changed_entries": len(changed), "matched_entries": 0}
    matched = sum((k in current) == (k in new) and current.get(k) == new.get(k) for k in changed)
    return {"status": "EXACT_TARGET_MATCH" if matched == len(changed) else "SOURCE_REVIEW_REQUIRED",
            "changed_entries": len(changed), "matched_entries": matched}


def collect(auth, number, expected_head=None, expected_base=None):
    if type(number) is not int or number <= 0:
        raise Blocked("Invalid pull request number")
    archive = auth.token(ARCHIVE_REPO, READ)
    endpoint = f"/repos/{ARCHIVE_REPO}/pulls/{number}"
    pr = archive.request("GET", endpoint)
    head, base = sha_ok(pr["head"]["sha"]), sha_ok(pr["base"]["sha"])
    if (expected_head is not None and head != expected_head or
            expected_base is not None and base != expected_base):
        raise Blocked("Queued archive revision superseded")
    files = archive.request("GET", endpoint + "/files?per_page=100")
    def eligible(item):
        return (item.get("number") == number and item.get("state") == "open" and
                (item.get("user") or {}).get("login") == "dependabot[bot]" and
                item.get("head", {}).get("sha") == head and item.get("base", {}).get("sha") == base and
                item.get("changed_files") == 1)
    if not eligible(pr) or not isinstance(files, list) or len(files) != 1 or classify(
            ARCHIVE_REPO, files, True, []) != "STALE_SCOPE":
        raise Blocked("Only complete single-lockfile archive PRs are supported")
    path = files[0]["filename"]
    source_repo = source_for(path)
    source_api = auth.token(source_repo, READ)
    meta = source_api.request("GET", "/repos/" + source_repo)
    if meta.get("full_name") != source_repo or not isinstance(meta.get("default_branch"), str):
        raise Blocked("Source repository identity not verified")
    branch = f"/repos/{source_repo}/branches/{quote(meta['default_branch'], safe='')}"
    source_sha = sha_ok(source_api.request("GET", branch)["commit"]["sha"])
    # Changed files describe the merge-base delta, not the current base tip.
    comparison = archive.request("GET", f"/repos/{ARCHIVE_REPO}/compare/{base}...{head}?per_page=1")
    if comparison.get("base_commit", {}).get("sha") != base:
        raise Blocked("Archive comparison base identity not verified")
    merge_base = sha_ok(comparison["merge_base_commit"]["sha"])
    before, before_digest = load_lock(archive, ARCHIVE_REPO, path, merge_base)
    proposed, proposed_digest = load_lock(archive, ARCHIVE_REPO, path, head)
    source, source_digest = load_lock(source_api, source_repo, "package-lock.json", source_sha)
    if not eligible(archive.request("GET", endpoint)) or source_api.request(
            "GET", branch)["commit"]["sha"] != source_sha:
        raise Blocked("Archive or authoritative source changed during reconciliation")
    result = compare_locks(before, proposed, source)
    return {"archive_pr": number, "archive_base": base, "archive_head": head,
            "archive_merge_base": merge_base,
            "source_repo": source_repo, "source_sha": source_sha,
            "base_digest": before_digest, "head_digest": proposed_digest,
            "source_digest": source_digest, **result, "merge_authorized": False,
            "close_authorized": False, "advisory_resolved": False}


def candidate_path(repo, files, scope):
    if repo != ARCHIVE_REPO or scope != "STALE_SCOPE" or len(files) != 1:
        return False
    try:
        source_for(files[0]["filename"])
        return True
    except (Blocked, KeyError, TypeError):
        return False


def validate_job(payload):
    if (not isinstance(payload, dict) or set(payload) != {"repo", "pr_number", "head", "base"}
            or payload["repo"] != ARCHIVE_REPO
            or type(payload["pr_number"]) is not int or payload["pr_number"] <= 0):
        raise Blocked("Invalid reconciliation job")
    sha_ok(payload["head"])
    sha_ok(payload["base"])


def enqueue_from_audit(queue, outcome):
    """Reuse the current queue transaction; no extra scheduler or credential."""
    if not queue.db.in_transaction:
        raise ValueError("Audit transaction must be active")
    if not isinstance(outcome, dict) or outcome.get("repo") != ARCHIVE_REPO:
        return
    epoch = int(queue.clock() // 3600)
    for item in outcome.get("open_pr_sample", []):
        if item.get("reconciliation_candidate") is not True:
            continue
        payload = {"repo": ARCHIVE_REPO, "pr_number": item.get("number"),
                   "head": item.get("head_sha"), "base": item.get("base_sha")}
        validate_job(payload)
        active = queue.db.execute(
            "SELECT COUNT(*) FROM jobs WHERE state IN ('queued','retry','running')").fetchone()[0]
        if active >= 300:
            queue.db.execute("INSERT INTO audit(ts,event,subject,detail) VALUES(?,?,?,?)",
                             (queue.clock(), "reconciliation_deferred", str(payload["pr_number"]), "capacity"))
            break
        ident = f"reconcile:{payload['pr_number']}:{payload['head']}:{payload['base']}:{epoch}"
        queue._enqueue(ident, "reconcile", payload)


def record_in_transaction(db, result):
    """Append-only observations in the existing worker transaction."""
    if not db.in_transaction:
        raise ValueError("Reconciliation transaction must be active")
    body = json.dumps(result, sort_keys=True, separators=(",", ":"))
    ident = hashlib.sha256(body.encode()).hexdigest()
    db.execute("""CREATE TABLE IF NOT EXISTS dependency_reconciliation (
        id TEXT PRIMARY KEY, observed_at REAL NOT NULL, body TEXT NOT NULL)""")
    db.execute("""CREATE TRIGGER IF NOT EXISTS reconciliation_no_update
        BEFORE UPDATE ON dependency_reconciliation
        BEGIN SELECT RAISE(ABORT, 'reconciliation is append-only'); END""")
    db.execute("""CREATE TRIGGER IF NOT EXISTS reconciliation_no_delete
        BEFORE DELETE ON dependency_reconciliation
        BEGIN SELECT RAISE(ABORT, 'reconciliation is append-only'); END""")
    db.execute("INSERT OR IGNORE INTO dependency_reconciliation VALUES(?,?,?)",
               (ident, time.time(), body))
    return ident


def record(db, result):
    with db:
        db.execute("BEGIN IMMEDIATE")
        return record_in_transaction(db, result)


def main(argv=None):
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--db", default="aift-worker.sqlite3")
    parser.add_argument("--pr", type=int, required=True)
    args = parser.parse_args(argv)
    try:
        result = collect(App(os.getenv("AIFT_APP_PRIVATE_KEY_FILE", "")), args.pr)
        with sqlite3.connect(args.db, timeout=30) as db:
            ident = record(db, result)
    except (Blocked, KeyError, TypeError, ValueError, sqlite3.Error):
        print(json.dumps({"status": "BLOCKED", "merge_authorized": False,
                          "close_authorized": False, "advisory_resolved": False}))
        return 2
    print(json.dumps({"record_id": ident, **result}, sort_keys=True))
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
