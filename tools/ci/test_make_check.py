"""Preview gate ownership without invoking the actual lock or any workload."""

import os
from pathlib import Path
import shutil
import subprocess
import tempfile
import unittest


MAKEFILE = Path(__file__).resolve().parents[2] / "Makefile"


@unittest.skipUnless(shutil.which("make") and os.name == "posix", "requires GNU Make on POSIX")
class MakeGatePreviewTest(unittest.TestCase):
    def preview(self, mode, *goals):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            shutil.copyfile(MAKEFILE, root / "Makefile")
            env = dict(os.environ)
            for name in ("MAKEFLAGS", "MFLAGS", "MAKELEVEL", "MAKEOVERRIDES", "GNUMAKEFLAGS", "RACE_BASE"):
                env.pop(name, None)
            # If make attempts any real command instead of showing the preview,
            # record it and fail; the recursive make process itself is real.
            for name in ("python3", "go", "gofmt", "npm", "actionlint", "fixture-lock"):
                command = root / name
                command.write_text("#!/bin/sh\nprintf '%s\\n' \"$0\" >> calls\nexit 99\n")
                command.chmod(0o755)
            env["PATH"] = str(root) + os.pathsep + env["PATH"]
            run = subprocess.run(
                ["make", mode, "--no-print-directory", "-j2", "MACHINE_LOCK=fixture-lock", "ACTIONLINT=actionlint",
                 "GO=go", "GOFMT=gofmt", *goals],
                cwd=root, env=env, capture_output=True, text=True, check=True, timeout=15,
            )
            self.assertFalse((root / "calls").exists())
            self.assertNotIn("fixture-lock", run.stdout)
            return run.stdout

    def test_locked_check_previews_each_explicit_owned_step_once(self):
        for goals in (("check",), ("check", "test-race", "test-budgets", "vet", "browser-snapshot"),
                      ("test-race", "browser-snapshot", "check-steps", "check")):
            with self.subTest(goals=goals):
                output = self.preview("-n", *goals)
                for step in (
                    "tools/ci/go-tests.py run --race --jobs",
                    "go list ./...",
                    "go vet ./...",
                    "npm --prefix webapp run snapshot",
                    "npm run docs:check",
                ):
                    self.assertEqual(output.count(step), 1, msg=step)

    def test_standalone_race_and_unrelated_build_keep_recipes(self):
        self.assertIn("tools/ci/go-tests.py run --race --jobs", self.preview("-n", "test-race"))
        output = self.preview("-n", "check", "build")
        self.assertEqual(output.count("go build -trimpath"), 3)

    def test_predeploy_keeps_balanced_work_and_omits_browser_snapshot(self):
        output = self.preview("--dry-run", "check-predeploy")
        self.assertIn("tools/ci/go-tests.py run --no-race --cache", output)
        self.assertIn("tools/ci/go-tests.py run --race --cache", output)
        self.assertEqual(output.count("--predeploy-base 'origin/develop'"), 2)
        self.assertEqual(output.count("--slow-seconds 3"), 2)
        self.assertNotIn("npm --prefix webapp run snapshot", output)

    def test_standalone_heavy_targets_queue_behind_the_lock(self):
        makefile = MAKEFILE.read_text()
        for goal in ("test-budgets", "test-cohort-integration", "smoke", "browser-smoke", "offsite-smoke"):
            with self.subTest(goal=goal):
                self.assertIn(f"\n{goal}:\n\t$(CHECK_MACHINE_LOCK) $(MAKE) {goal}-steps\n", makefile)
                self.assertIn(" test ", self.preview("-n", goal))
