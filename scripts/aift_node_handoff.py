#!/usr/bin/env python3
"""Read-only installed HFC source inventory; optional private source handoff.

Never runs installed scripts, reads credentials, or uploads source. This is an
inventory, not a live acceptance test. No external Python dependencies.
"""
import argparse
import ast
import hashlib
import io
import json
import os
from pathlib import Path
import shutil
import stat
import subprocess
import tarfile
import tempfile
import uuid
from datetime import datetime, timezone

MAX_SOURCE = 512 * 1024
COMMON = {
    "sync": ".local/bin/aift-sync",
    "federated-run": ".local/bin/aift-federated-run",
    "identity": ".local/bin/aift-identity",
    "compute-pilot": ".local/bin/aift-compute-pilot",
    "compute-pilot-python": ".local/bin/aift-compute-pilot.py",
    "bridge-accept": ".local/bin/aift-bridge-accept",
}
TERMUX = {
    "startup-dispatcher": ".aift/lifecycle/on-termux-open.sh",
    "supervisor": ".aift/lifecycle/supervisor.sh",
    "guardian": ".aift/lifecycle/guardian.sh",
    "adb-guardian": "aift-adb-guardian.sh",
    "adb-auto-connect": "adb-auto-connect.sh",
    "deferred-forensics": "aift-deferred-forensics.sh",
    "memory-policy-v3": "aift-memory-policy-v3.sh",
    "memory-retention-v3": "aift-memory-retention-v3.sh",
}
CLOUD = {"bridge-cloud": ".local/bin/aift-bridge-cloud"}


def read_source(home, rel):
    path = home / rel
    if not path.exists() and not path.is_symlink():
        return "missing", None
    try:
        if path.resolve() != path or path.is_symlink():
            return "unsafe_path", None
        fd = os.open(path, os.O_RDONLY | os.O_NOFOLLOW | os.O_NONBLOCK)
        with os.fdopen(fd, "rb") as handle:
            info = os.fstat(handle.fileno())
            if not stat.S_ISREG(info.st_mode) or info.st_size > MAX_SOURCE:
                return "unsafe_type_or_size", None
            data = handle.read(MAX_SOURCE + 1)
        if len(data) > MAX_SOURCE:
            return "unsafe_type_or_size", None
        data.decode("utf-8")
        if b"\x00" in data:
            return "invalid_text", None
        return "present", data
    except (OSError, UnicodeError, RuntimeError):
        return "unreadable", None


def syntax(data, is_python):
    try:
        if is_python:
            ast.parse(data.decode("utf-8"))
            return "pass"
        bash = shutil.which("bash")
        if not bash:
            return "unavailable"
        with tempfile.TemporaryFile() as source:
            source.write(data)
            source.seek(0)
            proc = subprocess.run(
                [bash, "--noprofile", "--norc", "-n"],
                stdin=source, stdout=subprocess.DEVNULL,
                stderr=subprocess.DEVNULL, timeout=10,
                env={"PATH": os.defpath}, check=False,
            )
        return "pass" if proc.returncode == 0 else "fail"
    except (SyntaxError, UnicodeError, OSError, subprocess.SubprocessError):
        return "fail"


def inventory(home, node):
    home = home.resolve()
    entries, sources = {}, {}
    for name, rel in sorted({**COMMON, **(CLOUD if node == "cloud" else TERMUX)}.items()):
        status, data = read_source(home, rel)
        entry = {"status": status}
        if data is not None:
            entry.update(bytes=len(data), sha256=hashlib.sha256(data).hexdigest(),
                         syntax=syntax(data, rel.endswith(".py")))
            sources[name] = data
        entries[name] = entry
    return entries, sources


def private_capsule(path, sources, report):
    # No paths from installed files are used as archive member names.
    with path.open("xb") as output:
        with tarfile.open(fileobj=output, mode="w:gz") as archive:
            items = {**{f"source/{name}": data for name, data in sources.items()},
                     "inventory.json": report}
            for name, data in sorted(items.items()):
                info = tarfile.TarInfo(name)
                info.size, info.mode = len(data), 0o600
                archive.addfile(info, io.BytesIO(data))


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--node", choices=["termux", "cloud"], required=True)
    parser.add_argument("--stage-source", action="store_true",
                        help="Stage UNREVIEWED source locally, never upload it")
    args = parser.parse_args()
    os.umask(0o077)
    home = Path.home().resolve()
    entries, sources = inventory(home, args.node)
    now = datetime.now(timezone.utc)
    tag = now.strftime("%Y%m%dT%H%M%SZ") + "-" + uuid.uuid4().hex[:12]
    report = {
        "schema": "aift.hfc.source-inventory.v1",
        "node_role": args.node,
        "observed_at": now.isoformat(),
        "status": "inventory_only",
        "components": entries,
    }
    encoded = (json.dumps(report, indent=2, sort_keys=True) + "\n").encode()
    private = home / ".aift" / "node-handoff"
    if private.resolve() != private:
        raise SystemExit("Unsafe handoff directory")
    private.mkdir(mode=0o700, parents=True, exist_ok=True)
    if private.stat().st_uid != os.getuid():
        raise SystemExit("Unsafe handoff directory")
    private.chmod(0o700)
    downloads = home / "storage" / "downloads"
    out = downloads if args.node == "termux" and downloads.is_dir() else private
    target = out / f"AIFT-HFC-SOURCE-INVENTORY-{args.node}-{tag}.json"
    with target.open("xb") as handle:
        handle.write(encoded)
    print(encoded.decode(), end="")
    print(f"REPORT={target.name}")
    if args.stage_source:
        capsule = private / f"UNREVIEWED-PRIVATE-SOURCE-{args.node}-{tag}.tar.gz"
        private_capsule(capsule, sources, encoded)
        print(f"PRIVATE_CAPSULE={capsule.name}")
        print("PRIVATE_CAPSULE_UPLOAD=DISABLED")
    if args.node == "cloud" and shutil.which("cloudshell"):
        try:
            rc = subprocess.run(["cloudshell", "download", str(target)],
                                timeout=30, check=False).returncode
            print("DOWNLOAD_REQUEST=" + ("PASS" if rc == 0 else "FAILED"))
        except (OSError, subprocess.SubprocessError):
            print("DOWNLOAD_REQUEST=FAILED")


if __name__ == "__main__":
    main()
