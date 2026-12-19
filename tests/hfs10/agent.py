#!/usr/bin/env python3
"""External-agent process for the HFS-10 end-to-end acceptance.

Runs as a separate process from the ULP-002 server. It registers a DCR MCP
client, performs the real authorization-code + PKCE flow, pauses for the
owner approval command, then starts a Monolithic0de lease session (automatic
600s lease, renewal after 300s, release on exit) and runs the native
repository prepare -> conditional execute -> readback path. It prints one JSON
result object on stdout and never prints tokens.
"""

from __future__ import annotations

import argparse
import json
import os
import subprocess
import sys
import time
from datetime import datetime
from typing import Any

from aift_ulp import AiftUlpClient, AiftError


def log(event: str, **fields: Any) -> None:
    print(json.dumps({"event": event, "ts": time.strftime("%Y-%m-%dT%H:%M:%SZ", time.gmtime()), **fields},
                     sort_keys=True), flush=True)


def _write_token_file(path: str, tokens: dict[str, Any]) -> None:
    tmp = path + ".tmp"
    fd = os.open(tmp, os.O_WRONLY | os.O_CREAT | os.O_TRUNC, 0o600)
    with os.fdopen(fd, "w", encoding="utf-8") as f:
        json.dump(tokens, f, indent=2, sort_keys=True)
        f.write("\n")
    os.replace(tmp, path)


