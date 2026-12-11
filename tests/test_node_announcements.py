"""Offline signed fan-out; no production node or SMTP acceptance is claimed."""
import json
import io
from urllib.error import HTTPError
import sqlite3
import threading
import time
import unittest
from pathlib import Path
from tempfile import TemporaryDirectory
from unittest.mock import patch

from federation_automation.core import Blocked
from federation_automation.evidence import Signer
from federation_automation.hostkey import generate
from federation_automation.node_announcements import digest, store_local
from federation_automation.remote_controller import RemoteController, make_server
from federation_automation.remote_worker import Worker
from federation_automation.remote_protocol import post_json, RemoteError, MAX_RESPONSE_BYTES


class NodeAnnouncementsTests(unittest.TestCase):
    def setUp(self):
        temp = TemporaryDirectory()
        self.addCleanup(temp.cleanup)
        self.root = Path(temp.name)
        trusted = self.root / "trusted"
        trusted.mkdir()
        self.publisher = self.root / "publisher.pem"
        pub = generate(str(self.publisher), "publisher")
        self.pin = self.root / "publisher-public.pem"
        self.pin.write_text(pub["public_pem"])
        self.nodes = {}
        for name in ("node-a", "node-b"):
            key = self.root / (name + ".pem")
            info = generate(str(key), name)
            (trusted / (name + ".pem")).write_text(info["public_pem"])
            self.nodes[name] = key
        self.now = time.time()
        self.controller = RemoteController(str(self.root / "controller.db"), str(trusted),
                                           clock=lambda: self.now, announcement_publisher_key=str(self.pin))
        self.controller.queue.set("paused", "0")
        server = make_server(self.controller, "127.0.0.1", 0)
        thread = threading.Thread(target=server.serve_forever, daemon=True)
        thread.start()
        self.addCleanup(server.server_close)
        self.addCleanup(server.shutdown)
        url = "http://127.0.0.1:%d" % server.server_address[1]
        self.workers = {}
        for name, key in self.nodes.items():
            w = Worker(url, name, str(key), allow_http=True, clock=lambda: self.now,
                       announcement_publisher_key=str(self.pin),
                       announcement_inbox=str(self.root / (name + "-inbox")))
            self.assertIsNone(w.enroll()[1])
            self.workers[name] = w
        self.store = self.controller.announcements

    def publish(self, campaign="notice-1", body="Release accepted", ttl=600):
        return self.store.publish(Signer(str(self.publisher)), campaign, "Federation notice", body, ttl)

    def test_fanout_offline_catchup_and_idempotency(self):
        self.assertEqual(self.publish()["recipients"], 2)
        self.assertTrue(self.publish()["duplicate"])
        with self.assertRaises(Blocked):
            self.publish(body="changed")
        self.assertEqual(self.workers["node-a"].poll_announcements(), 1)
        self.assertEqual(self.workers["node-a"].poll_announcements(), 0)
        self.assertEqual(self.store.status("notice-1")["queued"], 1)
        self.now += 30
        self.assertEqual(self.workers["node-b"].poll_announcements(), 1)
        self.assertEqual(self.store.status("notice-1")["acknowledged"], 2)
        for name in self.nodes:
            with sqlite3.connect(self.root / (name + "-inbox") / "announcements.sqlite3") as db:
                self.assertEqual(db.execute("SELECT COUNT(*) FROM inbox").fetchone()[0], 1)

    def test_wrong_audience_tamper_and_expiry(self):
        self.publish(ttl=60)
        a = self.workers["node-a"]
        result, error = a._post("/v1/announcements/poll", {"worker_id": "node-a"})
        self.assertIsNone(error)
        envelope = result["announcements"][0]
        b = self.workers["node-b"]
        with self.assertRaises(Blocked):
            store_local(b.announcement_inbox, envelope, b.announcement_trust, "node-b",
                        Signer(str(self.nodes["node-b"])).key_id, self.now)
        with self.assertRaises(Blocked):
            envelope["message"]["body"] = "tampered"
            store_local(a.announcement_inbox, envelope, a.announcement_trust, "node-a",
                        Signer(str(self.nodes["node-a"])).key_id, self.now)
        self.now += 61
        self.assertEqual(b.poll_announcements(), 0)
        self.assertEqual(self.store.status("notice-1")["expired"], 2)

    def test_invalid_unicode_is_refused_before_persistence(self):
        self.publish()
        a = self.workers["node-a"]
        response, error = a._post("/v1/announcements/poll", {"worker_id": "node-a"})
        self.assertIsNone(error)
        original = response["announcements"][0]
        for field in ("subject", "body"):
            with self.subTest(field=field):
                invalid = dict(original, message=dict(original["message"], **{field: "\ud800"}))
                with self.assertRaisesRegex(Blocked, "Invalid announcement text"):
                    store_local(a.announcement_inbox, invalid, a.announcement_trust,
                                "node-a", Signer(str(self.nodes["node-a"])).key_id, self.now)
                args = {"subject": "notice", "body": "valid"}
                args[field] = "\ud800"
                with self.assertRaisesRegex(Blocked, "Invalid announcement text"):
                    self.store.publish(Signer(str(self.publisher)), "bad-" + field,
                                       args["subject"], args["body"], 600)
        self.assertFalse(Path(a.announcement_inbox).exists())
        self.assertEqual(self.store.db.execute("SELECT COUNT(*) FROM node_campaigns").fetchone()[0], 1)
        self.assertEqual(self.store.db.execute("SELECT COUNT(*) FROM node_announcements").fetchone()[0], 2)
        self.assertEqual(self.publish(campaign="unicode-ok", body="Résumé — 你好 🌱")["recipients"], 2)

    def test_revocation_pause_and_unknown_ack(self):
        self.publish()
        self.controller.queue.set("paused", "1")
        with self.assertRaises(Blocked):
            self.workers["node-a"].poll_announcements()
        self.controller.queue.set("paused", "0")
        with self.controller.queue.db:
            self.controller.queue.db.execute("UPDATE workers SET status='revoked' WHERE worker_id='node-b'")
        self.assertIsNotNone(self.workers["node-b"].enroll()[1])
        with self.assertRaises(Blocked):
            self.workers["node-b"].poll_announcements()
        self.assertEqual(self.store.status("notice-1")["excluded"], 1)
        _, error = self.workers["node-a"]._post("/v1/announcements/ack",
              {"worker_id":"node-a","campaign_id":"notice-1","digest":"0"*64})
        self.assertIsNotNone(error)

    def test_reoffer_after_lost_ack_stores_once(self):
        self.publish()
        a = self.workers["node-a"]
        result, error = a._post("/v1/announcements/poll", {"worker_id": "node-a"})
        self.assertIsNone(error)
        envelope = result["announcements"][0]
        campaign, checksum = store_local(a.announcement_inbox, envelope, a.announcement_trust,
                                         "node-a", Signer(str(self.nodes["node-a"])).key_id, self.now)
        self.assertEqual(checksum, digest(envelope))
        self.now += 16
        self.assertEqual(a.poll_announcements(), 1)
        self.assertEqual(self.store.status(campaign)["acknowledged"], 1)
        with sqlite3.connect(self.root / "node-a-inbox" / "announcements.sqlite3") as db:
            self.assertEqual(db.execute("SELECT COUNT(*) FROM inbox").fetchone()[0], 1)

    def test_retained_history_cap_counts_terminal_deliveries(self):
        with patch("federation_automation.node_announcements.MAX_RETAINED_DELIVERIES", 2):
            self.publish(ttl=60)
            self.now += 61
            self.assertEqual(self.store.status("notice-1")["expired"], 2)
            self.assertTrue(self.publish(ttl=60)["duplicate"])
            with self.assertRaisesRegex(Blocked, "history capacity"):
                self.publish(campaign="notice-2")
            self.assertEqual(self.store.db.execute("SELECT COUNT(*) FROM node_announcements").fetchone()[0], 2)
            self.assertEqual(self.store.db.execute("SELECT COUNT(*) FROM node_campaigns").fetchone()[0], 1)

    def test_full_inbox_accepts_retry_but_not_new_message(self):
        self.publish()
        a = self.workers["node-a"]
        key_id = Signer(str(self.nodes["node-a"])).key_id
        result, error = a._post("/v1/announcements/poll", {"worker_id": "node-a"})
        self.assertIsNone(error)
        original = result["announcements"][0]
        with patch("federation_automation.node_announcements.MAX_INBOX_MESSAGES", 1):
            first = store_local(a.announcement_inbox, original, a.announcement_trust,
                                "node-a", key_id, self.now)
            self.assertEqual(store_local(a.announcement_inbox, original, a.announcement_trust,
                                         "node-a", key_id, self.now), first)
            self.publish(campaign="notice-2")
            result, error = a._post("/v1/announcements/poll", {"worker_id": "node-a"})
            self.assertIsNone(error)
            self.assertEqual(len(result["announcements"]), 1)
            with self.assertRaisesRegex(Blocked, "inbox capacity"):
                store_local(a.announcement_inbox, result["announcements"][0], a.announcement_trust,
                            "node-a", key_id, self.now)
        with sqlite3.connect(self.root / "node-a-inbox" / "announcements.sqlite3") as db:
            self.assertEqual(db.execute("SELECT campaign_id FROM inbox").fetchall(), [("notice-1",)])
        self.assertEqual(self.store.status("notice-2")["acknowledged"], 0)

    def test_optional_inbox_io_failure_does_not_stop_persistent_worker(self):
        a = self.workers["node-a"]
        with patch.object(a, "enroll", return_value=({}, None)), \
                patch.object(a, "poll_announcements", side_effect=sqlite3.OperationalError("fixture")), \
                patch.object(a, "claim", return_value=(None, RemoteError(403, "fixture_stop"))) as claim:
            self.assertEqual(a.run_once(), 2)
            claim.assert_called_once()
        a.once = True
        with patch.object(a, "enroll", return_value=({}, None)), \
                patch.object(a, "poll_announcements", side_effect=sqlite3.OperationalError("fixture")), \
                patch.object(a, "claim") as claim:
            self.assertEqual(a.run_once(), 1)
            claim.assert_not_called()

    def test_transport_rejects_valid_prefix_of_oversized_response(self):
        prefix = b'{}' + b' ' * (MAX_RESPONSE_BYTES - 2)
        with patch("federation_automation.remote_protocol.urlopen",
                   return_value=io.BytesIO(prefix + b'x')):
            result, error = post_json("https://example.invalid", "/v1/announcements/poll",
                                      {}, str(self.nodes["node-a"]))
        self.assertIsNone(result)
        self.assertEqual(error.code, "invalid_response")

    def test_transport_rejects_nonobject_and_deep_success_responses(self):
        for raw in (b'[]', b'null', b'[' * 3000 + b']' * 3000):
            with self.subTest(raw=raw[:8]), patch("federation_automation.remote_protocol.urlopen",
                                                 return_value=io.BytesIO(raw)):
                result, error = post_json("https://example.invalid", "/v1/announcements/poll",
                                          {}, str(self.nodes["node-a"]))
                self.assertIsNone(result)
                self.assertEqual(error.code, "invalid_response")

    def test_transport_handles_nonobject_http_error(self):
        for raw in (b'[]', b'null', b'{"error": []}', b'[' * 3000 + b']' * 3000):
            with self.subTest(raw=raw[:8]), patch("federation_automation.remote_protocol.urlopen",
                      side_effect=HTTPError("https://example.invalid", 503, "fixture", {}, io.BytesIO(raw))):
                result, error = post_json("https://example.invalid", "/v1/announcements/poll",
                                          {}, str(self.nodes["node-a"]))
                self.assertIsNone(result)
                self.assertEqual(error.status, 503)
                self.assertEqual(error.code, "http_error")


if __name__ == "__main__":
    unittest.main()
