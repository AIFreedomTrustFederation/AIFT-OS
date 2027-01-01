"""AIFT V10 execution receipts: seal, validate, and independently verify.

A receipt is a machine-readable claim about one engineering operation. This
module never trusts the claim: it checks the structure, the seal, the internal
consistency, and, when a GitHub evidence source is supplied, every external
reference (commit range, changed files, CI run attempt, artifact digests,
attestations, coordination comment) against GitHub itself.

Verdicts:
  ACCEPTED  every applicable check passed.
  PENDING   not yet decidable (CI still running, evidence source unreachable,
            or offline mode with external references). Never completion credit.
  REJECTED  missing, malformed, tampered, stale, replayed, fabricated or
            mismatched evidence.

Completion credit is granted only to an ACCEPTED receipt whose classification
is PASS, whose operation kind can complete engineering work, and which claims
completion, and whose signed operation evidence verifies against the key
enrolled for its worker, plus a signature from an enrolled, independent verifier key (V10.1 credit gate).
A proposal, a tool call, or an API read never earns credit.

Standard library only, so it runs on the VPS worker, in GitHub Actions and on
Termux without extra packages.
"""
import argparse
import calendar
import hashlib
import json
import os
import re
import sqlite3
import sys
import time

from .core import ApiError, Blocked, GitHub, REPO

SCHEMA = "aift.execution-receipt/v1"
CLASSIFICATIONS = ("PASS", "FAIL", "BLOCKED", "SKIPPED", "UNAVAILABLE", "NO_ELIGIBLE_WORK")
# SOP-ALOHA-001 distinctions: what kind of thing actually happened.
KINDS = ("proposal", "tool_invocation", "api_read", "command",
         "repo_modification", "test", "artifact", "acceptance")
CREDIT_KINDS = frozenset(("command", "repo_modification", "test", "artifact", "acceptance"))
POLICY_DECISIONS = ("allow", "deny", "approval_required", "approved")
RECOVERY_STATES = ("none", "retried", "recovered", "exhausted", "escalated")
FIELDS = ("schema", "execution_id", "workflow_id", "engine", "provider", "worker",
          "scheduled_window", "started_at", "completed_at", "repository", "source_sha",
          "operation", "exit_code", "tests", "changed_files", "result_sha", "ci",
          "artifacts", "attestations", "coordination", "permission_policy", "recovery",
          "classification", "claims_completion", "prev_digest", "digest")

SHA = re.compile(r"[0-9a-f]{40}\Z")
HEX64 = re.compile(r"[0-9a-f]{64}\Z")
IDENT = re.compile(r"[A-Za-z0-9][A-Za-z0-9:._/@+-]{0,199}\Z")
STAMP = re.compile(r"\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}(?:\.\d{1,6})?Z\Z")
PATH = re.compile(r"[^\x00-\x1f]{1,400}\Z")
SECRET = re.compile(r"gh[pousr]_[A-Za-z0-9]{20,}|github_pat_[A-Za-z0-9_]{20,}|"
                    r"-----BEGIN [A-Z ]*PRIVATE KEY|\bsk-[A-Za-z0-9_-]{20,}|"
                    r"\bxox[abpr]-[A-Za-z0-9-]{10,}|\bAKIA[0-9A-Z]{16}\b")
MAX_BYTES = 262144
CLOCK_SKEW = 120

# Sealed authorization records share this ledger with execution receipts. They
# are not execution receipts: acceptance skips them, receipts.verify dispatches
# them to the authorization module so they still inherit the append-only
# triggers, the per-worker hash chain and replay protection.
DECISION_SCHEMA = "aift.authorization-decision/v1"
REVOCATION_SCHEMA = "aift.authorization-revocation/v1"


class EvidenceUnavailable(Exception):
    """The evidence source could not answer; the receipt is not yet decidable."""


def canonical(receipt):
    body = {k: v for k, v in receipt.items() if k != "digest"}
    return json.dumps(body, sort_keys=True, separators=(",", ":"), ensure_ascii=False).encode()


