"""Matched, already-published rehearsal recovery states using inert objects only."""
from contextlib import ExitStack, nullcontext
import json
from pathlib import PurePosixPath
import stat
from types import SimpleNamespace as NS
import unittest
from unittest.mock import Mock, call, mock_open, patch

import bounded_rehearsal as bounded
import rehearsal_storage_contract as storage


def inode(number, *, directory=False, links=1):
    return NS(st_dev=4, st_ino=number, st_uid=7, st_nlink=links,
              st_mode=(stat.S_IFDIR if directory else stat.S_IFREG) | 0o700)


def identity(value):
    return value.st_dev, value.st_ino, value.st_mode


class PublishedRecoveryContracts(unittest.TestCase):
    def setUp(self):
        self.nodes = {}
        self.children = {}
        self.retire = Mock()
        test = self

        class FixturePath(PurePosixPath):
            def lstat(self):
                if self not in test.nodes:
                    raise FileNotFoundError(str(self))
                return test.nodes[self]

            def resolve(self):
                return self

            def is_mount(self):
                return False

            def exists(self):
                return self in test.nodes

            def is_symlink(self):
                return False

            def iterdir(self):
                return iter(test.children[self])

            def unlink(self):
                test.retire(self)

        self.path = FixturePath
        self.root = FixturePath("/inert/root")
        self.work = self.root / "case"
        self.data = self.work / "data"

    @staticmethod
    def directory_has_only(directory, filename=None):
        names = [entry.name for entry in directory.iterdir()]
        return names == ([] if filename is None else [filename])

    def test_canonical_report_with_terminal_checks_existing_disposition_without_relaunch(self):
        work, data = self.work, self.data
        pending, terminal, canonical = (work / part for part in
            ("report-handoff-intent.json", "terminal.json", "rehearsal.json"))
        lease = self.path("/inert/lease")
        source, runner = self.path("/inputs/source"), self.path("/inputs/runner")
        held = [(lease, NS(fileno=lambda: 100))]
        owner = {"leases": [[str(lease), 4, 1]]}
        hashes = ("report-hash", "logical-hash")
        artifact_digest = "a" * 64
        started = dict.fromkeys(bounded.failed_equivalent.START_FIELDS)
        started.update(root=str(self.root), operation=work.name, source_path=str(source),
                       runner_path=str(runner), source_sha256=artifact_digest, source_revision="b" * 40,
                       runner_sha256="c" * 64, lease_identity=[4, 1])
        verdict = dict(mode="foreground", exit_code=0, finished_at=1,
                       bounded_custody=owner, mount_identity=77, data_identity=[4, 3],
                       output_sha256=artifact_digest, output_identity=[4, 9])
        intent = dict(state="scoped_report_handoff_pending", revision=started["source_revision"],
                      operation=started, result=verdict,
                      report=dict(work_identity=[4, 2], output_identity=[4, 8],
                                  report_identity=[4, 5], report_hashes=list(hashes)))
        receipt = dict(started, state="passed", finished_at=1, output_sha256=artifact_digest,
                       report_sha256=hashes[0], logical_tables_sha256=hashes[1],
                       byte_equivalent_recovery=False)
        self.nodes.update({work: inode(2, directory=True), data: inode(3, directory=True),
                           pending: inode(4), canonical: inode(5), terminal: inode(6),
                           work / bounded.SUCCESS_INTENT: inode(7),
                           # The recovered output, whose identity checked_digest reports.
                           data / "firecontroller.sqlite": inode(9)})
        self.children[data] = [data / "firecontroller.sqlite"]
        for outcome in ("matching", "different-terminal", "unverified-disposition"):
            with self.subTest(outcome=outcome), ExitStack() as stack:
                self.retire.reset_mock()
                records = {pending: intent, work / "started.json": started,
                           terminal: receipt if outcome != "different-terminal" else dict(receipt, state="conflict")}
                io = NS(file_identity=identity, directory_has_only=self.directory_has_only,
                        checked_file=Mock(return_value=(artifact_digest, inode(10))),
                        checked_digest=Mock(return_value=(artifact_digest, inode(9))),
                        checked_report=Mock(return_value=hashes), sync_directory=Mock(),
                        execute=Mock(), new_json=Mock())
                link = Mock()
                def verify_existing(*args, **kwargs):
                    self.assertTrue(kwargs["require_existing"])
                    self.assertTrue(kwargs["report_pending"])
                    kwargs["require_current"]()
                    if outcome == "unverified-disposition":
                        raise bounded.Refuse("inert disposition mismatch")
                prepare = Mock(side_effect=verify_existing)
                stack.enter_context(patch.object(
                    bounded.failed_equivalent, "open",
                    mock_open(read_data="1 0 0:1 / / rw - tmpfs tmpfs rw\n"), create=True,
                ))
                for module, replacements in (
                    (bounded, dict(Path=self.path, operation=io,
                                   os=NS(geteuid=lambda: 7, fstat=lambda _: inode(1),
                                         path=NS(lexists=lambda p: p in self.nodes)),
                                   bounded_custody=lambda *a, **k: nullcontext(held),
                                   report_custody=lambda *a: owner,
                                   _lexical_recovery_custody=lambda value: value,
                                   _prepare_success_disposition=prepare)),
                    (bounded.failed_equivalent, dict(read_record=lambda p: records[p],
                                                   identity=lambda p: [4, 1 if p == lease else p.lstat().st_ino],
                                                   require_no_source_sidecars=Mock())),
                    (storage, dict(Path=self.path, os=NS(link=link, scandir=lambda p: nullcontext(p.iterdir())), report_mount_identity=lambda _: 77)),
                ):
                    for name, value in replacements.items():
                        stack.enter_context(patch.object(module, name, value))
                # The storage routines' local import resolves only this inert operation API.
                stack.enter_context(patch.dict("sys.modules", {"rehearsal_operation": io}))
                args = dict(root=self.root, budget_lease=lease, source_lease=lease,
                            lease=lease, operation_name=work.name)
                if outcome == "matching":
                    actual = bounded.recover_scoped_report(**args)
                    self.assertEqual(actual, dict(state="passed", operation=work.name, enrolled=False,
                                                  retention="equivalent_disposition_prepared"))
                    prepare.assert_called_once()
                    self.retire.assert_called_once_with(pending)
                else:
                    with self.assertRaisesRegex(bounded.Refuse, "report terminal receipt differs" if outcome == "different-terminal"
                                                else "inert disposition mismatch"):
                        bounded.recover_scoped_report(**args)
                    self.retire.assert_not_called()
                    if outcome == "different-terminal":
                        prepare.assert_not_called()
                    else:
                        prepare.assert_called_once()
                self.assertTrue(all(call.args[0] == canonical for call in io.checked_report.call_args_list))
                io.checked_report.assert_called()
                link.assert_not_called()
                io.new_json.assert_not_called()
                io.execute.assert_not_called()

    def test_persisted_report_checkpoints_recover_without_launch(self):
        work, data = self.work, self.data
        output = work / "output"
        staged, canonical = output / "rehearsal.json", work / "rehearsal.json"
        pending, terminal = work / "report-handoff-intent.json", work / "terminal.json"
        lease = self.path("/inert/lease")
        source, runner = self.path("/inputs/source"), self.path("/inputs/runner")
        held = [(lease, NS(fileno=lambda: 100))]
        owner = {"leases": [[str(lease), 4, 1]]}
        report_hashes = ("report-hash", "logical-hash")
        digest = "a" * 64
        started = dict.fromkeys(bounded.failed_equivalent.START_FIELDS)
        started.update(root=str(self.root), operation=work.name, source_path=str(source),
                       runner_path=str(runner), source_sha256=digest, source_revision="b" * 40,
                       runner_sha256="c" * 64, lease_identity=[4, 1])
        result = dict(mode="foreground", exit_code=0, finished_at=1,
                      bounded_custody=owner, mount_identity=77, data_identity=[4, 3],
                      output_sha256=digest, output_identity=[4, 9])
        intent = dict(state="scoped_report_handoff_pending", revision=started["source_revision"],
                      operation=started, result=result,
                      report=dict(work_identity=[4, 2], output_identity=[4, 8],
                                  report_identity=[4, 5], report_hashes=list(report_hashes)))
        ordinary_terminal = dict(started, state="passed", finished_at=1, output_sha256=digest,
                                 report_sha256=report_hashes[0], logical_tables_sha256=report_hashes[1],
                                 byte_equivalent_recovery=False)
        for has_output, has_staged, has_canonical, has_terminal in (
            (True, True, False, False), (True, True, True, False),
            (True, False, True, False), (False, False, True, False),
            (False, False, True, True),
        ):
            with self.subTest(output=has_output, staged=has_staged, canonical=has_canonical,
                              terminal=has_terminal), ExitStack() as stack:
                self.nodes = {work: inode(2, directory=True), data: inode(3, directory=True),
                              pending: inode(4), source: inode(10), runner: inode(11),
                              data / "firecontroller.sqlite": inode(9)}
                self.children = {data: [data / "firecontroller.sqlite"]}
                records = {pending: intent, work / "started.json": started}
                if has_output:
                    self.nodes[output] = inode(8, directory=True)
                    self.children[output] = [staged] if has_staged else []
                for path, present in ((staged, has_staged), (canonical, has_canonical)):
                    if present:
                        self.nodes[path] = inode(5, links=int(has_staged) + int(has_canonical))
                if has_terminal:
                    self.nodes[terminal], records[terminal] = inode(6), ordinary_terminal

                def link_report(old, new, *, follow_symlinks):
                    self.assertEqual((old, new, follow_symlinks), (staged, canonical, False))
                    self.assertNotIn(new, self.nodes)
                    self.nodes[old] = self.nodes[new] = inode(5, links=2)

                def unlink_fixture(path):
                    self.assertIn(path, (staged, pending))
                    self.nodes.pop(path)
                    if path == staged:
                        self.children[output].remove(staged)
                        self.nodes[canonical] = inode(5)
                    else:
                        records.pop(pending)

                def remove_empty_output(path):
                    self.assertEqual(path, output)
                    self.assertEqual(self.children.pop(path), [])
                    self.nodes.pop(path)

                def publish_receipt(path, value):
                    self.assertEqual((path, value), (terminal, ordinary_terminal))
                    self.assertNotIn(path, self.nodes)
                    self.nodes[path], records[path] = inode(6), value

                io = NS(file_identity=identity, directory_has_only=self.directory_has_only,
                        checked_file=Mock(side_effect=lambda p, h, *a: (h, self.nodes[p])),
                        checked_digest=Mock(return_value=(digest, inode(9))), checked_report=Mock(return_value=report_hashes),
                        sync_directory=Mock(), execute=Mock(), new_json=Mock(side_effect=publish_receipt))
                link = Mock(side_effect=link_report)
                stack.enter_context(patch.object(
                    bounded.failed_equivalent, "open",
                    mock_open(read_data="1 0 0:1 / / rw - tmpfs tmpfs rw\n"), create=True,
                ))
                for module, replacements in (
                    (bounded, dict(Path=self.path, operation=io,
                                   os=NS(geteuid=lambda: 7, fstat=lambda _: inode(1),
                                         path=NS(lexists=lambda p: p in self.nodes)),
                                   bounded_custody=lambda *a, **k: nullcontext(held),
                                   report_custody=lambda *a: owner,
                                   _lexical_recovery_custody=lambda value: value)),
                    (bounded.failed_equivalent, dict(read_record=lambda p: records[p],
                                                   identity=lambda p: [4, 1 if p == lease else p.lstat().st_ino],
                                                   require_no_source_sidecars=Mock())),
                    (storage, dict(Path=self.path, os=NS(link=link, scandir=lambda p: nullcontext(p.iterdir())), report_mount_identity=lambda _: 77)),
                    (self.path, dict(unlink=lambda p: unlink_fixture(p))),
                ):
                    for key, value in replacements.items():
                        stack.enter_context(patch.object(module, key, value))
                stack.enter_context(patch.object(self.path, "rmdir", remove_empty_output, create=True))
                stack.enter_context(patch.dict("sys.modules", {"rehearsal_operation": io}))
                unchanged = [self.nodes[p] for p in (source, runner, data / "firecontroller.sqlite")]
                recover = dict(root=self.root, budget_lease=lease, source_lease=lease,
                               lease=lease, operation_name=work.name)
                if (has_output, has_staged, has_canonical, has_terminal) == (False, False, True, False):
                    publication_error = OSError("synthetic terminal publication failed")
                    io.new_json.side_effect = publication_error
                    with self.assertRaisesRegex(OSError, "synthetic terminal publication failed"):
                        bounded.recover_scoped_report(**recover)
                    io.new_json.assert_called_once_with(terminal, ordinary_terminal)
                    io.execute.assert_not_called()
                    self.assertIn(pending, self.nodes)
                    self.assertEqual(records[pending], intent)
                    self.assertEqual((self.nodes[canonical].st_ino, self.nodes[canonical].st_nlink), (5, 1))
                    self.assertNotIn(terminal, self.nodes)
                    self.assertNotIn(terminal, records)
                    io.new_json.reset_mock()
                    io.new_json.side_effect = publish_receipt
                actual = bounded.recover_scoped_report(**recover)
                self.assertEqual(actual, dict(state="passed", operation=work.name, enrolled=False,
                                              retention="explicit_disposition_required"))
                self.assertEqual(records[terminal], ordinary_terminal)
                self.assertEqual([self.nodes[p] for p in (source, runner, data / "firecontroller.sqlite")], unchanged)
                self.assertEqual((self.nodes[canonical].st_ino, self.nodes[canonical].st_nlink), (5, 1))
                self.assertFalse(any(p in self.nodes for p in (output, staged, pending)))
                self.assertEqual(link.call_count, int(not has_canonical))
                self.assertEqual(io.new_json.call_count, int(not has_terminal))
                io.execute.assert_not_called()

    def test_already_published_failure_preserves_matching_result_and_original_owner(self):
        for state, name in (("failed_foreground_reaped", "failure.json"),
                            ("qualified_supervised_failure_evidence_only", "supervised-failure.json")):
            for outcome in ("matching", "different-record", "no-current-proof"):
                with self.subTest(state=state, outcome=outcome), ExitStack() as stack:
                    self.retire.reset_mock()
                    receipt = self.work / name
                    pending = self.work / "scoped-failure-intent.json"
                    self.nodes = {receipt: inode(4), pending: inode(5)}
                    launcher = "a" * 64
                    recovery = dict(version=1)
                    evidence = dict(state=state, exit_code=46)
                    intent = dict(state="scoped_failure_cleanup_pending", launcher_sha256=launcher,
                                  evidence=evidence, scaffold={}, recovery=recovery)
                    records = {pending: intent, receipt: evidence if outcome != "different-record" else dict(evidence, exit_code=47)}
                    read = Mock(side_effect=lambda path, *a, **k: (
                        None, self.nodes[path], json.dumps(records[path]).encode("ascii")))
                    operation = NS(verified_file=read, file_identity=identity,
                                   new_json=Mock(), sync_directory=Mock())
                    current = Mock(side_effect=storage.Refuse("original fixture owner unavailable")
                                   if outcome == "no-current-proof" else None)
                    scaffold = Mock(side_effect=lambda *a, require_current: require_current())
                    for attr, value in dict(Path=self.path, _resume_failed_scaffold=scaffold).items():
                        stack.enter_context(patch.object(storage, attr, value))
                    stack.enter_context(patch.dict("sys.modules", {"rehearsal_operation": operation}))
                    ordering = Mock()
                    ordering.attach_mock(operation.sync_directory, "sync_directory")
                    ordering.attach_mock(self.retire, "unlink")
                    args = dict(recovery=recovery, require_current=current)
                    if outcome == "matching":
                        storage.publish_scoped_launch_failure(self.work, launcher, evidence, **args)
                        self.retire.assert_called_once_with(pending)
                        # Once at the handoff boundary before scaffold removal,
                        # once after the intent is retired.
                        self.assertEqual(operation.sync_directory.call_args_list,
                                         [call(self.work), call(self.work)])
                        self.assertEqual(ordering.mock_calls, [call.sync_directory(self.work),
                                                               call.unlink(pending),
                                                               call.sync_directory(self.work)])
                    else:
                        with self.assertRaisesRegex(storage.Refuse, "conflicting scoped failure completion" if outcome == "different-record"
                                                else "original fixture owner unavailable"):
                            storage.publish_scoped_launch_failure(self.work, launcher, evidence, **args)
                        self.retire.assert_not_called()
                        operation.sync_directory.assert_not_called()
                    operation.new_json.assert_not_called()
                    self.assertEqual([call.args[0] for call in read.call_args_list], [pending, receipt])
