"""Mocked producer/reader boundary tests; never operate on real rehearsal data."""

import errno
import json
from pathlib import Path
import unittest
from unittest.mock import Mock, patch

import rehearsal_operation as op
import rehearsal_storage_contract as storage
from artifact_retention import Refuse
from artifact_test_fixtures import temporary_directory


class ScopedFailurePublicationTest(unittest.TestCase):
    evidence = {"state": "failed_foreground_reaped", "exit_code": 42}

    def test_bounded_publication_requires_current_custody_before_inventory(self):
        from types import SimpleNamespace

        recovery = {"version": 1}
        with (patch.object(storage, "Path") as path,
              patch.object(storage, "_failed_scaffold_inventory") as inventory,
              patch.object(op, "new_json") as publish):
            path.return_value.__truediv__.return_value = SimpleNamespace(
                exists=lambda: False, is_symlink=lambda: False)
            with self.assertRaisesRegex(Refuse, "unqualified bounded failure provenance"):
                storage.publish_scoped_launch_failure(
                    "/unit-operation", "a" * 64, self.evidence, recovery=recovery)
            with self.assertRaisesRegex(Refuse, "inert owner custody changed"):
                op.publish_reaped_scoped_failure(
                    storage, "/unit-operation", "a" * 64, self.evidence, recovery,
                    require_current=Mock(side_effect=Refuse("inert owner custody changed")))
            inventory.assert_not_called()
            publish.assert_not_called()

    def test_scoped_inventory_stops_after_first_disqualifying_entry(self):
        from contextlib import nullcontext
        from types import SimpleNamespace

        for expected, names, matches, reads in (
            (None, (), True, 0),
            (None, ("first", "unused"), False, 1),
            ("expected", ("unexpected", "unused"), False, 1),
            ("expected", ("expected", "extra", "unused"), False, 2),
            ("expected", ("expected",), True, 1),
        ):
            with self.subTest(expected=expected, names=names):
                visited = []

                def entries():
                    for name in names:
                        visited.append(name)
                        yield SimpleNamespace(name=name)

                with patch.object(storage.os, "scandir", return_value=nullcontext(entries())):
                    self.assertEqual(storage._exact_scoped_inventory("/inert", expected), matches)
                self.assertEqual(visited, list(names[:reads]))

    def test_unavailable_canonical_path_is_typed_before_open(self):
        candidate = Path.cwd() / "inert-input"
        error = RuntimeError("inert resolution failure")
        with (patch.object(Path, "resolve", side_effect=error),
              patch.object(op.os, "open") as opener):
            with self.assertRaisesRegex(Refuse, "unable to resolve rehearsal file canonically") as caught:
                op.verified_file(candidate, 8)
        self.assertIs(caught.exception.__cause__, error)
        opener.assert_not_called()

    def assert_reaped_cause(self, error):
        with self.assertRaises(Refuse) as result:
            op.publish_reaped_scoped_failure(storage, Path("/unit-operation"), "a" * 64, self.evidence, None)
        known = result.exception.__cause__
        self.assertIsInstance(known, op.KnownForegroundFailure)
        self.assertEqual(known.evidence, self.evidence)
        self.assertIs(known.__cause__, error)

    def test_initial_provenance_io_preserves_only_reaped_exit_diagnostic(self):
        error = OSError(errno.EIO, "inert fdinfo unavailable")
        observe = Mock(side_effect=error)
        with (patch.object(storage, "publish_scoped_launch_failure") as publish,
              self.assertRaisesRegex(Refuse, "recovery provenance unavailable") as caught):
            op.read_reaped_scoped_failure_provenance(self.evidence, observe, "inert observation")
        observe.assert_called_once_with("inert observation")
        publish.assert_not_called()
        exit_cause = caught.exception.__cause__
        self.assertIsInstance(exit_cause, op.KnownForegroundFailure)
        self.assertEqual(exit_cause.evidence, self.evidence)
        self.assertIs(exit_cause.__cause__, error)

    def test_initial_provenance_refusal_preserves_only_reaped_exit_diagnostic(self):
        refusal = Refuse("inert owner custody changed")
        prior = ValueError("inert prior diagnostic")
        refusal.__cause__ = prior
        observe = Mock(side_effect=refusal)
        with (
            patch.object(storage, "publish_scoped_launch_failure") as publish,
            patch.object(op, "publish_reaped_scoped_failure") as publish_reaped,
            self.assertRaisesRegex(Refuse, "inert owner custody changed") as caught,
        ):
            op.read_reaped_scoped_failure_provenance(self.evidence, observe, "inert observation")
        self.assertIs(caught.exception, refusal)
        self.assertIs(type(caught.exception), Refuse)
        observe.assert_called_once_with("inert observation")
        publish_reaped.assert_not_called()
        publish.assert_not_called()
        exit_cause = caught.exception.__cause__
        self.assertIsInstance(exit_cause, op.KnownForegroundFailure)
        self.assertEqual(exit_cause.evidence, self.evidence)
        self.assertIs(exit_cause.__cause__, prior)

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
            with self.subTest(stage=stage), temporary_directory() as root:
                error = OSError(errno.EIO, "inert intent retirement unavailable")
                stat = Path(root).stat()
                stat = Mock(st_nlink=1, st_dev=stat.st_dev, st_ino=stat.st_ino, st_mode=stat.st_mode,
                            st_size=0, st_mtime_ns=stat.st_mtime_ns, st_ctime_ns=stat.st_ctime_ns)
                failure_path = Path("/unit-operation/failure.json")
                published = {}
                pre_retirement_lookup = iter([stat])
                pre_retirement_sync = iter([None])

                def write_record(path, record):
                    published[path] = json.dumps(record).encode()

                def fail_retirement(*_args, **_kwargs):
                    self.assertEqual(json.loads(published[failure_path]), self.evidence)
                    raise error

                def checked_lstat(*_args, **_kwargs):
                    return next(pre_retirement_lookup, None) or fail_retirement()

                def checked_sync(*args):
                    if next(pre_retirement_sync, False) is False:
                        fail_retirement(*args)

                with (patch.object(Path, "exists", new=lambda path: path.name.endswith("intent.json")),
                      patch.object(Path, "is_symlink", return_value=False),
                      patch.object(op, "verified_file", return_value=("", stat, json.dumps(pending).encode())),
                      patch.object(storage, "_resume_failed_scaffold"),
                      patch.object(op, "new_json", side_effect=write_record) as publish,
                      patch.object(op, "file_identity", return_value=(1, 2)),
                      patch.object(Path, "lstat", side_effect=checked_lstat if stage == "lstat" else None,
                                   return_value=stat),
                      patch.object(Path, "unlink", side_effect=fail_retirement if stage == "unlink" else None),
                      patch.object(op, "sync_directory", side_effect=checked_sync if stage == "sync" else None)):
                    # The first lookup/sync protects the already checked intent;
                    # inject at retirement, after completion publication.
                    self.assert_reaped_cause(error)
                    publish.assert_called_once_with(failure_path, self.evidence)
                    self.assertEqual(json.loads(published[failure_path]), self.evidence)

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
        with (temporary_directory() as directory,
              patch.object(storage, "SCOPED_FAILURE_RECORD_MAX_BYTES", size)):
            path = Path(directory) / "intent.json"
            storage._require_scoped_failure_record_size(pending)
            op.new_json(path, pending)
            _, _, raw = op.verified_file(path, size, retain_bytes=True)
            self.assertEqual(len(raw), size)
            self.assertEqual(json.loads(raw), pending)
