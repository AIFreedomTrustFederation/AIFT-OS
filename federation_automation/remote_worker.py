"""Persistent outbound AIFT Federation worker.

The worker polls the existing controller over an authenticated, signed channel,
claims only jobs permitted by its local allowlist, executes the assigned
source_verify operation in an isolated supervised child, and returns a sealed
receipt plus an operation-bound Ed25519 evidence statement. It holds no GitHub
App private key and no controller signing key. The controller remains the
authorization, admission, lease and verification authority.
"""
import argparse
import json
import os
import signal
import sys
import time
from pathlib import Path

from .capabilities import CapabilityError, admit, admit_local
from .core import Blocked, fixture_task_ok, source_verify_ok
from .evidence import Signer, TrustedKeys, canonical, statement
from .receipts import job_receipt
from . import ulp_gate
from .remote_protocol import RemoteError, post_json
from .supervisor import WorkerDeadlineExceeded, WorkerLeaseLost, run_process

DEFAULT_REPOS = ("AIFreedomTrustFederation/AIFT-OS",)
DEFAULT_KINDS = ("source_verify",)


def _normalize_job(job):
    """Return the queue-shaped row the receipt and child expect."""
    payload = job["payload"]
    if not isinstance(payload, str):
        payload = json.dumps(payload, sort_keys=True, separators=(",", ":"))
    return {"id": job["id"], "kind": job["kind"], "payload": payload,
            "attempts": int(job["attempts"])}


