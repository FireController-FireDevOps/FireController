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
    def setUp(self):
        # All fixture Git commands (including the real settings helpers) must
        # operate on their temporary checkout, not a caller's Git metadata.
        env = settings.checkout_env()
        env.update(GIT_CONFIG_GLOBAL=os.devnull, GIT_CONFIG_NOSYSTEM="1")
        scope = patch.dict(os.environ, env, clear=True)
        scope.start()
        self.addCleanup(scope.stop)

    def test_exact_batch_uses_committed_coverage_but_retains_resource_choices(self):
        ambient = dict.fromkeys((*settings.MAKE_OPTIONS, *settings.COVERAGE_OPTIONS), "injected")
        ambient.update(GOFLAGS="-skip=Test", GOENV="/custom", GIT_INDEX_FILE="/other/index",
                       GIT_NO_REPLACE_OBJECTS="0",
                       GO_TEST_JOBS="3", GO_TEST_TMPFS="1", HEAVY_JOB_RUNNER="fixture --quiet",
                       GO="/toolchain/bin/go", PATH="/tools")
        with patch.dict(os.environ, ambient, clear=True):
            self.assertEqual(settings.qualification_env(), {
                "GOFLAGS": "", "GOENV": "off", "GO_TEST_JOBS": "3", "GO_TEST_TMPFS": "1",
                "GIT_NO_REPLACE_OBJECTS": "1",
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

    def test_commit_fixture_cannot_mutate_inherited_git_checkout(self):
        # A real but disposable caller checkout stands in for Git's hook or
        # contributor environment; never point this regression at a live repo.
        with tempfile.TemporaryDirectory() as directory:
            external = Path(directory) / "caller"
            external.mkdir()
            env = settings.checkout_env()
            env.update(GIT_CONFIG_GLOBAL=os.devnull, GIT_CONFIG_NOSYSTEM="1")
            def git(*args):
                return subprocess.run(["git", "-c", "user.name=caller",
                                       "-c", "user.email=caller@example.invalid", *args],
                                      cwd=external, env=env, capture_output=True, check=True).stdout

            git("init", "-q")
            (external / "keep.txt").write_text("caller content\n")
            git("add", "keep.txt")
            git("commit", "-qm", "caller commit")
            def snapshot():
                return (git("rev-parse", "HEAD"), git("show-ref"),
                        git("ls-files", "--stage"), git("status", "--porcelain"),
                        git("config", "--local", "--list"), (external / "keep.txt").read_bytes())

            before = snapshot()
            inherited = dict(env, GIT_DIR=str(external / ".git"),
                             GIT_WORK_TREE=str(external), GIT_INDEX_FILE=str(external / ".git/index"))
            result = subprocess.run([
                sys.executable, "-m", "unittest",
                "test_local_check_settings.LocalCheckSettingsTest.test_commit_pinning_and_push_base_are_distinct_from_a_moving_ref",
            ], cwd=Path(__file__).resolve().parent, env=inherited, capture_output=True, text=True, timeout=30)
            self.assertEqual(snapshot(), before, "fixture changed its caller's Git checkout")
            self.assertEqual(result.returncode, 0, result.stdout + result.stderr)
