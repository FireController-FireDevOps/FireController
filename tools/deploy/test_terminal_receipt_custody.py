"""Focused Linux receipt/custody regressions; all writes use disposable files."""
import errno
import fcntl
import hashlib
import json
import os
from pathlib import Path
import stat
import sys
import tempfile
from types import SimpleNamespace
import unittest
from unittest.mock import patch

import artifact_operation
import artifact_retention as retention
import bounded_rehearsal as bounded
import failed_equivalent_repair as repair
import rehearsal_operation as operation
from test_bounded_rehearsal import BoundedFixture


class PublicationTests(unittest.TestCase):
    def test_partial_serialization_and_file_sync_fail_before_final_link(self):
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            final = root / "terminal.json"

            def partial(record, stream, **unused):
                stream.write('{"state":')
                raise OSError(errno.EIO, "fixture serialization stopped")

            with patch.object(retention.json, "dump", side_effect=partial), self.assertRaises(OSError):
                operation.new_json(final, {"state": "terminal"})
            self.assertEqual(list(root.iterdir()), [])
            with patch.object(retention.os, "fsync", side_effect=OSError(errno.EIO, "fixture fsync")), \
                    self.assertRaises(OSError):
                operation.new_json(final, {"state": "terminal"})
            self.assertEqual(list(root.iterdir()), [])
            operation.new_json(final, {"state": "terminal"})
            self.assertEqual(json.loads(final.read_text()), {"state": "terminal"})

    def test_sync_error_rolls_back_own_name_and_no_overwrite_keeps_existing(self):
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            final = root / "terminal.json"
            fsync = os.fsync
            seen_published = False

            def first_directory_sync_fails(fd):
                nonlocal seen_published
                if stat.S_ISDIR(os.fstat(fd).st_mode) and not seen_published:
                    seen_published = True
                    self.assertEqual(json.loads(final.read_text()), {"state": "terminal"})
                    raise OSError(errno.EIO, "fixture directory fsync")
                fsync(fd)

            with patch.object(retention.os, "fsync", side_effect=first_directory_sync_fails), \
                    self.assertRaises(OSError):
                operation.new_json(final, {"state": "terminal"})
            self.assertTrue(seen_published)
            self.assertEqual(list(root.iterdir()), [])
            final.write_text('{"state":"existing"}')
            with self.assertRaises(FileExistsError):
                operation.new_json(final, {"state": "terminal"})
            self.assertEqual(json.loads(final.read_text()), {"state": "existing"})

    def test_unsupported_anonymous_storage_refuses_without_creating_record(self):
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            original = os.open

            def unavailable(path, mode, *args, **kwargs):
                if mode & os.O_TMPFILE == os.O_TMPFILE:
                    raise OSError(errno.EOPNOTSUPP, "fixture filesystem")
                return original(path, mode, *args, **kwargs)

            with patch.object(retention.os, "open", side_effect=unavailable), \
                    self.assertRaisesRegex(retention.Refuse, "anonymous receipt staging unavailable"):
                operation.new_json(root / "terminal.json", {})
            self.assertEqual(list(root.iterdir()), [])


class InterruptedDispositionTests(BoundedFixture, unittest.TestCase):
    def test_real_absent_output_repair_after_unpublished_receipt(self):
        self.set_runner('raise SystemExit(7)')
        normal_publish = operation.new_json

        def fail_final_sync(path, body):
            if path.name != 'failed-equivalent-disposal.json':
                return normal_publish(path, body)
            with patch.object(retention.os, "fsync", side_effect=OSError(errno.EIO, "fixture fsync")):
                return normal_publish(path, body)

        with (patch.object(operation, "new_json", side_effect=fail_final_sync) as publish,
              self.assertRaises(operation.KnownForegroundFailure) as failure):
            self.bounded(discard_failed_equivalent=True)
        self.assertEqual(failure.exception.evidence['exit_code'], 7)
        self.assertIsInstance(failure.exception.__cause__, OSError)
        self.assertEqual(sum(call.args[0].name == 'failed-equivalent-disposal.json'
                             for call in publish.call_args_list), 1)
        work = self.root / 'first'
        self.assertFalse((work / 'data/firecontroller.sqlite').exists())
        self.assertFalse((work / 'failed-equivalent-disposal.json').exists())
        self.assertTrue((work / 'failed-disposal-intent.json').exists())
        with self.assertRaisesRegex(retention.Refuse, 'explicit disposition'):
            bounded.admit(self.root)
        self.assertEqual(repair.settle_absent(self.args, budget_lease=self.budget,
                                             source_lease=self.source_lock)['state'],
                         'failed_equivalent_output_removed')
        self.assertEqual(bounded.admit(self.root), self.root)
        self.assertTrue((work / 'failure.json').exists())
        self.assertEqual(self.source.read_bytes(), self.original)


