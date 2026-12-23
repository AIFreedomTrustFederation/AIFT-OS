"""V24.2 local fixtures: no network, actual Git trees and mock publication."""
import contextlib
import importlib.util
import io
import json
import subprocess
import tempfile
import unittest
from pathlib import Path
from unittest.mock import patch

spec = importlib.util.spec_from_file_location(
    'aift_sync', Path(__file__).resolve().parents[1] / 'scripts/aift-sync.py')
sync = importlib.util.module_from_spec(spec)
spec.loader.exec_module(sync)


class ConsolidationTests(unittest.TestCase):
    def setUp(self):
        tmp = tempfile.TemporaryDirectory()
        self.addCleanup(tmp.cleanup)
        self.home = Path(tmp.name)
        self.root = self.home / 'repos'
        self.repo = self.root / 'AIFT-OS'
        self.repo.mkdir(parents=True)
        self.git('init', '-q')
        self.git('config', 'user.name', 'Fixture')
        self.git('config', 'user.email', 'fixture@example.invalid')
        self.git('config', 'commit.gpgsign', 'false')
        self.git('remote', 'add', 'origin', 'https://github.com/AIFreedomTrustFederation/AIFT-OS.git')
        (self.repo / 'README.md').write_text('Fixture\n')
        self.git('add', '.')
        self.git('commit', '-qm', 'fixture')
        self.git('update-ref', 'refs/remotes/origin/main', 'HEAD')
        self.git('symbolic-ref', 'refs/remotes/origin/HEAD', 'refs/remotes/origin/main')
        self.name = 'aift-discover.sh'
        self.source = self.home / self.name
        self.source.write_text('#!/bin/sh\necho fixture\n')
        home_patch = patch.object(Path, 'home', return_value=self.home)
        home_patch.start()
        self.addCleanup(home_patch.stop)

    def git(self, *args):
        return subprocess.check_output(['git', '-C', str(self.repo), *args])

    def plan(self):
        return sync.ownership_batch(self.root, [self.name])[0]

    def test_explicit_mapping_and_no_local_copy(self):
        empty, proposed, _ = sync.ownership_batch(self.root, [])
        self.assertEqual(empty['files'], 0)
        self.assertEqual(proposed[0]['owner'], 'AIFT-OS')
        plan = self.plan()
        entry = plan['groups'][0]['files'][0]
        self.assertEqual(entry['path'], 'scripts/termux-imports/aift-discover.sh')
        self.assertEqual(entry['mode'], '100644')
        self.assertEqual(entry['sha256'], sync.sha(self.source.read_bytes()))
        self.assertFalse((self.repo / entry['path']).exists())

    def test_changed_approval_blocks_before_network(self):
        approval = sync.sha(sync.canonical(self.plan()))
        self.source.write_text('#!/bin/sh\necho changed\n')
        with patch.object(sync, 'api') as api, self.assertRaises(sync.Blocked):
            sync.ownership_publish(self.root, [self.name], approval)
        api.assert_not_called()

    def test_cached_match_blocks_upload(self):
        (self.repo / 'already.sh').write_bytes(self.source.read_bytes())
        self.git('add', '.')
        self.git('commit', '-qm', 'canonical')
        self.git('update-ref', 'refs/remotes/origin/main', 'HEAD')
        with self.assertRaises(sync.Blocked):
            self.plan()

    def test_unmapped_and_duplicate_selection_held(self):
        (self.home / 'purge-all-git-clones.sh').write_text('#!/bin/sh\ntrue\n')
        for names in (['purge-all-git-clones.sh'], [self.name, self.name]):
            with self.assertRaises(sync.Blocked):
                sync.ownership_batch(self.root, names)

    def test_publish_preserves_source_and_checkout(self):
        approval = sync.sha(sync.canonical(self.plan()))
        with patch.object(sync, 'remote_base') as base, patch.object(sync, 'guard_import_prs') as guard, patch.object(sync, 'publish_group', return_value={'status': 'DRAFT_PUBLISHED'}) as publish, contextlib.redirect_stdout(io.StringIO()):
            self.assertEqual(sync.ownership_publish(self.root, [self.name], approval), 0)
        base.assert_called_once()
        guard.assert_called_once()
        publish.assert_called_once()
        self.assertTrue(self.source.is_file())
        self.assertEqual(self.git('status', '--porcelain'), b'')

    def test_overlapping_pending_pr_blocks(self):
        group = self.plan()['groups'][0]
        pr = {'number': 1, 'head': {'ref': 'aift/termux-sync-other'}}
        files = [{'filename': group['files'][0]['path']}]
        with patch.object(sync, 'repo_api', side_effect=[[pr], files]), self.assertRaises(sync.Blocked):
            sync.guard_import_prs(group)

    def test_inbound_no_network_and_dirty_hold(self):
        (self.repo / 'README.md').write_text('local edit\n')
        out = io.StringIO()
        with patch.object(sync, 'api') as api, contextlib.redirect_stdout(out):
            self.assertEqual(sync.inbound_plan(self.root), 0)
        api.assert_not_called()
        result = json.loads(out.getvalue())
        self.assertFalse(result['objects_fetched'])
        self.assertEqual(result['repositories'][0]['status'], 'HOLD_LOCAL_WORK')
        self.assertEqual((self.repo / 'README.md').read_text(), 'local edit\n')


if __name__ == '__main__':
    unittest.main()
