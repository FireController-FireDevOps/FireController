import contextlib
import io
import json
import subprocess
import tempfile
import unittest
from pathlib import Path
from unittest.mock import patch

import machine_lock


class MachineLockIdentityTests(unittest.TestCase):
    def test_darwin_uses_system_parent_lookup_for_nested_reuse(self):
        path = Path("/locks/heavy-work.lock")
        tree = {401: 310, 310: 220, 220: 1}

        def ps(args, **kwargs):
            pid = int(args[-1])
            self.assertEqual(args, ["/bin/ps", "-o", "ppid=", "-p", str(pid)])
            self.assertTrue(kwargs["check"])
            self.assertGreater(kwargs["timeout"], 0)
            return subprocess.CompletedProcess(args, 0, stdout=f"  {tree[pid]}\n")

        with (
            patch.object(machine_lock.sys, "platform", "darwin"),
            patch.object(machine_lock.os, "getpid", return_value=401),
            patch.object(machine_lock.subprocess, "run", side_effect=ps),
            patch.dict(machine_lock.os.environ, {machine_lock.ENV_HOLDER: f"220:{path}"}),
        ):
            self.assertTrue(machine_lock._inherited(path))
            self.assertFalse(machine_lock._inherited(path.with_name("different.lock")))

    def test_json_lock_name_keeps_metadata_beside_the_lock(self):
        with tempfile.TemporaryDirectory() as directory:
            path = Path(directory) / "heavy-work.json"
            path.touch()
            original = path.stat()
            metadata = path.with_name("heavy-work.json.json")
            with patch.dict(machine_lock.os.environ, {
                machine_lock.ENV_PATH: str(path),
                machine_lock.ENV_SWITCH: "",
                machine_lock.ENV_HOLDER: "",
                "CI": "",
                machine_lock.ENV_RUNNER: "",
            }):
                with machine_lock.held("test identity"):
                    self.assertEqual(path.stat().st_ino, original.st_ino)
                    self.assertEqual(json.loads(metadata.read_text())["command"], "test identity")
                    status = io.StringIO()
                    with contextlib.redirect_stdout(status):
                        self.assertEqual(machine_lock.main(["status"]), 0)
                    self.assertIn("test identity", status.getvalue())
                self.assertFalse(metadata.exists())
                self.assertEqual(path.stat().st_ino, original.st_ino)


if __name__ == "__main__":
    unittest.main()