class Worker:
    def __init__(self, controller_url, worker_id, key_path, repos=DEFAULT_REPOS,
                 job_kinds=DEFAULT_KINDS, lease_seconds=240, renew_seconds=30,
                 timeout=300, allow_http=False, state_file=None, clock=time.time,
                 interval=30, once=False, capabilities=None,
                 capabilities_observed_at=None, trusted_keys_dir=None):
        self.controller_url = controller_url.rstrip("/")
        self.worker_id = worker_id
        self.key_path = key_path
        self.repos = tuple(repos)
        self.job_kinds = tuple(job_kinds)
        self.lease_seconds = lease_seconds
        self.renew_seconds = renew_seconds
        self.timeout = timeout
        self.allow_http = allow_http
        self.state_file = state_file
        self.clock = clock
        self.interval = max(1, int(interval))
        self.once = bool(once)
        self.capabilities = capabilities
        self.capabilities_observed_at = capabilities_observed_at
        self.trusted = TrustedKeys.from_dir(trusted_keys_dir) if trusted_keys_dir else None
        self.key_id = Signer(key_path).key_id
        self.last_ulps_lease = None
        self.last_lease = None
        self.last_control = None
        self.stop = _Stop()

    def _post(self, path, payload):
        return post_json(self.controller_url, path, payload, self.key_path,
                         timeout=15, allow_http=self.allow_http)

    def enroll(self):
        public_pem = Signer(self.key_path).public_pem.decode()
        payload = {"worker_id": self.worker_id, "public_key": public_pem}
        if self.capabilities is not None:
            payload["capabilities"] = self.capabilities
            if self.capabilities_observed_at is not None:
                payload["capabilities_observed_at"] = self.capabilities_observed_at
        return self._post("/v1/enroll", payload)

    def claim(self):
        payload = {"worker_id": self.worker_id}
        if self.capabilities is not None:
            payload["capabilities"] = self.capabilities
            if self.capabilities_observed_at is not None:
                payload["capabilities_observed_at"] = self.capabilities_observed_at
        return self._post("/v1/claim", payload)

    def renew(self, job_id, attempt, lease_nonce):
        return self._post("/v1/renew", {"worker_id": self.worker_id, "job_id": job_id,
                                       "attempt": attempt, "lease_nonce": lease_nonce})

    def finish(self, job_id, attempt, lease_nonce, receipt, evidence, result,
               verifier_attestation=None):
        body = {
            "worker_id": self.worker_id, "job_id": job_id, "attempt": attempt,
            "lease_nonce": lease_nonce, "receipt": receipt, "evidence": evidence,
            "result": result,
        }
        if verifier_attestation is not None:
            body["verifier_attestation"] = verifier_attestation
        return self._post("/v1/finish", body)

    def _allowed(self, job):
        if job.get("kind") not in self.job_kinds:
            return False
        payload = job.get("payload")
        if not isinstance(payload, dict) or payload.get("repo") not in self.repos:
            return False
        if job.get("kind") == "source_verify":
            try:
                source_verify_ok(payload)
            except Blocked:
                return False
        if job.get("kind") == "fixture_task":
            try:
                fixture_task_ok(payload)
            except Blocked:
                return False
            if self.capabilities is None:
                return False
            try:
                if self.trusted is not None:
                    admit(self.capabilities, payload["requirements"], now=self.clock(),
                          trusted=self.trusted, worker_key_id=self.key_id)
                else:
                    admit_local(self.capabilities, payload["requirements"], now=self.clock())
            except CapabilityError:
                return False
        return True

    def _execute(self, job, claim):
        queue_job = _normalize_job(job)
        attempt = int(job["attempts"]) + 1
        started = self.clock()
        last_renew = [time.monotonic()]
        parent = claim.get("ulps_parent")
        if not isinstance(parent, dict) or not parent.get("id"):
            raise Blocked("engineering lease missing from claim")
        lease = ulp_gate.JobLease.acquire(ulp_gate.get_client(), self.worker_id, job, parent=parent)
        self.last_ulps_lease = lease

        def renew():
            if self.stop.is_set():
                raise WorkerLeaseLost("shutdown")
            renewed = False
            for _ in range(3):
                response, error = self.renew(job["id"], attempt, claim["lease_nonce"])
                if error is None and response.get("status") == "renewed":
                    last_renew[0] = time.monotonic()
                    renewed = True
                    break
                if error is not None and not error.retryable:
                    raise WorkerLeaseLost("lease renewal rejected")
                time.sleep(1)
            if not renewed:
                raise WorkerLeaseLost("lease renewal lost")
            try:
                lease.renew()
            except ulp_gate.LeaseGateError as error:
                raise WorkerLeaseLost("ULP lease lost: " + str(error)) from None
            return True

        lease_view = {
            "holder": self.worker_id,
            "parent": lease.parent,
            "attempt": lease.attempt,
            "fencing": lease.attempt["fencing"],
            "revision": lease.attempt["revision"],
            "scope": lease.attempt["scope"],
        }
        control = {
            "url": self.controller_url, "worker_id": self.worker_id,
            "key_path": self.key_path, "allow_http": self.allow_http,
            "job_id": job["id"], "attempt": attempt,
            "lease_nonce": claim["lease_nonce"],
        }
        self.last_lease = lease_view
        self.last_control = control
        try:
            result = run_process(
                [sys.executable, "-B", "-m", "federation_automation.remote_child"],
                {"job": queue_job, "github_token": claim["github"]["token"],
                 "lease": lease_view, "control": control},
                renew, timeout=self.timeout, heartbeat=self.renew_seconds)
        except (WorkerDeadlineExceeded, WorkerLeaseLost) as error:
            raise Blocked(str(error)) from None
        finally:
            claim["github"]["token"] = ""
        if not isinstance(result, dict) or result.get("ok") is not True:
            raise Blocked("worker process did not complete")
        outcome = result.get("outcome")
        if not isinstance(outcome, dict):
            raise Blocked("worker outcome was not an object")
        return outcome, started, self.clock()

    def _finish(self, job, claim, outcome, started, finished):
        queue_job = _normalize_job(job)
        signer = Signer(self.key_path)
        receipt = job_receipt(queue_job, "done", outcome, None, self.worker_id,
                             claim.get("prev_digest"), started, finished)
        evidence_statement = statement(receipt, queue_job, outcome, signer.key_id)
        evidence_signature = signer.sign(canonical(evidence_statement))
        attestation = None
        public_result = outcome
        if job["kind"] == "fixture_task":
            from . import fixture_verifier
            verifier_info = outcome.get("verifier") if isinstance(outcome, dict) else None
            if not isinstance(verifier_info, dict) or not verifier_info.get("key_path") \
                    or not verifier_info.get("trusted_dir"):
                raise Blocked("fixture task is missing verifier key material")
            if self.last_lease is None or self.last_control is None:
                raise Blocked("fixture task is missing lease/control material")
            attestation = fixture_verifier.make_attestation(
                receipt, {"statement": evidence_statement, "signature": evidence_signature},
                outcome, verifier_info, lease=self.last_lease, control=self.last_control,
                job=queue_job, worker_id=self.worker_id)
            public_result = dict(outcome)
            public_verifier = {key: verifier_info[key] for key in ("key_id", "host_id")
                              if key in verifier_info}
            public_result["verifier"] = public_verifier
        payload = {
            "worker_id": self.worker_id,
            "job_id": job["id"],
            "attempt": int(job["attempts"]) + 1,
            "lease_nonce": claim["lease_nonce"],
            "receipt": receipt,
            "evidence": {"statement": evidence_statement, "signature": evidence_signature},
            "result": public_result,
        }
        if attestation is not None:
            payload["verifier_attestation"] = attestation
        last_error = None
        for attempt in range(5):
            response, error = self.finish(job["id"], payload["attempt"],
                                         claim["lease_nonce"], receipt,
                                         payload["evidence"], public_result,
                                         attestation)
            if error is None:
                return response
            last_error = error
            if not error.retryable:
                break
            time.sleep(min(10, 2 ** attempt))
        raise Blocked("finish rejected: " + (last_error.code if last_error else "unknown"))

    def _write_state(self, job, claim, response):
        if not self.state_file:
            return
        state = {
            "controller_id": response.get("controller_id"),
            "worker_id": self.worker_id,
            "job_id": job["id"],
            "attempt": int(job["attempts"]) + 1,
            "classification": response.get("classification"),
            "receipt_digest": response.get("receipt_digest"),
            "finished_at": time.time(),
        }
        target = Path(self.state_file)
        target.parent.mkdir(parents=True, exist_ok=True, mode=0o700)
        temp = target.with_suffix(target.suffix + ".tmp")
        fd = os.open(temp, os.O_WRONLY | os.O_CREAT | os.O_TRUNC, 0o600)
        try:
            os.write(fd, json.dumps(state, sort_keys=True).encode())
            os.fsync(fd)
        finally:
            os.close(fd)
        os.replace(temp, target)

    def run_once(self):
        enrolled, error = self.enroll()
        if error is not None:
            print(json.dumps({"event": "enroll_failed", "error": error.code,
                              "message": error.message}), flush=True)
            return 2
        while not self.stop.is_set():
            response, error = self.claim()
            if error is not None:
                if not error.retryable:
                    print(json.dumps({"event": "claim_failed", "error": error.code,
                                      "message": error.message}), flush=True)
                    return 2
                self.stop.wait(self._interval())
                continue
            if response.get("status") == "idle":
                if self.once:
                    return 0
                self.stop.wait(self._interval())
                continue
            job = response.get("job") or {}
            if not self._allowed(job):
                print(json.dumps({"event": "job_refused", "job_id": job.get("id"),
                                  "reason": "worker_allowlist"}), flush=True)
                return 2
            # Reset per-attempt references before execution; _execute acquires
            # the current lease, which must survive through _finish.
            self.last_ulps_lease = None
            self.last_lease = None
            self.last_control = None
            try:
                outcome, started, finished = self._execute(job, response)
                finished_response = self._finish(job, response, outcome, started, finished)
                self._write_state(job, response, finished_response)
                print(json.dumps({
                    "event": "job_done", "job_id": job.get("id"),
                    "attempt": int(job.get("attempts", 0)) + 1,
                    "classification": finished_response.get("classification"),
                    "receipt_digest": finished_response.get("receipt_digest"),
                }), flush=True)
            except Blocked as blocked:
                print(json.dumps({"event": "job_failed", "job_id": job.get("id"),
                                  "reason": str(blocked)[:300]}), flush=True)
                if self.once:
                    return 1
            finally:
                lease = self.last_ulps_lease
                if lease is not None:
                    try:
                        lease.release_attempt()
                    except Exception:
                        pass
            if self.once:
                return 0
        return 0

    def _interval(self):
        return self.interval


