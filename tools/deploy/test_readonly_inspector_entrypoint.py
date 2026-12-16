"""Process-level proof that the manual inspector cannot launch or apply by CLI."""
import json
import os
from pathlib import Path
import subprocess
import sys
import tempfile
import time
import unittest


class ReadOnlyEntrypointTests(unittest.TestCase):
    def test_apply_and_retained_result_flags_cannot_modify_any_fixture(self):
        entry = Path(__file__).with_name("artifact_schedule.py")
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            config, lease = root / "private.json", root / "lease"
            lease.touch(mode=0o600)
            config.write_text(json.dumps({
                "root": str(root),
                "manifest": str(root / "never-read.json"),
                "current_revision": "a" * 40,
                "verified_rollback_revision": "b" * 40,
                "valid_until": time.time() + 60,
                "apply": True,
            }))
            config.chmod(0o600)
            before = {path.name: path.read_bytes() for path in root.iterdir()}
            args = [sys.executable, "-B", str(entry), "--config", str(config), "--lock-file", str(lease)]
            outcome = subprocess.run(args, capture_output=True, text=True, timeout=5)
            self.assertEqual(outcome.returncode, 1)
            self.assertEqual(json.loads(outcome.stdout)["state"], "refused")
            self.assertNotIn(os.fspath(root), outcome.stdout + outcome.stderr)
            for flag in ("--results", "--apply"):
                extra = [flag, str(root / "should-not-exist")] if flag == "--results" else [flag]
                rejected = subprocess.run(args + extra, capture_output=True, text=True, timeout=5)
                self.assertEqual(rejected.returncode, 2)
            self.assertEqual({path.name: path.read_bytes() for path in root.iterdir()}, before)
