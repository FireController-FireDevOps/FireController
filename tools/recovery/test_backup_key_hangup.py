"""Synthetic SIGHUP and SIGINT cleanup, inherited ignore and signal restoration."""
import json
import os
import signal
import subprocess
import sys
import time
import unittest
from pathlib import Path
from unittest.mock import patch

import backup_key
import test_backup_key


@unittest.skipUnless(hasattr(signal, "SIGHUP"), "requires POSIX SIGHUP")
class BackupKeyHangup(unittest.TestCase):
    def setUp(self):
        f = self.fixture = test_backup_key.BackupKey()
        f.setUp()
        self.addCleanup(f.doCleanups)
        self.scratch = f.root / "scratch"
        self.scratch.mkdir()
        self.ready = f.root / "ready"
        self.release = f.root / "release"
        fake = f.root / "rclone"
        source = fake.read_text()
        source = source.replace("import json, pathlib, shutil, sys", "import json, pathlib, shutil, sys, time")
        source = source.replace(
            'elif command == "copyto": at(args[1]).parent.mkdir(exist_ok=True); shutil.copyfile(args[0], at(args[1]))',
            '''elif command == "copyto":
    ready = root.parent / "ready"
    if not ready.exists():
        pending = ready.with_suffix(".tmp")
        pending.write_text(sys.argv[2])
        pending.rename(ready)
        while not (root.parent / "release").exists(): time.sleep(.01)
    at(args[1]).parent.mkdir(exist_ok=True)
    shutil.copyfile(args[0], at(args[1]))''')
        self.assertNotEqual(source, fake.read_text())
        fake.write_text(source)

    def process(self, sig, *, only=False, ignore=False):
        f = self.fixture
        command = [sys.executable, "-I", str(test_backup_key.TOOL), "--batch", str(f.batch),
                   "--root", str(f.host), "--kubectl", str(f.kubectl)]
        if only:
            command += ["--only", str(f.root / "offsite.json")]
        # Make both cases independent of how the test runner was launched.
        disposition = "SIG_IGN" if ignore else "SIG_DFL"
        command = [sys.executable, "-I", "-c",
                   f"import os,signal,sys; signal.signal({int(sig)},signal.{disposition}); "
                   "os.execv(sys.argv[1],sys.argv[1:])"] + command
        return subprocess.Popen(command, env={**os.environ, "TMPDIR": str(self.scratch)},
                                stdout=subprocess.PIPE, stderr=subprocess.PIPE, text=True, start_new_session=True)

    def check_signal(self, sig, *, only=False, ignore=False):
        f = self.fixture
        previous = {"version": 1, "observed_at": "2026-01-02T00:00:00Z",
                    "failing_since": "2026-01-01T00:00:00Z", "problem": "previous"}
        if sig == signal.SIGINT:
            previous = {"version": 1, "observed_at": previous["observed_at"]}
        f.result.write_text(json.dumps(previous))
        before = f.result.read_bytes()
        login = f.conf.read_bytes()
        self.ready.unlink(missing_ok=True)
        self.release.unlink(missing_ok=True)
        with self.process(sig, only=only, ignore=ignore) as proc:
            try:
                deadline = time.monotonic() + 10
                while not self.ready.exists():
                    if proc.poll() is not None or time.monotonic() >= deadline:
                        self.fail("synthetic upload did not reach handshake")
                    time.sleep(.01)
                private = Path(self.ready.read_text())
                self.assertEqual(private.read_bytes(), login)
                self.assertTrue((private.parent / "upload").is_file())
                os.killpg(proc.pid, sig)
                if ignore:
                    self.release.touch()
                out, err = proc.communicate(timeout=10)
                self.assertEqual(list(self.scratch.iterdir()), [])
                self.assertEqual(f.conf.read_bytes(), login)
                if only:
                    self.assertEqual(f.result.read_bytes(), before)
                elif ignore:
                    self.assertNotIn("problem", json.loads(f.result.read_text()))
                else:
                    result = json.loads(f.result.read_text())
                    self.assertEqual(result["problem"], "interrupted")
                    self.assertNotEqual(result["observed_at"], previous["observed_at"])
                    self.assertEqual(result["failing_since"], previous.get("failing_since", result["observed_at"]))
                self.assertEqual(proc.returncode, 0 if ignore else 128 + sig)
                for private_value in ("secret-", "first-key", test_backup_key.TOKEN):
                    self.assertNotIn(private_value, out + err)
            finally:
                # The session leader may have exited while an owned child
                # still holds the pipes. Always clean up this process group.
                try:
                    os.killpg(proc.pid, signal.SIGKILL)
                except ProcessLookupError:
                    pass
                proc.communicate(timeout=5)

    def test_hangup_unwinds_and_reports_interruption(self):
        self.check_signal(signal.SIGHUP)

    def test_hangup_only_preserves_batch_report(self):
        self.check_signal(signal.SIGHUP, only=True)

    def test_inherited_ignore_keeps_manual_work_running(self):
        self.check_signal(signal.SIGHUP, ignore=True)

    def test_ctrl_c_during_upload(self):
        for only, ignore in ((False, False), (True, False), (False, True)):
            with self.subTest(only=only, ignore=ignore):
                self.check_signal(signal.SIGINT, only=only, ignore=ignore)

    def test_signal_handlers_are_restored_after_return_and_interrupt(self):
        before = {sig: signal.getsignal(sig) for sig in (signal.SIGTERM, signal.SIGHUP, signal.SIGINT)}
        try:
            def interrupt(_argv):
                self.assertIs(signal.getsignal(signal.SIGTERM), backup_key.terminate)
                self.assertIs(signal.getsignal(signal.SIGHUP), backup_key.terminate)
                backup_key.terminate(signal.SIGHUP, None)
            with patch.object(backup_key, "main", return_value=0):
                self.assertEqual(backup_key.main_with_signals([]), 0)
            self.assertEqual({sig: signal.getsignal(sig) for sig in before}, before)
            signal.signal(signal.SIGHUP, signal.SIG_IGN)
            def ignored(_argv):
                self.assertIs(signal.getsignal(signal.SIGHUP), signal.SIG_IGN)
                return 0
            with patch.object(backup_key, "main", side_effect=ignored):
                self.assertEqual(backup_key.main_with_signals([]), 0)
            self.assertIs(signal.getsignal(signal.SIGHUP), signal.SIG_IGN)
            signal.signal(signal.SIGHUP, signal.SIG_DFL)
            interrupt_baseline = {sig: signal.getsignal(sig) for sig in before}
            with patch.object(backup_key, "main", side_effect=interrupt):
                with self.assertRaises(backup_key.InterruptedRun):
                    backup_key.main_with_signals([])
            self.assertEqual({sig: signal.getsignal(sig) for sig in before}, interrupt_baseline)
        finally:
            for sig, handler in before.items():
                signal.signal(sig, handler)


if __name__ == "__main__":
    unittest.main()
