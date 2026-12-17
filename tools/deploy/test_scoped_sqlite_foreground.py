from pathlib import Path
from types import SimpleNamespace
import subprocess
import sys
import tempfile
import unittest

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
                    def observe(pid, pidfd, work, deadline):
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
