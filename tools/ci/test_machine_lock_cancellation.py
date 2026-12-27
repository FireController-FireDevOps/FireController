import os
import signal
import subprocess
import sys
import tempfile
import time
from types import SimpleNamespace
from unittest.mock import Mock, patch
import unittest
from pathlib import Path

import machine_lock

TOOL = Path(__file__).with_name("machine_lock.py")


class MachineLockCancellationTest(unittest.TestCase):
    def test_macos_watcher_observes_exit_without_waitpid(self):
        event = object()
        queue = Mock()
        queue.__enter__ = Mock(return_value=queue)
        queue.__exit__ = Mock(return_value=False)
        selectors_api = SimpleNamespace(
            kqueue=lambda: queue, kevent=Mock(return_value=event),
            KQ_FILTER_PROC=1, KQ_EV_ADD=2, KQ_EV_ONESHOT=4, KQ_NOTE_EXIT=8,
        )
        for registration in ([], ProcessLookupError()):
            with self.subTest(registration=registration):
                queue.control.reset_mock()
                queue.control.side_effect = [registration, [], [event]]
                with patch.object(machine_lock.os, "waitid", None, create=True), patch.object(machine_lock, "select", selectors_api):
                    with machine_lock._child_completion(42) as ended:
                        if not isinstance(registration, ProcessLookupError):
                            self.assertFalse(ended())
                        self.assertTrue(ended())
                selectors_api.kevent.assert_called_with(42, filter=1, flags=6, fflags=8)
                queue.control.assert_any_call([event], 0, 0)

    def test_cancelled_workload_observes_lock_before_it_exits(self):
        self.check_cancel(signal.SIGTERM)

    @unittest.skipUnless(hasattr(signal, "SIGHUP"), "requires hangup signals")
    def test_hangup_holds_lock_until_workload_stops(self):
        self.check_cancel(signal.SIGHUP)

    def check_cancel(self, signum):
        with tempfile.TemporaryDirectory() as tmp:
            env = {k: v for k, v in os.environ.items() if not k.startswith("FIRECONTROLLER_MACHINE_LOCK") and k not in ("CI", "HEAVY_JOB_RUNNER")}
            env["FIRECONTROLLER_MACHINE_LOCK_PATH"] = str(Path(tmp) / "heavy.lock")
            cmd = [sys.executable, str(TOOL)]
            if signum == getattr(signal, "SIGHUP", None):
                # A test runner started under nohup inherits SIG_IGN. Model an
                # ordinary shell here without changing the test runner itself.
                cmd = [sys.executable, "-c",
                       "import os, signal, sys; signal.signal(signal.SIGHUP, signal.SIG_DFL); os.execv(sys.executable, sys.argv[1:])",
                       *cmd]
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
signal.signal(signal.SIGHUP, stop)
with open(sys.argv[1], "w"):
    pass
os.read(0, 1)  # Fixture exits on driver EOF even if cancellation regresses.
"""
            ready_path = Path(tmp) / "ready"
            # Use files rather than captured pipes: even a broken wrapper
            # cannot leave our teardown waiting for descendant pipe EOF.
            with tempfile.TemporaryFile(mode="w+") as out, tempfile.TemporaryFile(mode="w+") as err:
                wrapper = subprocess.Popen(
                    [*cmd, "run", "--", sys.executable, "-c", workload, str(ready_path)],
                    env=env, stdin=subprocess.PIPE, stdout=out, stderr=err, text=True,
                )
                try:
                    deadline = time.monotonic() + 10
                    while not ready_path.exists() and wrapper.poll() is None and time.monotonic() < deadline:
                        time.sleep(0.01)
                    self.assertTrue(ready_path.exists(), "workload did not start")
                    wrapper.send_signal(signum)
                    wrapper.wait(timeout=10)
                    err.seek(0)
                    self.assertEqual(wrapper.returncode, 128 + signum, err.read())
                    out.seek(0)
                    self.assertEqual(out.read().strip(), "held during cancellation")
                finally:
                    # Closing the sole writer releases the owned fixture
                    # without trusting a PID read from its output.
                    wrapper.stdin.close()
                    if wrapper.poll() is None:
                        wrapper.kill()
                        wrapper.wait(timeout=3)
            status = subprocess.run([*cmd, "status"], env=env, capture_output=True, text=True, check=True, timeout=10)
            self.assertEqual(status.stdout.strip(), "free")
