"""Process-level proof that the manual inspector cannot launch or apply by CLI."""
import hashlib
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


def snapshot(root):
    state = {}
    for path in root.iterdir():
        info = path.lstat()
        state[path.name] = (info.st_dev, info.st_ino, stat.S_IMODE(info.st_mode), path.read_bytes())
    return state


class ReadOnlyEntrypointTests(unittest.TestCase):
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
            launcher = ("import sys; sys.path.insert(0, " + repr(str(entry.parent)) + "); "
                        "import artifact_retention; artifact_retention.active_paths=lambda root: []; "
                        "import artifact_schedule; "
                        "defend=lambda event,args: (_ for _ in ()).throw(AssertionError("
                        "'unexpected inspector child launch')) if event in "
                        "('subprocess.Popen','os.exec','os.system','os.posix_spawn','os.fork','os.spawn') else None; "
                        "sys.addaudithook(defend); artifact_schedule.main()")
            opts = ["--config", str(config), "--lock-file", str(lease)]
            isolated = [sys.executable, "-B", "-c", launcher] + opts
            before_dry = snapshot(root)
            dry = subprocess.run(isolated, capture_output=True, text=True, timeout=5)
            self.assertEqual(dry.returncode, 0, dry.stderr)
            self.assertEqual(json.loads(dry.stdout)["dispositions"], {"eligible": 1})
            self.assertEqual(snapshot(root), before_dry)
            config.write_text(json.dumps(settings | {"apply": True}))
            before = snapshot(root)
            args = [sys.executable, "-B", str(entry), "--config", str(config), "--lock-file", str(lease)]
            outcome = subprocess.run(args, capture_output=True, text=True, timeout=5)
            self.assertEqual(outcome.returncode, 1)
            self.assertEqual(json.loads(outcome.stdout)["state"], "refused")
            self.assertNotIn(os.fspath(root), outcome.stdout + outcome.stderr)
            self.assertEqual(snapshot(root), before)
            for flag in ("--results", "--apply"):
                extra = [flag, str(root / "should-not-exist")] if flag == "--results" else [flag]
                rejected = subprocess.run(args + extra, capture_output=True, text=True, timeout=5)
                self.assertEqual(rejected.returncode, 2)
                self.assertEqual(snapshot(root), before)
