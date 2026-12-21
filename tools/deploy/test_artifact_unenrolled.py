import fcntl
import json
import os
from pathlib import Path
import subprocess
import signal
import sys
import tempfile
import time
import unittest
from unittest.mock import Mock, patch

import artifact_operation as operation
from artifact_retention import Refuse, lease_environment, open_lease


def start_tracked_fixture(spawn, marker, terminate_group, *args, **kwargs):
    if kwargs.get("start_new_session") is not True:
        raise ValueError("tracked fixture requires its own session")
    if signal.getsignal(signal.SIGCHLD) != signal.SIG_DFL:
        raise ValueError("tracked fixture requires its direct child to remain waitable")
    process = spawn(*args, **kwargs)
    try:
        pending = marker.with_suffix(".tmp")
        pending.write_text(str(process.pid))
        pending.replace(marker)
    except OSError as publication:
        # This is the fresh session leader returned by spawn. Nothing has
        # reaped the direct child, so its numeric identity cannot be reused.
        try:
            try:
                terminate_group(process.pid, signal.SIGKILL)
            except ProcessLookupError:
                pass
            process.wait(timeout=3)
        except (OSError, subprocess.TimeoutExpired) as cleanup:
            raise publication from cleanup
        raise
    return process


def fixture_start_permitted(registered, finished, *, budget=2, monotonic=time.monotonic, sleep=time.sleep):
    """Wait for a fixture marker, refusing timeout or earlier exit."""
    return fixture_start_status(registered, finished, deadline=monotonic() + budget,
                                monotonic=monotonic, sleep=sleep) == 'ready'


def fixture_start_status(registered, finished, *, deadline, monotonic=time.monotonic, sleep=time.sleep):
    """Read fixture readiness against the caller's shared monotonic deadline."""
    while monotonic() < deadline:
        if finished():
            return 'exited'
        if registered():
            return 'ready'
        sleep(.01)
    return 'timed_out'


class FixtureStartupRegistrationTests(unittest.TestCase):
    def test_leaf_requires_registered_start_and_no_early_finish(self):
        for registration, finished, ticks, allowed, sleeps in (
            ((False, True), (False, False), (0, 0, 1), True, 1),
            ((True,), (True,), (0, 0), False, 0),
            ((False,), (False,), (0, 0, 2), False, 1),
        ):
            with self.subTest(allowed=allowed, finished=finished, ticks=ticks):
                register = Mock(side_effect=registration)
                finish = Mock(side_effect=finished)
                pause = Mock()
                self.assertIs(fixture_start_permitted(
                    register, finish, monotonic=Mock(side_effect=ticks), sleep=pause,
                ), allowed)
                self.assertEqual(pause.call_count, sleeps)
                if finished == (True,):
                    register.assert_not_called()


class WrapperStartupBudgetTests(unittest.TestCase):
    def test_parent_startup_budget_accepts_late_readiness_without_ignoring_exit(self):
        for marker, exited, times, allowed in (
            ((False, True), (False, False), (0, 0, 3), True),
            ((True,), (True,), (0, 0), False),
            ((False,), (False,), (0, 0, 5), False),
        ):
            with self.subTest(times=times, exited=exited):
                self.assertIs(fixture_start_permitted(
                    Mock(side_effect=marker), Mock(side_effect=exited), budget=5,
                    monotonic=Mock(side_effect=times), sleep=Mock(),
                ), allowed)


    def test_parent_and_delayed_middle_use_one_absolute_startup_deadline(self):
        deadline = 105
        for times, exited, markers, expected in (
            ((104, 104.5), (False, False), (False, True), 'ready'),
            ((104.5,), (True,), (), 'exited'),
            ((104, 105), (False,), (False,), 'timed_out'),
            ((106,), (), (), 'timed_out'),
        ):
            with self.subTest(times=times, expected=expected):
                self.assertEqual(fixture_start_status(
                    Mock(side_effect=markers), Mock(side_effect=exited), deadline=deadline,
                    monotonic=Mock(side_effect=times), sleep=Mock(),
                ), expected)