class _Stop:
    def __init__(self):
        self._event = None

    def is_set(self):
        return self._event is not None and self._event.is_set()

    def wait(self, seconds):
        if self._event is None:
            time.sleep(seconds)
            return
        self._event.wait(seconds)

    def set(self):
        if self._event is None:
            import threading
            self._event = threading.Event()
        self._event.set()


def main(argv=None):
    parser = argparse.ArgumentParser(description=__doc__.split("\n")[0])
    parser.add_argument("--controller-url", default=os.getenv("AIFT_CONTROLLER_URL"))
    parser.add_argument("--worker-id", default=os.getenv("AIFT_WORKER_ID"))
    parser.add_argument("--key", default=os.getenv("AIFT_EVIDENCE_KEY_FILE"))
    parser.add_argument("--repo", action="append", dest="repos",
                        default=None)
    parser.add_argument("--job-kind", action="append", dest="job_kinds", default=None)
    parser.add_argument("--once", action="store_true")
    parser.add_argument("--interval", type=int, default=int(os.getenv("AIFT_REMOTE_POLL_INTERVAL", "30")))
    parser.add_argument("--lease", type=int, default=int(os.getenv("AIFT_REMOTE_LEASE", "240")))
    parser.add_argument("--renew", type=int, default=int(os.getenv("AIFT_REMOTE_RENEW", "30")))
    parser.add_argument("--timeout", type=int, default=int(os.getenv("AIFT_REMOTE_JOB_TIMEOUT", "300")))
    parser.add_argument("--allow-http", action="store_true",
                        help="allow loopback HTTP for a local test only")
    parser.add_argument("--state-file", default=os.getenv("AIFT_WORKER_STATE_FILE"))
    args = parser.parse_args(argv)
    if not args.controller_url or not args.worker_id or not args.key:
        print(json.dumps({"status": "blocked", "reason": "controller URL, worker ID and key are required"}))
        return 2
    repos = tuple(args.repos) if args.repos else DEFAULT_REPOS
    kinds = tuple(args.job_kinds) if args.job_kinds else DEFAULT_KINDS
    worker = Worker(args.controller_url, args.worker_id, args.key, repos=repos,
                    job_kinds=kinds, lease_seconds=args.lease, renew_seconds=args.renew,
                    timeout=args.timeout, allow_http=args.allow_http,
                    state_file=args.state_file, interval=args.interval, once=args.once)

    def stop(_signum, _frame):
        worker.stop.set()

    signal.signal(signal.SIGTERM, stop)
    signal.signal(signal.SIGINT, stop)
    try:
        return worker.run_once()
    except Blocked as error:
        print(json.dumps({"status": "blocked", "reason": str(error)[:300]}), flush=True)
        return 2
    except BrokenPipeError:
        return 1
    except Exception as error:
        print(json.dumps({"status": "error", "error_type": type(error).__name__}), flush=True)
        return 1


if __name__ == "__main__":
    raise SystemExit(main())