import os
import select
import subprocess
import sys
import tempfile
import time
import unittest
from pathlib import Path

TOOL = Path(__file__).with_name("machine_lock.py")


class MachineLockTest(unittest.TestCase):
    def setUp(self):
        self.dir = tempfile.TemporaryDirectory(prefix="machine lock ")
        self.addCleanup(self.dir.cleanup)
        self.env = {k: v for k, v in os.environ.items() if not k.startswith("FIRECONTROLLER_MACHINE_LOCK") and k != "CI"}
        self.env["FIRECONTROLLER_MACHINE_LOCK_PATH"] = str(Path(self.dir.name) / "heavy.lock")

    def run_tool(self, *args, **kw):
        proc = subprocess.Popen([sys.executable, str(TOOL), *args], env=self.env, stdout=subprocess.PIPE, stderr=subprocess.PIPE, **kw)
        self.addCleanup(self.cleanup_tool, proc)
        return proc

    @staticmethod
    def cleanup_tool(proc):
        # EOF also releases the holder if an assertion fails before normal release.
        if proc.stdin is not None and not proc.stdin.closed:
            proc.stdin.close()
        try:
            proc.wait(timeout=5)
        except subprocess.TimeoutExpired:
            proc.kill()
            proc.wait(timeout=5)
        finally:
            proc.stdout.close()
            proc.stderr.close()

    def read_notice(self, pipe, description):
        deadline = time.monotonic() + 10
        notice = bytearray()
        while b"\n" not in notice:
            ready, _, _ = select.select([pipe], [], [], max(0, deadline - time.monotonic()))
            self.assertTrue(ready, f"timed out waiting for {description}")
            chunk = os.read(pipe.fileno(), 4096)
            self.assertTrue(chunk, f"process closed its pipe before {description}: {notice!r}")
            notice.extend(chunk)
            self.assertLess(time.monotonic(), deadline, f"timed out waiting for {description}")
        return bytes(notice).split(b"\n", 1)[0]

    def test_second_run_waits_and_names_the_holder(self):
        marker = Path(self.dir.name) / "order"
        holder = (
            "import sys; from pathlib import Path; "
            "p = Path(sys.argv[1]); p.write_text('first\\n'); "
            "print('ready', flush=True); sys.stdin.buffer.read(1); "
            "with_text = p.read_text() + 'first-done\\n'; p.write_text(with_text)"
        )
        contender = (
            "import sys; from pathlib import Path; "
            "p = Path(sys.argv[1]); p.write_text(p.read_text() + 'second\\n')"
        )
        first = self.run_tool("run", "--", sys.executable, "-c", holder, str(marker), "holder-workload", stdin=subprocess.PIPE)
        self.assertEqual(self.read_notice(first.stdout, "holder readiness"), b"ready")
        second = self.run_tool("run", "--", sys.executable, "-c", contender, str(marker))
        try:
            notice = self.read_notice(second.stderr, "contender busy notice")
            self.assertIn(b"machine lock busy, waiting: pid", notice)
            self.assertIn(b"holder-workload", notice)
            self.assertEqual(marker.read_text().split(), ["first"])
        finally:
            first.stdin.close()

        second.communicate(timeout=30)
        first.wait(timeout=10)
        self.assertEqual(first.returncode, 0)
        self.assertEqual(second.returncode, 0)
        self.assertEqual(marker.read_text().split(), ["first", "first-done", "second"])

    def test_nested_run_reuses_the_held_lock(self):
        proc = self.run_tool("run", "--", sys.executable, str(TOOL), "run", "--", sys.executable, "-c", "pass")
        _, err = proc.communicate(timeout=10)
        self.assertEqual(proc.returncode, 0)
        self.assertNotIn(b"busy", err)

    def test_status_and_exit_code(self):
        proc = self.run_tool("run", "--", sys.executable, "-c", "raise SystemExit(3)")
        proc.communicate(timeout=10)
        self.assertEqual(proc.returncode, 3)
        status = self.run_tool("status")
        out, _ = status.communicate(timeout=10)
        self.assertEqual(out.strip(), b"free")


if __name__ == "__main__":
    unittest.main()
