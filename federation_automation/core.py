"""AIFT Federation Automation: bounded GitHub App identity, queue, and jobs."""
import base64
import hashlib
import hmac
import json
import math
import os
import re
import sqlite3
import stat
import subprocess
import time
from urllib.error import HTTPError, URLError
from urllib.parse import quote
from urllib.request import Request, urlopen

from .capabilities import validate_requirements
from .dependency_scope import classify as classify_dependency_scope

APP_ID = 5861093
OWNER = "AIFreedomTrustFederation"
READ = {"contents": "read", "pull_requests": "read", "checks": "read"}
WRITE = {"contents": "write", "pull_requests": "write"}
EVIDENCE = {"contents": "read", "actions": "read"}
REPO = re.compile(r"AIFreedomTrustFederation/[A-Za-z0-9_.-]+\Z")
DOC = re.compile(r"docs/[A-Za-z0-9_./-]+\.md\Z")
SENSITIVE = re.compile(r"governan|doctrin|constitut|trust|identit|secur|policy|credential|deploy|finance|legal|auth|secret", re.I)


JOB_KINDS = ("audit", "doc_format", "fixture_task", "inference", "source_verify")
EXTERNAL_ATTEMPT_LIMIT = 3
SOURCE_VERIFY_ATTEMPT_LIMIT = 3
EXTERNAL_PROVIDER_NAMES = frozenset(("openai", "anthropic"))


def external_job(job):
    return job["kind"] == "inference" and json.loads(job["payload"]).get("provider") in EXTERNAL_PROVIDER_NAMES


def attempt_limit(job):
    """Finite durable attempts for externally dispatched and source verification jobs."""
    if job["kind"] == "source_verify":
        return SOURCE_VERIFY_ATTEMPT_LIMIT
    return EXTERNAL_ATTEMPT_LIMIT if external_job(job) else None
PROVIDER = re.compile(r"aetherion-local|openai|anthropic|engine:(?:gpt|claude)\Z")


class Blocked(Exception):
    pass


class ApiError(Blocked):
    def __init__(self, status):
        self.status = status
        super().__init__(f"GitHub API status {status}")


def repo_ok(name):
    if not isinstance(name, str) or not REPO.fullmatch(name):
        raise Blocked("Repository outside allowed account")
    return name


def doc_ok(path):
    if (not isinstance(path, str) or not DOC.fullmatch(path) or
            ".." in path.split("/") or SENSITIVE.search(path)):
        raise Blocked("Not approved for routine Markdown formatting")
    return path


def source_verify_ok(payload):
    from .source_verify import validate
    try:
        return validate(payload)
    except ValueError as error:
        raise Blocked(str(error)) from None


def fixture_task_ok(payload):
    """Admit a controlled fixture lifecycle job with explicit capabilities.

    The fixture is a disposable local Git workspace, not a production Forge/Git/
    VPS adapter.  It still goes through the same authenticated controller/worker
    protocol, ULP parent/attempt leases, fenced mutation gateway, independent
    verifier and ledger receipt path.
    """
    if not isinstance(payload, dict):
        raise Blocked("fixture task payload must be an object")
    allowed = {"repo", "head", "workspace", "task_id", "requirements", "change",
               "test_command", "verifier"}
    if set(payload) - allowed:
        raise Blocked("unknown fixture_task fields: " + ",".join(sorted(set(payload) - allowed))[:120])
    required = {"repo", "head", "workspace", "task_id", "requirements", "change",
                "test_command"}
    if (missing := sorted(required - set(payload))):
        raise Blocked("fixture_task missing: " + ",".join(missing))
    repo_ok(payload["repo"])
    if not isinstance(payload["head"], str) or not re.fullmatch(r"[0-9a-f]{40}\Z", payload["head"]):
        raise Blocked("fixture_task head must be a full 40-hex commit SHA")
    workspace = payload["workspace"]
    if not isinstance(workspace, str) or not os.path.isabs(workspace) or "\0" in workspace:
        raise Blocked("fixture_task workspace must be an absolute path")
    if not isinstance(payload["task_id"], str) or not 1 <= len(payload["task_id"]) <= 120:
        raise Blocked("invalid fixture_task task_id")
    validate_requirements(payload["requirements"])
    change = payload["change"]
    if (not isinstance(change, dict) or set(change) != {"path", "content"}
            or not isinstance(change["path"], str) or ".." in change["path"].split("/")
            or change["path"].startswith("/") or not isinstance(change["content"], str)
            or len(change["content"]) > 1024 * 1024):
        raise Blocked("invalid fixture_task change")
    if (not isinstance(payload["test_command"], list) or not payload["test_command"]
            or not all(isinstance(item, str) and 0 < len(item) <= 400 for item in payload["test_command"])
            or len(payload["test_command"]) > 16):
        raise Blocked("invalid fixture_task test_command")
    verifier = payload.get("verifier")
    if verifier is not None:
        if not isinstance(verifier, dict) or set(verifier) - {"key_path", "trusted_dir", "key_id", "host_id"}:
            raise Blocked("invalid fixture_task verifier")
        for key in ("key_path", "trusted_dir"):
            if not isinstance(verifier.get(key), str) or not os.path.isabs(verifier[key]) or "\0" in verifier[key]:
                raise Blocked("fixture_task verifier path must be absolute")
        if "key_id" in verifier and not re.fullmatch(r"[0-9a-f]{64}\Z", verifier["key_id"]):
            raise Blocked("invalid fixture_task verifier key_id")
        if "host_id" in verifier and not re.fullmatch(r"[A-Za-z0-9][A-Za-z0-9._-]{0,119}\Z", verifier["host_id"]):
            raise Blocked("invalid fixture_task verifier host_id")
    return payload


