from pathlib import Path
from types import SimpleNamespace
import errno
import os
import subprocess
import sys
import unittest

from artifact_test_fixtures import temporary_directory
from qualify_scoped_launches import CASE_NAME
from scoped_sqlite_foreground import foreground_trace_hook
from artifact_test_fixtures import temporary_directory


class ForegroundHookTest(unittest.TestCase):
    def require_pidfd_open_runtime(self):
        try:
            probe = os.pidfd_open(os.getpid())
        except OSError as exc:
            if exc.errno in (errno.ENOSYS, errno.ENOTSUP, errno.EPERM):
                self.skipTest("pidfd_open unavailable in this test environment")
            raise
        else:
            os.close(probe)

    def test_pidfd_runtime_probe_closes_available_descriptor(self):
        from unittest.mock import patch

        with (
            patch.object(os, "getpid", return_value=812),
            patch.object(os, "pidfd_open", return_value=41, create=True) as open_pidfd,
            patch.object(os, "close") as close_fd,
        ):
            self.require_pidfd_open_runtime()
        open_pidfd.assert_called_once_with(812)
        close_fd.assert_called_once_with(41)

    def test_pidfd_runtime_probe_skips_only_unavailable_syscall(self):
        from unittest.mock import patch

        for code in (errno.ENOSYS, errno.ENOTSUP, errno.EPERM):
            with (
                self.subTest(code=code),
                patch.object(os, "pidfd_open", side_effect=OSError(code, "test"), create=True),
                patch.object(os, "close") as close_fd,
                self.assertRaisesRegex(unittest.SkipTest, "pidfd_open unavailable"),
            ):
                self.require_pidfd_open_runtime()
            close_fd.assert_not_called()

    def test_pidfd_runtime_probe_keeps_unexpected_error(self):
        from unittest.mock import patch

        with (
            patch.object(os, "pidfd_open", side_effect=OSError(errno.EIO, "test"), create=True),
            patch.object(os, "close") as close_fd,
            self.assertRaises(OSError) as caught,
        ):
            self.require_pidfd_open_runtime()
        self.assertEqual(caught.exception.errno, errno.EIO)
        close_fd.assert_not_called()

    @unittest.skipUnless(sys.platform == "linux" and hasattr(os, "pidfd_open"), "real pidfd required")
    def test_exact_child_and_reap_even_when_observer_refuses(self):
        self.require_pidfd_open_runtime()
        for reject in (False, True):
            with self.subTest(reject=reject), temporary_directory() as temp:
                calls = []
                refusal = ValueError("no qualified capacity write")
                def reap(child, timeout, cancelled):
                    calls.append(("reap", child.pid, cancelled()))
                    child.terminate()
                    return child.wait(timeout=timeout)
                operation = SimpleNamespace(wait_foreground=reap)
                with subprocess.Popen(
                    [sys.executable, "-c", "import time; time.sleep(20)"],
                    start_new_session=True,
                ) as child:
                    def observe(pid, pidfd, work, deadline, cancelled):
                        self.assertFalse(cancelled())
                        calls.append(("observe", pid, work))
                        self.assertGreaterEqual(pidfd, 0)
                        if reject:
                            raise refusal
                        return "inert exact proof"
                    with foreground_trace_hook(
                        operation, private_work=Path(temp), observe=observe
                    ) as results:
                        if reject:
                            with self.assertRaises(RuntimeError) as caught:
                                operation.wait_foreground(child, 5, lambda: False)
                            self.assertIs(caught.exception.__cause__, refusal)
                            self.assertEqual(results, [])
                        else:
                            operation.wait_foreground(child, 5, lambda: False)
                            self.assertEqual(results, ["inert exact proof"])
                    self.assertIsNotNone(child.returncode)
                    self.assertIs(operation.wait_foreground, reap)
                    self.assertEqual(calls, [
                        ("observe", child.pid, Path(temp)), ("reap", child.pid, reject)
                    ])


    def test_only_named_foreground_pressure_cases_can_use_kernel_suffix(self):
        for name in ("fg-wal-full-kernel-write", "fg-temp-full-kernel-write", "unit-wal-full"):
            self.assertIsNotNone(CASE_NAME.fullmatch(name), name)
        for name in ("unit-wal-full-kernel-write", "fg-temp-ok-kernel-write",
                     "fg-temp-full-kernel-write-after-reclaim", "../fg-wal-full-kernel-write"):
            self.assertIsNone(CASE_NAME.fullmatch(name), name)

    def test_cancellation_during_observation_flows_to_original_reaper(self):
        from unittest.mock import patch
        from scoped_sqlite_linux import ScopeRefused

        state = {"cancelled": False}
        def cancelled():
            return state["cancelled"]

        def observe(_pid, _pidfd, _work, _deadline, check_cancelled):
            self.assertIs(check_cancelled, cancelled)
            state["cancelled"] = True
            if check_cancelled():
                raise ScopeRefused("disposable foreground trace cancelled")
            self.fail("cancelled observer continued")

        calls = []
        def reap(child, _timeout, check_cancelled):
            calls.append(child.pid)
            self.assertTrue(check_cancelled())
            return 1

        harness = SimpleNamespace(wait_foreground=reap)
        with (temporary_directory() as temp,
              patch("scoped_sqlite_foreground.os.getpgid", return_value=7),
              patch("scoped_sqlite_foreground.os.pidfd_open", return_value=9, create=True),
              patch("scoped_sqlite_foreground.os.close") as close,
              foreground_trace_hook(harness, private_work=Path(temp), observe=observe) as results):
            with self.assertRaisesRegex(RuntimeError, "trace refused") as caught:
                harness.wait_foreground(SimpleNamespace(pid=7), 5, cancelled)
            self.assertIsInstance(caught.exception.__cause__, ScopeRefused)
            self.assertEqual(results, [])
            self.assertEqual(calls, [7])
            close.assert_called_once_with(9)

    def test_owned_observer_cancels_during_readiness_without_attaching(self):
        self.assert_readiness_refusal(exited=False)

    def test_owned_observer_refuses_exited_child_without_waiting_or_attaching(self):
        self.assert_readiness_refusal(exited=True)

    def assert_readiness_refusal(self, *, exited):
        from unittest.mock import patch
        from scoped_sqlite_foreground import trace_owned_foreground
        from scoped_sqlite_linux import ScopeRefused
        import select
        import time

        with temporary_directory() as temp:
            root = Path(temp)
            work = root / "work"
            work.mkdir()
            runner = root / "runner"
            runner.write_bytes(b"disposable fixture")
            lease = SimpleNamespace(stat=lambda: SimpleNamespace(
                st_dev=root.stat().st_dev + 1, st_ino=21,
            ))

            ready_attempted = False
            def not_ready(_output):
                nonlocal ready_attempted
                ready_attempted = True
                raise FileNotFoundError

            with (patch("scoped_sqlite_observer._read_ready", side_effect=not_ready) as ready,
                  patch("scoped_sqlite_linux.LinuxFixtureTraceOS") as tracer,
                  patch("select.poll") as poll,
                  patch("scoped_sqlite_foreground.time.sleep") as sleep):
                poll.return_value.poll.return_value = [(9, select.POLLIN)] if exited else []
                expected = "exited before trace readiness" if exited else "trace cancelled"
                with self.assertRaisesRegex(ScopeRefused, expected):
                    trace_owned_foreground(
                        7, 9, work, time.monotonic() + 5, lambda: not exited and ready_attempted,
                        root=root, lease=lease, runner=runner, kind="wal",
                        before_arm=lambda: self.fail("cancelled observer armed"),
                    )
                ready.assert_called_once_with(work / "output")
                poll.return_value.register.assert_called_once_with(9, select.POLLIN)
                tracer.assert_not_called()
                if exited:
                    sleep.assert_not_called()

    @unittest.skipUnless(sys.platform == "linux" and hasattr(os, "pidfd_open"), "real pidfd required")
    def test_reaper_refusal_retains_observer_cause(self):
        self.require_pidfd_open_runtime()
        with temporary_directory() as temp:
            cause = ValueError("owned observer refused the original case")
            def reap(child, timeout, cancelled):
                self.assertTrue(cancelled())
                child.terminate()
                child.wait(timeout=timeout)
                raise RuntimeError("foreground cancelled after reap")
            def observe(*args):
                raise cause
            operation = SimpleNamespace(wait_foreground=reap)
            with subprocess.Popen(
                [sys.executable, "-c", "import time; time.sleep(20)"],
                start_new_session=True,
            ) as child:
                with foreground_trace_hook(operation, private_work=Path(temp), observe=observe):
                    with self.assertRaisesRegex(RuntimeError, "foreground cancelled") as caught:
                        operation.wait_foreground(child, 5, lambda: False)
                self.assertIs(caught.exception.__cause__, cause)
                self.assertIsNotNone(child.returncode)

    def test_observer_refusal_does_not_replace_reaper_cause(self):
        from unittest.mock import patch

        owner_cause = OSError("inert owner witness")
        observer = ValueError("inert private observer details")
        refusal = RuntimeError("foreground reap unconfirmed")

        def reap(_child, _timeout, cancelled):
            self.assertTrue(cancelled())
            raise refusal from owner_cause

        def observe(*_args):
            raise observer

        operation = SimpleNamespace(wait_foreground=reap)
        child = SimpleNamespace(pid=42)
        with (
            patch.object(Path, "resolve", lambda path: path),
            patch("scoped_sqlite_foreground.os.getpgid", return_value=42),
            patch("scoped_sqlite_foreground.os.pidfd_open", return_value=7, create=True),
            patch("scoped_sqlite_foreground.os.close"),
            foreground_trace_hook(operation, private_work=Path("/fixture"), observe=observe),
        ):
            with self.assertRaisesRegex(RuntimeError, "reap unconfirmed") as caught:
                operation.wait_foreground(child, 5, lambda: False)
        self.assertIs(caught.exception, refusal)
        self.assertIs(caught.exception.__cause__, owner_cause)
        if hasattr(refusal, "add_note"):
            self.assertEqual(refusal.__notes__, ["Disposable foreground observer refused: ValueError"])

    def test_closed_diagnostic_pipe_still_reaps_preserving_refusal(self):
        from unittest.mock import patch

        cause = ValueError("observe refused")
        calls = []

        def reap(process, _timeout, cancelled):
            calls.append(process.pid)
            self.assertTrue(cancelled())
            return 1

        def observe(*_args):
            raise cause

        operation = SimpleNamespace(wait_foreground=reap)
        process = SimpleNamespace(pid=42)
        with (
            temporary_directory() as temp,
            patch("scoped_sqlite_foreground.os.getpgid", return_value=42),
            patch("scoped_sqlite_foreground.os.pidfd_open", return_value=7, create=True),
            patch("scoped_sqlite_foreground.os.close") as close,
            patch("builtins.print", side_effect=BrokenPipeError),
            foreground_trace_hook(operation, private_work=Path(temp), observe=observe),
        ):
            with self.assertRaisesRegex(RuntimeError, "trace refused") as caught:
                operation.wait_foreground(process, 5, lambda: False)
            self.assertIs(caught.exception.__cause__, cause)
            self.assertEqual(calls, [42])
            close.assert_called_once_with(7)

    def test_refusal_preserves_diagnostics_without_writing_to_a_stalled_pipe(self):
        from unittest.mock import patch
        from scoped_sqlite_linux import ScopeRefused

        for failure, expected in (
            (ScopeRefused("fixture syscall observation deadline expired (stops=12, paired writes=3)"),
             "deadline expired (stops=12, paired writes=3)"),
            (ValueError("private unexpected details"), "ValueError"),
        ):
            with temporary_directory() as temp:
                seen = []
                def reap(_child, _timeout, cancelled):
                    self.assertFalse(hasattr(failure, "__notes__"))
                    self.assertTrue(cancelled())
                    seen.append("reap")
                    return 0
                def observe(*_args):
                    raise failure
                harness = SimpleNamespace(wait_foreground=reap)
                with (patch("scoped_sqlite_foreground.os.getpgid", return_value=7),
                      patch("scoped_sqlite_foreground.os.pidfd_open", return_value=9, create=True),
                      patch("scoped_sqlite_foreground.os.close"),
                      patch("builtins.print", side_effect=AssertionError("diagnostic pipe must not be written")) as sink,
                      foreground_trace_hook(harness, private_work=Path(temp), observe=observe) as results):
                    with self.assertRaises(RuntimeError) as caught:
                        harness.wait_foreground(SimpleNamespace(pid=7), 5, lambda: False)
                    self.assertIs(caught.exception.__cause__, failure)
                    self.assertEqual(seen, ["reap"])
                    sink.assert_not_called()
                    self.assertIn(expected, failure.__notes__[0])
                    self.assertNotIn("private unexpected details", failure.__notes__[0])
                    self.assertEqual(results, [])

    def test_identity_loss_during_refusal_cannot_claim_owner_reap(self):
        import owned_group
        import rehearsal_operation as operation
        from unittest.mock import Mock, patch

        from artifact_retention import Refuse
        from scoped_sqlite_foreground import _recover_refused_detach
        from scoped_sqlite_linux import ScopeRefused

        process = SimpleNamespace(pid=7, returncode=None)
        observer = Mock(terminal_observed=False)
        identity = Mock(side_effect=FileNotFoundError("inert task identity unavailable"))
        refusal = ScopeRefused("fixture observation refused")
        clock = [0.0]

        def observe(*_args):
            _recover_refused_detach(observer, refusal, identity)
            raise refusal

        def sleep(_seconds):
            clock[0] += 0.5

        with (
            patch.object(owned_group.time, "monotonic", side_effect=lambda: clock[0]),
            patch.object(owned_group.time, "sleep", side_effect=sleep),
            patch.object(owned_group, "leader_exited", return_value=False),
            patch.object(owned_group, "running_members", return_value=True),
            patch.object(owned_group.os, "killpg") as stop_owned_group,
            patch.object(owned_group.os, "waitpid") as reap,
            patch("scoped_sqlite_foreground.os.getpgid", return_value=7),
            patch("scoped_sqlite_foreground.os.pidfd_open", return_value=9, create=True),
            patch("scoped_sqlite_foreground.os.close"),
            foreground_trace_hook(operation, private_work=Path("/fixture"), observe=observe) as results,
        ):
            with self.assertRaisesRegex(Refuse, "foreground rehearsal owner reap unconfirmed") as caught:
                operation.wait_foreground(process, 5, lambda: False)
            self.assertIsInstance(caught.exception.__cause__, owned_group.Unsettled)
            self.assertIn("process group did not stop", str(caught.exception.__cause__))
            self.assertEqual(results, [])
            stop_owned_group.assert_called_once_with(7, owned_group.signal.SIGKILL)
            reap.assert_not_called()

        identity.assert_called_once_with()
        observer.detach_after_refusal.assert_not_called()
        observer.confirm_terminal.assert_not_called()
        self.assertFalse(hasattr(refusal, "settle_owned_observer"))
        self.assertEqual(clock[0], 1.0)
        self.assertIsNone(process.returncode)
        with self.assertRaisesRegex(Refuse, "foreground rehearsal owner reap unconfirmed"):
            operation.require_foreground_group_gone(process)

    def test_identity_checks_can_exhaust_deadline_before_attach_or_ballast(self):
        for expire_at_birth in (2, 5):
            with self.subTest(expire_at_birth=expire_at_birth):
                self.assert_setup_deadline(expire_at_birth)

    def test_fixture_deadline_controls_ack_even_with_capture_time_remaining(self):
        self.assert_setup_deadline(None, fixture_expiry=True)

    def test_tracer_initialization_cannot_attach_after_readiness_deadline(self):
        self.assert_setup_deadline(None, expire_in_constructor=True)

    def assert_setup_deadline(self, expire_at_birth, *, fixture_expiry=False, expire_in_constructor=False):
        from unittest.mock import patch
        from scoped_sqlite_foreground import trace_owned_foreground
        from scoped_sqlite_linux import ScopeRefused

        with temporary_directory() as temp:
            root = Path(temp)
            work = root / "work"
            work.mkdir()
            runner = root / "runner"
            runner.write_bytes(b"disposable fixture")
            staged = work / "migration-runner"
            staged.write_bytes(runner.read_bytes())
            staged_stat = staged.stat()
            lease = root / "lease"
            lease.write_bytes(b"")
            external = SimpleNamespace(st_dev=root.stat().st_dev + 1, st_ino=21)
            task = Path("/proc/7/task/8")
            original_stat, original_iterdir = Path.stat, Path.iterdir

            def stat(path, *args, **kwargs):
                if path == lease:
                    return external
                if path in (Path("/proc/self/ns/time"), task / "ns/time"):
                    return SimpleNamespace(st_dev=83, st_ino=27)
                if path == task / "exe":
                    return staged_stat
                return original_stat(path, *args, **kwargs)

            def iterdir(path):
                if path == task / "fd":
                    return iter((lease,))
                return original_iterdir(path)

            births, clock = 0, 0

            def birth(_task):
                nonlocal births, clock
                births += 1
                if births == expire_at_birth:
                    clock = 2
                return (8, 42)

            ready = SimpleNamespace(pid=7, tid=8, nonce="test-only", deadline_ns=1_000_000_000)
            (work / "output").mkdir()

            def before_arm():
                nonlocal clock
                if not fixture_expiry:
                    self.fail("expired observer started ballast")
                clock = 2
            with (patch.object(Path, "stat", stat), patch.object(Path, "iterdir", iterdir),
                  patch("scoped_sqlite_observer._read_ready", return_value=ready),
                  patch("scoped_sqlite_observer._publish_ack") as publish_ack,
                  patch("scoped_sqlite_observer.time.monotonic_ns", side_effect=lambda: clock*10**9),
                  patch("scoped_sqlite_proc._birth", side_effect=birth),
                  patch("select.poll") as poll,
                  patch("scoped_sqlite_linux.LinuxFixtureTraceOS") as tracer,
                  patch("scoped_sqlite_foreground.time.monotonic", side_effect=lambda: clock)):
                poll.return_value.poll.return_value = []
                if expire_in_constructor:
                    tracer_ops = tracer.return_value

                    def construct(_tid):
                        nonlocal clock
                        clock = 2
                        return tracer_ops

                    tracer.side_effect = construct
                readiness_expiry = fixture_expiry or expire_in_constructor
                expected = "readiness deadline expired" if readiness_expiry else "setup deadline expired"
                with self.assertRaisesRegex(ScopeRefused, expected):
                    trace_owned_foreground(
                        7, 9, work, 10 if readiness_expiry else 1, lambda: False,
                        root=root, lease=lease, runner=runner, kind="wal", before_arm=before_arm,
                    )
                publish_ack.assert_not_called()
                self.assertFalse((work / "output" / "trace-armed").exists())
                if expire_at_birth == 2:
                    tracer.assert_not_called()
                elif expire_in_constructor:
                    tracer.assert_called_once_with(8)
                    tracer.return_value.attach.assert_not_called()
                    tracer.return_value.detach_after_refusal.assert_not_called()
                else:
                    tracer.return_value.require_interrupt_stop.assert_called_once()
                    tracer.return_value.detach_after_refusal.assert_called_once()
