"""Command line for the AIFT ULP-002 SDK.

Examples:
  python -m aift_ulp discover --base http://127.0.0.1:8790
  python -m aift_ulp tools --base http://127.0.0.1:8790 --token "$TOKEN"
  python -m aift_ulp call --base http://127.0.0.1:8790 --token "$TOKEN" \
      --tool ulp_whoami --args '{}'
  python -m aift_ulp acquire --base http://127.0.0.1:8790 --token "$TOKEN" \
      --scope repo:fixture/repo --revision <sha> \
      --ops repository_prepare_candidate,repository_execute,repository_readback

The token is read from --token or AIFT_ULP_TOKEN; never commit it. OAuth
authorization requires an out-of-band owner approval (see the SDK README).
"""

from __future__ import annotations

import argparse
import json
import os
import sys

from aift_ulp import AiftUlpClient


def _client(args) -> AiftUlpClient:
    token = args.token or os.environ.get("AIFT_ULP_TOKEN")
    c = AiftUlpClient(args.base, client_id=args.client_id, redirect_uri=args.redirect_uri)
    if token:
        c._access_token = token  # noqa: SLF001 - CLI convenience for a pre-obtained token
    return c


def _dump(v: object) -> None:
    print(json.dumps(v, indent=2, sort_keys=True))


def main(argv: list[str] | None = None) -> int:
    p = argparse.ArgumentParser(prog="aift_ulp", description=__doc__)
    sub = p.add_subparsers(dest="cmd", required=True)

    d = sub.add_parser("discover", help="print protected-resource and authorization-server metadata")
    d.add_argument("--base", required=True)

    t = sub.add_parser("tools", help="list MCP tools")
    t.add_argument("--base", required=True)
    t.add_argument("--token")
    t.add_argument("--client-id")
    t.add_argument("--redirect-uri")

    c = sub.add_parser("call", help="call one MCP tool")
    c.add_argument("--base", required=True)
    c.add_argument("--token")
    c.add_argument("--tool", required=True)
    c.add_argument("--args", default="{}", help="JSON object of tool arguments")
    c.add_argument("--client-id")
    c.add_argument("--redirect-uri")

    a = sub.add_parser("acquire", help="acquire a 600-second lease and optionally release it")
    a.add_argument("--base", required=True)
    a.add_argument("--token")
    a.add_argument("--scope", required=True)
    a.add_argument("--revision", required=True)
    a.add_argument("--ops", required=True, help="comma-separated operations")
    a.add_argument("--client-id")
    a.add_argument("--redirect-uri")
    a.add_argument("--release", action="store_true", default=True)

    args = p.parse_args(argv)
    try:
        if args.cmd == "discover":
            from aift_ulp import discover

            _dump(discover(args.base))
            return 0
        client = _client(args)
        if args.cmd == "tools":
            _dump(client.tools())
            return 0
        if args.cmd == "call":
            _dump(client.call_tool(args.tool, json.loads(args.args)))
            return 0
        if args.cmd == "acquire":
            lease = client.acquire_lease(
                args.scope,
                args.revision,
                [o for o in args.ops.split(",") if o],
            )
            _dump(lease)
            if args.release:
                client.release_lease(lease)
            return 0
    except Exception as exc:  # noqa: BLE001 - CLI boundary
        print(f"aift_ulp: {exc}", file=sys.stderr)
        return 2
    return 0


if __name__ == "__main__":
    raise SystemExit(main())