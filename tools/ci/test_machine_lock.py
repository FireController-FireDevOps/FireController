import json
import os
import subprocess
import sys
import tempfile
import time
import unittest
from pathlib import Path

TOOL = Path(__file__).with_name("machine_lock.py")


class MachineLockTest(unittest.TestCase):
    def setUp(self):
        self.dir = tempfile.TemporaryDirectory()
        self.env = {k: v for k, v in os.environ.items() if not k.startswith("FIRECONTROLLER_MACHINE_LOCK") and k != "CI"}
        self.env["FIRECONTROLLER_MACHINE_LOCK_PATH"] = str(Path(self.dir.name) / "heavy.lock")

    def tearDown(self):
        self.dir.cleanup()

    def run_tool(self, *args, **kw):
        return subprocess.Popen([sys.executable, str(TOOL), *args], env=self.env, stdout=subprocess.PIPE, stderr=subprocess.PIPE, text=True, **kw)

    def test_second_run_waits_and_names_the_holder(self):
        marker = Path(self.dir.name) / "order"
        first = self.run_tool("run", "--", "sh", "-c", f"echo first >> {marker}; sleep 1.5; echo first-done >> {marker}")
        time.sleep(0.5)
        second = self.run_tool("run", "--", "sh", "-c", f"echo second >> {marker}")
        _, err = second.communicate(timeout=30)
        first.communicate(timeout=30)
        self.assertEqual(second.returncode, 0)
        self.assertIn("machine lock busy, waiting: pid", err)
        self.assertIn("sh -c echo first", err)
        self.assertEqual(marker.read_text().split(), ["first", "first-done", "second"])

    def test_nested_run_reuses_the_held_lock(self):
        inner = f"{sys.executable} {TOOL} run -- true"
        proc = self.run_tool("run", "--", "sh", "-c", inner)
        _, err = proc.communicate(timeout=10)
        self.assertEqual(proc.returncode, 0)
        self.assertNotIn("busy", err)

    def test_nested_relative_paths_use_actual_lock_files(self):
        if not sys.platform.startswith("linux"):
            self.skipTest("develop lock ancestry uses /proc")
        parent = Path(self.dir.name).resolve()
        original, other = parent / "original", parent / "other"
        original.mkdir()
        other.mkdir()
        nested = (
            "import json, os, subprocess, sys; from pathlib import Path; "
            "tool, other = sys.argv[1:]; "
            "read = 'from pathlib import Path; import sys; print(Path(sys.argv[1]).read_text().strip())'; "
            "env = dict(os.environ, FIRECONTROLLER_MACHINE_LOCK_PATH='heavy.lock'); "
            "subprocess.run([sys.executable, tool, 'run', '--', sys.executable, '-c', read, 'heavy.json'], "
            "cwd=other, env=env, check=True, timeout=10); "
            "env['FIRECONTROLLER_MACHINE_LOCK_PATH']='../original/heavy.lock'; "
            "subprocess.run([sys.executable, tool, 'run', '--', sys.executable, '-c', read, '../original/heavy.json'], "
            "cwd=other, env=env, check=True, timeout=10)"
        )
        self.env["FIRECONTROLLER_MACHINE_LOCK_PATH"] = "heavy.lock"
        outer = self.run_tool("run", "--", sys.executable, "-c", nested, str(TOOL.resolve()), str(other), cwd=original)
        out, err = outer.communicate(timeout=25)
        self.assertEqual(outer.returncode, 0, err)
        distinct, same = map(json.loads, out.splitlines())
        self.assertEqual(distinct["cwd"], str(other))
        self.assertNotEqual(distinct["pid"], outer.pid)
        self.assertEqual(same["cwd"], str(original))
        self.assertEqual(same["pid"], outer.pid)

    def test_status_and_exit_code(self):
        proc = self.run_tool("run", "--", "sh", "-c", "exit 3")
        proc.communicate(timeout=10)
        self.assertEqual(proc.returncode, 3)
        status = self.run_tool("status")
        out, _ = status.communicate(timeout=10)
        self.assertEqual(out.strip(), "free")


if __name__ == "__main__":
    unittest.main()