def inference_ok(payload):
    """Bounded local inference request; providers are allow-listed, never arbitrary URLs."""
    if (not isinstance(payload, dict) or set(payload) - {"repo", "prompt", "provider", "max_tokens"}
            or not isinstance(payload.get("prompt"), str) or not 0 < len(payload["prompt"]) <= 32768
            or not PROVIDER.fullmatch(str(payload.get("provider", "aetherion-local")))):
        raise Blocked("Invalid inference request")
    tokens = payload.get("max_tokens", 512)
    if not isinstance(tokens, int) or isinstance(tokens, bool) or not 1 <= tokens <= 4096:
        raise Blocked("Invalid inference request")
    return payload


def signature_ok(secret, body, header):
    if not secret or not re.fullmatch(r"sha256=[0-9a-f]{64}", header or ""):
        return False
    return hmac.compare_digest("sha256=" + hmac.new(secret, body, hashlib.sha256).hexdigest(), header)


def read_private(path):
    if not path:
        raise Blocked("Credential path missing")
    try:
        fd = os.open(path, os.O_RDONLY | getattr(os, "O_NOFOLLOW", 0))
        try:
            info = os.fstat(fd)
            if not stat.S_ISREG(info.st_mode) or info.st_mode & 0o077:
                raise Blocked("Credential must be an owner-private regular file")
            with os.fdopen(fd, "rb", closefd=False) as source:
                data = source.read(65537)
        finally:
            os.close(fd)
    except OSError:
        raise Blocked("Cannot access credential securely") from None
    if not 1 <= len(data) <= 65536:
        raise Blocked("Invalid credential length")
    return data


class GitHub:
    def __init__(self, token):
        self.token = token

    def request(self, method, path, body=None):
        if not path.startswith("/") or path.startswith("//"):
            raise Blocked("Invalid API path")
        data = None if body is None else json.dumps(body).encode()
        headers = {"Accept": "application/vnd.github+json",
                   "User-Agent": "aift-federation-automation/0.1",
                   "X-GitHub-Api-Version": "2022-11-28",
                   "Authorization": "Bearer " + self.token}
        if data is not None:
            headers["Content-Type"] = "application/json"
        req = Request("https://api.github.com" + path, data=data, headers=headers, method=method)
        try:
            with urlopen(req, timeout=20) as response:
                return json.loads(response.read(1024 * 1024))
        except HTTPError as error:
            raise ApiError(error.code) from None
        except (URLError, TimeoutError, ValueError):
            raise Blocked("GitHub network or response failure") from None


class App:
    def __init__(self, key_path, factory=GitHub):
        self.key_path, self.factory = key_path, factory

    def jwt(self):
        pem = read_private(self.key_path)
        if not pem.startswith((b"-----BEGIN RSA PRIVATE KEY-----", b"-----BEGIN PRIVATE KEY-----")):
            raise Blocked("Expected GitHub App RSA PEM")
        del pem
        now = int(time.time())
        b64 = lambda s: base64.urlsafe_b64encode(s).rstrip(b"=").decode()
        head = b64(b'{"alg":"RS256","typ":"JWT"}')
        claims = b64(json.dumps({"iat": now - 30, "exp": now + 480,
                                  "iss": str(APP_ID)}, separators=(",", ":")).encode())
        msg = (head + "." + claims).encode()
        try:
            result = subprocess.run(["openssl", "dgst", "-sha256", "-sign", self.key_path],
                                    input=msg, stdout=subprocess.PIPE,
                                    stderr=subprocess.DEVNULL, check=True, timeout=10)
        except (OSError, subprocess.SubprocessError):
            raise Blocked("App PEM signing failed") from None
        return msg.decode() + "." + b64(result.stdout)

    def identify(self):
        api = self.factory(self.jwt())
        meta = api.request("GET", "/app")
        if meta.get("id") != APP_ID:
            raise Blocked("Authenticated GitHub App ID mismatch")
        items = api.request("GET", "/app/installations?per_page=100")
        matches = [x for x in items if x.get("account", {}).get("login") == OWNER]
        if len(matches) != 1 or not isinstance(matches[0].get("id"), int):
            raise Blocked("Unique federation installation not verified")
        return meta, matches[0]

    def token(self, repo, permissions):
        repo_ok(repo)
        if permissions not in (READ, WRITE, EVIDENCE):
            raise Blocked("Unsupported permission grant")
        _, installation = self.identify()
        api = self.factory(self.jwt())
        result = api.request("POST", f"/app/installations/{installation['id']}/access_tokens",
                             {"repositories": [repo.split("/")[1]], "permissions": permissions})
        if not isinstance(result.get("token"), str):
            raise Blocked("Installation token not issued")
        if any(result.get("permissions", {}).get(k) != v for k, v in permissions.items()):
            raise Blocked("Installation token permissions not verified")
        extras = set(result.get("permissions", {})) - set(permissions) - {"metadata"}
        if extras:
            raise Blocked("Unexpected installation token permission grants")
        repositories = result.get("repositories", [])
        if len(repositories) != 1 or repositories[0].get("full_name") != repo:
            raise Blocked("Installation token repository scope not verified")
        return self.factory(result["token"])

    def discovery_api(self):
        """Read installation repository metadata without granting contents or PR writes."""
        _, installation = self.identify()
        api = self.factory(self.jwt())
        result = api.request("POST", f"/app/installations/{installation['id']}/access_tokens",
                             {"permissions": {"metadata": "read"}})
        if not isinstance(result.get("token"), str):
            raise Blocked("Discovery token not issued")
        actual = result.get("permissions", {})
        if actual.get("metadata") != "read" or set(actual) != {"metadata"}:
            raise Blocked("Discovery token is not metadata-only")
        return self.factory(result["token"])


