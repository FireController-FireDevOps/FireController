import json
import subprocess
import unittest
from unittest.mock import patch

import bounded_rehearsal as bounded
from artifact_retention import Refuse
import failed_equivalent_repair as repair
import test_bounded_rehearsal as fixtures
import test_failed_equivalent_repair as crash_fixtures


class HostedRehearsalProofTests(fixtures.BoundedFixture, unittest.TestCase):
    def aliased_args(self):
        return dict(self.args, source=f'{self.source.parent}//{self.source.name}',
                    runner=f'{self.runner.parent}/./{self.runner.name}')

    def test_missing_core_retained_proof_fences_admission(self):
        self.set_runner(self.code.replace(" db.execute('PRAGMA user_version=7')", ' pass'))
        self.bounded()
        work = self.root / 'first'
        for name in ('started.json', 'terminal.json', 'rehearsal.json'):
            proof = work / name
            with self.subTest(proof=name):
                before = proof.read_bytes()
                proof.unlink()
                with self.assertRaisesRegex(Refuse, 'missing retained rehearsal proof'):
                    self.bounded(operation='next')
                self.assertFalse((self.root / 'next').exists())
                proof.write_bytes(before)

    def test_dir_sync_failure_fences_admission(self):
        self.set_runner(self.code.replace(" db.execute('PRAGMA user_version=7')", ' pass'))
        self.bounded()
        with patch.object(bounded.operation, 'sync_directory', side_effect=OSError('sync failed')):
            with self.assertRaisesRegex(OSError, 'sync failed'):
                self.bounded(operation='next')
        self.assertFalse((self.root / 'next').exists())

    def test_known_failure_disposes_with_lexical_input_aliases(self):
        self.set_runner('raise SystemExit(7)')
        with self.assertRaises(bounded.operation.KnownForegroundFailure):
            self.bounded(discard_failed_equivalent=True, **self.aliased_args())
        self.assertFalse((self.root / 'first/data/firecontroller.sqlite').exists())
        self.assertTrue((self.root / 'first/failed-equivalent-disposal.json').exists())
        bounded.admit(self.root)

    def test_repair_reads_same_lexical_input_aliases(self):
        crash_fixtures.InterruptedFailureTests.run_crash(self, 'unlinked')
        result = repair.settle_absent(self.aliased_args(), budget_lease=self.budget,
                                      source_lease=self.source_lock)
        self.assertTrue(result['failure_preserved'])
        bounded.admit(self.root)

    def test_known_systemd_receipt_formats_prove_normal_exit(self):
        for status in (b'code=exited/status=0', b'code=exited, status=0/SUCCESS'):
            def launcher(command, *, stderr, **kwargs):
                stderr.write(b'Finished with result: success\n'
                             b'Main processes terminated with: ' + status + b'\n')
                return subprocess.CompletedProcess(command, 0)

            with self.subTest(status=status), patch.object(bounded.operation.subprocess, 'run',
                                                           side_effect=launcher):
                self.assertEqual(bounded.operation.run_supervised(self.root, []), 0)

    def test_report_without_normal_supervised_exit_never_passes(self):
        succeeded = (b'Finished with result: success\n'
                     b'Main processes terminated with: code=exited, status=0/SUCCESS\n')
        signaled = succeeded.replace(b'exited, status=0/SUCCESS', b'killed, status=15/TERM')
        for i, receipt in enumerate((signaled, b'', succeeded + signaled)):
            name = f'launcher-{i}'
            work = self.root / name

            def launcher(command, *, stderr, env, **kwargs):
                self.assertNotIn('--pipe', command)
                for stream in ('Input', 'Output', 'Error'):
                    self.assertIn('--property=Standard' + stream + '=null', command)
                self.assertEqual(env['LC_ALL'], 'C')
                self.assertEqual(env['LANG'], 'C')
                for category in ('TIME', 'LOCATION', 'COLOR', 'TID'):
                    self.assertEqual(env['SYSTEMD_LOG_' + category], '0')
                (work / 'rehearsal.json').write_text(json.dumps({
                    'state': 'passed', 'source_revision': self.args['revision'],
                    'harness': 'candidate-specific-schema-init-v1',
                    'existing_table_counts_unchanged': True,
                    'existing_table_logical_digests_unchanged': True,
                    'provider_workers_constructed': False,
                    'tables': {'rows': {'rows': 1, 'sha256': 'a' * 64}},
                }))
                stderr.write(receipt)
                return subprocess.CompletedProcess(command, 0)

            with self.subTest(name=name), patch.object(bounded.operation.subprocess, 'run',
                                                       side_effect=launcher):
                with self.assertRaisesRegex(Refuse, 'normal supervised exit unproven'):
                    self.run_operation(supervised=True, operation=name)
                self.assertFalse((work / 'terminal.json').exists())
                self.assertTrue((work / 'rehearsal.json').exists())
