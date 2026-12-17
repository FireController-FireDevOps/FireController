from pathlib import Path
from types import SimpleNamespace
import subprocess
import sys
import tempfile
import unittest

from qualify_scoped_launches import CASE_NAME
from scoped_sqlite_foreground import foreground_trace_hook


class ForegroundHookTest(unittest.TestCase):
    def test_exact_child_and_reap_even_when_observer_refuses(self):
        for reject in (False, True):
            with self.subTest(reject=reject), tempfile.TemporaryDirectory() as temp:
                calls = []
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
                            raise ValueError("no qualified capacity write")
                        return "inert exact proof"
                    with foreground_trace_hook(
                        operation, private_work=Path(temp), observe=observe
                    ) as results:
                        if reject:
                            with self.assertRaises(RuntimeError):
                                operation.wait_foreground(child, 5, lambda: False)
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
        with (tempfile.TemporaryDirectory() as temp,
              patch("scoped_sqlite_foreground.os.getpgid", return_value=7),
              patch("scoped_sqlite_foreground.os.pidfd_open", return_value=9),
              patch("scoped_sqlite_foreground.os.close") as close,
              foreground_trace_hook(harness, private_work=Path(temp), observe=observe) as results):
            with self.assertRaisesRegex(RuntimeError, "trace refused") as caught:
                harness.wait_foreground(SimpleNamespace(pid=7), 5, cancelled)
            self.assertIsInstance(caught.exception.__cause__, ScopeRefused)
            self.assertEqual(results, [])
            self.assertEqual(calls, [7])
            close.assert_called_once_with(9)

    def test_owned_observer_cancels_during_readiness_without_attaching(self):
        from unittest.mock import patch
        from scoped_sqlite_foreground import trace_owned_foreground
        from scoped_sqlite_linux import ScopeRefused
        import time

        with tempfile.TemporaryDirectory() as temp:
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
                  patch("scoped_sqlite_foreground.time.sleep")):
                with self.assertRaisesRegex(ScopeRefused, "trace cancelled"):
                    trace_owned_foreground(
                        7, 9, work, time.monotonic() + 5, lambda: ready_attempted,
                        root=root, lease=lease, runner=runner, kind="wal",
                        before_arm=lambda: self.fail("cancelled observer armed"),
                    )
                ready.assert_called_once_with(work / "output")
                tracer.assert_not_called()

    def test_reaper_refusal_retains_observer_cause(self):
        with tempfile.TemporaryDirectory() as temp:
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
            tempfile.TemporaryDirectory() as temp,
            patch("scoped_sqlite_foreground.os.getpgid", return_value=42),
            patch("scoped_sqlite_foreground.os.pidfd_open", return_value=7),
            patch("scoped_sqlite_foreground.os.close") as close,
            patch("builtins.print", side_effect=BrokenPipeError),
            foreground_trace_hook(operation, private_work=Path(temp), observe=observe),
        ):
            with self.assertRaisesRegex(RuntimeError, "trace refused") as caught:
                operation.wait_foreground(process, 5, lambda: False)
            self.assertIs(caught.exception.__cause__, cause)
            self.assertEqual(calls, [42])
            close.assert_called_once_with(7)

    def test_safe_refusal_is_flushed_before_reaping(self):
        from unittest.mock import patch
        from scoped_sqlite_linux import ScopeRefused

        for failure, expected in (
            (ScopeRefused("fixture syscall observation deadline expired (stops=12, paired writes=3)"),
             "deadline expired (stops=12, paired writes=3)"),
            (ValueError("private unexpected details"), "ValueError"),
        ):
            with tempfile.TemporaryDirectory() as temp:
                seen = []
                def log(message, *, file, flush):
                    self.assertIs(file, sys.stderr)
                    self.assertTrue(flush)
                    self.assertIn(expected, message)
                    self.assertNotIn("private unexpected details", message)
                    seen.append("flushed")
                def reap(_child, _timeout, cancelled):
                    self.assertEqual(seen, ["flushed"])
                    self.assertTrue(cancelled())
                    return 0
                def observe(*_args):
                    raise failure
                harness = SimpleNamespace(wait_foreground=reap)
                with (patch("scoped_sqlite_foreground.os.getpgid", return_value=7),
                      patch("scoped_sqlite_foreground.os.pidfd_open", return_value=9),
                      patch("scoped_sqlite_foreground.os.close"),
                      patch("builtins.print", side_effect=log),
                      foreground_trace_hook(harness, private_work=Path(temp), observe=observe) as results):
                    with self.assertRaises(RuntimeError) as caught:
                        harness.wait_foreground(SimpleNamespace(pid=7), 5, lambda: False)
                    self.assertIs(caught.exception.__cause__, failure)
                    self.assertEqual(results, [])
