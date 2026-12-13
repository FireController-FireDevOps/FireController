import os
import shutil
import subprocess
import tempfile
import unittest
from pathlib import Path

MAKEFILE = Path(__file__).resolve().parents[2] / "Makefile"


@unittest.skipUnless(shutil.which("make") and os.name == "posix", "requires GNU Make on POSIX")
class MakeCheckTest(unittest.TestCase):
    def setUp(self):
        tmp = tempfile.TemporaryDirectory()
        self.addCleanup(tmp.cleanup)
        self.root = Path(tmp.name)
        shutil.copyfile(MAKEFILE, self.root / "Makefile")
        (self.root / "tools/ci").mkdir(parents=True)
        (self.root / "tools/ci/machine_lock.py").write_text(
            "import subprocess, sys\n"
            "from pathlib import Path\n"
            "with Path('calls').open('a') as calls:\n"
            "    calls.write('lock\\n')\n"
            "sys.exit(subprocess.call(sys.argv[sys.argv.index('--') + 1:]))\n"
        )
        for name in ("go", "gofmt", "actionlint", "npm"):
            command = self.root / name
            command.write_text(f'#!/bin/sh\nprintf "%s\\n" "{name} $*" >> calls\n')
            command.chmod(0o755)

    def make(self, *args):
        env = {k: v for k, v in os.environ.items() if k not in {"MAKEFLAGS", "MFLAGS", "MAKELEVEL", "MAKEOVERRIDES"}}
        env["PATH"] = str(self.root) + os.pathsep + env["PATH"]
        return subprocess.run(
            ["make", "--no-print-directory", "ACTIONLINT=actionlint", *args],
            cwd=self.root,
            env=env,
            capture_output=True,
            text=True,
            check=True,
            timeout=30,
        )

    def test_check_dry_run_prints_steps_without_running_lock_or_workloads(self):
        output = self.make("-n", "check").stdout
        self.assertIn("go test -race", output)
        self.assertIn("go vet", output)
        self.assertIn("npm run docs:check", output)
        self.assertFalse((self.root / "calls").exists())

    def test_check_test_shares_one_race_and_vet_run(self):
        calls = self.root / "calls"
        for args in (("check",), ("check", "test"), ("-j2", "check", "test"), ("-j2", "test", "check"), ("test",)):
            with self.subTest(args=args):
                calls.unlink(missing_ok=True)
                self.make(*args)
                steps = calls.read_text().splitlines()
                self.assertEqual(sum(s.startswith("go test -race ") for s in steps), 1, steps)
                self.assertEqual(sum(s.startswith("go vet ") for s in steps), 1, steps)
                self.assertEqual(steps.count("lock"), int("check" in args), steps)
                self.assertEqual(steps.count("npm run docs:check"), int("check" in args), steps)
