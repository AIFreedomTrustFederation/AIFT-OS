"""Transport hardening tests for the authenticated remote-worker client.

These tests exercise the shared client transport directly: redirects must not
be followed, malformed JSON must not be treated as a result, and responses
above the controller response cap must fail closed. They use loopback HTTP
only for the local test server; production controller traffic remains HTTPS.
"""
import json
import threading
import unittest
from http.server import BaseHTTPRequestHandler, HTTPServer
from tempfile import TemporaryDirectory
from pathlib import Path

from federation_automation.hostkey import generate as generate_key
from federation_automation.remote_protocol import RemoteError, post_json


class _Handler(BaseHTTPRequestHandler):
    counts = {}

    def log_message(self, format, *args):
        return

    def _count(self):
        _Handler.counts[self.path] = _Handler.counts.get(self.path, 0) + 1

    def do_POST(self):
        length = int(self.headers.get("Content-Length", "0"))
        if length:
            self.rfile.read(length)
        self._count()
        if self.path == "/redirect":
            self.send_response(302)
            self.send_header("Location", "/other")
            self.send_header("Content-Length", "0")
            self.end_headers()
        elif self.path == "/bad-json":
            payload = b"not-json"
            self.send_response(200)
            self.send_header("Content-Type", "application/json")
            self.send_header("Content-Length", str(len(payload)))
            self.end_headers()
            self.wfile.write(payload)
        elif self.path in ("/array", "/null", "/deep", "/error-array", "/error-shape", "/error-large"):
            status = 503 if self.path.startswith("/error-") else 200
            payload = {
                "/array": b"[]",
                "/null": b"null",
                "/deep": b"[" * 2000 + b"]" * 2000,
                "/error-array": b"[]",
                "/error-shape": b'{"error": [], "message": {}}',
                "/error-large": b'{"error":"busy"}' + b" " * 65536,
            }[self.path]
            self.send_response(status)
            self.send_header("Content-Type", "application/json")
            self.send_header("Content-Length", str(len(payload)))
            self.end_headers()
            self.wfile.write(payload)
        elif self.path == "/large":
            self.send_response(200)
            self.send_header("Content-Type", "application/json")
            self.send_header("Content-Length", str(2 * 1024 * 1024))
            self.end_headers()
            self.wfile.write(b"x" * 1024)
            self.close_connection = True
        else:
            payload = json.dumps({"ok": True}).encode()
            self.send_response(200)
            self.send_header("Content-Type", "application/json")
            self.send_header("Content-Length", str(len(payload)))
            self.end_headers()
            self.wfile.write(payload)


class RemoteTransportTests(unittest.TestCase):
    def setUp(self):
        self.temp = TemporaryDirectory()
        self.addCleanup(self.temp.cleanup)
        self.key = generate_key(str(Path(self.temp.name) / "transport.pem"), "transport")
        _Handler.counts = {}
        self.server = HTTPServer(("127.0.0.1", 0), _Handler)
        self.port = self.server.server_address[1]
        self.thread = threading.Thread(target=self.server.serve_forever, daemon=True)
        self.thread.start()
        self.addCleanup(self.server.shutdown)
        self.addCleanup(self.server.server_close)
        self.base = "http://127.0.0.1:%d" % self.port

    def _post(self, path, payload=None):
        return post_json(self.base, path, payload or {},
                         str(Path(self.temp.name) / "transport.pem"),
                         timeout=5, allow_http=True)

    def test_redirect_is_not_followed(self):
        status, error = self._post("/redirect")
        self.assertIsNone(status)
        self.assertIsNotNone(error)
        self.assertEqual(error.code, "redirect_not_allowed")
        self.assertEqual(_Handler.counts.get("/other", 0), 0)

    def test_malformed_json_fails_closed(self):
        status, error = self._post("/bad-json")
        self.assertIsNone(status)
        self.assertIsNotNone(error)
        self.assertEqual(error.code, "invalid_response")

    def test_nonobject_or_deep_success_fails_closed(self):
        for path in ("/array", "/null", "/deep"):
            with self.subTest(path=path):
                result, error = self._post(path)
                self.assertIsNone(result)
                self.assertEqual(error.code, "invalid_response")

    def test_malformed_or_oversized_http_error_is_contained(self):
        for path in ("/error-array", "/error-shape", "/error-large"):
            with self.subTest(path=path):
                result, error = self._post(path)
                self.assertIsNone(result)
                self.assertEqual(error.status, 503)
                self.assertEqual(error.code, "http_error")
                self.assertTrue(error.retryable)

    def test_oversized_response_fails_closed(self):
        status, error = self._post("/large")
        self.assertIsNone(status)
        self.assertIsNotNone(error)
        self.assertEqual(error.code, "response_too_large")
        self.assertEqual(_Handler.counts.get("/large", 0), 1)


if __name__ == "__main__":
    unittest.main()