class FixtureMarkerPublicationTests(unittest.TestCase):
    def test_marker_failure_retires_only_the_owned_unreaped_fixture_child(self):
        for method, already_gone in (("write_text", False), ("replace", True)):
            with self.subTest(method=method, already_gone=already_gone):
                calls = Mock()
                calls.spawn.return_value = process = Mock(pid=7)
                calls.attach_mock(process.wait, "wait")
                if already_gone:
                    calls.terminate.side_effect = ProcessLookupError
                marker = Mock()
                failure = OSError("inert marker publication failure")
                marker.with_suffix.return_value.configure_mock(**{method + ".side_effect": failure})
                with self.assertRaises(OSError) as caught:
                    start_tracked_fixture(
                        calls.spawn, marker, calls.terminate, ["inert"], start_new_session=True)
                self.assertIs(caught.exception, failure)
                self.assertEqual([call[0] for call in calls.mock_calls], ["spawn", "terminate", "wait"])
                calls.terminate.assert_called_once_with(process.pid, signal.SIGKILL)
                process.wait.assert_called_once_with(timeout=3)
                process.poll.assert_not_called()

    def test_marker_error_stays_primary_if_bounded_reap_fails(self):
        process = Mock(pid=7)
        cleanup = subprocess.TimeoutExpired(["inert"], 3)
        process.wait.side_effect = cleanup
        spawn, marker, terminate = Mock(return_value=process), Mock(), Mock()
        publication = OSError("inert marker publication failure")
        marker.with_suffix.return_value.write_text.side_effect = publication
        with self.assertRaises(OSError) as caught:
            start_tracked_fixture(spawn, marker, terminate, ["inert"], start_new_session=True)
        self.assertIs(caught.exception, publication)
        self.assertIs(caught.exception.__cause__, cleanup)
        process.wait.assert_called_once_with(timeout=3)

    def test_success_returns_child_without_termination_or_wait(self):
        process = Mock(pid=7)
        spawn, marker, terminate = Mock(return_value=process), Mock(), Mock()
        self.assertIs(start_tracked_fixture(
            spawn, marker, terminate, ["inert"], start_new_session=True), process)
        pending = marker.with_suffix.return_value
        pending.write_text.assert_called_once_with("7")
        pending.replace.assert_called_once_with(marker)
        terminate.assert_not_called()
        process.wait.assert_not_called()

    def test_refuses_to_launch_a_fixture_without_a_separate_session(self):
        spawn, marker, terminate = Mock(), Mock(), Mock()
        with self.assertRaisesRegex(ValueError, "its own session"):
            start_tracked_fixture(spawn, marker, terminate, ["inert"])
        spawn.assert_not_called()
        terminate.assert_not_called()

    def test_refuses_to_launch_if_children_may_be_reaped_implicitly(self):
        spawn, marker, terminate = Mock(), Mock(), Mock()
        with patch.object(signal, "getsignal", return_value=signal.SIG_IGN):
            with self.assertRaisesRegex(ValueError, "remain waitable"):
                start_tracked_fixture(spawn, marker, terminate, ["inert"], start_new_session=True)
        spawn.assert_not_called()
        terminate.assert_not_called()


