"""Canonical, signed requests for the authenticated remote worker protocol.

Every controller request is an Ed25519 signature over the exact method, path,
timestamp, nonce and raw body. The controller verifies the signature against
the operator-enrolled public key for the claimed worker id, rejects stale
timestamps and replays a nonce, and never accepts an unauthenticated claim,
lease renewal or completion. The private key never enters controller logs or
the job payload.
"""
import hashlib
from http.client import HTTPException
import json
import os
import re
import time
from urllib.error import HTTPError, URLError
from urllib.parse import urlsplit
from urllib.request import HTTPRedirectHandler, Request, build_opener

from .core import Blocked
from .evidence import Signer, TrustedKeys, canonical, key_id

SCHEMA = "aift.remote-request/v1"
MAX_SKEW = 300
NONCE_TTL = 900
NONCE = re.compile(r"[0-9a-f]{64}\Z")
MAX_RESPONSE_BYTES = 1024 * 1024
MAX_ERROR_BYTES = 65536


class _NoRedirect(HTTPRedirectHandler):
    def redirect_request(self, req, fp, code, msg, headers, newurl):
        raise RemoteError(int(code), "redirect_not_allowed",
                          "controller redirects are not permitted")


class RemoteError(Exception):
    def __init__(self, status, code, message=""):
        super().__init__(str(message or code))
        self.status = int(status or 0)
        self.code = str(code or "error")
        self.message = str(message or self.code)

    @property
    def retryable(self):
        return self.status == 0 or self.status in (408, 429) or self.status >= 500


def canonical_request(method, path, timestamp, nonce, body):
    body_hash = hashlib.sha256(body).hexdigest() if body is not None else ""
    return json.dumps({
        "method": method.upper(),
        "path": path,
        "timestamp": int(timestamp),
        "nonce": nonce,
        "body_sha256": body_hash,
    }, sort_keys=True, separators=(",", ":"), ensure_ascii=False).encode()


def make_signature(key_path, method, path, timestamp, nonce, body):
    return Signer(key_path).sign(canonical_request(method, path, timestamp, nonce, body))


def verify_signature(public_pem, method, path, timestamp, nonce, body, signature):
    """Return (ok, reason). The caller owns the trusted key selection."""
    if isinstance(timestamp, bool) or not isinstance(timestamp, int):
        return False, "invalid timestamp"
    if abs(int(time.time()) - timestamp) > MAX_SKEW:
        return False, "request timestamp outside allowed skew"
    if not isinstance(nonce, str) or not NONCE.fullmatch(nonce):
        return False, "invalid nonce"
    if not isinstance(signature, str):
        return False, "invalid signature"
    try:
        trusted = TrustedKeys([public_pem])
        if not trusted.verify(canonical_request(method, path, timestamp, nonce, body),
                              signature, key_id(public_pem)):
            return False, "signature verification failed"
    except Blocked as error:
        return False, str(error)
    return True, ""


def _check_transport(base_url, allow_http):
    parts = urlsplit(base_url)
    if parts.scheme not in ("http", "https") or not parts.hostname:
        raise ValueError("AIFT_CONTROLLER_URL must be an http(s) URL")
    if parts.scheme == "http":
        loopback = parts.hostname in ("127.0.0.1", "::1", "localhost")
        if not (allow_http and loopback):
            raise ValueError("Remote worker controller URL must use HTTPS unless explicitly "
                             "allowed on loopback for a local test")


def post_json(base_url, path, payload, key_path, timeout=15, allow_http=False):
    """POST a signed JSON request and decode the JSON response."""
    _check_transport(base_url, allow_http)
    body = json.dumps(payload, sort_keys=True, separators=(",", ":"), ensure_ascii=False).encode()
    timestamp = int(time.time())
    nonce = hashlib.sha256(os.urandom(32)).hexdigest()
    headers = {
        "Content-Type": "application/json",
        "X-AIFT-Timestamp": str(timestamp),
        "X-AIFT-Nonce": nonce,
        "X-AIFT-Signature": make_signature(key_path, "POST", path, timestamp, nonce, body),
        "Accept": "application/json",
    }
    request = Request(base_url.rstrip("/") + path, data=body, headers=headers, method="POST")
    opener = build_opener(_NoRedirect)
    try:
        with opener.open(request, timeout=timeout) as response:
            declared = response.headers.get("Content-Length")
            if declared is not None:
                try:
                    declared_bytes = int(declared)
                except ValueError:
                    raise RemoteError(400, "invalid_content_length",
                                      "controller returned an invalid Content-Length")
                if declared_bytes < 0:
                    raise RemoteError(400, "invalid_content_length",
                                      "controller returned an invalid Content-Length")
                if declared_bytes > MAX_RESPONSE_BYTES:
                    raise RemoteError(413, "response_too_large",
                                      "controller response exceeds the size limit")
            raw = response.read(MAX_RESPONSE_BYTES + 1)
            if len(raw) > MAX_RESPONSE_BYTES:
                raise RemoteError(413, "response_too_large",
                                  "controller response exceeds the size limit")
    except RemoteError as error:
        return None, error
    except HTTPError as error:
        fallback = {"error": "http_error", "message": "controller returned HTTP %d" % error.code}
        try:
            with error:
                raw = error.read(MAX_ERROR_BYTES + 1)
            data = json.loads(raw) if len(raw) <= MAX_ERROR_BYTES else fallback
        except (ValueError, UnicodeError, RecursionError, OSError, HTTPException):
            data = fallback
        if (not isinstance(data, dict) or not isinstance(data.get("error"), str)
                or not isinstance(data.get("message", ""), str)):
            data = fallback
        return None, RemoteError(error.code, data.get("error", "http_error"),
                                data.get("message", ""))
    except (URLError, TimeoutError, OSError, HTTPException) as error:
        return None, RemoteError(0, "network", str(getattr(error, "reason", error)))
    try:
        data = json.loads(raw)
        if not isinstance(data, dict):
            raise ValueError("controller response must be an object")
        return data, None
    except (ValueError, UnicodeError, RecursionError):
        return None, RemoteError(0, "invalid_response", "controller returned invalid JSON")


def parse_enrollment(payload):
    """Validate the small enrollment body before signature checks."""
    if not isinstance(payload, dict):
        raise ValueError("enrollment body must be an object")
    allowed = {"worker_id", "public_key", "capabilities", "capabilities_observed_at"}
    if not set(payload) <= allowed:
        raise ValueError("invalid enrollment fields")
    if "capabilities" in payload and not isinstance(payload["capabilities"], dict):
        raise ValueError("capabilities must be an object")
    if "capabilities_observed_at" in payload and not isinstance(
            payload["capabilities_observed_at"], (int, float, str)):
        raise ValueError("capabilities_observed_at must be a timestamp")
    worker_id = payload["worker_id"]
    if not isinstance(worker_id, str) or not re.fullmatch(
            r"[A-Za-z0-9][A-Za-z0-9._-]{0,119}", worker_id):
        raise ValueError("invalid worker id")
    if not isinstance(payload["public_key"], str) or not payload["public_key"].startswith(
            "-----BEGIN PUBLIC KEY-----"):
        raise ValueError("invalid public key")
    return worker_id