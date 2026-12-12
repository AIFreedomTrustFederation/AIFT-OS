"""Termux-001 source-registry registration and controller recognition.

The public key is the founder-supplied owner key; no private key is present
or required. The SHA-256 pins the exact PEM bytes, and the controller test
proves the controller loads the same <host-id>.pem file from its registry.
"""
import hashlib
import unittest
from pathlib import Path

from cryptography.hazmat.primitives.asymmetric.ed25519 import Ed25519PublicKey
from cryptography.hazmat.primitives.serialization import load_pem_public_key

from federation_automation.remote_controller import RemoteController

ROOT = Path(__file__).resolve().parents[1]
REGISTRY = ROOT / "config" / "trusted-evidence-keys"
EXPECTED_SHA256 = "4f03ea95ffa84ab77abcd0c74e4ac021334fbf2ec9687f684a86ae54374c161d"


class TermuxRegistrationTests(unittest.TestCase):
    def test_termux_public_key_registered_with_expected_digest(self):
        path = REGISTRY / "Termux-001.pem"
        self.assertTrue(path.is_file(), "Termux-001 public key is not registered")
        data = path.read_bytes()
        self.assertEqual(hashlib.sha256(data).hexdigest(), EXPECTED_SHA256)
        key = load_pem_public_key(data)
        self.assertIsInstance(key, Ed25519PublicKey)

    def test_controller_loads_the_registered_termux_key(self):
        from tempfile import TemporaryDirectory
        with TemporaryDirectory() as tmp:
            controller = RemoteController(
                str(Path(tmp) / "controller.db"),
                str(REGISTRY),
                job_kinds=("source_verify",),
                repos=("AIFreedomTrustFederation/AIFT-OS",),
            )
            loaded = controller._worker_key("Termux-001")
            self.assertIsNotNone(loaded)
            self.assertEqual(loaded, (REGISTRY / "Termux-001.pem").read_bytes())

    def test_no_terminus_legacy_identity_in_source_registry(self):
        names = {path.name for path in REGISTRY.iterdir()}
        self.assertNotIn("TerminX-001.pem", names)
        self.assertIn("Termux-001.pem", names)


if __name__ == "__main__":
    unittest.main()
