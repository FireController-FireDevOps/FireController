"""Failure evidence only: no historical enrollment or deletion authority."""
import errno
import fcntl
import json
import os
import select
import signal
import sys
import subprocess
import unittest
from unittest.mock import Mock, patch
from test_rehearsal_operation import RehearsalFixture
import rehearsal_operation as operation
from artifact_retention import Refuse


class FailureEvidenceTests(RehearsalFixture, unittest.TestCase):
    def test_known_nonzero_retains_output_source_and_bound_failure(self):
        self.set_runner("raise SystemExit(23)")
        with self.assertRaises(operation.KnownForegroundFailure) as caught:
            self.run_operation()
        work = self.root / 'first'
        evidence = json.loads((work / 'failure.json').read_text())
        self.assertEqual(evidence, caught.exception.evidence)
        self.assertEqual(evidence['exit_code'], 23)
        self.assertEqual(evidence['output_sha256'], self.hash(self.source))
        self.assertEqual(evidence['lease_identity'], [self.lease.stat().st_dev, self.lease.stat().st_ino])
        self.assertEqual((work / 'data/firecontroller.sqlite').read_bytes(), self.original)
        self.assertEqual(self.source.read_bytes(), self.original)
        self.assertFalse((work / 'terminal.json').exists())
        self.assertFalse((work / 'disposal.json').exists())
        self.assertFalse((work / 'failed-equivalent-disposal.json').exists())
        self.assertFalse((work / 'failed-disposal-intent.json').exists())

    def test_timeout_has_no_known_failure_receipt(self):
        self.set_runner("import time; time.sleep(10)")
        with self.assertRaisesRegex(Refuse, 'deadline'):
            self.run_operation(timeout=.05)
        self.assertFalse((self.root / 'first/failure.json').exists())
        self.assertTrue((self.root / 'first/data/firecontroller.sqlite').exists())

    def test_exit_observed_after_deadline_is_not_accepted(self):
        runner = Mock(pid=123, args=['inert'], returncode=None)
        with patch.object(operation.time, 'monotonic', side_effect=(0, .06, .06)), \
                patch('owned_group.running_members', return_value=False), \
                patch.object(operation.os, 'waitid', return_value=object()), \
                patch.object(operation.os, 'waitpid', return_value=(123, 0)), \
                patch.object(operation.os, 'killpg') as stop:
            with self.assertRaisesRegex(Refuse, 'deadline'):
                operation.wait_foreground(runner, .05)
        stop.assert_called_once_with(123, signal.SIGKILL)

    @unittest.skipUnless(hasattr(os, 'pidfd_open'), 'Linux pidfd required')
    def test_timeout_stops_real_descendant_and_releases_lease(self):
        try:
            probe = os.pidfd_open(os.getpid())
        except OSError as exc:
            if exc.errno in (errno.ENOSYS, errno.ENOTSUP, errno.EPERM):
                self.skipTest('pidfd support unavailable')
            raise
        else:
            os.close(probe)
        script = (
            "import os, subprocess, sys; "
            "lease, control = map(int, sys.argv[1:]); "
            "child = subprocess.Popen([sys.executable, '-c', "
            "'import os,sys; os.read(int(sys.argv[1]), 1)', str(control)], "
            "pass_fds=(lease, control)); print(child.pid, flush=True); os.read(control, 1)"
        )
        child_fd = None
        read_fd, write_fd = os.pipe()
        try:
            with self.lease.open('r+') as lease:
                fcntl.flock(lease, fcntl.LOCK_EX)
                runner = subprocess.Popen(
                    [sys.executable, '-c', script, str(lease.fileno()), str(read_fd)],
                    pass_fds=(lease.fileno(), read_fd), start_new_session=True,
                    stdout=subprocess.PIPE, text=True,
                )
                try:
                    ready = select.poll()
                    ready.register(runner.stdout, select.POLLIN)
                    self.assertTrue(ready.poll(3000))
                    child_fd = os.pidfd_open(int(runner.stdout.readline()))
                    with self.assertRaisesRegex(Refuse, 'deadline'):
                        operation.wait_foreground(runner, .05)
                    ended = select.poll()
                    ended.register(child_fd, select.POLLIN)
                    self.assertTrue(ended.poll(3000), 'descendant did not exit after deadline')
                finally:
                    # EOF cooperatively retires both test-owned readers even if the leader has
                    # already exited. Never signal a saved process or group during teardown.
                    os.close(write_fd)
                    write_fd = None
                    try:
                        runner.wait(timeout=3)
                        if child_fd is not None:
                            ended = select.poll()
                            ended.register(child_fd, select.POLLIN)
                            self.assertTrue(ended.poll(3000), 'descendant did not close after EOF')
                    finally:
                        if child_fd is not None:
                            os.close(child_fd)
                        runner.stdout.close()
        finally:
            if write_fd is not None:
                os.close(write_fd)
            os.close(read_fd)
        with self.lease.open('r+') as released:
            fcntl.flock(released, fcntl.LOCK_EX | fcntl.LOCK_NB)

    def test_replaced_lease_has_no_known_failure_receipt(self):
        self.set_runner("from pathlib import Path; p=Path(" + repr(str(self.lease)) + "); p.unlink(); p.touch(mode=0o600); raise SystemExit(1)")
        with self.assertRaisesRegex(Refuse, 'lease identity changed'):
            self.run_operation()
        self.assertFalse((self.root / 'first/failure.json').exists())

    def test_supervisor_nonzero_is_not_known_foreground_failure(self):
        with patch.object(operation.subprocess, 'run', return_value=subprocess.CompletedProcess([], 1)) as launch:
            with self.assertRaisesRegex(Refuse, r"^rehearsal failed$") as caught:
                self.run_operation(supervised=True)
        launch.assert_called_once()
        work = self.root / 'first'
        self.assertEqual(launch.call_args.args[0],
                         operation.supervised_command(work, self.lease, self.lease.stat()))
        self.assertEqual(str(caught.exception), "rehearsal failed")
        self.assertNotIsInstance(caught.exception, operation.KnownForegroundFailure)
        self.assertFalse((self.root / 'first/failure.json').exists())
        self.assertTrue((self.root / 'first/data/firecontroller.sqlite').exists())

    def test_observed_supervised_unknown_never_becomes_foreground_disposable(self):
        import supervised_failure
        with patch.object(supervised_failure,'require_invocation_launcher'), \
                patch.object(supervised_failure,'run_observed',return_value=(7,None)):
            with self.assertRaisesRegex(Refuse,'unknown supervised failure'):
                self.run_operation(supervised=True,observe_supervised_failure=True)
        work=self.root/'first'
        self.assertEqual((work/'data/firecontroller.sqlite').read_bytes(),self.original)
        self.assertTrue((work/'migration-runner').exists())
        self.assertFalse((work/'failure.json').exists())
        self.assertFalse((work/'supervised-failure.json').exists())
        self.assertFalse((work/'failed-equivalent-disposal.json').exists())

    def test_observed_flag_is_explicit_and_supervised_only(self):
        for supervised, value in ((False, 'yes'), (False, 1), (False, True), (True, 'yes'), (True, 1)):
            with self.subTest(supervised=supervised, value=value):
                with self.assertRaisesRegex(Refuse, 'observation mode'):
                    self.run_operation(supervised=supervised, observe_supervised_failure=value)
        self.assertFalse((self.root/'first').exists())

    def test_supervised_disposal_matches_producer_paths_without_accepting_symlinks(self):
        import supervised_equivalent
        kwargs = dict(root=self.root, source=self.source, runner=self.runner, lease=self.lease,
                      operation='one', revision='a'*40, source_sha256='b'*64, runner_sha256='c'*64)
        proof = dict(root=str(self.root), source_path=str(self.source), runner_path=str(self.runner),
                     source_revision=kwargs['revision'],
                     output_sha256=kwargs['source_sha256'],
                     **{key:kwargs[key] for key in ('operation','source_sha256','runner_sha256')})
        failure = operation.KnownSupervisedFailure(proof)
        kwargs['source'] = str(self.source.parent)+'//'+self.source.name
        kwargs['runner'] = str(self.runner.parent)+'/./'+self.runner.name
        with patch.object(supervised_equivalent, 'validate_record'), \
                patch.object(supervised_equivalent, 'open_lease', side_effect=Refuse('custody checkpoint')) as acquire:
            with self.assertRaisesRegex(Refuse, 'custody checkpoint'):
                supervised_equivalent.dispose(kwargs, failure, [])
            acquire.assert_called_once_with(self.lease)
        symlink = self.source.with_name('source-link')
        symlink.symlink_to(self.source)
        kwargs['source'] = symlink
        with patch.object(supervised_equivalent, 'validate_record') as validate, \
                self.assertRaisesRegex(Refuse, 'canonical supervised argument'):
            supervised_equivalent.dispose(kwargs, failure, [])
        validate.assert_not_called()