class Queue:
    def __init__(self, path, clock=time.time, check_same_thread=True):
        self.clock = clock
        self.db = sqlite3.connect(path, timeout=30, check_same_thread=check_same_thread)
        self.db.row_factory = sqlite3.Row
        self.db.execute("PRAGMA journal_mode=WAL")
        self.db.executescript("""
          CREATE TABLE IF NOT EXISTS jobs(
            id TEXT PRIMARY KEY,kind TEXT NOT NULL,payload TEXT NOT NULL,
            state TEXT NOT NULL,attempts INTEGER NOT NULL DEFAULT 0,
            due REAL NOT NULL,lease REAL NOT NULL DEFAULT 0,result TEXT,updated REAL NOT NULL);
          CREATE TABLE IF NOT EXISTS settings(key TEXT PRIMARY KEY,value TEXT NOT NULL);
          CREATE TABLE IF NOT EXISTS deliveries(id TEXT PRIMARY KEY,received REAL NOT NULL);
          CREATE TABLE IF NOT EXISTS audit(id INTEGER PRIMARY KEY AUTOINCREMENT,
            ts REAL NOT NULL,event TEXT NOT NULL,subject TEXT NOT NULL,detail TEXT NOT NULL);
          CREATE TABLE IF NOT EXISTS job_contracts(
            id TEXT PRIMARY KEY,expires REAL,digest TEXT);
        """)

    def log(self, event, subject, detail=""):
        with self.db:
            self.db.execute("INSERT INTO audit(ts,event,subject,detail) VALUES(?,?,?,?)",
                            (self.clock(), event, subject, str(detail)[:300]))

    def get(self, key, default=""):
        item = self.db.execute("SELECT value FROM settings WHERE key=?", (key,)).fetchone()
        return item[0] if item else default

    def set(self, key, value):
        with self.db:
            self.db.execute("INSERT OR REPLACE INTO settings VALUES(?,?)", (key, str(value)))
        self.log("setting", key, value)

    def paused(self):
        return self.get("paused", "1") != "0"

    def enqueue(self, ident, kind, payload, *, expires_at=None, digest=None):
        with self.db:
            self.db.execute("BEGIN IMMEDIATE")
            now = self.clock()
            if expires_at is not None:
                if (isinstance(expires_at, bool) or not isinstance(expires_at, (int, float))
                        or not math.isfinite(expires_at)):
                    raise Blocked("Invalid task expiry")
                if expires_at <= now:
                    raise Blocked("Task request expired")
            if digest is not None:
                if not isinstance(digest, str) or not re.fullmatch(r"[0-9a-f]{64}\Z", digest):
                    raise Blocked("Invalid task digest")
                existing = self.db.execute(
                    "SELECT digest FROM job_contracts WHERE id=?", (ident,)
                ).fetchone()
                if existing is not None:
                    if existing["digest"] == digest:
                        return False
                    raise Blocked("Task identity conflict: task_id already bound to different digest")
                if self.db.execute("SELECT 1 FROM jobs WHERE id=?", (ident,)).fetchone():
                    raise Blocked("Task identity conflict: task_id already exists without matching digest")
            inserted = self._enqueue(ident, kind, payload)
            if inserted and (expires_at is not None or digest is not None):
                self.db.execute(
                    "INSERT INTO job_contracts(id,expires,digest) VALUES(?,?,?)",
                    (ident, float(expires_at) if expires_at is not None else None, digest),
                )
            return inserted

    def _enqueue(self, ident, kind, payload):
        """Admit a job inside the caller's serialized transaction."""
        if kind not in JOB_KINDS or not isinstance(ident, str) or len(ident) > 180:
            raise Blocked("Unknown job")
        if kind == "source_verify":
            source_verify_ok(payload)
        repo_ok(payload["repo"])
        if kind == "doc_format":
            doc_ok(payload.get("path"))
            pending = self.db.execute("SELECT payload FROM jobs WHERE kind='doc_format'"
                                      " AND state IN ('queued','retry','running')").fetchall()
            if any((p := json.loads(row["payload"]))["repo"] == payload["repo"] and
                   p.get("path") == payload["path"] for row in pending):
                return False
        if kind == "inference":
            inference_ok(payload)
        if self.db.execute("SELECT 1 FROM jobs WHERE id=?", (ident,)).fetchone():
            return False
        # Coalesce recurring audits while the previous window is still unresolved.
        if kind == "audit" and ident.startswith("periodic:"):
            pending = self.db.execute(
                "SELECT payload FROM jobs WHERE kind='audit' AND id LIKE 'periodic:%'"
                " AND state IN ('queued','retry','running')").fetchall()
            if any(json.loads(row["payload"])["repo"] == payload["repo"] for row in pending):
                return False
        active = self.db.execute(
            "SELECT COUNT(*) FROM jobs WHERE state IN ('queued','retry','running')").fetchone()[0]
        if active >= 300:
            raise Blocked("Queue limit reached")
        now = self.clock()
        self.db.execute(
            "INSERT INTO jobs(id,kind,payload,state,due,updated)"
            " VALUES(?,?,?,'queued',?,?)",
            (ident, kind, json.dumps(payload, sort_keys=True), now, now))
        self.db.execute("INSERT INTO audit(ts,event,subject,detail) VALUES(?,?,?,?)",
                        (now, "enqueued", ident, kind))
        return True

    def _delivery(self, ident):
        if not re.fullmatch(r"[0-9a-fA-F-]{16,64}", ident or ""):
            raise Blocked("Invalid GitHub delivery ID")
        inserted = self.db.execute("INSERT OR IGNORE INTO deliveries VALUES(?,?)",
                                   (ident, self.clock()))
        return bool(inserted.rowcount)

    def delivery(self, ident):
        with self.db:
            return self._delivery(ident)

    def enqueue_delivery(self, delivery_id, ident, payload):
        """Never consume an eligible webhook unless its job is durably admitted."""
        with self.db:
            self.db.execute("BEGIN IMMEDIATE")
            if not self._delivery(delivery_id):
                return "duplicate_delivery"
            return ("queued" if self._enqueue(ident, "audit", payload)
                    else "duplicate_head")

    def _expire_leases(self, now):
        expired = self.db.execute(
            "SELECT id,kind,payload,attempts FROM jobs WHERE state='running' AND lease<=?",
            (now,)).fetchall()
        for item in expired:
            limit = attempt_limit(item)
            state = "dead" if limit is not None and item["attempts"] >= limit else "retry"
            self.db.execute(
                "UPDATE jobs SET state=?,due=?,lease=0,updated=?,result=? WHERE id=?",
                (state, now + (0 if state == "dead" or item["attempts"] == 1 else min(3600, 10 * 2 ** min(9, item["attempts"] - 1))), now,
                 json.dumps({"error_type": "WorkerInterrupted"}), item["id"]))
            self.db.execute("INSERT INTO audit(ts,event,subject,detail) VALUES(?,?,?,?)",
                            (now, state, item["id"], "WorkerInterrupted"))

    def _cap_bounded(self, now):
        for item in self.db.execute(
                "SELECT id,kind,payload,attempts FROM jobs"
                " WHERE kind IN ('inference','source_verify')"
                " AND state IN ('queued','retry') AND attempts>=?",
                (max(EXTERNAL_ATTEMPT_LIMIT, SOURCE_VERIFY_ATTEMPT_LIMIT),)).fetchall():
            limit = attempt_limit(item)
            if limit is not None and item["attempts"] >= limit:
                self.db.execute("UPDATE jobs SET state='dead',lease=0,due=?,updated=?,result=? WHERE id=?",
                                (now, now, json.dumps({"error_type": "AttemptLimitReached"}), item["id"]))
                self.db.execute("INSERT INTO audit(ts,event,subject,detail) VALUES(?,?,?,?)",
                                (now, "dead", item["id"], "AttemptLimitReached"))

    def _select_and_claim(self, now, kinds, repos, lease_seconds, eligible=None):
        writers = None
        if kinds is None or "doc_format" in kinds:
            writers = {json.loads(r["payload"])["repo"] for r in self.db.execute(
                "SELECT payload FROM jobs WHERE kind='doc_format' AND state='running' AND lease>?",
                (now,))}
        for row in self.db.execute(
                "SELECT * FROM jobs WHERE state IN ('queued','retry') AND due<=?"
                " ORDER BY due,id", (now,)).fetchall():
            contract = self.db.execute(
                "SELECT expires FROM job_contracts WHERE id=?", (row["id"],)
            ).fetchone()
            if contract is not None and contract["expires"] is not None and contract["expires"] <= now:
                self.db.execute(
                    "UPDATE jobs SET state='dead',lease=0,due=?,updated=?,result=? WHERE id=?",
                    (now, now, json.dumps({"error_type": "TaskExpired", "expires": contract["expires"]}),
                     row["id"]),
                )
                self.db.execute(
                    "INSERT INTO audit(ts,event,subject,detail) VALUES(?,?,?,?)",
                    (now, "dead", row["id"], "TaskExpired"),
                )
                continue
            if kinds and row["kind"] not in kinds:
                continue
            if repos:
                try:
                    repo = json.loads(row["payload"]).get("repo")
                except (ValueError, AttributeError):
                    continue
                if repo not in repos:
                    continue
            if row["kind"] == "doc_format" and writers is not None and \
                    json.loads(row["payload"])["repo"] in writers:
                continue
            if eligible is not None:
                try:
                    if not eligible(row):
                        continue
                except Exception:
                    continue
            self.db.execute("UPDATE jobs SET state='running',attempts=attempts+1,"
                            " lease=?,updated=? WHERE id=?",
                            (now + lease_seconds, now, row["id"]))
            return row
        return None

    def claim(self):
        now = self.clock()
        with self.db:
            self.db.execute("BEGIN IMMEDIATE")
            if self.paused():
                return None
            self._expire_leases(now)
            self._cap_bounded(now)
            row = self._select_and_claim(now, None, None, 240)
        return dict(row) if row else None

    def claim_for(self, worker_id, kinds, repos, lease_seconds=240, lease_nonce=None,
                  eligible=None):
        """Atomically claim a matching job and bind it to a remote worker lease.

        The queue lease and the controller's worker-lease row are written in the
        same transaction, so a crash cannot leave a job claimed by no one or by
        two workers. Returns the pre-increment job row (attempts is the attempt
        about to run), or None when no eligible job exists.
        """
        now = self.clock()
        with self.db:
            self.db.execute("BEGIN IMMEDIATE")
            if self.paused():
                return None
            self._expire_leases(now)
            self._cap_bounded(now)
            if not lease_nonce or not re.fullmatch(r"[0-9a-f]{64}\Z", lease_nonce or ""):
                raise Blocked("Invalid lease nonce")
            row = self._select_and_claim(now, kinds, repos, lease_seconds, eligible=eligible)
            if row is None:
                return None
            self.db.execute(
                "INSERT INTO remote_leases(job_id,worker_id,attempt,nonce,expires,claimed_at)"
                " VALUES(?,?,?,?,?,?)"
                " ON CONFLICT(job_id) DO UPDATE SET worker_id=excluded.worker_id,"
                " attempt=excluded.attempt,nonce=excluded.nonce,"
                " expires=excluded.expires,claimed_at=excluded.claimed_at",
                (row["id"], worker_id, row["attempts"] + 1, lease_nonce,
                 now + lease_seconds, now))
            self.db.execute(
                "INSERT INTO remote_claims(job_id,attempts,first_claimed,last_claimed)"
                " VALUES(?,1,?,?)"
                " ON CONFLICT(job_id) DO UPDATE SET attempts=attempts+1,"
                " last_claimed=excluded.last_claimed",
                (row["id"], now, now))
        return dict(row)

    def dead_queued(self, job_id, result, reason):
        """Terminally dead-letter an unleased queued/retry job (controller-level cap)."""
        now = self.clock()
        with self.db:
            changed = self.db.execute(
                "UPDATE jobs SET state='dead',lease=0,due=?,updated=?,result=?"
                " WHERE id=? AND state IN ('queued','retry')",
                (now, now, json.dumps(result), job_id)).rowcount
            if changed == 1:
                self.db.execute("INSERT INTO audit(ts,event,subject,detail) VALUES(?,?,?,?)",
                                (now, "dead", job_id, reason))
        return changed == 1

    def renew(self, job, lease_seconds=240):
        """Renew only the current attempt; never revive superseded ownership."""
        now = self.clock()
        with self.db:
            changed = self.db.execute(
                "UPDATE jobs SET lease=?,updated=? WHERE id=? AND state='running'"
                " AND attempts=? AND lease>?",
                (now + lease_seconds, now, job["id"], job["attempts"] + 1, now))
        return changed.rowcount == 1

    def release_claim(self, job_id, worker_id, lease_nonce, delay=30):
        """Return an unstarted claim to the queue without consuming its remote cap.

        Used when the controller cannot mint the scoped GitHub token or another
        controller-side error occurs before execution. The queue attempt is
        returned (decremented) as well as the remote attempt count, because no
        remote execution occurred. Otherwise a controller outage could exhaust
        the job's durable queue cap while remote_claims stayed low.
        """
        now = self.clock()
        with self.db:
            lease = self.db.execute(
                "SELECT worker_id,nonce FROM remote_leases WHERE job_id=?",
                (job_id,)).fetchone()
            if (lease is None or lease["worker_id"] != worker_id or
                    lease["nonce"] != lease_nonce):
                return False
            changed = self.db.execute(
                "UPDATE jobs SET state='retry',due=?,lease=0,updated=?,"
                "attempts=CASE WHEN attempts>0 THEN attempts-1 ELSE 0 END"
                " WHERE id=? AND state='running'",
                (now + delay, now, job_id)).rowcount
            if changed != 1:
                return False
            self.db.execute("DELETE FROM remote_leases WHERE job_id=?", (job_id,))
            self.db.execute(
                "UPDATE remote_claims SET attempts=CASE WHEN attempts>0 THEN attempts-1 ELSE 0 END"
                " WHERE job_id=?", (job_id,))
            self.db.execute("INSERT INTO audit(ts,event,subject,detail) VALUES(?,?,?,?)",
                            (now, "released", job_id, "controller_before_execution"))
        return True

    def finish(self, job, result=None, error=None, on_finish=None, lease_nonce=None):
        attempt = job["attempts"] + 1
        state = "done" if error is None else "retry"
        # A non-network Blocked result is deterministic (policy, auth, malformed
        # response). Stop immediately; transient/ambiguous errors consume the cap.
        if error is not None and external_job(job) and (
                attempt >= EXTERNAL_ATTEMPT_LIMIT or
                (isinstance(error, Blocked) and "network" not in str(error).lower())):
            state = "dead"
        if error is not None and job["kind"] == "source_verify":
            transient = (isinstance(error, ApiError) and
                         (error.status in (403, 408, 429) or error.status >= 500))
            if (attempt >= SOURCE_VERIFY_ATTEMPT_LIMIT or
                    (isinstance(error, Blocked) and not transient and "network" not in str(error).lower())):
                state = "dead"
        delay = min(3600, 10 * 2 ** min(9, attempt - 1)) if state == "retry" else 0
        safe = result if error is None else {"error_type": type(error).__name__,
                                              "http_status": getattr(error, "status", None)}
        now = self.clock()
        with self.db:
            changed = self.db.execute(
                "UPDATE jobs SET state=?,result=?,due=?,lease=0,updated=?"
                " WHERE id=? AND state='running' AND attempts=? AND lease>?",
                (state, json.dumps(safe), now + delay, now, job["id"], attempt, now))
            if changed.rowcount != 1:
                raise Blocked("Execution lease expired or superseded")
            if lease_nonce is not None:
                lease = self.db.execute(
                    "SELECT worker_id,attempt,nonce,expires FROM remote_leases WHERE job_id=?",
                    (job["id"],)).fetchone()
                if (lease is None or lease["attempt"] != attempt or
                        lease["nonce"] != lease_nonce or lease["expires"] < now):
                    raise Blocked("Remote worker lease expired or superseded")
                self.db.execute("DELETE FROM remote_leases WHERE job_id=?", (job["id"],))
            self.db.execute("INSERT INTO audit(ts,event,subject,detail) VALUES(?,?,?,?)",
                            (now, state, job["id"], type(error).__name__ if error else "complete"))
            if on_finish is not None:
                on_finish(self.db, state)
        return state

    def status(self):
        rows = self.db.execute("SELECT state,COUNT(*) FROM jobs GROUP BY state").fetchall()
        last = self.get("last_scheduled", "0")
        return {"paused": self.paused(), "jobs": dict(rows),
                "last_scheduled": float(last) if last else None}

    def operator_summary(self):
        """Local aggregate evidence only; never infer live acceptance or host health."""
        tables = {r[0] for r in self.db.execute(
            "SELECT name FROM sqlite_master WHERE type='table'")}
        counts = None
        if "receipts" in tables:
            counts = dict(self.db.execute("SELECT classification,COUNT(*) FROM receipts GROUP BY classification"))
        credit = (self.db.execute("SELECT COUNT(*) FROM receipts WHERE credit=1").fetchone()[0]
                  if counts is not None else None)
        recovered = (self.db.execute("SELECT COUNT(*) FROM checkpoint_imports").fetchone()[0]
                     if "checkpoint_imports" in tables else None)
        active = self.db.execute("SELECT COUNT(*) FROM jobs WHERE state='running' AND lease>?",
                                 (self.clock(),)).fetchone()[0]
        expired = self.db.execute("SELECT COUNT(*) FROM jobs WHERE state='running' AND lease<=?",
                                  (self.clock(),)).fetchone()[0]
        return {"receipt_classifications": counts, "recorded_credit_count": credit,
                "checkpoint_imports": recovered,
                "active_leases": active, "expired_leases": expired,
                "scope": "local_database_only", "live_acceptance": "unverified",
                "distributed_fencing": "unverified"}

    def recent(self, limit=40):
        """Bounded operator evidence. Results include no tokens, PEMs or raw API bodies."""
        limit = min(50, max(1, int(limit)))
        rows = self.db.execute(
            "SELECT id,kind,payload,state,attempts,due,updated,result"
            " FROM jobs ORDER BY updated DESC,id DESC LIMIT ?", (limit,)).fetchall()
        return [{"id": r["id"], "kind": r["kind"], "repo": json.loads(r["payload"])["repo"],
                 "state": r["state"], "attempts": r["attempts"],
                 "due": r["due"], "updated": r["updated"],
                 "result": json.loads(r["result"]) if r["result"] else None}
                for r in rows]


