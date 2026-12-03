"""Regression tests for the read-only Dependabot inventory."""
import json
import unittest
from unittest.mock import patch

from federation_automation.core import Blocked, READ, SECURITY_READ, work
from federation_automation.dependabot_alerts import PAGE_SIZE, scan

REPO = "AIFreedomTrustFederation/AIFT-Forge"


def alert(number, severity, patch="8.1.2"):
    return {"number": number, "state": "open",
            "dependency": {"package": {"ecosystem": "npm", "name": "tar"},
                           "manifest_path": "pnpm-lock.yaml"},
            "security_vulnerability": {"severity": severity,
                                       "vulnerable_version_range": "<8.0.0",
                                       "first_patched_version": (
                                           None if patch is None else {"identifier": patch})},
            "security_advisory": {"ghsa_id": "GHSA-test"}}


class API:
    def __init__(self, responses):
        self.responses = responses
        self.calls = []

    def request(self, method, path):
        self.calls.append((method, path))
        severity = path.split("severity=")[1].split("&")[0]
        response = self.responses.get(severity, [])
        if isinstance(response, Exception):
            raise response
        return response


class DependabotScanTests(unittest.TestCase):
    def test_prioritization_and_read_only(self):
        api = API({"critical": [alert(3, "critical")],
                   "high": [alert(8, "high", None), alert(2, "high")]})
        result = scan(api, REPO)
        self.assertEqual([a["number"] for a in result["alerts"]], [3, 2, 8])
        self.assertTrue(result["coverage_complete"])
        self.assertFalse(result["remediation_verified"])
        self.assertIsNone(result["alerts"][2]["first_patched_version"])
        self.assertEqual(len(api.calls), 4)
        self.assertTrue(all(m == "GET" for m, _ in api.calls))

    def test_full_page_is_not_complete(self):
        result = scan(API({"high": [alert(i, "high") for i in range(1, PAGE_SIZE + 1)]}), REPO)
        self.assertFalse(result["coverage_complete"])
        self.assertEqual(result["capped_severities"], ["high"])

    def test_empty_is_not_remediation_proof(self):
        result = scan(API({}), REPO)
        self.assertEqual(result["alerts"], [])
        self.assertFalse(result["remediation_verified"])

    def test_unavailable_is_not_empty(self):
        with self.assertRaises(Blocked):
            scan(API({"high": Blocked("unavailable")}), REPO)

    def test_duplicate_rejected(self):
        with self.assertRaises(Blocked):
            scan(API({"high": [alert(1, "high"), alert(1, "high")]}), REPO)

    def test_wrong_severity_rejected(self):
        with self.assertRaises(Blocked):
            scan(API({"high": [alert(1, "low")]}), REPO)

    def test_non_open_rejected(self):
        item = alert(1, "high")
        item["state"] = "fixed"
        with self.assertRaises(Blocked):
            scan(API({"high": [item]}), REPO)

    def test_outside_scope_rejected(self):
        with self.assertRaises(Blocked):
            scan(API({}), "other/repo")

    def test_missing_fields_rejected(self):
        item = alert(1, "high")
        del item["dependency"]["manifest_path"]
        with self.assertRaises(Blocked):
            scan(API({"high": [item]}), REPO)



class IntegrationTests(unittest.TestCase):
    def test_opt_in_uses_separate_read_only_token(self):
        class RepoAPI:
            def request(self, method, path):
                if method != "GET":
                    raise AssertionError("write attempted")
                if path == "/repos/" + REPO:
                    return {"full_name": REPO}
                if "/pulls?" in path:
                    return []
                raise AssertionError(path)

        class Auth:
            def __init__(self):
                self.grants = []

            def token(self, repo, permissions):
                self.grants.append((repo, permissions))
                if permissions == READ:
                    return RepoAPI()
                if permissions == SECURITY_READ:
                    return API({"high": [alert(1, "high")]})
                raise AssertionError(permissions)

        job = {"kind": "audit", "payload": json.dumps({"repo": REPO})}
        auth = Auth()
        with patch.dict("os.environ", {"AIFT_ENABLE_DEPENDABOT_DISCOVERY": "1"}):
            outcome = work(job, auth)
        self.assertEqual(outcome["dependabot"]["alerts"][0]["number"], 1)
        self.assertEqual(auth.grants, [(REPO, READ), (REPO, SECURITY_READ)])
        auth = Auth()
        with patch.dict("os.environ", {"AIFT_ENABLE_DEPENDABOT_DISCOVERY": "0"}):
            outcome = work(job, auth)
        self.assertNotIn("dependabot", outcome)
        self.assertEqual(auth.grants, [(REPO, READ)])


if __name__ == "__main__":
    unittest.main()
