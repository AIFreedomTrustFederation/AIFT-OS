#!/usr/bin/env python3
"""HFS-10 end-to-end acceptance: real OAuth + MCP + lease + repository execution.

Runs the actual aift server, enrolls two principals, grants standing
delegations, and runs the external-agent process in a separate process. The
agent performs the OAuth flow, acquires a 600-second lease, prepares a
candidate, publishes it with a conditional push, reads it back, publishes
evidence and releases the lease. A second principal independently accepts the
evidence. The script writes evidence JSON and exits nonzero on any failed
assertion.

This is a real local end-to-end acceptance, not a production deployment and
not a ChatGPT connection.
"""

from __future__ import annotations

import argparse
import json
import os
import shutil
import socket
import subprocess
import sys
import tempfile
import time
from pathlib import Path
from typing import Any

HERE = Path(__file__).resolve().parent
SDK = HERE.parents[1] / "sdk" / "python"
AGENT = HERE / "agent.py"


def free_port() -> int:
    s = socket.socket()
    s.bind(("127.0.0.1", 0))
    port = s.getsockname()[1]
    s.close()
    return port


def git(cwd: str, *args: str) -> str:
    p = subprocess.run(["git", "-C", cwd, *args], capture_output=True, text=True)
    if p.returncode != 0:
        raise RuntimeError(f"git {args}: {p.stderr.strip()}")
    return p.stdout.strip()


def cli(binary: str, store: str, *args: str) -> dict[str, Any]:
    env = os.environ.copy()
    env["AIFT_MONOLITHIC0DE_DIR"] = store
    p = subprocess.run([binary, "monolithic0de", *args], env=env, capture_output=True, text=True)
    if p.returncode != 0:
        raise RuntimeError(f"aift {' '.join(args)}: {p.stderr.strip() or p.stdout.strip()}")
    return json.loads(p.stdout)


def make_repo(root: Path) -> tuple[str, str, str]:
    worktree = str(root / "worktree")
    remote = str(root / "remote.git")
    os.makedirs(worktree, exist_ok=True)
    git(worktree, "init", "-b", "main")
    git(worktree, "config", "user.email", "aift-e2e@example.invalid")
    git(worktree, "config", "user.name", "AIFT E2E")
    (Path(worktree) / "README.md").write_text("HFS-10 base\n", encoding="utf-8")
    git(worktree, "add", "-A")
    git(worktree, "commit", "-m", "base")
    git(worktree, "init", "--bare", remote)
    git(worktree, "remote", "add", "origin", remote)
    git(worktree, "push", "-u", "origin", "main")
    return worktree, remote, git(worktree, "rev-parse", "HEAD")


def wait_health(base: str, timeout: float = 15.0) -> None:
    deadline = time.time() + timeout
    while time.time() < deadline:
        try:
            import urllib.request

            with urllib.request.urlopen(base + "/healthz", timeout=1) as r:
                if r.status == 200:
                    return
        except Exception:
            time.sleep(0.1)
    raise RuntimeError("server did not become healthy")


