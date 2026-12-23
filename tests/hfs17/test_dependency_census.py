"""Tests for the HFS17 dependency census and historical snapshot normalizer."""

from __future__ import annotations

import hashlib
import json
import tarfile
import tempfile
import unittest
from pathlib import Path

import sys

sys.path.insert(0, str(Path(__file__).resolve().parents[2] / "tools"))

from hfs17_dependency_census import (  # noqa: E402
    check_sbom_for_advisories,
    check_snapshot_normalization,
    classify_alerts,
    inventory_snapshot_manifests,
    version_in_ranges,
)


def alert(
    number: int,
    state: str,
    ghsa: str,
    package: str,
    manifest: str,
    severity: str = "high",
    version: str = "1.0.0",
    patched: str | None = None,
) -> dict:
    vulnerabilities = []
    if patched:
        vulnerabilities.append(
            {
                "package": {"ecosystem": "npm", "name": package},
                "vulnerable_version_range": "< " + patched,
                "first_patched_version": {"identifier": patched},
            }
        )
    return {
        "number": number,
        "state": state,
        "dependency": {
            "package": {"ecosystem": "npm", "name": package},
            "manifest_path": manifest,
            "version_requirement": version,
            "scope": "runtime",
            "relationship": "direct",
        },
        "security_advisory": {
            "ghsa_id": ghsa,
            "cve_id": None,
            "summary": f"{package} test advisory",
            "severity": severity,
            "vulnerabilities": vulnerabilities,
            "published_at": "2026-01-01T00:00:00Z",
            "updated_at": "2026-01-02T00:00:00Z",
        },
    }


class ClassifyTests(unittest.TestCase):
    def test_duplicate_snapshot_instances_deduplicate_and_split_surfaces(self):
        alerts = [
            alert(1, "open", "GHSA-A", "next", "reports/diagnostics/20260627-174933/repos/demo/package.json", "critical"),
            alert(2, "open", "GHSA-A", "next", "reports/introspection/20260627-181154/nodes/local/repositories/demo/dependencies/package.json", "critical"),
            alert(3, "open", "GHSA-B", "zod", "pnpm-lock.yaml", "high", "3.25.76", "4.6.6"),
            alert(4, "fixed", "GHSA-C", "esbuild", "reports/diagnostics/20260627-174933/repos/demo/package.json", "low", "0.27.2", "0.28.1"),
        ]
        census = classify_alerts(alerts)
        self.assertEqual(census["summary"]["open_alert_instances"], 3)
        self.assertEqual(census["summary"]["open_unique_advisories"], 2)
        self.assertEqual(census["summary"]["active"]["open_alert_instances"], 1)
        self.assertEqual(census["summary"]["active"]["unique_advisories"], 1)
        self.assertEqual(census["summary"]["historical"]["open_alert_instances"], 2)
        self.assertEqual(census["summary"]["historical"]["unique_advisories"], 1)
        self.assertEqual(census["summary"]["open_critical_high_instances"], 3)
        by_id = {a["ghsa_id"]: a for a in census["advisories"]}
        self.assertEqual(by_id["GHSA-A"]["classification"], "historical")
        self.assertEqual(by_id["GHSA-A"]["instances"], 2)
        self.assertEqual(by_id["GHSA-B"]["classification"], "active")
        self.assertEqual(by_id["GHSA-B"]["open_active_instances"], 1)
        self.assertNotIn("GHSA-C", by_id)
        self.assertEqual(census["source"]["fixed_alert_records"], 1)

    def test_mixed_advisory_is_classification_mixed(self):
        alerts = [
            alert(1, "open", "GHSA-M", "left-pad", "reports/diagnostics/20260627-174933/repos/demo/package.json"),
            alert(2, "open", "GHSA-M", "left-pad", "pnpm-lock.yaml"),
        ]
        census = classify_alerts(alerts)
        record = census["advisories"][0]
        self.assertEqual(record["classification"], "mixed")
        self.assertEqual(record["open_active_instances"], 1)
        self.assertEqual(record["open_historical_instances"], 1)


class VersionTests(unittest.TestCase):
    def test_range_operators(self):
        self.assertTrue(version_in_ranges("6.3.1", [">= 6.0.0, < 6.3.2"]))
        self.assertFalse(version_in_ranges("6.3.2", [">= 6.0.0, < 6.3.2"]))
        self.assertTrue(version_in_ranges("3.25.76", ["< 4.6.6"]))
        self.assertFalse(version_in_ranges("4.6.7", ["< 4.6.6"]))
        self.assertTrue(version_in_ranges("0.27.3", [">= 0.27.3, < 0.28.1"]))
        self.assertFalse(version_in_ranges("0.28.1", [">= 0.27.3, < 0.28.1"]))


