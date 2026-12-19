import os
from pathlib import Path
import signal
import subprocess
import sys
import time
import unittest

from artifact_test_fixtures import temporary_directory
from scoped_sqlite_proc import _birth, observe_stopped_descriptor


def _stop_test_child(proc):
    # This is only the Popen child owned by the test. SIGCONT can race the
    # child's initial SIGSTOP; SIGKILL works on either side of that stop.
    proc.kill()
    proc.wait()


def _wait_for_test_child_stop(pid, timeout=5):
    deadline = time.monotonic() + timeout
    while True:
        observed, status = os.waitpid(pid, os.WUNTRACED | os.WNOHANG)
        if observed:
            return observed, status
        if time.monotonic() >= deadline:
            raise TimeoutError("fixture child did not reach its stop")
        time.sleep(0.01)


class ScopedSqliteProcTest(unittest.TestCase):
    def test_cancellation_reaps_owned_child_before_it_can_stop(self):
        with subprocess.Popen(
            [sys.executable, "-c",
             "import os,signal,sys;\nif sys.stdin.buffer.read(1): os.kill(os.getpid(),signal.SIGSTOP)"],
            stdin=subprocess.PIPE,
        ) as proc:
            _stop_test_child(proc)
            self.assertEqual(proc.returncode, -signal.SIGKILL)
            with self.assertRaises(ChildProcessError):
                os.waitpid(proc.pid, os.WNOHANG)


    def test_pins_actual_disposable_child_and_deleted_regular_descriptor(self):
        with temporary_directory() as scratch:
            path = Path(scratch) / "file"
            path.write_bytes(b"fixture")
            expected = path.stat()
            with path.open("rb") as fd, subprocess.Popen(
                [sys.executable, "-c", "import os,signal; os.kill(os.getpid(),signal.SIGSTOP)"],
                pass_fds=(fd.fileno(),),
            ) as proc:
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