def receive(queue, event, payload, delivery_id):
    def ignored(reason):
        return reason if queue.delivery(delivery_id) else "duplicate_delivery"

    sender = payload.get("sender") or {}
    pr = payload.get("pull_request") or {}
    dependabot = (event == "pull_request" and sender.get("login") == "dependabot[bot]"
                  and (pr.get("user") or {}).get("login") == "dependabot[bot]")
    if not dependabot and (sender.get("type") == "Bot" or str(sender.get("login", "")).endswith("[bot]")):
        return ignored("bot_ignored")
    name = repo_ok((payload.get("repository") or {}).get("full_name"))
    if event == "push":
        if payload.get("ref") != "refs/heads/" + payload["repository"].get("default_branch", ""):
            return ignored("non_default_push")
        sha = payload.get("after", "")
    elif event == "pull_request":
        if payload.get("action") not in ("opened", "reopened", "synchronize", "ready_for_review"):
            return ignored("ignored_action")
        sha = (payload.get("pull_request") or {}).get("head", {}).get("sha", "")
    else:
        return ignored("ignored_event")
    if not re.fullmatch(r"[0-9a-f]{40}", sha):
        raise Blocked("Invalid exact-head commit")
    if dependabot:
        number = pr.get("number")
        if type(number) is not int or number <= 0:
            raise Blocked("Invalid dependency PR number")
        return queue.enqueue_delivery(delivery_id, f"audit:{name}:{number}:{sha}",
                                      {"repo": name, "head": sha, "pr_number": number})
    return queue.enqueue_delivery(delivery_id, "audit:" + name + ":" + sha,
                                  {"repo": name, "head": sha})


