import fcntl
import hashlib
import io
import json
import contextlib
import os
import shutil
import signal
import sqlite3
import subprocess
import sys
import tempfile
import time
import unittest
from pathlib import Path
from types import SimpleNamespace
from unittest.mock import Mock, patch

import deploy
import deploy_host as h
import helper_generation as g

OLD = "b59eb13e2406075995b037ce594a03c9f760f4af"
NEW = "a15c23296c72ff2cb43dfa500515ca6a90627799"
HEALTH_SOURCE = "9530c8a8660be56a5dbcae0952c4b053b430e352"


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
                patch.object(deploy, "out") as docker, contextlib.redirect_stdout(io.StringIO()), \
                self.assertRaisesRegex(SystemExit, "containerd image store"):
            deploy.build(SimpleNamespace(managed_coderabbit_cli=False, settings_values={}), NEW, Path(directory))
        docker.assert_not_called()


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


class GoSDKDiscovery(unittest.TestCase):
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
        self.dropins = {"backup-health": self.health, "offsite-batch": self.batch}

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

    def test_validates_known_legacy_roles_and_installs_one_shared_wrapper(self):
        health = g.classify_dropin(self.health.read_text(), "health", self.launcher,
                                   self.selector, self.releases)
        batch = g.classify_dropin(self.batch.read_text(), "batch", self.launcher,
                                  self.selector, self.releases)
        self.assertEqual(health["state"], "legacy")
        self.assertEqual(batch["state"], "legacy")
        self.assertEqual(g.coherent_template("health", health["argv"], self.releases),
                         {"source": OLD, "sha256": self.old_sha})
        self.assertEqual(g.coherent_template("batch", batch["argv"], self.releases),
                         {"source": OLD, "sha256": self.old_sha})

        self.assertEqual(sorted(self._install(reload=False)), ["backup-health", "offsite-batch"])
        record = self._record()
        self.assertEqual(record["current"], {"source": OLD, "sha256": self.old_sha})
        self.assertIsNone(record["previous"])
        selector_mode = self.selector.stat().st_mode & 0o777
        self.assertEqual(selector_mode & 0o007, 0)
        self.assertEqual(selector_mode & 0o222, 0)
        health_wrapper = g.classify_dropin(self.health.read_text(), "health", self.launcher,
                                           self.selector, self.releases)
        batch_wrapper = g.classify_dropin(self.batch.read_text(), "batch", self.launcher,
                                          self.selector, self.releases)
        self.assertEqual(health_wrapper["state"], "wrapper")
        self.assertEqual(batch_wrapper["state"], "wrapper")
        self.assertEqual(health_wrapper["argv"], health["argv"])
        self.assertEqual(batch_wrapper["argv"], batch["argv"])
        self.assertIn("/private/health.json", health_wrapper["argv"])
        self.assertIn("--verbose", batch_wrapper["argv"])

    def test_invalid_pair_fails_before_any_mutation(self):
        original_health = self.health.read_text()
        original_batch = self.batch.read_text()
        other_source = "c" * 40
        self._release(other_source, b"a different verified old release")
        self.batch.write_text(original_batch.replace("/releases/" + OLD + "/fcd",
                                                     "/releases/" + other_source + "/fcd"))
        invalid_batch = self.batch.read_text()
        with self.assertRaises(h.DeployError):
            self._install()
        self.assertEqual(self.health.read_text(), original_health)
        self.assertEqual(self.batch.read_text(), invalid_batch)
        self.assertEqual((self.releases / other_source / "fcd").read_bytes(),
                         b"a different verified old release")
        self.assertFalse(self.selector.exists())
        self.assertFalse((self.releases / NEW).exists())
        self.assertFalse(self.launcher.exists())

    def test_legacy_health_hash_is_checked_before_any_mutation(self):
        original = self.health.read_text().replace(self.old_sha, "0" * 64)
        self.health.write_text(original)
        with self.assertRaises(h.DeployError):
            self._install()
        self.assertEqual(self.health.read_text(), original)
        self.assertFalse(self.selector.exists())
        self.assertFalse((self.releases / NEW).exists())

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
        self.assertEqual(self.health.read_text().splitlines()[1], "ExecStart=")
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
        self.assertEqual(g.classify_dropin(self.health.read_text(), "health", self.launcher,
                                           self.selector, self.releases)["state"], "wrapper")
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
        self.assertEqual(checked, [h.HELPER_UNITS["backup-health"], h.HELPER_UNITS["offsite-batch"]])
        self.assertEqual(self._record()["current"], {"source": OLD, "sha256": self.old_sha})
        self.assertFalse(g.manager_fenced(self.selector, self.phase_lock))
        self.assertEqual(g.classify_dropin(self.health.read_text(), "health", self.launcher,
                                           self.selector, self.releases)["state"], "wrapper")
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
            h._verify_helper_unit("firecontroller-backup-health.service", argv, True)
        command = run.call_args.args[0]
        self.assertEqual(command[:3], ["systemctl", "show", "firecontroller-backup-health.service"])
        self.assertEqual({item.split("=", 1)[1] for item in command if item.startswith("--property=")},
                         {"LoadState", "ActiveState", "SubState", "MainPID", "ControlPID", "NeedDaemonReload", "ExecStart"})
        for previous, invalid in (("ActiveState=inactive", "ActiveState=active"),
                                  ("NeedDaemonReload=no", "NeedDaemonReload=yes"),
                                  ("/tmp/launcher.py launch", "/tmp/legacy.py run")):
            with patch.object(h.subprocess, "run", return_value=subprocess.CompletedProcess(
                    [], 0, state.replace(previous, invalid))):
                with self.assertRaises(h.DeployError):
                    h._verify_helper_unit("firecontroller-backup-health.service", argv, True)
        with patch.object(h.subprocess, "run", return_value=subprocess.CompletedProcess([], 0, "ActiveState=inactive\n")):
            with self.assertRaises(h.DeployError):
                h._verify_helper_unit("firecontroller-backup-health.service", argv, True)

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
        listing = Mock(stdout=("REF TYPE DIGEST\n"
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

    def test_batch_retry_releases_custody_and_reselects_the_helper(self):
        old, new = self._prepare_process_generations()
        binary = self.releases / OLD / "fcd"
        binary.chmod(0o755)
        with binary.open("a") as script:
            script.write("sys.exit(75 if os.environ.get('FC_OFFSITE_BATCH_RETRY_ON_DEPLOY_CANCEL') == '1' else 3)\n")
        binary.chmod(0o555)
        old["sha256"] = g.sha256(binary)
        g.write_record(self.selector, old, None)

        def deploy_during_retry_delay(seconds):
            self.assertEqual(seconds, 30)
            with g.lease_path(self.selector).open("r+") as lease:
                fcntl.flock(lease, fcntl.LOCK_EX | fcntl.LOCK_NB)
                g.write_record(self.selector, new, old)

        # Exercise the actual child and its timeout wrapper before intercepting
        # exec on the second attempt.
        with patch.dict(os.environ, {"FC_OFFSITE_BATCH_ACTIVE_TIMEOUT": "75m"}), \
                patch.object(g.time, "sleep", side_effect=deploy_during_retry_delay) as delay, \
                patch.object(g.os, "execv", side_effect=RuntimeError("exec intercepted")) as execute, \
                contextlib.redirect_stdout(io.StringIO()):
            with self.assertRaisesRegex(RuntimeError, "exec intercepted"):
                g.launch_batch(self.selector, self.releases, self._launch_command()[-1])
        delay.assert_called_once()
        self.assertEqual(execute.call_args.args[1][-5:], [
            str(self.releases / NEW / "fcd"), "backup-push-batch", "--config", str(self.root / "private-batch.json"), "--verbose",
        ])

    def test_pending_rollout_holds_new_launches_and_can_reconcile_after_process_loss(self):
        old, new = self._prepare_process_generations()
        old_image = "localhost/firecontroller@sha256:" + "b" * 64
        new_image = "localhost/firecontroller@sha256:" + "d" * 64
        args = SimpleNamespace(source=NEW, fcd_sha256=new["sha256"], image=new_image, assets=None)
        h._begin_helper_rollout_locked(self.selector, self.releases, OLD, old_image, NEW, new["sha256"], new_image)
        self.assertEqual(self._record()["pending"]["candidate"], new)
        result = subprocess.run(self._launch_command(), capture_output=True, text=True, timeout=5)
        self.assertEqual(result.returncode, 1, result.stderr)
        self.assertIn("held", result.stderr)
        with patch.object(h, "verify", side_effect=h.DeployError("not ready")):
            with self.assertRaisesRegex(h.DeployError, "not ready"):
                h._reconcile_pending_helpers_locked(self.selector, self.releases, NEW, new_image, args)
        self.assertEqual(self._record()["pending"]["candidate"], new)
        with patch.object(h.subprocess, "run") as run:
            with self.assertRaisesRegex(h.DeployError, "pending"):
                h.prune_after_deploy(set(), self.releases, [], selector=self.selector)
            run.assert_not_called()
        with patch.object(h, "verify") as verify, patch.object(h, "verify_assets") as verify_assets, patch.object(h, "log"):
            self.assertTrue(h._reconcile_pending_helpers_locked(self.selector, self.releases, NEW, new_image, args))
            verify.assert_called_once_with(NEW, new_image)
            verify_assets.assert_called_once_with(None, NEW)
        self.assertIsNone(self._record()["pending"])
        self.assertEqual(self._record()["current"], new)
        self.assertEqual(self._record()["previous"], old)

    def test_reconcile_verified_old_generation_before_retry(self):
        old, new = self._prepare_process_generations()
        old_image = "localhost/firecontroller@sha256:" + "b" * 64
        new_image = "localhost/firecontroller@sha256:" + "d" * 64
        h._begin_helper_rollout_locked(self.selector, self.releases, OLD, old_image, NEW, new["sha256"], new_image)
        with patch.object(h, "verify") as verify:
            with self.assertRaisesRegex(h.DeployError, "replacement may still arrive"):
                h._reconcile_pending_helpers_locked(self.selector, self.releases, OLD, old_image,
                                                   SimpleNamespace(confirm_prior_outcome=False))
            verify.assert_not_called()
        self.assertEqual(self._record()["pending"]["candidate"], new)
        with patch.object(h, "verify") as verify, patch.object(h, "log"):
            self.assertFalse(h._reconcile_pending_helpers_locked(self.selector, self.releases, OLD, old_image,
                                                                SimpleNamespace(confirm_prior_outcome=True)))
            verify.assert_called_once_with(OLD, old_image)
        self.assertIsNone(self._record()["pending"])
        self.assertEqual(self._record()["current"], old)

    def test_crashloop_recovery_preserves_a_stale_hold_until_replacement(self):
        old, new = self._prepare_process_generations()
        old_image = "localhost/firecontroller@sha256:" + "b" * 64
        new_image = "localhost/firecontroller@sha256:" + "d" * 64
        h._begin_helper_rollout_locked(self.selector, self.releases, OLD, old_image, NEW, new["sha256"], new_image)
        for observed in ((OLD, old_image), (NEW, new_image)):
            with patch.object(h, "verify", side_effect=h.DeployError("crash-looping")) as verify:
                with self.assertRaises(h.DeployError):
                    h._reconcile_pending_helpers_locked(self.selector, self.releases, *observed,
                                                       SimpleNamespace(recover_crashloop=True, confirm_prior_outcome=False,
                                                                       source=NEW, fcd_sha256=new["sha256"], image=new_image, assets=None))
                self.assertIsNotNone(self._record()["pending"])
                with patch.object(h, "log"):
                    self.assertFalse(h._reconcile_pending_helpers_locked(
                        self.selector, self.releases, *observed,
                        SimpleNamespace(recover_crashloop=True, confirm_prior_outcome=True)))
            self.assertEqual(self._record()["pending"]["candidate"], new)
            self.assertEqual(self._record()["current"], old)
        with self.assertRaises(h.DeployError):
            h._reconcile_pending_helpers_locked(self.selector, self.releases, "c" * 40, "localhost/firecontroller@sha256:" + "e" * 64,
                                               SimpleNamespace(recover_crashloop=True, confirm_prior_outcome=True,
                                                               source=NEW, fcd_sha256=new["sha256"], image=new_image, assets=None))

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
            cleanup.callback(release.write_text, "finish")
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
                    copy = h.snapshot(source, Path(d) / "snapshots", "20261118T010000Z-bbbbbbbb")
            self.assertGreater(len(writes), 3)
            self.assertTrue((copy.parent / ".snapshot-complete").is_file())
            with contextlib.closing(sqlite3.connect(copy)) as db:
                self.assertEqual(db.execute("PRAGMA quick_check").fetchone(), ("ok",))
                self.assertEqual(db.execute("SELECT count(*) FROM t").fetchone(), (1000,))
                self.assertEqual(db.execute("SELECT v FROM t WHERE rowid=1").fetchone(), (b"x" * 4000,))

    def test_snapshot_pruning_keeps_new_completion_after_clock_steps_back(self):
        with tempfile.TemporaryDirectory() as d:
            root = Path(d)
            newest = root / "20261118T010000Z-cccccccc"
            older = root / "20261118T020000Z-aaaaaaaa"
            retained = root / "20261118T030000Z-bbbbbbbb"
            incomplete = root / "20261118T000000Z-dddddddd"
            for path in (newest, older, retained, incomplete):
                path.mkdir()
                (path / "firecontroller.sqlite").write_text("synthetic fixture")
            for path in (newest, older, retained):
                (path / ".snapshot-complete").touch()
            h.prune_snapshots(root, 2, preserve=newest)
            self.assertEqual(set(root.iterdir()), {newest, retained, incomplete})
            h.prune_snapshots(root, 1, preserve=newest)
            self.assertEqual(set(root.iterdir()), {newest, incomplete})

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
            s = sqlite3.connect(path)
            self.assertEqual(s.execute("SELECT count(*) FROM t").fetchone()[0], 2)
            s.close()
            self.assertEqual(oct(path.stat().st_mode & 0o777), "0o600")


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

    def exercise_rollout(self, rehearsal, expect_refusal=False, extra=()):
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
                    patch.object(h.subprocess, "run", return_value=rollout) as run, \
                    patch.object(h, "CREDENTIAL", root / "private-admin.token"):
                argv = ["--source", NEW, "--image", image, "--fcd", str(candidate), "--fcd-sha256", candidate_sha, *extra]
                result = main_or_refusal(argv)
            if expect_refusal:
                self.assertRegex(str(result), "online backfill")
                return install, run
            self.assertEqual(result, 1)
            if extra:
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
    def test_switch_checked_catalog_with_or_without_a_previous_file(self):
        for present in (True, False):
            with self.subTest(present=present), tempfile.TemporaryDirectory() as d:
                catalog = Path(d) / "catalog.json"
                staged = catalog.with_name("catalog.json.next")
                previous = catalog.with_name("catalog.json.previous")
                if present:
                    catalog.write_text('{"label":"old"}')
                staged.write_text('{"label":"new"}')
                h.switch_review_catalog(catalog, staged)
                self.assertEqual(catalog.read_text(), '{"label":"new"}')
                self.assertFalse(staged.exists())
                if present:
                    self.assertEqual(previous.read_text(), '{"label":"old"}')
                else:
                    self.assertFalse(previous.exists())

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
            h.switch_review_catalog(live, staged)
            self.assertEqual(live.read_text(), "good next")
            self.assertEqual((Path(d) / "catalog.json.previous").read_text(), "good")
            self.assertFalse(staged.exists())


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
            listing = mock.Mock(stdout="REF TYPE DIGEST\nlocalhost/firecontroller@sha256:1 t sha256:1\nlocalhost/firecontroller@sha256:2 t sha256:2\ndocker.io/x t sha256:3\n")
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


class RestoreProofInstall(unittest.TestCase):
    def test_stages_batch_queue_policy_with_the_proof_unit(self):
        def stage(command, stdout=None):
            if stdout is not None:
                source_file = command[-1].split(":", 1)[1]
                stdout.write((deploy.REPO / source_file).read_bytes())

        with tempfile.TemporaryDirectory() as tmp, patch.object(deploy, "run", side_effect=stage) as run:
            root = Path(tmp)
            deploy.install_restore_proof(["git"], NEW, root, ["ssh", "host"], "host", "/staged", "/custom/")
            proof = (root / "restore-proof" / "firecontroller-restore-proof.service").read_text()
            self.assertIn("/custom/operator-offsite-v1/helper_generation.py restore-proof", proof)
            self.assertIn("--work /custom/restore-proof-work", proof)
            self.assertNotIn("/custom//", proof)
            heartbeat = (root / "restore-proof" / "firecontroller-heartbeat.service").read_text()
            self.assertNotIn("/custom//", heartbeat)
            queue = (root / "restore-proof" / deploy.BATCH_QUEUE).read_text()
            self.assertIn("TimeoutStartSec=infinity", queue)
            self.assertIn("FC_OFFSITE_BATCH_ACTIVE_TIMEOUT=75m", queue)
            timeout = (root / "restore-proof" / deploy.RESTORE_PROOF_TIMEOUT).read_text()
            self.assertEqual(timeout, "[Service]\nTimeoutStartSec=93900s\n")
            policy = (root / "restore-proof" / deploy.NEEDRESTART).read_text()
            self.assertIn("$nrconf{override_rc}{qr(^firecontroller-.+\\.service$)} = 0;", policy)

        scp = run.call_args_list[-2].args[0]
        self.assertIn(str(root / "restore-proof" / deploy.BATCH_QUEUE), scp)
        install = run.call_args.args[0][-1]
        self.assertIn("install -d -m 0700 /custom/restore-proof-work", install)
        self.assertNotIn("/custom//", install)
        installed_dropin = "/etc/systemd/system/firecontroller-offsite-batch.service.d/" + deploy.BATCH_QUEUE
        self.assertLess(install.index(installed_dropin), install.index("systemctl daemon-reload"))
        proof_dropin = "/etc/systemd/system/firecontroller-restore-proof.service.d/" + deploy.RESTORE_PROOF_TIMEOUT
        self.assertIn(str(root / "restore-proof" / deploy.RESTORE_PROOF_TIMEOUT), scp)
        self.assertLess(install.index(proof_dropin), install.index("systemctl daemon-reload"))
        self.assertIn(str(root / "restore-proof" / deploy.NEEDRESTART), scp)
        self.assertIn("/etc/needrestart/conf.d/" + deploy.NEEDRESTART, install)


class WakeHelperRefresh(unittest.TestCase):
    def setUp(self):
        self.temporary = tempfile.TemporaryDirectory()
        self.addCleanup(self.temporary.cleanup)
        self.home = Path(self.temporary.name)

    def test_skips_a_machine_without_the_helper(self):
        with patch.object(Path, "home", return_value=self.home), patch.object(deploy.subprocess, "run") as run:
            deploy.prepare_wake_helper(self.home, {})
            deploy.refresh_wake_helper(NEW, self.home)
        run.assert_not_called()

    def test_builds_an_installed_helper_then_passes_it_to_the_installer(self):
        unit = self.home / ".config/systemd/user/fc-wake.service"
        unit.parent.mkdir(parents=True)
        unit.write_text("[Unit]\n")
        binary = self.home / "fc-wake"
        failed = SimpleNamespace(returncode=1, stderr="build failed")
        with patch.object(Path, "home", return_value=self.home), \
                patch.object(deploy, "find_go", return_value="/sdk/go"), \
                patch.object(deploy, "run") as build, \
                patch.object(deploy.subprocess, "run", return_value=failed) as run, \
                patch("builtins.print") as printed:
            deploy.prepare_wake_helper(self.home, {})
            build.assert_called_once()
            self.assertEqual(build.call_args.args[0], ["/sdk/go", "build", "-trimpath", "-o", str(binary), "./tools/wake"])
            run.assert_not_called()
            binary.touch()
            deploy.refresh_wake_helper(NEW, self.home)
        command = run.call_args.args[0]
        self.assertEqual(command, ["sh", str(deploy.REPO / "tools/wake/install.sh"), str(binary)])
        self.assertIn("NOT refreshed", printed.call_args.args[0])


class DeployQueue(unittest.TestCase):
    def setUp(self):
        isolate_temporary_git_environment(self)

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
            a = SimpleNamespace(remote_root=tmp, host="fixture", ssh=["ssh", "fixture"])
            popen = subprocess.Popen
            with patch.object(deploy.subprocess, "Popen",
                              side_effect=lambda args, **kw: popen(["sh", "-c", args[-1]], **kw)), \
                    contextlib.redirect_stdout(io.StringIO()):
                with deploy.deploy_queue(a) as ensure_queued:
                    ensure_queued()
                    with (Path(tmp) / "deploy-queue.lock").open() as check:
                        with self.assertRaises(BlockingIOError):
                            fcntl.flock(check, fcntl.LOCK_EX | fcntl.LOCK_NB)
                with (Path(tmp) / "deploy-queue.lock").open() as check:
                    fcntl.flock(check, fcntl.LOCK_EX | fcntl.LOCK_NB)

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
        with patch.object(deploy, "out", side_effect=[json.dumps(deployment), json.dumps(record)]):
            deploy.require_forward_ci_fallback(a, NEW)
        with patch.object(deploy, "out", side_effect=[json.dumps(deployment), json.dumps({**record, "pending": {}})]):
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

    def test_already_live_skips_build_and_host_phase_runs_outside_machine_lock(self):
        a = SimpleNamespace(dry_run=False, settings_values={})
        lock_script = deploy.REPO / "tools/ci/machine_lock.py"
        machine_lock = deploy.local_machine_lock()
        phases = []
        queued = Mock()
        with tempfile.TemporaryDirectory() as tmp:
            repo = Path(tmp) / "repo"
            git = ["git", "-C", str(repo), "-c", "user.name=t", "-c", "user.email=t@example.invalid"]
            subprocess.run(["git", "init", "-q", str(repo)], check=True)
            subprocess.run(git + ["commit", "-qm", "candidate", "--allow-empty"], check=True)
            source = subprocess.check_output(git + ["rev-parse", "HEAD"], text=True).strip()

            def check_ci(selected):
                self.assertEqual(selected, source)
                worktrees = subprocess.check_output(git + ["worktree", "list", "--porcelain"], text=True)
                self.assertEqual(sum(line.startswith("worktree ") for line in worktrees.splitlines()), 1)
                return selected

            def phase(command, pinned_env, name):
                require_ci.assert_called_once_with(source)
                self.assertEqual(pinned_env[deploy.PINNED_ENV], source)
                status = subprocess.check_output([sys.executable, str(lock_script), "status"], text=True)
                self.assertEqual(status.startswith("held: "), name == "build")
                if name == "host":
                    queued.assert_called_once()
                phases.append(name)
                return 0

            with patch.dict(os.environ, {
                machine_lock.ENV_PATH: str(Path(tmp) / "heavy.lock"),
                machine_lock.ENV_RUNNER: "",
                machine_lock.ENV_SWITCH: "on", "CI": "false",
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
            require_ci.assert_called_once_with(source)
            self.assertEqual(phases, ["build", "host"])


class Postflight(unittest.TestCase):
    """A ready image is not proof that host units and this machine's follow-ups finished."""

    def options(self):
        return SimpleNamespace(host="root@host", ssh=["ssh", "root@host"], data_root="/data", remote_root="/deploy",
                               settings_values={})

    def test_already_live_source_without_receipts_runs_only_postflight(self):
        source = "a" * 40
        a = SimpleNamespace(dry_run=False, recover_crashloop=False, confirm_prior_outcome=False, managed_coderabbit_cli=False,
                            retention_mode=None, backup_max_bytes=None, remote_mcp_mode=None, page_picture_mode=None, instance_health_mode=None,
                            merge_gate_mode=None, tmp_size_limit=None, detach_coderabbit_mount=None)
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
                    patch.object(deploy, "refresh_wake_helper", return_value=True), \
                    contextlib.redirect_stdout(io.StringIO()):
                self.assertEqual(deploy.postflight(a, source, Path(state), ["git"], "/deploy/x"), 1)
            self.assertFalse(receipt.exists())
            with patch.object(deploy, "install_restore_proof"), \
                    patch.object(deploy, "refresh_local_clients", return_value=True), \
                    patch.object(deploy, "refresh_wake_helper", return_value=True):
                self.assertEqual(deploy.postflight(a, source, Path(state), ["git"], "/deploy/x"), 0)
                machine.return_value.held.assert_called_with("deploy.py local postflight " + source)
                machine.reset_mock()
                self.assertEqual(deploy.postflight(a, source, Path(state), ["git"], "/deploy/x",
                                                   machine_lock_held=True), 0)
                machine.assert_not_called()
            with patch.object(deploy, "out", return_value=source + "\n"):
                self.assertTrue(deploy.postflight_complete(a, source))
            with patch.object(deploy, "out", return_value="c" * 40):
                self.assertFalse(deploy.postflight_complete(a, source))
            with patch.object(deploy, "out", return_value=source):
                self.assertFalse(deploy.postflight_complete(SimpleNamespace(**{**vars(a), "host": "other"}), source))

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
            (["--backup-max-bytes", "0"], "managed backup byte budget"),
            (["--backup-max-bytes", "-1"], "managed backup byte budget"),
            (["--backup-max-bytes", str((1 << 40) + 1)], "managed backup byte budget"),
            (["--backup-max-bytes", "not-an-int"], "invalid int value"),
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
        saved = {name: getattr(h, name) for name in ("DATA_DB", "SNAPSHOTS", "WORK", "HELPER_RELEASES", "PHASE_LOCK", "HELPER_ROOT",
                                                     "HELPER_LAUNCHER", "HELPER_SELECTOR", "DEPLOY_LOCK", "INSTANCE_FILE", "CREDENTIAL",
                                                     "URL", "KUBECTL_COMMAND", "NAMESPACE", "DEPLOYMENT", "KUBECTL", "KEEP_SNAPSHOTS",
                                                     "HEALTH_HOST_FILES", "MERGE_GATE_HOST_FILES")}
        self.addCleanup(lambda: [setattr(h, name, value) for name, value in saved.items()])
        h.apply_settings({"data_root": "/srv/fc", "deploy_root": "/srv/deploy", "instance_file": "/srv/instance",
                          "url": "https://fc.example.net", "kubectl": ["kubectl", "--context", "x"], "namespace": "fc",
                          "deployment": "controller", "keep_snapshots": 4})
        self.assertEqual(h.DATA_DB, Path("/srv/fc/data/firecontroller.sqlite"))
        self.assertEqual(h.PHASE_LOCK, Path("/srv/fc/operator-offsite-v1/coordination/phase.lock"))
        self.assertEqual(h.HELPER_SELECTOR, Path("/srv/fc/operator-offsite-v1/helper-generation.json"))
        self.assertEqual(h.DEPLOY_LOCK, Path("/srv/deploy/deploy.lock"))
        self.assertEqual(h.KUBECTL, ["kubectl", "--context", "x", "-n", "fc"])
        self.assertEqual((h.URL, h.DEPLOYMENT, h.KEEP_SNAPSHOTS), ("https://fc.example.net", "controller", 4))
        self.assertTrue(all(str(path).startswith("/srv/fc/") for path in h.HEALTH_HOST_FILES))
        self.assertEqual(h.MERGE_GATE_HOST_FILES, (Path("/srv/fc/operator-hosted-v1/merge-gate.json"),
                                                  Path("/srv/fc/operator-hosted-v1/merge-gate.pem")))
        with self.assertRaises(h.DeployError):
            h.apply_settings({"data_root": "relative"})
        with self.assertRaises(h.DeployError):
            h.apply_settings({"mystery": 1})

    def test_reference_defaults_unchanged(self):
        self.assertEqual(h.DATA_DB, Path("/var/lib/firecontroller/data/firecontroller.sqlite"))
        self.assertEqual(h.MERGE_GATE_HOST_FILES, (Path("/var/lib/firecontroller/operator-hosted-v1/merge-gate.json"),
                                                  Path("/var/lib/firecontroller/operator-hosted-v1/merge-gate.pem")))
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

    def test_fctl_follows_current_and_preserves_existing_command(self):
        first = self.release("b" * 40, 0)
        second = self.release("c" * 40, 0)
        for release in (first, second):
            (release / "bin/fc").touch()
        current = self.root / "current"
        current.symlink_to(first.name)
        bin_dir = self.home / ".local/bin"
        deploy.install_fctl(current, bin_dir)
        launcher = bin_dir / "fctl"
        self.assertEqual(launcher.resolve(), first / "bin/fc")
        current.unlink()
        current.symlink_to(second.name)
        deploy.install_fctl(current, bin_dir)
        self.assertEqual(launcher.resolve(), second / "bin/fc")
        launcher.unlink()
        launcher.write_text("user command")
        deploy.install_fctl(current, bin_dir)
        self.assertEqual(launcher.read_text(), "user command")

    def test_prune_keeps_current_newest_and_pinned(self):
        active = self.release("a" * 40, 1000)
        newest = self.release("c" * 40, 10)
        old = self.release("d" * 40, 500)
        pinned = self.release("e" * 40, 900)
        (self.root / "current").symlink_to(active.name)
        launcher = self.home / ".local/bin/fc-legacy"
        launcher.parent.mkdir(parents=True)
        launcher.write_text("exec %s/bin/fc\n" % pinned)
        with patch.object(Path, "home", return_value=self.home):
            removed = deploy.prune_releases(self.root, self.root / "current", 2)
        self.assertEqual(removed, 1)
        self.assertFalse(old.exists())
        self.assertTrue(active.exists() and newest.exists() and pinned.exists())

    def test_partial_archive_extraction_only_removes_its_private_staging(self):
        current = self.root / "current"
        current.symlink_to(self.release(OLD, 0).name)
        unrelated = self.root / ("." + NEW + ".unrelated")
        unrelated.mkdir(mode=0o700)
        (unrelated / "keep").write_text("existing work")
        archive = self.home / "local-clients" / deploy.local_client_archive()
        archive.parent.mkdir()
        archive.touch()
        archive.with_name(archive.name + ".sha256").write_text("fixture\n")
        staging_paths = []

        def partial_extract(staging, *, filter):
            self.assertEqual(filter, "data")
            staging_paths.append(staging)
            (staging / "partly-extracted").write_text("synthetic client")
            raise deploy.tarfile.ReadError("truncated fixture")

        with patch.object(deploy.tarfile, "open") as opener, patch.object(deploy, "install_fctl") as fctl:
            opener.return_value.__enter__.return_value.extractall.side_effect = partial_extract
            self.assertFalse(deploy.refresh_local_clients(NEW, self.home, {"clients": {"root": str(self.root)}}))
            fctl.assert_not_called()
        self.assertEqual(len(staging_paths), 1)
        self.assertEqual(staging_paths[0].parent, self.root)
        self.assertFalse(staging_paths[0].exists())
        self.assertFalse((self.root / NEW).exists())
        self.assertEqual(current.readlink(), Path(OLD))
        self.assertEqual((unrelated / "keep").read_text(), "existing work")

    @unittest.skipUnless(sys.platform.startswith(("linux", "darwin")), "installation flock is Unix-only")
    def test_refresh_uses_the_same_installation_flock_as_client_updates(self):
        import fcntl
        current = self.root / "current"
        current.symlink_to(self.release(OLD, 0).name)
        archive = self.home / "local-clients" / deploy.local_client_archive()
        archive.parent.mkdir()
        archive.touch()
        settings = {"clients": {"root": str(self.root)}}
        lock_path = self.root / ".update.lock"

        # Independently opened descriptors model the Go client's flock. A busy
        # update must prevent the whole local refresh, not merely pruning.
        with lock_path.open("a+b") as other:
            fcntl.flock(other, fcntl.LOCK_EX | fcntl.LOCK_NB)
            with patch.object(deploy, "_refresh_local_clients") as refresh:
                self.assertFalse(deploy.refresh_local_clients(NEW, self.home, settings))
                refresh.assert_not_called()
            self.assertEqual(current.readlink(), Path(OLD))
            self.assertFalse((self.root / NEW).exists())

        def assert_held(*args):
            with lock_path.open("a+b") as other:
                with self.assertRaises(BlockingIOError):
                    fcntl.flock(other, fcntl.LOCK_EX | fcntl.LOCK_NB)

        # The lock spans the entire mutation and is also released on failure.
        with patch.object(deploy, "_refresh_local_clients", side_effect=assert_held) as refresh:
            self.assertTrue(deploy.refresh_local_clients(NEW, self.home, settings))
            refresh.assert_called_once()
        with patch.object(deploy, "_refresh_local_clients", side_effect=ValueError("fixture failure")):
            self.assertFalse(deploy.refresh_local_clients(NEW, self.home, settings))
        with lock_path.open("a+b") as other:
            fcntl.flock(other, fcntl.LOCK_EX | fcntl.LOCK_NB)

    def test_successful_archive_refresh_keeps_the_renamed_release(self):
        current = self.root / "current"
        current.symlink_to(self.release(OLD, 0).name)
        archive = self.home / "local-clients" / deploy.local_client_archive()
        archive.parent.mkdir()
        payload = b"synthetic client"
        with deploy.tarfile.open(archive, "w:gz") as bundle:
            member = deploy.tarfile.TarInfo("client")
            member.size = len(payload)
            bundle.addfile(member, io.BytesIO(payload))
        archive.with_name(archive.name + ".sha256").write_text("fixture\n")

        unreferenced = self.release("d" * 40, 500)
        custom_pinned = self.release("e" * 40, 900)
        default_pinned = self.release("f" * 40, 1000)
        custom = self.home / "custom-launchers"
        custom.mkdir()
        custom_launcher = custom / "run-agent"
        custom_text = "exec %s/bin/fcmcp\n" % custom_pinned
        custom_launcher.write_text(custom_text)
        default_launcher = self.home / ".local/bin/run-default"
        default_launcher.parent.mkdir(parents=True)
        default_launcher.write_text("exec %s/bin/fc\n" % default_pinned)
        settings = {"clients": {"root": str(self.root), "keep": 1, "launcher_dirs": [str(custom)]}}
        with patch.object(Path, "home", return_value=self.home), patch.object(deploy, "install_fctl"), \
                patch.object(deploy, "skill_scopes", return_value=[]):
            self.assertTrue(deploy.refresh_local_clients(NEW, self.home, settings))
        self.assertTrue(custom_pinned.exists() and default_pinned.exists())
        self.assertFalse(unreferenced.exists())
        self.assertEqual(custom_launcher.read_text(), custom_text)
        self.assertEqual(current.readlink(), Path(NEW))
        self.assertEqual((self.root / NEW / "client").read_bytes(), payload)
        self.assertFalse(any(self.root.glob("." + NEW + ".*")))

    def test_binds_browser_assets_before_the_local_fcd_build(self):
        self.release("b" * 40, 0)
        (self.root / "current").symlink_to("b" * 40)
        tree = self.home / "tree"
        tree.mkdir()
        tmp = self.home / "build"
        tmp.mkdir()
        settings = {"clients": {"root": str(self.root)}}
        calls = []

        def install(source, build):
            calls.append(("browser", source, build))

        def run(args, **kwargs):
            calls.append(("command", args, kwargs["cwd"]))
            if args[1].endswith("package-clients.py"):
                Path(args[4]).mkdir()

        with patch.object(deploy, "REPO", tree), patch.object(deploy, "find_go", return_value="/bin/go"), \
                patch.object(deploy, "install_local_browser_assets", side_effect=install), patch.object(deploy, "run", side_effect=run):
            deploy.prepare_local_clients(NEW, tmp, settings)

        self.assertEqual(calls[0], ("browser", NEW, tmp))
        self.assertEqual([args[-1] for _, args, _ in calls[1:4]], ["./cmd/fc", "./cmd/fcd", "./cmd/fcmcp"])
        self.assertTrue(all(cwd == tree for _, _, cwd in calls[1:]))
        self.assertTrue((tmp / "local-clients").is_dir())

    def test_native_platform_is_used_for_build_and_archive(self):
        for system, machine, target in (
                ("Linux", "x86_64", "linux-amd64"),
                ("Linux", "aarch64", "linux-arm64"),
                ("Darwin", "arm64", "darwin-arm64")):
            with self.subTest(target=target), \
                    patch.object(deploy.platform, "system", return_value=system), \
                    patch.object(deploy.platform, "machine", return_value=machine), \
                    patch.object(Path, "is_symlink", return_value=True), \
                    patch.object(Path, "rename"), \
                    patch.object(deploy.tempfile, "TemporaryDirectory") as temp, \
                    patch.object(deploy, "find_go", return_value="/bin/go"), \
                    patch.object(deploy, "install_local_browser_assets"), \
                    patch.object(deploy, "run") as run:
                temp.return_value.__enter__.return_value = str(self.home / "work")
                settings = {"clients": {"root": str(self.root)}}
                deploy.prepare_local_clients(NEW, self.home, settings)
                self.assertEqual(run.call_count, 4)
                for call in run.call_args_list:
                    env = call.kwargs["env"]
                    self.assertEqual((env["GOOS"], env["GOARCH"]), tuple(target.split("-")))
                self.assertEqual(run.call_args.args[0][3], target)
                self.assertEqual(deploy.local_client_archive(), "firecontroller-" + target + ".tar.gz")

    def test_unsupported_installed_platform_refuses_before_build_or_refresh(self):
        settings = {"clients": {"root": str(self.root)}}
        with patch.object(deploy.platform, "system", return_value="Darwin"), \
                patch.object(deploy.platform, "machine", return_value="x86_64"), \
                patch.object(Path, "is_symlink", return_value=True), \
                patch.object(deploy, "find_go", return_value="/bin/go"), \
                patch.object(deploy, "install_local_browser_assets") as assets, \
                patch.object(deploy, "run") as run, \
                patch.object(deploy, "_refresh_local_clients") as refresh:
            deploy.prepare_local_clients(NEW, self.home, settings)
            self.assertFalse(deploy.refresh_local_clients(NEW, self.home, settings))
            assets.assert_not_called()
            run.assert_not_called()
            refresh.assert_not_called()

    def test_failed_skill_install_prevents_pruning_predecessor(self):
        current = self.root / "current"
        archive = self.home / "archive.tar.gz"
        scope = {"client": "codex", "scope_root": str(self.home), "managed": True}
        with patch.object(Path, "exists", return_value=True), \
                patch.object(Path, "is_symlink", return_value=False), \
                patch.object(Path, "read_text", return_value="fixture-checksum"), \
                patch.object(Path, "symlink_to"), patch.object(deploy.os, "replace"), \
                patch.object(deploy, "install_fctl"), \
                patch.object(deploy, "repin_launchers", return_value=[]), \
                patch.object(deploy, "skill_scopes", return_value=[scope]), \
                patch.object(deploy.subprocess, "run", return_value=SimpleNamespace(returncode=1, stderr="fixture failure")), \
                patch.object(deploy, "prune_releases") as prune:
            with self.assertRaisesRegex(deploy.LocalClientRefreshIncomplete, "install skills: skills not installed for codex"):
                deploy._refresh_local_clients(NEW, {"keep": 1}, self.root, current, archive)
            prune.assert_not_called()

    def test_postflight_without_assets_exports_the_pinned_revision(self):
        tree = self.home / "tree"
        tree.mkdir()
        tmp = self.home / "build"
        tmp.mkdir()

        def export(source, build, context, config):
            self.assertEqual((source, build, context, config),
                             (NEW, tmp, tmp / "context.tar", tmp / "docker-config"))
            assets = tmp / "web-assets"
            (assets / "assets").mkdir(parents=True)
            (assets / "index.html").write_text(
                '<script src="/assets/main.js"></script><link rel="stylesheet" href="/assets/main.css">')
            (assets / "assets/main.js").write_text("fixture")
            (assets / "assets/main.css").write_text("fixture")
            from browser_asset_binding import source_binding
            (tmp / "assets.json").write_text(json.dumps(source_binding(assets, NEW)))

        with patch.object(deploy, "REPO", tree), patch.object(deploy, "run") as archive, \
                patch.object(deploy, "export_browser_assets", side_effect=export):
            deploy.install_local_browser_assets(NEW, tmp)
        archive.assert_called_once_with(
            ["git", "--no-replace-objects", "-C", str(tree), "archive",
             "--output", str(tmp / "context.tar"), NEW, *deploy.CONTEXT])
        self.assertEqual((tree / "internal/webui/assets/assets/main.js").read_text(), "fixture")

    def test_refuses_incomplete_browser_assets_before_any_client_build(self):
        self.release("b" * 40, 0)
        (self.root / "current").symlink_to("b" * 40)
        tmp = self.home / "build"
        tmp.mkdir()
        (tmp / "assets.json").write_text("{}")
        (tmp / "web-assets").mkdir()
        settings = {"clients": {"root": str(self.root)}}
        with patch.object(deploy, "find_go", return_value="/bin/go"), patch.object(deploy, "run") as run:
            deploy.prepare_local_clients(NEW, tmp, settings)
        run.assert_not_called()
        self.assertFalse((tmp / "local-clients").exists())

    def test_skips_machine_without_clients(self):
        settings = {"clients": {"root": str(self.root)}}
        with patch.object(deploy, "run") as build, patch.object(deploy, "_refresh_local_clients") as inner:
            deploy.prepare_local_clients(NEW, self.root, settings)
            deploy.refresh_local_clients(NEW, self.root, settings)
        build.assert_not_called()
        inner.assert_not_called()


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

    def test_account_hashes_the_archive_and_only_records_success(self):
        plugin_id = "fixture"
        cache = self.root / ".codex/plugins/cache/fixture/test"
        manifest = cache / "1.0.0/.codex-plugin/plugin.json"
        manifest.parent.mkdir(parents=True)
        manifest.write_text(json.dumps({"name": "fixture", "version": "1.0.0", "apps": "./.app.json"}))
        (cache / ".codex-remote-plugin-install.json").write_text(json.dumps({"remote_plugin_id": plugin_id}))
        state = self.root / "account-plugin.json"
        state.write_text("unreadable JSON")
        launches = []
        run = subprocess.run

        def publish(command, **kwargs):
            if command[0] != "codex":
                return run(command, **kwargs)
            archive = Path(command[command.index("-C") + 1]) / "skills-update.tar.gz"
            launches.append(hashlib.sha256(archive.read_bytes()).hexdigest())
            ok = len(launches) != 2
            return SimpleNamespace(returncode=0, stdout=json.dumps({"ok": ok, "release_id": "release-%d" % len(launches)}), stderr="")

        with patch.object(Path, "home", return_value=self.root), patch.object(deploy, "ACCOUNT_PLUGIN_STATE", state), \
                patch.object(deploy.shutil, "which", return_value="codex"), patch.object(deploy.subprocess, "run", side_effect=publish):
            deploy.publish_account_plugin(self.first, plugin_id)
            previous = state.read_text()
            self.assertEqual(json.loads(previous)[plugin_id]["sha256"], launches[0])
            deploy.publish_account_plugin(self.same, plugin_id)
            self.assertEqual(len(launches), 1)
            # The cached account manifest is also part of the exact upload.
            manifest.write_text(json.dumps({"name": "fixture", "version": "1.0.1", "apps": "./.app.json", "description": "changed"}))
            deploy.publish_account_plugin(self.same, plugin_id)
            self.assertNotIn(plugin_id, json.loads(state.read_text()))
            deploy.publish_account_plugin(self.same, plugin_id)
        self.assertEqual(len(launches), 3)
        self.assertEqual(launches[1], launches[2])
        self.assertEqual(json.loads(state.read_text())[plugin_id]["sha256"], launches[2])


class ScriptEntry(unittest.TestCase):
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
