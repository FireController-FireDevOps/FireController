import json
import os
import subprocess
import sys
import tempfile
import unittest
from pathlib import Path
from unittest.mock import patch

import machine_lock


class MachineLockPathTest(unittest.TestCase):
    def test_nested_working_directory_uses_the_actual_lock_path(self):
        tool = Path(machine_lock.__file__).resolve()
        child = (
            "import json, os, sys; from pathlib import Path; "
            "print(json.dumps([os.environ[sys.argv[1]], "
            "json.loads(Path(sys.argv[2]).read_text())['pid']]))"
        )

        with tempfile.TemporaryDirectory() as directory, patch.dict(os.environ, {
            machine_lock.ENV_PATH: "heavy.lock",
            machine_lock.ENV_SWITCH: "",
            machine_lock.ENV_HOLDER: "",
            "CI": "",
            machine_lock.ENV_RUNNER: "",
        }):
            root = Path(directory).resolve()
            original, other = root / "original", root / "other"
            original.mkdir()
            other.mkdir()
            previous = Path.cwd()
            try:
                os.chdir(original)
                with machine_lock.held("outer"):
                    marker = f"{os.getpid()}:{original / 'heavy.lock'}"
                    self.assertEqual(os.environ[machine_lock.ENV_HOLDER], marker)
                    for configured, expected in (
                        ("../original/heavy.lock", original), ("heavy.lock", other),
                    ):
                        with self.subTest(configured=configured):
                            env = dict(os.environ, **{machine_lock.ENV_PATH: configured})
                            metadata = expected / "heavy.lock.json"
                            result = subprocess.run(
                                [sys.executable, str(tool), "run", "--", sys.executable,
                                 "-c", child, machine_lock.ENV_HOLDER, str(metadata)],
                                cwd=other, env=env, capture_output=True, text=True, timeout=10,
                            )
                            self.assertEqual(result.returncode, 0, result.stderr)
                            holder, pid = json.loads(result.stdout)
                            self.assertEqual(holder, f"{pid}:{expected / 'heavy.lock'}")
                            if expected == original:
                                self.assertEqual(pid, os.getpid())
                            else:
                                self.assertNotEqual(pid, os.getpid())
                                self.assertFalse(metadata.exists())
                    self.assertTrue((original / "heavy.lock.json").exists())
            finally:
                os.chdir(previous)


if __name__ == "__main__":
    unittest.main()