def seal(receipt):
    """Return a copy with the SHA-256 digest of its canonical form."""
    sealed = dict(receipt)
    sealed["digest"] = hashlib.sha256(canonical(sealed)).hexdigest()
    return sealed


def redact(text):
    return SECRET.sub("[REDACTED]", str(text))


def epoch(stamp):
    whole = stamp.split(".")[0].rstrip("Z")
    frac = float("0." + stamp[:-1].split(".")[1]) if "." in stamp else 0.0
    return calendar.timegm(time.strptime(whole, "%Y-%m-%dT%H:%M:%S")) + frac


def stamp(seconds):
    return time.strftime("%Y-%m-%dT%H:%M:%SZ", time.gmtime(seconds))


def _walk_strings(value):
    if isinstance(value, str):
        yield value
    elif isinstance(value, dict):
        for k, v in value.items():
            yield k
            yield from _walk_strings(v)
    elif isinstance(value, list):
        for v in value:
            yield from _walk_strings(v)


def _int(value, low=0, high=2 ** 53):
    return isinstance(value, int) and not isinstance(value, bool) and low <= value <= high


def structure(r):
    """Schema-level errors. An empty list means well-formed, not true."""
    if not isinstance(r, dict):
        return ["receipt is not an object"]
    errors = []
    missing = [f for f in FIELDS if f not in r]
    extra = sorted(set(r) - set(FIELDS))
    if missing:
        errors.append("missing fields: " + ",".join(missing))
    if extra:
        errors.append("unknown fields: " + ",".join(extra))
    if missing:
        return errors
    if len(canonical(r)) > MAX_BYTES:
        errors.append("receipt too large")
    if any(SECRET.search(s) for s in _walk_strings(r)):
        errors.append("receipt contains credential-like material")
    if r["schema"] != SCHEMA:
        errors.append("unsupported schema version")
    for f in ("execution_id", "workflow_id", "engine", "worker"):
        if not isinstance(r[f], str) or not IDENT.fullmatch(r[f]):
            errors.append(f + " invalid")
    if r["provider"] is not None and not (isinstance(r["provider"], str) and IDENT.fullmatch(r["provider"])):
        errors.append("provider invalid")
    for f in ("started_at", "completed_at"):
        if not isinstance(r[f], str) or not STAMP.fullmatch(r[f]):
            errors.append(f + " must be UTC ISO-8601")
    window = r["scheduled_window"]
    if window is not None and not (isinstance(window, dict) and set(window) == {"start", "end"} and
                                   all(isinstance(window[k], str) and STAMP.fullmatch(window[k])
                                       for k in window)):
        errors.append("scheduled_window invalid")
    if not isinstance(r["repository"], str) or not REPO.fullmatch(r["repository"]):
        errors.append("repository outside the Federation account")
    for f in ("source_sha", "result_sha"):
        if r[f] is not None and not (isinstance(r[f], str) and SHA.fullmatch(r[f])):
            errors.append(f + " must be a full 40-hex commit SHA")
    op = r["operation"]
    if not (isinstance(op, dict) and set(op) == {"kind", "action"} and op.get("kind") in KINDS
            and isinstance(op.get("action"), str) and 0 < len(op["action"]) <= 500):
        errors.append("operation invalid")
    if r["exit_code"] is not None and not _int(r["exit_code"], -255, 255):
        errors.append("exit_code invalid")
    tests = r["tests"]
    if tests is not None:
        if not (isinstance(tests, dict) and set(tests) == {"total", "passed", "failed", "skipped"}
                and all(_int(tests[k]) for k in tests)):
            errors.append("tests invalid")
        elif tests["passed"] + tests["failed"] + tests["skipped"] != tests["total"]:
            errors.append("test counts do not add up")
    files = r["changed_files"]
    if not (isinstance(files, list) and len(files) <= 3000 and
            all(isinstance(p, str) and PATH.fullmatch(p) for p in files) and
            len(set(files)) == len(files)):
        errors.append("changed_files invalid")
    ci = r["ci"]
    if ci is not None and not (isinstance(ci, dict) and set(ci) == {"run_id", "attempt"} and
                               _int(ci["run_id"], 1) and _int(ci["attempt"], 1, 100)):
        errors.append("ci invalid")
    arts = r["artifacts"]
    if not (isinstance(arts, list) and len(arts) <= 100 and all(
            isinstance(a, dict) and set(a) == {"name", "sha256"} and isinstance(a["name"], str)
            and PATH.fullmatch(a["name"]) and isinstance(a["sha256"], str)
            and HEX64.fullmatch(a["sha256"]) for a in arts)):
        errors.append("artifacts invalid")
    atts = r["attestations"]
    if not (isinstance(atts, list) and len(atts) <= 100 and
            all(isinstance(a, str) and HEX64.fullmatch(a) for a in atts)):
        errors.append("attestations must list subject SHA-256 digests")
    co = r["coordination"]
    if co is not None and not (isinstance(co, dict) and set(co) == {"repository", "comment_id"} and
                               isinstance(co["repository"], str) and REPO.fullmatch(co["repository"])
                               and _int(co["comment_id"], 1)):
        errors.append("coordination invalid")
    pol = r["permission_policy"]
    if not (isinstance(pol, dict) and set(pol) == {"decision", "policy"} and
            pol["decision"] in POLICY_DECISIONS and isinstance(pol["policy"], str)
            and IDENT.fullmatch(pol["policy"])):
        errors.append("permission_policy invalid")
    rec = r["recovery"]
    if not (isinstance(rec, dict) and set(rec) == {"state", "attempts"} and
            rec["state"] in RECOVERY_STATES and _int(rec["attempts"], 0, 100)):
        errors.append("recovery invalid")
    if r["classification"] not in CLASSIFICATIONS:
        errors.append("classification invalid")
    if not isinstance(r["claims_completion"], bool):
        errors.append("claims_completion must be boolean")
    for f in ("prev_digest", "digest"):
        if r[f] is not None and not (isinstance(r[f], str) and HEX64.fullmatch(r[f])):
            errors.append(f + " invalid")
    if r["digest"] is None:
        errors.append("receipt is not sealed")
    return errors


