import gzip
import hashlib
import os
from pathlib import Path
import tempfile
from types import SimpleNamespace
import unittest
from unittest.mock import Mock, patch

from artifact_retention import Refuse
import prepare_rehearsal
from rehearsal_storage_test_fixture import supply_scoped_policy
import prepare_successor
import prepared_image_content


class HostedPreparationTests(unittest.TestCase):
    def test_supervised_path_validation_before_render(self):
        with tempfile.TemporaryDirectory() as temp:
            package = Path(temp).resolve()
            policy = {name: '/srv/' + name for name in prepare_rehearsal.FIELDS}
            policy.update(source_lease_uid=None, source_owner_uid=0)
            config = dict(mode='bounded', source='/srv/source', source_sha256='a'*64,
                          runner='/srv/runner', runner_sha256='b'*64, revision='c'*40,
                          operation='new')
            supply_scoped_policy(package, policy, config['runner_sha256'])
            self.assertIn('from bounded_rehearsal import execute',
                          prepare_rehearsal.render(config, policy, package))
            with (patch.object(prepare_rehearsal, 'validate_policy') as validate,
                  self.assertRaisesRegex(Refuse, 'source and runner must use distinct paths')):
                prepare_rehearsal.render(
                    dict(config, runner=config['source'], runner_sha256=config['source_sha256']),
                    policy, package)
            validate.assert_not_called()
            for change in ({'root': '/srv/with spaces'}, {'lease': '/srv/with:colon'}):
                with self.subTest(change=change), self.assertRaisesRegex(Refuse, 'literal systemd-safe'):
                    prepare_rehearsal.render(config, dict(policy, **change), package)

    def test_absolute_command_operands_and_standalone_literals(self):
        for code, expected in [
            ("subprocess.run('/usr/bin/cp /srv/old/data /srv/new/data', shell=True)", True),
            ("subprocess.run(['/usr/bin/bash', '-ec', '/usr/bin/cp /srv/old/data /srv/new/data'])", True),
            ("""subprocess.run(args='/usr/bin/cp "/srv/old/data space" /srv/new/data', shell=True)""", True),
            ("path = '/srv/old sibling/data'", False),
            ("path = '/srv/old:sibling/data'", False),
        ]:
            with self.subTest(code=code):
                self.assertIs(prepare_successor.references_root(code, '/srv/old'), expected)

    def test_successful_sync_does_not_mask_concurrent_name_replacement(self):
        with tempfile.TemporaryDirectory() as temp:
            directory = Path(temp).resolve()
            keep = directory / 'image_layers.py'
            sync = os.fsync
            def synced(fd):
                sync(fd)
                if os.path.samestat(os.fstat(fd), directory.stat()):
                    if not keep.exists() or keep.read_text() == 'replace':
                        return
                    keep.unlink()
                    keep.write_text('replace')
            with patch.object(prepare_successor.os, 'fsync', side_effect=synced):
                with self.assertRaisesRegex(RuntimeError, 'was replaced'):
                    prepare_successor.publish_outputs(directory, {'image_layers.py': b'ours', 'rehearse.py': b'data'})
            self.assertEqual(keep.read_text(), 'replace')
            self.assertFalse((directory / 'rehearse.py').exists())

    def test_bounded_logical_size_rejected_before_extraction(self):
        plain = b'bounded fixture'
        raw = gzip.compress(plain)
        diff = 'sha256:' + hashlib.sha256(plain).hexdigest()
        mock_archive = Mock()
        mock_archive.next.return_value = SimpleNamespace(
            name='fcd', isreg=lambda: True, type=prepared_image_content.tarfile.REGTYPE, mode=0o555,
            offset=0, offset_data=prepared_image_content.tarfile.BLOCKSIZE, pax_headers={}, sparse=None,
            uid=0, gid=0, uname='', gname='', linkname='', devmajor=0, devminor=0,
            size=prepared_image_content.MAX_OVERLAY + 1)
        with patch.object(prepared_image_content.tarfile, 'open', return_value=None) as opened:
            # Replace the context manager's yielded archive without writing a tar.
            from contextlib import nullcontext
            opened.return_value = nullcontext(mock_archive)
            with self.assertRaisesRegex(ValueError, 'qualified fcd'):
                prepared_image_content.verify_binary_layer(
                    {'mediaType': prepared_image_content.GZIP_LAYER}, raw, diff, None)
        mock_archive.extractfile.assert_not_called()
