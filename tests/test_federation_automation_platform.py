"""Cross-platform evidence compatibility and security tests."""

import base64
import os
import subprocess
import tempfile
import unittest

from pathlib import Path

from federation_automation import evidence, hostkey


class PlatformCompatibilityTests(unittest.TestCase):

    def setUp(self):

        self.temp = tempfile.TemporaryDirectory()
        self.addCleanup(self.temp.cleanup)

        self.root = Path(self.temp.name)

        self.key = self.root / "fixture.pem"

        hostkey.generate(
            str(self.key),
            "platform-fixture"
        )

    def test_native_signature_matches_openssl(self):

        message = b"AIFT interoperability fixture"

        signer = evidence.Signer(str(self.key))

        native = base64.b64decode(
            signer.sign(message),
            validate=True
        )

        fixture = self.root / "message.bin"
        fixture.write_bytes(message)

        reference = subprocess.check_output(
            [
                "openssl", "pkeyutl",
                "-sign",
                "-inkey", str(self.key),
                "-rawin",
                "-in", str(fixture)
            ],
            timeout=20
        )

        self.assertEqual(len(native), 64)
        self.assertEqual(native, reference)

    def test_changed_signing_key_is_rejected(self):

        signer = evidence.Signer(str(self.key))

        replacement = self.root / "replacement.pem"

        hostkey.generate(
            str(replacement),
            "replacement-fixture"
        )

        os.replace(replacement, self.key)

        with self.assertRaises(evidence.Blocked):
            signer.sign(b"must be rejected")

    def test_publication_never_overwrites(self):

        target = self.root / "existing"
        target.write_bytes(b"preserved")

        source = self.root / "candidate"
        source.write_bytes(b"replacement")
        source.chmod(0o600)

        with self.assertRaises(FileExistsError):

            hostkey._publish_key_noreplace(
                source, target
            )

        self.assertEqual(
            target.read_bytes(),
            b"preserved"
        )

    def test_publication_rejects_existing_symlink(self):

        protected = self.root / "protected"
        protected.write_bytes(b"preserved")

        target = self.root / "existing-link"
        target.symlink_to(protected)

        source = self.root / "candidate"
        source.write_bytes(b"replacement")
        source.chmod(0o600)

        with self.assertRaises(FileExistsError):

            hostkey._publish_key_noreplace(
                source, target
            )

        self.assertTrue(target.is_symlink())

        self.assertEqual(
            protected.read_bytes(),
            b"preserved"
        )


    def test_atomic_publication_without_os_link(self):
        """Exercise Android fallback even on Linux."""
        from unittest.mock import patch

        source = self.root / "fallback-source"
        target = self.root / "fallback-target"

        source.write_bytes(b"original")
        source.chmod(0o600)

        with patch.object(os, "link", None, create=True):

            hostkey._publish_key_noreplace(
                source, target
            )

            self.assertEqual(
                target.read_bytes(), b"original"
            )

            self.assertEqual(
                target.stat().st_mode & 0o777,
                0o600
            )

            replacement = self.root / "fallback-new"
            replacement.write_bytes(b"replacement")

            with self.assertRaises(FileExistsError):

                hostkey._publish_key_noreplace(
                    replacement, target
                )

            self.assertEqual(
                target.read_bytes(), b"original"
            )


if __name__ == "__main__":
    unittest.main()