def main() -> int:
    p = argparse.ArgumentParser()
    p.add_argument("--base", required=True)
    p.add_argument("--principal", required=True)
    p.add_argument("--repo", required=True)
    p.add_argument("--branch", default="main")
    p.add_argument("--base-revision", required=True)
    p.add_argument("--approve-cmd", default="",
                   help="format string with {request} and {principal}; run by the agent process (skip with --token-file)")
    p.add_argument("--token-file", default="",
                   help="pre-obtained OAuth token JSON (access/refresh, 0600); skip the browser/OAuth flow")
    p.add_argument("--client-id", default="")
    p.add_argument("--redirect-uri", default="http://127.0.0.1:9/callback")
    p.add_argument("--out", default="")
    p.add_argument("--rotate-wait", type=int, default=0,
                   help="seconds to wait after lease acquisition so the supervisor rotates the lease; the client then uses the rotated lease")
    args = p.parse_args()

    result: dict[str, Any] = {"principal": args.principal, "repo": args.repo}

    def write_result() -> None:
        print(json.dumps(result, indent=2, sort_keys=True), flush=True)
        if args.out:
            tmp = args.out + ".tmp"
            with open(tmp, "w", encoding="utf-8") as f:
                json.dump(result, f, indent=2, sort_keys=True)
                f.write("\n")
            os.replace(tmp, args.out)

    client = AiftUlpClient(args.base)
    try:
        if args.token_file:
            with open(args.token_file, encoding="utf-8") as f:
                tokens = json.load(f)
            if args.client_id:
                client.client_id = args.client_id
                client.redirect_uri = args.redirect_uri
            client._access_token = tokens["access_token"]  # noqa: SLF001 - pre-obtained OAuth token
            client._refresh_token = tokens.get("refresh_token")  # noqa: SLF001 - pre-obtained OAuth token
            result["token"] = {"source": "pre-obtained", "expires_in": tokens.get("expires_in"),
                               "has_refresh": bool(tokens.get("refresh_token"))}
        else:
            if args.client_id:
                client.client_id = args.client_id
                client.redirect_uri = args.redirect_uri
            else:
                reg = client.register(args.redirect_uri, client_name=f"HFS-10 external agent ({args.principal})")
                result["client_id"] = reg["client_id"]

            pending = client.start_authorization(scope="ulp", resource=args.base + "/mcp")
            log("pending_owner_approval", request_id=pending.request_id)
            approved = subprocess.run(
                args.approve_cmd.format(request=pending.request_id, principal=args.principal),
                shell=True, capture_output=True, text=True,
            )
            if approved.returncode != 0:
                print(approved.stdout, file=sys.stderr)
                print(approved.stderr, file=sys.stderr)
                return 3
            log("owner_approved", request_id=pending.request_id)
            code = client.complete(pending)
            tokens = client.exchange(code, pending)
            result["token"] = {"expires_in": tokens.get("expires_in"), "has_refresh": bool(tokens.get("refresh_token"))}

        initialized = client._mcp("initialize", {  # noqa: SLF001 - MCP session bootstrap
            "protocolVersion": "2025-06-18",
            "capabilities": {},
            "clientInfo": {"name": "hfs10-external-agent", "version": "1.0.0"},
        })
        result["server"] = {"name": initialized.get("serverInfo", {}).get("name"),
                            "version": initialized.get("serverInfo", {}).get("version")}
        result["whoami"] = client.call_tool("ulp_whoami", {})

        ops = ["repository_prepare_candidate", "repository_execute", "repository_readback",
               "evidence-publish", "test"]
        begun = client.lease_session_begin(f"repo:{args.repo}", args.base_revision, ops)
        lease = begun["lease"]
        result["session"] = begun["session"]

        if args.rotate_wait:
            time.sleep(args.rotate_wait)
            try:
                status = client.lease_session_status(begun["session"]["id"])
            except AttributeError:
                status = client.call_tool("ulp_lease_session_status", {"sessionId": begun["session"]["id"]})
            current = status["lease"]
            result["leaseAfterRotation"] = {
                "id": current["id"],
                "fencing": current["fencing"],
                "renewals": status["session"].get("renewals"),
                "previousLeaseID": lease["id"],
                "previousFencing": lease["fencing"],
            }
            lease = current
            if args.token_file:
                refreshed = client.refresh()
                _write_token_file(args.token_file, refreshed)
                result["tokenRefresh"] = {"expires_in": refreshed.get("expires_in"),
                                         "has_refresh": bool(refreshed.get("refresh_token"))}

        def ts(value: str) -> datetime:
            return datetime.fromisoformat(value.replace("Z", "+00:00"))

        result["lease"] = {"id": lease["id"], "fencing": lease["fencing"], "scope": lease["scope"],
                           "revision": lease["revision"], "expiresAt": lease.get("expiresAt"),
                           "ttlSeconds": int((ts(lease["expiresAt"]) - ts(lease["issuedAt"])).total_seconds())}
        try:
            prepared = client.prepare_candidate(
                args.repo, args.base_revision, "hfs10/external-agent",
                {"hfs10/external-agent.json": json.dumps({
                    "principal": args.principal,
                    "base": args.base_revision,
                    "preparedAt": time.strftime("%Y-%m-%dT%H:%M:%SZ", time.gmtime()),
                    "note": "HFS-10 native repository execution probe",
                }, indent=2, sort_keys=True) + "\n"},
                "HFS-10 external-agent candidate",
                lease,
            )
            candidate = prepared["candidate"]
            result["candidate"] = {"commit": candidate["commit"], "tree": candidate["tree"],
                                   "digest": candidate["digest"], "parent": candidate["parent"]}
            result["prepare_authorization_receipt"] = prepared.get("authorization")

            executed = client.execute_candidate(args.repo, args.branch, args.base_revision, candidate["commit"], lease)
            result["outcome"] = executed["outcome"]
            result["execute_authorization_receipt"] = executed.get("authorization")

            readback = client.readback(args.repo, args.branch, candidate["commit"], args.base_revision, lease)
            result["readback"] = readback["readback"]

            digest = candidate["digest"]
            evidence = client.call_tool("ulp_evidence_publish", {
                "leaseId": lease["id"], "fencing": int(lease["fencing"]),
                "kind": "repository-execution",
                "digest": digest,
                "summary": f"HFS-10 external agent {args.principal} prepared/executed/read back {candidate['commit']}",
                "visibility": "public",
            })
            result["evidence"] = evidence["evidence"]
            result["evidence_receipt"] = evidence["receipt"]
            verified = client.verify_receipt(evidence["receipt"])
            result["receipt_verified"] = verified

            result["ok"] = True
            return 0
        except (AiftError, KeyError, ValueError) as exc:
            result["ok"] = False
            result["error"] = str(exc)
            return 1
        finally:
            try:
                client.lease_session_end(begun["session"]["id"], reason="work_complete")
                final = client.lease_session_status(begun["session"]["id"])
                result["session"] = final.get("session", result.get("session"))
                result["released"] = True
            except AiftError as exc:
                result["sessionEndError"] = str(exc)
            write_result()
    except (AiftError, KeyError, ValueError) as exc:
        result["ok"] = False
        result["error"] = str(exc)
        write_result()
        return 1


if __name__ == "__main__":
    raise SystemExit(main())