"""Signed peer records: enrolment-bound, expiring, rollback-safe."""
import contextlib
import hashlib
import io
import json
import time
import unittest
from pathlib import Path
from tempfile import TemporaryDirectory

from federation_automation.evidence import Signer, TrustedKeys, canonical
from federation_automation.hostkey import generate as generate_key
from federation_automation import peer_records as pr

NOW = 1_800_000_000
EP = {"transport": "https", "host": "relay.aifreedomtrust.com", "port": 443}


class PeerRecordTests(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        cls.tmp = TemporaryDirectory()
        base = Path(cls.tmp.name)
        cls.keys = {}
        for host in ("node-a", "node-b", "relay-1", "outsider"):
            generate_key(str(base / (host + ".key")), host)
            cls.keys[host] = Signer(str(base / (host + ".key")))
        enrolled = ["node-a", "node-b", "relay-1"]
        cls.trusted = TrustedKeys([cls.keys[h].public_pem for h in enrolled], hosts=enrolled)

    @classmethod
    def tearDownClass(cls):
        cls.tmp.cleanup()

    def rec(self, host="node-a", **over):
        args = dict(sequence=1, issued_at=NOW, mode="cgnat", relays=["relay-1"])
        args.update(over)
        return pr.build(self.keys[host], host, **args)

    def test_valid_records_verify(self):
        pr.verify(self.rec(), self.trusted, NOW + 10)
        direct = self.rec("relay-1", mode="direct", endpoints=[EP], relays=[])
        pr.verify(direct, self.trusted, NOW)

    def test_tampering_is_rejected(self):
        record = self.rec()
        record["relays"] = ["node-b"]
        with self.assertRaisesRegex(pr.PeerRecordError, "signature"):
            pr.verify(record, self.trusted, NOW)

    def test_unenrolled_key_is_rejected(self):
        with self.assertRaisesRegex(pr.PeerRecordError, "not enrolled"):
            pr.verify(self.rec("outsider"), self.trusted, NOW)

    def test_key_bound_to_another_node_is_rejected(self):
        record = pr.build(self.keys["node-b"], "node-a", sequence=1, issued_at=NOW,
                          mode="cgnat", relays=["relay-1"])
        with self.assertRaisesRegex(pr.PeerRecordError, "different node"):
            pr.verify(record, self.trusted, NOW)

    def test_registry_without_host_binding_is_rejected(self):
        unbound = TrustedKeys([self.keys["node-a"].public_pem])
        with self.assertRaisesRegex(pr.PeerRecordError, "not bound"):
            pr.verify(self.rec(), unbound, NOW)

    def test_registry_from_dir_binds_by_file_name(self):
        with TemporaryDirectory() as folder:
            Path(folder, "node-a.pem").write_bytes(self.keys["node-a"].public_pem)
            registry = TrustedKeys.from_dir(folder)
            pr.verify(self.rec(), registry, NOW)
            with self.assertRaisesRegex(pr.PeerRecordError, "not enrolled"):
                pr.verify(self.rec("node-b"), registry, NOW)

    def test_expiry_future_and_lifetime(self):
        with self.assertRaisesRegex(pr.PeerRecordError, "expired"):
            pr.verify(self.rec(ttl=60), self.trusted, NOW + 60)
        with self.assertRaisesRegex(pr.PeerRecordError, "future"):
            pr.verify(self.rec(issued_at=NOW + pr.MAX_SKEW + 1), self.trusted, NOW)
        with self.assertRaisesRegex(pr.PeerRecordError, "lifetime"):
            self.rec(ttl=pr.MAX_TTL + 1)

    def test_endpoints_must_be_public_and_only_for_direct(self):
        for host in ("192.168.1.5", "100.64.0.9", "127.0.0.1", "fe80::1", "fd00::1",
                     "node.local", "localhost", "Relay.Example.com", "single"):
            with self.subTest(host=host), self.assertRaises(pr.PeerRecordError):
                self.rec("relay-1", mode="direct", relays=[],
                         endpoints=[{"transport": "https", "host": host, "port": 443}])
        with self.assertRaisesRegex(pr.PeerRecordError, "transport"):
            self.rec("relay-1", mode="direct", relays=[],
                     endpoints=[{"transport": "http", "host": "relay.aifreedomtrust.com", "port": 80}])
        with self.assertRaisesRegex(pr.PeerRecordError, "only a direct"):
            self.rec(mode="cgnat", endpoints=[EP])
        with self.assertRaisesRegex(pr.PeerRecordError, "at least one"):
            self.rec("relay-1", mode="direct", relays=[])
        pr.verify(self.rec("relay-1", mode="direct", relays=[],
                           endpoints=[{"transport": "wss", "host": "8.8.8.8", "port": 8443}]),
                  self.trusted, NOW)

    def test_shape_rules(self):
        with self.assertRaisesRegex(pr.PeerRecordError, "itself"):
            self.rec(relays=["node-a"])
        with self.assertRaisesRegex(pr.PeerRecordError, "duplicate relay"):
            self.rec(relays=["relay-1", "relay-1"])
        record = self.rec()
        record["extra"] = 1
        with self.assertRaisesRegex(pr.PeerRecordError, "fields"):
            pr.verify(record, self.trusted, NOW)
        with self.assertRaisesRegex(pr.PeerRecordError, "sequence"):
            self.rec(sequence=0)
        with self.assertRaisesRegex(pr.PeerRecordError, "sequence"):
            self.rec(sequence=True)

    def test_table_keeps_newest_and_refuses_rollback_and_equivocation(self):
        table = pr.PeerTable(self.trusted)
        self.assertTrue(table.accept(self.rec(sequence=2), NOW))
        self.assertFalse(table.accept(self.rec(sequence=2), NOW))
        with self.assertRaisesRegex(pr.PeerRecordError, "older"):
            table.accept(self.rec(sequence=1), NOW)
        with self.assertRaisesRegex(pr.PeerRecordError, "conflicting"):
            table.accept(self.rec(sequence=2, relays=["node-b"]), NOW)
        self.assertTrue(table.accept(self.rec(sequence=3, mode="nat"), NOW))
        self.assertEqual(table.live(NOW)["node-a"]["mode"], "nat")

    def test_rollback_refused_after_expiry(self):
        table = pr.PeerTable(self.trusted)
        table.accept(self.rec(sequence=5, ttl=60), NOW)
        table.prune(NOW + 61)
        self.assertEqual(table.live(NOW + 61), {})
        with self.assertRaisesRegex(pr.PeerRecordError, "older"):
            table.accept(self.rec(sequence=4, issued_at=NOW + 61), NOW + 61)

    def test_relay_candidates_are_live_direct_peers(self):
        table = pr.PeerTable(self.trusted)
        table.accept(self.rec(relays=["relay-1", "node-b"]), NOW)
        self.assertEqual(table.relay_candidates("node-a", NOW), [])
        table.accept(self.rec("node-b", mode="cgnat", relays=[]), NOW)
        table.accept(self.rec("relay-1", mode="direct", endpoints=[EP], relays=[], ttl=60), NOW)
        self.assertEqual(table.relay_candidates("node-a", NOW), ["relay-1"])
        self.assertEqual(table.relay_candidates("node-a", NOW + 60), [])

    def test_signature_covers_canonical_body(self):
        record = self.rec(capabilities_sha256="ab" * 32)
        self.assertNotIn(b"signature", canonical(pr.unsigned(record)))
        pr.verify(record, self.trusted, NOW)



def probe_json(status):
    return json.dumps({"network": {"cgnat": {"status": status, "evidence": []}}}).encode()


class PeerRecordCommandTests(unittest.TestCase):
    def setUp(self):
        self.tmp = TemporaryDirectory()
        self.base = Path(self.tmp.name)
        self.key = str(self.base / "node-a.key")
        info = generate_key(self.key, "node-a")
        self.registry = self.base / "registry"
        self.registry.mkdir()
        (self.registry / "node-a.pem").write_text(info["public_pem"])
        self.signer = Signer(self.key)

    def tearDown(self):
        self.tmp.cleanup()

    def run_main(self, argv):
        out, err = io.StringIO(), io.StringIO()
        with contextlib.redirect_stdout(out), contextlib.redirect_stderr(err):
            code = pr.main(argv)
        return code, out.getvalue(), err.getvalue()

    def test_probe_status_sets_mode_and_digest(self):
        for status, mode in (("cgnat", "cgnat"), ("nat", "nat"), ("unknown", "unknown"),
                             ("not-checked", "unknown")):
            raw = probe_json(status)
            record = pr.build_from_probe(self.signer, "node-a", raw, json.loads(raw), now=NOW,
                                         relays=["relay-1"])
            self.assertEqual(record["mode"], mode)
            self.assertEqual(record["capabilities_sha256"], hashlib.sha256(raw).hexdigest())
            self.assertEqual(record["sequence"], NOW)

    def test_endpoints_only_when_probe_saw_direct_reachability(self):
        raw = probe_json("cgnat")
        with self.assertRaisesRegex(pr.PeerRecordError, "endpoints refused"):
            pr.build_from_probe(self.signer, "node-a", raw, json.loads(raw), now=NOW,
                                endpoints=["https://node-a.aifreedomtrust.com"])
        raw = probe_json("direct")
        record = pr.build_from_probe(self.signer, "node-a", raw, json.loads(raw), now=NOW,
                                     endpoints=["wss://node-a.aifreedomtrust.com:8443"])
        self.assertEqual(record["endpoints"],
                         [{"transport": "wss", "host": "node-a.aifreedomtrust.com", "port": 8443}])
        with self.assertRaisesRegex(pr.PeerRecordError, "no network"):
            pr.build_from_probe(self.signer, "node-a", b"{}", {}, now=NOW)

    def test_parse_endpoint(self):
        self.assertEqual(pr.parse_endpoint("https://relay.aifreedomtrust.com")["port"], 443)
        for bad in ("http://relay.aifreedomtrust.com", "https://relay.aifreedomtrust.com/path",
                    "https://user@relay.aifreedomtrust.com", "https://relay.aifreedomtrust.com:99999",
                    "relay.aifreedomtrust.com:443"):
            with self.subTest(url=bad), self.assertRaises(pr.PeerRecordError):
                pr.parse_endpoint(bad)

    def test_build_then_verify_through_the_command(self):
        probe = self.base / "probe.json"
        probe.write_bytes(probe_json("cgnat"))
        code, out, _ = self.run_main(["build", "--key", self.key, "--node-id", "node-a",
                                      "--probe", str(probe), "--relay", "relay-1"])
        self.assertEqual(code, 0)
        record = json.loads(out)
        self.assertEqual(record["mode"], "cgnat")
        path = self.base / "record.json"
        path.write_text(out)
        code, out, _ = self.run_main(["verify", "--record", str(path), "--registry", str(self.registry)])
        self.assertEqual(code, 0)
        self.assertEqual(json.loads(out)["status"], "verified")
        record["relays"] = ["relay-2"]
        path.write_text(json.dumps(record))
        code, _, err = self.run_main(["verify", "--record", str(path), "--registry", str(self.registry)])
        self.assertEqual(code, 1)
        self.assertIn("signature verification failed", err)

    def test_command_refuses_wrong_node_id_for_key(self):
        probe = self.base / "probe.json"
        probe.write_bytes(probe_json("cgnat"))
        code, out, _ = self.run_main(["build", "--key", self.key, "--node-id", "node-b",
                                      "--probe", str(probe)])
        self.assertEqual(code, 0)
        path = self.base / "record.json"
        path.write_text(out)
        code, _, err = self.run_main(["verify", "--record", str(path), "--registry", str(self.registry)])
        self.assertEqual(code, 1)
        self.assertIn("enrolled for a different node", err)


if __name__ == "__main__":
    unittest.main()
