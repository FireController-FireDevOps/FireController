"""Mocked producer/reader boundary tests; never operate on real rehearsal data."""

import errno
import json
from pathlib import Path
import tempfile
import unittest
from unittest.mock import Mock, patch

import rehearsal_operation as op
import rehearsal_storage_contract as storage
from artifact_retention import Refuse


class ScopedFailurePublicationTest(unittest.TestCase):
    evidence = {"state": "failed_foreground_reaped", "exit_code": 42}

    def assert_reaped_cause(self, error):
        with self.assertRaises(Refuse) as result:
            op.publish_reaped_scoped_failure(storage, Path("/unit-operation"), "a" * 64, self.evidence, None)
        known = result.exception.__cause__
        self.assertIsInstance(known, op.KnownForegroundFailure)
        self.assertEqual(known.evidence, self.evidence)
        self.assertIs(known.__cause__, error)

    def test_inventory_io_retains_known_exit_without_publishing(self):
        error = OSError(errno.EIO, "inert scaffold inspection unavailable")
        with (patch.object(Path, "exists", return_value=False),
              patch.object(Path, "is_symlink", return_value=False),
              patch.object(storage, "_failed_scaffold_inventory", side_effect=error),
              patch.object(op, "new_json") as publish):
            self.assert_reaped_cause(error)
            publish.assert_not_called()

    def test_retirement_io_retains_known_exit_after_durable_completion_publish(self):
        pending = {
            "state": "scoped_failure_cleanup_pending",
            "launcher_sha256": "a" * 64,
            "evidence": self.evidence,
            "scaffold": {},
        }
        for stage in ("lstat", "unlink", "sync"):
            with self.subTest(stage=stage), tempfile.TemporaryDirectory() as root:
                error = OSError(errno.EIO, "inert intent retirement unavailable")
                stat = Path(root).stat()
                stat = Mock(st_nlink=1, st_dev=stat.st_dev, st_ino=stat.st_ino, st_mode=stat.st_mode,
                            st_size=0, st_mtime_ns=stat.st_mtime_ns, st_ctime_ns=stat.st_ctime_ns)
                with (patch.object(Path, "exists", new=lambda path: path.name.endswith("intent.json")),
                      patch.object(Path, "is_symlink", return_value=False),
                      patch.object(op, "verified_file", return_value=("", stat, json.dumps(pending).encode())),
                      patch.object(storage, "_resume_failed_scaffold"),
                      patch.object(op, "new_json") as publish,
                      patch.object(op, "file_identity", return_value=(1, 2)),
                      patch.object(Path, "lstat", side_effect=error if stage == "lstat" else None, return_value=stat),
                      patch.object(Path, "unlink", side_effect=error if stage == "unlink" else None),
                      patch.object(op, "sync_directory", side_effect=error if stage == "sync" else None)):
                    self.assert_reaped_cause(error)
                    publish.assert_called_once_with(Path("/unit-operation/failure.json"), self.evidence)

    def test_record_limit_checks_writer_bytes_before_any_publication(self):
        evidence = {**self.evidence, "ordinary_label": "caf\u00e9"}
        pending = {
            "state": "scoped_failure_cleanup_pending",
            "launcher_sha256": "a" * 64,
            "evidence": evidence,
            "scaffold": {},
        }
        size = len(json.dumps(pending, sort_keys=True).encode("utf-8"))
        with (patch.object(storage, "SCOPED_FAILURE_RECORD_MAX_BYTES", size - 1),
              patch.object(Path, "exists", return_value=False),
              patch.object(Path, "is_symlink", return_value=False),
              patch.object(storage, "_failed_scaffold_inventory", return_value={}),
              patch.object(storage, "_resume_failed_scaffold") as remove,
              patch.object(op, "new_json") as publish,
              patch.object(op, "verified_file") as read):
            with self.assertRaisesRegex(Refuse, "exceeds the recovery limit"):
                storage.publish_scoped_launch_failure("/unit-operation", "a" * 64, evidence)
            publish.assert_not_called()
            read.assert_not_called()
            remove.assert_not_called()
        with patch.object(storage, "SCOPED_FAILURE_RECORD_MAX_BYTES", size):
            storage._require_scoped_failure_record_size(pending)