def instruction_sources(api, repo, path, base):
    """Verify and surface applicable AGENTS files, never execute their content."""
    parts = path.split("/")[:-1]
    names = ["AGENTS.md"] + ["/".join(parts[:n]) + "/AGENTS.md"
                             for n in range(1, len(parts) + 1)]
    seen = []
    for index, filename in enumerate(names):
        try:
            item = api.request("GET", f"/repos/{repo}/contents/{quote(filename)}?ref={base}")
        except ApiError as error:
            if error.status == 404 and index > 0:
                continue
            raise Blocked("Required repository instructions could not be verified") from None
        if (item.get("encoding") != "base64" or
                item.get("size", 9999999) > 100000 or not item.get("sha")):
            raise Blocked("Repository instructions are not verifiable plain text")
        try:
            content = base64.b64decode(item["content"]).decode("utf-8")
        except (ValueError, UnicodeError, KeyError):
            raise Blocked("Repository instructions could not be decoded") from None
        if re.search(r"no automated (?:changes|edits|commits)|all changes require (?:human|manual) approval", content, re.I):
            raise Blocked("Repository instructions require human control over this change")
        seen.append({"path": filename, "sha": item["sha"]})
    return seen


def work(job, auth, write_repos=frozenset()):
    data = json.loads(job["payload"])
    name = repo_ok(data["repo"])
    if job["kind"] == "source_verify":
        from .source_verify import verify
        source_verify_ok(data)
        # Existing installation-scoped read grant; no source bytes enter results.
        try:
            return verify(auth.token(name, READ), data)
        except ValueError as error:
            raise Blocked(str(error)) from None
    if job["kind"] == "audit":
        api = auth.token(name, READ)
        meta = api.request("GET", "/repos/" + name)
        if meta.get("full_name") != name:
            raise Blocked("Repository identity mismatch")
        prs, coverage_complete = [], False
        target = data.get("pr_number")
        if target is not None:
            if type(target) is not int or target <= 0:
                raise Blocked("Invalid dependency PR number")
            pr = api.request("GET", f"/repos/{name}/pulls/{target}")
            if (pr.get("number") != target or pr.get("state") != "open" or
                    pr.get("head", {}).get("sha") != data.get("head")):
                return {"repo": name, "open_pr_sample": [], "audit_status": "superseded",
                        "coverage_complete": False, "merge_ready": "unverified"}
            prs = [pr]
        else:
            # Bounded scan; a full final page or duplicate PR means coverage is
            # not established. This is read-only, never an integration gate.
            seen = set()
            for page in range(1, 6):
                suffix = "" if page == 1 else f"&page={page}"
                batch = api.request("GET", f"/repos/{name}/pulls?state=open&per_page=15" + suffix)
                if not isinstance(batch, list) or len(batch) > 15:
                    raise Blocked("Invalid pull request page")
                for pr in batch:
                    number = pr.get("number")
                    if type(number) is not int or number in seen:
                        raise Blocked("Duplicate or invalid pull request page record")
                    seen.add(number)
                    prs.append(pr)
                if len(batch) < 15:
                    coverage_complete = True
                    break
        reports = []
        for pr in prs:
            sha = pr.get("head", {}).get("sha", "")
            if not re.fullmatch(r"[0-9a-f]{40}", sha):
                coverage_complete = False
                continue
            checks = api.request("GET", f"/repos/{name}/commits/{sha}/check-runs?per_page=100")
            runs = checks.get("check_runs", [])
            exact_checks = [{"name": c.get("name"), "status": c.get("status"),
                             "conclusion": c.get("conclusion")}
                            for c in runs if c.get("head_sha") == sha]
            scope = None
            author = (pr.get("user") or {}).get("login")
            if author == "dependabot[bot]" and type(pr.get("number")) is int:
                number = pr["number"]
                endpoint = f"/repos/{name}/pulls/{number}"
                # A bounded page is accepted only if the PR declares the same
                # count and its head/base remain unchanged around the read.
                before = api.request("GET", endpoint)
                files = api.request("GET", endpoint + "/files?per_page=100")
                after = api.request("GET", endpoint)
                complete = (isinstance(files, list) and len(files) < 100 and
                            before.get("state") == after.get("state") == "open" and
                            before.get("head", {}).get("sha") ==
                            after.get("head", {}).get("sha") == sha and
                            before.get("base", {}).get("sha") ==
                            after.get("base", {}).get("sha") == pr.get("base", {}).get("sha") and
                            before.get("changed_files") == after.get("changed_files") == len(files))
                scope = classify_dependency_scope(name, files, complete, exact_checks)
            reports.append({"number": pr.get("number"), "head_sha": sha, "draft": pr.get("draft"),
                            "base_sha": pr.get("base", {}).get("sha"),
                            "checks": [{"name": c.get("name"), "status": c.get("status"),
                                        "conclusion": c.get("conclusion")}
                                       for c in runs if c.get("head_sha") == sha],
                            "checks_truncated": len(runs) >= 100, "dependency_scope": scope,
                            "merge_ready": None})
        return {"repo": name, "open_pr_sample": reports, "coverage_complete": coverage_complete,
                "audit_status": "targeted" if target is not None else "bounded_scan",
                "merge_ready": "unverified"}
    if job["kind"] == "inference":
        from .providers import Registry  # local import: providers depends on core
        request = inference_ok(data)
        # No fallback: the job runs only on the provider it names (default local).
        provider = Registry.from_env().get(request.get("provider", "aetherion-local"), name)
        result = provider.complete(request["prompt"], request.get("max_tokens", 512))
        if isinstance(result.get("content"), str):
            result["content"] = result["content"][:8192]  # bounded durable evidence
        return {"repo": name, **result}
    if job["kind"] != "doc_format":
        raise Blocked("Unsupported operation")
    if os.getenv("AIFT_ENABLE_DOC_PROPOSALS") != "1" or name not in write_repos:
        raise Blocked("Draft-PR proposals not enabled")
    path = doc_ok(data.get("path"))
    read = auth.token(name, READ)
    meta = read.request("GET", "/repos/" + name)
    branch = meta["default_branch"]
    base = read.request("GET", f"/repos/{name}/branches/{quote(branch, safe='')}")["commit"]["sha"]
    sources = instruction_sources(read, name, path, base)
    item = read.request("GET", f"/repos/{name}/contents/{quote(path)}?ref={base}")
    if item.get("encoding") != "base64" or item.get("size", 999999) > 200000:
        raise Blocked("File is not small base64-encoded UTF-8")
    try:
        original = base64.b64decode(item["content"]).decode("utf-8")
    except (KeyError, UnicodeError, ValueError):
        raise Blocked("Unsupported document encoding") from None
    fixed = "\n".join(line.rstrip(" \t") for line in original.split("\n"))
    if original == fixed:
        return {"outcome": "no_change", "path": path}
    head = "aift-automation/docfmt-" + hashlib.sha256(
        (name + ":" + path + ":" + base).encode()).hexdigest()[:16]
    write = auth.token(name, WRITE)
    proposal = {"name": name, "branch": branch, "head": head, "base": base, "path": path,
                "fixed": fixed, "blob": item["sha"], "sources": sources}
    try:
        write.request("POST", f"/repos/{name}/git/refs",
                      {"ref": "refs/heads/" + head, "sha": base})
    except ApiError as error:
        if error.status != 422:
            raise
        # The deterministic branch already exists: an earlier attempt may have
        # stopped after creating the ref, after the commit, or after the PR.
        return resume_proposal(read, write, proposal)
    _commit_fix(write, proposal)
    return _open_draft(write, proposal, "draft_pr")


