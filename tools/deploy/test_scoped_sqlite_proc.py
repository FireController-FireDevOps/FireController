import os
from pathlib import Path
import signal
import subprocess
import sys
import time
import unittest
from unittest.mock import MagicMock, Mock, call

from artifact_test_fixtures import temporary_directory
from scoped_sqlite_proc import _birth, observe_stopped_descriptor


def _stop_test_child(proc, timeout=5):
    # This is only the Popen child owned by the test. SIGCONT can race the
    # child's initial SIGSTOP; SIGKILL works on either side of that stop.
    try:
        proc.kill()
        try:
            proc.wait(timeout=timeout)
        except subprocess.TimeoutExpired as error:
            raise AssertionError("could not confirm that the owned fixture child was reaped") from error
    finally:
        if proc.stdin is not None:
            proc.stdin.close()


def _wait_for_test_child_stop(pid, timeout=5):
    deadline = time.monotonic() + timeout
    while True:
        observed, status = os.waitpid(pid, os.WUNTRACED | os.WNOHANG)
        if observed:
            return observed, status
        if time.monotonic() >= deadline:
            raise TimeoutError("fixture child did not reach its stop")
        time.sleep(0.01)


class ScopedSqliteProcCleanupTest(unittest.TestCase):
    def test_owned_child_reap_is_bounded_and_closes_parent_stdin(self):
        proc = Mock()
        _stop_test_child(proc, timeout=0.25)
        self.assertEqual(proc.method_calls, [
            call.kill(),
            call.wait(timeout=0.25),
            call.stdin.close(),
        ])

    def test_timeout_is_reported_without_unbounded_retry(self):
        proc = Mock()
        cause = subprocess.TimeoutExpired("inert fixture", 0.25)
        proc.wait.side_effect = cause
        with self.assertRaisesRegex(AssertionError, "could not confirm.*fixture child was reaped") as failure:
            _stop_test_child(proc, timeout=0.25)
        self.assertIs(failure.exception.__cause__, cause)
        self.assertEqual(proc.method_calls, [
            call.kill(),
            call.wait(timeout=0.25),
            call.stdin.close(),
        ])


class ScopedSqliteProcBirthParseTest(unittest.TestCase):
    def test_reads_ascii_birth_metadata_after_non_ascii_name(self):
        # Standard fields: state, fields 4–21, starttime (22), then vsize.
        suffix = " ".join(["T", *(["0"] * 18), "12345", "4096"])
        for name in ("ordinary fixture", "Māori (fixture) worker"):
            with self.subTest(name=name):
                task = MagicMock()
                task.__truediv__.return_value.read_bytes.return_value = (
                    f"41 ({name}) {suffix}\n".encode("utf-8")
                )
                self.assertEqual(_birth(task), ("T", 12345))
                task.__truediv__.assert_called_once_with("stat")


class ScopedSqliteProcTest(unittest.TestCase):
    def test_cancellation_reaps_owned_child_before_it_can_stop(self):
        proc = subprocess.Popen(
            [sys.executable, "-c",
             "import os,signal,sys;\nif sys.stdin.buffer.read(1): os.kill(os.getpid(),signal.SIGSTOP)"],
            stdin=subprocess.PIPE,
        )
        _stop_test_child(proc)
        self.assertEqual(proc.returncode, -signal.SIGKILL)
        with self.assertRaises(ChildProcessError):
            os.waitpid(proc.pid, os.WNOHANG)

    def test_pins_actual_disposable_child_and_deleted_regular_descriptor(self):
        with temporary_directory() as scratch:
            path = Path(scratch) / "file"
            path.write_bytes(b"fixture")
            expected = path.stat()
            with path.open("rb") as fd:
                proc = subprocess.Popen(
                    [sys.executable, "-c", "import os,signal; os.kill(os.getpid(),signal.SIGSTOP)"],
                    pass_fds=(fd.fileno(),),
                )
                try:
                    pid, status = _wait_for_test_child_stop(proc.pid)
                    self.assertTrue(os.WIFSTOPPED(status))
                    task = Path("/proc") / str(pid)
                    _, birth = _birth(task)
                    exe = Path(sys.executable).stat()
                    path.unlink()
                    options = dict(
                        birth=birth, executable=(exe.st_dev, exe.st_ino),
                        mount_device=expected.st_dev,
                    )
                    self.assertEqual(
                        observe_stopped_descriptor(pid, fd.fileno(), **options),
                        (birth, expected.st_dev, expected.st_ino),
                    )
                    options["birth"] += 1
                    self.assertIsNone(observe_stopped_descriptor(pid, fd.fileno(), **options))
                finally:
                    _stop_test_child(proc)
