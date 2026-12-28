"""A read-only source verification request must stay bound to its validated input."""
import base64
import hashlib
import unittest
from federation_automation.source_verify import verify


class SourceSnapshotTests(unittest.TestCase):
    def test_caller_mutation_cannot_change_path_or_expected_digest(self):
        data = b'reviewed source\n'
        blob = hashlib.sha1(b'blob ' + str(len(data)).encode() + b'\0' + data,
                            usedforsecurity=False).hexdigest()
        head, tree = 'a' * 40, 'b' * 40
        expected = hashlib.sha256(data).hexdigest()
        payload = {'repo': 'AIFreedomTrustFederation/AIFT-OS', 'head': head,
                   'path': 'README.md', 'sha256': expected}
        calls = []

        class Api:
            def request(self, method, path):
                calls.append((method, path))
                if path.endswith('/commits/' + head):
                    payload.update(path='.env', sha256='0' * 64)
                    return {'sha': head, 'tree': {'sha': tree}}
                if path.endswith('/trees/' + tree):
                    return {'sha': tree, 'truncated': False, 'tree': [
                        {'path': 'README.md', 'type': 'blob', 'mode': '100644',
                         'sha': blob, 'size': len(data)}]}
                if path.endswith('/blobs/' + blob):
                    return {'sha': blob, 'encoding': 'base64', 'size': len(data),
                            'content': base64.b64encode(data).decode()}
                raise AssertionError('unexpected API call')

        result = verify(Api(), payload)
        self.assertEqual(result['outcome'], 'verified')
        self.assertEqual(result['path'], 'README.md')
        self.assertEqual(result['expected_sha256'], expected)
        self.assertEqual(len(calls), 3)

    def test_non_dict_remains_rejected(self):
        with self.assertRaises(ValueError):
            verify(None, [('repo', 'AIFreedomTrustFederation/AIFT-OS')])