def _commit_fix(write, p):
    write.request("PUT", f"/repos/{p['name']}/contents/{quote(p['path'])}", {
        "message": "docs: normalize Markdown trailing whitespace",
        "branch": p["head"], "sha": p["blob"],
        "content": base64.b64encode(p["fixed"].encode()).decode()})


def _open_draft(write, p, outcome):
    pr = write.request("POST", f"/repos/{p['name']}/pulls", {
        "head": p["head"], "base": p["branch"], "draft": True,
        "title": "docs: normalize safe Markdown whitespace",
        "body": "Bounded whitespace-only automation; exact-head CI and human review required. No merge/deploy. Verified instruction SHA sources: " + json.dumps(p["sources"], sort_keys=True)})
    if not pr.get("draft") or not pr.get("html_url"):
        raise Blocked("Draft PR could not be verified")
    return {"outcome": outcome, "url": pr["html_url"], "number": pr.get("number"),
            "base_sha": p["base"]}


def resume_proposal(read, write, p):
    """Idempotently finish an interrupted draft proposal; never overwrite divergent work."""
    name, head, base = p["name"], p["head"], p["base"]
    pulls = read.request("GET", f"/repos/{name}/pulls?state=all&per_page=5&head="
                         + quote(OWNER + ":" + head, safe=""))
    for pr in pulls if isinstance(pulls, list) else []:
        if (pr.get("head") or {}).get("ref") != head:
            continue
        # A closed proposal is a human decision: report it, never reopen or recreate it.
        return {"outcome": "already_proposed", "branch": head, "url": pr.get("html_url"),
                "number": pr.get("number"), "state": pr.get("state"), "base_sha": base}
    ref = read.request("GET", f"/repos/{name}/git/ref/heads/{quote(head, safe='/')}")
    tip = (ref.get("object") or {}).get("sha", "")
    if not re.fullmatch(r"[0-9a-f]{40}", tip):
        raise Blocked("Existing proposal branch could not be verified")
    if tip == base:  # Ref created, commit never written.
        _commit_fix(write, p)
        return _open_draft(write, p, "draft_pr_recovered")
    cmp_ = read.request("GET", f"/repos/{name}/compare/{base}...{tip}")
    files = [f.get("filename") for f in cmp_.get("files") or []]
    if cmp_.get("status") != "ahead" or cmp_.get("ahead_by") != 1 or files != [p["path"]]:
        raise Blocked("Existing proposal branch diverged; human review required")
    item = read.request("GET", f"/repos/{name}/contents/{quote(p['path'])}?ref={tip}")
    try:
        current = base64.b64decode(item["content"]).decode("utf-8")
    except (KeyError, TypeError, UnicodeError, ValueError):
        raise Blocked("Existing proposal content could not be verified") from None
    if current != p["fixed"]:
        raise Blocked("Existing proposal branch diverged; human review required")
    return _open_draft(write, p, "draft_pr_recovered")
