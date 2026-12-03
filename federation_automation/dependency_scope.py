"""Read-only dependency scope classification. Never grants merge authority."""
from pathlib import PurePosixPath
import re

ARCHIVES = ("reports/introspection/", "reports/diagnostics/")
MANIFESTS = {"package.json", "package-lock.json", "npm-shrinkwrap.json",
             "pnpm-lock.yaml", "yarn.lock", "go.mod", "go.sum",
             "Cargo.toml", "Cargo.lock", "pyproject.toml", "requirements.txt",
             "uv.lock", "poetry.lock"}
OS_DIRS = {"", "artifacts/aift-os-landing", "artifacts/api-server",
           "artifacts/mockup-sandbox", "lib/api-client-react", "lib/api-spec",
           "lib/api-zod", "lib/db", "scripts"}
SENSITIVE = re.compile(r"auth|identity|trust|credential|crypto|security|governance|policy", re.I)


def classify(repo, files, complete, checks):
    """Classify scope from actual file records, not PR titles or CI alone."""
    if not complete or not isinstance(files, list) or not files:
        return "UNKNOWN_SCOPE"
    paths = []
    for item in files:
        if not isinstance(item, dict) or item.get("status") != "modified":
            return "UNKNOWN_SCOPE"
        path = item.get("filename")
        if (not isinstance(path, str) or not path or path.startswith("/")
                or any(part in ("", ".", "..") for part in path.split("/"))
                or item.get("previous_filename")):
            return "UNKNOWN_SCOPE"
        paths.append(path)
    archived = [p.startswith(ARCHIVES) for p in paths]
    if all(archived):
        return ("STALE_SCOPE" if all(PurePosixPath(p).name in MANIFESTS for p in paths)
                else "UNKNOWN_SCOPE")
    if any(archived):
        return "MIXED_SCOPE_REVIEW"
    if any(SENSITIVE.search(p) for p in paths):
        return "SECURITY_REVIEW_REQUIRED"
    allowed = OS_DIRS if repo == "AIFreedomTrustFederation/AIFT-OS" else {""}
    if any(PurePosixPath(p).name not in MANIFESTS
           or (p.rpartition("/")[0] not in allowed) for p in paths):
        return "UNKNOWN_SCOPE"
    if not checks or any(c.get("status") != "completed" or
                         c.get("conclusion") not in ("success", "neutral", "skipped")
                         for c in checks):
        return "CI_BLOCKED"
    # Passing reported checks is not proof of required checks, patch-only scope,
    # current base, approval, or supply-chain safety. Keep the gate closed.
    return "ACTIVE_REVIEW_REQUIRED"
