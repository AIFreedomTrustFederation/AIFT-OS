"""Signed, expiring peer records for Federation node discovery.

A peer record is a node's short-lived statement of how other Federation nodes
can reach it: directly at named endpoints, or only through relays when it sits
behind NAT or carrier-grade NAT. It extends the existing enrolment model rather
than adding a second identity system:

* the record is signed with the node's existing Ed25519 host key
  (``evidence.Signer``), over the same canonical JSON used for receipts;
* it is accepted only when the signing key is in the operator-enrolled
  ``TrustedKeys`` registry (``TrustedKeys.from_dir``) and that registry binds
  the key to the record's ``node_id``. Possession of a key is
  not membership; enrolment is;
* records expire quickly and carry a sequence number, so a peer table keeps the
  newest record per node and refuses rollbacks and equivocation.

Nothing here opens sockets or changes routing. It is the data contract that
discovery, relay selection and scheduling can build on.
"""
from __future__ import annotations

import argparse
import hashlib
import ipaddress
import json
import re
import sys
import time
from urllib.parse import urlsplit

from .core import Blocked
from .evidence import HEX64, HOST, Signer, TrustedKeys, canonical

SCHEMA = "aift.node.peer-record.v1"
MAX_TTL = 3600
MAX_SKEW = 300
MAX_ENDPOINTS = 8
MAX_RELAYS = 8
MODES = ("direct", "nat", "cgnat", "unknown")
TRANSPORTS = ("https", "wss")
RECORD_KEYS = {
    "schema", "node_id", "key_id", "sequence", "issued_at", "expires_at",
    "mode", "endpoints", "relays", "capabilities_sha256", "signature",
}
OPTIONAL_KEYS = {"capabilities_sha256"}
ENDPOINT_KEYS = {"transport", "host", "port"}
DNS_LABEL = re.compile(r"(?!-)[a-z0-9-]{1,63}(?<!-)\Z")


class PeerRecordError(ValueError):
    """The record was refused; the message is safe to log."""


def _int(value, low=0, high=2 ** 53):
    return isinstance(value, int) and not isinstance(value, bool) and low <= value <= high


def _check_host(host):
    if not isinstance(host, str) or not 1 <= len(host) <= 253:
        raise PeerRecordError("endpoint host must be a hostname or global address")
    try:
        address = ipaddress.ip_address(host)
    except ValueError:
        address = None
    if address is not None:
        if not address.is_global:
            raise PeerRecordError("endpoint address is not globally routable")
        return
    labels = host.split(".")
    if len(labels) < 2 or not all(DNS_LABEL.fullmatch(label) for label in labels):
        raise PeerRecordError("endpoint host must be a lower-case DNS name")
    if labels[-1] in ("local", "localhost", "internal", "lan", "home") or host == "localhost":
        raise PeerRecordError("endpoint host is not publicly resolvable")


def _check_endpoint(endpoint):
    if not isinstance(endpoint, dict) or set(endpoint) != ENDPOINT_KEYS:
        raise PeerRecordError("invalid endpoint fields")
    if endpoint["transport"] not in TRANSPORTS:
        raise PeerRecordError("endpoint transport must be https or wss")
    if not _int(endpoint["port"], 1, 65535):
        raise PeerRecordError("invalid endpoint port")
    _check_host(endpoint["host"])