class SbomTests(unittest.TestCase):
    def test_check_flags_vulnerable_component_and_accepts_patch(self):
        sbom = {
            "specVersion": "1.7",
            "components": [
                {"name": "zod", "version": "3.25.76", "purl": "pkg:npm/zod@3.25.76"},
                {"name": "semver", "version": "6.3.2", "purl": "pkg:npm/semver@6.3.2"},
            ],
        }
        advisories = {
            "advisories": [
                {
                    "ghsa_id": "GHSA-B",
                    "package": "zod",
                    "severity": "high",
                    "classification": "active",
                    "open_active_instances": 1,
                    "vulnerable_ranges": ["< 4.6.6"],
                    "first_patched_versions": ["4.6.6"],
                },
                {
                    "ghsa_id": "GHSA-C",
                    "package": "semver",
                    "severity": "medium",
                    "classification": "active",
                    "open_active_instances": 1,
                    "vulnerable_ranges": [">= 6.0.0, < 6.3.2"],
                    "first_patched_versions": ["6.3.2"],
                },
            ]
        }
        errors = check_sbom_for_advisories(sbom, advisories["advisories"])
        self.assertEqual(len(errors), 1)
        self.assertIn("zod@3.25.76", errors[0])
        patched = json.loads(json.dumps(sbom))
        patched["components"][0]["version"] = "4.6.7"
        patched["components"][0]["purl"] = "pkg:npm/zod@4.6.7"
        self.assertEqual(check_sbom_for_advisories(patched, advisories["advisories"]), [])


class SnapshotTests(unittest.TestCase):
    def _repo(self, root: Path) -> Path:
        repo = root / "repo"
        (repo / "reports/diagnostics/20260627-174933/repos/demo").mkdir(parents=True)
        (repo / "reports/introspection/20260627-181154/nodes/local/repositories/demo/dependencies").mkdir(parents=True)
        content = b'{"name":"demo","dependencies":{"x":"1.0.0"}}\n'
        snapshot = repo / "reports/diagnostics/20260627-174933/repos/demo/package.json.snapshot.txt"
        snapshot.write_bytes(content)
        duplicate = repo / "reports/introspection/20260627-181154/nodes/local/repositories/demo/dependencies/package.json.snapshot.txt"
        duplicate.write_bytes(content)
        with tarfile.open(repo / "reports/diagnostics-20260627-174933.tar.gz", "w:gz") as tf:
            tf.add(snapshot, arcname="reports/diagnostics/20260627-174933/repos/demo/package.json")
        with tarfile.open(repo / "reports/introspection-20260627-181154.tar.gz", "w:gz") as tf:
            tf.add(duplicate, arcname="reports/introspection/20260627-181154/nodes/local/repositories/demo/dependencies/package.json")
        return repo

    def test_inventory_hashes_duplicates_redaction_and_recovery(self):
        with tempfile.TemporaryDirectory() as tmp:
            repo = self._repo(Path(tmp))
            out = repo / "reports/historical-package-manifest-inventory.json"
            payload = inventory_snapshot_manifests(
                repo,
                out,
                private_repos=["secret-repo"],
            )
            self.assertEqual(payload["summary"]["archived_manifests"], 2)
            self.assertEqual(payload["summary"]["unique_contents"], 1)
            self.assertEqual(payload["summary"]["live_package_json_under_reports"], 0)
            self.assertTrue(payload["summary"]["all_archived_manifests_recoverable"])
            entry = payload["entries"][0]
            self.assertEqual(entry["copies"], 2)
            self.assertEqual(entry["sha256"], hashlib.sha256(b'{"name":"demo","dependencies":{"x":"1.0.0"}}\n').hexdigest())
            self.assertTrue(entry["recoverable_from"])
            errors = check_snapshot_normalization(repo, inventory_path=out)
            self.assertEqual(errors, [])

    def test_live_manifest_under_reports_fails_check(self):
        with tempfile.TemporaryDirectory() as tmp:
            repo = self._repo(Path(tmp))
            out = repo / "reports/historical-package-manifest-inventory.json"
            inventory_snapshot_manifests(repo, out)
            live = repo / "reports/diagnostics/20260627-174933/repos/demo/package.json"
            live.write_text('{"name":"demo"}\n')
            errors = check_snapshot_normalization(repo, inventory_path=out)
            self.assertTrue(any("live package.json" in e for e in errors))

    def test_private_repository_path_redacted_in_inventory(self):
        with tempfile.TemporaryDirectory() as tmp:
            repo = self._repo(Path(tmp))
            # Rename the fixture path to include a private repository marker.
            old = repo / "reports/diagnostics/20260627-174933/repos/demo/package.json.snapshot.txt"
            new = repo / "reports/diagnostics/20260627-174933/repos/secret-repo/package.json.snapshot.txt"
            new.parent.mkdir(parents=True)
            old.rename(new)
            for tarball in (repo / "reports/diagnostics-20260627-174933.tar.gz", repo / "reports/introspection-20260627-181154.tar.gz"):
                if tarball.exists():
                    tarball.unlink()
            out = repo / "reports/historical-package-manifest-inventory.json"
            payload = inventory_snapshot_manifests(repo, out, private_repos=["secret-repo"])
            text = json.dumps(payload)
            self.assertNotIn("secret-repo", text)
            self.assertTrue(payload["entries"][0]["private_identifiers_redacted"])
            self.assertEqual(payload["summary"]["archived_manifests"], 2)


if __name__ == "__main__":
    unittest.main()