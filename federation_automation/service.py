"""Independent AIFT App worker; HTTPS proxy and deployment require operator approval."""
import argparse
import hashlib
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
import json
import os
from pathlib import Path
import socket
import threading
import time

from .core import (App, Blocked, OWNER, Queue, READ, doc_ok, inference_ok, read_private,
                   receive, repo_ok, signature_ok, work)
from . import authorization
from . import evidence
from .checkpoint import export_checkpoint, import_checkpoint
from .receipts import Ledger, job_receipt, verify
from .supervisor import supervised_work


def worker_id():
    configured = os.getenv("AIFT_WORKER_ID", "")
    if configured:
        return configured[:120]
    return "worker-" + hashlib.sha256(socket.gethostname().encode()).hexdigest()[:12]


def unique_object(pairs):
    result = {}
    for key, value in pairs:
        if key in result:
            raise Blocked("Duplicate JSON object key")
        result[key] = value
    return result


def run_job(queue, ledger, job, auth, write_repos, worker, clock=time.time, executor=None,
            signer=None):
    """Execute one claimed job, then record its receipt (and signed evidence) atomically.

    Execution happens before any report exists: the receipt and, when a host
    evidence key is configured, the operation-bound signature are created only
    from the finished attempt, inside the same transaction as the job state.
    """
    started, outcome, error = clock(), None, None
    try:
        outcome = (executor or work)(job, auth, write_repos)
    except Exception as caught:  # recorded as FAIL/BLOCKED/UNAVAILABLE, never as success
        error = caught
    recorded = []

    def persist_receipt(connection, state):
        # The queue and receipt ledger share the same SQLite database.
        # Neither terminal job state nor receipt may survive alone.
        tx_ledger = Ledger(None, clock=ledger.clock, connection=connection)
        receipt = job_receipt(job, state, outcome, error, worker, tx_ledger.head(worker),
                              started, clock())
        verdict = verify(receipt, None, tx_ledger, now=clock(), record=False)
        if verdict["verdict"] != "ACCEPTED" or verdict["credit"]:
            raise Blocked("Local execution receipt not accepted without credit")
        tx_ledger.record_in_transaction(receipt, verdict)
        if signer is not None:
            stmt = evidence.statement(receipt, job, outcome, signer.key_id)
            evidence.record_in_transaction(connection, stmt,
                                           signer.sign(evidence.canonical(stmt)))
        recorded.extend((receipt, verdict))

    if signer is not None:
        evidence.ensure_table(queue.db)  # DDL must run outside the job transaction
    # An exception rolls back the status, audit entry, receipt and evidence together.
    # The existing lease recovery mechanism will retry the unfinished job.
    state = queue.finish(job, result=outcome, error=error, on_finish=persist_receipt)
    return state, recorded[0], recorded[1]


def make_handler(db_path, secret):
    class Webhooks(BaseHTTPRequestHandler):
        def log_message(self, *_args):
            pass  # GitHub payloads and credentials never enter access logs.

        def reply(self, code, payload):
            data = json.dumps(payload).encode()
            self.send_response(code)
            self.send_header("Content-Type", "application/json")
            self.send_header("Cache-Control", "no-store")
            self.send_header("X-Content-Type-Options", "nosniff")
            self.send_header("Content-Length", str(len(data)))
            self.end_headers()
            self.wfile.write(data)

        def do_GET(self):
            if self.path == "/":
                data = (Path(__file__).parent / "console.html").read_bytes()
                self.send_response(200)
                self.send_header("Content-Type", "text/html; charset=utf-8")
                self.send_header("Content-Length", str(len(data)))
                self.send_header("Cache-Control", "no-store")
                self.send_header("X-Content-Type-Options", "nosniff")
                self.send_header("Content-Security-Policy",
                                 "default-src 'self'; style-src 'unsafe-inline'; script-src 'unsafe-inline'; "
                                 "object-src 'none'; frame-ancestors 'none'")
                self.end_headers()
                return self.wfile.write(data)
            if self.path in ("/healthz", "/api/jobs"):
                queue = Queue(db_path)
                try:
                    with queue.db:
                        queue.db.execute("BEGIN")
                        if self.path == "/api/jobs":
                            payload = {"status": queue.status(), "recent": queue.recent(),
                                       "evidence": queue.operator_summary()}
                        else:
                            payload = {"service": "aift-automation", "status": queue.status()}
                    return self.reply(200, payload)
                finally:
                    queue.db.close()
            self.reply(404, {"error": "not_found"})

        def do_POST(self):
            if self.path != "/webhook":
                return self.reply(404, {"error": "not_found"})
            try:
                size = int(self.headers.get("Content-Length", "0"))
            except ValueError:
                return self.reply(400, {"error": "invalid_length"})
            if not 0 < size <= 262144:
                return self.reply(413, {"error": "invalid_size"})
            body = self.rfile.read(size)
            if len(body) != size or not signature_ok(
                    secret, body, self.headers.get("X-Hub-Signature-256", "")):
                return self.reply(401, {"error": "invalid_signature"})
            try:
                event = self.headers.get("X-GitHub-Event", "")
                delivery = self.headers.get("X-GitHub-Delivery", "")
                state = receive(Queue(db_path), event, json.loads(body), delivery)
                self.reply(202, {"status": state})
            except (Blocked, ValueError, KeyError, TypeError):
                self.reply(400, {"error": "invalid_event"})
    return Webhooks


