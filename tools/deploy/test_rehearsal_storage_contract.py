import hashlib
import json
from pathlib import Path
import tempfile
import unittest
from unittest.mock import patch

import rehearsal_operation as op
from rehearsal_storage_contract import (publish_report, validate_policy,
                                        retire_failed_launch_scaffold)
from artifact_retention import Refuse


class ReportTests(unittest.TestCase):
    def setUp(self):
        self.tmp = tempfile.TemporaryDirectory()
        self.addCleanup(self.tmp.cleanup)
        self.root = Path(self.tmp.name)
        (self.root / "output").mkdir()
        self.staged = self.root / "output" / "rehearsal.json"
        self.target = self.root / "rehearsal.json"
        self.revision = "a" * 40
        self.staged.write_text(json.dumps(dict(state="passed", source_revision=self.revision,
            harness="candidate-specific-schema-init-v1", existing_table_counts_unchanged=True,
            existing_table_logical_digests_unchanged=True, provider_workers_constructed=False,
            tables={"ordinary": {"rows": 2, "sha256": "d"*64}})))

    def test_durable_report_keeps_exact_inode_and_digest(self):
        original = self.staged.stat()
        expected = hashlib.sha256(self.staged.read_bytes()).hexdigest()
        digest, semantic = publish_report(self.root, self.revision)
        self.assertEqual(digest, expected)
        self.assertEqual(op.checked_report(self.target, self.revision), (digest, semantic))
        self.assertEqual(self.target.stat().st_ino, original.st_ino)
        self.assertEqual(self.target.stat().st_nlink, 1)
        self.assertFalse(self.staged.parent.exists())

    def test_existing_report_not_overwritten(self):
        self.target.write_text("original")
        with self.assertRaises(Refuse):
            publish_report(self.root, self.revision)
        self.assertEqual(self.target.read_text(), "original")
        self.assertTrue(self.staged.exists())

    def test_wrong_and_shared_reports_do_not_publish(self):
        with self.assertRaises(Refuse):
            publish_report(self.root, "b"*40)
        alias = self.root / "outside-report"
        alias.hardlink_to(self.staged)
        with self.assertRaises(Refuse):
            publish_report(self.root, self.revision)
        self.assertFalse(self.target.exists())

    def test_old_runner_refuses_before_staging(self):
        args = dict(abi="fc-rehearsal-storage-v1", aggregate_bytes=32*1024**2,
                    protected_root="/", launcher="/not-installed",
                    launcher_sha256="b"*64, qualified_runner_sha256="c"*64)
        with self.assertRaisesRegex(Refuse, "runner digest not qualified"):
            op.execute(self.root, "/no-lease", "/no-source", "a"*64,
                       "/no-runner", "a"*64, self.revision, "unused", storage_policy=args)
        self.assertFalse((self.root / "unused").exists())
        self.assertIs(validate_policy(args, "c"*64), args)


    def test_scoped_failure_only_retires_empty_exact_scaffold(self):
        (self.root / "tmp").mkdir()
        launcher = self.root / "write-scope"
        launcher.write_bytes(b"fixture scoped launcher")
        sha = hashlib.sha256(launcher.read_bytes()).hexdigest()
        with self.assertRaisesRegex(Refuse, "output remains unresolved"):
            retire_failed_launch_scaffold(self.root, sha)
        self.assertTrue(launcher.exists())
        self.assertTrue(self.staged.exists())
        self.staged.unlink()
        with self.assertRaisesRegex(Refuse, "identity mismatch"):
            retire_failed_launch_scaffold(self.root, "b"*64)
        self.assertTrue(launcher.exists())
        retire_failed_launch_scaffold(self.root, sha)
        self.assertFalse(launcher.exists())
        self.assertFalse((self.root / "output").exists())
        self.assertTrue((self.root / "tmp").exists())
        self.assertFalse(self.target.exists())

    def test_late_report_name_replacement_cannot_confirm_success(self):
        conflicting = b"distinct external contents"
        original_sync = op.sync_directory
        def race(path):
            original_sync(path)
            if path == self.root and not self.staged.parent.exists():
                self.target.unlink()
                self.target.write_bytes(conflicting)
        with patch.object(op, "sync_directory", side_effect=race), self.assertRaises(Refuse):
            publish_report(self.root, self.revision)
        self.assertEqual(self.target.read_bytes(), conflicting)
