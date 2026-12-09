"""Per-host Ed25519 evidence keys: local generation and public-key enrollment.

Enrollment flow (see docs/federation-automation-worker.md):

1. On each worker host, as the worker's Unix user:
       python3 -B -m federation_automation.hostkey generate \
           --out /var/lib/aift-federation-automation/evidence-ed25519.pem --host-id <host-id>
   The private key is created locally with mode 0600 and never leaves the host.
2.     python3 -B -m federation_automation.hostkey enroll \
           --key /var/lib/aift-federation-automation/evidence-ed25519.pem \
           --host-id <host-id> --registry config/trusted-evidence-keys
   writes only the public key to config/trusted-evidence-keys/<host-id>.pem.
3. Commit that single public file on a branch and open a PR. Once merged, set
   AIFT_WORKER_ID=<host-id> and AIFT_EVIDENCE_KEY_FILE=<private path> on the host.
4. Revoke by removing the public file through a PR; rotate by generating a new
   key and replacing the public file.

`sign-receipt` signs an engine-produced receipt with the host key so it can be
submitted to `python3 -m federation_automation.receipts --evidence ...`.
"""
import argparse
import json
import os
from pathlib import Path
import subprocess
import sys
import tempfile

from .core import Blocked
from .evidence import (HOST, Signer, TrustedKeys, canonical, key_id, statement_for_receipt,
                       verifier_statement, verify_statement)



def _publish_key_noreplace(source, target):
    """Publish a completed key atomically, without overwriting."""

    link = getattr(os, "link", None)

    if callable(link):
        link(source, target)
        return

    # Android Python may omit os.link. Use the platform's
    # atomic RENAME_NOREPLACE operation instead.
    import ctypes

    libc = ctypes.CDLL(None, use_errno=True)

    rename = getattr(libc, "renameat2", None)

    if rename is None:
        raise Blocked(
            "Atomic no-overwrite publication is unavailable"
        )

    rename.argtypes = [
        ctypes.c_int, ctypes.c_char_p,
        ctypes.c_int, ctypes.c_char_p,
        ctypes.c_uint
    ]

    rename.restype = ctypes.c_int

    AT_FDCWD = -100
    RENAME_NOREPLACE = 1

    result = rename(
        AT_FDCWD, os.fsencode(source),
        AT_FDCWD, os.fsencode(target),
        RENAME_NOREPLACE
    )

    if result != 0:
        error = ctypes.get_errno()
        raise OSError(error, os.strerror(error))



def generate(out, host_id):
    if not HOST.fullmatch(host_id or ""):
        raise Blocked("Invalid host id")
    target = Path(out)
    if target.exists() or target.is_symlink():
        raise Blocked("Refusing to overwrite an existing key file")
    target.parent.mkdir(parents=True, exist_ok=True, mode=0o700)
    old = os.umask(0o077)
    try:
        fd, temp = tempfile.mkstemp(dir=target.parent, prefix=".aift-key-")
        os.close(fd)
        try:
            subprocess.run(["openssl", "genpkey", "-algorithm", "ed25519", "-out", temp],
                           check=True, stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL,
                           timeout=30)
            os.chmod(temp, 0o600)
            _publish_key_noreplace(temp, target)
        except (OSError, subprocess.SubprocessError):
            raise Blocked("Host key generation failed") from None
        finally:
            Path(temp).unlink(missing_ok=True)
    finally:
        os.umask(old)
    signer = Signer(str(target))
    return {"host_id": host_id, "key_id": signer.key_id, "private_key": str(target),
            "mode": "0600", "public_pem": signer.public_pem.decode()}


def enroll(key, host_id, registry):
    if not HOST.fullmatch(host_id or ""):
        raise Blocked("Invalid host id")
    signer = Signer(key)
    folder = Path(registry)
    folder.mkdir(parents=True, exist_ok=True)
    entry = folder / (host_id + ".pem")
    if entry.exists():
        if entry.read_bytes() == signer.public_pem:
            return {"status": "already_enrolled", "file": str(entry), "key_id": signer.key_id}
        raise Blocked("A different key is already enrolled for this host; rotate via PR")
    entry.write_bytes(signer.public_pem)
    if key_id(entry.read_bytes()) != signer.key_id:
        raise Blocked("Enrolled public key could not be verified")
    return {"status": "enrolled", "file": str(entry), "key_id": signer.key_id,
            "next": "commit only this public file on a branch and open a pull request"}


def sign_receipt(key, receipt):
    signer = Signer(key)
    stmt = statement_for_receipt(receipt, signer.key_id)
    return {"statement": stmt, "signature": signer.sign(canonical(stmt))}


def attest_receipt(key, receipt, envelope, registry):
    """An independent verifier host signs its PASS outcome for one receipt + producer evidence.

    Refuses unless the producer evidence already verifies against the registry; the
    credit gate re-checks everything, so this only avoids signing nonsense.
    """
    trusted = TrustedKeys.from_dir(registry)
    if verify_statement(envelope.get("statement"), envelope.get("signature"), trusted, receipt):
        raise Blocked("Producer evidence does not verify; refusing to attest")
    signer = Signer(key)
    stmt = verifier_statement(receipt, envelope, signer.key_id)
    return {"statement": stmt, "signature": signer.sign(canonical(stmt))}


def main(argv=None):
    parser = argparse.ArgumentParser(description="AIFT per-host evidence keys")
    sub = parser.add_subparsers(dest="action", required=True)
    g = sub.add_parser("generate")
    g.add_argument("--out", required=True)
    g.add_argument("--host-id", required=True)
    e = sub.add_parser("enroll")
    e.add_argument("--key", required=True)
    e.add_argument("--host-id", required=True)
    e.add_argument("--registry", default="config/trusted-evidence-keys")
    s = sub.add_parser("sign-receipt")
    s.add_argument("--key", required=True)
    s.add_argument("--receipt", required=True)
    a = sub.add_parser("attest-receipt")
    a.add_argument("--key", required=True)
    a.add_argument("--receipt", required=True)
    a.add_argument("--evidence", required=True)
    a.add_argument("--registry", default="config/trusted-evidence-keys")
    args = parser.parse_args(argv)
    try:
        if args.action == "generate":
            result = generate(args.out, args.host_id)
        elif args.action == "enroll":
            result = enroll(args.key, args.host_id, args.registry)
        elif args.action == "attest-receipt":
            with open(args.receipt, encoding="utf-8") as handle:
                rec = json.loads(handle.read(262144))
            with open(args.evidence, encoding="utf-8") as handle:
                env = json.loads(handle.read(262144))
            result = attest_receipt(args.key, rec, env, args.registry)
        else:
            with open(args.receipt, encoding="utf-8") as handle:
                result = sign_receipt(args.key, json.loads(handle.read(262144)))
    except Blocked as error:
        print(json.dumps({"status": "blocked", "reason": str(error)}))
        return 2
    print(json.dumps(result, sort_keys=True))
    return 0


if __name__ == "__main__":
    sys.exit(main())
