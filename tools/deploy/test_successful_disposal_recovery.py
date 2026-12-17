import json
import unittest
from unittest.mock import Mock, patch

from artifact_retention import Refuse
import bounded_rehearsal as bounded
import supervised_failure as supervisor
from test_bounded_rehearsal import BoundedFixture


class DisposalRecoveryTests(BoundedFixture, unittest.TestCase):
    def start(self):
        self.set_runner(self.code.replace(" db.execute('PRAGMA user_version=7')", ' pass'))

    def intercept(self, point):
        original = bounded.operation.new_json

        def fail(path, record):
            if path.name == point:
                if point == bounded.SUCCESS_INTENT:
                    original(path, record)
                raise OSError('simulated interruption')
            return original(path, record)

        with patch.object(bounded.operation, 'new_json', side_effect=fail):
            with self.assertRaisesRegex(OSError, 'simulated interruption'):
                self.bounded()
        return self.root / 'first'

    def test_restart_before_unlink_resumes_verified_copy_disposal(self):
        self.start()
        work = self.intercept(bounded.SUCCESS_INTENT)
        self.assertTrue((work / 'data/firecontroller.sqlite').exists())
        self.assertTrue((work / bounded.SUCCESS_INTENT).exists())
        self.assertFalse((work / bounded.SUCCESS_RECEIPT).exists())
        self.bounded(operation='second')
        self.assertFalse((work / 'data/firecontroller.sqlite').exists())
        self.assertTrue((work / bounded.SUCCESS_RECEIPT).is_file())
        self.assertEqual(self.source.read_bytes(), self.original)
        bounded.admit(self.root)

    def test_restart_after_unlink_requires_exact_held_custody(self):
        self.start()
        work = self.intercept(bounded.SUCCESS_RECEIPT)
        self.assertFalse((work / 'data/firecontroller.sqlite').exists())
        with self.assertRaisesRegex(Refuse, 'original custody'):
            bounded.admit(self.root)
        other = self.base / 'other-budget'
        other.touch(mode=0o600)
        with self.assertRaisesRegex(Refuse, 'intent custody mismatch'):
            bounded.execute(budget_lease=other, source_lease=self.source_lock,
                            **dict(self.args, operation='second'))
        self.assertFalse((work / bounded.SUCCESS_RECEIPT).exists())
        self.bounded(operation='second')
        self.assertTrue((work / bounded.SUCCESS_RECEIPT).is_file())

    def test_missing_intent_with_absent_database_is_not_success(self):
        self.start()
        work = self.intercept(bounded.SUCCESS_RECEIPT)
        (work / bounded.SUCCESS_INTENT).unlink()
        with self.assertRaisesRegex(Refuse, 'explicit disposition'):
            self.bounded(operation='second')
        self.assertFalse((work / bounded.SUCCESS_RECEIPT).exists())

    def test_changed_terminal_prevents_recovery_even_after_unlink(self):
        self.start()
        work = self.intercept(bounded.SUCCESS_RECEIPT)
        terminal = work / 'terminal.json'
        body = json.loads(terminal.read_bytes())
        terminal.write_text(json.dumps(dict(body, altered=True)))
        with self.assertRaisesRegex(Refuse, 'retained rehearsal proof changed'):
            self.bounded(operation='second')
        self.assertFalse((work / bounded.SUCCESS_RECEIPT).exists())

    def test_changed_original_source_retains_existing_duplicate(self):
        self.start()
        work = self.intercept(bounded.SUCCESS_INTENT)
        self.source.write_bytes(b'original source changed')
        output = work / 'data/firecontroller.sqlite'
        with self.assertRaises(Refuse):
            self.bounded(operation='second')
        self.assertEqual(output.read_bytes(), self.original)
        self.assertFalse((work / bounded.SUCCESS_RECEIPT).exists())


class ObservedNormalExitTests(BoundedFixture, unittest.TestCase):
    def run_with_receipt(self, receipt, expected_code=0):
        work = self.root / 'observed'
        work.mkdir(mode=0o700)
        command = supervisor.observed_command(work, self.lease, self.lease.lstat())

        def fake_launcher(command, *, stderr, env, **kwargs):
            self.assertNotIn('--pipe', command)
            self.assertIn('--property=StandardError=null', command)
            self.assertEqual(env['LC_ALL'], 'C')
            self.assertEqual(env['LANG'], 'C')
            (work / 'rehearsal.json').write_text(json.dumps({'state': 'passed'}))
            stderr.write(receipt.replace(b'$unit', supervisor.unit_for(work).encode()))
            return Mock(wait=Mock(return_value=expected_code))

        with patch.object(supervisor, 'properties', return_value={'LoadState': 'not-found'}):
            with patch.object(supervisor.subprocess, 'Popen', side_effect=fake_launcher):
                return supervisor.run_observed(work, self.lease, supervisor.ident(self.lease), command)

    def test_observed_normal_exit_accepts_trusted_wait_summary(self):
        result = self.run_with_receipt(b'Finished with result: success\n'
                                       b'Main processes terminated with: code=exited, status=0/SUCCESS\n')
        self.assertEqual(result, (0, None))

    def test_observed_signal_zero_status_with_report_refuses(self):
        with self.assertRaisesRegex(Refuse, 'normal supervised exit unproven'):
            self.run_with_receipt(b'Finished with result: success\n'
                                  b'Main processes terminated with: code=killed, status=15/TERM\n')
        work = self.root / 'observed'
        self.assertTrue((work / 'rehearsal.json').exists())
        self.assertFalse((work / 'terminal.json').exists())

    def test_positive_failure_still_captures_original_invocation(self):
        code, observed = self.run_with_receipt(
            b'Running as unit: $unit; invocation ID: 11111111111111111111111111111111\n', 7)
        self.assertEqual(code, 7)
        self.assertEqual(observed['invocation'], '1' * 32)
        self.assertEqual(observed['unit'], supervisor.unit_for(self.root / 'observed'))