def consistency(r, now, max_age):
    """Internal contradictions: a claim that disagrees with itself is rejected."""
    errors = []
    kind, cls = r["operation"]["kind"], r["classification"]
    start, end = epoch(r["started_at"]), epoch(r["completed_at"])
    if end < start:
        errors.append("completed before it started")
    if end > now + CLOCK_SKEW:
        errors.append("completion time is in the future")
    if now - end > max_age:
        errors.append("receipt is stale")
    if r["scheduled_window"]:
        w0, w1 = epoch(r["scheduled_window"]["start"]), epoch(r["scheduled_window"]["end"])
        if w1 < w0 or not w0 - CLOCK_SKEW <= start <= w1 + CLOCK_SKEW:
            errors.append("execution started outside its scheduled window")
    if r["changed_files"] and not r["result_sha"]:
        errors.append("changed files without a resulting commit")
    if (r["result_sha"] or r["ci"] or r["artifacts"]) and not r["source_sha"]:
        errors.append("commit, CI or artifact evidence without an exact source SHA")
    if r["result_sha"] and r["result_sha"] == r["source_sha"]:
        errors.append("resulting commit equals source commit")
    if r["attestations"] and not r["artifacts"]:
        errors.append("attestations without artifacts")
    if r["attestations"] and not set(r["attestations"]) <= {a["sha256"] for a in r["artifacts"]}:
        errors.append("attestation subject is not a listed artifact")
    if r["claims_completion"] and (cls != "PASS" or kind not in CREDIT_KINDS):
        errors.append(f"completion claimed for a {kind} with classification {cls}")
    if r["permission_policy"]["decision"] in ("deny", "approval_required") and cls == "PASS":
        errors.append("PASS for an operation the permission policy did not allow")
    if r["recovery"]["state"] == "exhausted" and cls == "PASS":
        errors.append("PASS with exhausted recovery")
    if cls == "NO_ELIGIBLE_WORK" and (r["changed_files"] or r["result_sha"] or r["artifacts"]
                                      or r["claims_completion"]):
        errors.append("NO_ELIGIBLE_WORK with produced work")
    if cls == "PASS":
        if r["exit_code"] not in (None, 0):
            errors.append("PASS with non-zero exit code")
        if r["tests"] and r["tests"]["failed"]:
            errors.append("PASS with failed tests")
        need = {"command": ("exit_code",), "test": ("exit_code", "tests"),
                "repo_modification": ("source_sha", "result_sha", "changed_files"),
                "artifact": ("source_sha", "ci", "artifacts"),
                "acceptance": ("source_sha", "ci")}.get(kind, ())
        for field in need:
            if r[field] in (None, []):
                errors.append(f"PASS {kind} is missing {field}")
        if kind == "test" and r["tests"] and r["tests"]["total"] == 0:
            errors.append("PASS test run executed zero tests")
    return errors


