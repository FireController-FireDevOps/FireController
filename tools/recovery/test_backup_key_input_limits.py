"""Synthetic input bounds and independent backup-key outcomes."""
import json
import sys
import unittest
from unittest.mock import patch

import backup_key
import test_backup_key


class BackupKeyInputLimits(unittest.TestCase):
    def setUp(self):
        self.f = test_backup_key.BackupKey()
        self.f.setUp()
        self.addCleanup(self.f.doCleanups)

    def test_valid_prefix_cannot_hide_oversized_batch_or_stale_report(self):
        f = self.f
        space = " " * (4 << 20)
        f.result.write_text('{"failing_since":"stale"}' + space)
        f.batch.write_text(f.batch.read_text() + space)
        said = f.run_tool(code=1)
        self.assertNotIn("Traceback", said)
        report = json.loads(f.result.read_text())
        self.assertEqual(report["problem"], "batch settings")
        self.assertNotEqual(report["failing_since"], "stale")

    def test_local_limit_counts_bytes_and_allows_exact_boundary(self):
        path = self.f.root / "settings"
        path.write_text("éé", encoding="utf-8")
        with patch.object(backup_key, "MAX_LOCAL_BYTES", 4):
            self.assertEqual(backup_key.read_local(path), "éé")
            path.write_text("éé ", encoding="utf-8")
            with self.assertRaises(backup_key.Failed):
                backup_key.read_local(path)

    def test_large_destination_does_not_replace_setup_or_block_other_keys(self):
        f = self.f
        f.run_tool()
        folder = f.cloud / "place" / backup_key.FOLDER
        before = (folder / backup_key.SETUP).read_bytes()
        f.key("next-key")
        good = f.root / "offsite.json"
        bad = f.root / "too-large.json"
        bad.write_text(good.read_text() + " " * (4 << 20))
        f.batch.write_text(json.dumps({"configs": [str(bad), str(good)]}))
        said = f.run_tool(code=1)
        self.assertNotIn("Traceback", said)
        self.assertIn("destination-1: FAILED:", said)
        self.assertIn(b"password = next-key", (folder / backup_key.KEY).read_bytes())
        self.assertEqual((folder / backup_key.SETUP).read_bytes(), before)
        self.assertEqual(json.loads(f.result.read_text())["problem"], "destination-1")

    def test_commands_reject_extra_byte_and_discard_stderr(self):
        def run(count):
            return backup_key.bounded_output(
                [sys.executable, "-c", f"import sys; print('private', file=sys.stderr); sys.stdout.write('a'*{count})"],
                limit=64, timeout=10, description="fixture")
        self.assertEqual(run(64), (0, b"a" * 64))
        with self.assertRaisesRegex(backup_key.Failed, "^fixture exceeds the supported size$"):
            run(65)

    def test_rclone_uses_transfer_environment_and_kubernetes_keeps_its_context(self):
        import os
        f = self.f
        folder = backup_key.Folder("rclone", f.conf, "cloud:place", f.root)
        with patch.dict(os.environ, {"RCLONE_CONFIG_CLOUD_ROOT_FOLDER_ID": "fixture",
                                    "RCLONE_CONFIG": "other", "RCLONE_DRIVE_ROOT_FOLDER_ID": "other",
                                    "HTTPS_PROXY": "fixture-proxy", "KUBECONFIG": "fixture-config"}), \
                patch.object(backup_key, "bounded_output", return_value=(0, b'{"items":[]}')) as run:
            backup_key.cluster(["kubectl"], ["get", "deployment"], allow_empty=True)
            self.assertIsNone(run.call_args.kwargs.get("env"))
            for args in (("lsjson", "remote:"), ("cat", folder.base + backup_key.KEY),
                         ("copyto", "source", "target")):
                folder.run(*args)
                env = run.call_args.kwargs["env"]
                self.assertFalse(any(k.startswith("RCLONE_") for k in env))
                self.assertNotIn("KUBECONFIG", env)
                self.assertEqual(env["HTTPS_PROXY"], "fixture-proxy")
                self.assertEqual(env["HOME"], str(f.root))
