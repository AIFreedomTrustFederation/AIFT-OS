"""AIFT ULP-002 native client SDK (Python, stdlib only).

The SDK performs the full native path:

  protected-resource metadata -> authorization-server metadata -> DCR/CIMD
  client -> authorization code + PKCE S256 -> owner approval -> token
  MCP initialize/tools/list/tools/call -> 600s lease -> repository
  prepare/execute/readback -> signed receipt verification -> release

It never embeds credentials and never grants more than the principal's
standing delegation. A lease is mandatory for every protected tool call; the
server enforces that, the SDK makes it the normal pattern.
"""

from __future__ import annotations

import base64
import contextlib
import hashlib
import html
import json
import re
import secrets
import urllib.error
import urllib.parse
import urllib.request
from dataclasses import dataclass
from typing import Any, Callable, Iterable, Mapping, Iterator

__all__ = [
    "AiftError", "ToolError", "PendingAuthorization", "AiftUlpClient",
    "pkce_pair", "discover",
]


class AiftError(Exception):
    """Transport, protocol or authorization failure."""

    def __init__(self, message: str, status: int | None = None, body: Any = None):
        super().__init__(message)
        self.status = status
        self.body = body


class ToolError(AiftError):
    """The MCP tool returned isError=true (authorization or execution failure)."""


def _b64url(data: bytes) -> str:
    return base64.urlsafe_b64encode(data).rstrip(b"=").decode("ascii")


def pkce_pair() -> tuple[str, str]:
    verifier = _b64url(secrets.token_bytes(48))
    challenge = _b64url(hashlib.sha256(verifier.encode("ascii")).digest())
    return verifier, challenge


def discover(base_url: str) -> dict[str, Any]:
    """Discover the protected resource and authorization-server metadata."""
    base = base_url.rstrip("/")
    prm = _get_json(base + "/.well-known/oauth-protected-resource/mcp")
    issuers = prm.get("authorization_servers") or []
    if not issuers:
        raise AiftError("protected-resource metadata has no authorization_servers")
    meta = _get_json(issuers[0].rstrip("/") + "/.well-known/oauth-authorization-server")
    return {"protected_resource": prm, "authorization_server": meta}


@dataclass
class PendingAuthorization:
    request_id: str
    continue_url: str
    redirect_uri: str
    code_verifier: str
    state: str
    authorize_url: str

    def approve_instruction(self, operator_cli: str) -> str:
        return (
            f"Owner approval required (request {self.request_id}).\n"
            f"Run: {operator_cli} monolithic0de oauth approve --request {self.request_id} "
            f"--principal <agent-id> --by <founder-or-steward>\n"
            f"Then call complete(pending)."
        )


def _request(method: str, url: str, body: bytes | None = None, headers: Mapping[str, str] | None = None) -> tuple[int, dict, str]:
    req = urllib.request.Request(url, data=body, method=method, headers=dict(headers or {}))
    try:
        with urllib.request.urlopen(req, timeout=30) as r:
            raw = r.read()
            return r.status, _json_or_none(raw), raw.decode("utf-8", "replace")
    except urllib.error.HTTPError as e:
        raw = e.read()
        return e.code, _json_or_none(raw), raw.decode("utf-8", "replace")


def _json_or_none(raw: bytes) -> Any:
    if not raw:
        return None
    try:
        return json.loads(raw)
    except Exception:
        return None


def _get_json(url: str) -> dict[str, Any]:
    status, body, _ = _request("GET", url)
    if status != 200 or not isinstance(body, dict):
        raise AiftError(f"GET {url} failed: {status} {body}", status, body)
    return body


