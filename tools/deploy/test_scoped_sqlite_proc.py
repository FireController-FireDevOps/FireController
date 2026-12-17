import os
from pathlib import Path
import signal
import subprocess
import sys
import tempfile
import unittest

from scoped_sqlite_proc import _birth, observe_stopped_descriptor


class ScopedSqliteProcTest(unittest.TestCase):
    def test_pins_actual_disposable_child_and_deleted_regular_descriptor(self):
        with tempfile.TemporaryDirectory() as scratch:
            path = Path(scratch) / "file"
            path.write_bytes(b"fixture")
            expected = path.stat()
            with path.open("rb") as fd, subprocess.Popen(
                [sys.executable, "-c", "import os,signal; os.kill(os.getpid(),signal.SIGSTOP)"],
                pass_fds=(fd.fileno(),),
            ) as proc:
                try:
                    pid, status = os.waitpid(proc.pid, os.WUNTRACED)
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
                    os.kill(proc.pid, signal.SIGCONT)