def main() -> int:
    p = argparse.ArgumentParser()
    p.add_argument("--aift", default=os.environ.get("AIFT_BIN", ""))
    p.add_argument("--workdir", default="")
    p.add_argument("--evidence", default=str(HERE / "evidence.json"))
    p.add_argument("--keep", action="store_true")
    args = p.parse_args()

    binary = args.aift
    if not binary:
        binary = os.environ.get("AIFT_BIN", "")
    if not binary:
        # Build from the repository root (two levels above tests/hfs10).
        root = HERE.parents[1]
        binary = str(Path(tempfile.mkdtemp(prefix="aift-hfs10-")) / "aift")
        print(f"building {binary} from {root}", flush=True)
        env = os.environ.copy()
        env.setdefault("PATH", "/opt/data/toolchain/go/bin:" + env.get("PATH", ""))
        env.setdefault("GOCACHE", "/opt/data/gocache")
        env.setdefault("GOPATH", "/opt/data/gopath")
        p = subprocess.run(["go", "build", "-o", binary, "./cmd/aift"], cwd=root, env=env,
                           capture_output=True, text=True)
        if p.returncode != 0:
            print(p.stdout, p.stderr)
            return 1

    workdir = Path(args.workdir or tempfile.mkdtemp(prefix="hfs10-e2e-"))
    workdir.mkdir(parents=True, exist_ok=True)
    store = str(workdir / "store")
    worktree, remote, base_sha = make_repo(workdir)
    registry = workdir / "repos.json"
    registry.write_text(json.dumps({
        "fixture/repo": {"worktree": worktree, "remote": remote, "defaultBranch": "main"}
    }), encoding="utf-8")

    agent_token = "e2e-agent-" + os.urandom(24).hex()
    verifier_token = "e2e-verifier-" + os.urandom(24).hex()
    agent_tok_file = workdir / "agent.token"
    verifier_tok_file = workdir / "verifier.token"
    agent_tok_file.write_text(agent_token, encoding="utf-8")
    verifier_tok_file.write_text(verifier_token, encoding="utf-8")

    cli(binary, store, "issuer", "init")
    cli(binary, store, "principal", "enroll", "--id", "fixture:agent",
        "--token-file", str(agent_tok_file), "--by", "founder:e2e")
    cli(binary, store, "principal", "enroll", "--id", "fixture:verifier",
        "--token-file", str(verifier_tok_file), "--by", "founder:e2e")
    cli(binary, store, "delegation", "grant", "--principal", "fixture:agent",
        "--scope", "repo:fixture/repo",
        "--ops", "repository_prepare_candidate,repository_execute,repository_readback,evidence-publish,test",
        "--by", "founder:e2e", "--authority", "HFS-10 E2E standing delegation")
    cli(binary, store, "delegation", "grant", "--principal", "fixture:verifier",
        "--scope", "repo:fixture/repo", "--ops", "accept",
        "--by", "founder:e2e", "--authority", "HFS-10 E2E independent verifier")

    port = free_port()
    base_url = f"http://127.0.0.1:{port}"
    env = os.environ.copy()
    env["AIFT_MONOLITHIC0DE_DIR"] = store
    server = subprocess.Popen(
        [binary, "monolithic0de", "serve", "--addr", f"127.0.0.1:{port}",
         "--public-base-url", base_url, "--oauth", "--oauth-allow-loopback-cimd",
         "--repo-registry", str(registry)],
        env=env, stdout=subprocess.PIPE, stderr=subprocess.STDOUT, text=True,
    )
    try:
        wait_health(base_url)
        agent_out = workdir / "agent.json"
        approve_cmd = (f"{binary} monolithic0de oauth approve --request {{request}} "
                       f"--principal {{principal}} --by founder:e2e")
        env["PYTHONPATH"] = str(SDK) + os.pathsep + env.get("PYTHONPATH", "")
        p = subprocess.run(
            [sys.executable, str(AGENT), "--base", base_url, "--principal", "fixture:agent",
             "--repo", "fixture/repo", "--branch", "main",
             "--base-revision", base_sha, "--approve-cmd", approve_cmd,
             "--out", str(agent_out)],
            env=env, capture_output=True, text=True, timeout=120,
        )
        if p.returncode != 0:
            print(p.stdout)
            print(p.stderr, file=sys.stderr)
            return 1
        agent = json.loads(agent_out.read_text(encoding="utf-8"))
        if not agent.get("ok"):
            print(json.dumps(agent, indent=2))
            return 1
        if agent["lease"]["ttlSeconds"] != 600:
            raise AssertionError(f"lease TTL is {agent['lease']['ttlSeconds']}, want 600")
        if not agent.get("released"):
            raise AssertionError("lease session was not released")
        if agent.get("session", {}).get("state") != "ended":
            raise AssertionError(f"session state is {agent.get('session', {}).get('state')}, want ended")
        if agent["outcome"]["state"] != "committed":
            raise AssertionError(f"execute outcome: {agent['outcome']}")
        if not agent["readback"]["matches"]:
            raise AssertionError("readback mismatch")
        if not agent["receipt_verified"].get("valid"):
            raise AssertionError("signed receipt did not verify")

        # Independent acceptance by a different principal, via MCP with the
        # verifier's own token.
        sys.path.insert(0, str(SDK))
        from aift_ulp import AiftUlpClient, ToolError

        verifier = AiftUlpClient(base_url)
        verifier._access_token = verifier_token  # noqa: SLF001 - test harness
        ev_id = agent["evidence"]["id"]
        accepted = verifier.call_tool("ulp_acceptance_record", {
            "evidenceId": ev_id, "verdict": "accept",
            "note": "HFS-10 independent clean-room acceptance of exact candidate",
        })
        if accepted["acceptance"]["verdict"] != "accept":
            raise AssertionError(f"independent acceptance failed: {accepted}")

        # Revocation is immediate: revoke the agent delegation and show the
        # old lease can no longer be used for a protected call.
        deps = cli(binary, store, "delegation", "list", "--principal", "fixture:agent")["delegations"]
        for d in deps:
            if "repo:fixture/repo" in d.get("scopes", []):
                cli(binary, store, "delegation", "revoke", "--id", d["id"],
                    "--by", "founder:e2e", "--reason", "HFS-10 e2e revocation check")
        # Revocation is immediate: after revoking the agent delegation, a new
        # acquisition must fail closed.
        agent_client = AiftUlpClient(base_url)
        agent_client._access_token = agent_token  # noqa: SLF001
        try:
            agent_client.acquire_lease("repo:fixture/repo", base_sha, ["repository_readback"])
            raise AssertionError("acquisition succeeded after delegation revocation")
        except ToolError:
            pass

        evidence = {
            "directive": "HFS-10",
            "status": "LOCAL_END_TO_END_ACCEPTED",
            "not_claims": [
                "not a production deployment",
                "not a ChatGPT or external commercial connection",
                "not a GitHub remote write; the remote is a local bare repository",
                "not sovereign distributed authority or multi-node replication",
                "the visual library archive was not accessible and was not used",
            ],
            "server": {"base": base_url, "store": store, "repoRegistry": str(registry)},
            "agent": agent,
            "independentAcceptance": accepted,
            "revocationNegative": "delegation revocation refused new acquisition (ToolError)",
            "baseRevision": base_sha,
            "remoteHead": git(remote, "rev-parse", "refs/heads/main"),
            "candidateCommit": agent["candidate"]["commit"],
        }
        if evidence["remoteHead"] != evidence["candidateCommit"]:
            raise AssertionError("remote head does not equal candidate commit")
        out = Path(args.evidence)
        out.parent.mkdir(parents=True, exist_ok=True)
        out.write_text(json.dumps(evidence, indent=2, sort_keys=True) + "\n", encoding="utf-8")
        print(json.dumps({
            "status": "LOCAL_END_TO_END_ACCEPTED",
            "leaseTTLSeconds": agent["lease"]["ttlSeconds"],
            "candidateCommit": agent["candidate"]["commit"],
            "remoteHead": evidence["remoteHead"],
            "evidenceID": ev_id,
            "acceptance": accepted["acceptance"]["verdict"],
            "evidence": str(out),
        }, indent=2, sort_keys=True))
        return 0
    finally:
        server.terminate()
        try:
            server.wait(timeout=5)
        except subprocess.TimeoutExpired:
            server.kill()
        if not args.keep:
            # Keep the store/evidence for audit; remove only the agent token files.
            for f in (agent_tok_file, verifier_tok_file):
                try:
                    f.unlink()
                except FileNotFoundError:
                    pass


if __name__ == "__main__":
    raise SystemExit(main())