class GitHubEvidence:
    """Independent evidence from the GitHub REST API (read-only)."""

    def __init__(self, api):
        self.api = api

    def _get(self, path):
        try:
            return self.api.request("GET", path)
        except ApiError as error:
            if error.status == 404:
                return None
            raise EvidenceUnavailable(f"GitHub API status {error.status}") from None
        except Blocked as error:
            raise EvidenceUnavailable(str(error)) from None

    def compare(self, repo, base, head):
        item = self._get(f"/repos/{repo}/compare/{base}...{head}")
        if item is None:
            return None
        files = item.get("files") or []
        return {"status": item.get("status"), "files": [f.get("filename") for f in files],
                "truncated": len(files) >= 300}

    def run_attempt(self, repo, run_id, attempt):
        item = self._get(f"/repos/{repo}/actions/runs/{run_id}/attempts/{attempt}")
        if item is None:
            return None
        return {"repository": (item.get("repository") or {}).get("full_name"),
                "head_sha": item.get("head_sha"), "run_attempt": item.get("run_attempt"),
                "status": item.get("status"), "conclusion": item.get("conclusion")}

    def artifacts(self, repo, run_id):
        item = self._get(f"/repos/{repo}/actions/runs/{run_id}/artifacts?per_page=100")
        if item is None:
            return None
        found = {}
        for a in item.get("artifacts") or []:
            digest = a.get("digest") or ""
            if digest.startswith("sha256:") and not a.get("expired"):
                found.setdefault(a.get("name"), set()).add(digest[7:])
        return found

    def attestation_count(self, repo, sha256):
        item = self._get(f"/repos/{repo}/attestations/sha256:{sha256}")
        return 0 if item is None else len(item.get("attestations") or [])

    def comment_exists(self, repo, comment_id):
        return self._get(f"/repos/{repo}/issues/comments/{comment_id}") is not None


