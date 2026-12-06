import base64
import hashlib
import unittest
from copy import deepcopy
from federation_automation.source_verify import validate, verify


class SourceVerifyTests(unittest.TestCase):
    def setUp(self):
        self.data = b"# AIFT\n"
        self.head, self.tree = "a" * 40, "b" * 40
        self.blob = hashlib.sha1(b"blob 7\0" + self.data).hexdigest()
        self.p = {"repo": "AIFreedomTrustFederation/AIFT-OS", "head": self.head,
                  "path": "README.md", "sha256": hashlib.sha256(self.data).hexdigest()}
        root = "/repos/" + self.p["repo"] + "/git/"
        self.paths = [root + "commits/" + self.head, root + "trees/" + self.tree,
                      root + "blobs/" + self.blob]
        self.responses = [{"sha": self.head, "tree": {"sha": self.tree}},
                          {"sha": self.tree, "truncated": False, "tree": [
                              {"path": "README.md", "type": "blob", "mode": "100644",
                               "sha": self.blob, "size": len(self.data)}]},
                          {"sha": self.blob, "encoding": "base64", "size": len(self.data),
                           "content": base64.b64encode(self.data).decode()}]
        self.calls = []

    def request(self, method, path):
        self.assertEqual(method, "GET")
        self.calls.append(path)
        return self.responses[self.paths.index(path)]

    def test_positive_and_wrong_digest(self):
        self.assertEqual(verify(self, self.p)["outcome"], "verified")
        self.assertEqual(self.calls, self.paths)
        result = verify(self, dict(self.p, sha256="0" * 64))
        self.assertEqual(result["outcome"], "digest_mismatch")
        self.assertNotIn("content", result)

    def test_reject_payloads(self):
        for change in ({"head": "main"}, {"path": "../README.md"}, {"path": ".env"},
                       {"sha256": "x"}, {"path": []}, {"extra": 1},
                       {"repo": "other/repo"}, {"repo": "AIFreedomTrustFederation/.."}):
            with self.subTest(change=change), self.assertRaises(ValueError):
                validate(dict(self.p, **change))
        self.assertEqual(self.calls, [])

    def test_wrong_commit_tree_and_blob(self):
        original = deepcopy(self.responses)
        for index, key, value in ((0, "sha", "c" * 40), (1, "truncated", True),
                                  (1, "sha", "c" * 40), (2, "sha", "c" * 40),
                                  (2, "content", "!!!!"), (2, "content", "QUJDREVGRw=="),
                                  (2, "size", True), (2, "size", 200001)):
            with self.subTest(index=index, key=key, value=value):
                self.responses = deepcopy(original)
                self.responses[index][key] = value
                with self.assertRaises(ValueError):
                    verify(self, self.p)

    def test_no_symlink_submodule_or_duplicate(self):
        original = deepcopy(self.responses)
        for mode in ("120000", "160000", "040000"):
            self.responses = deepcopy(original)
            self.responses[1]["tree"][0]["mode"] = mode
            with self.assertRaises(ValueError):
                verify(self, self.p)
        self.responses = deepcopy(original)
        self.responses[1]["tree"] *= 2
        with self.assertRaises(ValueError):
            verify(self, self.p)


if __name__ == "__main__":
    unittest.main()