def schedule(queue, auth, seconds):
    now = queue.clock()
    if queue.paused() or now - float(queue.get("last_scheduled", "0")) < seconds:
        return
    # Discover the entire bounded installation before admitting work.
    # A repeated/partial/malformed page must never advance the success marker.
    api = auth.discovery_api()
    epoch = int(now // seconds)
    seen, eligible = set(), set()
    total = None
    complete = False
    for page in range(1, 11):
        result = api.request("GET", f"/installation/repositories?per_page=100&page={page}")
        repos = result.get("repositories")
        count = result.get("total_count")
        if type(count) is not int or count < 0 or count > 1000 or (total is not None and total != count):
            raise Blocked("Installation discovery count incomplete or changed")
        total = count
        if not isinstance(repos, list) or len(repos) > 100:
            raise Blocked("Installation discovery page malformed")
        for repo in repos:
            name = repo_ok(repo.get("full_name"))
            if name in seen:
                raise Blocked("Duplicate installation repository")
            seen.add(name)
            if repo.get("archived") is not True and repo.get("disabled") is not True:
                eligible.add(name)
        if len(seen) == total:
            complete = True
            break
        if len(repos) < 100 or len(seen) > total:
            raise Blocked("Installation discovery coverage incomplete")
    if not complete:
        raise Blocked("Installation discovery coverage limit reached")
    # No partially admitted cycle or misleading last_scheduled timestamp.
    with queue.db:
        queue.db.execute("BEGIN IMMEDIATE")
        if queue.paused() or now - float(queue.get("last_scheduled", "0")) < seconds:
            return
        admitted = sum(queue._enqueue("periodic:" + str(epoch) + ":" + name,
                                     "audit", {"repo": name}) for name in sorted(eligible))
        queue.db.execute("INSERT OR REPLACE INTO settings VALUES(?,?)", ("last_scheduled", str(now)))
        queue.db.execute("INSERT INTO audit(ts,event,subject,detail) VALUES(?,?,?,?)",
                         (now, "schedule_complete", "discovery",
                          f"discovered={len(seen)} eligible={len(eligible)} admitted={admitted}"))


def enqueue_graph_audits(queue, observation):
    """Consume existing Go graph advisory views, never commands or authority."""
    if (not isinstance(observation, dict)
            or observation.get("coverage") != "local workspace declarations only"
            or observation.get("executionAuthorized") is not False
            or observation.get("canonicalOwnerVerified") is not False):
        raise Blocked("Graph observation is not an advisory-only view")
    def full_repo(name):
        if not isinstance(name, str) or name in (".", "..") or "/" in name:
            raise Blocked("Invalid graph repository identity")
        return repo_ok(OWNER + "/" + name)
    if set(observation) == {"producer", "repositories", "unverifiedRepositories",
                             "coverage", "executionAuthorized", "canonicalOwnerVerified"}:
        names = observation["repositories"]
        unknown = observation["unverifiedRepositories"]
        if (not isinstance(names, list) or not 1 <= len(names) <= 100
                or not isinstance(unknown, list) or len(unknown) > 100
                or names[0] != observation["producer"]):
            raise Blocked("Invalid impact observation")
        repos = [full_repo(n) for n in names]
        unknown_repos = [full_repo(n) for n in unknown]
        if len(set(unknown_repos)) != len(unknown_repos) or set(repos) & set(unknown_repos):
            raise Blocked("Ambiguous impact observation")
        incomplete = len(unknown_repos)
    elif set(observation) == {"capability", "candidates", "coverage",
                               "executionAuthorized", "canonicalOwnerVerified"}:
        capability, candidates = observation["capability"], observation["candidates"]
        if (not isinstance(capability, str) or not 0 < len(capability) <= 120
                or not isinstance(candidates, list) or len(candidates) > 100):
            raise Blocked("Invalid capability observation")
        repos = []
        for node in candidates:
            if (not isinstance(node, dict) or set(node) != {"id", "type", "name", "repo", "status", "evidence"}
                    or node["type"] != "Capability" or node["name"] != capability
                    or node["status"] != "declared"
                    or node["id"] != "capability:" + str(node["repo"]) + ":" + capability):
                raise Blocked("Invalid capability candidate")
            repos.append(full_repo(node["repo"]))
        incomplete = None  # resolver does not measure missing declarations
    else:
        raise Blocked("Unknown graph observation shape")
    if len(set(repos)) != len(repos):
        raise Blocked("Duplicate graph repository")
    now = queue.clock()
    epoch = int(now // 3600)
    admitted = coalesced = 0
    with queue.db:
        queue.db.execute("BEGIN IMMEDIATE")
        pending = set()
        for row in queue.db.execute(
            "SELECT payload FROM jobs WHERE kind='audit' AND state IN ('queued','retry','running')"
        ):
            try:
                parsed = json.loads(row["payload"])
            except (TypeError, ValueError):
                continue
            if isinstance(parsed, dict) and parsed.get("pr_number") is None and isinstance(parsed.get("repo"), str):
                pending.add(parsed["repo"])
        existing_ids = {
            row[0] for row in queue.db.execute(
                "SELECT id FROM jobs WHERE id LIKE ?", (f"graph-audit:{epoch}:%",)
            )
        }
        to_admit = [
            repo for repo in repos
            if repo not in pending and f"graph-audit:{epoch}:{repo}" not in existing_ids
        ]
        active = queue.db.execute(
            "SELECT COUNT(*) FROM jobs WHERE state IN ('queued','retry','running')"
        ).fetchone()[0]
        if active + len(to_admit) > 300:
            raise Blocked("Queue limit reached")
        for repo in repos:
            if repo in pending:
                coalesced += 1
                continue
            if queue._enqueue(f"graph-audit:{epoch}:{repo}", "audit", {"repo": repo}):
                admitted += 1
            else:
                coalesced += 1
        queue.db.execute("INSERT INTO audit(ts,event,subject,detail) VALUES(?,?,?,?)",
                         (now, "graph_audit_admission", "advisory",
                          f"selected={len(repos)} admitted={admitted} coalesced={coalesced}"))
    return {"selected": len(repos), "admitted": admitted, "coalesced": coalesced,
            "unverified_repositories": incomplete, "execution_authorized": False,
            "merge_authorized": False, "coverage": "advisory selection only"}


def load_signer():
    path = os.getenv("AIFT_EVIDENCE_KEY_FILE", "")
    return evidence.Signer(path) if path else None


def daemon(args):
    secret = read_private(os.getenv("AIFT_WEBHOOK_SECRET_FILE", "")).rstrip(b"\r\n")
    if not 32 <= len(secret) <= 256:
        raise Blocked("Webhook secret has invalid length")
    auth = App(os.getenv("AIFT_APP_PRIVATE_KEY_FILE", ""))
    auth.identify()  # Fail closed until actual App ID + installation validated.
    write_repos = {repo_ok(s.strip()) for s in
                   os.getenv("AIFT_WRITE_REPOS", "").split(",") if s.strip()}
    queue = Queue(args.db)
    ledger, worker = Ledger(args.db), worker_id()
    signer = load_signer()  # optional; a configured but invalid key fails closed here
    server = ThreadingHTTPServer(("127.0.0.1", args.port), make_handler(args.db, secret))
    thread = threading.Thread(target=server.serve_forever, daemon=True)
    thread.start()
    print(json.dumps({"event": "worker_started", "paused": queue.paused(),
                      "listen": "127.0.0.1", "port": args.port}), flush=True)
    next_schedule_attempt = 0
    try:
        while True:
            try:
                if time.monotonic() >= next_schedule_attempt:
                    try:
                        schedule(queue, auth, max(900, args.audit_interval))
                    except Exception as error:
                        # Discovery failure must never starve already durable work.
                        queue.log("schedule_error", "discovery", type(error).__name__)
                        next_schedule_attempt = time.monotonic() + 60
                job = queue.claim()
                if job:
                    run_job(queue, ledger, job, auth, write_repos, worker,
                            executor=lambda j, a, r: supervised_work(
                                queue, j, a, r, timeout=args.job_timeout),
                            signer=signer)
                else:
                    time.sleep(3)
            except Exception:
                queue.log("loop_error", "redacted")
                time.sleep(30)
    finally:
        server.shutdown()
        server.server_close()


def main(argv=None):
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--db", default="aift-worker.sqlite3")
    parser.add_argument("--port", type=int, default=8787)
    parser.add_argument("--audit-interval", type=int, default=3600)
    parser.add_argument("--job-timeout", type=int, choices=range(30, 1801), default=300,
                        metavar="30..1800", help="hard per-attempt deadline in seconds")
    sub = parser.add_subparsers(dest="action", required=True)
    for cmd in ("run", "status", "pause", "resume", "check-auth", "receipts",
                "evidence-public-key", "providers"):
        sub.add_parser(cmd)
    infer = sub.add_parser("enqueue-inference")
    infer.add_argument("--repo", required=True)
    infer.add_argument("--prompt-file", required=True)
    infer.add_argument("--provider", default="aetherion-local")
    infer.add_argument("--max-tokens", type=int, default=512)
    sub.add_parser("checkpoint-export").add_argument("--out", required=True)
    imp = sub.add_parser("checkpoint-import")
    imp.add_argument("--file", required=True)
    imp.add_argument("--trusted-keys-dir", default="config/trusted-evidence-keys")
    sub.add_parser("enqueue-graph-audits").add_argument("--file", required=True)
    audit = sub.add_parser("enqueue-audit")
    audit.add_argument("--repo", required=True)
    source = sub.add_parser("enqueue-source-verify")
    source.add_argument("--repo", required=True)
    source.add_argument("--head", required=True)
    source.add_argument("--path", required=True)
    source.add_argument("--sha256", required=True)
    docs = sub.add_parser("enqueue-doc-format")
    docs.add_argument("--repo", required=True)
    docs.add_argument("--path", required=True)
    authz = sub.add_parser("authorize")
    authz.add_argument("--plan", required=True)
    authz.add_argument("--operation", required=True)
    authz.add_argument("--policy", required=True)
    authz.add_argument("--evidence", required=True)
    authz.add_argument("--verifier", required=True)
    authz.add_argument("--db")
    authz.add_argument("--out")
    authz.add_argument("--now")
    retest = sub.add_parser("retest")
    retest.add_argument("--plan", required=True)
    retest.add_argument("--operation", required=True)
    retest.add_argument("--policy", required=True)
    retest.add_argument("--evidence", required=True)
    retest.add_argument("--verifier", required=True)
    retest.add_argument("--prior", required=True)
    retest.add_argument("--diagnosis")
    retest.add_argument("--db")
    retest.add_argument("--now")
    revoke = sub.add_parser("revoke")
    revoke.add_argument("--db", required=True)
    revoke.add_argument("--target-type", required=True,
                        choices=("authorization", "principal", "plan"))
    revoke.add_argument("--target", required=True)
    revoke.add_argument("--revoker", required=True)
    revoke.add_argument("--reason", required=True)
    revoke.add_argument("--now")
    verify_command = sub.add_parser("verify-decision")
    verify_command.add_argument("--decision", required=True)
    verify_command.add_argument("--db")
    verify_command.add_argument("--now")
    args = parser.parse_args(argv)
    if args.action == "authorize":
        return authorization.cli_authorize(args)
    if args.action == "retest":
        return authorization.cli_retest(args)
    if args.action == "revoke":
        return authorization.cli_revoke(args)
    if args.action == "verify-decision":
        return authorization.cli_verify(args)
    if args.action == "run":
        return daemon(args)
    if args.action == "check-auth":
        app, install = App(os.getenv("AIFT_APP_PRIVATE_KEY_FILE", "")).identify()
        print(json.dumps({"app_id": app["id"], "client_id": app.get("client_id"),
                          "installation_id": install["id"], "installation_owner": OWNER,
                          "permission_names": sorted(install.get("permissions", {})),
                          "repository_selection": install.get("repository_selection")}))
        return
    if args.action == "receipts":
        ledger = Ledger(args.db)
        rows = ledger.db.execute(
            "SELECT execution_id,classification,verdict,credit,digest FROM receipts"
            " ORDER BY rowid DESC LIMIT 20").fetchall()
        print(json.dumps({"chain_ok": ledger.verify_chain(),
                          "recent": [dict(zip(("execution_id", "classification", "verdict",
                                               "credit", "digest"), r)) for r in rows]}))
        return
    if args.action == "evidence-public-key":
        signer = load_signer()
        if signer is None:
            raise Blocked("AIFT_EVIDENCE_KEY_FILE not configured")
        print(json.dumps({"key_id": signer.key_id, "public_pem": signer.public_pem.decode()}))
        return
    if args.action == "providers":
        from .providers import Registry
        print(json.dumps(Registry.from_env().status(), sort_keys=True))
        return
    queue = Queue(args.db)
    if args.action == "checkpoint-export":
        signer = load_signer()
        if signer is None:
            raise Blocked("AIFT_EVIDENCE_KEY_FILE not configured")
        envelope = export_checkpoint(queue, signer, worker_id())
        fd = os.open(args.out, os.O_WRONLY | os.O_CREAT | os.O_EXCL, 0o600)
        with os.fdopen(fd, "w") as handle:
            json.dump(envelope, handle, sort_keys=True)
        print(json.dumps({"exported": len(envelope["bundle"]["jobs"]),
                          "key_id": envelope["bundle"]["key_id"]}))
        return
    if args.action == "checkpoint-import":
        with open(args.file, encoding="utf-8") as handle:
            envelope = json.loads(handle.read(4 * 1024 * 1024))
        print(json.dumps(import_checkpoint(
            queue, envelope, evidence.TrustedKeys.from_dir(args.trusted_keys_dir))))
        return
    if args.action == "pause":
        queue.set("paused", "1")
    elif args.action == "resume":
        queue.set("paused", "0")
    elif args.action == "enqueue-graph-audits":
        with open(args.file, encoding="utf-8") as handle:
            raw = handle.read(262145)
        if len(raw) > 262144:
            raise Blocked("Graph observation exceeds limit")
        try:
            observation = json.loads(raw, object_pairs_hook=unique_object)
        except (ValueError, RecursionError):
            raise Blocked("Invalid graph observation JSON") from None
        print(json.dumps(enqueue_graph_audits(queue, observation), sort_keys=True))
        return
    elif args.action == "enqueue-audit":
        name = repo_ok(args.repo)
        queue.enqueue("manual:audit:" + name + ":" + str(time.time_ns()),
                      "audit", {"repo": name})
    elif args.action == "enqueue-inference":
        with open(args.prompt_file, encoding="utf-8") as handle:
            prompt = handle.read(32769)
        payload = inference_ok({"repo": repo_ok(args.repo), "prompt": prompt,
                                "provider": args.provider, "max_tokens": args.max_tokens})
        queue.enqueue("manual:inference:" + payload["repo"] + ":" + str(time.time_ns()),
                      "inference", payload)
    elif args.action == "enqueue-source-verify":
        from .core import source_verify_ok
        payload = source_verify_ok({"repo": args.repo, "head": args.head,
                                    "path": args.path, "sha256": args.sha256})
        ident = "source-verify:" + hashlib.sha256(
            json.dumps(payload, sort_keys=True).encode()).hexdigest()
        admitted = queue.enqueue(ident, "source_verify", payload)
        print(json.dumps({"job_id": ident, "admitted": admitted,
                          "status": queue.status()}, sort_keys=True))
        return
    elif args.action == "enqueue-doc-format":
        name, path = repo_ok(args.repo), doc_ok(args.path)
        queue.enqueue("manual:docfmt:" + name + ":" + path + ":" + str(time.time_ns()),
                      "doc_format", {"repo": name, "path": path})
    print(json.dumps(queue.status(), sort_keys=True))


if __name__ == "__main__":
    try:
        raise SystemExit(main())
    except Blocked as error:
        print(json.dumps({"status": "blocked", "reason": str(error)}))
        raise SystemExit(2)
