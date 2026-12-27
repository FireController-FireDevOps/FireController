"""Common local input policy; use real Git and scoped environment fixtures."""
import os
from pathlib import Path
import subprocess
import sys
import tempfile
import unittest
from unittest.mock import patch

import local_check_settings as settings


class LocalCheckSettingsTest(unittest.TestCase):
    def test_exact_batch_uses_committed_coverage_but_retains_resource_choices(self):
        ambient = dict.fromkeys((*settings.MAKE_OPTIONS, *settings.COVERAGE_OPTIONS), "injected")
        ambient.update(GOFLAGS="-skip=Test", GOENV="/custom", GIT_INDEX_FILE="/other/index",
                       GO_TEST_JOBS="3", GO_TEST_TMPFS="1", HEAVY_JOB_RUNNER="fixture --quiet",
                       GO="/toolchain/bin/go", PATH="/tools")
        with patch.dict(os.environ, ambient, clear=True):
            self.assertEqual(settings.qualification_env(), {
                "GOFLAGS": "", "GOENV": "off", "GO_TEST_JOBS": "3", "GO_TEST_TMPFS": "1",
                "HEAVY_JOB_RUNNER": "fixture --quiet", "GO": "/toolchain/bin/go", "PATH": "/tools",
            })
            self.assertEqual(dict(os.environ), ambient)

    def test_runner_is_consumed_only_after_admission_and_restored_on_error(self):
        with patch.dict(os.environ, {"HEAVY_JOB_RUNNER": "fixture --quiet", "PATH": "/tools"}, clear=True):
            self.assertEqual(settings.runner_env(), {"PATH": "/tools"})
            self.assertEqual(os.environ["HEAVY_JOB_RUNNER"], "fixture --quiet")
            with self.assertRaisesRegex(RuntimeError, "phase"):
                with settings.consumed_runner():
                    self.assertNotIn("HEAVY_JOB_RUNNER", os.environ)
                    self.assertEqual(settings.runner_env(), {"PATH": "/tools"})
                    raise RuntimeError("phase failed")
            self.assertEqual(os.environ["HEAVY_JOB_RUNNER"], "fixture --quiet")

    @unittest.skipUnless(os.name == "posix", "machine lock is POSIX")
    def test_machine_lock_loads_shared_policy_under_isolated_python(self):
        lock = Path(settings.__file__).with_name("machine_lock.py").resolve()
        source = ("import importlib.util, sys; "
                  "s=importlib.util.spec_from_file_location('isolated_lock', sys.argv[1]); "
                  "m=importlib.util.module_from_spec(s); s.loader.exec_module(m); "
                  "assert m.ENV_RUNNER == 'HEAVY_JOB_RUNNER'")
        with tempfile.TemporaryDirectory() as directory:
            subprocess.run([sys.executable, "-I", "-c", source, str(lock)], cwd=directory, check=True)

    def test_commit_pinning_and_push_base_are_distinct_from_a_moving_ref(self):
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            def git(*args):
                return subprocess.run(["git", "-c", "user.name=fixture",
                                       "-c", "user.email=fixture@example.invalid", *args],
                                      cwd=root, text=True, capture_output=True, check=True).stdout.strip()

            git("init", "-q")
            git("commit", "-qm", "base", "--allow-empty")
            base = git("rev-parse", "HEAD")
            git("update-ref", "refs/remotes/origin/develop", base)
            git("branch", "race-base")
            git("commit", "-qm", "candidate", "--allow-empty")
            head = git("rev-parse", "HEAD")
            pin = settings.pin_commit("race-base", root)
            git("update-ref", "refs/heads/race-base", head)
            self.assertEqual(pin, base)
            self.assertEqual(settings.pin_commit("race-base", root), head)
            self.assertEqual(settings.format_base("", cwd=root), base)
            self.assertEqual(settings.format_base("race-base", cwd=root), head)
            self.assertEqual(settings.push_base(settings.ZERO, head, root), base)
            self.assertEqual(settings.push_base(head, head, root), head)
            self.assertEqual(settings.push_base("f" * 40, head, root), base)
            with self.assertRaises(subprocess.CalledProcessError):
                settings.pin_commit("--help", root)
            with self.assertRaises(subprocess.CalledProcessError):
                settings.format_base("does-not-exist", cwd=root)
            with self.assertRaises(subprocess.CalledProcessError):
                settings.pin_commit("HEAD^{tree}", root)
