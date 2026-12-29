"""Synthetic cross-process recovery writer regressions (no actual providers)."""
import fcntl
import os
import signal
import subprocess
import sys
import time
import unittest

from pathlib import Path

import test_backup_key


# Run the unchanged manual entry point in an isolated child. Observe actual
# flock contention before allowing the batch to release its lock.
OBSERVE_MANUAL_LOCK = """
import fcntl
import runpy
import sys
from pathlib import Path

marker = Path(sys.argv.pop(1))
sys.argv = sys.argv[1:]
flock = fcntl.flock

def observe(fd, operation):
    if operation == fcntl.LOCK_EX:
        try:
            flock(fd, operation | fcntl.LOCK_NB)
        except BlockingIOError:
            marker.touch()
            return flock(fd, operation)
        return
    return flock(fd, operation)

fcntl.flock = observe
runpy.run_path(sys.argv[0], run_name="__main__")
"""


class BackupKeyLock(unittest.TestCase):
    def setUp(self):
        f = self.fixture = test_backup_key.BackupKey()
        f.setUp()
        self.addCleanup(f.doCleanups)
        self.children = []
        self.orphan = None
        self.addCleanup(self.stop_children)
        self.config = f.root / "offsite.json"
        self.history = f.cloud / "place" / "how-to-restore"
        # If the helper is hard-killed its private temporary files are confined to
        # this synthetic fixture, never to an operator's actual private directory.
        self.tmp = f.root / "private-temp"
        self.tmp.mkdir()
        self.env = dict(os.environ, TMPDIR=str(self.tmp))
        rclone = f.root / "rclone"
        script = rclone.read_text().replace("import json, pathlib, shutil, sys",
                                            "import json, pathlib, shutil, sys, time")
        script = script.replace(
            'elif command == "cat": sys.stdout.buffer.write(at(args[0]).read_bytes())',
            '''elif command == "cat":
    body = at(args[0]).read_bytes()
    snapshot = pathlib.Path(sys.argv[2]).read_text()
    if args[0].endswith("/backup-key.conf") and b"first-key" in body:
        label = "second" if "second-key" in snapshot else "third" if "third-key" in snapshot else ""
        if label and (root.parent / "gate-read").exists():
            (root.parent / (label + "-read")).touch()
            while not (root.parent / (label + "-release")).exists(): time.sleep(0.01)
    sys.stdout.buffer.write(body)''')
        script = script.replace(
            'elif command == "copyto": at(args[1]).parent.mkdir(exist_ok=True); shutil.copyfile(args[0], at(args[1]))',
            '''elif command == "copyto":
    at(args[1]).parent.mkdir(exist_ok=True)
    if args[1].endswith("/backup-key.conf") and (root.parent / "gate-copy").exists() and b"second-key" in pathlib.Path(args[0]).read_bytes():
        (root.parent / "copy-started").touch()
        while not (root.parent / "copy-release").exists(): time.sleep(0.01)
        shutil.copyfile(args[0], at(args[1]))
        (root.parent / "copy-done").touch()
    else:
        shutil.copyfile(args[0], at(args[1]))''')
        rclone.write_text(script)

    def start(self, *, only=False, observe_lock=False):
        f = self.fixture
        args = [sys.executable, "-I", str(test_backup_key.TOOL), "--batch", str(f.batch),
                "--root", str(f.host), "--kubectl", str(f.kubectl)]
        if only:
            args.extend(("--only", str(self.config)))
        if observe_lock:
            args[2:2] = ["-c", OBSERVE_MANUAL_LOCK, str(f.root / "manual-lock-blocked")]
        p = subprocess.Popen(args, env=self.env, stdout=subprocess.PIPE, stderr=subprocess.PIPE,
                             text=True, start_new_session=True)
        self.children.append(p)
        return p

    def stop_children(self):
        for label in ("second-release", "third-release", "copy-release"):
            (self.fixture.root / label).touch()
        for p in self.children:
            if p.poll() is None or (p is self.orphan and not (self.fixture.root / "copy-done").exists()):
                try:
                    os.killpg(p.pid, signal.SIGKILL)
                except ProcessLookupError:
                    pass
            p.communicate(timeout=5)

    def wait_marker(self, name):
        deadline = time.monotonic() + 8
        while not (self.fixture.root / name).exists():
            self.assertLess(time.monotonic(), deadline, f"child never reached {name}")
            time.sleep(0.01)

    def finish(self, p, expected=0):
        out, err = p.communicate(timeout=10)
        self.assertEqual(p.returncode, expected, err)
        for secret in ("first-key", "second-key", "third-key", "secret-token"):
            self.assertNotIn(secret, out + err)
        return out + err

    def lock_busy(self):
        fd = os.open(self.fixture.result.parent, os.O_RDONLY | os.O_DIRECTORY)
        try:
            try:
                fcntl.flock(fd, fcntl.LOCK_EX | fcntl.LOCK_NB)
            except BlockingIOError:
                return True
            return False
        finally:
            os.close(fd)

    def assert_history(self, first):
        retained = [p.read_bytes() for p in self.history.glob("backup-key-until-*.conf")]
        self.assertIn(first, retained)
        self.assertTrue(any(b"second-key" in body for body in retained),
                        "intermediate key was not retained")
        self.assertIn(b"third-key", (self.history / "backup-key.conf").read_bytes())

    def test_batch_and_manual_only_retain_the_intermediate_key(self):
        f = self.fixture
        self.finish(self.start())
        first = (self.history / "backup-key.conf").read_bytes()
        (f.root / "gate-read").touch()
        f.key("second-key")
        batch = self.start()
        self.wait_marker("second-read")
        f.key("third-key")
        manual = self.start(only=True, observe_lock=True)
        # On the old implementation, force both writers to read A before
        # either can replace it. The corrected invocation owns the actual inode
        # lock at the first read, so the second cannot reach its remote read.
        locked = self.lock_busy()
        if not locked:
            self.wait_marker("third-read")
        else:
            self.wait_marker("manual-lock-blocked")
            self.assertIsNone(manual.poll())
            self.assertFalse((f.root / "third-read").exists())
        (f.root / "second-release").touch()
        self.finish(batch)
        batch_report = f.result.read_bytes()
        (f.root / "third-release").touch()
        self.finish(manual)
        self.assertEqual(f.result.read_bytes(), batch_report)
        self.assert_history(first)

    def test_lock_survives_killing_parent_while_copy_child_is_running(self):
        f = self.fixture
        self.finish(self.start())
        first = (self.history / "backup-key.conf").read_bytes()
        (f.root / "gate-copy").touch()
        f.key("second-key")
        batch = self.start()
        self.wait_marker("copy-started")
        self.orphan = batch
        batch.kill()  # only the helper; its fake rclone is still in the gated copy
        batch.wait(timeout=5)
        self.assertTrue(self.lock_busy(), "running copy child lost the writer lock")
        f.key("third-key")
        manual = self.start(only=True)
        (f.root / "copy-release").touch()
        self.wait_marker("copy-done")
        self.finish(manual)
        self.assert_history(first)

    def test_manual_only_requires_the_shared_health_directory(self):
        f = self.fixture
        f.result.parent.rmdir()
        result = self.finish(self.start(only=True), expected=1)
        self.assertIn("recovery writer lock", result)
        self.assertFalse((f.root / "calls").exists())
        self.assertFalse(f.result.parent.exists())


if __name__ == "__main__":
    unittest.main()
