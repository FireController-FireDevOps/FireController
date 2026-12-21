"""Offline coverage for settings after an already-healthy rollout reconciles."""

import contextlib
import tempfile
import unittest
from pathlib import Path
from types import SimpleNamespace
from unittest.mock import Mock, patch

import deploy_host as host


class ReconciledRolloutSettingsTests(unittest.TestCase):
    def setUp(self):
        stack = contextlib.ExitStack()
        self.addCleanup(stack.close)
        root = Path(stack.enter_context(tempfile.TemporaryDirectory()))
        instance = root / "instance"
        instance.write_text("synthetic-instance")
        self.source = "a" * 40
        self.digest = "b" * 64
        self.image = "localhost/example@sha256:" + "c" * 64
        controllers = [{"name": "controller", "image": self.image,
                        "resources": {"limits": {"memory": "1536Mi"}}}]
        before = {"spec": {"template": {
            "metadata": {"annotations": {"firecontroller.dev/source-commit": self.source}},
            "spec": {"containers": controllers},
        }}}
        patch_values = {
            "DEPLOY_LOCK": root / "deploy.lock",
            "INSTANCE_FILE": instance,
            "URL": "https://example.invalid",
            "sha256": Mock(return_value=self.digest),
            "_ensure_helper_generation_lease": Mock(return_value=root / "lease"),
            "flock_wait": Mock(side_effect=[contextlib.nullcontext(Mock(fileno=lambda fd=fd: fd))
                                           for fd in (10, 11, 12)]),
            "kubectl_json": Mock(return_value=before),
            "_reconcile_pending_helpers_locked": Mock(return_value=True),
            "snapshot": Mock(return_value=instance),
            "rehearse_migration": Mock(return_value={}),
            "_install_helpers_locked": Mock(return_value=False),
            "_begin_helper_rollout_locked": Mock(),
            "verify": Mock(return_value={}),
            "verify_assets": Mock(return_value={}),
            "_select_verified_helper_generation_locked": Mock(return_value={"current": {"source": self.source}}),
            "prune_after_deploy": Mock(return_value={}),
            "prune_staging": Mock(return_value={}),
            "log": Mock(),
        }
        for name, value in patch_values.items():
            stack.enter_context(patch.object(host, name, value))
        self.run_rollout = stack.enter_context(patch.object(host.subprocess, "run", return_value=SimpleNamespace(
            returncode=0, stdout="", stderr="")))
        self.args = ["--source", self.source, "--fcd-sha256", self.digest, "--image", self.image,
                     "--fcd", str(root / "fcd"), "--memory-limit", "2048Mi",
                     "--retention-mode", "dry-run", "--tmp-size-limit", "256Mi",
                     "--backup-max-bytes", "1048576", "--require-idle"]

    def test_healthy_exact_retry_still_rolls_out_requested_settings_under_custody(self):
        self.assertEqual(host.main(self.args), 0)
        host._reconcile_pending_helpers_locked.assert_called_once()
        host.rehearse_migration.assert_called_once()
        host._begin_helper_rollout_locked.assert_called_once()
        self.run_rollout.assert_called_once()
        command = self.run_rollout.call_args.args[0]
        for name, expected in (("--memory-limit", "2048Mi"), ("--retention-mode", "dry-run"),
                               ("--tmp-size-limit", "256Mi"), ("--backup-max-bytes", "1048576")):
            self.assertEqual(command[command.index(name) + 1], expected)
        self.assertIn("--require-idle", command)
        self.assertEqual(self.run_rollout.call_args.kwargs["pass_fds"], (10, 11, 12))
        host.verify.assert_called_once_with(self.source, self.image)
        host._select_verified_helper_generation_locked.assert_called_once()

    def test_verified_recovery_retry_refuses_to_silently_drop_recovery_flag(self):
        with self.assertRaisesRegex(host.DeployError, "retry without --recover-crashloop"):
            host.main(self.args[:-1] + ["--recover-crashloop"])
        host._reconcile_pending_helpers_locked.assert_called_once()
        host.snapshot.assert_not_called()
        host._begin_helper_rollout_locked.assert_not_called()
        self.run_rollout.assert_not_called()
