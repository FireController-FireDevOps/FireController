import os
import errno
import hashlib
import json
from pathlib import Path
import tempfile
import unittest
from unittest.mock import patch

import rehearsal_operation as op
from rehearsal_storage_contract import (publish_scoped_launch_failure, validate_policy,
                                        retire_failed_launch_scaffold, resume_report_handoff,
                                        prepare_report_handoff, finish_report_handoff,
                                        read_installer_policy, ScopedFailureOutputUnresolved)
from artifact_retention import Refuse


class MockedReportPublicationOrderingTests(unittest.TestCase):
    def test_post_link_directory_sync_returns_before_staged_removal_and_completion(self):
        work = Path("/synthetic-report-ordering")
        output = work / "output"
        staged = output / "rehearsal.json"
        canonical = work / "rehearsal.json"
        present = {work, output, staged}
        order = []
        hashes = ("report-fixture-digest", "semantic-fixture-digest")

        def read_stat(path):
            if path not in present:
                raise FileNotFoundError(path)
            directory = path in (work, output)
            inode = 1 if path == work else 2 if path == output else 3
            links = 2 if directory else int(staged in present) + int(canonical in present)
            mode = 0o40700 if directory else 0o100600
            return os.stat_result((mode, inode, 10, links, 0, 0, 0, 0, 0, 0))

        def link_report(source, target, *, follow_symlinks):
            self.assertEqual((source, target, follow_symlinks), (staged, canonical, False))
            self.assertNotIn(canonical, present)
            present.add(canonical)
            order.append("canonical-link")

        def sync_directory(directory):
            if directory == work and {staged, canonical} <= present:
                # This callback returns synchronously at the simulated successful fsync boundary.
                order.append("post-link-work-sync-returned")

        def remove_staged(path):
            self.assertEqual(path, staged)
            self.assertEqual(order, ["canonical-link", "post-link-work-sync-returned"])
            present.remove(path)
            order.append("staged-removed")

        def remove_output(path):
            self.assertEqual(path, output)
            present.remove(path)

        with (patch.object(Path, "lstat", read_stat),
              patch.object(Path, "is_mount", return_value=False),
              patch.object(Path, "unlink", remove_staged),
              patch.object(Path, "rmdir", remove_output),
              patch("rehearsal_storage_contract.os.link", side_effect=link_report),
              patch("rehearsal_storage_contract._exact_scoped_inventory", return_value=True),
              patch.object(op, "checked_report", return_value=hashes),
              patch.object(op, "sync_directory", side_effect=sync_directory)):
            result = resume_report_handoff(
                work, "a" * 40, work_identity=(10, 1), output_identity=(10, 2),
                report_identity=(10, 3), report_hashes=hashes, require_current=lambda: None,
            )
            order.append("completion")
        self.assertEqual(result, hashes)
        self.assertEqual(present, {work, canonical})
        self.assertEqual(order, [
            "canonical-link", "post-link-work-sync-returned", "staged-removed", "completion",
        ])