def evidence_checks(r, source):
    """Return (errors, pending). Only evidence the operation produced is required."""
    errors, pending = [], []
    repo = r["repository"]
    if r["result_sha"]:
        cmp_ = source.compare(repo, r["source_sha"], r["result_sha"])
        if cmp_ is None:
            errors.append("resulting commit or source commit not found on GitHub")
        elif cmp_["status"] != "ahead":
            errors.append(f"resulting commit is not a descendant of the source ({cmp_['status']})")
        elif cmp_["truncated"]:
            pending.append("changed-file list exceeds GitHub compare limit")
        elif set(cmp_["files"]) != set(r["changed_files"]):
            errors.append("claimed changed files differ from GitHub")
    if r["ci"]:
        tested = r["result_sha"] or r["source_sha"]
        run = source.run_attempt(repo, r["ci"]["run_id"], r["ci"]["attempt"])
        if run is None:
            errors.append("CI run attempt not found")
        else:
            if run["repository"] != repo:
                errors.append("CI run belongs to a different repository")
            if run["head_sha"] != tested:
                errors.append("CI run tested a different commit")
            if run["run_attempt"] != r["ci"]["attempt"]:
                errors.append("CI run attempt mismatch")
            if run["status"] != "completed":
                pending.append("CI run still " + str(run["status"]))
            elif r["classification"] == "PASS" and run["conclusion"] != "success":
                errors.append("PASS but CI concluded " + str(run["conclusion"]))
        if r["artifacts"] and run is not None:
            found = source.artifacts(repo, r["ci"]["run_id"])
            for art in r["artifacts"]:
                if art["sha256"] not in (found or {}).get(art["name"], set()):
                    errors.append("artifact digest not reported by GitHub: " + art["name"])
    elif r["artifacts"]:
        errors.append("artifacts without the CI run that produced them")
    for digest in r["attestations"]:
        if source.attestation_count(repo, digest) < 1:
            errors.append("no attestation found for " + digest[:12])
    if r["coordination"] and not source.comment_exists(r["coordination"]["repository"],
                                                       r["coordination"]["comment_id"]):
        errors.append("coordination comment not found")
    return errors, pending


def external_refs(r):
    return bool(r["result_sha"] or r["ci"] or r["artifacts"] or r["attestations"] or r["coordination"])


class Ledger:
    """Append-only, hash-chained record of verified receipts; survives restarts."""

    def __init__(self, path, clock=time.time, *, connection=None, check_same_thread=True):
        self.clock = clock
        if connection is not None:
            if not connection.in_transaction:
                raise ValueError("Receipt transaction must already be active")
            self.db = connection
            return
        self.db = sqlite3.connect(path, timeout=30, check_same_thread=check_same_thread)
        self.db.execute("PRAGMA journal_mode=WAL")
        self.db.executescript("""
          CREATE TABLE IF NOT EXISTS receipts(
            execution_id TEXT PRIMARY KEY, digest TEXT NOT NULL UNIQUE, worker TEXT NOT NULL,
            prev_digest TEXT, verdict TEXT NOT NULL, credit INTEGER NOT NULL,
            classification TEXT NOT NULL, recorded REAL NOT NULL, body TEXT NOT NULL);
          CREATE TRIGGER IF NOT EXISTS receipts_append_only BEFORE UPDATE ON receipts
            BEGIN SELECT RAISE(ABORT, 'receipt ledger is append-only'); END;
          CREATE TRIGGER IF NOT EXISTS receipts_no_delete BEFORE DELETE ON receipts
            BEGIN SELECT RAISE(ABORT, 'receipt ledger is append-only'); END;
        """)

    def head(self, worker):
        row = self.db.execute("SELECT digest FROM receipts WHERE worker=? ORDER BY rowid DESC LIMIT 1",
                              (worker,)).fetchone()
        return row[0] if row else None

    def replay_errors(self, r):
        errors = []
        if self.db.execute("SELECT 1 FROM receipts WHERE digest=?", (r["digest"],)).fetchone():
            errors.append("receipt replayed")
        elif self.db.execute("SELECT 1 FROM receipts WHERE execution_id=?",
                             (r["execution_id"],)).fetchone():
            errors.append("execution_id already recorded with different content")
        if r["prev_digest"] != self.head(r["worker"]):
            errors.append("receipt does not extend this worker's ledger chain")
        return errors

    def record_in_transaction(self, r, verdict):
        """Append without committing the caller's job-state transaction."""
        if not self.db.in_transaction:
            raise ValueError("Receipt transaction must already be active")
        self.db.execute("INSERT INTO receipts VALUES(?,?,?,?,?,?,?,?,?)",
                        (r["execution_id"], r["digest"], r["worker"], r["prev_digest"],
                         verdict["verdict"], int(verdict["credit"]), r["classification"],
                         self.clock(), json.dumps(r, sort_keys=True)))

    def record(self, r, verdict):
        with self.db:
            self.db.execute("BEGIN IMMEDIATE")
            if self.replay_errors(r):
                raise ValueError("Receipt replay or chain conflict")
            self.record_in_transaction(r, verdict)

    def verify_chain(self):
        """Recompute every stored digest and every per-worker link."""
        heads = {}
        for worker, prev, digest, body in self.db.execute(
                "SELECT worker,prev_digest,digest,body FROM receipts ORDER BY rowid"):
            r = json.loads(body)
            if seal(r)["digest"] != digest or prev != heads.get(worker):
                return False
            heads[worker] = digest
        return True

    def contains(self, digest):
        return self.db.execute("SELECT 1 FROM receipts WHERE digest=? LIMIT 1",
                              (digest,)).fetchone() is not None

    def authorization_records(self):
        """Sealed authorization/revocation records in this ledger, oldest first.

        These live in the same append-only table as execution receipts; this
        reader only exposes them so the gate can enforce replay and revocation
        without a second store.
        """
        from .authorization import DECISION_SCHEMA, REVOCATION_SCHEMA
        out = []
        for (body,) in self.db.execute("SELECT body FROM receipts ORDER BY rowid"):
            try:
                record = json.loads(body)
            except ValueError:
                continue
            if isinstance(record, dict) and record.get("schema") in (DECISION_SCHEMA, REVOCATION_SCHEMA):
                out.append(record)
        return out


