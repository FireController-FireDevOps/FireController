import os
import shlex
import shutil
import subprocess
import sys
import tempfile
import unittest
from pathlib import Path

TOOL = Path(__file__).with_name("machine_lock.py").resolve()


@unittest.skipUnless(sys.platform.startswith("linux"), "requires Linux procfs pipe identity")
class MakeJobserverTest(unittest.TestCase):
    def test_recursive_make_retains_pipe_budget_with_or_without_lock(self):
        make = shutil.which("make")
        if make is None or "GNU Make" not in subprocess.check_output([make, "--version"], text=True):
            self.skipTest("requires GNU Make")
        help_text = subprocess.check_output([make, "--help"], text=True)
        style = ["--jobserver-style=pipe"] if "--jobserver-style" in help_text else []
        command = f"{shlex.quote(sys.executable)} {shlex.quote(str(TOOL))}"
        with tempfile.TemporaryDirectory(prefix="jobserver runner ") as directory:
            root = Path(directory)
            (root / "Makefile").write_text(
                "outer:\n"
                f"\t{command} run -- $(MAKE) inner\n"
                "inner: a b\n"
                "a b:\n"
                f"\t{shlex.quote(sys.executable)} pair.py $@\n"
            )
            (root / "pair.py").write_text(
                "import sys, time\n"
                "from pathlib import Path\n"
                "name = sys.argv[1]\n"
                "Path(name).touch()\n"
                'other = Path("b" if name == "a" else "a")\n'
                "deadline = time.monotonic() + 4\n"
                "while not other.exists() and time.monotonic() < deadline:\n"
                "    time.sleep(0.02)\n"
                'assert other.exists(), "recursive make lost parallel scheduling"\n'
            )
            runner = root / "runner"
            runner.write_text('#!/bin/sh\nprintf ran > runner-entered\nexec "$@"\n')
            runner.chmod(0o755)
            for setting, runner_enabled in (("", False), ("off", False), ("", True)):
                with self.subTest(setting=setting, runner_enabled=runner_enabled):
                    for name in ("a", "b", "runner-entered"):
                        (root / name).unlink(missing_ok=True)
                    env = os.environ.copy()
                    for name in ("MAKEFLAGS", "MFLAGS", "MAKELEVEL", "GNUMAKEFLAGS", "CI",
                                 "FIRECONTROLLER_MACHINE_LOCK_HOLDER", "HEAVY_JOB_RUNNER"):
                        env.pop(name, None)
                    env.update(
                        FIRECONTROLLER_MACHINE_LOCK=setting,
                        FIRECONTROLLER_MACHINE_LOCK_PATH=str(root / "heavy-work.lock"),
                    )
                    if runner_enabled:
                        env["HEAVY_JOB_RUNNER"] = shlex.join([str(runner)])
                    result = subprocess.run(
                        [make, *style, "-j2", "outer"], cwd=root, env=env,
                        capture_output=True, text=True, timeout=12,
                    )
                    self.assertEqual(result.returncode, 0, result.stdout + result.stderr)
                    self.assertNotIn("jobserver unavailable", result.stderr)
                    self.assertEqual((root / "runner-entered").exists(), runner_enabled)


if __name__ == "__main__":
    unittest.main()
