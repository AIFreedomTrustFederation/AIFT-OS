import hashlib
import importlib.util
import json
from pathlib import Path
import tempfile
import tarfile
import unittest

SOURCE = Path(__file__).resolve().parents[1] / "scripts/aift_node_handoff.py"
spec = importlib.util.spec_from_file_location("aift_node_handoff", SOURCE)
handoff = importlib.util.module_from_spec(spec)
spec.loader.exec_module(handoff)


class NodeHandoffTest(unittest.TestCase):
    def setUp(self):
        self.temp = tempfile.TemporaryDirectory()
        self.addCleanup(self.temp.cleanup)
        self.home = Path(self.temp.name).resolve()

    def write(self, rel, data):
        path = self.home / rel
        path.parent.mkdir(parents=True, exist_ok=True)
        path.write_bytes(data)
        return path

    def test_inventory_is_allowlisted_and_does_not_execute(self):
        source = b'#!/usr/bin/env bash\nexit 44\n'
        self.write(".local/bin/aift-sync", source)
        self.write(".aift/federation-identity/private.pem", b"PRIVATE_KEY_SENTINEL")
        entries, sources = handoff.inventory(self.home, "termux")
        self.assertEqual(entries["sync"]["syntax"], "pass")
        self.assertEqual(entries["sync"]["sha256"], hashlib.sha256(source).hexdigest())
        self.assertEqual(entries["identity"]["status"], "missing")
        self.assertNotIn("PRIVATE_KEY_SENTINEL", json.dumps(entries))
        self.assertEqual(sources, {"sync": source})
        self.assertNotIn("bridge-cloud", entries)

    def test_symlink_not_read(self):
        secret = self.write("secret", b"secret")
        link = self.home / ".local/bin/aift-sync"
        link.parent.mkdir(parents=True)
        link.symlink_to(secret)
        entries, sources = handoff.inventory(self.home, "cloud")
        self.assertEqual(entries["sync"]["status"], "unsafe_path")
        self.assertNotIn("sync", sources)

    def test_invalid_and_oversized_sources(self):
        self.write(".local/bin/aift-sync", b"x" * (handoff.MAX_SOURCE + 1))
        self.write(".local/bin/aift-compute-pilot.py", b"def broken(\n")
        entries, _ = handoff.inventory(self.home, "cloud")
        self.assertEqual(entries["sync"]["status"], "unsafe_type_or_size")
        self.assertEqual(entries["compute-pilot-python"]["syntax"], "fail")
        self.assertIn("bridge-cloud", entries)
        self.assertNotIn("supervisor", entries)

    def test_capsule_explicit_only_and_no_overwrite(self):
        source = b"echo test\n"
        capsule = self.home / "source.tar.gz"
        handoff.private_capsule(capsule, {"sync": source}, b"{}")
        with tarfile.open(capsule) as archive:
            self.assertEqual(set(archive.getnames()), {"source/sync", "inventory.json"})
            self.assertEqual(archive.extractfile("source/sync").read(), source)
        with self.assertRaises(FileExistsError):
            handoff.private_capsule(capsule, {}, b"{}")


if __name__ == "__main__":
    unittest.main()
