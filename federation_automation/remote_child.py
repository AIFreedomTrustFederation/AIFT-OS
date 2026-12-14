"""Child process for one outbound remote job.

The child receives the claimed job and a controller-minted, repository-scoped
read-only installation token on stdin. It executes only the existing
allow-listed operation and prints a single JSON result. It never receives the
controller's signing key and never prints the token.
"""
import json
import sys

from .core import ApiError, Blocked, GitHub, READ, work


class TokenAuth:
    """Bind a controller-minted token to exactly one repository and read scope."""

    def __init__(self, token, repo):
        self._github = GitHub(token)
        self._repo = repo

    def token(self, repo, permissions):
        if repo != self._repo:
            raise Blocked("Token repository mismatch")
        if permissions != READ:
            raise Blocked("Token scope mismatch")
        return self._github


def main():
    try:
        payload = json.load(sys.stdin)
        job = payload["job"]
        token = payload["github_token"]
        raw_payload = job["payload"]
        if isinstance(raw_payload, str):
            repo = json.loads(raw_payload).get("repo")
        else:
            repo = raw_payload.get("repo")
        if not isinstance(repo, str):
            raise Blocked("job payload has no repository")
        if job.get("kind") == "fixture_task":
            from .fixture_executor import run_fixture_task
            outcome = run_fixture_task(job, payload.get("lease"), payload.get("control"))
        else:
            outcome = work(job, TokenAuth(token, repo), set())
    except (Blocked, ApiError) as error:
        # A deterministic operation failure is still a completed attempt; the
        # controller records it as FAIL (never credit) after checking the lease.
        result = {"outcome": "blocked", "error_type": type(error).__name__,
                  "http_status": getattr(error, "status", None)}
        sys.stdout.write(json.dumps({"ok": True, "outcome": result}, separators=(",", ":")))
        return 0
    except Exception:
        sys.stdout.write(json.dumps({"ok": False, "error": "failed"}))
        return 1
    sys.stdout.write(json.dumps({"ok": True, "outcome": outcome}, separators=(",", ":")))
    return 0


if __name__ == "__main__":
    raise SystemExit(main())