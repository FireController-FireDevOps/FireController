import fcntl
import hashlib
import io
import json
import contextlib
import os
import re
import shutil
import signal
import sqlite3
import subprocess
import sys
import tarfile
import tempfile
import time
import unittest
from pathlib import Path
from types import SimpleNamespace
from unittest.mock import Mock, patch

import deploy
import deploy_host as h
import helper_generation as g
from browser_asset_binding import page_digest
import trial_start

OLD = "b59eb13e2406075995b037ce594a03c9f760f4af"
NEW = "a15c23296c72ff2cb43dfa500515ca6a90627799"
HEALTH_SOURCE = "9530c8a8660be56a5dbcae0952c4b053b430e352"


def temporary_git_environment():
    """Retarget synthetic Git work only, never the caller's repository or config."""
    env = os.environ.copy()
    for key in tuple(env):
        if key in (
                "GIT_DIR", "GIT_WORK_TREE", "GIT_COMMON_DIR", "GIT_INDEX_FILE",
                "GIT_OBJECT_DIRECTORY", "GIT_ALTERNATE_OBJECT_DIRECTORIES",
                "GIT_IMPLICIT_WORK_TREE", "GIT_NAMESPACE", "GIT_PREFIX",
                "GIT_GRAFT_FILE", "GIT_SHALLOW_FILE", "GIT_REPLACE_REF_BASE",
                "GIT_NO_REPLACE_OBJECTS", "GIT_DEFAULT_HASH", "GIT_DEFAULT_REF_FORMAT",
                "GIT_CONFIG", "GIT_CONFIG_COUNT", "GIT_CONFIG_PARAMETERS",
                "GIT_CONFIG_SYSTEM", "GIT_TEMPLATE_DIR",
        ) or key.startswith(("GIT_CONFIG_KEY_", "GIT_CONFIG_VALUE_")):
            env.pop(key)
    # No user/system config, signers, hooks or templates are needed by fixtures.
    env.update(GIT_CONFIG_NOSYSTEM="1", GIT_CONFIG_GLOBAL=os.devnull,
               GIT_CONFIG_COUNT="3", GIT_CONFIG_KEY_0="commit.gpgsign", GIT_CONFIG_VALUE_0="false",
               GIT_CONFIG_KEY_1="core.hooksPath", GIT_CONFIG_VALUE_1=os.devnull,
               GIT_CONFIG_KEY_2="init.templateDir", GIT_CONFIG_VALUE_2="")
    return env


def isolate_temporary_git_environment(test):
    patcher = patch.dict(os.environ, temporary_git_environment(), clear=True)
    patcher.start()
    test.addCleanup(patcher.stop)


class GitFixtureEnvironmentTest(unittest.TestCase):
    def test_fixture_environment_ignores_repository_config_and_replace_overrides(self):
        poisoned = dict.fromkeys((
            "GIT_DIR", "GIT_WORK_TREE", "GIT_COMMON_DIR", "GIT_INDEX_FILE",
            "GIT_OBJECT_DIRECTORY", "GIT_ALTERNATE_OBJECT_DIRECTORIES",
            "GIT_IMPLICIT_WORK_TREE", "GIT_NAMESPACE", "GIT_PREFIX", "GIT_GRAFT_FILE",
            "GIT_SHALLOW_FILE", "GIT_REPLACE_REF_BASE", "GIT_NO_REPLACE_OBJECTS",
            "GIT_DEFAULT_HASH", "GIT_DEFAULT_REF_FORMAT", "GIT_CONFIG",
            "GIT_CONFIG_COUNT", "GIT_CONFIG_PARAMETERS", "GIT_CONFIG_SYSTEM",
            "GIT_CONFIG_KEY_7", "GIT_CONFIG_VALUE_7", "GIT_TEMPLATE_DIR"), "fixture-poison")
        poisoned["PATH"] = "/synthetic/path"
        with patch.dict(os.environ, poisoned, clear=True):
            env = temporary_git_environment()
            self.assertEqual(dict(os.environ), poisoned)
            self.assertEqual(env["PATH"], poisoned["PATH"])
            self.assertTrue((poisoned.keys() - {"PATH", "GIT_CONFIG_COUNT"}).isdisjoint(env))
            self.assertEqual(env["GIT_CONFIG_COUNT"], "3")
            self.assertEqual(env["GIT_CONFIG_GLOBAL"], os.devnull)
            self.assertEqual(env["GIT_CONFIG_NOSYSTEM"], "1")
            self.assertEqual(env["GIT_CONFIG_KEY_0"], "commit.gpgsign")
            self.assertEqual(env["GIT_CONFIG_VALUE_0"], "false")
            self.assertEqual(env["GIT_CONFIG_KEY_1"], "core.hooksPath")
            self.assertEqual(env["GIT_CONFIG_VALUE_1"], os.devnull)
            self.assertEqual(env["GIT_CONFIG_KEY_2"], "init.templateDir")
            self.assertEqual(env["GIT_CONFIG_VALUE_2"], "")
            # Exercise patch lifetime as well as the pure sanitizer.
            test = unittest.TestCase()
            isolate_temporary_git_environment(test)
            try:
                self.assertEqual(dict(os.environ), env)
            finally:
                test.doCleanups()
            self.assertEqual(dict(os.environ), poisoned)


class RolloutArgumentValidation(unittest.TestCase):
    host_args = ["--source", NEW, "--image", "localhost/firecontroller@sha256:" + "d" * 64,
                 "--fcd-sha256", "e" * 64, "--settings", "synthetic-settings.json"]

    def test_rollout_formats_refused_before_local_or_host_work(self):
        cases = (
            (["--memory-limit", "2G"], "memory limit"),
            (["--memory-limit", "0Mi"], "memory limit"),
            (["--tmp-size-limit", "01Gi"], "tmp size limit"),
            (["--tmp-size-limit", "1000000Mi"], "tmp size limit"),
            (["--detach-coderabbit-mount", "Bad-Volume", "--require-idle"], "exact volume name"),
            (["--detach-coderabbit-mount", "", "--require-idle"], "exact volume name"),
            (["--drain-seconds", "3601"], "drain seconds"),
            (["--drain-seconds", "-1"], "drain seconds"),
            (["--backup-keep", "0"], "managed backup count"),
            (["--backup-keep", "1001"], "managed backup count"),
            (["--backup-max-bytes", "0"], "managed backup byte budget"),
            (["--backup-max-bytes", "-1"], "managed backup byte budget"),
            (["--backup-max-bytes", str((1 << 40) + 1)], "managed backup byte budget"),
            (["--backup-max-bytes", "not-an-int"], "invalid int value"),
            (["--backup-max-bytes", "1", "--backup-max-bytes", "0"], "managed backup byte budget"),
        )
        for argv, message in cases:
            for entry, prefix in ((deploy.main, []), (h.main, self.host_args)):
                with self.subTest(entry=entry.__module__, argv=argv), \
                        patch.object(deploy, "load_settings", side_effect=AssertionError("settings read")) as local_settings, \
                        patch.object(h.Path, "read_text", side_effect=AssertionError("host settings read")) as host_settings, \
                        patch.object(h, "flock_wait", side_effect=AssertionError("host custody")) as lock, \
                        patch.object(sys, "stderr", new_callable=io.StringIO) as stderr:
                    with self.assertRaises(SystemExit) as refused:
                        entry(prefix + argv)
                    self.assertEqual(refused.exception.code, 2)
                    self.assertIn(message, stderr.getvalue())
                    local_settings.assert_not_called()
                    host_settings.assert_not_called()
                    lock.assert_not_called()

    def test_host_detach_without_idle_refused_before_settings(self):
        with patch.object(h.Path, "read_text", side_effect=AssertionError("settings read")), \
                patch.object(h, "flock_wait", side_effect=AssertionError("host custody")), \
                patch.object(sys, "stderr", new_callable=io.StringIO) as stderr:
            with self.assertRaises(SystemExit) as refused:
                h.main(self.host_args + ["--detach-coderabbit-mount", "legacy-cli"])
            self.assertEqual(refused.exception.code, 2)
            self.assertIn("idle rollout", stderr.getvalue())

    def test_valid_rollout_formats_pass_preflight_without_work(self):
        class ReachedSettings(Exception):
            pass

        for argv in ([], ["--backup-max-bytes", "1"], ["--backup-max-bytes", str(1 << 40)],
                     ["--backup-max-bytes", "0", "--backup-max-bytes", "1"],
                     ["--memory-limit", "1Mi", "--tmp-size-limit", "999999Gi",
                          "--detach-coderabbit-mount", "a" + "-" * 61 + "z", "--require-idle",
                          "--drain-seconds", "3600"]):
            for entry, prefix in ((deploy.main, []), (h.main, self.host_args)):
                with self.subTest(entry=entry.__module__, argv=argv), \
                        patch.dict(os.environ, {deploy.PINNED_ENV: ""}), \
                        patch.object(deploy, "load_settings", side_effect=ReachedSettings), \
                        patch.object(h.Path, "read_text", side_effect=ReachedSettings), \
                        patch.object(h, "flock_wait", side_effect=AssertionError("host custody")):
                    with self.assertRaises(ReachedSettings):
                        entry(prefix + argv)



class LocalImageStore(unittest.TestCase):
    def test_classic_store_is_refused_before_anything_is_created(self):
        digest = "sha256:" + "a" * 64

        def run_command(args, **kwargs):
            if "archive" in args:
                Path(args[args.index("--output") + 1]).touch()
            if "--metadata-file" in args:
                Path(args[args.index("--metadata-file") + 1]).write_text(
                    json.dumps({"containerimage.digest": digest, "containerimage.config.digest": digest}))

        with tempfile.TemporaryDirectory() as directory, patch.object(deploy, "run", side_effect=run_command), \
                patch.object(deploy, "prepare_client_bundles"), \
                patch.object(deploy, "out") as docker, contextlib.redirect_stdout(io.StringIO()), \
                self.assertRaisesRegex(SystemExit, "containerd image store"):
            deploy.build(SimpleNamespace(managed_coderabbit_cli=False, settings_values={}), NEW, Path(directory))
        docker.assert_not_called()


class GoSDKDiscovery(unittest.TestCase):
    def test_bundle_packaging_uses_named_executable(self):
        with patch.object(deploy, "run") as run:
            deploy.prepare_client_bundles(NEW, Path("unused"), {"go": "/sdk/bin/go1.27.5"}, ["linux-amd64"])
            self.assertEqual(run.call_args.kwargs["env"]["FC_BUNDLE_GO"], "/sdk/bin/go1.27.5")

    def test_sdk_fallback_orders_release_components_and_preserves_precedence(self):
        with tempfile.TemporaryDirectory() as temporary:
            home = Path(temporary)
            for name, layout in (
                ("go1.9", "bin/go"),
                ("go1.27.5", "go/bin/go"),
                ("go1.27.10", "bin/go"),
                ("go1.28beta12", "bin/go"),
                ("go1.28rc2", "bin/go"),
                ("go1.28rc10", "bin/go"),
                ("go1.28.0", "bin/go"),
                ("go-custom", "bin/go"),
            ):
                candidate = home / "sdk" / name / layout
                candidate.parent.mkdir(parents=True)
                candidate.touch()
            (home / "sdk" / "go1.99").mkdir()
            with patch.object(deploy.Path, "home", return_value=home), patch.object(deploy.shutil, "which") as which:
                which.return_value = "/synthetic/path/go"
                self.assertEqual(deploy.find_go({"go": "/synthetic/override/go"}), "/synthetic/override/go")
                which.assert_not_called()
                self.assertEqual(deploy.find_go(), "/synthetic/path/go")
                which.return_value = None
                for expected in (
                    "go1.28.0/bin/go",
                    "go1.28rc10/bin/go",
                    "go1.28rc2/bin/go",
                    "go1.28beta12/bin/go",
                    "go1.27.10/bin/go",
                    "go1.27.5/go/bin/go",
                    "go1.9/bin/go",
                    "go-custom/bin/go",
                ):
                    candidate = home / "sdk" / expected
                    self.assertEqual(deploy.find_go(), str(candidate))
                    candidate.unlink()
                self.assertIsNone(deploy.find_go())