def verify(receipt, source=None, ledger=None, now=None, max_age=72 * 3600, record=True,
           evidence=None, trusted=None, verifier_id=None, verifier_attestation=None):
    """Validate one receipt. `source=None` means offline: external refs stay PENDING.

    A completion claim earns credit only with a signed, operation-bound evidence
    envelope that verifies against a key enrolled for the producing worker,
    countersigned by an enrolled verifier key of a different host, bound to the
    receipt digest, operation, exact SHA and outcome (a bare verifier id earns nothing).
    """
    now = time.time() if now is None else now
    out = {"verdict": "REJECTED", "credit": False, "errors": [], "pending": []}
    if isinstance(receipt, dict) and receipt.get("schema") in (DECISION_SCHEMA, REVOCATION_SCHEMA):
        # Sealed authorization records: same ledger, same chain, separate rules.
        from . import authorization
        if receipt["schema"] == DECISION_SCHEMA:
            return authorization.verify_decision(receipt, ledger=ledger, now=now)
        return authorization.verify_revocation(receipt, ledger=ledger, now=now)
    out["errors"] = structure(receipt)
    if out["errors"]:
        return out
    out["execution_id"] = receipt["execution_id"]
    out["classification"] = receipt["classification"]
    if seal(receipt)["digest"] != receipt["digest"]:
        out["errors"].append("digest mismatch: receipt was altered after sealing")
        return out
    out["errors"] = consistency(receipt, now, max_age)
    if ledger is not None:
        out["errors"] += ledger.replay_errors(receipt)
    if out["errors"]:
        return out
    if source is None:
        if external_refs(receipt):
            out["pending"].append("offline: external evidence not independently checked")
    else:
        try:
            errors, pending = evidence_checks(receipt, source)
        except EvidenceUnavailable as error:
            errors, pending = [], ["evidence source unavailable: " + redact(error)]
        out["errors"], out["pending"] = errors, pending
        if errors:
            return out
    # V10.1 credit gate (replaces the #166 hard block): a green GitHub run alone
    # cannot prove the claimed command or test counts; signed evidence can.
    if receipt["claims_completion"]:
        from .evidence import credit_errors
        reasons = []
        # GPT Release finding 7334268451: a self-asserted offline PASS, a green run
        # on another commit, or an existence-only attestation must never earn credit.
        if source is None:
            reasons.append("offline: credit requires independently checked GitHub evidence")
        if not receipt["ci"]:
            reasons.append("credit requires a CI run attempt on the exact SHA")
        if receipt["attestations"]:
            reasons.append("attestations are existence-checked only, not credit evidence")
        reasons += credit_errors(receipt, evidence, trusted, verifier_id, verifier_attestation)
        if reasons:
            out["pending"].append("completion credit requires independently verified signed "
                                  "operation evidence: " + "; ".join(reasons))
    if out["pending"]:
        out["verdict"] = "PENDING"
        return out
    out["verdict"] = "ACCEPTED"
    out["credit"] = (receipt["classification"] == "PASS" and receipt["claims_completion"]
                     and receipt["operation"]["kind"] in CREDIT_KINDS)
    if ledger is not None and record:
        ledger.record(receipt, out)
    return out


