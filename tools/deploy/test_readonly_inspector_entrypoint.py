"""Process-level proof that the manual inspector cannot launch or apply by CLI."""
import hashlib
import inspect
import json
import os
from pathlib import Path
import stat
import subprocess
import sys
import tempfile
import time
import unittest

import artifact_operation as operation


def write_capable_open(flags):
    access = flags & (os.O_WRONLY | os.O_RDWR)
    anonymous = getattr(os, "O_TMPFILE", 0)
    return (access != os.O_RDONLY or bool(flags & (os.O_CREAT | os.O_TRUNC | os.O_APPEND))
            or bool(anonymous and flags & anonymous == anonymous))


def filesystem_entry_mutation_event(event):
    # CPython uses os.remove for unlink and os.rename for replace.
    return event in ("os.mkdir", "os.rmdir", "os.link", "os.symlink", "os.remove", "os.rename")


def snapshot(root):
    state = {}
    for path in root.iterdir():
        info = path.lstat()
        state[path.name] = (info.st_dev, info.st_ino, stat.S_IMODE(info.st_mode), info.st_ctime_ns, path.read_bytes())
    return state


class ReadOnlyEntrypointTests(unittest.TestCase):
    def test_inspection_open_guard_classifies_mocked_audit_flags(self):
        directory = getattr(os, "O_DIRECTORY", 0)
        self.assertFalse(write_capable_open(os.O_RDONLY | directory))
        for flags in (os.O_WRONLY, os.O_RDWR, os.O_RDONLY | os.O_CREAT,
                      os.O_RDONLY | os.O_TRUNC, os.O_WRONLY | os.O_APPEND):
            with self.subTest(flags=flags):
                self.assertTrue(write_capable_open(flags))

    def test_inspection_entry_guard_classifies_mocked_audit_events(self):
        for event in ("os.mkdir", "os.rmdir", "os.link", "os.symlink", "os.remove", "os.rename"):
            with self.subTest(event=event):
                self.assertTrue(filesystem_entry_mutation_event(event))
        for event in ("os.listdir", "os.scandir", "open"):
            with self.subTest(event=event):
                self.assertFalse(filesystem_entry_mutation_event(event))

    def test_apply_and_retained_result_flags_cannot_modify_any_fixture(self):
        entry = Path(__file__).with_name("artifact_schedule.py")
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp).resolve()
            config, lease = root / "private.json", root / "lease"
            lease.touch(mode=0o600)
            manifest = root / "enrollment.json"
            for name in ("old", "safe"):
                (root / name).write_bytes(b"fixture")
            manifest.write_text(json.dumps({"version": 1, "workflow_receipt": "terminal.json",
                "artifacts": [{"path": "old", "recovery_path": "safe", "revision": "c" * 40,
                               "kind": "build", "terminal": True, "expires_at": 1,
                               "sha256": hashlib.sha256(b"fixture").hexdigest()}]}))
            operation.execute(root, lease, [sys.executable, "-B", "-c", "pass"], manifest)
            settings = {
                "root": str(root),
                "manifest": str(manifest),
                "current_revision": "a" * 40,
                "verified_rollback_revision": "b" * 40,
                "valid_until": time.time() + 60,
                "apply": False,
            }
            config.write_text(json.dumps(settings))
            config.chmod(0o600)
            # Process-level entrypoint, with only ambient /proc discovery
            # isolated; actual lock, receipt and eligibility remain real.
            launcher = f"""
import os
import runpy
import sys
import time

{inspect.getsource(write_capable_open)}
{inspect.getsource(filesystem_entry_mutation_event)}
def defend(event, _args):
    # Block every write-capable open in this read-only child, including
    # relative openat paths whose directory fd is absent from the audit event.
    if event == 'open' and write_capable_open(_args[2]):
        os.write(2, b'unexpected inspector write open')
        os._exit(92)
    if filesystem_entry_mutation_event(event):
        os.write(2, b'unexpected inspector filesystem entry mutation')
        os._exit(93)
    if event in ('subprocess.Popen', 'os.exec', 'os.system', 'os.posix_spawn',
                 'os.fork', 'os.forkpty', 'os.spawn'):
        os.write(2, b'unexpected inspector child launch')
        os._exit(91)  # A target cannot catch this and preserve its expected exit.

sys.addaudithook(defend)
sys.path.insert(0, {str(entry.parent)!r})
import artifact_retention
artifact_retention.active_paths = lambda root: []
time.time = lambda: {settings["valid_until"] - 1!r}
if os.environ.get("FC_TEST_INSPECTION_EXPIRES") == "1":
    collect = artifact_retention.collect_locked

    def collect_then_expire(custody, lock):
        result = collect(custody, lock)
        time.time = lambda: {settings["valid_until"]!r}
        return result

    artifact_retention.collect_locked = collect_then_expire
runpy.run_path({str(entry)!r}, run_name="__main__")
"""
            opts = ["--config", str(config), "--lock-file", str(lease)]
            isolated = [sys.executable, "-B", "-c", launcher] + opts

            def run(expected_code, *extra, expires=False):
                env = os.environ | {"FC_TEST_INSPECTION_EXPIRES": "1" if expires else "0"}
                result = subprocess.run([*isolated, *extra], capture_output=True, text=True, timeout=5, env=env)
                self.assertNotIn("unexpected inspector child launch", result.stderr)
                self.assertNotIn("unexpected inspector write open", result.stderr)
                self.assertNotIn("unexpected inspector filesystem entry mutation", result.stderr)
                self.assertEqual(result.returncode, expected_code, result.stderr)
                return result

            before_dry = snapshot(root)
            dry = run(0)
            self.assertEqual(json.loads(dry.stdout)["dispositions"], {"eligible": 1})
            self.assertEqual(snapshot(root), before_dry)
            expired = run(1, expires=True)
            self.assertEqual(json.loads(expired.stdout)["state"], "refused")
            self.assertEqual(snapshot(root), before_dry)
            config.write_text(json.dumps(settings | {"apply": True}))
            before = snapshot(root)
            outcome = run(1)
            self.assertEqual(json.loads(outcome.stdout)["state"], "refused")
            self.assertNotIn(os.fspath(root), outcome.stdout + outcome.stderr)
            self.assertEqual(snapshot(root), before)
            config.write_text(json.dumps(settings))
            before = snapshot(root)
            for flag in ("--results", "--apply"):
                extra = [flag, str(root / "should-not-exist")] if flag == "--results" else [flag]
                self.assertEqual(json.loads(run(1, *extra).stdout)["state"], "refused")
                self.assertEqual(snapshot(root), before)