class DropIns(unittest.TestCase):
    def setUp(self):
        self.temporary = tempfile.TemporaryDirectory()
        self.addCleanup(self.temporary.cleanup)
        self.root = Path(self.temporary.name)
        self.releases = self.root / "releases"
        self.releases.mkdir()
        self.helper_root = self.root / "operator"
        self.launcher = self.helper_root / "helper_generation.py"
        self.selector = self.root / "coordination" / "helper-generation.json"
        self.selector.parent.mkdir(mode=0o755)
        self.phase_lock = self.selector.parent / "phase.lock"
        self.phase_lock.write_text("")
        os.chmod(self.phase_lock, 0o600)
        self.old_bytes = b"old fcd"
        self.new_bytes = b"candidate fcd"
        self.old_sha = hashlib.sha256(self.old_bytes).hexdigest()
        self.new_sha = hashlib.sha256(self.new_bytes).hexdigest()
        self._release(OLD, self.old_bytes)
        (self.releases / HEALTH_SOURCE).mkdir()
        self.fcd = self.root / "candidate-fcd"
        self.fcd.write_bytes(self.new_bytes)
        os.chmod(self.fcd, 0o755)
        self.health = self.root / "health.conf"
        self.batch = self.root / "batch.conf"
        self.health.write_text(
            "[Service]\nExecStart=\nExecStart=/usr/bin/python3 "
            + str(self.releases / HEALTH_SOURCE / "publish-backup-health.py")
            + " --fcd " + str(self.releases / OLD / "fcd")
            + " --sha256 " + self.old_sha + " --report /private/health.json\n"
        )
        self.batch.write_text(
            "[Service]\nExecStart=\nExecStart=" + str(self.releases / OLD / "fcd")
            + " backup-push-batch --config /etc/firecontroller/offsite-batch.json --verbose\n"
        )
        self.dropins = {"offsite-batch": self.batch}

    def _release(self, source, content):
        directory = self.releases / source
        directory.mkdir(parents=True, exist_ok=True)
        binary = directory / "fcd"
        binary.write_bytes(content)
        os.chmod(binary, 0o555)
        return binary

    def _install(self, reload=True):
        with patch.object(h, "_verify_helper_unit"):
            return h.install_helpers(self.fcd, NEW, self.new_sha, self.releases, self.dropins, reload,
                                     self.selector, self.launcher, self.phase_lock)

    def _activate(self):
        lease_fd = g.acquire_generation_exclusive(self.selector)
        try:
            with self.phase_lock.open("r+") as lock:
                fcntl.flock(lock, fcntl.LOCK_EX)
                return h._select_verified_helper_generation_locked(self.selector, self.releases, NEW, self.new_sha)
        finally:
            os.close(lease_fd)

    def _record(self):
        return g.read_record(self.selector)

    def test_validates_known_legacy_batch_and_installs_its_wrapper(self):
        batch = g.classify_dropin(self.batch.read_text(), "batch", self.launcher,
                                  self.selector, self.releases)
        self.assertEqual(batch["state"], "legacy")
        self.assertEqual(g.coherent_template("batch", batch["argv"], self.releases),
                         {"source": OLD, "sha256": self.old_sha})

        self.assertEqual(self._install(reload=False), ["offsite-batch"])
        record = self._record()
        self.assertEqual(record["current"], {"source": OLD, "sha256": self.old_sha})
        self.assertIsNone(record["previous"])
        selector_mode = self.selector.stat().st_mode & 0o777
        self.assertEqual(selector_mode & 0o007, 0)
        self.assertEqual(selector_mode & 0o222, 0)
        batch_wrapper = g.classify_dropin(self.batch.read_text(), "batch", self.launcher,
                                          self.selector, self.releases)
        self.assertEqual(batch_wrapper["state"], "wrapper")
        self.assertEqual(batch_wrapper["argv"], batch["argv"])
        self.assertIn("--verbose", batch_wrapper["argv"])

    def test_unsupported_systemd_quoting_is_refused_without_guessing(self):
        original = self.batch.read_text().replace("/etc/firecontroller/offsite-batch.json",
                                                  '"/etc/firecontroller/offsite-batch.json"')
        self.batch.write_text(original)
        with self.assertRaises(h.DeployError):
            self._install()
        self.assertEqual(self.batch.read_text(), original)
        self.assertFalse(self.selector.exists())
        self.assertFalse((self.releases / NEW).exists())

    def test_extra_systemd_command_is_refused_before_any_write(self):
        original = self.batch.read_text().replace("[Service]\n", "[Service]\nExecStartPre=/usr/bin/true\n")
        self.batch.write_text(original)
        with self.assertRaises(h.DeployError):
            self._install()
        self.assertEqual(self.batch.read_text(), original)
        self.assertFalse(self.selector.exists())
        self.assertFalse((self.releases / NEW).exists())

    def test_interrupted_first_conversion_keeps_old_selection_until_reload(self):
        original_replace = h._atomic_replace
        failed = False

        def interrupt_batch(path, *args):
            nonlocal failed
            if Path(path) == self.batch and not failed:
                failed = True
                raise OSError("simulated interruption")
            return original_replace(path, *args)

        with patch.object(h, "_atomic_replace", side_effect=interrupt_batch):
            with self.assertRaises(h.DeployError):
                self._install()
        self.assertEqual(self._record()["current"], {"source": OLD, "sha256": self.old_sha})
        self.assertEqual(g.classify_dropin(self.batch.read_text(), "batch", self.launcher,
                                           self.selector, self.releases)["state"], "legacy")

        with patch.object(h.subprocess, "run") as run:
            self.assertEqual(self._install(reload=True), ["offsite-batch"])
        run.assert_called_once_with(["systemctl", "daemon-reload"], check=True, timeout=60)
        self.assertEqual(self._record()["current"], {"source": OLD, "sha256": self.old_sha})
        self.assertIsNone(self._record()["previous"])
        self._activate()
        self.assertEqual(self._record()["current"], {"source": NEW, "sha256": self.new_sha})
        self.assertEqual(self._record()["previous"], {"source": OLD, "sha256": self.old_sha})

    def test_first_conversion_refuses_active_legacy_unit_before_candidate_activation(self):
        checked = []

        def active_on_batch(unit, expected_argv, require_inactive):
            self.assertTrue(require_inactive)
            self.assertEqual(expected_argv[0], "/usr/bin/python3")
            checked.append(unit)
            if unit == h.HELPER_UNITS["offsite-batch"]:
                raise h.DeployError("active legacy unit")
            return None

        with patch.object(h, "_verify_helper_unit", side_effect=active_on_batch):
            with patch.object(h.subprocess, "run"):
                with self.assertRaisesRegex(h.DeployError, "active legacy unit"):
                    h.install_helpers(self.fcd, NEW, self.new_sha, self.releases, self.dropins, True,
                                      self.selector, self.launcher, self.phase_lock)
        self.assertEqual(checked, [h.HELPER_UNITS["offsite-batch"]])
        self.assertEqual(self._record()["current"], {"source": OLD, "sha256": self.old_sha})
        self.assertFalse(g.manager_fenced(self.selector, self.phase_lock))
        self.assertEqual(g.classify_dropin(self.batch.read_text(), "batch", self.launcher,
                                           self.selector, self.releases)["state"], "wrapper")

        # A retry after the legacy process exits performs the fence and still
        # leaves the original selection in place until post-rollout verification.
        with patch.object(h.subprocess, "run"):
            self._install(reload=True)
        self.assertTrue(g.manager_fenced(self.selector, self.phase_lock))
        self.assertEqual(self._record()["current"], {"source": OLD, "sha256": self.old_sha})

    def test_effective_systemd_unit_must_use_verified_wrapper(self):
        argv = ["/usr/bin/python3", "/tmp/launcher.py", "launch"]
        state = ("LoadState=loaded\nActiveState=inactive\nSubState=dead\nMainPID=0\nControlPID=0\n"
                 "NeedDaemonReload=no\nExecStart={ path=/usr/bin/python3 ; argv[]=/usr/bin/python3 "
                 "/tmp/launcher.py launch ; ignore_errors=no ; pid=0 }\n")
        with patch.object(h.subprocess, "run", return_value=subprocess.CompletedProcess([], 0, state)) as run:
            h._verify_helper_unit("firecontroller-offsite-batch.service", argv, True)
        command = run.call_args.args[0]
        self.assertEqual(command[:3], ["systemctl", "show", "firecontroller-offsite-batch.service"])
        self.assertEqual({item.split("=", 1)[1] for item in command if item.startswith("--property=")},
                         {"LoadState", "ActiveState", "SubState", "MainPID", "ControlPID", "NeedDaemonReload", "ExecStart"})
        for previous, invalid in (("ActiveState=inactive", "ActiveState=active"),
                                  ("NeedDaemonReload=no", "NeedDaemonReload=yes"),
                                  ("/tmp/launcher.py launch", "/tmp/legacy.py run")):
            with patch.object(h.subprocess, "run", return_value=subprocess.CompletedProcess(
                    [], 0, state.replace(previous, invalid))):
                with self.assertRaises(h.DeployError):
                    h._verify_helper_unit("firecontroller-offsite-batch.service", argv, True)
        with patch.object(h.subprocess, "run", return_value=subprocess.CompletedProcess([], 0, "ActiveState=inactive\n")):
            with self.assertRaises(h.DeployError):
                h._verify_helper_unit("firecontroller-offsite-batch.service", argv, True)

    def test_manager_fence_is_never_visible_before_its_contents_are_ready(self):
        with patch.object(g.os, "fsync", side_effect=OSError("simulated interrupted write")):
            with self.assertRaises(OSError):
                g.write_manager_fence(self.selector, self.phase_lock)
        self.assertFalse(g.manager_fence_path(self.selector).exists())
        g.write_manager_fence(self.selector, self.phase_lock)
        self.assertTrue(g.manager_fenced(self.selector, self.phase_lock))

    def test_generation_lease_is_never_visible_before_its_modes_are_ready(self):
        with patch.object(g.os, "fsync", side_effect=OSError("simulated interrupted write")):
            with self.assertRaises(g.GenerationError):
                g.ensure_generation_lease(self.selector, self.phase_lock)
        self.assertFalse(g.lease_path(self.selector).exists())
        self.assertEqual(g.ensure_generation_lease(self.selector, self.phase_lock).stat().st_mode & 0o777, 0o640)

    def test_fresh_role_launches_use_one_exact_record_and_preserve_other_arguments(self):
        with patch.object(h.subprocess, "run"):
            self._install(reload=True)
        self._activate()
        record = self._record()
        for role, path in (("health", self.health), ("batch", self.batch)):
            wrapper = g.classify_dropin(path.read_text(), role, self.launcher,
                                        self.selector, self.releases)
            encoded = g.wrapper_argv(role, wrapper["argv"], self.launcher,
                                     self.selector, self.releases)[-1]
            with patch.object(g.os, "execv", side_effect=RuntimeError("exec intercepted")) as execute:
                with self.assertRaisesRegex(RuntimeError, "exec intercepted"):
                    g.launch(role, self.selector, self.releases, encoded)
            launched = execute.call_args.args[1]
            if role == "health":
                self.assertEqual(launched[launched.index("--fcd") + 1],
                                 str(self.releases / record["current"]["source"] / "fcd"))
                self.assertEqual(launched[launched.index("--sha256") + 1], record["current"]["sha256"])
                self.assertIn("--report", launched)
                self.assertIn("/private/health.json", launched)
            else:
                self.assertEqual(launched[0], str(self.releases / record["current"]["source"] / "fcd"))
                self.assertIn("--verbose", launched)
            self.assertEqual(record["current"], {"source": NEW, "sha256": self.new_sha})

    def test_verified_old_selection_drives_both_converted_roles(self):
        self._install(reload=False)
        record = self._record()
        self.assertEqual(record["current"], {"source": OLD, "sha256": self.old_sha})
        for role, path in (("health", self.health), ("batch", self.batch)):
            wrapper = g.classify_dropin(path.read_text(), role, self.launcher,
                                        self.selector, self.releases)
            encoded = g.wrapper_argv(role, wrapper["argv"], self.launcher,
                                     self.selector, self.releases)[-1]
            with patch.object(g.os, "execv", side_effect=RuntimeError("exec intercepted")) as execute:
                with self.assertRaisesRegex(RuntimeError, "exec intercepted"):
                    g.launch(role, self.selector, self.releases, encoded)
            launched = execute.call_args.args[1]
            if role == "health":
                self.assertEqual(launched[launched.index("--fcd") + 1],
                                 str(self.releases / OLD / "fcd"))
                self.assertEqual(launched[launched.index("--sha256") + 1], self.old_sha)
            else:
                self.assertEqual(launched[0], str(self.releases / OLD / "fcd"))

    def test_existing_release_is_immutable_for_a_source(self):
        self._install(reload=False)
        self.assertEqual(self._install(reload=False), [])
        self.fcd.write_bytes(b"different bytes")
        other_sha = hashlib.sha256(b"different bytes").hexdigest()
        with self.assertRaises(h.DeployError):
            h.install_helpers(self.fcd, NEW, other_sha, self.releases, self.dropins, False,
                              self.selector, self.launcher, self.phase_lock)

    def test_previous_selection_is_exact_and_uses_phase_lock(self):
        with patch.object(h.subprocess, "run"):
            self._install(reload=True)
        self._activate()
        old = {"source": OLD, "sha256": self.old_sha}
        new = {"source": NEW, "sha256": self.new_sha}
        request = {"expected_current": new, "expected_previous": old}
        with patch.object(g, "write_record") as write:
            with self.assertRaisesRegex(g.GenerationError, "selection changed"):
                g.rollback_previous(self.selector, self.releases, self.phase_lock,
                                    expected_current=new, expected_previous={**old, "sha256": self.new_sha})
            write.assert_not_called()
        selected = g.rollback_previous(self.selector, self.releases, self.phase_lock, **request)
        with patch.object(g, "write_record") as write:
            with self.assertRaisesRegex(g.GenerationError, "selection changed"):
                g.rollback_previous(self.selector, self.releases, self.phase_lock, **request)
            write.assert_not_called()
        self.assertEqual(selected, {"source": OLD, "sha256": self.old_sha})
        record = self._record()
        self.assertEqual(record["current"], {"source": OLD, "sha256": self.old_sha})
        self.assertEqual(record["previous"], {"source": NEW, "sha256": self.new_sha})
        self.assertEqual(g.verify_record(record, self.releases)["current"], selected)

    def test_prune_keeps_selector_pair_and_release_references_hidden_in_wrapper(self):
        with patch.object(h.subprocess, "run"):
            self._install(reload=True)
        self._activate()
        extras = ["c" * 40, "d" * 40]
        for source in extras:
            (self.releases / source).mkdir()
        listing = Mock(stdout="REF TYPE DIGEST\n")
        with patch.object(h.subprocess, "run", return_value=listing):
            result = h.prune_after_deploy({"sha256:1"}, self.releases,
                                          [self.health, self.batch], keep_recent=0,
                                          selector=self.selector, launcher=self.launcher)
        self.assertEqual(result["helper_releases_removed"], len(extras))
        self.assertEqual({path.name for path in self.releases.iterdir()},
                         {OLD, NEW, HEALTH_SOURCE})

    def test_prune_staging_keeps_current_and_newest_two(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            names = [c * 40 + ".Abc12345" for c in "abcde"] + ["f" * 40]
            for index, name in enumerate(names):
                (root / name / "payload").mkdir(parents=True)
                os.utime(root / name, (1000 + index, 1000 + index))
            (root / "deploy.lock").write_text("")
            (root / "unrelated").mkdir()
            current = root / names[0]  # oldest by time, but running now
            result = h.prune_staging(current)
            self.assertEqual(result["staging_removed"], 3)
            self.assertEqual({p.name for p in root.iterdir()},
                             {names[0], names[4], names[5], "deploy.lock", "unrelated"})
            with self.assertRaises(h.DeployError):
                h.prune_staging(root / "unrelated")

    def test_prune_only_removes_images_in_the_controller_repository(self):
        listing = Mock(returncode=0, stdout=("REF TYPE DIGEST\n"
                               "localhost/firecontroller:old application sha256:old\n"
                               "localhost/firecontroller:current application sha256:current\n"
                               "localhost/firecontroller-backup:other application sha256:other\n"))
        with patch.object(h.subprocess, "run", return_value=listing) as run:
            result = h.prune_after_deploy({"sha256:current"}, self.releases,
                                          [self.health, self.batch],
                                          selector=self.selector, launcher=self.launcher)
        self.assertEqual(result["images_removed"], 1)
        run.assert_called_with(["k3s", "ctr", "-n", "k8s.io", "images", "rm",
                                "localhost/firecontroller:old"], capture_output=True, timeout=60)

    def test_prune_only_counts_images_whose_removals_all_succeeded(self):
        refs = {"localhost/firecontroller:old": "old", "sha256:old": "old",
                "localhost/firecontroller:other": "other"}
        with patch.object(h, "image_references", return_value=refs), patch.object(
                h.subprocess, "run", side_effect=[Mock(returncode=1), Mock(returncode=0), Mock(returncode=0)]) as run:
            result = h.prune_after_deploy(set(), self.releases, [], selector=self.selector, launcher=self.launcher)
        self.assertEqual(run.call_count, 3)
        self.assertEqual(result["images_removed"], 1)

    def test_prune_removes_every_name_of_an_old_image_and_nothing_shared(self):
        listing = Mock(returncode=0, stdout=("REF TYPE DIGEST\n"
                               "localhost/firecontroller:old application sha256:old\n"
                               "localhost/firecontroller@sha256:old application sha256:old\n"
                               "sha256:id-old application sha256:old\n"
                               "localhost/firecontroller:live application sha256:live\n"
                               "sha256:id-live application sha256:live\n"
                               "localhost/firecontroller:shared application sha256:shared\n"
                               "example.test/other:1 application sha256:shared\n"
                               "sha256:id-shared application sha256:shared\n"
                               "sha256:id-stranger application sha256:stranger\n"))
        with patch.object(h.subprocess, "run", return_value=listing) as run:
            result = h.prune_after_deploy({"sha256:live"}, self.releases, [self.health, self.batch],
                                          selector=self.selector, launcher=self.launcher)
        self.assertEqual(result["images_removed"], 2)
        self.assertEqual([c.args[0][-1] for c in run.call_args_list if "rm" in c.args[0]],
                         ["localhost/firecontroller:old", "localhost/firecontroller@sha256:old", "sha256:id-old",
                          "localhost/firecontroller:shared"])

    def test_the_live_release_and_the_two_before_it_are_kept(self):
        def release(revision, digest, owner=h.DEPLOYMENT):
            return {"metadata": {"annotations": {"deployment.kubernetes.io/revision": str(revision)},
                                 "ownerReferences": [{"kind": "Deployment", "name": owner}]},
                    "spec": {"template": {"spec": {"containers": [
                        {"name": "controller", "image": "localhost/firecontroller@sha256:" + digest}]}}}}
        # 10 is newer than 9, a repeated image counts once, and another deployment's images don't count.
        items = [release(9, "b"), release(10, "a"), release(8, "b"), release(7, "c"), release(6, "d"),
                 release(11, "x", owner=h.DEPLOYMENT + "-page-pictures")]
        with patch.object(h, "kubectl_json", return_value={"items": items}):
            self.assertEqual(h.recent_release_images(), {"sha256:a", "sha256:b", "sha256:c"})

    def test_interrupted_selector_replacement_keeps_old_or_complete_new_record(self):
        with patch.object(h.subprocess, "run"):
            self._install(reload=True)
        original_replace = os.replace

        def fail_selector(source, destination):
            if Path(destination) == self.selector:
                raise OSError("simulated selector replacement interruption")
            return original_replace(source, destination)

        with patch.object(h.subprocess, "run"):
            with patch.object(os, "replace", side_effect=fail_selector):
                with self.assertRaises(h.DeployError):
                    self._activate()
        self.assertEqual(self._record()["current"], {"source": OLD, "sha256": self.old_sha})
        self._activate()
        self.assertEqual(self._record()["current"], {"source": NEW, "sha256": self.new_sha})
        self.assertEqual(self._record()["previous"], {"source": OLD, "sha256": self.old_sha})

    def test_reload_is_reconciled_on_noop_retry_before_selector_switch(self):
        self._install(reload=False)
        self.assertEqual(self._record()["current"], {"source": OLD, "sha256": self.old_sha})
        with patch.object(h.subprocess, "run") as run:
            self.assertEqual(self._install(reload=True), [])
        run.assert_called_once_with(["systemctl", "daemon-reload"], check=True, timeout=60)
        self.assertEqual(self._record()["current"], {"source": OLD, "sha256": self.old_sha})
        self._activate()
        self.assertEqual(self._record()["current"], {"source": NEW, "sha256": self.new_sha})

    def test_lease_is_private_stable_and_required_by_fresh_helper_launch(self):
        lease = g.ensure_generation_lease(self.selector, self.phase_lock)
        before = lease.stat()
        self.assertEqual(lease.stat().st_ino, before.st_ino)
        self.assertEqual(lease.stat().st_gid, self.phase_lock.stat().st_gid)
        self.assertEqual(lease.stat().st_mode & 0o777, 0o640)
        self.assertEqual(g.ensure_generation_lease(self.selector, self.phase_lock), lease)
        self.assertEqual(lease.stat().st_ino, before.st_ino)
        os.chmod(lease, 0o600)
        with self.assertRaises(g.GenerationError):
            g.acquire_generation_shared(self.selector)
        os.chmod(lease, 0o640)

        g.write_record(self.selector, {"source": OLD, "sha256": self.old_sha}, access_from=self.phase_lock)
        g.write_manager_fence(self.selector, self.phase_lock)
        lease.unlink()
        with self.assertRaises(h.DeployError):
            h._ensure_helper_generation_lease(self.selector, self.phase_lock, self.releases,
                                              self.dropins, self.launcher)
        self.assertFalse(lease.exists())

        missing_selector = self.root / "coordination" / "missing.json"
        with self.assertRaises(g.GenerationError):
            g.acquire_generation_shared(missing_selector)

    def test_existing_wrappers_without_a_lease_refuse_to_replace_the_inode(self):
        self._install(reload=False)
        lease = g.lease_path(self.selector)
        lease.unlink()
        with self.assertRaisesRegex(h.DeployError, "missing their stable lease"):
            self._install(reload=True)
        self.assertFalse(lease.exists())
        self.assertFalse(g.manager_fenced(self.selector, self.phase_lock))
        self.assertEqual(self._record()["current"], {"source": OLD, "sha256": self.old_sha})

    def _executable_generation(self, source):
        directory = self.releases / source
        directory.mkdir(parents=True, exist_ok=True)
        binary = directory / "fcd"
        if binary.exists():
            binary.chmod(0o755)
        script = ("#!" + sys.executable + "\n"
                  "import os, pathlib, sys, time\n"
                  "selected = os.environ.get('FC_HELPER_SELECTED')\n"
                  "if selected: pathlib.Path(selected).write_text(pathlib.Path(sys.argv[0]).parent.name)\n"
                  "started = os.environ.get('FC_HELPER_STARTED')\n"
                  "if started:\n"
                  " pathlib.Path(started).write_text('entered')\n"
                  " release = pathlib.Path(os.environ['FC_HELPER_RELEASE'])\n"
                  " while not release.exists(): time.sleep(0.01)\n")
        binary.write_text(script)
        binary.chmod(0o555)
        return {"source": source, "sha256": g.sha256(binary)}

    def _batch_template(self):
        return [str(self.releases / OLD / "fcd"), "backup-push-batch", "--config",
                str(self.root / "private-batch.json"), "--verbose"]

    def _launch_command(self, template=None):
        encoded = g.wrapper_argv("batch", self._batch_template() if template is None else template,
                                 self.launcher, self.selector, self.releases)[-1]
        return [sys.executable, str(Path(g.__file__).resolve()), "launch", "--role", "batch",
                "--selector", str(self.selector), "--releases", str(self.releases),
                "--argv-b64", encoded]

    def _wait_for_file(self, path, process):
        deadline = time.monotonic() + 5
        while not path.exists() and time.monotonic() < deadline:
            if process.poll() is not None:
                raise AssertionError("helper exited before handshake: " + str(process.returncode))
            time.sleep(0.01)
        self.assertTrue(path.exists(), "timed out waiting for helper handshake")

    def _prepare_process_generations(self, previous=None):
        old = self._executable_generation(OLD)
        new = self._executable_generation(NEW)
        g.ensure_generation_lease(self.selector, self.phase_lock)
        g.write_record(self.selector, old, previous, access_from=self.phase_lock)
        return old, new

    @staticmethod
    def _reap_fixture_child(child):
        if child.poll() is None:
            child.kill()
        child.communicate(timeout=5)

    def test_health_report_skips_a_deploy_instead_of_timing_out(self):
        self._prepare_process_generations()
        lease_fd = g.acquire_generation_exclusive(self.selector)
        try:
            with patch.object(g.os, "execv") as execute, contextlib.redirect_stdout(io.StringIO()) as shown:
                self.assertEqual(g.launch("health", self.selector, self.releases, ""), 0)
        finally:
            os.close(lease_fd)
        execute.assert_not_called()
        self.assertIn("previous backup health reports kept", shown.getvalue())

    def test_helper_started_under_exclusive_custody_reads_only_after_switch(self):
        old, new = self._prepare_process_generations()
        attempt = self.root / "lock-attempted"
        selected = self.root / "selected-source"
        env = os.environ.copy()
        env["FC_HELPER_SELECTED"] = str(selected)
        lease_fd = g.acquire_generation_exclusive(self.selector)
        code = """import fcntl, pathlib, sys
sys.path.insert(0, sys.argv[5])
import helper_generation as g
marker = pathlib.Path(sys.argv[1])
real = g.fcntl.flock
def signal_lock(fd, op):
    if op == fcntl.LOCK_SH:
        marker.write_text("waiting")
    return real(fd, op)
g.fcntl.flock = signal_lock
g.launch("batch", pathlib.Path(sys.argv[2]), pathlib.Path(sys.argv[3]), sys.argv[4])
"""
        with contextlib.ExitStack() as cleanup:
            try:
                process = subprocess.Popen([sys.executable, "-c", code, str(attempt), str(self.selector),
                                            str(self.releases), self._launch_command()[-1],
                                            str(Path(g.__file__).resolve().parent)], env=env,
                                           stdout=subprocess.PIPE, stderr=subprocess.PIPE, text=True)
                cleanup.callback(self._reap_fixture_child, process)
                self._wait_for_file(attempt, process)
                self.assertFalse(selected.exists())
                g.write_record(self.selector, new, old)
            finally:
                os.close(lease_fd)
            _, stderr = process.communicate(timeout=5)
            self.assertEqual(process.returncode, 0, stderr)
            self.assertEqual(selected.read_text(), NEW)

    def test_execed_helper_retains_shared_lease_until_process_exit(self):
        old, _ = self._prepare_process_generations()
        started, release = self.root / "started", self.root / "release"
        env = os.environ.copy()
        env["FC_HELPER_STARTED"] = str(started)
        env["FC_HELPER_RELEASE"] = str(release)
        env["FC_OFFSITE_BATCH_ACTIVE_TIMEOUT"] = "75m"
        with contextlib.ExitStack() as cleanup:
            process = subprocess.Popen(self._launch_command(), env=env, stdout=subprocess.PIPE,
                                       stderr=subprocess.PIPE, text=True)
            cleanup.callback(self._reap_fixture_child, process)
            try:
                self._wait_for_file(started, process)
                with g.lease_path(self.selector).open("r+") as lease:
                    with self.assertRaises(BlockingIOError):
                        fcntl.flock(lease, fcntl.LOCK_EX | fcntl.LOCK_NB)
            finally:
                release.write_text("finish")
            _, stderr = process.communicate(timeout=5)
            self.assertEqual(process.returncode, 0, stderr)
            lease_fd = g.acquire_generation_exclusive(self.selector)
            os.close(lease_fd)

    def test_batch_retries_after_every_deploy_that_cancels_it(self):
        self._prepare_process_generations()
        attempts = self.root / "attempts"
        generations = {}
        # Both releases report a deploy cancellation; NEW completes on its second attempt.
        for source, finished_at in ((OLD, 99), (NEW, 3)):
            binary = self.releases / source / "fcd"
            binary.chmod(0o755)
            binary.write_text("#!" + sys.executable + "\nimport os, sys\n"
                              "assert os.environ['FC_OFFSITE_BATCH_RETRY_ON_DEPLOY_CANCEL'] == '1'\n"
                              f"with open({str(attempts)!r}, 'a+') as f:\n"
                              f"    f.write({source!r} + '\\n'); f.seek(0); count = len(f.readlines())\n"
                              f"sys.exit(0 if count >= {finished_at} else 75)\n")
            binary.chmod(0o555)
            generations[source] = {"source": source, "sha256": g.sha256(binary)}
        old, new = generations[OLD], generations[NEW]
        g.write_record(self.selector, old, None)

        def deploy_during_retry_delay(seconds):
            self.assertEqual(seconds, 30)
            with g.lease_path(self.selector).open("r+") as lease:
                fcntl.flock(lease, fcntl.LOCK_EX | fcntl.LOCK_NB)
                g.write_record(self.selector, new, old)

        with patch.dict(os.environ, {"FC_OFFSITE_BATCH_ACTIVE_TIMEOUT": "75m"}), \
                patch.object(g.time, "sleep", side_effect=deploy_during_retry_delay) as delay, \
                contextlib.redirect_stdout(io.StringIO()):
            self.assertEqual(g.launch_batch(self.selector, self.releases, self._launch_command()[-1]), 0)
        self.assertEqual(delay.call_count, 2)
        self.assertEqual(attempts.read_text().split(), [OLD, NEW, NEW])

    def test_pending_rollout_holds_new_launches_until_the_next_deploy_settles_it(self):
        old, new = self._prepare_process_generations()
        old_image = "localhost/firecontroller@sha256:" + "b" * 64
        new_image = "localhost/firecontroller@sha256:" + "d" * 64
        h._begin_helper_rollout_locked(self.selector, self.releases, OLD, old_image, NEW, new["sha256"], new_image)
        self.assertEqual(self._record()["pending"]["candidate"], new)
        result = subprocess.run(self._launch_command(), capture_output=True, text=True, timeout=5)
        self.assertEqual(result.returncode, 1, result.stderr)
        self.assertIn("held", result.stderr)
        with patch.object(h.subprocess, "run") as run:
            with self.assertRaisesRegex(h.DeployError, "pending"):
                h.prune_after_deploy(set(), self.releases, [], selector=self.selector)
            run.assert_not_called()
        live = {"spec": {"template": {"metadata": {"annotations": {"firecontroller.dev/source-commit": NEW}},
                                      "spec": {"containers": [{"name": "controller", "image": new_image}]}}}}
        with patch.object(h, "fence_deployment", return_value=live), patch.object(h, "verify"), \
                patch.object(h, "verify_pending_assets"), \
                patch.object(h, "resume_admission"), patch.object(h, "log"):
            self.assertEqual(h._settle_pending_rollout_locked(self.selector, self.releases), "candidate")
        self.assertEqual(self._record(), g.make_record(new, old))

    def _settle_unready_candidate(self, serving):
        """The deployment names the new release, whose pod never became ready.
        serving answers, per look, whether the previous release's pod still serves."""
        old, new = self._prepare_process_generations()
        images = {OLD: "localhost/firecontroller@sha256:" + "b" * 64, NEW: "localhost/firecontroller@sha256:" + "d" * 64}
        h._begin_helper_rollout_locked(self.selector, self.releases, OLD, images[OLD], NEW, new["sha256"], images[NEW])

        def template(source, **labels):
            return {"metadata": {"annotations": {"firecontroller.dev/source-commit": source}, "labels": {"app": "fc", **labels}},
                    "spec": {"containers": [{"name": "controller", "image": images[source]}]}}

        live = {"metadata": {"generation": 1, "annotations": {"firecontroller.dev/rollout-fence": "active"}},
                "status": {"observedGeneration": 1},
                "spec": {"selector": {"matchLabels": {"app": "fc"}}, "template": template(NEW)}}
        looks, paused = iter(serving), []

        def read(*args):
            if args[1] == "deployment":
                return json.loads(json.dumps(live))
            if args[1] == "replicasets":
                self.assertTrue(live["spec"].get("paused"))
                return {"items": [{"spec": {"replicas": 1, "template": template(source, **{"pod-template-hash": source[:5]})}}
                                  for source in (NEW, OLD)]}
            return {"items": [{"metadata": {}, "status": {"phase": "Running", "containerStatuses": [
                {"name": "controller", "ready": next(looks), "imageID": images[OLD]}]}}]}

        def patch_live(command, **_):
            operations = json.loads(command[-1])
            self.assertEqual(operations[0], {"op": "test", "path": "/metadata/annotations/firecontroller.dev~1rollout-fence",
                                             "value": "active"})
            for operation in operations[1:]:
                field = operation["path"].removeprefix("/spec/")
                if operation["op"] == "remove":
                    del live["spec"][field]
                else:
                    live["spec"][field] = operation["value"]
            paused.append(live["spec"].get("paused", False))

        def ready(source, _):
            if source == NEW:
                raise h.DeployError("running controller is not the deployed image")

        with patch.object(h, "fence_deployment", side_effect=lambda: read("get", "deployment")), \
                patch.object(h, "kubectl_json", side_effect=read), patch.object(h.subprocess, "run", side_effect=patch_live), \
                patch.object(h, "verify_when_ready", side_effect=ready), \
                patch.object(h, "resume_admission") as resume, patch.object(h, "log"):
            try:
                outcome = h._settle_pending_rollout_locked(self.selector, self.releases)
            except h.DeployError:
                outcome = None
        self.assertEqual(resume.called, outcome is not None)
        self.assertEqual(self._record()["pending"] is None, outcome is not None)
        return outcome, paused, live["spec"]["template"] == template(OLD)

    def test_a_release_that_never_started_gives_way_to_the_one_still_serving(self):
        self.assertEqual(self._settle_unready_candidate([True, True]), ("prior", [True, False], True))

    def test_the_old_release_never_returns_once_it_stopped_serving(self):
        # The new release may have migrated the database by then.
        self.assertEqual(self._settle_unready_candidate([False]), (None, [], False))

    def test_the_old_release_never_returns_when_it_stops_during_the_check(self):
        self.assertEqual(self._settle_unready_candidate([True, False]), (None, [True, False], False))

    def test_a_deploy_refuses_a_disk_it_would_nearly_fill(self):
        with tempfile.NamedTemporaryFile() as database:
            database.truncate(1000)
            disk = SimpleNamespace(total=100_000, free=15_000, used=85_000)
            with patch.object(h.shutil, "disk_usage", return_value=disk):
                h.require_free_space(("/",), 1000, Path(database.name))
                with self.assertRaisesRegex(h.DeployError, "not enough free space"):
                    h.require_free_space(("/",), 1001, Path(database.name))

    def test_rollback_waits_for_execed_helper_then_selects_previous(self):
        old, new = self._prepare_process_generations()
        g.write_record(self.selector, new, old)
        started, release = self.root / "rollback-started", self.root / "rollback-release"
        waiting = self.root / "rollback-waiting-for-lease"
        env = os.environ.copy()
        env["FC_HELPER_STARTED"] = str(started)
        env["FC_HELPER_RELEASE"] = str(release)
        # Keep a lock regression from holding the test interpreter open.
        rollback_probe = """
import json, sys
from pathlib import Path
import helper_generation as generation

selector, releases, phase_lock, waiting = map(Path, sys.argv[1:5])
old, new = map(json.loads, sys.argv[5:])
acquire = generation.acquire_generation_exclusive

def observe_exclusive_attempt(*args):
    waiting.touch()
    return acquire(*args)

generation.acquire_generation_exclusive = observe_exclusive_attempt
print(json.dumps(generation.rollback_previous(selector, releases, phase_lock,
    expected_current=new, expected_previous=old)))
"""

        def reap(child):
            if child.poll() is None:
                child.kill()
            child.communicate(timeout=5)

        with contextlib.ExitStack() as cleanup:
            process = subprocess.Popen(self._launch_command(), env=env, stdout=subprocess.PIPE,
                                       stderr=subprocess.PIPE, text=True)
            cleanup.callback(reap, process)
            self._wait_for_file(started, process)
            worker = subprocess.Popen(
                [sys.executable, "-c", rollback_probe, str(self.selector), str(self.releases),
                 str(self.phase_lock), str(waiting), json.dumps(old), json.dumps(new)],
                cwd=Path(g.__file__).resolve().parent,
                stdout=subprocess.PIPE, stderr=subprocess.PIPE, text=True,
            )
            cleanup.callback(reap, worker)
            self._wait_for_file(waiting, worker)
            time.sleep(0.05)
            self.assertIsNone(worker.poll(), "rollback completed while helper held its lease")
            self.assertEqual(self._record()["current"], new)
            release.write_text("finish")
            _, stderr = process.communicate(timeout=5)
            self.assertEqual(process.returncode, 0, stderr)
            stdout, stderr = worker.communicate(timeout=5)
            self.assertEqual(worker.returncode, 0, stderr)
            self.assertEqual(json.loads(stdout), old)
            self.assertEqual(self._record()["current"], old)


class InstanceHealthMode(unittest.TestCase):
    def test_plain_deploy_keeps_or_enables_health_and_refuses_missing_files(self):
        on = ["--data-dir", "/data", "--health-push-url-file", "/operator/health-push.url"]
        self.assertEqual(h.instance_health_mode(None, ["--data-dir", "/data"], True), "enable")
        self.assertIsNone(h.instance_health_mode(None, ["--data-dir", "/data"], False))
        self.assertEqual(h.instance_health_mode(None, on, True), "enable")
        self.assertEqual(h.instance_health_mode("disable", on, False), "disable")
        for requested, args in ((None, on), ("enable", [])):
            with self.assertRaises(h.DeployError):
                h.instance_health_mode(requested, args, False)


class MergeGateMode(unittest.TestCase):
    def test_gate_is_explicit_kept_and_refuses_missing_files(self):
        on = ["--data-dir", "/data", "--merge-gate-config", "/operator/merge-gate.json"]
        self.assertIsNone(h.merge_gate_mode(None, ["--data-dir", "/data"], True))
        self.assertIsNone(h.merge_gate_mode(None, on, True))
        self.assertEqual(h.merge_gate_mode("enable", [], True), "enable")
        self.assertEqual(h.merge_gate_mode("disable", on, False), "disable")
        for requested, args in ((None, on), ("enable", [])):
            with self.assertRaises(h.DeployError):
                h.merge_gate_mode(requested, args, False)


class Snapshots(unittest.TestCase):
    def test_snapshot_only_cleans_its_own_partial_directories(self):
        with tempfile.TemporaryDirectory() as d:
            root, source = Path(d) / "snapshots", Path(d) / "fixture.sqlite"
            with contextlib.closing(sqlite3.connect(source)) as db:
                db.execute("CREATE TABLE t(v)")
            other = root / ".operator-repair.partial"
            other.mkdir(parents=True)
            note = other / "notes"
            note.write_text("operator")
            old = root / ".20261118T010000Z-aaaaaaaa.partial"
            old.mkdir()
            h.snapshot(source, root, "20261118T020000Z-bbbbbbbb")
            self.assertFalse(old.exists())
            self.assertEqual(note.read_text(), "operator")
            link = root / ".20261118T030000Z-unknown.partial"
            link.symlink_to(other)
            h.snapshot(source, root, "20261118T040000Z-cccccccc")
            self.assertTrue(link.is_symlink())
            self.assertEqual(note.read_text(), "operator")


    def test_snapshot_past_its_time_limit_keeps_the_previous_one(self):
        with tempfile.TemporaryDirectory() as d:
            source, root = Path(d) / "live.sqlite", Path(d) / "snapshots"
            with contextlib.closing(sqlite3.connect(source)) as live:
                live.execute("CREATE TABLE t(v)")
                live.executemany("INSERT INTO t VALUES(?)", ((b"x" * 4000,) for _ in range(1000)))
                live.commit()
            h.snapshot(source, root, "s1")
            with patch.object(h.time, "monotonic", side_effect=[0, 1, h.SNAPSHOT_COPY_TIMEOUT_SECONDS]):
                with self.assertRaisesRegex(h.DeployError, "snapshot copy exceeded"):
                    h.snapshot(source, root, "s2")
            self.assertEqual([p.name for p in root.iterdir()], ["s1"])

    def test_snapshot_callback_deadline_preserves_previous_completion(self):
        for expires in (False, True):
            with self.subTest(expires=expires), tempfile.TemporaryDirectory() as d:
                root = Path(d)
                previous = root / "20261118T000000Z-aaaaaaaa"
                previous.mkdir()
                (previous / "firecontroller.sqlite").write_bytes(b"prior fixture")
                (previous / ".snapshot-complete").touch()
                source, destination = Mock(), Mock()
                deadline = 10 + h.SNAPSHOT_COPY_TIMEOUT_SECONDS

                def backup(dst, *, pages, progress, sleep):
                    self.assertIs(dst, destination)
                    self.assertGreater(pages, 0)
                    self.assertGreater(sleep, 0)
                    progress(sqlite3.SQLITE_OK, 1, 2)
                    progress(sqlite3.SQLITE_DONE, 0, 2)

                source.backup.side_effect = backup

                def connect(path, **options):
                    if options.get("uri"):
                        return source
                    Path(path).write_bytes(b"completed fixture")
                    return destination

                clock = [10, deadline - 1, deadline if expires else deadline - 1]
                label = "20261118T010000Z-bbbbbbbb"
                with (patch.object(h.sqlite3, "connect", side_effect=connect),
                      patch.object(h.time, "monotonic", side_effect=clock)):
                    if expires:
                        with self.assertRaisesRegex(h.DeployError, "snapshot copy exceeded"):
                            h.snapshot(root / "source.sqlite", root, label, keep=1)
                        self.assertEqual(set(root.iterdir()), {previous})
                        self.assertEqual((previous / "firecontroller.sqlite").read_bytes(), b"prior fixture")
                    else:
                        target = h.snapshot(root / "source.sqlite", root, label, keep=2)
                        self.assertEqual(target.read_bytes(), b"completed fixture")
                        self.assertTrue((target.parent / ".snapshot-complete").is_file())
                source.close.assert_called_once()
                destination.close.assert_called_once()

    def test_snapshot_finishes_while_another_connection_writes(self):
        with tempfile.TemporaryDirectory() as d:
            source = Path(d) / "live.sqlite"
            with contextlib.closing(sqlite3.connect(source)) as live:
                live.execute("PRAGMA journal_mode=WAL")
                live.execute("CREATE TABLE t(v)")
                live.executemany("INSERT INTO t VALUES(?)", ((b"x" * 4000,) for _ in range(1000)))
                live.commit()
                clock, writes = [0.0], []

                def tick():
                    # One committed write between any two steps of the copy.
                    clock[0] += 1
                    writes.append(1)
                    live.execute("UPDATE t SET v=? WHERE rowid=1", (b"y" * 4000,))
                    live.commit()
                    return clock[0]

                with patch.object(h.time, "monotonic", side_effect=tick):
                    copy = h.snapshot(source, Path(d) / "snapshots", "s1")
            self.assertGreater(len(writes), 3)
            with contextlib.closing(sqlite3.connect(copy)) as db:
                self.assertEqual(db.execute("PRAGMA quick_check").fetchone(), ("ok",))
                self.assertEqual(db.execute("SELECT count(*) FROM t").fetchone(), (1000,))

    def test_snapshot_copies_live_rows_from_literal_path_and_keeps_two(self):
        with tempfile.TemporaryDirectory() as d:
            d = Path(d)
            live_dir = d / "live state 100%25"
            live_dir.mkdir()
            live = live_dir / "live.sqlite"
            c = sqlite3.connect(live)
            c.execute("PRAGMA journal_mode=WAL")
            c.execute("CREATE TABLE t(x)")
            c.execute("INSERT INTO t VALUES (1),(2)")
            c.commit()  # keep the writer open, as the daemon does
            root = d / "snapshots"
            for label in ["20261118T010000Z-aaaaaaaa", "20261118T020000Z-bbbbbbbb", "20261118T030000Z-cccccccc"]:
                path = h.snapshot(live, root, label)
            c.close()
            self.assertEqual(sorted(p.name for p in root.iterdir()), ["20261118T020000Z-bbbbbbbb", "20261118T030000Z-cccccccc"])
            # A copy cut off by a killed deploy is neither kept nor counted.
            (root / ".20261118T040000Z-dddddddd.partial").mkdir()
            with patch.object(h, "prune_snapshots", side_effect=AssertionError), \
                    self.assertRaises(sqlite3.OperationalError):
                h.snapshot(root / "missing.sqlite", root, "20261118T050000Z-eeeeeeee")
            self.assertEqual(sorted(p.name for p in root.iterdir()), ["20261118T020000Z-bbbbbbbb", "20261118T030000Z-cccccccc"])
            s = sqlite3.connect(path)
            self.assertEqual(s.execute("SELECT count(*) FROM t").fetchone()[0], 2)
            s.close()
            self.assertEqual(oct(path.stat().st_mode & 0o777), "0o600")


    def test_snapshot_retains_the_new_copy_after_clock_rollback_and_leaves_other_folders(self):
        with tempfile.TemporaryDirectory() as d:
            root = Path(d) / "snapshots"
            kept = root / "before-manual-repair"
            kept.mkdir(parents=True)
            (kept / "firecontroller.sqlite").write_bytes(b"operator copy")
            live = Path(d) / "source.sqlite"
            with contextlib.closing(sqlite3.connect(live)) as opening:
                opening.execute("CREATE TABLE samples(value INTEGER)")
                opening.execute("INSERT INTO samples VALUES (1)")
                opening.commit()
                old = h.snapshot(live, root, "20261118T030000Z-33333333")
                newest = h.snapshot(live, root, "20261118T040000Z-44444444")
                opening.execute("INSERT INTO samples VALUES (2)")
                opening.commit()
                backdated = h.snapshot(live, root, "20261118T020000Z-22222222", keep=2)
            self.assertFalse(old.parent.exists())
            self.assertTrue(newest.is_file())
            self.assertEqual((kept / "firecontroller.sqlite").read_bytes(), b"operator copy")
            with contextlib.closing(sqlite3.connect(backdated)) as recovered:
                self.assertEqual(recovered.execute("SELECT count(*) FROM samples").fetchone(), (2,))


class ControllerOptionTests(unittest.TestCase):
    def test_option_value_is_not_a_timeout(self):
        def deployment(arguments):
            return {"spec": {"template": {"spec": {"containers": [
                {"name": "controller", "args": arguments},
            ]}}}}
        name = "schema-migration-timeout"
        self.assertIsNone(h.controller_option(deployment(["--data-dir", "--schema-migration-timeout"]), name))
        self.assertEqual(h.controller_option(deployment([
            "--data-dir", "--schema-migration-timeout", "-schema-migration-timeout=1m",
            "--schema-migration-timeout", "2m", "--", "--schema-migration-timeout", "3m",
        ]), name), "2m")
        with self.assertRaisesRegex(h.DeployError, "argument has no value"):
            h.controller_option(deployment(["--data-dir"]), name)
        with self.assertRaisesRegex(h.DeployError, "argument has no value"):
            h.controller_option(deployment(["--schema-migration-timeout"]), name)


class MigrationRehearsal(unittest.TestCase):
    def test_uses_the_pod_deadline_and_clears_a_killed_rehearsal(self):
        with tempfile.TemporaryDirectory() as d:
            root = Path(d)
            (root / "fc-migrate-killed").mkdir()
            (root / "operator-notes").mkdir()
            source = root / "snapshot.sqlite"
            source.write_bytes(b"synthetic")
            done = subprocess.CompletedProcess([], 0, '{"state":"migrated","quick_check":"ok","source_validation":"ok"}', "")
            for deadline, total in (("30s", "600s"), ("20m", "1200s")):
                with patch.object(h.subprocess, "run", return_value=done) as run:
                    h.rehearse_migration("/synthetic/fcd", source, work_root=root, domain_timeout=deadline)
                command = run.call_args.args[0]
                self.assertEqual(command[command.index("--domain-timeout") + 1], deadline)
                self.assertEqual(command[command.index("--timeout") + 1], total)
            self.assertEqual(sorted(p.name for p in root.iterdir()), ["operator-notes", "snapshot.sqlite"])

    def test_go_durations(self):
        for value, seconds in (("30s", 30), ("1h2m3.5s", 3723.5), ("1500ms", 1.5), ("+2m", 120)):
            self.assertAlmostEqual(h.duration_seconds(value), seconds)
        for value in ("", "30", "5 m", "m"):
            with self.subTest(value=value), self.assertRaises(h.DeployError):
                h.duration_seconds(value)


class Locks(unittest.TestCase):
    def test_deploy_only_lock_refuses_a_second_host_runner(self):
        with tempfile.NamedTemporaryFile() as lock:
            fcntl.flock(lock, fcntl.LOCK_EX)
            with self.assertRaisesRegex(h.DeployError, "another host deploy"):
                h.flock_wait(lock.name)
            fcntl.flock(lock, fcntl.LOCK_UN)
            with h.flock_wait(lock.name):
                pass


class HelperActivation(unittest.TestCase):
    def test_failed_rollout_keeps_old_helper_generation_and_never_activates_candidate(self):
        self.exercise_rollout({})

    def test_slow_schema_change_refuses_before_helpers_or_rollout(self):
        slow = {"state": "migrated", "schema_changed": "true", "schema_seconds": "6.5", "validate_seconds": "2.0"}
        install, run = self.exercise_rollout(slow, expect_refusal=True)
        install.assert_not_called()
        run.assert_not_called()
        install, _ = self.exercise_rollout(slow, extra=["--accept-migration-pause"])
        install.assert_called_once()

    def test_a_stopped_deploy_ends_its_rollout_and_opens_admission_at_once(self):
        """A real stop signal arrives while a real rollout process holds the drain."""
        real_run, started = subprocess.run, []
        rollout = "import os, pathlib, signal, sys, time; signal.signal(signal.SIGTERM, signal.SIG_IGN); " \
                  "pathlib.Path(sys.argv[2]).write_text(str(os.getpid())); os.kill(int(sys.argv[1]), signal.SIGTERM); time.sleep(60)"

        def drain_then_wait(command, **_):
            self.assertIn("--drain-seconds", command)
            started.append(time.monotonic())
            return real_run([sys.executable, "-c", rollout, str(os.getpid()), str(drained)], timeout=50)

        def resume():
            with self.assertRaises(ProcessLookupError):
                os.kill(int(drained.read_text()), 0)
            drained.unlink()

        with tempfile.TemporaryDirectory() as directory, patch.object(h, "resume_admission", side_effect=resume) as resumed, \
                patch.object(h, "verify_when_ready"), patch.object(h, "restore_review_catalog", return_value=False):
            drained = Path(directory) / "drained"
            previous = signal.signal(signal.SIGTERM, h.session_ended)
            try:
                self.exercise_rollout({}, stopped=drain_then_wait)
            finally:
                signal.signal(signal.SIGTERM, previous)
            self.assertFalse(drained.exists())
        resumed.assert_called_once_with()
        self.assertLess(time.monotonic() - started[0], 30)

    def exercise_rollout(self, rehearsal, expect_refusal=False, extra=(), stopped=None):
        def main_or_refusal(argv):
            try:
                return h.main(argv)
            except h.DeployError as refusal:
                return refusal

        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            phase = root / "phase.lock"
            phase.write_text("")
            os.chmod(phase, 0o600)
            selector = root / "operator" / "helper-generation.json"
            selector.parent.mkdir(mode=0o755)
            releases = root / "releases"
            releases.mkdir()
            old = releases / OLD
            old.mkdir()
            old_binary = old / "fcd"
            old_binary.write_bytes(b"verified old helper")
            old_binary.chmod(0o555)
            old_generation = {"source": OLD, "sha256": g.sha256(old_binary)}
            g.write_record(selector, old_generation, access_from=phase)
            candidate = root / "candidate-fcd"
            candidate.write_bytes(b"candidate helper")
            candidate.chmod(0o755)
            candidate_sha = h.sha256(candidate)
            (releases / NEW).mkdir()
            staged = releases / NEW / "fcd"
            staged.write_bytes(candidate.read_bytes())
            staged.chmod(0o555)
            image = "localhost/firecontroller@sha256:" + "d" * 64
            before = {"spec": {"template": {"metadata": {"annotations": {
                "firecontroller.dev/source-commit": OLD}}, "spec": {"containers": [
                    {"name": "controller", "image": image}]}}}}
            instance = root / "instance"
            instance.write_text("fixture-instance")
            snapshot = root / "snapshot"
            snapshot.write_bytes(b"snapshot")
            rollout = subprocess.CompletedProcess([], 1, "", "replacement outcome unknown")
            fence = patch.object(h, "fence_deployment", return_value=before) if stopped else \
                patch.object(h, "fence_deployment", side_effect=subprocess.CalledProcessError(1, "kubectl"))
            fence.start()
            self.addCleanup(fence.stop)

            with patch.object(h, "DEPLOY_LOCK", root / "deploy" / "deploy.lock"), \
                    patch.object(h, "PHASE_LOCK", phase), \
                    patch.object(h, "HELPER_SELECTOR", selector), \
                    patch.object(h, "HELPER_RELEASES", releases), \
                    patch.object(h, "HELPER_LAUNCHER", root / "operator" / "helper_generation.py"), \
                    patch.object(h, "INSTANCE_FILE", instance), patch.object(h, "URL", "https://fc.example.net"), \
                    patch.object(h, "_ensure_helper_generation_lease", return_value=root / "lease"), \
                    patch.object(h, "flock_wait", side_effect=lambda *args, **kwargs: contextlib.nullcontext(Mock(fileno=lambda: 10))), \
                    patch.object(h, "kubectl_json", return_value=before), \
                    patch.object(h, "snapshot", return_value=snapshot), \
                    patch.object(h, "rehearse_migration", return_value=rehearsal), \
                    patch.object(h, "_install_helpers_locked", return_value=[]) as install, \
                    patch.object(h, "verify") as verify, \
                    patch.object(h, "verify_assets") as verify_assets, \
                    patch.object(h, "_select_verified_helper_generation_locked") as activate, \
                    patch.object(h, "log"), \
                    patch.object(h.subprocess, "run", return_value=rollout, side_effect=stopped) as run, \
                    patch.object(h, "CREDENTIAL", root / "private-admin.token"):
                argv = ["--source", NEW, "--image", image, "--fcd", str(candidate), "--fcd-sha256", candidate_sha, *extra]
                result = main_or_refusal(argv)
            if expect_refusal:
                self.assertRegex(str(result), "online backfill")
                return install, run
            self.assertEqual(result, 1)
            if stopped:
                record = g.read_record(selector)
                self.assertEqual((record["current"], record["pending"]), (old_generation, None))
            if extra or stopped:
                return install, run
            self.assertEqual(g.read_record(selector)["current"], old_generation)
            self.assertEqual(g.read_record(selector)["pending"]["candidate"], {"source": NEW, "sha256": candidate_sha})
            activate.assert_not_called()
            verify.assert_not_called()
            verify_assets.assert_not_called()


class HelperCandidateDurability(unittest.TestCase):
    def test_syncs_the_candidate_before_publish_and_both_directory_entries_after(self):
        with tempfile.TemporaryDirectory() as d:
            root = Path(d)
            candidate = root / "candidate"
            candidate.write_bytes(b"fixture helper bytes")
            target = root / "releases" / NEW / "fcd"
            timeline = []
            real_sync, real_replace = h._fsync_path, os.replace

            def sync(path, *, directory=False):
                timeline.append(("sync", Path(path), directory))
                if len(timeline) == 1:
                    self.assertEqual(Path(path).read_bytes(), candidate.read_bytes())
                    self.assertFalse(target.exists())
                real_sync(path, directory=directory)

            def replace(source, destination):
                timeline.append(("replace", Path(destination)))
                self.assertEqual(Path(source), timeline[0][1])
                real_replace(source, destination)

            with patch.object(h, "_fsync_path", side_effect=sync), patch.object(h.os, "replace", side_effect=replace):
                h._stage_helper_binary(candidate, target, h.sha256(candidate))
            sync_operation, synced_path, is_directory = timeline[0]
            self.assertEqual(sync_operation, "sync")
            self.assertEqual(synced_path.parent, target.parent)
            self.assertFalse(is_directory)
            self.assertEqual(timeline[1:], [
                ("replace", target),
                ("sync", target.parent, True),
                ("sync", target.parent.parent, True),
            ])
            self.assertEqual(target.read_bytes(), candidate.read_bytes())

    def test_reusing_a_verified_candidate_syncs_binary_and_directories_without_replacing(self):
        with tempfile.TemporaryDirectory() as d:
            root = Path(d)
            target = root / NEW / "fcd"
            target.parent.mkdir()
            target.write_bytes(b"fixture helper bytes")
            target.chmod(0o555)
            with patch.object(h, "_fsync_path", wraps=h._fsync_path) as sync, patch.object(h.os, "replace") as replace:
                h._stage_helper_binary(target, target, h.sha256(target))
            self.assertEqual([record.args for record in sync.call_args_list],
                             [(target,), (target.parent,), (root,)])
            self.assertEqual([record.kwargs for record in sync.call_args_list],
                             [{}, {"directory": True}, {"directory": True}])
            replace.assert_not_called()


class ReviewCatalogCheck(unittest.TestCase):
    def switch(self, catalog, staged):
        """Prepare on the host, then the rename kubernetes.py does before it replaces the pod."""
        before = catalog.read_text() if catalog.exists() else None
        h.prepare_review_catalog(catalog, staged)
        self.assertEqual(catalog.read_text() if catalog.exists() else None, before)
        os.replace(staged, catalog)

    def test_switch_checked_catalog_with_or_without_a_previous_file(self):
        for present in (True, False):
            with self.subTest(present=present), tempfile.TemporaryDirectory() as d:
                catalog = Path(d) / "catalog.json"
                staged = catalog.with_name("catalog.json.next")
                previous = catalog.with_name("catalog.json.previous")
                database = Path(d) / "database"
                database.touch()
                if present:
                    catalog.write_text('{"label":"old"}')
                    catalog.chmod(0o640)
                staged.write_text('{"label":"new"}')
                staged.chmod(0o400)
                intent = h.catalog_switch_intent(catalog, staged)
                with patch.object(h, "DATA_DB", database):
                    self.switch(catalog, staged)
                # The daemon reads it with the live file's access, not the staged one's.
                self.assertEqual(catalog.stat().st_mode & 0o777, 0o640 if present else 0o600)
                self.assertEqual(catalog.read_text(), '{"label":"new"}')
                self.assertFalse(staged.exists())
                if present:
                    self.assertEqual(previous.read_text(), '{"label":"old"}')
                else:
                    self.assertFalse(previous.exists())
                self.assertTrue(h.restore_review_catalog(intent))
                self.assertEqual(staged.read_text(), '{"label":"new"}')
                self.assertEqual(catalog.exists(), present)
                if present:
                    self.assertEqual(catalog.read_text(), '{"label":"old"}')
                catalog.write_text('{"label":"operator edit"}')
                self.assertFalse(h.restore_review_catalog(intent))
                self.assertEqual(catalog.read_text(), '{"label":"operator edit"}')

    def deployment(self, args):
        return {"spec": {"template": {"spec": {
            "containers": [{"name": "controller", "args": args,
                            "volumeMounts": [{"name": "data", "mountPath": "/data"}, {"name": "op", "mountPath": "/operator"}]}],
            "volumes": [{"name": "data", "hostPath": {"path": "/host/data"}}, {"name": "op", "hostPath": {"path": "/host/operator"}}]}}}}

    def test_maps_the_catalog_to_its_host_path(self):
        self.assertEqual(h.host_review_catalog(self.deployment(["--review-catalog", "/operator/catalog.json"])),
                         Path("/host/operator/catalog.json"))
        self.assertIsNone(h.host_review_catalog(self.deployment(["--data-dir", "/data"])))
        with self.assertRaises(h.DeployError):
            h.host_review_catalog(self.deployment(["--review-catalog", "/elsewhere/catalog.json"]))

    def test_static_subpath_maps_a_file_mount_and_a_directory_mount(self):
        cases = [
            ("/operator/catalog.json", "current.json", "/operator/catalog.json", "/host/operator/current.json"),
            ("/operator", "configs", "/operator/catalog.json", "/host/operator/configs/catalog.json"),
        ]
        for mount_path, subpath, catalog, expected in cases:
            with self.subTest(mount_path=mount_path):
                deployment = self.deployment(["--review-catalog", catalog])
                mounts = deployment["spec"]["template"]["spec"]["containers"][0]["volumeMounts"]
                mounts[1].update(mountPath=mount_path, subPath=subpath)
                self.assertEqual(h.host_review_catalog(deployment), Path(expected))

    def test_deepest_mount_selects_the_visible_catalog_in_either_order(self):
        for reverse in (False, True):
            with self.subTest(reverse=reverse):
                deployment = self.deployment(["--review-catalog", "/data/catalog.json"])
                mounts = deployment["spec"]["template"]["spec"]["containers"][0]["volumeMounts"]
                mounts[1].update(mountPath="/data/catalog.json", subPath="current.json")
                if reverse:
                    mounts.reverse()
                self.assertEqual(h.host_review_catalog(deployment), Path("/host/operator/current.json"))

    def test_unsupported_deepest_mount_does_not_fall_back_to_host_parent(self):
        for mount_fields, error in (
            ({"subPathExpr": "catalog"}, "subPathExpr"),
            ({"subPath": "/configs"}, "invalid static subPath"),
            ({}, "not on a hostPath volume"),
        ):
            with self.subTest(mount_fields=mount_fields):
                deployment = self.deployment(["--review-catalog", "/data/configs/catalog.json"])
                spec = deployment["spec"]["template"]["spec"]
                mounts = spec["containers"][0]["volumeMounts"]
                mounts[1].update(mountPath="/data/configs", **mount_fields)
                if not mount_fields:
                    spec["volumes"][1] = {"name": "op", "configMap": {"name": "fixture"}}
                with self.assertRaisesRegex(h.DeployError, error):
                    h.host_review_catalog(deployment)

    def test_catalog_refuses_to_guess_unsupported_mount_subpaths(self):
        for mount_fields in ({"subPathExpr": "catalog"}, {"subPath": "/configs"}, {"subPath": 1}):
            with self.subTest(mount_fields=mount_fields):
                deployment = self.deployment(["--review-catalog", "/operator/catalog.json"])
                mounts = deployment["spec"]["template"]["spec"]["containers"][0]["volumeMounts"]
                mounts[1].update(mount_fields)
                with self.assertRaisesRegex(h.DeployError, "subPath"):
                    h.host_review_catalog(deployment)

    def test_catalog_spellings_share_positive_candidate_preflight(self):
        inside = "/operator/catalog.json"
        expected = Path("/host/operator/catalog.json")
        spellings = [
            ["--review-catalog", inside], ["--review-catalog=" + inside],
            ["-review-catalog", inside], ["-review-catalog=" + inside],
        ]
        fcd = Path("/synthetic/fcd")
        for args in spellings:
            with self.subTest(args=args), patch.object(h.subprocess, "run", return_value=SimpleNamespace(
                returncode=0, stdout='{"state":"ok"}', stderr=""
            )) as run:
                mapped = h.host_review_catalog(self.deployment(args))
                self.assertEqual(mapped, expected)
                self.assertIsNone(h.check_review_catalog(fcd, mapped))
                self.assertEqual(run.call_args.args[0], [str(fcd), "catalog-check", "--review-catalog", str(expected)])

    def test_last_catalog_option_controls_the_mapped_path(self):
        args = ["--review-catalog", "/operator/old.json", "--review-catalog=/operator/current.json"]
        self.assertEqual(h.host_review_catalog(self.deployment(args)), Path("/host/operator/current.json"))

    def test_a_rejected_catalog_stops_the_deploy(self):
        with tempfile.TemporaryDirectory() as d:
            fcd = Path(d) / "fcd"
            fcd.write_text("")
            fcd.chmod(0o755)
            self.assertIsNone(h.check_review_catalog(fcd, None))
            live = Path(d) / "catalog.json"
            live.write_text("live")
            fcd.write_text("#!/bin/sh\ngrep -q good \"$3\" && exit 0\necho invalid >&2; exit 1\n")
            with self.assertRaisesRegex(h.DeployError, "rejects the review catalog"):
                h.check_review_catalog(fcd, live)
            live.write_text("good")
            self.assertIsNone(h.check_review_catalog(fcd, live))
            staged = Path(d) / "catalog.json.next"
            staged.write_text("bad next")
            with self.assertRaisesRegex(h.DeployError, "catalog.json.next"):
                h.check_review_catalog(fcd, live)
            staged.write_text("good next")
            self.assertEqual(h.check_review_catalog(fcd, live), staged)
            self.switch(live, staged)
            self.assertEqual(live.read_text(), "good next")
            self.assertEqual((Path(d) / "catalog.json.previous").read_text(), "good")
            self.assertFalse(staged.exists())


class ReviewReplay(unittest.TestCase):
    def setUp(self):
        temporary = tempfile.TemporaryDirectory()
        self.addCleanup(temporary.cleanup)
        self.root = Path(temporary.name) / "replay"
        self.calls = []

    def replay(self, summary, accept=False, code=0):
        def run(command, **_):
            self.calls.append(command)
            Path(command[command.index("--results") + 1]).write_text("this build")
            return subprocess.CompletedProcess(command, code, summary if isinstance(summary, str) else json.dumps(summary), "reader failed")
        with patch.object(h.subprocess, "run", side_effect=run):
            return h.replay_reviews("fcd", "/copy", "/live/data", self.root, accept=accept)

    regressed = {"state": "regressed", "regression_count": 1,
                 "regressions": [{"channel": "hosted", "attempt": "review_attempt_1", "kind": "findings_lost", "detail": "2 of 6"}]}

    def test_a_worse_reading_stops_the_deploy_and_keeps_the_old_results(self):
        self.root.mkdir()
        (self.root / "deployed.json").write_text("live build")
        with self.assertRaisesRegex(h.DeployError, r"reads 1 retained .*review_attempt_1: findings_lost \(2 of 6\)"):
            self.replay(self.regressed)
        h.keep_replay_results(self.root)
        self.assertEqual((self.root / "deployed.json").read_text(), "live build")

    def test_an_accepted_or_clean_reading_becomes_the_next_baseline_only_after_rollout(self):
        self.assertTrue(self.replay(self.regressed, accept=True)["accepted"])
        self.assertFalse(self.replay({"state": "passed"})["accepted"])
        self.assertFalse((self.root / "deployed.json").exists())
        h.keep_replay_results(self.root)
        self.assertEqual((self.root / "deployed.json").read_text(), "this build")

    def test_an_unfinished_replay_stops_the_deploy_unless_accepted(self):
        for summary, code in (("", 0), ({"state": "mystery"}, 0), ({"state": "passed"}, 3)):
            with self.assertRaisesRegex(h.DeployError, "did not finish"):
                self.replay(summary, code=code)
            self.assertEqual(self.replay(summary, accept=True, code=code)["state"], "failed")
            self.assertFalse((self.root / "candidate.json").exists())

    def test_running_out_of_time_before_every_ending_is_said_plainly(self):
        fields = self.replay({"state": "passed", "skipped": 9, "skipped_polls": 6})
        self.assertIn("NOT EVERYTHING WAS CHECKED", fields["incomplete"])
        self.assertIn("how 3 reviews ended", fields["incomplete"])
        self.assertNotIn("incomplete", self.replay({"state": "passed", "skipped": 6, "skipped_polls": 6}))

    def test_the_replay_cannot_compete_with_the_live_controller(self):
        self.replay({"state": "passed"})
        command = self.calls[0]
        self.assertEqual(command[:3], ["systemd-run", "--quiet", "--scope"])
        limits = command[3:command.index("--")]
        self.assertLessEqual({"CPUWeight=1", "CPUQuota=50%", "IOWeight=1", "MemoryMax=1G"}, set(limits))
        self.assertEqual(command[command.index("--") + 1:command.index("--") + 3], ["fcd", "replay-reviews"])
        self.assertNotIn("--workers", command)

    def test_the_rehearsal_hands_over_the_migrated_copy(self):
        self.root.mkdir()
        snapshot = self.root / "snapshot"
        snapshot.write_bytes(b"database")
        done = subprocess.CompletedProcess([], 0, json.dumps({"state": "migrated", "quick_check": "ok", "source_validation": "ok"}), "")
        seen = []
        with patch.object(h.subprocess, "run", return_value=done):
            h.rehearse_migration("fcd", snapshot, work_root=self.root, on_copy=lambda copy: seen.append((copy / "firecontroller.sqlite").read_bytes()))
        self.assertEqual(seen, [b"database"])


FAKE_SERVICE = """#!/usr/bin/env python3
import http.server, json, os, pathlib, signal, sys, threading
mode = pathlib.Path(__file__).with_name("mode").read_text()
if mode == "refuses":
    sys.exit('{"error":{"code":"backup_invalid"}}')
class Handler(http.server.BaseHTTPRequestHandler):
    def do_GET(self):
        path = self.path
        body = {"/": '<title>Tools</title><meta property="og:title" content="Tools" /><script src="/assets/app.js"></script><link rel="stylesheet" href="/assets/app.css">', "/api/v1/instance": '{"instance_id":"instance_1"}',
                "/api/v1/projects": '{"items":[{"id":"project_1"}],"has_more":false}'}.get(path, "{}")
        known = path in ("/", "/readyz", "/assets/app.js", "/assets/app.css") or self.headers["Authorization"].startswith("Bearer fc_admin_")
        if path.endswith("/reviews/queue"):
            body = '{"items":[{"number":7},{"number":9}]}'
        self.send_response(500 if mode == "breaks" and path.endswith("/reviews/queue") else 200 if known else 401)
        self.end_headers()
        self.wfile.write(body.encode())
    def do_POST(self):
        request = json.loads(self.rfile.read(int(self.headers["Content-Length"])))
        session = request["session_id"]
        self.send_response(201)
        self.send_header("Set-Cookie", "fc-local-browser-" + session + "=secret; Path=/; HttpOnly")
        self.end_headers()
        self.wfile.write(json.dumps(dict(request, project_id="project_1", instance_id="instance_1",
                                         can_edit_presentation=False, expires_at="2030-01-01T00:00:00Z")).encode())
    def log_message(self, *_):
        pass
server = http.server.ThreadingHTTPServer(("127.0.0.1", 0), Handler)
threading.Thread(target=server.serve_forever, daemon=True).start()
signal.signal(signal.SIGTERM, lambda *_: os._exit(3 if mode == "untidy" else 0))
print(json.dumps({"event": "listening", "address": "127.0.0.1:%d" % server.server_port, "instance_id": "instance_1"}), flush=True)
while True:
    signal.pause()
"""


class TrialStart(unittest.TestCase):
    """The new release serves a copy of the live database once before it goes live."""

    LIVE = ["--data-dir", "/data", "--listen", "127.0.0.1:8081", "--review-catalog", "/operator/catalog.json",
            "--backup-destination", "/managed-backups", "--backup-interval", "1h", "--github-webhook-secret-file=/operator/secret",
            "--queue-sorting-writes=true", "--remote-mcp-origin", "https://fc.example.net", "--retention-dry-run"]
    WITHHELD = ["backup-destination", "backup-interval", "github-webhook-secret-file", "review-catalog"]

    def test_no_live_file_reaches_the_copy(self):
        self.assertEqual(h.trial_options(self.LIVE), (
            ["--queue-sorting-writes=true", "--remote-mcp-origin", "https://fc.example.net", "--retention-dry-run"], self.WITHHELD))

    def start(self, code=0, accept=""):
        answer = subprocess.CompletedProcess([], code, '{"reads": 17}', "it exited with 3")
        with patch.object(h.subprocess, "run", return_value=answer) as run:
            return h.start_trial("/new/fcd", Path("/copy"), self.LIVE, accept=accept), run.call_args.args[0]

    def test_the_copy_runs_sealed_and_gently_and_a_failure_stops_the_deploy(self):
        result, command = self.start()
        self.assertEqual((result["state"], result["reads"], result["withheld"]), ("passed", 17, self.WITHHELD))
        self.assertEqual(command[:len(h.COPY_SCOPE) + 2], [*h.COPY_SCOPE, "unshare", "--net"])
        self.assertFalse([part for part in command if "operator" in part or "managed-backups" in part])
        with self.assertRaisesRegex(h.DeployError, "live service unchanged.*it exited with 3"):
            self.start(code=1)
        accepted = self.start(code=1, accept="known slow page")[0]
        self.assertEqual((accepted["state"], accepted["failure_accepted_because"]), ("failed", "known slow page"))

    def trial(self, mode, browser_image="", binding=None):
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            (root / "fcd").write_text(FAKE_SERVICE)
            (root / "fcd").chmod(0o700)
            (root / "mode").write_text(mode)
            with contextlib.closing(sqlite3.connect(root / "firecontroller.sqlite")) as db, db:
                db.execute("CREATE TABLE credentials(id,principal_id,token_sha256,is_admin,revoked)")
            return trial_start.trial(root / "fcd", root, [], browser_image, binding)

    def test_it_must_start_answer_and_stop(self):
        result = self.trial("works")
        self.assertEqual((result["projects"], result["reads"]), (1, 6 + len(trial_start.PROJECT_READS)))
        for mode, reason in (("refuses", "while starting: it exited with 1 .*backup_invalid"),
                             ("breaks", "while answering: .*/reviews/queue answered 500"), ("untidy", "while stopping: it exited with 3")):
            with self.subTest(mode=mode), self.assertRaisesRegex(trial_start.TrialError, reason):
                self.trial(mode)

    def test_the_site_must_be_the_build_before_it_goes_live(self):
        built = b'<title>FireController</title><script src="/assets/app.js"></script><link rel="stylesheet" href="/assets/app.css">'
        answer = hashlib.sha256(b"{}").hexdigest()
        binding = {"source": "a" * 40, "index_sha256": page_digest(built), "assets": {"/assets/app.css": answer, "/assets/app.js": answer}}
        self.assertEqual(self.trial("works", binding=binding)["projects"], 1)
        for change, reason in (({"index_sha256": page_digest(built + b"<p>")}, "entry HTML differs"),
                               ({"assets": {**binding["assets"], "/assets/app.js": "0" * 64}}, "served asset bytes differ")):
            with self.subTest(reason=reason), self.assertRaisesRegex(trial_start.TrialError, "while answering: .*" + reason):
                self.trial("works", binding={**binding, **change})
        with patch.object(h.subprocess, "run", return_value=subprocess.CompletedProcess([], 0, "{}", "")) as run:
            h.start_trial("/new/fcd", Path("/copy"), self.LIVE, assets=Path("/stage/assets.json"))
        command = run.call_args.args[0]
        self.assertEqual(command[command.index("--assets") + 1], "/stage/assets.json")
        self.assertLess(command.index("--assets"), command.index("--", len(h.COPY_SCOPE)))

    def open_pages(self, answer):
        """The trial with a browser that gives this answer; returns the pages asked for too."""
        asked, real = [], subprocess.run

        def run(command, **options):
            if command[0] != "k3s":
                return real(command, **options)
            if "run" not in command:
                return subprocess.CompletedProcess(command, 0, "", "")
            source = next(part for part in command if "dst=/tmp/pages.json" in part).split("src=")[1].split(",")[0]
            asked.append(json.loads(Path(source).read_text()))
            return subprocess.CompletedProcess(command, 0 if answer else 1, json.dumps(answer), "no such image")
        with patch.object(trial_start.subprocess, "run", side_effect=run), \
                patch.object(trial_start, "WALK", h.HERE.parent / "pageshot" / "walk.mjs"):
            return self.trial("works", "pages@sha256:1"), asked[0]

    def test_trial_visits_every_project_page(self):
        reader = Mock()
        def get(path):
            return {
                "/": b'<script src="/assets/main.js"></script>',
                "/api/v1/instance": b'{"instance_id":"test"}',
                "/api/v1/projects": b'{"items":[{"id":"first"}],"has_more":true,"cursor":"a+b&c"}',
                "/api/v1/projects?cursor=a%2Bb%26c": b'{"items":[{"id":"second"}],"has_more":false}',
            }.get(path, b'{}')
        reader.get.side_effect = get
        self.assertEqual(trial_start.use(reader, "test"), {"first": [], "second": []})
        reader.get.side_effect = lambda path: get("/api/v1/projects") if "?cursor=" in path else get(path)
        with self.assertRaises(trial_start.TrialError):
            trial_start.use(reader, "test")

    def test_started_browser_must_complete(self):
        for result in (subprocess.CompletedProcess([], 3, "walk-started\n", ""),
                       subprocess.TimeoutExpired([], 60, output=b"walk-started\n")):
            with self.subTest(result=result), tempfile.TemporaryDirectory() as directory, \
                    patch.object(trial_start, "remove_browser"), \
                    patch.object(trial_start, "WALK", h.HERE.parent / "pageshot" / "walk.mjs"), \
                    patch.object(trial_start.subprocess, "run", return_value=result,
                                 side_effect=result if isinstance(result, Exception) else None):
                with self.assertRaisesRegex(trial_start.TrialError, "browser stopped"):
                    trial_start.open_pages(Mock(base="http://localhost"), "instance", {}, "browser", Path(directory))

    def test_browser_alarm_is_not_optional(self):
        with tempfile.TemporaryDirectory() as directory, patch.object(trial_start, "remove_browser"), \
                patch.object(trial_start, "WALK", h.HERE.parent / "pageshot" / "walk.mjs"), \
                patch.object(trial_start.subprocess, "run", side_effect=TimeoutError("deadline")):
            with self.assertRaisesRegex(TimeoutError, "deadline"):
                trial_start.open_pages(Mock(base="http://localhost"), "instance", {}, "browser", Path(directory))

    def test_a_browser_opens_the_pages_and_a_broken_one_stops_the_deploy(self):
        answer = {"opened": 11, "not_opened": 0, "slow": [], "broken": []}
        result, asked = self.open_pages(answer)
        self.assertEqual((result["pages"]["state"], result["pages"]["opened"]), ("passed", 11))
        self.assertEqual([page["path"] for page in asked["pages"]][-2:],
                         ["/projects/project_1/reviews/pulls/7", "/projects/project_1/reviews/pulls/9"])
        binding = asked["pages"][0]["binding"]
        self.assertRegex(binding["sessionID"], r"^[0-9a-f]{32}$")
        self.assertEqual(binding["projectID"], "project_1")
        self.assertEqual(asked["pages"][0]["cookie"], {"name": "fc-local-browser-" + binding["sessionID"], "value": "secret"})
        broken = [{"path": "/projects/project_1/reviews/pulls/7", "faults": ["Unreadable answer: The service returned invalid JSON."]}]
        with self.assertRaisesRegex(trial_start.TrialError, "1 of 11 pages could not use .*pulls/7.*invalid JSON"):
            self.open_pages({**answer, "broken": broken})
        # A browser that can't run says nothing about the release.
        self.assertEqual(self.open_pages(None)[0]["pages"]["state"], "not_run")

    def test_it_refuses_a_network_with_a_way_out(self):
        with patch.object(trial_start.socket, "if_nameindex", return_value=[(1, "lo"), (2, "eth0")]), \
                patch.object(trial_start.subprocess, "run") as run, \
                self.assertRaisesRegex(trial_start.TrialError, "eth0"):
            trial_start.require_sealed_network()
        run.assert_not_called()


class MigrationPause(unittest.TestCase):
    def test_only_schema_changes_count_and_exclude_revalidation(self):
        self.assertEqual(h.migration_pause_seconds({"schema_changed": "false", "schema_seconds": "9"}), 0.0)
        # The post-migration source check runs after the daemon serves.
        self.assertEqual(h.migration_pause_seconds({"schema_changed": "true", "schema_seconds": "1.5", "validate_seconds": "2.5"}), 1.5)
        with self.assertRaises(h.DeployError):
            h.migration_pause_seconds({"schema_changed": "true"})


class Prune(unittest.TestCase):
    def test_keeps_referenced_and_recent_helper_releases(self):
        import os, time
        from unittest import mock
        with tempfile.TemporaryDirectory() as d:
            d = Path(d)
            releases = d / "releases"
            names = [c * 40 for c in "abcde"]
            for i, n in enumerate(names):
                (releases / n).mkdir(parents=True)
                os.utime(releases / n, (time.time() - 100 + i, time.time() - 100 + i))
            unit = d / "60.conf"
            unit.write_text("ExecStart=/x/releases/" + names[0] + "/fcd backup-push-batch\n")
            listing = mock.Mock(returncode=0, stdout="REF TYPE DIGEST\nlocalhost/firecontroller@sha256:1 t sha256:1\nlocalhost/firecontroller@sha256:2 t sha256:2\ndocker.io/x t sha256:3\n")
            with mock.patch.object(h.subprocess, "run", return_value=listing) as run:
                out = h.prune_after_deploy({"sha256:1"}, releases, [unit],
                                           selector=d / "helper-generation.json")
            self.assertEqual(out, {"images_removed": 1, "helper_releases_removed": 2})
            self.assertEqual(sorted(p.name for p in releases.iterdir()), sorted([names[0], names[3], names[4]]))
            self.assertIn(["k3s", "ctr", "-n", "k8s.io", "images", "rm", "localhost/firecontroller@sha256:2"], [c.args[0] for c in run.call_args_list])

    def test_configured_releases_root_retains_wrapper_script_and_binary(self):
        launcher, selector = Path("/fixture/helper_generation.py"), Path("/fixture/selector.json")
        for releases in (Path("/fixture/releases"), Path("/fixture/helpers.v2+")):
            with self.subTest(releases=releases):
                script = releases / OLD / "publish-backup-health.py"
                binary = releases / NEW / "fcd"
                argv = ["/usr/bin/python3", str(script), "--fcd", str(binary),
                        "--sha256", "d" * 64,
                        "--extra=" + str(releases / ("c" * 40) / "config"),
                        str(releases.with_name(releases.name + "-other") / ("e" * 40) / "fcd"),
                        str(releases / ("F" * 40) / "config")]
                text = "[Service]\nExecStart=\nExecStart=" + " ".join(argv) + "\n"
                wrapped = g.render_dropin(text, "health", argv, launcher, selector, releases)
                self.assertEqual(g.referenced_sources(wrapped, launcher, selector, releases),
                                 {OLD, NEW, "c" * 40})

    def test_restore_proof_unit_rejects_explicit_configured_release_reference(self):
        launcher, selector = Path("/fixture/helper_generation.py"), Path("/fixture/selector.json")
        releases = Path("/fixture/helpers.v2+")
        head = f"[Service]\nExecStart=/usr/bin/python3 -I {launcher} restore-proof --selector {selector} --releases {releases} "
        self.assertEqual(g.referenced_sources(head + "/fixture/proof.py\n", launcher, selector, releases), set())
        for argument in (str(releases / OLD / "proof.py"),
                         "--script=" + str(releases / OLD / "proof.py")):
            with self.subTest(argument=argument), self.assertRaises(g.GenerationError):
                g.referenced_sources(head + argument + "\n", launcher, selector, releases)

    def test_restore_proof_unit_names_no_release(self):
        from unittest import mock
        root = Path("/var/lib/firecontroller/operator-offsite-v1")
        launcher, selector, releases = root / "helper_generation.py", root / "helper-generation.json", root / "releases"
        text = (h.HERE.parent / "restore-proof" / "firecontroller-restore-proof.service").read_text()
        self.assertEqual(h.helper_generation.referenced_sources(text, launcher, selector, releases), set())
        with tempfile.TemporaryDirectory() as d:
            d = Path(d)
            (d / "releases" / ("a" * 40)).mkdir(parents=True)
            unit = d / "firecontroller-restore-proof.service"
            unit.write_text(text.replace(str(root), str(d)))
            listing = mock.Mock(stdout="REF TYPE DIGEST\n")
            with mock.patch.object(h.subprocess, "run", return_value=listing):
                out = h.prune_after_deploy(set(), d / "releases", [unit], keep_recent=0,
                                           launcher=d / launcher.name, selector=d / selector.name)
            self.assertEqual(out, {"images_removed": 0, "helper_releases_removed": 1})
        for bad in (text.replace(" restore-proof ", " launch "),
                    text.replace("restore_proof.py", "releases/" + "b" * 40 + "/x.py"),
                    text + "ExecStartPost=/bin/true\n"):
            with self.assertRaises(h.helper_generation.GenerationError):
                h.helper_generation.referenced_sources(bad, launcher, selector, releases)


class SendRelease(unittest.TestCase):
    def send(self, receiver, stall):
        with tempfile.TemporaryDirectory() as work, contextlib.redirect_stdout(io.StringIO()) as output:
            image = Path(work) / "image.tar"
            image.write_bytes(bytes(2 << 20))  # more than a pipe holds
            with patch.object(deploy, "UPLOAD_STALL_SECONDS", stall):
                code = deploy.send_release([sys.executable, "-c", "import sys, time\n" + receiver], (image,))
        return code, output.getvalue()

    READY = "print('{\"event\": \"deploy_upload_ready\"}', flush=True)\n"

    def test_stalled_receiver_ends_the_upload(self):
        started = time.monotonic()
        code, output = self.send(self.READY + "time.sleep(60)", .3)
        self.assertLess(time.monotonic() - started, 20)
        self.assertNotEqual(code, 0)
        self.assertIn("deploy upload stalled for 0.3 s", output)

    def test_waits_before_and_after_the_upload_are_never_cut_off(self):
        code, output = self.send("time.sleep(1.2)\n" + self.READY + "assert len(sys.stdin.buffer.read()) == (2 << 20) + 1\n"
                                 "time.sleep(1.2)\nprint('rolled out', flush=True)", .8)
        self.assertEqual(code, 0, output)
        self.assertIn("rolled out", output)
        self.assertNotIn("stalled", output)


class RestoreProofInstall(unittest.TestCase):
    def test_stages_batch_queue_policy_with_the_proof_unit(self):
        def stage(command, stdout=None):
            if stdout is not None:
                source_file = command[-1].split(":", 1)[1]
                stdout.write((deploy.REPO / source_file).read_bytes())

        with tempfile.TemporaryDirectory() as tmp, patch.object(deploy, "run", side_effect=stage) as run:
            root = Path(tmp)
            deploy.install_restore_proof(["git"], NEW, root, ["ssh", "host"], "host", "/staged", "/custom")
            proof = (root / "restore-proof" / "firecontroller-restore-proof.service").read_text()
            self.assertIn("/custom/operator-offsite-v1/helper_generation.py restore-proof", proof)
            queue = (root / "restore-proof" / deploy.BATCH_QUEUE).read_text()
            self.assertIn("TimeoutStartSec=infinity", queue)
            self.assertIn("FC_OFFSITE_BATCH_ACTIVE_TIMEOUT=75m", queue)
            key = (root / "restore-proof" / deploy.BACKUP_KEY[1]).read_text()
            # The dash keeps a failed key copy from failing the batch.
            self.assertRegex(key, "(?m)^ExecStopPost=-/usr/bin/timeout --kill-after=30s 45m /usr/bin/python3 -I /custom/operator-offsite-v1/backup_key.py --tries 3$")
            self.assertRegex(key, "(?m)^TimeoutStopSec=46min$")
            self.assertNotIn("ExecStartPost=", key)
            # The batch's sandbox is read-only elsewhere, so statuses need this.
            self.assertRegex(key, "(?m)^ReadWritePaths=-/custom/operator-health$")
            timeout = (root / "restore-proof" / deploy.RESTORE_PROOF_TIMEOUT).read_text()
            self.assertEqual(timeout, "[Service]\nTimeoutStartSec=93900s\n")
            policy = (root / "restore-proof" / deploy.NEEDRESTART).read_text()
            self.assertIn("$nrconf{override_rc}{qr(^firecontroller-.+\\.service$)} = 0;", policy)

        scp = run.call_args_list[-2].args[0]
        self.assertIn(str(root / "restore-proof" / deploy.BATCH_QUEUE), scp)
        install = run.call_args.args[0][-1]
        first_install = install.index("install -d")
        self.assertLess(install.index("test -s /custom/operator-offsite-v1/google/offsite.json"), first_install)
        self.assertLess(install.index("test -d /custom/operator-offsite-v1/google/state"), first_install)
        installed_dropin = "/etc/systemd/system/firecontroller-offsite-batch.service.d/" + deploy.BATCH_QUEUE
        self.assertLess(install.index(installed_dropin), install.index("systemctl daemon-reload"))
        key_dropin = "/etc/systemd/system/firecontroller-offsite-batch.service.d/" + deploy.BACKUP_KEY[1]
        self.assertLess(install.index("/custom/operator-offsite-v1/backup_key.py"), install.index(key_dropin))
        self.assertLess(install.index(key_dropin), install.index("systemctl daemon-reload"))
        proof_dropin = "/etc/systemd/system/firecontroller-restore-proof.service.d/" + deploy.RESTORE_PROOF_TIMEOUT
        self.assertIn(str(root / "restore-proof" / deploy.RESTORE_PROOF_TIMEOUT), scp)
        self.assertLess(install.index(proof_dropin), install.index("systemctl daemon-reload"))
        self.assertIn(str(root / "restore-proof" / deploy.NEEDRESTART), scp)
        self.assertIn("/etc/needrestart/conf.d/" + deploy.NEEDRESTART, install)
        self.assertIn(str(root / "restore-proof" / deploy.DATABASE_COPIES), scp)
        self.assertIn("/etc/tmpfiles.d/" + deploy.DATABASE_COPIES, install)
        made = next(step for step in install.split(" && ") if step.startswith("install -d -m 0700 "))
        self.assertIn("/custom/database-copies", made.split())

    def test_database_copies_clear_after_two_days(self):
        with tempfile.TemporaryDirectory() as tmp:
            copies = Path(tmp) / "database-copies"
            copies.mkdir()
            policy = deploy.database_copies_policy(tmp)
            self.assertEqual(policy.splitlines()[-1], f"e {copies} - - - 2d")
            if not shutil.which("systemd-tmpfiles"):
                self.skipTest("systemd-tmpfiles is not installed")
            (copies / "today").mkdir()
            (copies / "today" / "firecontroller.db").write_text("copy")
            (Path(tmp) / "live.db").write_text("live")
            conf = Path(tmp) / deploy.DATABASE_COPIES

            def clean(text):
                conf.write_text(text)
                subprocess.run(["systemd-tmpfiles", "--clean", str(conf)], check=True, capture_output=True)

            clean(policy)
            self.assertTrue((copies / "today" / "firecontroller.db").exists())
            # File ages cannot be faked, so let a one-second limit pass instead.
            time.sleep(2.1)
            clean(policy.replace(" 2d", " 1s"))
            self.assertFalse((copies / "today" / "firecontroller.db").exists())
            self.assertTrue(copies.is_dir())
            self.assertTrue((Path(tmp) / "live.db").exists())


class DeployQueue(unittest.TestCase):
    def setUp(self):
        isolate_temporary_git_environment(self)

    def test_only_a_successful_run_is_a_candidate(self):
        tip, failed, green = ("%040d" % i for i in range(3))
        runs = [{"head_sha": tip, "conclusion": "cancelled"}, {"head_sha": failed, "conclusion": "failure"},
                {"head_sha": green, "conclusion": "success"}]
        proof = Mock(**{"github_reader.return_value.return_value": {"workflow_runs": runs}})
        proof.exact_develop_push_green = lambda c, _: True
        with patch.object(deploy.importlib.util, "spec_from_file_location"), \
                patch.object(deploy.importlib.util, "module_from_spec", return_value=proof), \
                patch.object(deploy, "gated_commits", return_value=[tip, failed, green]), \
                patch.object(deploy, "out", return_value="\n".join((tip, failed, green))), \
                contextlib.redirect_stdout(io.StringIO()):
            self.assertEqual(deploy.require_develop_ci(tip, SimpleNamespace(urgent=None, recover_crashloop=False)), green)
        self.assertIn("status=completed", proof.github_reader.return_value.call_args.args[0])

    def test_pinned_phase_ignores_inherited_git_repository_location(self):
        locations = dict.fromkeys((
            "GIT_DIR", "GIT_WORK_TREE", "GIT_INDEX_FILE", "GIT_COMMON_DIR",
            "GIT_OBJECT_DIRECTORY", "GIT_ALTERNATE_OBJECT_DIRECTORIES", "GIT_NAMESPACE",
        ), "synthetic-location")
        transport = {"GIT_SSH_COMMAND": "ssh -F synthetic-config", "PATH": "/synthetic/path",
                     "GIT_CONFIG_COUNT": "0"}
        pinned = {deploy.PINNED_ENV: NEW, deploy.WORK_ENV: "/synthetic/work"}
        command = ["python3", "/synthetic/worktree/tools/deploy/deploy.py"]
        for phase in ("build", "host", "postflight"):
            with self.subTest(phase=phase), patch.dict(os.environ, {**locations, **transport}, clear=True), \
                    patch.object(deploy.subprocess, "Popen") as popen, \
                    patch.object(deploy, "local_machine_lock") as machine:
                popen.return_value.wait.return_value = 7
                machine.return_value.run_held.return_value = 7
                self.assertEqual(deploy.run_phase(command, pinned, phase), 7)
                expected_env = {**transport, **pinned, deploy.PHASE_ENV: phase}
                if phase == "host":
                    popen.assert_called_once_with(command, env=expected_env)
                    machine.assert_not_called()
                else:
                    machine.return_value.run_held.assert_called_once_with(command, env=expected_env)
                    popen.assert_not_called()
                self.assertEqual(dict(os.environ), {**locations, **transport})

    def test_locked_pinned_phases_settle_child_before_unlock_when_turn_is_lost(self):
        machine = deploy.local_machine_lock()
        command = [sys.executable, "/synthetic/deploy.py"]
        pinned = {deploy.PINNED_ENV: NEW, deploy.WORK_ENV: "/synthetic/work"}
        for phase in ("build", "postflight"):
            with self.subTest(phase=phase), tempfile.TemporaryDirectory() as directory:
                path = Path(directory) / "heavy.lock"
                events = []
                child = Mock(pid=1234, returncode=None)

                def ended():
                    events.append("turn lost")
                    # Simulate the turn monitor interrupting only the lock holder,
                    # not the child or its process group.
                    signal.getsignal(signal.SIGTERM)(signal.SIGTERM, None)
                    return False

                def settle(owned, signum):
                    self.assertIs(owned, child)
                    self.assertEqual(signum, signal.SIGTERM)
                    with path.open("a") as contender:
                        with self.assertRaises(BlockingIOError):
                            fcntl.flock(contender, fcntl.LOCK_EX | fcntl.LOCK_NB)
                    events.append("child settled")
                    child.returncode = -signal.SIGTERM

                with patch.dict(os.environ, {
                        machine.ENV_PATH: str(path), machine.ENV_SWITCH: "on",
                        machine.ENV_RUNNER: "", machine.ENV_HOLDER: "", "CI": "false",
                }), patch.object(deploy, "local_machine_lock", return_value=machine), \
                        patch.object(machine.subprocess, "Popen", return_value=child), \
                        patch.object(machine, "_child_completion", return_value=contextlib.nullcontext(ended)), \
                        patch.object(machine, "_stop_owned", side_effect=settle):
                    with machine.held("test pinned phase", out=io.StringIO()):
                        self.assertEqual(deploy.run_phase(command, pinned, phase), 128 + signal.SIGTERM)
                        self.assertEqual(events, ["turn lost", "child settled"])
                    with path.open("a") as contender:
                        fcntl.flock(contender, fcntl.LOCK_EX | fcntl.LOCK_NB)

    def test_newest_green_skips_a_tip_whose_ci_has_not_passed(self):
        tip, running, green, older = "d" * 40, "c" * 40, "b" * 40, "a" * 40
        checked = []
        exact = lambda c: checked.append(c) or c != running
        self.assertEqual(deploy.newest_green([tip, running, green, older], {running, green, older}, exact), green)
        self.assertEqual(checked, [running, green])  # never trusts a listed run without the exact proof
        self.assertEqual(deploy.newest_green([tip, green], {green, tip}, exact), tip)
        self.assertIsNone(deploy.newest_green([tip, running], {running}, exact))

    def test_a_live_commit_is_not_rolled_out_again_unless_asked(self):
        def options(*argv, managed):
            with tempfile.TemporaryDirectory() as tmp:
                settings = Path(tmp) / "deploy.json"
                settings.write_text(json.dumps({"host": "root@host", "url": "https://fc.example.net", "instance_file": "/instance",
                                                "managed_coderabbit_cli": managed}))
                with patch.object(deploy, "require_clean_develop", return_value=NEW), \
                        patch.object(deploy, "deploy_queue", return_value=contextlib.nullcontext()), \
                        patch.object(deploy, "run_pinned", return_value=0) as pinned:
                    deploy.main(["--settings", str(settings), *argv])
            return pinned.call_args.args[0]
        # The saved setting describes the live image, so it asks for nothing new.
        saved = options(managed=True)
        self.assertTrue(saved.managed_coderabbit_cli)
        self.assertTrue(deploy.may_skip_rollout(saved))
        self.assertFalse(deploy.may_skip_rollout(options("--managed-coderabbit-cli", managed=False)))
        self.assertFalse(deploy.may_skip_rollout(options("--redeploy", managed=True)))
        # An older green commit than the live one is skipped as well, never rolled back to.
        a = SimpleNamespace(dry_run=False, settings_values={})
        with patch.object(deploy, "may_skip_rollout", return_value=True), \
                patch.object(deploy, "develop_after_wait", return_value=NEW), \
                patch.object(deploy, "read_live_source", return_value=OLD), \
                patch.object(deploy, "require_develop_ci", return_value=OLD), \
                patch.object(deploy, "already_live", side_effect=lambda source, live: source == live), \
                patch.object(deploy, "local_machine_lock", return_value=Mock(held=lambda _: contextlib.nullcontext())), \
                patch.object(deploy, "postflight_complete", return_value=True), \
                patch.object(deploy, "gated_commits", return_value=[NEW]) as gated, \
                patch.object(deploy, "run_phase") as phase, contextlib.redirect_stdout(io.StringIO()):
            self.assertEqual(deploy.run_pinned(a, NEW, [], Mock()), 0)
            # Without the newest commit's gate, "already live" would hide that it was not deployed.
            gated.return_value = [OLD]
            with self.assertRaisesRegex(SystemExit, "batch gate has not passed for " + NEW):
                deploy.run_pinned(a, NEW, [], Mock())
        phase.assert_not_called()

    def test_deploys_only_a_commit_with_green_ci_and_a_passed_gate(self):
        tip, green, older = "a" * 40, "b" * 40, "c" * 40
        runs = {"workflow_runs": [{"head_sha": c, "conclusion": "success"} for c in (tip, green, older)]}
        proof = SimpleNamespace(github_reader=lambda: lambda _: runs, exact_develop_push_green=lambda *_: True,
                                CANONICAL_REPOSITORY="o/r", CANONICAL_CI_WORKFLOW_ID=1)
        spec = SimpleNamespace(loader=Mock())
        with patch.object(deploy.importlib.util, "spec_from_file_location", return_value=spec), \
                patch.object(deploy.importlib.util, "module_from_spec", return_value=proof), \
                patch.object(deploy, "out", return_value="\n".join((tip, green, older))), \
                patch.object(deploy, "gated_commits") as gated, contextlib.redirect_stdout(io.StringIO()):
            ordinary = SimpleNamespace(urgent=None, recover_crashloop=False)
            for commits, chosen in (([older, tip], tip), ([older, green], green)):
                gated.return_value = commits
                self.assertEqual(deploy.require_develop_ci(tip, ordinary), chosen)
            gated.return_value = ["d" * 40]
            with self.assertRaisesRegex(SystemExit, "make batch-gate"):
                deploy.require_develop_ci(tip, ordinary)
            # The record stays on the machine that ran the gate.
            gated.return_value = []
            with self.assertRaisesRegex(SystemExit, "no batch gate is recorded on this machine"):
                deploy.require_develop_ci(tip, ordinary)
            recovery = SimpleNamespace(urgent=None, recover_crashloop=True)
            self.assertEqual(deploy.require_develop_ci(tip, recovery), tip)
            runs["workflow_runs"] = []
            with self.assertRaisesRegex(SystemExit, "CI has not passed"):
                deploy.require_develop_ci(tip, recovery)

    def test_urgent_deploy_takes_the_pushed_tip_and_records_what_it_skipped(self):
        tip = "a" * 40
        urgent = SimpleNamespace(urgent="sign-in is broken", recover_crashloop=False)
        proof = SimpleNamespace(github_reader=lambda: None)
        with tempfile.TemporaryDirectory() as state, \
                patch.object(deploy, "URGENT_LOG", Path(state) / "new" / "urgent.jsonl"), \
                patch.object(deploy.importlib.util, "spec_from_file_location", return_value=SimpleNamespace(loader=Mock())), \
                patch.object(deploy.importlib.util, "module_from_spec", return_value=proof), \
                patch.object(deploy, "gated_commits", return_value=[]) as gated, \
                contextlib.redirect_stdout(io.StringIO()) as output:
            proof.exact_develop_push_green = Mock(side_effect=OSError("GitHub is down"))
            self.assertEqual(deploy.require_develop_ci(tip, urgent), tip)
            self.assertIn("without a pass from: develop push CI, batch gate", output.getvalue())
            proof.exact_develop_push_green = Mock(return_value=True)
            gated.return_value = [tip]
            for _ in range(deploy.URGENT_KEEP):
                deploy.require_develop_ci(tip, urgent)
            entries = [json.loads(line) for line in deploy.URGENT_LOG.read_text().splitlines()]
            self.assertEqual(len(entries), deploy.URGENT_KEEP)
            self.assertEqual((entries[-1]["source"], entries[-1]["reason"], entries[-1]["skipped"]),
                             (tip, "sign-in is broken", []))
            deploy.URGENT_LOG.unlink()
            gated.return_value = []
            deploy.require_develop_ci(tip, urgent)
            self.assertEqual(json.loads(deploy.URGENT_LOG.read_text())["skipped"], ["batch gate"])
        with contextlib.redirect_stderr(io.StringIO()), self.assertRaises(SystemExit):
            deploy.main(["--urgent", " "])

    def test_after_the_wait_deploys_newest_develop_that_contains_this_one(self):
        with tempfile.TemporaryDirectory() as tmp:
            origin, clone = Path(tmp) / "origin.git", Path(tmp) / "clone"
            git = lambda *a, cwd=clone: subprocess.run(["git", "-c", "user.name=t", "-c", "user.email=t@t", *a], cwd=cwd, check=True, capture_output=True, text=True).stdout.strip()
            git("init", "-q", "--bare", "-b", "develop", str(origin), cwd=tmp)
            git("clone", "-q", str(origin), str(clone), cwd=tmp)
            commit = lambda: (git("commit", "-q", "--allow-empty", "-m", "c"), git("rev-parse", "HEAD"))[1]
            mine = commit()
            git("push", "-q", "origin", "HEAD:develop")
            with patch.object(deploy, "REPO", clone), contextlib.redirect_stdout(io.StringIO()):
                self.assertEqual(deploy.develop_after_wait(mine), mine)
                newer = commit()  # another thread pushed and deployed while this one waited
                git("push", "-q", "origin", "HEAD:develop")
                self.assertEqual(deploy.develop_after_wait(mine), newer)
                git("reset", "-q", "--hard", mine + "~0")
                git("commit", "-q", "--amend", "--allow-empty", "-m", "rewritten")
                git("push", "-q", "-f", "origin", "HEAD:develop")
                with self.assertRaisesRegex(SystemExit, "rewritten"):
                    deploy.develop_after_wait(newer)


    def test_ssh_queue_keeps_target_lock_until_session_closes(self):
        with tempfile.TemporaryDirectory() as tmp:
            a = SimpleNamespace(remote_root=tmp, data_root=tmp + "/data", host="fixture", ssh=["ssh", "fixture"])
            record = Path(a.data_root) / "operator-offsite-v1/helper-generation.json"
            popen = subprocess.Popen
            with patch.object(deploy.subprocess, "Popen",
                              side_effect=lambda args, **kw: popen(["sh", "-c", args[-1]], **kw)), \
                    contextlib.redirect_stdout(io.StringIO()):
                with deploy.deploy_queue(a) as ensure_queued:
                    ensure_queued()
                    h.require_rollout_record(record, a.rollout_record)
                    with (Path(tmp) / "deploy-queue.lock").open() as check:
                        with self.assertRaises(BlockingIOError):
                            fcntl.flock(check, fcntl.LOCK_EX | fcntl.LOCK_NB)
                with (Path(tmp) / "deploy-queue.lock").open() as check:
                    fcntl.flock(check, fcntl.LOCK_EX | fcntl.LOCK_NB)
                # Another deploy that finishes after the queue was joined wins.
                record.parent.mkdir(parents=True)
                record.write_text("first")
                with self.assertRaisesRegex(h.DeployError, "another deploy finished"):
                    h.require_rollout_record(record, a.rollout_record)
                with deploy.deploy_queue(a):
                    h.require_rollout_record(record, a.rollout_record)
                record.write_text("second")
                with self.assertRaisesRegex(h.DeployError, "another deploy finished"):
                    h.require_rollout_record(record, a.rollout_record)

    def test_skip_requires_equal_or_ancestor_revision(self):
        with tempfile.TemporaryDirectory() as tmp:
            repo = Path(tmp)
            git = ["git", "-C", str(repo), "-c", "user.name=t", "-c", "user.email=t@example.invalid"]
            subprocess.run(git + ["init", "-q"], check=True)

            def commit(message):
                subprocess.run(git + ["commit", "-qm", message, "--allow-empty"], check=True)
                return subprocess.check_output(git + ["rev-parse", "HEAD"], text=True).strip()

            base = commit("base")
            tip = commit("tip")
            live = commit("later")
            subprocess.run(git + ["checkout", "-q", "--detach", base], check=True)
            rewritten = commit("rewritten")
            with patch.object(deploy, "REPO", repo):
                for live_source, skip in ((tip, True), (live, True), (base, False),
                                          (rewritten, False), ("e" * 40, False), (None, False)):
                    with self.subTest(live=live_source):
                        self.assertEqual(deploy.already_live(tip, live_source), skip)

    def test_live_read_requires_ready_deployment_and_settled_helper(self):
        a = SimpleNamespace(host_settings={}, data_root="/srv/fc", ssh=["ssh", "fixture"], memory_limit="1536Mi")
        deployment = {
            "metadata": {"generation": 4},
            "status": {"observedGeneration": 4, "readyReplicas": 1, "updatedReplicas": 1, "replicas": 1},
            "spec": {"template": {
                "metadata": {"annotations": {"firecontroller.dev/source-commit": NEW}},
                "spec": {"containers": [{"name": "controller", "resources": {"limits": {"memory": "1536Mi"}}}]},
            }},
        }
        record = {"version": 1, "current": {"source": NEW}, "pending": None}
        with patch.object(deploy, "out", side_effect=[json.dumps(deployment), json.dumps(record)]):
            self.assertEqual(deploy.read_live_source(a), NEW)
        a.memory_limit = "2Gi"
        with patch.object(deploy, "out", side_effect=[json.dumps(deployment), json.dumps(record)]):
            self.assertIsNone(deploy.read_live_source(a))
        with (patch.object(deploy, "out", side_effect=[json.dumps(deployment), json.dumps(record)]),
              patch.object(deploy, "already_live", return_value=True) as ancestry,
              patch.object(deploy, "read_interrupted_sources") as interrupted):
            deploy.require_forward_ci_fallback(a, NEW)
        ancestry.assert_called_once_with(NEW, NEW)
        interrupted.assert_not_called()
        with (patch.object(deploy, "out", side_effect=[json.dumps(deployment), json.dumps({**record, "pending": {}})]),
              patch.object(deploy, "read_interrupted_sources", return_value=None)):
            with self.assertRaisesRegex(SystemExit, "exact live release could not be verified"):
                deploy.require_forward_ci_fallback(a, NEW)
        a.memory_limit = "1536Mi"
        for changed_record in ({**record, "pending": {}}, {**record, "current": {"source": OLD}}):
            with patch.object(deploy, "out", side_effect=[json.dumps(deployment), json.dumps(changed_record)]):
                self.assertIsNone(deploy.read_live_source(a))
        deployment["status"]["readyReplicas"] = 0
        with patch.object(deploy, "out", side_effect=[json.dumps(deployment), json.dumps(record)]):
            self.assertIsNone(deploy.read_live_source(a))
        with patch.object(deploy, "out", side_effect=subprocess.TimeoutExpired("ssh", 10)):
            self.assertIsNone(deploy.read_live_source(a))

    def test_ci_fallback_after_an_interrupted_deploy_contains_every_release_it_named(self):
        with tempfile.TemporaryDirectory() as tmp:
            repo = Path(tmp)
            git = ["git", "-C", tmp, "-c", "user.name=t", "-c", "user.email=t@example.invalid"]
            subprocess.run(git + ["init", "-q"], check=True)

            def commit():
                subprocess.run(git + ["commit", "-qm", "c", "--allow-empty"], check=True)
                return subprocess.check_output(git + ["rev-parse", "HEAD"], text=True).strip()

            old, between, candidate, newer = commit(), commit(), commit(), commit()
            a = SimpleNamespace(host_settings={}, data_root="/srv/fc", ssh=["ssh", "fixture"], memory_limit="1536Mi")
            deployment = {"spec": {"template": {"metadata": {"annotations": {"firecontroller.dev/source-commit": old}}}}}
            record = {"version": 1, "current": {"source": old}, "pending": {"candidate": {"source": candidate}}}

            def check(source, record):
                with patch.object(deploy, "REPO", repo), patch.object(deploy, "read_live_source", return_value=None), \
                        patch.object(deploy, "out", side_effect=[json.dumps(deployment), json.dumps(record)]):
                    deploy.require_forward_ci_fallback(a, source)

            check(candidate, record)
            check(newer, record)
            with self.assertRaisesRegex(SystemExit, "not proven to contain"):
                check(between, record)
            for unreadable in ({**record, "pending": None}, {**record, "pending": {}},
                               {**record, "current": {"source": "main"}}):
                with self.assertRaisesRegex(SystemExit, "could not be verified"):
                    check(newer, unreadable)

    def test_already_live_skips_build_and_host_phase_runs_outside_machine_lock(self):
        a = SimpleNamespace(dry_run=False, settings_values={})
        lock_script = deploy.REPO / "tools/ci/machine_lock.py"
        machine_lock = deploy.local_machine_lock()
        phases = []
        a.rollout_record = "c" * 64
        queued = Mock()
        with tempfile.TemporaryDirectory() as tmp:
            repo = Path(tmp) / "repo"
            git = ["git", "-C", str(repo), "-c", "user.name=t", "-c", "user.email=t@example.invalid"]
            subprocess.run(["git", "init", "-q", str(repo)], check=True)
            subprocess.run(git + ["commit", "-qm", "candidate", "--allow-empty"], check=True)
            source = subprocess.check_output(git + ["rev-parse", "HEAD"], text=True).strip()

            def check_ci(selected, _):
                self.assertEqual(selected, source)
                worktrees = subprocess.check_output(git + ["worktree", "list", "--porcelain"], text=True)
                self.assertEqual(sum(line.startswith("worktree ") for line in worktrees.splitlines()), 1)
                return selected

            def phase(command, pinned_env, name):
                require_ci.assert_called_once_with(source, a)
                self.assertEqual(pinned_env[deploy.PINNED_ENV], source)
                status = subprocess.check_output([sys.executable, str(lock_script), "status"], text=True)
                self.assertEqual(status.startswith("held: "), name == "build")
                if name == "host":
                    queued.assert_called_once()
                    self.assertEqual(pinned_env[deploy.ROLLOUT_RECORD_ENV], a.rollout_record)
                phases.append(name)
                return 0

            with patch.dict(os.environ, {
                machine_lock.ENV_PATH: str(Path(tmp) / "heavy.lock"),
                machine_lock.ENV_SWITCH: "on", machine_lock.ENV_RUNNER: "", "CI": "false",
            }), patch.object(deploy, "REPO", repo), \
                    patch.object(deploy, "local_machine_lock", return_value=machine_lock), \
                    patch.object(deploy, "develop_after_wait", return_value=source), \
                    patch.object(deploy, "may_skip_rollout", return_value=True), \
                    patch.object(deploy, "read_live_source", side_effect=[source, None]), \
                    patch.object(deploy, "postflight_complete", return_value=True), \
                    patch.object(deploy, "require_develop_ci", side_effect=check_ci) as require_ci, \
                    patch.object(deploy, "run_phase", side_effect=phase) as run_phase, \
                    contextlib.redirect_stdout(io.StringIO()):
                self.assertEqual(deploy.run_pinned(a, OLD, [], queued), 0)
                run_phase.assert_not_called()
                require_ci.assert_not_called()
                queued.assert_called_once()
                queued.reset_mock()
                self.assertEqual(deploy.run_pinned(a, OLD, [], queued), 0)
            require_ci.assert_called_once_with(source, a)
            self.assertEqual(phases, ["build", "host"])


class Postflight(unittest.TestCase):
    """A ready image is not proof that host units and this machine's follow-ups finished."""

    def options(self):
        return SimpleNamespace(host="root@host", ssh=["ssh", "root@host"], data_root="/data", remote_root="/deploy",
                               settings_values={})

    def test_already_live_source_without_receipts_runs_only_postflight(self):
        source = "a" * 40
        a = SimpleNamespace(dry_run=False, recover_crashloop=False, redeploy=False,
                            retention_mode=None, backup_max_bytes=None, backup_keep=None, remote_mcp_mode=None, instance_health_mode=None,
                            merge_gate_mode=None, page_picture_mode=None, tmp_size_limit=None, detach_coderabbit_mount=None)
        queued = Mock()
        with patch.object(deploy, "develop_after_wait", return_value=source), \
                patch.object(deploy, "read_live_source", return_value=source), \
                patch.object(deploy, "postflight_complete", side_effect=[False, True]), \
                patch.object(deploy, "run_postflight", return_value=0) as postflight, \
                patch.object(deploy, "require_develop_ci") as require_ci, \
                patch.object(deploy, "run_phase") as run_phase, \
                contextlib.redirect_stdout(io.StringIO()):
            self.assertEqual(deploy.run_pinned(a, source, [], queued), 0)
            postflight.assert_called_once_with(a, source, [], queued)
            self.assertEqual(deploy.run_pinned(a, source, [], queued), 0)
            postflight.assert_called_once()
        require_ci.assert_not_called()
        run_phase.assert_not_called()

    def test_receipts_record_only_finished_parts(self):
        source = "b" * 40
        with tempfile.TemporaryDirectory() as state, patch.object(deploy, "local_machine_lock") as machine, \
                patch.object(deploy.Path, "home", return_value=Path(state)):
            a = self.options()
            receipt = deploy.machine_postflight_receipt(a)
            with patch.object(deploy, "install_restore_proof", side_effect=subprocess.CalledProcessError(1, "ssh")), \
                    self.assertRaises(subprocess.CalledProcessError):
                deploy.postflight(a, source, Path(state), ["git"], "/deploy/x")
            self.assertFalse(receipt.exists())
            with patch.object(deploy, "install_restore_proof"), \
                    patch.object(deploy, "refresh_local_clients", return_value=False), \
                    contextlib.redirect_stdout(io.StringIO()):
                self.assertEqual(deploy.postflight(a, source, Path(state), ["git"], "/deploy/x"), 1)
            self.assertFalse(receipt.exists())
            with patch.object(deploy, "install_restore_proof"), \
                    patch.object(deploy, "refresh_local_clients", return_value=True):
                self.assertEqual(deploy.postflight(a, source, Path(state), ["git"], "/deploy/x"), 0)
                machine.return_value.held.assert_called_with("deploy.py local postflight " + source)
                machine.reset_mock()
                self.assertEqual(deploy.postflight(a, source, Path(state), ["git"], "/deploy/x",
                                                   machine_lock_held=True), 0)
                machine.assert_not_called()
            with patch.object(deploy, "out", return_value=source + "\n"):
                self.assertTrue(deploy.postflight_complete(a, source))
            machine.return_value.held.assert_called_with("deploy.py postflight check " + source, turn=False)
            a.settings_values["plugin"] = {"branch": "plugin"}
            with patch.object(deploy, "out", return_value=source):
                self.assertFalse(deploy.postflight_complete(a, source))
                with patch.object(deploy, "postflight", side_effect=SystemExit("host failed")), \
                        patch.object(deploy, "publish_plugin", side_effect=[False, True]) as publish:
                    for finished in (False, True):
                        with self.assertRaisesRegex(SystemExit, "host failed"):
                            deploy.finish_release(a, source, Path(state), ["git"])
                        self.assertEqual(deploy.postflight_complete(a, source), finished)
                    publish.assert_called_with(source, a.settings_values)
            with patch.object(deploy, "out", return_value="c" * 40):
                self.assertFalse(deploy.postflight_complete(a, source))
            with patch.object(deploy, "out", return_value=source):
                self.assertFalse(deploy.postflight_complete(SimpleNamespace(**{**vars(a), "host": "other"}), source))

    def test_plugin_receipt_names_the_configured_publication_target(self):
        source = "b" * 40
        a = self.options()
        step = deploy.PLUGIN_STEP
        a.settings_values.pop("plugin", None)
        disabled = deploy.machine_step(a, source, step)
        a.settings_values["plugin"] = {"branch": "plugin"}
        enabled = deploy.machine_step(a, source, step)
        self.assertNotEqual(disabled, enabled)
        self.assertNotEqual({"host": a.host, "source": source}, enabled)
        self.assertEqual(enabled, deploy.machine_step(a, source, step))
        a.settings_values["plugin"] = {"branch": "plugin", "remote": "origin"}
        self.assertEqual(enabled, deploy.machine_step(a, source, step))
        for plugin in ({"branch": "another"},
                       {"branch": "plugin", "remote": "another"},
                       {"branch": "plugin", "codex_account_plugin": "example-plugin"}):
            with self.subTest(plugin=plugin):
                a.settings_values["plugin"] = plugin
                self.assertNotEqual(enabled, deploy.machine_step(a, source, step))

    def test_a_receipt_stops_counting_when_another_host_moved_the_shared_clients(self):
        with tempfile.TemporaryDirectory() as state, patch.object(deploy, "local_machine_lock"), \
                patch.object(deploy.Path, "home", return_value=Path(state)), \
                patch.object(deploy, "out", side_effect=lambda command, **_: NEW if "root@first" in command else OLD):
            root = Path(state) / "clients"
            root.mkdir()
            settings = {"clients": {"root": str(root), "platforms": [deploy.local_platform()]}}
            first, second = (SimpleNamespace(host=host, ssh=["ssh", host], data_root="/data", settings_values=settings)
                             for host in ("root@first", "root@second"))

            def finish(a, source):
                (root / "current").unlink(missing_ok=True)
                (root / "current").symlink_to(source)
                deploy.record_machine_step(a, source)

            finish(first, NEW)
            self.assertTrue(deploy.postflight_complete(first, NEW))
            finish(second, OLD)
            self.assertTrue(deploy.postflight_complete(second, OLD))
            self.assertFalse(deploy.postflight_complete(first, NEW))
            finish(first, NEW)
            self.assertTrue(deploy.postflight_complete(first, NEW))
            # A receipt for one root says nothing about another.
            other = root.with_name("other")
            other.mkdir()
            (other / "current").symlink_to(NEW)
            moved = SimpleNamespace(**{**vars(first), "settings_values": {"clients": {**settings["clients"], "root": str(other)}}})
            self.assertFalse(deploy.postflight_complete(moved, NEW))
            # A machine this release has no clients for keeps its own selection.
            settings["clients"]["platforms"] = []
            (root / "current").unlink()
            (root / "current").symlink_to(OLD)
            self.assertTrue(deploy.postflight_complete(first, NEW))

    def test_host_receipt_is_the_last_install_step(self):
        commands = []

        def stage(command, stdout=None):
            if stdout is not None:
                stdout.write((deploy.REPO / command[-1].split(":", 1)[1]).read_bytes())
            else:
                commands.append(command)

        with tempfile.TemporaryDirectory() as tmp, patch.object(deploy, "run", side_effect=stage), \
                contextlib.redirect_stdout(io.StringIO()):
            deploy.install_restore_proof(["git"], NEW, Path(tmp), ["ssh", "host"], "host", "/staged", "/custom")
        steps = commands[-1][-1].split(" && ")
        self.assertTrue(steps[-1].startswith("mv /custom/" + deploy.HOST_POSTFLIGHT + ".tmp"))
        self.assertIn(NEW, steps[-2])


class DeploySettings(unittest.TestCase):
    def setUp(self):
        self.temporary = tempfile.TemporaryDirectory()
        self.addCleanup(self.temporary.cleanup)
        self.root = Path(self.temporary.name)

    def test_absent_file_keeps_reference_setup(self):
        self.assertEqual(deploy.load_settings(self.root / "missing.json"), {})

    def test_unknown_key_is_refused(self):
        path = self.root / "deploy.json"
        path.write_text('{"hots": "typo"}')
        with self.assertRaisesRegex(SystemExit, "hots"):
            deploy.load_settings(path)

    def test_host_settings_move_every_path(self):
        saved = {name: getattr(h, name) for name in ("DATA_DB", "SNAPSHOTS", "WORK", "REPLAY_DIR", "HELPER_RELEASES", "PHASE_LOCK", "HELPER_ROOT",
                                                     "HELPER_LAUNCHER", "HELPER_SELECTOR", "DEPLOY_LOCK", "INSTANCE_FILE", "CREDENTIAL",
                                                     "URL", "KUBECTL_COMMAND", "NAMESPACE", "DEPLOYMENT", "KUBECTL", "KEEP_SNAPSHOTS",
                                                     "HEALTH_HOST_FILES", "MERGE_GATE_HOST_FILES")}
        self.addCleanup(lambda: [setattr(h, name, value) for name, value in saved.items()])
        h.apply_settings({"data_root": "/srv/fc", "deploy_root": "/srv/deploy", "instance_file": "/srv/instance",
                          "url": "https://fc.example.net", "kubectl": ["kubectl", "--context", "x"], "namespace": "fc",
                          "deployment": "controller", "keep_snapshots": 4})
        self.assertEqual(h.DATA_DB, Path("/srv/fc/data/firecontroller.sqlite"))
        self.assertEqual(h.REPLAY_DIR, Path("/srv/fc/predeploy-replay"))
        self.assertEqual(h.PHASE_LOCK, Path("/srv/fc/operator-offsite-v1/coordination/phase.lock"))
        self.assertEqual(h.HELPER_SELECTOR, Path("/srv/fc/operator-offsite-v1/helper-generation.json"))
        self.assertEqual(h.DEPLOY_LOCK, Path("/srv/deploy/deploy.lock"))
        self.assertEqual(h.KUBECTL, ["kubectl", "--context", "x", "-n", "fc"])
        self.assertEqual((h.URL, h.DEPLOYMENT, h.KEEP_SNAPSHOTS), ("https://fc.example.net", "controller", 4))
        self.assertTrue(all(str(path).startswith("/srv/fc/") for path in h.HEALTH_HOST_FILES))
        with self.assertRaises(h.DeployError):
            h.apply_settings({"data_root": "relative"})
        with self.assertRaises(h.DeployError):
            h.apply_settings({"mystery": 1})

    def test_reference_defaults_unchanged(self):
        self.assertEqual(h.DATA_DB, Path("/var/lib/firecontroller/data/firecontroller.sqlite"))
        self.assertEqual(h.KUBECTL, ["k3s", "kubectl", "-n", "firecontroller"])
        self.assertIsNone(deploy.HOST)
        self.assertIsNone(h.URL)



class LocalClientRefresh(unittest.TestCase):
    def setUp(self):
        directory = tempfile.TemporaryDirectory()
        self.addCleanup(directory.cleanup)
        self.home = Path(directory.name).resolve(strict=True)
        self.root = self.home / ".local/lib/firecontroller"
        self.root.mkdir(parents=True)

    def release(self, name, age):
        path = self.root / name
        (path / "bin").mkdir(parents=True)
        os.utime(path, (time.time() - age, time.time() - age))
        return path

    def test_repin_moves_old_launchers_to_current(self):
        bin_dir = self.home / ".local/bin"
        bin_dir.mkdir(parents=True)
        pinned = bin_dir / "fcmcp-dot"
        pinned.write_text("#!/bin/sh\nexec %s/%s/bin/fcmcp --profile x \"$@\"\n" % (self.root, "b" * 40))
        pinned.chmod(0o755)
        other = bin_dir / "unrelated"
        other.write_text("%s/%s/bin/fc\n" % (self.root, "b" * 40))
        changed = deploy.repin_launchers(self.root, [bin_dir])
        self.assertEqual(changed, [str(pinned)])
        self.assertIn(str(self.root / "current/bin/fcmcp"), pinned.read_text())
        self.assertEqual(pinned.stat().st_mode & 0o777, 0o755)
        self.assertIn("b" * 40, other.read_text())

    def bundle(self, exit_code):
        """A built bundle whose fc records how it was called."""
        folder = self.home / deploy.CLIENT_BUNDLES
        folder.mkdir()
        archive = folder / ("firecontroller-%s.tar.gz" % deploy.local_platform())
        program = ("#!/bin/sh\nprintf '%%s\\n' \"$@\" >%s/called-$2\nexit %d\n" % (self.home, exit_code)).encode()
        with tarfile.open(archive, "w:gz") as out:
            info = tarfile.TarInfo("bin/fc")
            info.mode, info.size = 0o755, len(program)
            out.addfile(info, io.BytesIO(program))
        (folder / "manifest.json").write_text(json.dumps(
            {"source_revision": NEW, "bundles": [{"platform": deploy.local_platform(), "sha256": "d" * 64}]}))
        return archive

    def test_the_new_release_updates_this_machine_before_launchers_follow(self):
        (self.root / "current").symlink_to("b" * 40)
        settings = {"clients": {"root": str(self.root), "skills": [], "platforms": [deploy.local_platform()]}}
        for exit_code in (0, 1):
            with self.subTest(exit_code=exit_code), patch.object(deploy, "repin_launchers", return_value=[]) as repin, \
                    contextlib.redirect_stdout(io.StringIO()):
                archive = self.bundle(exit_code)
                self.assertEqual(deploy.refresh_local_clients(NEW, self.home, settings), exit_code == 0)
                self.assertEqual((self.home / "called-update").read_text().splitlines(),
                                 ["clients", "update", "--root", str(self.root), "--bundle", str(archive),
                                  "--sha256", "d" * 64, "--source", NEW, "--defer-prune"])
                prune = self.home / "called-prune"
                if exit_code == 0:
                    self.assertEqual(prune.read_text().splitlines(),
                                     ["clients", "prune", "--root", str(self.root), "--source", NEW])
                    prune.unlink()
                else:
                    self.assertFalse(prune.exists())
                self.assertEqual(repin.called, exit_code == 0)
                shutil.rmtree(archive.parent)

    def test_failed_skill_install_does_not_prune_local_releases(self):
        settings = {"clients": {"root": str(self.root), "platforms": [deploy.local_platform()]}}
        scope = {"client": "codex", "scope_root": str(self.home), "managed": True}
        calls = []
        for failure in (True, False):
            with self.subTest(failure=failure), \
                    patch.object(Path, "is_symlink", return_value=True), \
                    patch.object(Path, "read_text", return_value=json.dumps(
                        {"bundles": [{"platform": deploy.local_platform(), "sha256": "d" * 64}]})), \
                    patch.object(deploy.tempfile, "TemporaryDirectory") as temp, \
                    patch.object(deploy.tarfile, "open"), \
                    patch.object(deploy, "repin_launchers", return_value=[]), \
                    patch.object(deploy, "skill_scopes", return_value=[scope]), \
                    patch.object(deploy, "run", side_effect=lambda args: calls.append(args[2])), \
                    patch.object(deploy.subprocess, "run", side_effect=lambda *args, **kwargs: (
                        calls.append("skills") or SimpleNamespace(returncode=int(failure), stderr="fixture"))):
                temp.return_value.__enter__.return_value = str(self.home / "work")
                calls.clear()
                self.assertEqual(deploy.refresh_local_clients(NEW, self.home, settings), not failure)
                self.assertEqual(calls, ["update", "skills"] if failure else ["update", "skills", "prune"])

    def test_only_an_installed_and_offered_platform_is_refreshed(self):
        offered = {"clients": {"root": str(self.root)}}
        none = {"clients": {"root": str(self.root), "platforms": []}}
        with patch.object(deploy, "run") as run, contextlib.redirect_stdout(io.StringIO()):
            deploy.prepare_local_clients(NEW, self.home, offered)
            self.assertTrue(deploy.refresh_local_clients(NEW, self.home, offered))
            (self.root / "current").symlink_to("b" * 40)
            deploy.prepare_local_clients(NEW, self.home, none)
            self.assertTrue(deploy.refresh_local_clients(NEW, self.home, none))
        run.assert_not_called()

    def test_failed_bootstrap_extraction_cleans_only_its_private_stage(self):
        current = self.root / "current"
        current.symlink_to(self.release(OLD, 0).name)
        untouched = self.root / ("." + NEW + ".unrelated")
        untouched.mkdir()
        (untouched / "keep").write_text("existing work")
        self.bundle(0)
        settings = {"clients": {"root": str(self.root), "skills": [], "platforms": [deploy.local_platform()]}}
        stages = []

        def partial_extract(member, work, *, filter):
            self.assertEqual((member, filter), ("bin/fc", "data"))
            stage = Path(work)
            self.assertEqual(stage.parent, self.home)
            (stage / "partial-client").write_text("synthetic partial bytes")
            stages.append(stage)
            raise tarfile.ReadError("truncated fixture")

        with patch.object(deploy.tarfile, "open") as opener, patch.object(deploy, "run") as run, \
                patch.object(deploy, "repin_launchers") as repin, contextlib.redirect_stdout(io.StringIO()):
            opener.return_value.__enter__.return_value.extract.side_effect = partial_extract
            self.assertFalse(deploy.refresh_local_clients(NEW, self.home, settings))
        run.assert_not_called()
        repin.assert_not_called()
        self.assertEqual(len(stages), 1)
        self.assertFalse(stages[0].exists())
        self.assertFalse((self.root / NEW).exists())
        self.assertEqual(current.readlink(), Path(OLD))
        self.assertEqual((untouched / "keep").read_text(), "existing work")

    def test_bundles_need_go_unless_none_are_offered(self):
        with patch.object(deploy, "find_go", return_value=None):
            deploy.prepare_client_bundles(NEW, self.home / "none", {}, [])
            self.assertEqual(list((self.home / "none").iterdir()), [])
            with self.assertRaisesRegex(SystemExit, "Go toolchain"):
                deploy.prepare_client_bundles(NEW, self.home / "some", {}, ["linux-amd64"])


class PluginPublication(unittest.TestCase):
    def setUp(self):
        isolate_temporary_git_environment(self)
        temporary = tempfile.TemporaryDirectory()
        self.addCleanup(temporary.cleanup)
        self.root = Path(temporary.name)
        self.repo = self.root / "source"
        self.repo.mkdir()
        self.git("init", "-q", "-b", "develop")
        packaging = self.repo / "tools/release/package-clients.py"
        packaging.parent.mkdir(parents=True)
        shutil.copyfile(deploy.REPO / "tools/release/package-clients.py", packaging)
        (self.repo / "LICENSE").write_text("Test license\n")
        (self.repo / "NOTICE").write_text("Test notice\n")
        (self.repo / ".markdownlint-cli2.jsonc").write_text('{"config":{"MD013":false}}\n')
        (self.repo / "docs").mkdir()
        (self.repo / "docs/guide.md").write_text("[Source](../tools/release/package-clients.py)\n")
        for name in ("firecontroller-use", "firecontroller-reviews", "firecontroller-onboard", "firecontroller-review-health-check"):
            skill = self.repo / "skills" / name
            skill.mkdir(parents=True)
            (skill / "SKILL.md").write_text("[Guide](../../docs/guide.md)\n")
        self.first = self.commit("first")
        self.same = self.commit("server-only change")
        (self.repo / "docs/guide.md").write_text("New guidance\n")
        self.changed = self.commit("skill documentation changed")
        stack = contextlib.ExitStack()
        self.addCleanup(stack.close)
        stack.enter_context(patch.object(deploy, "REPO", self.repo))
        stack.enter_context(contextlib.redirect_stdout(io.StringIO()))

    def git(self, *args):
        return subprocess.check_output(
            ["git", "-c", "user.name=fixture", "-c", "user.email=fixture@example.test", *args],
            cwd=self.repo, text=True,
        ).strip()

    def commit(self, message):
        self.git("add", ".")
        self.git("commit", "-q", "--allow-empty", "-m", message)
        return self.git("rev-parse", "HEAD")

    def test_branch_compares_the_published_tree_and_pushes_changed_content(self):
        remote = self.root / "remote.git"
        self.git("init", "-q", "--bare", str(remote))
        self.git("remote", "add", "test", str(remote))
        # Exercise a real symlinked temporary-directory alias, as ci-selection-check does.
        plugin_temp = self.root.resolve()
        if os.name == "posix":
            alias = plugin_temp / "plugin-temp-alias"
            alias.symlink_to(plugin_temp, target_is_directory=True)
            plugin_temp = alias
        with patch.object(deploy.tempfile, "tempdir", str(plugin_temp)), \
                patch.dict(os.environ, {"GIT_AUTHOR_NAME": "fixture", "GIT_AUTHOR_EMAIL": "fixture@example.test",
                                        "GIT_COMMITTER_NAME": "fixture", "GIT_COMMITTER_EMAIL": "fixture@example.test"}):
            first = deploy._publish_plugin(self.first, "plugin", "test")
            self.assertIsNotNone(first)
            self.assertIsNone(deploy._publish_plugin(self.same, "plugin", "test"))
            self.assertEqual(self.git("ls-remote", "test", "refs/heads/plugin").split()[0], first)
            latest = deploy._publish_plugin(self.changed, "plugin", "test")
        self.assertNotEqual(latest, first)
        self.assertEqual(self.git("rev-parse", latest + "^"), first)
        self.assertEqual(json.loads(self.git("show", latest + ":source.json"))["source_revision"], self.changed)

    def test_generated_plugin_uses_release_markdown_rules_and_installs_missing_tools(self):
        remote = self.root / "plugin.git"
        self.git("init", "-q", "--bare", str(remote))
        self.git("remote", "add", "test", str(remote))
        (self.repo / "package-lock.json").write_text("{}")
        (self.repo / ".markdownlint-cli2.jsonc").write_text("{}")
        run = deploy.run
        installs = []

        def record_install(command, **kwargs):
            if command[:2] == ["npm", "ci"]:
                installs.append(kwargs["cwd"])
                return
            return run(command, **kwargs)

        with patch.object(deploy, "run", side_effect=record_install), \
                patch.dict(os.environ, {"GIT_AUTHOR_NAME": "fixture", "GIT_AUTHOR_EMAIL": "fixture@example.test",
                                        "GIT_COMMITTER_NAME": "fixture", "GIT_COMMITTER_EMAIL": "fixture@example.test"}):
            first = deploy._publish_plugin(self.first, "plugin", "test")
            self.assertEqual(self.git("show", first + ":.markdownlint-cli2.jsonc"),
                             self.git("show", self.first + ":.markdownlint-cli2.jsonc"))
            (self.repo / "node_modules").mkdir()
            deploy._publish_plugin(self.changed, "plugin", "test")
        self.assertEqual(installs, [self.repo])

    def test_plugin_creator_event_names(self):
        def event(server, tool):
            return json.dumps({"type": "item.completed", "item": {
                "type": "mcp_tool_call", "server": server, "tool": tool, "arguments": {"id": "test"},
                "status": "completed", "result": {"structured_content": {"structuredContent": {"read": True}}}}})
        events = [event("codex_apps", "plugin_creator.get_plugin_files"), event("plugin_creator", "get_plugin_files"),
                  event("unrelated", "get_plugin_files")]
        with patch.object(subprocess, "run", return_value=subprocess.CompletedProcess([], 0, "\n".join(events), "")):
            calls, _ = deploy.run_plugin_creator("codex", self.root, "read")
        self.assertEqual(calls, [("get_plugin_files", {"id": "test"}, {"read": True})] * 2)

    def account_plugin(self, live):
        """Stand in for Plugin Creator: `live` is the plugin's current release and files."""
        state = self.root / "account-plugin.json"
        launches = []
        run = subprocess.run

        def event(tool, arguments, answer):
            return json.dumps({"type": "item.completed", "item": {
                "type": "mcp_tool_call", "tool": "plugin_creator." + tool, "arguments": arguments, "status": "completed",
                "error": None, "result": {"structured_content": {"isError": not answer, "structuredContent": answer}}}})

        def codex(command, **kwargs):
            if command[0] != "codex":
                return run(command, **kwargs)
            prompt, ok = command[-1], True
            if "This only reads" in prompt:
                launches.append("read")
                events = [event("get_plugin_files", {"plugin_id": live["id"]}, {
                    "plugin": {"plugin_id": live["id"], "current_release_id": live["release"]}, "contents": live["files"]})]
                live.get("after_read", lambda: None)()
            else:
                archive = Path(command[command.index("-C") + 1]) / "skills-update.tar.gz"
                expected = live.get("sent") or re.search(r"expected_release_id=([\w-]+)", prompt)[1]
                launches.append(hashlib.sha256(archive.read_bytes()).hexdigest())
                ok = expected == live["release"] and not live.get("fail")
                if ok:
                    live["release"] = "release-%d" % len(launches)
                events = [event("update_plugin", {"plugin_id": live["id"], "expected_release_id": expected},
                                {"release_id": live["release"], "version": "1"} if ok else {})]
            message = {"type": "item.completed", "item": {"type": "agent_message", "text": json.dumps({"ok": ok})}}
            return SimpleNamespace(returncode=0, stdout="\n".join([*events, json.dumps(message)]), stderr="")

        stack = contextlib.ExitStack()
        self.addCleanup(stack.close)
        for change in (patch.object(deploy, "ACCOUNT_PLUGIN_STATE", state), patch.object(deploy.shutil, "which", return_value="codex"),
                       patch.object(deploy.subprocess, "run", side_effect=codex)):
            stack.enter_context(change)
        return state, launches

    @staticmethod
    def account_manifest(**fields):
        return {".codex-plugin/plugin.json": json.dumps({"name": "fixture", "version": "1.0.0", "apps": "./.app.json", **fields})}

    def test_account_update_hashes_the_archive_and_only_records_success(self):
        live = {"id": "fixture", "release": "release-0", "files": self.account_manifest()}
        state, launches = self.account_plugin(live)
        state.write_text("unreadable JSON")
        deploy.publish_account_plugin(self.first, "fixture")
        recorded = json.loads(state.read_text())["fixture"]
        self.assertEqual([launches[0], recorded["sha256"], recorded["release_id"]], ["read", launches[1], live["release"]])
        deploy.publish_account_plugin(self.same, "fixture")
        self.assertEqual(len(launches), 2, "unchanged skills need no Codex run")
        live["fail"] = True
        deploy.publish_account_plugin(self.changed, "fixture")
        self.assertNotIn("fixture", json.loads(state.read_text()))
        live["fail"] = False
        deploy.publish_account_plugin(self.changed, "fixture")
        self.assertEqual(launches[3], launches[5])
        self.assertEqual(json.loads(state.read_text())["fixture"]["sha256"], launches[5])

    def test_account_update_carries_the_live_settings_not_the_last_published_ones(self):
        live = {"id": "fixture", "release": "release-0", "files": self.account_manifest()}
        state, _ = self.account_plugin(live)
        deploy.publish_account_plugin(self.first, "fixture")
        live["files"] = self.account_manifest(description="edited since", publicationPolicy={"scope": "private"})
        live["release"] = "edited"
        deploy.publish_account_plugin(self.changed, "fixture")
        manifest = json.loads(json.loads(state.read_text())["fixture"]["manifest"])
        self.assertEqual([manifest["description"], manifest["publicationPolicy"]], ["edited since", {"scope": "private"}])

    def test_account_update_is_refused_when_the_release_moved_or_is_unproven(self):
        manifest = self.account_manifest()
        policy = {"extensions": {"com.openai": {"apps": "./.app.json", "publicationPolicy": {"scope": "private"}}}}
        same = {"extensions": {"com.openai": {"apps": "./.app.json"}}}
        for name, change, runs, message in (
                ("moved after the read", {"after_read": lambda: live.update(release="moved")}, 2, "NOT confirmed"),
                ("another release named", {"after_read": lambda: live.update(release="moved"), "sent": "moved"}, 2, "NOT confirmed"),
                ("no release", {"release": None}, 1, "could not be read together"),
                ("no manifest", {"files": {}}, 1, "could not be read together"),
                ("other policy in the root manifest", {"files": {**manifest, "plugin.json": json.dumps(policy)}}, 1, "would change"),
                ("same root manifest", {"files": {**manifest, "plugin.json": json.dumps(same)}}, 2, "account plugin updated")):
            with self.subTest(name):
                live = {"id": "fixture", "release": "release-0", "files": manifest, **change}
                state, launches = self.account_plugin(live)
                state.unlink(missing_ok=True)
                out = io.StringIO()
                with contextlib.redirect_stdout(out), patch.object(deploy, "_publish_plugin", return_value=None), \
                        patch.object(deploy, "refresh_local_plugins"):
                    self.assertTrue(deploy.publish_plugin(self.first, {"plugin": {"codex_account_plugin": "fixture"}}))
                self.assertIn(message, out.getvalue())
                self.assertEqual((len(launches), state.exists()), (runs, message == "account plugin updated"))


class ScriptEntry(unittest.TestCase):
    def test_deploy_reads_gate_receipts_without_a_ci_import_path(self):
        with tempfile.TemporaryDirectory() as home:
            receipt = Path(home) / ".local/state/firecontroller/batch-gate.json"
            receipt.parent.mkdir(parents=True)
            receipt.write_text(json.dumps([NEW, OLD]))
            # A new process avoids inheriting modules loaded by the CI tests.
            output = subprocess.check_output(
                [sys.executable, "-E", "-s", "-B", "-c",
                 "import deploy, json; print(json.dumps(deploy.gated_commits()))"],
                cwd=Path(deploy.__file__).parent, env={**os.environ, "HOME": home}, text=True)
            self.assertEqual(json.loads(output), [NEW, OLD])

    def test_main_guard_runs_after_every_definition(self):
        # Run as a script, main() can call only names defined above the guard.
        import ast
        for source in (Path(deploy.__file__), Path(__file__)):
            with self.subTest(source=source.name):
                tree = ast.parse(source.read_text())
                guard = [i for i, node in enumerate(tree.body) if isinstance(node, ast.If)
                         and isinstance(node.test, ast.Compare) and getattr(node.test.left, "id", "") == "__name__"]
                self.assertEqual(guard, [len(tree.body) - 1])


class PinnedSource(unittest.TestCase):
    def setUp(self):
        isolate_temporary_git_environment(self)

    def test_queued_deploy_ships_the_commit_validated_before_the_wait(self):
        # The child stands in for a deploy that waited on the lock: meanwhile the
        # caller's checkout gets an edit and a new commit. The child must still
        # run its own pinned code and see the pinned files.
        with tempfile.TemporaryDirectory() as tmp:
            parent = Path(tmp).resolve(strict=True)
            repo, report = parent / "repo", parent / "report"
            temp_alias = parent / "tmp-alias"
            temp_alias.symlink_to(parent, target_is_directory=True)
            git = ["git", "-C", str(repo), "-c", "user.name=t", "-c", "user.email=t@example.invalid"]
            subprocess.run(["git", "init", "-q", str(repo)], check=True)
            child = repo / "tools/deploy/deploy.py"
            child.parent.mkdir(parents=True)
            child.write_text(
                "import os, pathlib, subprocess, sys\n"
                "caller = pathlib.Path(%r)\n"
                "(caller / 'payload').write_text('edited while queued')\n"
                "subprocess.run(['git', '-C', str(caller), '-c', 'user.name=t', '-c', 'user.email=t@example.invalid',"
                " 'commit', '-qam', 'later'], check=True)\n"
                "here = pathlib.Path(__file__).resolve().parents[2]\n"
                "work = pathlib.Path(os.environ[%r])\n"
                "assert work == work.resolve(strict=True)\n"
                "pathlib.Path(%r).write_text(' '.join([(here / 'payload').read_text(), os.environ['%s'], *sys.argv[1:]]))\n"
                % (str(repo), deploy.WORK_ENV, str(report), deploy.PINNED_ENV))
            (repo / "payload").write_text("validated")
            subprocess.run(git + ["add", "."], check=True)
            subprocess.run(git + ["commit", "-qm", "validated"], check=True)
            source = subprocess.run(git + ["rev-parse", "HEAD"], check=True, capture_output=True, text=True).stdout.strip()
            a = SimpleNamespace(dry_run=True, settings_values={})
            run_held = Mock(side_effect=lambda command, *, env: subprocess.run(command, env=env).returncode)
            with patch.object(deploy, "REPO", repo), patch.object(deploy, "develop_after_wait", return_value=source), \
                    patch.object(deploy.tempfile, "gettempdir", return_value=str(temp_alias)), \
                    patch.object(deploy, "local_machine_lock", return_value=SimpleNamespace(held=lambda _: contextlib.nullcontext(), run_held=run_held)), \
                    contextlib.redirect_stdout(io.StringIO()):
                self.assertEqual(deploy.run_pinned(a, source, ["--dry-run"], None), 0)
            self.assertEqual(run_held.call_count, 1)
            self.assertEqual(run_held.call_args.kwargs["env"][deploy.PINNED_ENV], source)
            self.assertEqual(run_held.call_args.kwargs["env"][deploy.PHASE_ENV], "build")
            self.assertEqual(report.read_text(), "validated " + source + " --dry-run")
            worktrees = subprocess.run(git + ["worktree", "list"], check=True, capture_output=True, text=True).stdout
            self.assertEqual(len(worktrees.splitlines()), 1, worktrees)


if __name__ == "__main__":
    unittest.main()