def job_receipt(job, state, outcome, error, worker, prev_digest, started, finished,
                engine="federation-automation-worker"):
    """Receipt for a finished worker job. Worker jobs never claim completion credit."""
    payload = json.loads(job["payload"])
    head = payload.get("head")
    attempt = int(job["attempts"]) + 1  # Queue.claim returns the row before incrementing
    provider = "deterministic"
    if job["kind"] == "audit":
        kind, action = "api_read", "GET pulls + check-runs (read-only audit)"
        if isinstance(outcome, dict) and "dependabot" in outcome:
            action = "GET pulls + check-runs + Dependabot alerts (read-only audit)"
    elif job["kind"] == "source_verify":
        kind, action = "api_read", "GET commit/tree/blob; compare SHA-256"
    elif job["kind"] == "inference":
        provider = str(payload.get("provider", "aetherion-local"))
        executed = isinstance(outcome, dict) and outcome.get("executed") is True
        # A dispatched engine handoff is a proposal; local inference is a tool call.
        kind = "proposal" if provider.startswith("engine:") else "tool_invocation"
        action = {"aetherion-local": "local Aetherion chat completion",
                  "openai": "OpenAI API chat completion (explicit opt-in)",
                  "anthropic": "Anthropic API message (explicit opt-in)"}.get(
                      provider, "engine handoff dispatch (not executed)")
        if error is None and kind == "tool_invocation" and not executed:
            error = Blocked("Local inference did not report execution")
    elif job["kind"] == "fixture_task":
        kind, action = "repo_modification", "lease-mediated fixture change and independent verification"
    else:
        kind, action = "proposal", "doc_format draft PR"
    if error is not None:
        unavailable = ((isinstance(error, ApiError) and error.status >= 500) or
                       (isinstance(error, Blocked) and "network" in str(error).lower()))
        cls = "UNAVAILABLE" if unavailable else ("BLOCKED" if isinstance(error, Blocked) else "FAIL")
    elif job["kind"] == "fixture_task":
        if (isinstance(outcome, dict) and outcome.get("outcome") == "verified" and
                outcome.get("result_sha") and outcome.get("changed_files")):
            cls = "PASS"
        else:
            cls = "FAIL"
    elif job["kind"] == "source_verify" and (
            not isinstance(outcome, dict) or outcome.get("outcome") != "verified" or
            outcome.get("actual_sha256") != payload.get("sha256") or
            outcome.get("source_sha") != head or outcome.get("path") != payload.get("path")):
        cls = "FAIL"
    elif isinstance(outcome, dict) and outcome.get("outcome") in ("no_change", "already_proposed"):
        cls = "NO_ELIGIBLE_WORK"
    else:
        cls = "PASS"
    changed_files = []
    result_sha = None
    tests = None
    artifacts = []
    attestations = []
    exit_code = None
    if job["kind"] == "fixture_task" and isinstance(outcome, dict):
        changed_files = list(outcome.get("changed_files") or [])
        result_sha = outcome.get("result_sha")
        tests = outcome.get("tests")
        artifacts = [dict(item) for item in (outcome.get("artifacts") or [])
                     if isinstance(item, dict) and isinstance(item.get("name"), str)
                     and isinstance(item.get("sha256"), str)]
        attestations = []
        exit_code = 0 if cls == "PASS" else 1
    recovery = {"state": "exhausted" if state == "dead" else
                ("retried" if state == "retry" else ("recovered" if attempt > 1 else "none")),
                "attempts": min(100, attempt)}
    if recovery["state"] == "exhausted" and cls == "PASS":
        cls = "FAIL"
    receipt = {
        "schema": SCHEMA, "execution_id": f"{job['id']}:attempt-{attempt}"[-200:].lstrip(":/.@+-"),
        "workflow_id": "worker:" + job["kind"], "engine": engine, "provider": provider,
        "worker": worker, "scheduled_window": None, "started_at": stamp(started),
        "completed_at": stamp(max(started, finished)), "repository": payload["repo"],
        "source_sha": head if isinstance(head, str) and SHA.fullmatch(head) else None,
        "operation": {"kind": kind, "action": action}, "exit_code": exit_code,
        "tests": tests, "changed_files": changed_files, "result_sha": result_sha,
        "ci": None, "artifacts": artifacts, "attestations": attestations,
        "coordination": None,
        "permission_policy": {"decision": "allow",
                              "policy": "federation-automation/" + job["kind"]},
        "recovery": recovery, "classification": cls, "claims_completion": False,
        "prev_digest": prev_digest, "digest": None}
    return seal(receipt)

