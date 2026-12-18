"""Collector acceptance requires a separately observed successful producer handoff."""
import errno
import fcntl
import hashlib
import json
import os
from pathlib import Path
import stat
import sys
from types import SimpleNamespace
import unittest

from artifact_test_fixtures import captured_report, temporary_root
from unittest.mock import patch

import artifact_operation as operation
import artifact_retention as retention


class PublicationHandoffTests(unittest.TestCase):
    def setUp(self):
        self.root = temporary_root(self)
        self.lease = self.root / "lease"
        self.lease.touch(mode=0o600)
        self.manifest = self.root / "manifest.json"
        self.receipt = self.root / "terminal.json"
        self.witness = retention.receipt_witness_path(self.receipt)
        self.source, self.recovery = self.root / "source", self.root / "recovery"
        for path in (self.source, self.recovery):
            path.write_bytes(b"fixture")
        entry = dict(path=self.source.name, recovery_path=self.recovery.name, revision="3" * 40,
                     sha256=hashlib.sha256(b"fixture").hexdigest(), kind="build", terminal=True, expires_at=0)
        self.manifest.write_text(json.dumps({"version": 1, "workflow_receipt": self.receipt.name,
                                             "artifacts": [entry]}))
        self.args = SimpleNamespace(root=self.root, manifest=self.manifest, max_verify_bytes=1024,
                                    current_revision="1" * 40, verified_rollback_revision="2" * 40,
                                    min_free_bytes=0)

    def collect(self, *, apply, attestation=None):
        self.args.apply = apply
        self.args.publication_attestation = attestation
        with retention.open_lease(self.lease) as held, patch.object(retention, "active_paths", return_value=[]):
            fcntl.flock(held, fcntl.LOCK_EX | fcntl.LOCK_NB)
            return retention.collect_locked(self.args, held)

    def test_unqualified_terminal_enrollment_never_starts_a_producer(self):
        manifest = json.loads(self.manifest.read_bytes())
        valid = manifest["artifacts"][0]
        for entry in (dict(valid, kind="unfinished"), {k: v for k, v in valid.items() if k != "terminal"}):
            with self.subTest(entry=entry):
                self.manifest.write_text(json.dumps(dict(manifest, artifacts=[entry])))
                with patch.object(operation.subprocess, "Popen") as spawn, self.assertRaisesRegex(
                        retention.Refuse, "terminal build or rehearsal-copy"):
                    operation.execute(self.root, self.lease, ["ordinary-producer"], self.manifest)
                spawn.assert_not_called()
                self.assertFalse(self.receipt.exists())

    def test_witness_sync_and_unlink_failure_leaves_inspectable_but_no_success_handoff(self):
        sync, unlink = os.fsync, os.unlink

        def fail_witness_parent_sync(fd):
            if stat.S_ISDIR(os.fstat(fd).st_mode) and self.witness.exists():
                raise OSError(errno.EIO, "fixture witness sync failure")
            return sync(fd)

        def fail_witness_unlink(path, *args, **kwargs):
            if os.fspath(path) == self.witness.name:
                raise OSError(errno.EIO, "fixture witness rollback failure")
            return unlink(path, *args, **kwargs)

        argv = [operation.__file__, "--root", str(self.root), "--lock-file", str(self.lease),
                "--manifest", str(self.manifest), "--", sys.executable, "-c", "pass"]
        with captured_report() as stdout:
            with patch.object(sys, "argv", argv), patch.object(os, "fsync", side_effect=fail_witness_parent_sync), \
                    patch.object(os, "unlink", side_effect=fail_witness_unlink), \
                    self.assertRaisesRegex(OSError, "witness rollback failure"):
                operation.main()
            stdout.seek(0)
            self.assertEqual(stdout.read(), "")
        self.assertEqual(json.loads(self.witness.read_bytes()),
                         retention.receipt_witness(self.receipt.read_bytes(), self.receipt.stat()))
        self.assertEqual(self.collect(apply=False)["files"][0]["state"], "eligible")
        # The faults have cleared, and both visible files still match exactly.
        # Without the separately observed producer handoff, refuse apply.
        for value in (None, "a" * 64):
            with self.assertRaisesRegex(retention.Refuse, "producer success attestation"):
                self.collect(apply=True, attestation=value)
        for path in (self.source, self.recovery):
            self.assertEqual(path.read_bytes(), b"fixture")
        self.assertTrue(self.receipt.exists())
        self.assertTrue(self.witness.exists())

    def observed_success_token(self):
        argv = [operation.__file__, "--root", str(self.root), "--lock-file", str(self.lease),
                "--manifest", str(self.manifest), "--", "fixture-producer"]
        process = SimpleNamespace(pid=1, wait=lambda: 0)
        with captured_report() as stdout, patch.object(sys, "argv", argv), \
                patch.object(operation.subprocess, "Popen", return_value=process) as spawn, \
                patch.object(operation.os, "killpg", side_effect=ProcessLookupError):
            operation.main()
            spawn.assert_called_once()
            stdout.seek(0)
            observed = json.load(stdout)
        token = observed.pop("publication_attestation")
        self.assertEqual(observed, json.loads(self.receipt.read_bytes()))
        self.assertNotIn(token, self.receipt.read_text())
        self.assertNotIn(token, self.witness.read_text())
        return token

    def test_original_witness_permits_observed_removal(self):
        token = self.observed_success_token()
        self.assertEqual(self.collect(apply=True, attestation=token)["files"][0]["state"], "removed")
        self.assertFalse(self.source.exists())
        self.assertEqual(self.recovery.read_bytes(), b"fixture")

    def test_replaced_witness_cannot_authorize_first_apply(self):
        token = self.observed_success_token()
        self.assertEqual(self.collect(apply=False)["files"][0]["state"], "eligible")
        old = self.witness
        renamed = old.with_name("displaced")
        old.rename(renamed)
        old.write_bytes(renamed.read_bytes())
        old.chmod(0o600)
        with self.assertRaisesRegex(retention.Refuse, "producer success attestation"):
            self.collect(apply=True, attestation=token)
        self.assertEqual(self.source.read_bytes(), b"fixture")
        self.assertEqual(self.recovery.read_bytes(), b"fixture")
