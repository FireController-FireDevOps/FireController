import fcntl
import hashlib
import json
import os
from pathlib import Path
import sys
import signal
import stat
from unittest.mock import patch
import subprocess
import time
import tempfile
import unittest

import artifact_operation as operation
from artifact_retention import Refuse


class OperationTests(unittest.TestCase):
    def setUp(self):
        self.tmp = tempfile.TemporaryDirectory()
        self.addCleanup(self.tmp.cleanup)
        self.root = Path(self.tmp.name)
        self.lock = self.root / "lease"
        self.lock.touch(mode=0o600)
        self.manifest = self.root / "manifest.json"
        self.manifest.write_text(json.dumps({"version": 1, "workflow_receipt": "terminal.json", "artifacts": []}))

    def execute(self, code="pass", **kwargs):
        return operation.execute(self.root, self.lock, [sys.executable, "-c", code],
                                 kwargs.pop("manifest", self.manifest), **kwargs)

    def test_terminal_receipt_binds_manifest_and_lock(self):
        result = self.execute()
        self.assertEqual(result["state"], "terminal")
        self.assertEqual(result["manifest_sha256"], hashlib.sha256(self.manifest.read_bytes()).hexdigest())
        self.assertEqual(result["lock_identity"], [self.lock.stat().st_dev, self.lock.stat().st_ino])
        with self.assertRaises(Refuse):
            self.execute()

    def test_terminal_syncs_receipt_then_directory_before_return(self):
        events = []
        fsync = os.fsync
        directory = self.root.stat()
        receipt = self.root / "terminal.json"

        def track(fd):
            info = os.fstat(fd)
            fsync(fd)
            if stat.S_ISREG(info.st_mode):
                events.append(("file", (info.st_dev, info.st_ino), receipt.exists()))
            elif os.path.samestat(info, directory) and receipt.exists():
                events.append(("directory", (info.st_dev, info.st_ino), json.loads(receipt.read_text())))

        with patch.object(operation.os, "fsync", side_effect=track):
            result = self.execute()
        self.assertEqual(result["state"], "terminal")
        verified = receipt.stat()
        self.assertEqual(events, [
            ("file", (verified.st_dev, verified.st_ino), False),
            ("directory", (directory.st_dev, directory.st_ino), result),
        ])

    def test_failure_never_issues_receipt(self):
        with self.assertRaises(Refuse):
            self.execute("raise SystemExit(1)")
        self.assertFalse((self.root / "terminal.json").exists())

    def test_producer_cannot_run_during_consumer_lease(self):
        with self.lock.open() as lock:
            fcntl.flock(lock, fcntl.LOCK_SH | fcntl.LOCK_NB)
            with self.assertRaises(BlockingIOError):
                self.execute()

    def test_child_output_is_separate_from_wrapper_json(self):
        result = subprocess.run(
            [sys.executable, operation.__file__, "--root", str(self.root),
             "--lock-file", str(self.lock), "--consumer", "--", sys.executable, "-c",
             "import os; os.fstat(int(os.environ['FC_ARTIFACT_LEASE_FD'])); print('fixture detail')"],
            capture_output=True, text=True, timeout=5)
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertEqual(json.loads(result.stdout), {"state": "consumer_finished"})
        self.assertIn("fixture detail", result.stderr)

    def test_consumer_does_not_issue_receipt(self):
        self.assertEqual(self.execute(manifest=None, consumer=True)["state"], "consumer_finished")
        self.assertFalse((self.root / "terminal.json").exists())

    def test_manifest_mutation_refused(self):
        with self.assertRaises(Refuse):
            self.execute("from pathlib import Path; Path('manifest.json').write_text('{}')")
        self.assertFalse((self.root / "terminal.json").exists())

    def test_equivalent_manifest_bytes_are_not_interchangeable(self):
        before = self.manifest.read_bytes()
        with self.assertRaisesRegex(Refuse, "enrollment changed during operation"):
            self.execute("from pathlib import Path; p=Path('manifest.json'); p.write_bytes(p.read_bytes()+b' ')")
        self.assertNotEqual(self.manifest.read_bytes(), before)
        self.assertEqual(json.loads(self.manifest.read_bytes()), json.loads(before))
        self.assertFalse((self.root / "terminal.json").exists())

    def test_non_file_manifest_refused_before_launch(self):
        from unittest.mock import patch
        with patch.object(operation.subprocess, "Popen") as launch, self.assertRaises(Refuse):
            self.execute(manifest=self.root)
        launch.assert_not_called()

    def test_non_file_manifest_at_completion_never_issues_receipt(self):
        with self.assertRaises(Refuse):
            self.execute("from pathlib import Path; p=Path('manifest.json'); p.unlink(); p.mkdir()")
        self.assertFalse((self.root / "terminal.json").exists())

    def test_symlink_receipt_refused(self):
        (self.root / "terminal.json").symlink_to(self.root / "absent")
        with self.assertRaises(Refuse):
            self.execute()

    def test_child_keeps_lease_when_wrapper_is_killed(self):
        group = self.root / "fixture-group"
        # Record the fresh session at launch, before waiting on child readiness.
        launcher = """
import runpy, subprocess, sys
from pathlib import Path
source, marker = map(Path, sys.argv[1:3])
sys.path.insert(0, str(source.parent))
sys.argv = [str(source), *sys.argv[3:]]
real = subprocess.Popen
def track(*args, **kwargs):
    if not kwargs.get("start_new_session"):
        raise AssertionError("fixture requires a dedicated worker session")
    child = real(*args, **kwargs)
    pending = marker.with_suffix(".tmp")
    pending.write_text(str(child.pid))
    pending.replace(marker)
    return child
subprocess.Popen = track
runpy.run_path(str(source), run_name="__main__")
"""
        command = [sys.executable, "-c", launcher, operation.__file__, str(group),
                   "--root", str(self.root), "--lock-file", str(self.lock),
                   "--manifest", str(self.manifest), "--", sys.executable, "-c",
                   "import time; from pathlib import Path; Path('ready').touch(); time.sleep(20)"]
        wrapper = subprocess.Popen(command, stdout=subprocess.DEVNULL,
                                   stderr=subprocess.DEVNULL, start_new_session=True)
        try:
            for _ in range(100):
                if group.exists() and (self.root / "ready").exists():
                    break
                time.sleep(.02)
            self.assertTrue(group.exists() and (self.root / "ready").exists())
            wrapper.kill()
            wrapper.wait(timeout=3)
            with self.lock.open() as lock:
                with self.assertRaises(BlockingIOError):
                    fcntl.flock(lock, fcntl.LOCK_EX | fcntl.LOCK_NB)
            self.assertFalse((self.root / "terminal.json").exists())
        finally:
            if wrapper.poll() is None:
                wrapper.kill()
                wrapper.wait(timeout=3)
            if group.exists():
                try:
                    os.killpg(int(group.read_text()), signal.SIGKILL)
                except ProcessLookupError:
                    pass
                deadline = time.monotonic() + 3
                while True:
                    with self.lock.open() as lock:
                        try:
                            fcntl.flock(lock, fcntl.LOCK_EX | fcntl.LOCK_NB)
                            break
                        except BlockingIOError:
                            if time.monotonic() >= deadline:
                                self.fail("fixture worker retained the lease after teardown")
                    time.sleep(.01)


if __name__ == "__main__":
    unittest.main()