def main(argv=None):
    parser = argparse.ArgumentParser(description="Verify AIFT execution receipts.")
    parser.add_argument("receipt", help="receipt JSON file ('-' for stdin)")
    parser.add_argument("--ledger", help="SQLite ledger for replay protection and recording")
    parser.add_argument("--max-age-hours", type=float, default=72)
    parser.add_argument("--evidence", help="signed operation evidence envelope JSON")
    parser.add_argument("--trusted-keys-dir", help="enrolled public keys (<host-id>.pem)")
    parser.add_argument("--verifier-id", help="optional claimed verifier host id; must equal the enrolled host of the attestation key")
    parser.add_argument("--verifier-attestation", help="signed verifier attestation envelope JSON")
    parser.add_argument("--github-token-env", metavar="VAR",
                        help="read a read-only GitHub token (e.g. Actions GITHUB_TOKEN) from VAR; "
                             "omit for offline structural verification")
    args = parser.parse_args(argv)
    if args.receipt == "-":
        raw = sys.stdin.read(MAX_BYTES + 1)
    else:
        with open(args.receipt, encoding="utf-8") as handle:
            raw = handle.read(MAX_BYTES + 1)
    try:
        receipt = json.loads(raw)
    except ValueError:
        receipt = None
    source = None
    if args.github_token_env:
        token = os.getenv(args.github_token_env, "")
        if not token:
            print(json.dumps({"verdict": "PENDING", "credit": False,
                              "errors": [], "pending": ["token variable empty"]}))
            return 3
        source = GitHubEvidence(GitHub(token))
    ledger = Ledger(args.ledger) if args.ledger else None
    envelope = trusted = attestation = None
    if args.verifier_attestation:
        with open(args.verifier_attestation, encoding="utf-8") as handle:
            attestation = json.loads(handle.read(MAX_BYTES))
    if args.evidence:
        with open(args.evidence, encoding="utf-8") as handle:
            envelope = json.loads(handle.read(MAX_BYTES))
    if args.trusted_keys_dir:
        from .evidence import TrustedKeys
        trusted = TrustedKeys.from_dir(args.trusted_keys_dir)
    result = verify(receipt, source, ledger, max_age=args.max_age_hours * 3600,
                    evidence=envelope, trusted=trusted, verifier_id=args.verifier_id, verifier_attestation=attestation)
    print(json.dumps(result, sort_keys=True))
    return {"ACCEPTED": 0, "PENDING": 3}.get(result["verdict"], 1)


if __name__ == "__main__":
    raise SystemExit(main())