class EnrollmentTests(unittest.TestCase):
    def setUp(self):
        self.tmp = tempfile.TemporaryDirectory()
        self.addCleanup(self.tmp.cleanup)
        self.root = Path(self.tmp.name).resolve()
        self.lease = self.root / "lease"
        self.lease.touch(mode=0o600)
        self.manifest = self.root / "manifest.json"
        self.receipt = self.root / "receipt.json"
        self.old = self.root / "old"
        self.recovery = self.root / "recovery"
        self.recovery.write_bytes(b"copy")
        self.manifest.write_text(json.dumps({"version": 1, "workflow_receipt": self.receipt.name,
            "artifacts": [{"path": self.old.name, "recovery_path": self.recovery.name,
                "revision": "3" * 40, "sha256": hashlib.sha256(b"copy").hexdigest(),
                "kind": "build", "terminal": True, "expires_at": 1}]}))

    def run_operation(self, body):
        result = artifact_operation.execute(self.root, self.lease, [sys.executable, "-c", body], self.manifest)
        self.attestation = result.pop("publication_attestation")
        return result

    def collect(self, *, apply=True):
        args = SimpleNamespace(root=self.root, manifest=self.manifest, current_revision="1" * 40,
                               verified_rollback_revision="2" * 40, apply=apply,
                               max_verify_bytes=1024, min_free_bytes=0,
                               publication_attestation=getattr(self, "attestation", None))
        with retention.open_lease(self.lease) as lease, patch.object(retention, "active_paths", return_value=[]):
            fcntl.flock(lease, fcntl.LOCK_EX | fcntl.LOCK_NB)
            return retention.collect_locked(args, lease)["files"][0]

    def test_enrolled_exact_file_may_be_deleted_but_not_byte_identical_successor(self):
        minted = self.run_operation("from pathlib import Path; Path('old').write_bytes(b'copy')")
        self.assertEqual(minted["artifact_identities"], [retention.artifact_identity(self.old.stat())])
        self.assertEqual(self.collect()["state"], "removed")
        self.assertEqual(self.collect()["reason"], "already_absent")
        artifact_operation.execute(self.root, self.lease,
            [sys.executable, "-c", "from pathlib import Path; Path('old').write_bytes(b'copy')"],
            producer_only=True)
        self.assertEqual(self.collect()["reason"], "artifact_instance_not_enrolled")
        self.assertEqual(self.old.read_bytes(), self.recovery.read_bytes())

    def test_absent_during_enrollment_does_not_bind_later_file(self):
        self.assertEqual(self.run_operation("pass")["artifact_identities"], [None])
        self.old.write_bytes(b"copy")
        self.assertEqual(self.collect()["reason"], "artifact_instance_not_enrolled")
        self.assertTrue(self.old.exists())

    def test_legacy_receipt_audit_preserves_existing_copy_but_apply_fails(self):
        minted = self.run_operation("from pathlib import Path; Path('old').write_bytes(b'copy')")
        del minted["identity_version"], minted["artifact_identities"]
        self.receipt.write_text(json.dumps(minted))
        self.assertEqual(self.collect(apply=False)["reason"], "artifact_instance_not_enrolled")
        with self.assertRaisesRegex(retention.Refuse, "legacy receipt cannot authorize deletion"):
            self.collect()
        self.assertTrue(self.old.exists())
        self.assertEqual(self.recovery.read_bytes(), b"copy")
