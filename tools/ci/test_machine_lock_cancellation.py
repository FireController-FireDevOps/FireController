import os
import selectors
import signal
import subprocess
import sys
import tempfile
import unittest
from pathlib import Path

TOOL = Path(__file__).with_name("machine_lock.py")


class MachineLockCancellationTest(unittest.TestCase):
    def test_cancelled_workload_observes_lock_before_it_exits(self):
        with tempfile.TemporaryDirectory() as tmp:
            env = {k: v for k, v in os.environ.items() if not k.startswith("FIRECONTROLLER_MACHINE_LOCK") and k != "CI"}
            env["FIRECONTROLLER_MACHINE_LOCK_PATH"] = str(Path(tmp) / "heavy.lock")
            cmd = [sys.executable, str(TOOL)]
            workload = """
import fcntl
import os
import signal
import sys

def stop(_signal, _frame):
    with open(os.environ["FIRECONTROLLER_MACHINE_LOCK_PATH"], "a+") as lock:
        try:
            fcntl.flock(lock, fcntl.LOCK_EX | fcntl.LOCK_NB)
        except BlockingIOError:
            print("held during cancellation", flush=True)
    sys.exit(0)

signal.signal(signal.SIGTERM, stop)
print("ready", flush=True)
signal.pause()
"""
            with subprocess.Popen(
                [*cmd, "run", "--", sys.executable, "-c", workload],
                env=env, stdout=subprocess.PIPE, stderr=subprocess.PIPE, text=True,
            ) as wrapper:
                try:
                    with selectors.DefaultSelector() as ready:
                        ready.register(wrapper.stdout, selectors.EVENT_READ)
                        self.assertTrue(ready.select(timeout=10), "workload did not start")
                    self.assertEqual(wrapper.stdout.readline().strip(), "ready")
                    wrapper.terminate()
                    out, err = wrapper.communicate(timeout=10)
                    self.assertEqual(wrapper.returncode, 128 + signal.SIGTERM, err)
                    self.assertEqual(out.strip(), "held during cancellation")
                finally:
                    if wrapper.poll() is None:
                        wrapper.terminate()
                        wrapper.communicate(timeout=10)
            status = subprocess.run([*cmd, "status"], env=env, capture_output=True, text=True, check=True, timeout=10)
            self.assertEqual(status.stdout.strip(), "free")
