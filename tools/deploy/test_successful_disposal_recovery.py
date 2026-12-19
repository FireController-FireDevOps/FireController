import json
import subprocess
import sys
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

    def recover(self, operation='first', budget=None):
        return bounded.recover_successful_disposition(root=self.root, budget_lease=budget or self.budget,
            source_lease=self.source_lock, lease=self.lease, operation_name=operation)

    def test_recovered_preparation_requires_current_proof_and_does_not_settle(self):
        work = self.root / 'handoff'
        work.mkdir(mode=0o700)
        (work / 'data').mkdir(mode=0o700)
        data = work / 'data' / 'firecontroller.sqlite'
        original_bytes = self.source.read_bytes()
        data.write_bytes(original_bytes)
        digest = bounded.operation.checked_digest(data, 1024**3)[0]
        terminal = {'lease_identity': bounded.failed_equivalent.identity(self.lease)}
        for name in ('started.json', 'terminal.json', 'rehearsal.json', 'report-handoff-intent.json'):
            bounded.operation.new_json(work / name, terminal)
        options = {'operation': 'handoff', 'lease': self.lease, 'supervised': False,
                   'runner': self.runner, 'runner_sha256': '0' * 64}
        with bounded.bounded_custody(self.root, budget_lease=self.budget,
                source_lease=self.source_lock, source_lease_uid=None, lease=self.lease,
                readonly_consumer=True) as held:
            with patch.object(bounded, 'settle_success') as settle:
                with self.assertRaisesRegex(Refuse, 'owner moved'):
                    bounded._prepare_success_disposition(
                        work, self.source, data, digest, terminal, options, held,
                        report_pending=True, require_current=Mock(side_effect=Refuse('owner moved')))
                self.assertFalse((work / bounded.SUCCESS_INTENT).exists())
                current = Mock()
                prepared = bounded._prepare_success_disposition(
                    work, self.source, data, digest, terminal, options, held,
                    report_pending=True, require_current=current)
                self.assertEqual(prepared, bounded._prepare_success_disposition(
                    work, self.source, data, digest, terminal, options, held,
                    report_pending=True, require_current=current))
                self.assertEqual(current.call_count, 2)
                settle.assert_not_called()
        self.assertEqual(data.read_bytes(), original_bytes)
        self.assertFalse((work / bounded.SUCCESS_RECEIPT).exists())

    def test_new_run_does_not_finish_interrupted_disposition(self):
        self.start()
        work = self.intercept(bounded.SUCCESS_INTENT)
        self.assertTrue((work / 'data/firecontroller.sqlite').exists())
        self.assertTrue((work / bounded.SUCCESS_INTENT).exists())
        self.assertFalse((work / bounded.SUCCESS_RECEIPT).exists())
        before = (work / 'data/firecontroller.sqlite').read_bytes()
        with patch.object(bounded.operation, 'execute') as launch:
            with self.assertRaisesRegex(Refuse, 'explicit recovery under original custody'):
                self.bounded(operation='second')
            launch.assert_not_called()
        self.assertEqual((work / 'data/firecontroller.sqlite').read_bytes(), before)
        self.assertFalse((self.root / 'second').exists())
        self.assertFalse((work / bounded.SUCCESS_RECEIPT).exists())

        # Exercise explicit recovery through the public entrypoint. It cannot
        # launch a new rehearsal or silently settle a different workspace.
        other = self.root / 'unrelated'
        other.mkdir(mode=0o700)
        marker = other / 'unrelated-proof.json'
        marker.write_text('unchanged')
        result = subprocess.run([sys.executable, bounded.__file__, '--settle-success',
                                 '--root', str(self.root), '--budget-lease', str(self.budget),
                                 '--source-lease', str(self.source_lock), '--lease', str(self.lease),
                                 '--operation', 'first'], capture_output=True, text=True, timeout=5)
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertEqual(json.loads(result.stdout)['operation'], 'first')
        self.assertFalse((work / 'data/firecontroller.sqlite').exists())
        self.assertTrue((work / bounded.SUCCESS_RECEIPT).is_file())
        self.assertEqual(marker.read_text(), 'unchanged')
        self.assertEqual(list(other.iterdir()), [marker])
        self.assertFalse((self.root / 'second').exists())
        self.assertEqual(self.source.read_bytes(), self.original)
        self.assertEqual(self.recover()['operation'], 'first')
        marker.unlink()
        other.rmdir()
        bounded.admit(self.root)
        self.assertEqual(self.bounded(operation='second')['retention'], 'verified_equivalent_output_removed')

    def test_restart_after_unlink_requires_exact_held_custody(self):
        self.start()
        work = self.intercept(bounded.SUCCESS_RECEIPT)
        self.assertFalse((work / 'data/firecontroller.sqlite').exists())
        with self.assertRaisesRegex(Refuse, 'original custody'):
            bounded.admit(self.root)
        other = self.base / 'other-budget'
        other.touch(mode=0o600)
        with self.assertRaisesRegex(Refuse, 'intent custody mismatch'):
            self.recover(budget=other)
        self.assertFalse((work / bounded.SUCCESS_RECEIPT).exists())
        self.recover()
        self.assertTrue((work / bounded.SUCCESS_RECEIPT).is_file())

    def test_exact_linked_receipt_can_be_synced_without_republication(self):
        self.start()
        work = self.intercept(bounded.SUCCESS_RECEIPT)
        receipt = work / bounded.SUCCESS_RECEIPT
        # Model the already-visible link after an abrupt publisher exit.
        bounded.operation.new_json(receipt, bounded.success_receipt(
            bounded.failed_equivalent.read_record(work / bounded.SUCCESS_INTENT)))
        original = (receipt.stat().st_ino, receipt.read_bytes())
        with (patch.object(bounded.operation, 'new_json') as publish,
              patch.object(bounded.operation, 'sync_directory', wraps=bounded.operation.sync_directory) as sync):
            self.assertEqual(self.recover()['operation'], 'first')
            publish.assert_not_called()
            sync.assert_called_once_with(work)
        self.assertEqual((receipt.stat().st_ino, receipt.read_bytes()), original)

    def test_invalid_receipt_never_authorizes_output_removal_or_resync(self):
        self.start()
        work = self.intercept(bounded.SUCCESS_INTENT)
        receipt = work / bounded.SUCCESS_RECEIPT
        body = bounded.success_receipt(bounded.failed_equivalent.read_record(work / bounded.SUCCESS_INTENT))
        bounded.operation.new_json(receipt, body)
        with patch.object(bounded.operation, 'sync_directory') as sync:
            with self.assertRaisesRegex(Refuse, 'conflicts with retained output'):
                self.recover()
            sync.assert_not_called()
        self.assertTrue((work / 'data/firecontroller.sqlite').exists())

    def test_conflicting_receipt_does_not_gain_original_custody(self):
        self.start()
        work = self.intercept(bounded.SUCCESS_RECEIPT)
        receipt = work / bounded.SUCCESS_RECEIPT
        body = bounded.success_receipt(bounded.failed_equivalent.read_record(work / bounded.SUCCESS_INTENT))
        bounded.operation.new_json(receipt, dict(body, operation='other'))
        original = receipt.read_bytes()
        with patch.object(bounded.operation, 'sync_directory') as sync:
            with self.assertRaisesRegex(Refuse, 'conflicting successful disposition receipt'):
                self.recover()
            sync.assert_not_called()
        self.assertEqual(receipt.read_bytes(), original)

    def test_missing_intent_with_absent_database_is_not_success(self):
        self.start()
        work = self.intercept(bounded.SUCCESS_RECEIPT)
        (work / bounded.SUCCESS_INTENT).unlink()
        with self.assertRaisesRegex(Refuse, 'explicit disposition'):
            self.bounded(operation='second')
        self.assertFalse((work / bounded.SUCCESS_RECEIPT).exists())

    def test_success_receipt_cannot_replace_intent_even_with_parseable_proof(self):
        self.start()
        self.bounded()
        work = self.root / 'first'
        bounded.admit(self.root)
        terminal = work / 'terminal.json'
        exact_terminal = terminal.read_bytes()
        body = json.loads(exact_terminal)
        terminal.write_text(json.dumps(dict(body, altered=True)))
        with self.assertRaisesRegex(Refuse, 'retained rehearsal proof changed'):
            bounded.admit(self.root)
        terminal.write_bytes(exact_terminal)
        bounded.admit(self.root)
        (work / bounded.SUCCESS_INTENT).unlink()
        with self.assertRaisesRegex(Refuse, 'missing intent for successful disposition receipt'):
            self.bounded(operation='second')
        self.assertFalse((self.root / 'second').exists())
        self.assertTrue((work / bounded.SUCCESS_RECEIPT).is_file())

    def test_changed_terminal_prevents_recovery_even_after_unlink(self):
        self.start()
        work = self.intercept(bounded.SUCCESS_RECEIPT)
        terminal = work / 'terminal.json'
        body = json.loads(terminal.read_bytes())
        terminal.write_text(json.dumps(dict(body, altered=True)))
        with self.assertRaisesRegex(Refuse, 'retained rehearsal proof changed'):
            self.recover()
        self.assertFalse((work / bounded.SUCCESS_RECEIPT).exists())

    def test_changed_original_source_retains_existing_duplicate(self):
        self.start()
        work = self.intercept(bounded.SUCCESS_INTENT)
        self.source.write_bytes(b'original source changed')
        output = work / 'data/firecontroller.sqlite'
        with self.assertRaisesRegex(Refuse, "input identity mismatch"):
            self.recover()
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

    def test_bounded_operation_preserves_database_on_supervised_signal_with_launcher_success(self):
        work = self.root / 'first'
        report = {'state': 'passed', 'source_revision': self.args['revision'],
                  'harness': 'candidate-specific-schema-init-v1',
                  'existing_table_counts_unchanged': True,
                  'existing_table_logical_digests_unchanged': True,
                  'provider_workers_constructed': False,
                  'tables': {'retained': {'rows': 1, 'sha256': 'a' * 64}}}

        def fake_launcher(command, *, stderr, **options):
            self.assertEqual(command[0], '/usr/bin/systemd-run')
            self.assertEqual((work / 'data' / 'firecontroller.sqlite').read_bytes(), self.original)
            (work / 'rehearsal.json').write_text(json.dumps(report))
            (work / 'rehearsal.json').chmod(0o600)
            # Valid report cannot override a non-normal child wait status.
            bounded.operation.checked_report(work / 'rehearsal.json', self.args['revision'])
            stderr.write(b'Finished with result: success\n'
                         b'Main processes terminated with: code=killed, status=15/TERM\n')
            return Mock(wait=Mock(return_value=0))

        with (patch.object(supervisor, 'properties', return_value={'LoadState': 'not-found'}),
              patch.object(supervisor.subprocess, 'run',
                           return_value=subprocess.CompletedProcess([], 0, stdout=b'systemd 256\n')) as version,
              patch.object(supervisor.subprocess, 'Popen', side_effect=fake_launcher) as launch,
              self.assertRaisesRegex(Refuse, 'normal supervised exit unproven')):
            self.bounded(supervised=True, observe_supervised_failure=True, discard_failed_equivalent=True)
        self.assertEqual(version.call_args.args[0], ['/usr/bin/systemd-run', '--version'])
        version.assert_called_once()
        launch.assert_called_once()
        self.assertEqual((work / 'data' / 'firecontroller.sqlite').read_bytes(), self.original)
        for receipt in ('terminal.json', bounded.SUCCESS_RECEIPT, 'failed-equivalent-disposal.json',
                        bounded.supervised_equivalent.RECEIPT):
            self.assertFalse((work / receipt).exists(), receipt)

    def test_positive_failure_still_captures_original_invocation(self):
        code, observed = self.run_with_receipt(
            b'Running as unit: $unit; invocation ID: 11111111111111111111111111111111\n', 7)
        self.assertEqual(code, 7)
        self.assertEqual(observed['invocation'], '1' * 32)
        self.assertEqual(observed['unit'], supervisor.unit_for(self.root / 'observed'))