def check_shape(record):
    """Validate fields and reachability rules without checking the signature."""
    if not isinstance(record, dict):
        raise PeerRecordError("peer record must be an object")
    keys = set(record)
    if not (RECORD_KEYS - OPTIONAL_KEYS) <= keys <= RECORD_KEYS:
        raise PeerRecordError("invalid peer record fields")
    if record["schema"] != SCHEMA:
        raise PeerRecordError("unsupported peer record schema")
    node_id = record["node_id"]
    if not isinstance(node_id, str) or not HOST.fullmatch(node_id):
        raise PeerRecordError("invalid node id")
    if not isinstance(record["key_id"], str) or not HEX64.fullmatch(record["key_id"]):
        raise PeerRecordError("invalid key id")
    if not _int(record["sequence"], 1):
        raise PeerRecordError("sequence must be a positive integer")
    if not _int(record["issued_at"], 1) or not _int(record["expires_at"], 1):
        raise PeerRecordError("invalid timestamps")
    lifetime = record["expires_at"] - record["issued_at"]
    if not 0 < lifetime <= MAX_TTL:
        raise PeerRecordError("record lifetime must be between 1 and %d seconds" % MAX_TTL)
    if record["mode"] not in MODES:
        raise PeerRecordError("invalid reachability mode")
    endpoints, relays = record["endpoints"], record["relays"]
    if not isinstance(endpoints, list) or len(endpoints) > MAX_ENDPOINTS:
        raise PeerRecordError("invalid endpoints")
    if not isinstance(relays, list) or len(relays) > MAX_RELAYS:
        raise PeerRecordError("invalid relays")
    for endpoint in endpoints:
        _check_endpoint(endpoint)
    if len({canonical(e) for e in endpoints}) != len(endpoints):
        raise PeerRecordError("duplicate endpoint")
    if record["mode"] == "direct":
        if not endpoints:
            raise PeerRecordError("a direct record needs at least one endpoint")
    elif endpoints:
        raise PeerRecordError("only a direct record may advertise endpoints")
    for relay in relays:
        if not isinstance(relay, str) or not HOST.fullmatch(relay):
            raise PeerRecordError("invalid relay id")
        if relay == node_id:
            raise PeerRecordError("a node cannot relay for itself")
    if len(set(relays)) != len(relays):
        raise PeerRecordError("duplicate relay")
    digest = record.get("capabilities_sha256")
    if digest is not None and (not isinstance(digest, str) or not HEX64.fullmatch(digest)):
        raise PeerRecordError("invalid capabilities digest")
    if not isinstance(record["signature"], str):
        raise PeerRecordError("invalid signature")


def unsigned(record):
    return {k: v for k, v in record.items() if k != "signature"}


def build(signer, node_id, *, sequence, issued_at, ttl=900, mode, endpoints=(), relays=(),
          capabilities_sha256=None):
    """Sign a peer record with the node's host key (an ``evidence.Signer``)."""
    record = {
        "schema": SCHEMA,
        "node_id": node_id,
        "key_id": signer.key_id,
        "sequence": sequence,
        "issued_at": issued_at,
        "expires_at": issued_at + ttl,
        "mode": mode,
        "endpoints": [dict(e) for e in endpoints],
        "relays": list(relays),
    }
    if capabilities_sha256 is not None:
        record["capabilities_sha256"] = capabilities_sha256
    record["signature"] = ""
    check_shape(record)
    record["signature"] = signer.sign(canonical(unsigned(record)))
    return record


def verify(record, trusted, now):
    """Return the record if it is well formed, fresh, enrolled and correctly signed."""
    check_shape(record)
    if record["issued_at"] > now + MAX_SKEW:
        raise PeerRecordError("record issued in the future")
    if record["expires_at"] <= now:
        raise PeerRecordError("record expired")
    kid = record["key_id"]
    if kid not in trusted.keys:
        raise PeerRecordError("signing key is not enrolled")
    host = trusted.host_of(kid)
    if host is None:
        raise PeerRecordError("signing key is not bound to a node in the registry")
    if host != record["node_id"]:
        raise PeerRecordError("signing key is enrolled for a different node")
    try:
        ok = trusted.verify(canonical(unsigned(record)), record["signature"], kid)
    except Blocked as error:
        raise PeerRecordError(str(error)) from None
    if not ok:
        raise PeerRecordError("signature verification failed")
    return record


class PeerTable:
    """Newest verified record per node. Refuses rollback and equivocation."""

    def __init__(self, trusted):
        self.trusted = trusted
        self.records = {}
        self.highest = {}  # node_id -> (sequence, canonical unsigned body); kept after expiry

    def accept(self, record, now):
        verify(record, self.trusted, now)
        node_id = record["node_id"]
        body = canonical(unsigned(record))
        seen = self.highest.get(node_id)
        if seen is not None:
            if record["sequence"] < seen[0]:
                raise PeerRecordError("older sequence than a record already seen")
            if record["sequence"] == seen[0]:
                if body != seen[1]:
                    raise PeerRecordError("conflicting record for the same sequence")
                return False
        self.highest[node_id] = (record["sequence"], body)
        self.records[node_id] = record
        return True

    def prune(self, now):
        """Drop expired records; the sequence high-water mark is kept."""
        for node_id in [n for n, r in self.records.items() if r["expires_at"] <= now]:
            del self.records[node_id]

    def live(self, now):
        return {n: r for n, r in self.records.items() if r["expires_at"] > now}

    def relay_candidates(self, node_id, now):
        """Live direct peers that the node's own record names as its relays."""
        live = self.live(now)
        record = live.get(node_id)
        if record is None:
            return []
        return [r for r in record["relays"] if r in live and live[r]["mode"] == "direct"]


