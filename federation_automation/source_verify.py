"""Bounded exact-commit root manifest byte verification (no source disclosure)."""
import base64
import hashlib
import re

PATHS = frozenset({"README.md", "Makefile", "go.mod", "go.sum", "package.json",
                   "pnpm-lock.yaml", "pyproject.toml", "requirements.txt",
                   "Cargo.toml", "Cargo.lock"})
MAX_BYTES = 200_000
SHA = re.compile(r"[0-9a-f]{40}\Z")
DIGEST = re.compile(r"[0-9a-f]{64}\Z")
REPO = re.compile(r"AIFreedomTrustFederation/[A-Za-z0-9_.-]{1,100}\Z")


def validate(payload):
    if (not isinstance(payload, dict) or set(payload) != {"repo", "head", "path", "sha256"}
            or not isinstance(payload["repo"], str) or not REPO.fullmatch(payload["repo"])
            or payload["repo"].split("/")[1] in (".", "..")
            or not isinstance(payload["head"], str) or not SHA.fullmatch(payload["head"])
            or not isinstance(payload["path"], str) or payload["path"] not in PATHS
            or not isinstance(payload["sha256"], str) or not DIGEST.fullmatch(payload["sha256"])):
        raise ValueError("Invalid bounded source verification request")
    return payload


def size_ok(value):
    return type(value) is int and 0 <= value <= MAX_BYTES


def verify(api, payload):
    """Resolve commit -> root tree -> regular blob, then compare exact bytes."""
    # Bind the whole read operation to one validated request snapshot.
    p = validate(dict(payload) if isinstance(payload, dict) else payload)
    root = "/repos/" + p["repo"] + "/git/"
    commit = api.request("GET", root + "commits/" + p["head"])
    if not isinstance(commit, dict) or commit.get("sha") != p["head"]:
        raise ValueError("Invalid commit binding")
    tree_ref = commit.get("tree")
    tree_sha = tree_ref.get("sha") if isinstance(tree_ref, dict) else None
    if not isinstance(tree_sha, str) or not SHA.fullmatch(tree_sha):
        raise ValueError("Invalid tree identity")
    tree = api.request("GET", root + "trees/" + tree_sha)
    if (not isinstance(tree, dict) or tree.get("sha") != tree_sha
            or tree.get("truncated") is not False or not isinstance(tree.get("tree"), list)):
        raise ValueError("Incomplete root tree")
    matches = [item for item in tree["tree"] if isinstance(item, dict) and item.get("path") == p["path"]]
    if len(matches) != 1:
        raise ValueError("Source path missing or ambiguous")
    entry = matches[0]
    blob_sha = entry.get("sha")
    if (entry.get("type") != "blob" or entry.get("mode") not in ("100644", "100755")
            or not isinstance(blob_sha, str) or not SHA.fullmatch(blob_sha)
            or not size_ok(entry.get("size"))):
        raise ValueError("Source is not an allowed regular blob")
    blob = api.request("GET", root + "blobs/" + blob_sha)
    if (not isinstance(blob, dict) or blob.get("sha") != blob_sha
            or not size_ok(blob.get("size")) or blob["size"] != entry["size"]
            or blob.get("encoding") != "base64" or not isinstance(blob.get("content"), str)
            or len(blob["content"]) > 300_000):
        raise ValueError("Invalid blob response")
    try:
        data = base64.b64decode(blob["content"].replace("\r", "").replace("\n", ""), validate=True)
    except (ValueError, TypeError):
        raise ValueError("Invalid blob encoding") from None
    git_hash = hashlib.sha1(b"blob " + str(len(data)).encode() + b"\0" + data,
                            usedforsecurity=False).hexdigest()
    if len(data) != entry["size"] or git_hash != blob_sha:
        raise ValueError("Git blob integrity mismatch")
    actual = hashlib.sha256(data).hexdigest()
    return {"outcome": "verified" if actual == p["sha256"] else "digest_mismatch",
            "source_sha": p["head"], "path": p["path"], "blob_sha": blob_sha,
            "size": len(data), "expected_sha256": p["sha256"], "actual_sha256": actual}
