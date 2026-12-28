import os
import shutil
import signal
import subprocess
import sys
import time
import unittest
from pathlib import Path

import test_backup_key


class BackupKeySignal(unittest.TestCase):
    @unittest.skipUnless(os.name == "posix", "requires POSIX SIGTERM")
    def test_sigterm_during_upload_removes_private_login_and_key(self):
        fixture = test_backup_key.BackupKey()
        self.addCleanup(fixture.doCleanups)
        fixture.setUp()
        # Stall only once the real keep() has written both private files. A
        # marker carries paths, not credentials, so signalling is not timed to
        # an assumed startup speed.
        rclone = fixture.root / "rclone"
        rclone.write_text("""#!%s
import pathlib, signal, sys
if sys.argv[3] == "lsjson":
    print("[]")
else:
    ready = pathlib.Path(%r)
    pending = ready.with_suffix(".tmp")
    pending.write_text(sys.argv[2])
    pending.rename(ready)
    signal.pause()
""" % (sys.executable, str(fixture.root / "ready")))
        before = fixture.conf.read_bytes()
        ready = fixture.root / "ready"
        scratch = fixture.root / "scratch"
        scratch.mkdir()
        tool = [sys.executable, "-I", str(test_backup_key.TOOL), "--batch", str(fixture.batch),
                "--root", str(fixture.host), "--kubectl", str(fixture.kubectl),
                "--tries", "3", "--pause", "0"]
        # Check a service-style process-group stop and the real GNU timeout
        # wrapper's forwarding path (signal it after the ready handshake).
        wrappers = [("direct", [])]
        if shutil.which("timeout"):
            wrappers.append(("timeout", ["timeout", "--kill-after=30s", "45m"]))
        for name, wrapper in wrappers:
            with self.subTest(name=name):
                ready.unlink(missing_ok=True)
                with subprocess.Popen(wrapper + tool, env={**os.environ, "TMPDIR": str(scratch)},
                                      stdout=subprocess.PIPE, stderr=subprocess.PIPE,
                                      text=True, start_new_session=True) as process:
                    communicated = False
                    try:
                        deadline = time.monotonic() + 10
                        while not ready.exists() or not ready.read_text():
                            if process.poll() is not None or time.monotonic() >= deadline:
                                self.fail("upload did not reach the blocked child")
                            time.sleep(0.01)
                        copied = Path(ready.read_text())
                        self.assertEqual(copied.read_bytes(), before)
                        self.assertIn("first-key", (copied.parent / "upload").read_text())
                        if wrapper:
                            process.terminate()
                        else:
                            os.killpg(process.pid, signal.SIGTERM)
                        out, err = process.communicate(timeout=10)
                        communicated = True
                        self.assertNotEqual(process.returncode, 0)
                        self.assertFalse(copied.parent.exists(), "private login/key directory survived SIGTERM")
                        self.assertEqual(list(scratch.iterdir()), [])
                        self.assertEqual(fixture.conf.read_bytes(), before)
                        self.assertFalse(fixture.result.exists(), "interrupted run reported completion")
                        for secret in ("secret-", "first-key", test_backup_key.TOKEN):
                            self.assertNotIn(secret, out + err)
                    finally:
                        # Scope cleanup to the synthetic subprocess group only.
                        if not communicated:
                            try:
                                os.killpg(process.pid, signal.SIGKILL)
                            except ProcessLookupError:
                                pass
                            process.communicate(timeout=10)