class AiftUlpClient:
    """Native ULP-002/MCP client for one agent principal."""

    def __init__(
        self,
        base_url: str,
        client_id: str | None = None,
        redirect_uri: str | None = None,
        *,
        http_client: Callable[[str, str, bytes | None, Mapping[str, str] | None], tuple[int, dict, str]] | None = None,
    ):
        self.base_url = base_url.rstrip("/")
        self.resource = self.base_url + "/mcp"
        self.client_id = client_id
        self.redirect_uri = redirect_uri
        self._http = http_client or _request
        self._access_token: str | None = None
        self._refresh_token: str | None = None
        self._issuer: str | None = None

    # -- transport --------------------------------------------------------
    def _json(self, method: str, url: str, body: Mapping[str, Any] | None = None, token: str | None = None) -> dict[str, Any]:
        data = json.dumps(body).encode("utf-8") if body is not None else None
        headers = {"Content-Type": "application/json", "Accept": "application/json, text/event-stream"}
        if token:
            headers["Authorization"] = "Bearer " + token
        status, parsed, raw = self._http(method, url, data, headers)
        if status >= 400:
            raise AiftError(f"{method} {url} failed: {status} {raw}", status, parsed)
        if not isinstance(parsed, dict):
            raise AiftError(f"{method} {url} returned non-JSON: {raw[:200]}", status, parsed)
        return parsed

    # -- discovery / registration -----------------------------------------
    def discovery(self) -> dict[str, Any]:
        return discover(self.base_url)

    def register(self, redirect_uri: str | None = None, client_name: str = "AIFT native agent") -> dict[str, Any]:
        uri = redirect_uri or self.redirect_uri
        if not uri:
            raise AiftError("register() requires redirect_uri (or pass it to the constructor)")
        body = {
            "client_name": client_name,
            "redirect_uris": [uri],
            "token_endpoint_auth_method": "none",
            "grant_types": ["authorization_code", "refresh_token"],
            "response_types": ["code"],
        }
        status, parsed, raw = self._http("POST", self.base_url + "/oauth/register",
                                        json.dumps(body).encode("utf-8"),
                                        {"Content-Type": "application/json", "Accept": "application/json"})
        if status not in (200, 201) or not isinstance(parsed, dict) or not parsed.get("client_id"):
            raise AiftError(f"registration failed: {status} {raw}", status, parsed)
        self.client_id = parsed["client_id"]
        self.redirect_uri = uri
        return parsed

    # -- OAuth 2.1 authorization code + PKCE -------------------------------
    def start_authorization(self, scope: str = "ulp", resource: str | None = None) -> PendingAuthorization:
        if not self.client_id:
            raise AiftError("call register() or pass client_id first")
        if not self.redirect_uri:
            raise AiftError("call register() or pass redirect_uri first")
        verifier, challenge = pkce_pair()
        state = secrets.token_urlsafe(24)
        q = urllib.parse.urlencode({
            "response_type": "code",
            "client_id": self.client_id,
            "redirect_uri": self.redirect_uri,
            "code_challenge": challenge,
            "code_challenge_method": "S256",
            "state": state,
            "scope": scope,
            "resource": resource or self.resource,
        })
        url = self.base_url + "/oauth/authorize?" + q
        status, parsed, body_html = self._http("GET", url)
        if status != 200:
            raise AiftError(f"authorization request rejected: {status} {body_html[:500]}", status, parsed)
        m_cont = re.search(r'id="continue" href="([^"]+)"', body_html)
        m_req = re.search(r'id="request-id">([^<]+)<', body_html)
        if not m_cont or not m_req:
            raise AiftError("consent page does not contain an owner-approval request; is this a loopback/local emulation?", 200, body_html[:500])
        return PendingAuthorization(
            request_id=html.unescape(m_req.group(1)),
            continue_url=html.unescape(m_cont.group(1)),
            redirect_uri=self.redirect_uri,
            code_verifier=verifier,
            state=state,
            authorize_url=url,
        )

    def complete(self, pending: PendingAuthorization) -> str:
        """Follow the owner-approved continue URL and extract the code.

        The redirect is intentionally not followed: the code is in the
        Location header, and the redirect URI may belong to a connector that
        is not running in this process.
        """
        import http.client
        import ssl

        parts = urllib.parse.urlsplit(pending.continue_url)
        if parts.scheme == "https":
            conn = http.client.HTTPSConnection(
                parts.hostname, parts.port or 443, timeout=30,
                context=ssl.create_default_context(),
            )
        else:
            conn = http.client.HTTPConnection(parts.hostname, parts.port or 80, timeout=30)
        try:
            conn.request("GET", parts.path + ("?" + parts.query if parts.query else ""), headers={"Accept": "text/html"})
            resp = conn.getresponse()
            status = resp.status
            location = resp.getheader("Location", "")
            resp.read()
        finally:
            conn.close()
        if status not in (302, 303) or not location:
            raise AiftError(f"owner approval did not redirect (HTTP {status})", status, location[:500])
        qs = urllib.parse.parse_qs(urllib.parse.urlparse(location).query)
        code = qs.get("code", [""])[0]
        if qs.get("state", [""])[0] != pending.state:
            raise AiftError("OAuth state mismatch")
        if not code:
            raise AiftError("approval response has no code")
        return code

    def exchange(self, code: str, pending: PendingAuthorization) -> dict[str, Any]:
        body = {
            "grant_type": "authorization_code",
            "code": code,
            "client_id": self.client_id,
            "redirect_uri": self.redirect_uri,
            "code_verifier": pending.code_verifier,
            "resource": self.resource,
        }
        status, parsed, raw = self._http("POST", self.base_url + "/oauth/token",
                                        urllib.parse.urlencode(body).encode("utf-8"),
                                        {"Content-Type": "application/x-www-form-urlencoded", "Accept": "application/json"})
        if status != 200 or not isinstance(parsed, dict) or not parsed.get("access_token"):
            raise AiftError(f"token exchange failed: {status} {raw}", status, parsed)
        self._access_token = parsed["access_token"]
        self._refresh_token = parsed.get("refresh_token")
        self._issuer = self.base_url
        return parsed

    def authorize(self, scope: str = "ulp", resource: str | None = None,
                  approver: Callable[[PendingAuthorization], None] | None = None) -> dict[str, Any]:
        """Full headless-friendly OAuth flow.

        approver(pending) must perform the owner approval (for example call the
        operator CLI) and return when approved. Without it, the caller approves
        out of band and calls complete()/exchange().
        """
        pending = self.start_authorization(scope=scope, resource=resource)
        if approver is not None:
            approver(pending)
        else:
            print(pending.approve_instruction("aift"))
            raise AiftError("owner approval required; call complete(pending) after approval")
        code = self.complete(pending)
        return self.exchange(code, pending)

    def refresh(self) -> dict[str, Any]:
        if not self._refresh_token:
            raise AiftError("no refresh token")
        body = {
            "grant_type": "refresh_token",
            "refresh_token": self._refresh_token,
            "client_id": self.client_id,
        }
        status, parsed, raw = self._http("POST", self.base_url + "/oauth/token",
                                        urllib.parse.urlencode(body).encode("utf-8"),
                                        {"Content-Type": "application/x-www-form-urlencoded", "Accept": "application/json"})
        if status != 200 or not isinstance(parsed, dict) or not parsed.get("access_token"):
            raise AiftError(f"refresh failed: {status} {raw}", status, parsed)
        self._access_token = parsed["access_token"]
        self._refresh_token = parsed.get("refresh_token", self._refresh_token)
        return parsed

    # -- MCP --------------------------------------------------------------
    def _mcp(self, method: str, params: Mapping[str, Any]) -> dict[str, Any]:
        if not self._access_token:
            raise AiftError("not authenticated; call authorize() or exchange() first")
        body = {"jsonrpc": "2.0", "id": secrets.randbelow(1 << 31), "method": method, "params": params}
        status, parsed, raw = self._http("POST", self.base_url + "/mcp", json.dumps(body).encode("utf-8"),
                                        {"Content-Type": "application/json",
                                         "Accept": "application/json, text/event-stream",
                                         "Authorization": "Bearer " + self._access_token})
        if status == 401:
            raise AiftError("MCP 401: token expired, revoked or wrong audience", 401, raw[:500])
        if status != 200:
            raise AiftError(f"MCP {method} failed: {status} {raw}", status, parsed)
        if "error" in parsed:
            raise AiftError(f"MCP {method} error: {parsed['error']}", status, parsed)
        result = parsed.get("result")
        if not isinstance(result, dict):
            raise AiftError(f"MCP {method} returned no result: {raw[:500]}", status, parsed)
        return result

    def tools(self) -> list[dict[str, Any]]:
        result = self._mcp("tools/list", {})
        return result.get("tools", [])

    def call_tool(self, name: str, arguments: Mapping[str, Any] | None = None) -> dict[str, Any]:
        result = self._mcp("tools/call", {"name": name, "arguments": arguments or {}})
        if result.get("isError"):
            raise ToolError(f"tool {name} failed", 200, result.get("structuredContent"))
        return result.get("structuredContent", {})

    def call_tool_raw(self, name: str, arguments: Mapping[str, Any] | None = None) -> dict[str, Any]:
        """Return the full MCP result, including isError/structuredContent."""
        return self._mcp("tools/call", {"name": name, "arguments": arguments or {}})

    def verify_receipt(self, receipt: Mapping[str, Any]) -> dict[str, Any]:
        return self.call_tool("ulp_receipt_verify", {"receipt": receipt})

    # -- leases -----------------------------------------------------------
    def acquire_lease(self, scope: str, revision: str, operations: Iterable[str],
                      executing: bool = True, parent_lease_id: str | None = None,
                      request_id: str | None = None) -> dict[str, Any]:
        args: dict[str, Any] = {
            "scope": scope, "revision": revision,
            "operations": sorted(set(operations)), "executing": executing,
        }
        if parent_lease_id:
            args["parentLeaseId"] = parent_lease_id
        if request_id:
            args["requestId"] = request_id
        return self.call_tool("ulp_lease_acquire", args)["lease"]

    def renew_lease(self, lease: Mapping[str, Any], executing: bool = True,
                    request_id: str | None = None) -> dict[str, Any]:
        args: dict[str, Any] = {"leaseId": lease["id"], "fencing": int(lease["fencing"]), "executing": executing}
        if request_id:
            args["requestId"] = request_id
        return self.call_tool("ulp_lease_renew", args)["lease"]

    def release_lease(self, lease: Mapping[str, Any], request_id: str | None = None) -> dict[str, Any]:
        args: dict[str, Any] = {"leaseId": lease["id"], "fencing": int(lease["fencing"])}
        if request_id:
            args["requestId"] = request_id
        return self.call_tool("ulp_lease_release", args)["lease"]

    def inspect_lease(self, lease_id: str) -> dict[str, Any]:
        return self.call_tool("ulp_lease_inspect", {"leaseId": lease_id})["lease"]

    def lease_session_begin(self, scope: str, revision: str, operations: Iterable[str],
                            parent_lease_id: str | None = None,
                            request_id: str | None = None) -> dict[str, Any]:
        """Acquire a 600s lease and start automatic renewal/release supervision."""
        args: dict[str, Any] = {
            "scope": scope, "revision": revision,
            "operations": sorted(set(operations)), "executing": True,
        }
        if parent_lease_id:
            args["parentLeaseId"] = parent_lease_id
        if request_id:
            args["requestId"] = request_id
        return self.call_tool("ulp_lease_session_begin", args)

    def lease_session_end(self, session_id: str, reason: str = "work_complete") -> dict[str, Any]:
        return self.call_tool("ulp_lease_session_end", {"sessionId": session_id, "reason": reason})

    def lease_session_status(self, session_id: str) -> dict[str, Any]:
        return self.call_tool("ulp_lease_session_status", {"sessionId": session_id})

    @contextlib.contextmanager
    def lease_session(self, scope: str, revision: str, operations: Iterable[str],
                     parent_lease_id: str | None = None,
                     request_id: str | None = None):
        """Context manager: begin an automatic lease session and always end it.

        Monolithic0de renews the underlying lease after 300s while the session
        is active and releases it (and children) on exit, max lifetime or
        revocation. The caller never needs to schedule renewals.
        """
        begun = self.lease_session_begin(scope, revision, operations,
                                        parent_lease_id=parent_lease_id, request_id=request_id)
        session_id = begun["session"]["id"]
        try:
            yield begun
        finally:
            try:
                self.lease_session_end(session_id, reason="work_complete")
            except AiftError:
                # The lease is already revoked/expired/ended; fail closed.
                pass

    def whoami(self) -> dict[str, Any]:
        return self.call_tool("ulp_whoami", {})

    # -- native repository tools -------------------------------------------
    def prepare_candidate(self, repo: str, base_revision: str, candidate_branch: str,
                          files: Mapping[str, str], message: str, lease: Mapping[str, Any]) -> dict[str, Any]:
        return self.call_tool("ulp_repository_prepare_candidate", {
            "repo": repo, "baseRevision": base_revision, "candidateBranch": candidate_branch,
            "files": dict(files), "message": message,
            "leaseId": lease["id"], "fencing": int(lease["fencing"]), "scope": lease["scope"],
        })

    def execute_candidate(self, repo: str, target_branch: str, base_revision: str,
                          candidate_commit: str, lease: Mapping[str, Any]) -> dict[str, Any]:
        # The remote is the operator-registered one; agents cannot select it.
        args: dict[str, Any] = {
            "repo": repo, "targetBranch": target_branch, "baseRevision": base_revision,
            "candidateCommit": candidate_commit,
            "leaseId": lease["id"], "fencing": int(lease["fencing"]), "scope": lease["scope"],
        }
        return self.call_tool("ulp_repository_execute", args)

    def readback(self, repo: str, target_branch: str, expected_commit: str,
                 base_revision: str, lease: Mapping[str, Any]) -> dict[str, Any]:
        args: dict[str, Any] = {
            "repo": repo, "targetBranch": target_branch, "expectedCommit": expected_commit,
            "baseRevision": base_revision, "leaseId": lease["id"],
            "fencing": int(lease["fencing"]), "scope": lease["scope"],
        }
        return self.call_tool("ulp_repository_readback", args)

    # -- lifecycle ----------------------------------------------------------
    def __enter__(self) -> "AiftUlpClient":
        return self

    def __exit__(self, *exc: Any) -> None:
        return None

    def lease_context(self, scope: str, revision: str, operations: Iterable[str],
                      executing: bool = True) -> "_LeaseContext":
        return _LeaseContext(self, scope, revision, operations, executing)


class _LeaseContext:
    def __init__(self, client: AiftUlpClient, scope: str, revision: str,
                 operations: Iterable[str], executing: bool):
        self.client = client
        self.scope = scope
        self.revision = revision
        self.operations = list(operations)
        self.executing = executing
        self.lease: dict[str, Any] | None = None

    def __enter__(self) -> dict[str, Any]:
        self.lease = self.client.acquire_lease(self.scope, self.revision, self.operations, self.executing)
        return self.lease

    def __exit__(self, exc_type: Any, exc: Any, tb: Any) -> None:
        if self.lease and self.lease.get("state") == "active":
            try:
                self.client.release_lease(self.lease)
            except AiftError:
                pass