class ReportTests(unittest.TestCase):
    def setUp(self):
        self.tmp = tempfile.TemporaryDirectory()
        self.addCleanup(self.tmp.cleanup)
        self.root = Path(self.tmp.name).resolve()
        (self.root / "output").mkdir()
        (self.root / "data").mkdir(mode=0o700)
        self.staged = self.root / "output" / "rehearsal.json"
        self.target = self.root / "rehearsal.json"
        self.revision = "a" * 40
        self.staged.write_text(json.dumps(dict(state="passed", source_revision=self.revision,
            harness="candidate-specific-schema-init-v1", existing_table_counts_unchanged=True,
            existing_table_logical_digests_unchanged=True, provider_workers_constructed=False,
            tables={"ordinary": {"rows": 2, "sha256": "d"*64}})))

    def _publish_through_owner_handoff(self, revision):
        require_current = lambda: None
        data = (self.root / "data").stat()
        _, _, pins = prepare_report_handoff(
            self.root, revision, {"operation": "fixture"},
            {"exit_code": 0, "data_identity": [data.st_dev, data.st_ino]}, require_current
        )
        return resume_report_handoff(self.root, revision, require_current=require_current, **pins)

    def test_same_inode_still_requires_the_original_mount(self):
        from rehearsal_storage_contract import require_pinned_root

        info = self.root.lstat()
        with (patch("rehearsal_storage_contract._open_current_root", return_value=22) as opened,
              patch("rehearsal_storage_contract.os.fstat", return_value=info),
              patch("rehearsal_storage_contract.os.close") as closed,
              patch("rehearsal_storage_contract._opened_mount_identity", side_effect=(11, 12))):
            with self.assertRaisesRegex(Refuse, "mount changed after admission"):
                require_pinned_root(self.root, 21)
            opened.assert_called_once_with(self.root)
            closed.assert_called_once_with(22)
        with (patch("rehearsal_storage_contract._open_current_root", return_value=22),
              patch("rehearsal_storage_contract.os.fstat", return_value=info),
              patch("rehearsal_storage_contract.os.close"),
              patch("rehearsal_storage_contract._opened_mount_identity", return_value=11)):
            self.assertEqual(require_pinned_root(self.root, 21), 11)

    def test_durable_report_keeps_exact_inode_and_digest(self):
        original = self.staged.stat()
        expected = hashlib.sha256(self.staged.read_bytes()).hexdigest()
        digest, semantic = self._publish_through_owner_handoff(self.revision)
        self.assertEqual(digest, expected)
        self.assertEqual(op.checked_report(self.target, self.revision), (digest, semantic))
        self.assertEqual(self.target.stat().st_ino, original.st_ino)
        self.assertEqual(self.target.stat().st_nlink, 1)
        self.assertFalse(self.staged.parent.exists())

    def test_report_link_is_directory_synced_before_real_staged_unlink(self):
        sync_directory, unlink = op.sync_directory, Path.unlink
        synced = []
        staged_removals = []

        def observe_successful_sync(directory):
            sync_directory(directory)
            if directory == self.root and self.staged.exists() and self.target.exists():
                synced.append(self.target.stat())

        def check_staged_removal(path, *args, **kwargs):
            if path == self.staged:
                self.assertEqual(len(synced), 1)
                current = self.staged.stat()
                self.assertEqual((synced[0].st_dev, synced[0].st_ino, synced[0].st_nlink),
                                 (current.st_dev, current.st_ino, 2))
                staged_removals.append(path)
            return unlink(path, *args, **kwargs)

        with (patch.object(op, "sync_directory", side_effect=observe_successful_sync),
              patch.object(Path, "unlink", check_staged_removal)):
            self._publish_through_owner_handoff(self.revision)

        self.assertEqual(staged_removals, [self.staged])
        self.assertEqual(self.target.stat().st_nlink, 1)
        self.assertFalse(self.staged.exists())

    def test_existing_report_not_overwritten(self):
        self.target.write_text("original")
        with self.assertRaisesRegex(Refuse, "report handoff identity or bytes changed"):
            self._publish_through_owner_handoff(self.revision)
        self.assertEqual(self.target.read_text(), "original")
        self.assertTrue(self.staged.exists())

    def test_wrong_and_shared_reports_do_not_publish(self):
        with self.assertRaisesRegex(Refuse, "rehearsal proof refused"):
            self._publish_through_owner_handoff("b"*40)
        alias = self.root / "outside-report"
        alias.hardlink_to(self.staged)
        with self.assertRaisesRegex(Refuse, "non-exclusive or changed scoped report"):
            self._publish_through_owner_handoff(self.revision)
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


    def test_installer_policy_nested_parser_refusal_is_typed(self):
        with (patch.object(op, "verified_file", return_value=(None, None, b"{}")) as read,
              patch("artifact_retention.json.loads", side_effect=RecursionError)):
            with self.assertRaisesRegex(Refuse, "cannot load installer storage policy") as caught:
                read_installer_policy(self.root / "policy.json")
        self.assertIsInstance(caught.exception.__cause__, Refuse)
        self.assertRegex(str(caught.exception.__cause__), "nesting exceeds parser limit")
        read.assert_called_once_with(self.root / "policy.json", 32768, retain_bytes=True)

    def test_nonempty_output_refusal_requires_clean_tmp_and_exact_scaffold(self):
        (self.root / "tmp").mkdir()
        spare = self.root / "tmp" / "retained"
        spare.touch()
        launcher = self.root / "write-scope"
        launcher.write_bytes(b"fixture scoped launcher")
        sha = hashlib.sha256(launcher.read_bytes()).hexdigest()
        with self.assertRaises(Refuse) as caught:
            retire_failed_launch_scaffold(self.root, sha)
        self.assertEqual(str(caught.exception), "scoped failure output remains unresolved")
        self.assertNotIsInstance(caught.exception, ScopedFailureOutputUnresolved)
        self.assertTrue(spare.is_file())
        self.assertTrue(self.staged.is_file())
        self.assertTrue(launcher.is_file())

        spare.unlink()
        with self.assertRaisesRegex(ScopedFailureOutputUnresolved, "scoped failure output remains unresolved"):
            retire_failed_launch_scaffold(self.root, sha)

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

    def test_scoped_failure_publication_io_retains_reaped_and_io_causes(self):
        (self.root / "tmp").mkdir()
        self.staged.unlink()
        launcher = self.root / "write-scope"
        launcher.write_bytes(b"fixture scoped launcher")
        sha = hashlib.sha256(launcher.read_bytes()).hexdigest()
        evidence = {"state": "failed_foreground_reaped", "exit_code": 42}
        publish = op.new_json
        for record in ("scoped-failure-intent.json", "failure.json"):
            with self.subTest(record=record):
                error = OSError(errno.ENOSPC, "fixture publication stopped")
                def refuse(path, value):
                    if path.name == record:
                        raise error
                    return publish(path, value)

                with patch.object(op, "new_json", side_effect=refuse):
                    with self.assertRaisesRegex(Refuse, "publication remains unresolved") as result:
                        op.publish_reaped_scoped_failure(
                            __import__("rehearsal_storage_contract"), self.root, sha, evidence, None,
                        )
                known = result.exception.__cause__
                self.assertIsInstance(known, op.KnownForegroundFailure)
                self.assertEqual(known.evidence, evidence)
                self.assertIs(known.__cause__, error)
                self.assertFalse((self.root / "failure.json").exists())
                if record == "scoped-failure-intent.json":
                    self.assertTrue(launcher.exists())
                    self.assertFalse((self.root / record).exists())
                else:
                    self.assertTrue((self.root / "scoped-failure-intent.json").exists())

    def test_final_supervised_custody_error_preserves_pending_without_completion(self):
        (self.root / "tmp").mkdir()
        self.staged.unlink()
        launcher = self.root / "write-scope"
        launcher.write_bytes(b"inert fixture launcher")
        digest = hashlib.sha256(launcher.read_bytes()).hexdigest()
        failure = OSError(errno.EIO, "fixture custody check failed")
        evidence = {"state": "qualified_supervised_failure_evidence_only", "exit_code": 45}

        def require_current():
            if not launcher.exists():
                raise failure

        with self.assertRaisesRegex(Refuse, "cleanup remains unresolved") as caught:
            publish_scoped_launch_failure(self.root, digest, evidence, require_current=require_current)
        self.assertIs(caught.exception.__cause__, failure)
        intent = self.root / "scoped-failure-intent.json"
        self.assertEqual(json.loads(intent.read_bytes())["evidence"], evidence)
        self.assertFalse((self.root / "supervised-failure.json").exists())

    def test_scoped_failure_records_evidence_before_cleanup_failure(self):
        (self.root / "tmp").mkdir()
        self.staged.unlink()
        launcher = self.root / "write-scope"
        launcher.write_bytes(b"fixture scoped launcher")
        sha = hashlib.sha256(launcher.read_bytes()).hexdigest()
        evidence = {"state": "failed_foreground_reaped", "exit_code": 42}
        unlink = Path.unlink
        def refuse_launcher(path, *args, **kwargs):
            if path == launcher:
                raise OSError("simulated cleanup failure")
            return unlink(path, *args, **kwargs)
        with patch.object(Path, "unlink", refuse_launcher), self.assertRaisesRegex(Refuse, "scoped failure cleanup remains unresolved"):
            publish_scoped_launch_failure(self.root, sha, evidence)
        retained = json.loads((self.root / "scoped-failure-intent.json").read_bytes())
        self.assertEqual(retained["state"], "scoped_failure_cleanup_pending")
        self.assertEqual(retained["launcher_sha256"], sha)
        self.assertEqual(retained["evidence"], evidence)
        self.assertEqual(set(retained["scaffold"]["entries"]), {"output", "tmp", "write-scope"})
        self.assertTrue(launcher.exists())
        self.assertFalse((self.root / "failure.json").exists())
        self.assertFalse((self.root / "supervised-failure.json").exists())
        self.assertFalse((self.root / "output").exists())
        with self.assertRaisesRegex(Refuse, "identity differs"):
            publish_scoped_launch_failure(self.root, sha, dict(evidence, exit_code=43))
        self.assertTrue(launcher.exists())
        publish_scoped_launch_failure(self.root, sha, evidence)
        self.assertFalse(launcher.exists())
        self.assertFalse((self.root / "scoped-failure-intent.json").exists())
        self.assertEqual(json.loads((self.root / "failure.json").read_bytes()), evidence)

    def test_versioned_bounded_failure_intent_is_retained_before_removal(self):
        from rehearsal_storage_contract import bounded_failure_provenance

        (self.root / "tmp").mkdir()
        self.staged.unlink()
        data = self.root / "data"
        (data / "firecontroller.sqlite").write_bytes(b"fixture")
        launcher = self.root / "write-scope"
        launcher.write_bytes(b"fixture scoped launcher")
        sha = hashlib.sha256(launcher.read_bytes()).hexdigest()
        evidence = {"state": "failed_foreground_reaped", "exit_code": 42}
        with tempfile.TemporaryDirectory() as protected:
            leases = [Path(protected).resolve() / name for name in ("budget", "source", "owner")]
            for lease in leases:
                lease.touch(mode=0o600)
            custody = {
                "root_identity": [self.root.stat().st_dev, self.root.stat().st_ino],
                "leases": [[str(path), path.stat().st_dev, path.stat().st_ino] for path in leases],
            }
            fd = os.open(self.root, os.O_RDONLY | os.O_DIRECTORY)
            try:
                with leases[-1].open("rb") as consumer:
                    recovery = bounded_failure_provenance(self.root, data, fd, custody, consumer)
                    unrelated = data / "unrecognized-state"
                    unrelated.write_bytes(b"retain")
                    with self.assertRaisesRegex(Refuse, "unexpected scoped failed database inventory"):
                        bounded_failure_provenance(self.root, data, fd, custody, consumer)
                    self.assertEqual(unrelated.read_bytes(), b"retain")
                self.assertEqual(recovery["data_identity"], [data.stat().st_dev, data.stat().st_ino])
                self.assertEqual(recovery["version"], 1)
                self.assertEqual(len(recovery["mount_identity"]), 3)
                pending = self.root / "scoped-failure-intent.json"
                def verify_retained(*args, require_current):
                    require_current()
                    self.assertEqual(json.loads(pending.read_bytes())["recovery"], recovery)
                    raise Refuse("fixture stops before scaffold removal")
                with patch("rehearsal_storage_contract._resume_failed_scaffold", side_effect=verify_retained):
                    with self.assertRaisesRegex(Refuse, "fixture stops"):
                        publish_scoped_launch_failure(
                            self.root, sha, evidence, recovery=recovery, require_current=lambda: None)
                self.assertTrue(launcher.exists())
                with self.assertRaisesRegex(Refuse, "identity differs"):
                    publish_scoped_launch_failure(self.root, sha, evidence)
                with self.assertRaisesRegex(Refuse, "unqualified"):
                    publish_scoped_launch_failure(
                        self.root, sha, dict(evidence, state="qualified_supervised_failure_evidence_only"),
                        recovery=recovery,
                    )
            finally:
                os.close(fd)

    def test_scoped_failure_publishes_only_its_qualified_disposition(self):
        (self.root / "tmp").mkdir()
        self.staged.unlink()
        launcher = self.root / "write-scope"
        launcher.write_bytes(b"fixture scoped launcher")
        sha = hashlib.sha256(launcher.read_bytes()).hexdigest()
        evidence = {"state": "qualified_supervised_failure_evidence_only", "exit_code": 42}
        publish_scoped_launch_failure(self.root, sha, evidence)
        self.assertEqual(json.loads((self.root / "supervised-failure.json").read_bytes()), evidence)
        self.assertFalse((self.root / "scoped-failure-intent.json").exists())
        self.assertFalse((self.root / "failure.json").exists())

    def test_prepare_retains_nonterminal_exact_owner_pins(self):
        require_current = lambda: None
        owner = {"operation": "fixture", "lease_identity": [1, 2]}
        data = self.root / "data"
        info = data.stat()
        result = {"mode": "foreground", "exit_code": 0, "data_identity": [info.st_dev, info.st_ino]}
        with patch.object(op, "sync_directory", wraps=op.sync_directory) as sync:
            pending, pending_info, pins = prepare_report_handoff(
                self.root, self.revision, owner, result, require_current)
        self.assertEqual([item.args[0] for item in sync.call_args_list[:2]], [self.staged.parent, data])
        saved = json.loads(pending.read_bytes())
        self.assertEqual(saved["operation"], owner)
        self.assertEqual(saved["result"], result)
        self.assertEqual(saved["report"], {key: list(value) for key, value in pins.items()})
        self.assertTrue(self.staged.exists())
        self.assertFalse(self.target.exists())
        self.assertFalse((self.root / "terminal.json").exists())
        hashes = resume_report_handoff(self.root, self.revision, **pins, require_current=require_current)
        self.assertEqual(hashes, pins["report_hashes"])
        self.assertTrue(pending.exists())
        self.assertFalse((self.root / "terminal.json").exists())
        op.new_json(self.root / "terminal.json", {"state": "passed", "report_sha256": hashes[0]})
        finish_report_handoff(pending, pending_info)
        self.assertFalse(pending.exists())

    def test_report_intent_is_not_written_after_mocked_directory_sync_refusal(self):
        output, data = self.staged.parent, self.root / "data"
        info = data.stat()
        result = {"mode": "foreground", "exit_code": 0, "data_identity": [info.st_dev, info.st_ino]}
        staged = self.staged.read_bytes()
        for refused, order in ((output, [output]), (data, [output, data])):
            with self.subTest(refused=refused):
                def sync_fixture(path):
                    if path == refused:
                        raise OSError("inert directory sync refusal")
                with (patch.object(op, "sync_directory", side_effect=sync_fixture) as sync,
                      patch.object(op, "new_json") as write):
                    with self.assertRaisesRegex(OSError, "inert directory sync refusal"):
                        prepare_report_handoff(self.root, self.revision, {"operation": "fixture"},
                                               result, lambda: None)
                self.assertEqual([call.args[0] for call in sync.call_args_list], order)
                write.assert_not_called()
                self.assertFalse(self.target.exists())
                self.assertEqual(self.staged.read_bytes(), staged)

    def _assert_report_handoff_recovers(self, cut):
        output = self.staged.parent
        def inode(path):
            info = path.stat()
            return info.st_dev, info.st_ino
        authority = dict(work_identity=inode(self.root), output_identity=inode(output),
                         report_identity=inode(self.staged),
                         report_hashes=op.checked_report(self.staged, self.revision))
        sync = op.sync_directory
        def interrupt(directory):
            linked = directory == self.root and self.staged.exists() and self.target.exists()
            unlinked = directory == output and output.exists() and not self.staged.exists() and self.target.exists()
            removed = directory == self.root and not output.exists() and self.target.exists()
            if {"linked": linked, "unlinked": unlinked, "removed": removed}[cut]:
                raise OSError("fixture interrupted sync")
            sync(directory)
        with patch.object(op, "sync_directory", side_effect=interrupt), self.assertRaisesRegex(Refuse, "scoped report handoff remains incomplete"):
            resume_report_handoff(self.root, self.revision, **authority, require_current=lambda: None)
        expected = {"linked": (True, True, 2), "unlinked": (True, False, 1),
                    "removed": (False, False, 1)}[cut]
        def observed():
            return output.exists(), self.staged.exists(), self.target.stat().st_nlink
        self.assertEqual(observed(), expected)
        def no_current_authority():
            raise Refuse("no current owner")
        with self.assertRaisesRegex(Refuse, "no current owner"):
            resume_report_handoff(self.root, self.revision, **authority, require_current=no_current_authority)
        self.assertEqual(observed(), expected)
        for _ in range(2):
            self.assertEqual(resume_report_handoff(self.root, self.revision, **authority,
                                                  require_current=lambda: None), authority["report_hashes"])
            self.assertEqual(observed(), (False, False, 1))
            self.assertEqual(inode(self.target), authority["report_identity"])
            self.assertEqual(op.checked_report(self.target, self.revision), authority["report_hashes"])

    def test_original_scoped_owner_prepares_before_retiring_pending_proof(self):
        pending = self.root / "report-handoff-intent.json"
        pending.write_text("inert report handoff")
        events = []

        class Storage:
            @staticmethod
            def finish_report_handoff(path, _expected):
                assert path == pending and pending.exists()
                events.append("retire")

        def require_current():
            events.append("verify")

        def prepare():
            self.assertTrue(pending.exists())
            events.append("prepare")

        op._finish_scoped_report_owned(Storage, pending, pending.stat(), require_current,
                                       equivalent=True, prepare_disposition=prepare)
        self.assertEqual(events, ["verify", "prepare", "verify", "retire"])
        events.clear()
        op._finish_scoped_report_owned(Storage, pending, pending.stat(), require_current,
                                       equivalent=False, prepare_disposition=prepare)
        self.assertEqual(events, ["verify", "retire"])
        events.clear()
        with self.assertRaisesRegex(Refuse, "original disposition refused"):
            op._finish_scoped_report_owned(
                Storage, pending, pending.stat(), require_current, equivalent=True,
                prepare_disposition=lambda: self._refuse_original_disposition())
        self.assertEqual(events, ["verify"])
        self.assertTrue(pending.exists())

        events.clear()
        def require_after_preparation():
            events.append("verify")
            if "prepare" in events:
                raise Refuse("custody lost after successful preparation")

        with self.assertRaisesRegex(Refuse, "custody lost after successful preparation"):
            op._finish_scoped_report_owned(Storage, pending, pending.stat(), require_after_preparation,
                                           equivalent=True, prepare_disposition=prepare)
        self.assertEqual(events, ["verify", "prepare", "verify"])
        self.assertTrue(pending.exists())

    @staticmethod
    def _refuse_original_disposition():
        raise Refuse("original disposition refused")

    def test_resume_report_after_link_before_work_sync(self):
        self._assert_report_handoff_recovers("linked")

    def test_resume_report_after_unlink_before_output_sync(self):
        self._assert_report_handoff_recovers("unlinked")

    def test_resume_report_after_rmdir_before_work_sync(self):
        self._assert_report_handoff_recovers("removed")

    def test_late_report_name_replacement_cannot_confirm_success(self):
        conflicting = b"distinct external contents"
        original_sync = op.sync_directory
        def race(path):
            original_sync(path)
            if path == self.root and not self.staged.parent.exists():
                self.target.unlink()
                self.target.write_bytes(conflicting)
        with patch.object(op, "sync_directory", side_effect=race), self.assertRaisesRegex(Refuse, "report handoff identity or bytes changed"):
            self._publish_through_owner_handoff(self.revision)
        self.assertEqual(self.target.read_bytes(), conflicting)
