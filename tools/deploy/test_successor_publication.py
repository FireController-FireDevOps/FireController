"""Bounded successor validation and local-only write-failure regression tests."""
from contextlib import redirect_stdout
import hashlib
from io import StringIO
import json
import os
import stat
from pathlib import Path
import sys
from tempfile import TemporaryDirectory
from types import SimpleNamespace
import unittest
from unittest.mock import Mock, patch

import artifact_retention
from artifact_retention import Refuse
import prepare_successor as successor
from rehearsal_storage_test_fixture import supply_scoped_policy


class SuccessorPublicationTests(unittest.TestCase):
    def setUp(self):
        temporary = TemporaryDirectory()
        self.addCleanup(temporary.cleanup)
        home = Path(temporary.name).resolve()
        self.package = home / 'package'
        self.package.mkdir()
        self.target = home / 'operation'
        self.target.mkdir()
        self.config = {
            'mode': 'bounded', 'source': str(home / 'source.sqlite'),
            'runner': str(home / 'runner'), 'source_sha256': 'a' * 64,
            'runner_sha256': 'b' * 64, 'revision': 'c' * 40, 'operation': 'trial_1',
        }
        self.policy = {
            'root': str(home / 'rehearsal'), 'budget_lease': str(home / 'budget.lock'),
            'source_lease': str(home / 'source.lock'), 'source_lease_uid': None,
            'source_owner_uid': 1024, 'lease': str(home / 'consumer.lock'),
        }
        self.original_operation = str(home / 'old')
        template = f"from pathlib import Path\nR = Path({self.original_operation!r})\n"
        files = {'image_layers.py': '# local helper\n',
                 'image-next-template.py': template + 'image_path = R / "image"\n',
                 'rollout-next-template.py': template + 'rollout_path = R / "rollout"\n'}
        for name, body in files.items():
            (self.package / name).write_text(body)
        scope_hashes = supply_scoped_policy(self.package, self.policy, self.config['runner_sha256'])
        self.manifest = {
            'source': 'd' * 40, 'original_operation': self.original_operation,
            'sha256': scope_hashes | {name: hashlib.sha256(body.encode()).hexdigest() for name, body in files.items()},
            'rehearsal_policy': self.policy,
        }

    def prepare(self):
        (self.package / 'manifest.json').write_text(json.dumps(self.manifest))
        return successor.prepare(self.package, self.target, self.config)

    def test_invalid_arguments_are_refused_before_any_output(self):
        for data, field, value in (
            (self.policy, 'source_lease_uid', json.loads('1e999')),
            (self.policy, 'source_lease_uid', True),
            (self.policy, 'source_owner_uid', 6.0),
            (self.policy, 'source_owner_uid', -1),
            (self.policy, 'source_owner_uid', 2**32 - 1),
            (self.config, 'runner', 4),
            (self.config, 'source', 'relative'),
            (self.config, 'revision', False),
            (self.config, 'source_sha256', 'not-a-digest'),
            (self.config, 'operation', 'nested/name'),
        ):
            with self.subTest(field=field, value=value):
                saved = data[field]
                data[field] = value
                try:
                    with self.assertRaisesRegex(Refuse, field):
                        self.prepare()
                    self.assertEqual(list(self.target.iterdir()), [])
                finally:
                    data[field] = saved

    def test_rendered_entrypoint_uses_exact_checked_values(self):
        result = self.prepare()
        self.assertEqual(result['state'], 'prepared_only')
        for name, digest in result['outputs'].items():
            self.assertEqual(hashlib.sha256((self.target / name).read_bytes()).hexdigest(), digest)
        invoke = Mock(return_value={'state': 'fixture'})
        with (patch.dict(sys.modules, {'bounded_rehearsal': SimpleNamespace(execute=invoke)}),
              patch.object(artifact_retention, 'require_entrypoint_report'),
              patch.object(sys, 'path', list(sys.path)), redirect_stdout(StringIO())):
            exec(compile((self.target / 'rehearse.py').read_bytes(), 'rehearse.py', 'exec'), {})
        expected = self.policy | {key: value for key, value in self.config.items() if key != 'mode'}
        invoke.assert_called_once_with(**expected, supervised=True, max_database_bytes=1024**3)

    def test_second_fsync_failure_rolls_back_and_retry_succeeds(self):
        untouched = self.target / 'untouched'
        untouched.write_text('prior contents')
        sync = os.fsync
        count = 0

        def fail_second(fd):
            nonlocal count
            count += 1
            if count == 2:
                raise OSError('fixture write failure')
            sync(fd)

        with patch.object(successor.os, 'fsync', side_effect=fail_second):
            with self.assertRaisesRegex(OSError, 'fixture write failure'):
                self.prepare()
        self.assertEqual({path.name for path in self.target.iterdir()}, {'untouched'})
        self.assertEqual(untouched.read_text(), 'prior contents')
        self.assertEqual(self.prepare()['state'], 'prepared_only')

    def test_first_directory_sync_failure_rolls_back_before_returning(self):
        sync = os.fsync
        directory_calls = 0

        def fail_first_directory_sync(fd):
            nonlocal directory_calls
            if stat.S_ISDIR(os.fstat(fd).st_mode):
                directory_calls += 1
                if directory_calls == 1:
                    raise OSError('fixture directory sync failure')
            sync(fd)

        with patch.object(successor.os, 'fsync', side_effect=fail_first_directory_sync):
            with self.assertRaisesRegex(OSError, 'fixture directory sync failure'):
                self.prepare()
        self.assertEqual(directory_calls, 2)
        self.assertEqual(list(self.target.iterdir()), [])
        self.assertEqual(self.prepare()['state'], 'prepared_only')

    def test_exclusive_creation_preserves_late_other_file(self):
        real = os.open
        concurrent = self.target / 'rehearse.py'

        def create_late(name, *args, **kw):
            if name == concurrent.name and not concurrent.exists():
                concurrent.write_text('other writer')
            return real(name, *args, **kw)

        with patch.object(successor.os, 'open', side_effect=create_late):
            with self.assertRaises(FileExistsError):
                self.prepare()
        self.assertEqual(list(self.target.iterdir()), [concurrent])
        self.assertEqual(concurrent.read_text(), 'other writer')

    def test_replaced_name_is_preserved_and_rollback_failure_reported(self):
        origin = self.target / 'image_layers.py'
        sync = os.fsync
        count = 0

        def fail_with_replacement(fd):
            nonlocal count
            count += 1
            if count == 2:
                origin.unlink()
                origin.write_text('concurrent replacement')
                raise OSError('fixture sync failure')
            sync(fd)

        with patch.object(successor.os, 'fsync', side_effect=fail_with_replacement):
            with self.assertRaisesRegex(RuntimeError, 'incomplete successor rollback.*was replaced') as err:
                self.prepare()
        self.assertIsInstance(err.exception.__cause__, OSError)
        self.assertEqual(list(self.target.iterdir()), [origin])
        self.assertEqual(origin.read_text(), 'concurrent replacement')
