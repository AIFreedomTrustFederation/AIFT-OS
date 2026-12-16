"""Contract tests for tools/federation-modules/validate_modules.py."""
import copy
import json
import subprocess
import sys
import tempfile
import unittest
from pathlib import Path

ROOT = Path(__file__).resolve().parents[1]
TOOL = ROOT / 'tools' / 'federation-modules' / 'validate_modules.py'
HEAD = 'a' * 40


def module(name, provides, requires=(), native=(), verify='make verify'):
    return {
        'name': name,
        'workspacePath': '${AIFT_WORKSPACE}/' + name,
        'federation': {'controlPlane': '${AIFT_WORKSPACE}/aift-os.sh'},
        'commands': {'verify': verify},
        'module': {
            'id': f'federation:module:{name}',
            'kind': 'test',
            'revision': {'binding': 'exact-git-head', 'recordedBy': 'registry'},
            'provides': [f'federation:capability:{c}' for c in provides],
            'requires': [f'federation:capability:{c}' for c in requires],
            'dependencies': {'native': [f'federation:module:{n}' for n in native], 'external': []},
            'lifecycle': {'verify': verify},
            'resources': {'runtimes': [{'name': 'python3'}], 'network': 'none', 'secrets': [], 'permissions': []},
            'offline': {'operable': 'full', 'detail': 'local'},
            'recovery': {'source': 'git', 'verifyAfterRestore': 'lifecycle.verify'},
            'acceptance': {'gates': [{'id': 'verify', 'command': 'lifecycle.verify', 'kind': 'executable'}],
                           'ledger': 'AIFT-OS:registry/acceptance-baseline.json',
                           'classification': ['verified', 'partial', 'failed', 'unverified']},
            'visibility': 'public',
        },
    }


class ValidateModulesTests(unittest.TestCase):
    def setUp(self):
        self.tmp = tempfile.TemporaryDirectory()
        self.addCleanup(self.tmp.cleanup)
        self.ws = Path(self.tmp.name)

    def write(self, data, name=None):
        repo = self.ws / (name or data['name'])
        repo.mkdir(exist_ok=True)
        (repo / 'aift.repo.json').write_text(json.dumps(data))

    def run_tool(self, *args):
        return subprocess.run([sys.executable, '-B', str(TOOL), *args], text=True, capture_output=True)

    def workspace(self):
        return self.run_tool('--workspace', str(self.ws))

    def test_connected_federation_passes(self):
        self.write(module('os', ['os.index']))
        self.write(module('runtime', ['runtime.verify'], requires=['os.index'], native=['os']))
        result = self.workspace()
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertIn('Validated 2 module manifest(s)', result.stdout)

    def test_placeholder_verify_is_rejected(self):
        self.write(module('docs', ['docs.read'], verify='git status --short'))
        result = self.workspace()
        self.assertEqual(result.returncode, 1)
        self.assertIn('placeholder that tests nothing', result.stderr)

    def test_unresolved_capability_and_dependency_are_rejected(self):
        self.write(module('os', ['os.index']))
        self.write(module('runtime', ['runtime.verify'], requires=['missing.cap'], native=['ghost']))
        result = self.workspace()
        self.assertEqual(result.returncode, 1)
        self.assertIn('missing.cap is provided by no module', result.stderr)
        self.assertIn('federation:module:ghost is not a declared module', result.stderr)

    def test_duplicate_module_id_is_rejected(self):
        self.write(module('os', ['os.index']))
        duplicate = module('os', ['other.cap'])
        duplicate['name'] = 'os-copy'
        self.write(duplicate, 'os-copy')
        result = self.workspace()
        self.assertEqual(result.returncode, 1)
        self.assertIn('already declared', result.stderr)

    def test_machine_specific_path_is_rejected(self):
        data = module('docs', ['docs.read'])
        data['workspacePath'] = '/data/data/com.termux/files/home/AIFT/docs'
        data['federation']['controlPlane'] = '/data/data/com.termux/files/home/AIFT/aift-os.sh'
        self.write(data)
        result = self.workspace()
        self.assertEqual(result.returncode, 1)
        self.assertIn('machine-specific path', result.stderr)

    def test_missing_module_fields_are_rejected(self):
        data = module('docs', ['docs.read'])
        del data['module']['offline']
        data['module']['resources']['network'] = 'sometimes'
        self.write(data)
        result = self.workspace()
        self.assertEqual(result.returncode, 1)
        self.assertIn('missing offline', result.stderr)
        self.assertIn("'sometimes' not in", result.stderr)

    def test_expected_count_is_enforced(self):
        self.write(module('os', ['os.index']))
        result = self.run_tool('--workspace', str(self.ws), '--expect', '2')
        self.assertEqual(result.returncode, 1)
        self.assertIn('expected 2 manifests, found 1', result.stderr)

    def baseline(self, **overrides):
        data = {
            'classification': ['verified', 'partial', 'failed', 'unverified'],
            'modules': [
                {'name': 'os', 'head': HEAD, 'status': 'verified', 'gates': [{'id': 'verify', 'result': 'pass'}]},
                {'name': 'docs', 'head': HEAD, 'status': 'failed', 'gates': [{'id': 'verify', 'result': 'fail'}]},
            ],
            'private': {'verified': 1, 'partial': 0, 'failed': 0, 'unverified': 0},
            'summary': {'verified': 2, 'partial': 0, 'failed': 1, 'unverified': 0, 'total': 3},
        }
        data.update(overrides)
        path = self.ws / 'baseline.json'
        path.write_text(json.dumps(data))
        return self.run_tool('--baseline', str(path))

    def test_consistent_baseline_passes(self):
        result = self.baseline()
        self.assertEqual(result.returncode, 0, result.stderr)

    def test_baseline_counts_must_reconcile(self):
        result = self.baseline(summary={'verified': 3, 'partial': 0, 'failed': 1, 'unverified': 0, 'total': 4})
        self.assertEqual(result.returncode, 1)
        self.assertIn('does not match entries', result.stderr)

    def test_verified_requires_all_gates_to_pass(self):
        entries = [{'name': 'os', 'head': HEAD, 'status': 'verified',
                    'gates': [{'id': 'verify', 'result': 'pass'}, {'id': 'build', 'result': 'fail'}]}]
        result = self.baseline(modules=entries, private={},
                               summary={'verified': 1, 'partial': 0, 'failed': 0, 'unverified': 0, 'total': 1})
        self.assertEqual(result.returncode, 1)
        self.assertIn('verified requires every gate to pass', result.stderr)

    def test_baseline_requires_exact_heads(self):
        entries = [{'name': 'os', 'head': 'main', 'status': 'unverified', 'gates': []}]
        result = self.baseline(modules=entries, private={},
                               summary={'verified': 0, 'partial': 0, 'failed': 0, 'unverified': 1, 'total': 1})
        self.assertEqual(result.returncode, 1)
        self.assertIn('exact 40-character commit', result.stderr)


if __name__ == '__main__':
    unittest.main()