class UnenrolledProducerTests(unittest.TestCase):
    def setUp(self):
        self.tmp = tempfile.TemporaryDirectory()
        self.addCleanup(self.tmp.cleanup)
        self.root = Path(self.tmp.name).resolve()
        self.lock = self.root / 'artifact.lease'
        self.lock.touch(mode=0o600)

    def test_zero_copy_producer_finishes_without_enrollment_or_receipt(self):
        result = operation.execute(self.root, self.lock,
            [sys.executable, '-c', "from pathlib import Path; Path('image.tar').write_bytes(b'new image archive')"],
            producer_only=True)
        self.assertEqual(result, {'state': 'producer_finished_unenrolled'})
        self.assertEqual(sorted(p.name for p in self.root.iterdir()), ['artifact.lease', 'image.tar'])
        self.assertEqual((self.root/'image.tar').read_bytes(), b'new image archive')

    def test_unenrolled_mode_rejects_manifest_and_consumer_combination(self):
        manifest = self.root / "existing.json"
        manifest.write_text("{}")
        for opts, reason in (({"manifest_path": manifest}, "cannot issue terminal receipts"),
                             ({"consumer": True}, "modes are exclusive")):
            with self.subTest(opts=opts), patch.object(operation.subprocess, "Popen") as launch:
                with self.assertRaisesRegex(Refuse, reason):
                    operation.execute(self.root, self.lock, [sys.executable, "-c", "pass"],
                                      producer_only=True, **opts)
                launch.assert_not_called()
        manifest.unlink()
        self.assertEqual(list(self.root.iterdir()), [self.lock])

    def test_required_handoff_rejects_missing_or_invalid_descriptor_metadata(self):
        with patch.dict(os.environ, {}, clear=True):
            self.assertEqual(operation.lease_subprocess_options(), {})
            with self.assertRaisesRegex(Refuse, "valid inherited artifact lease required"):
                operation.lease_subprocess_options(required=True)
        with open_lease(self.lock) as lease:
            fcntl.flock(lease, fcntl.LOCK_EX | fcntl.LOCK_NB)
            hints = lease_environment(lease, exclusive=True)
            with patch.dict(os.environ, hints, clear=True):
                self.assertEqual(operation.lease_subprocess_options(required=True),
                                 {"pass_fds": (lease.fileno(),)})
            for raw, reason in (('1', 'valid inherited artifact lease required'),
                                ('-1', 'valid inherited artifact lease required'),
                                ('garbage', 'valid inherited artifact lease required'),
                                ('9999999999', 'unavailable inherited artifact lease')):
                with self.subTest(raw=raw), patch.dict(os.environ,
                        dict(hints, FC_ARTIFACT_LEASE_FD=raw), clear=True):
                    with self.assertRaisesRegex(Refuse, reason):
                        operation.lease_subprocess_options(required=True)

    def test_required_handoff_rejects_closed_descriptor_with_same_metadata(self):
        with open_lease(self.lock) as lease:
            fcntl.flock(lease, fcntl.LOCK_EX | fcntl.LOCK_NB)
            fd = lease.fileno()
            hints = lease_environment(lease, exclusive=True)
            with patch.dict(os.environ, hints, clear=True):
                self.assertEqual(operation.lease_subprocess_options(required=True), {"pass_fds": (fd,)})
                lease.close()
                with self.assertRaisesRegex(Refuse, "unavailable inherited artifact lease"):
                    operation.lease_subprocess_options(required=True)

    def test_required_handoff_rejects_unlocked_correct_inode(self):
        with open_lease(self.lock) as lease:
            hints=lease_environment(lease, exclusive=True)
            with patch.dict(os.environ,hints,clear=True):
                with self.assertRaisesRegex(Refuse,"flock is not held"):
                    operation.lease_subprocess_options(required=True)
            fcntl.flock(lease,fcntl.LOCK_EX|fcntl.LOCK_NB)
            # A second open description of the very same inode has no lock.
            with open_lease(self.lock) as independent, patch.dict(os.environ,
                    lease_environment(independent,exclusive=True),clear=True):
                with self.assertRaisesRegex(Refuse,"flock is not held"):
                    operation.lease_subprocess_options(required=True)
            fd=lease.fileno()
            with patch.dict(os.environ,hints,clear=True):
                self.assertEqual(operation.lease_subprocess_options(required=True),{"pass_fds":(fd,)})
            with patch.dict(os.environ,dict(hints,FC_ARTIFACT_LEASE_IDENTITY=hints["FC_ARTIFACT_LEASE_IDENTITY"][:-5]+"READ"),clear=True):
                with self.assertRaisesRegex(Refuse,"flock is not held"):
                    operation.lease_subprocess_options(required=True)
            mismatched=f"{os.fstat(fd).st_dev}:{os.fstat(fd).st_ino+1}:WRITE"
            with patch.dict(os.environ,dict(hints,FC_ARTIFACT_LEASE_IDENTITY=mismatched),clear=True):
                with self.assertRaisesRegex(Refuse,"lease identity changed"):
                    operation.lease_subprocess_options(required=True)

    def test_actual_wrappers_bind_both_lease_modes(self):
        for consumer,mode in ((True,"READ"),(False,"WRITE")):
            with self.subTest(mode=mode):
                child=("import os,sys; sys.path.insert(0,"+repr(str(Path(operation.__file__).parent))+"); "
                       "from artifact_operation import lease_subprocess_options; "
                       "fd=int(os.environ['FC_ARTIFACT_LEASE_FD']); info=os.fstat(fd); "
                       "expected=f'{info.st_dev}:{info.st_ino}:"+mode+"'; "
                       "exec(\"if os.environ['FC_ARTIFACT_LEASE_IDENTITY'] != expected: "
                       "raise RuntimeError('wrong lease identity')\"); "
                       "exec(\"if lease_subprocess_options(required=True,expected_mode='" + mode + "') != {'pass_fds':(fd,)}: "
                       "raise RuntimeError('wrong passed descriptors')\")")
                operation.execute(self.root,self.lock,[sys.executable,"-O","-c",child],
                                  consumer=consumer,producer_only=not consumer)

    def test_read_lease_cannot_dispatch_write_required_work(self):
        module = str(Path(operation.__file__).parent)
        child = f"""
import subprocess, sys
sys.path.insert(0, {module!r})
from artifact_operation import Refuse, lease_subprocess_options
try:
    options = lease_subprocess_options(expected_mode="WRITE")
except Refuse as exc:
    if str(exc) != "inherited artifact lease must be WRITE":
        raise
    raise SystemExit(3)
subprocess.run([sys.executable, "-c", "from pathlib import Path; Path('local-fixture').touch()"],
               check=True, **options)
"""
        children = []
        popen = subprocess.Popen

        def record_child(*args, **kwargs):
            process = popen(*args, **kwargs)
            children.append(process)
            return process

        with patch.object(operation.subprocess, "Popen", side_effect=record_child):
            with self.assertRaisesRegex(Refuse, "operation failed"):
                operation.execute(self.root, self.lock, [sys.executable, "-c", child], consumer=True)
        self.assertEqual([process.returncode for process in children], [3],
                         "the child must reject the READ lease, not fail for an unrelated reason")
        self.assertFalse((self.root/"local-fixture").exists())
        self.assertEqual(operation.execute(self.root, self.lock,
            [sys.executable, "-c", child], producer_only=True)["state"], "producer_finished_unenrolled")
        self.assertTrue((self.root/"local-fixture").is_file())

    def test_failed_producer_preserves_original_archive_without_receipt(self):
        with self.assertRaisesRegex(Refuse, "operation failed; no terminal receipt issued"):
            operation.execute(self.root, self.lock,
                [sys.executable, '-c', "from pathlib import Path; Path('image.tar').write_bytes(b'partial'); raise SystemExit(3)"],
                producer_only=True)
        self.assertEqual((self.root/'image.tar').read_bytes(), b'partial')
        self.assertEqual(len(list(self.root.iterdir())), 2)

    def test_nested_import_keeps_exact_lease_after_wrapper_death(self):
        leader = self.root / 'fixture-group'
        ready, finish = self.root/'ready', self.root/'finish'
        startup_deadline = time.monotonic() + 5
        leaf = ("import os,time,json; from pathlib import Path; "
            "fd=int(os.environ['FC_ARTIFACT_LEASE_FD']); s=os.fstat(fd); "
            "ready=Path('ready'); tmp=ready.with_suffix('.tmp'); "
            "tmp.write_text(json.dumps([s.st_dev,s.st_ino])); tmp.replace(ready); "
            "exec('for _ in range(1000):\\n if Path(\"finish\").exists(): break\\n time.sleep(.01)\\nelse: raise RuntimeError(\"import timed out\")'); Path('finish-ack').touch()")
        # Registration authorizes launch only; the leaf still publishes separate readiness.
        middle = ("import os,sys,subprocess; sys.path.insert(0,"+repr(str(Path(operation.__file__).parent))+"); "
            "from artifact_operation import lease_subprocess_options; "
            "from pathlib import Path; "
            "from test_artifact_unenrolled import fixture_start_status; "
            "registered=Path("+repr(str(leader))+").exists; "
            "finished=Path('finish').exists; "
            "startup=fixture_start_status(registered,finished,deadline="+repr(startup_deadline)+"); "
            "startup == 'ready' or sys.exit('fixture startup registration: '+startup); "
            "worker=subprocess.Popen([sys.executable,'-c',"+repr(leaf)+"],**lease_subprocess_options(required=True,expected_mode='WRITE')); "
            "os.close(int(os.environ['FC_ARTIFACT_LEASE_FD'])); Path('middle-closed').touch(); "
            "status=worker.wait(timeout=12); "
            "Path('worker-finished').touch(); "
            "Path('worker-success').touch() if status == 0 else None")
        # The real wrapper gives its child a second session; record that fresh
        # group at the launch boundary so teardown owns both fixture groups.
        track = (
            "import os,runpy,subprocess,sys; from pathlib import Path; "
            "source=sys.argv.pop(1); sys.path.insert(0,str(Path(source).parent)); "
            "from test_artifact_unenrolled import start_tracked_fixture; "
            "real=subprocess.Popen; marker=Path(sys.argv.pop(1)); "
            "subprocess.Popen=lambda *a, **k: start_tracked_fixture(real,marker,os.killpg,*a,**k); "
            "sys.argv[0]=source; "
            "runpy.run_path(source,run_name='__main__')"
        )
        wrapper = subprocess.Popen([sys.executable, '-c', track, str(Path(operation.__file__)),
            str(leader), '--root', str(self.root),
            '--lock-file', str(self.lock), '--producer-only', '--', sys.executable, '-c', middle],
            stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL, start_new_session=True)
        try:
            startup = fixture_start_status(
                lambda: ready.exists() and (self.root / "middle-closed").exists(),
                lambda: wrapper.poll() is not None,
                deadline=startup_deadline,
            )
            self.assertNotEqual(startup, 'exited', "wrapper exited before publishing both readiness markers")
            self.assertEqual(startup, 'ready', "startup deadline expired before both readiness markers")
            self.assertEqual(json.loads(ready.read_text()), [self.lock.stat().st_dev,self.lock.stat().st_ino])
            self.assertIsNone(wrapper.poll(), "wrapper exited before the fixture killed it")
            wrapper.kill()
            self.assertEqual(wrapper.wait(timeout=3), -signal.SIGKILL,
                             "wrapper must exit because it was killed")
            with open_lease(self.lock) as lease:
                with self.assertRaises(BlockingIOError):
                    fcntl.flock(lease,fcntl.LOCK_EX|fcntl.LOCK_NB)
            finish.touch()
            released = False
            for _ in range(200):
                with open_lease(self.lock) as lease:
                    try:
                        fcntl.flock(lease,fcntl.LOCK_EX|fcntl.LOCK_NB)
                        released = True
                        break
                    except BlockingIOError:
                        time.sleep(.01)
            self.assertTrue(released, 'nested child did not release custody after finishing')
            deadline = time.monotonic() + 2
            while not (self.root / 'worker-success').exists() and time.monotonic() < deadline:
                time.sleep(.01)
            self.assertTrue((self.root / 'finish-ack').is_file(), 'leaf did not acknowledge finish')
            self.assertTrue((self.root / 'worker-success').is_file(), 'leaf did not exit successfully')
            self.assertFalse(any(p.name.endswith('.json') for p in self.root.iterdir()))
        finally:
            notified = False
            try:
                finish.touch(exist_ok=True)
                notified = True
            finally:
                worker_finished = self.root / 'worker-finished'
                if notified:
                    # The worker is a separate session and can outlive a reaped wrapper.
                    # Give its foreground leaf a chance to see finish before removing root.
                    deadline = time.monotonic() + 3
                    while (wrapper.poll() is None or (leader.exists() and not worker_finished.exists())):
                        if time.monotonic() >= deadline:
                            break
                        time.sleep(.01)
                try:
                    if wrapper.poll() is None:
                        wrapper.kill()
                        wrapper.wait(timeout=3)
                finally:
                    try:
                        if leader.exists() and not worker_finished.exists():
                            try:
                                os.killpg(int(leader.read_text()), signal.SIGKILL)
                            except ProcessLookupError:
                                pass
                    finally:
                        # Wait for the inherited lease to close, including after forced teardown.
                        deadline = time.monotonic() + 3
                        while True:
                            with open_lease(self.lock) as lease:
                                try:
                                    fcntl.flock(lease, fcntl.LOCK_EX | fcntl.LOCK_NB)
                                    break
                                except BlockingIOError:
                                    if time.monotonic() >= deadline:
                                        self.fail('fixture worker retained the lease after teardown')
                            time.sleep(.01)


if __name__ == '__main__':
    unittest.main()