# --------------------------------------------------------------------- command
# Reachability from the VPS node capability probe (scripts/aift-node-capabilities.mjs
# --json): network.cgnat.status is direct | nat | cgnat | unknown | not-checked.
PROBE_MODES = {"direct": "direct", "nat": "nat", "cgnat": "cgnat",
               "unknown": "unknown", "not-checked": "unknown"}
MAX_INPUT = 262144


def _read_json(path):
    with open(path, "rb") as handle:
        raw = handle.read(MAX_INPUT + 1)
    if len(raw) > MAX_INPUT:
        raise PeerRecordError("input file too large")
    try:
        return raw, json.loads(raw)
    except ValueError:
        raise PeerRecordError("input is not JSON") from None


def mode_from_probe(probe):
    try:
        status = probe["network"]["cgnat"]["status"]
    except (KeyError, TypeError):
        raise PeerRecordError("probe output has no network.cgnat.status") from None
    if status not in PROBE_MODES:
        raise PeerRecordError("unknown probe NAT status")
    return PROBE_MODES[status]


def parse_endpoint(url):
    parts = urlsplit(url)
    if parts.scheme not in TRANSPORTS or not parts.hostname or parts.path not in ("", "/") \
            or parts.query or parts.fragment or parts.username or parts.password:
        raise PeerRecordError("endpoint must look like https://host:port or wss://host:port")
    try:
        port = parts.port or 443
    except ValueError:
        raise PeerRecordError("invalid endpoint port") from None
    return {"transport": parts.scheme, "host": parts.hostname, "port": port}


def build_from_probe(signer, node_id, probe_raw, probe, *, now, ttl=900, sequence=None,
                     endpoints=(), relays=()):
    """Build a record whose mode comes from the probe and whose digest binds the probe."""
    mode = mode_from_probe(probe)
    parsed = [parse_endpoint(e) for e in endpoints]
    if mode != "direct" and parsed:
        raise PeerRecordError("the probe did not observe direct reachability; endpoints refused")
    return build(signer, node_id, sequence=now if sequence is None else sequence, issued_at=now, ttl=ttl, mode=mode,
                 endpoints=parsed, relays=relays,
                 capabilities_sha256=hashlib.sha256(probe_raw).hexdigest())


def main(argv=None):
    parser = argparse.ArgumentParser(description="AIFT signed peer records")
    sub = parser.add_subparsers(dest="action", required=True)
    b = sub.add_parser("build", help="sign a peer record from capability probe JSON")
    b.add_argument("--key", required=True, help="node host key (0600 PKCS#8 Ed25519)")
    b.add_argument("--node-id", required=True)
    b.add_argument("--probe", required=True, help="output of aift-node-capabilities.mjs --json")
    b.add_argument("--relay", action="append", default=[], help="relay node id (repeatable)")
    b.add_argument("--endpoint", action="append", default=[],
                   help="https://host:port or wss://host:port; direct mode only")
    b.add_argument("--ttl", type=int, default=900)
    b.add_argument("--sequence", type=int, default=None, help="defaults to the issue time")
    v = sub.add_parser("verify", help="verify a record against the enrolled key registry")
    v.add_argument("--record", required=True)
    v.add_argument("--registry", default="config/trusted-evidence-keys")
    args = parser.parse_args(argv)
    now = int(time.time())
    try:
        if args.action == "build":
            raw, probe = _read_json(args.probe)
            result = build_from_probe(Signer(args.key), args.node_id, raw, probe, now=now,
                                      ttl=args.ttl, sequence=args.sequence,
                                      endpoints=args.endpoint, relays=args.relay)
        else:
            _, record = _read_json(args.record)
            verify(record, TrustedKeys.from_dir(args.registry), now)
            result = {"status": "verified", "node_id": record["node_id"], "mode": record["mode"],
                      "expires_at": record["expires_at"]}
    except (PeerRecordError, Blocked, OSError) as error:
        print(json.dumps({"status": "refused", "reason": str(error)[:200]}), file=sys.stderr)
        return 1
    print(json.dumps(result, indent=2, sort_keys=True))
    return 0


if __name__ == "__main__":
    sys.exit(main())
