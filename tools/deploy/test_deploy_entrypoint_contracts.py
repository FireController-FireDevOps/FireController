"""Behavioral contracts for custody-owning deploy CLI/report boundaries.

All operations, lease acquisitions, and descriptor operations are mocked. A
symlinked TMPDIR exercises only ordinary synthetic fixture creation.
"""
from contextlib import ExitStack, redirect_stderr, redirect_stdout
import io
import json
from pathlib import Path
import stat
import sys
import tempfile
from types import SimpleNamespace
import unittest
from unittest.mock import MagicMock, Mock, patch

import artifact_operation
import artifact_retention as retention
import artifact_inspect
import bounded_rehearsal
import prepare_rehearsal
import prepare_successor
import rehearsal_operation
import owned_group
import rehearsal_storage_contract
from rehearsal_storage_test_fixture import supply_scoped_policy


ROOT_ARGS = ["--root", "/fixture/work", "--lease", "/fixture/lease", "--operation", "fixture"]
LAUNCH_ARGS = ["--source", "/fixture/source", "--source-sha256", "a" * 64,
               "--runner", "/fixture/runner", "--runner-sha256", "b" * 64,
               "--revision", "c" * 40]
POLICY = ["--storage-policy-file", "/fixture/policy"]
BOUNDED_ARGS = ROOT_ARGS + ["--budget-lease", "/fixture/budget", "--source-lease", "/fixture/source-lease"]


class EntrypointContracts(unittest.TestCase):
    def test_owned_launcher_requires_not_ignored_sigchld(self):
        with (patch.object(owned_group.signal, "getsignal",
                           return_value=owned_group.signal.SIG_IGN) as disposition,
              self.assertRaisesRegex(owned_group.Unsettled, "requires a waitable SIGCHLD")):
            owned_group.require_waitable_child()
        disposition.assert_called_once_with(owned_group.signal.SIGCHLD)
        with patch.object(owned_group.signal, "getsignal", return_value=owned_group.signal.SIG_DFL):
            owned_group.require_waitable_child()

    def test_foreground_cancellation_precedes_leftover_refusal(self):
        with self.assertRaisesRegex(rehearsal_operation.ForegroundCancelled, "rehearsal cancelled"):
            rehearsal_operation.require_foreground_outcome(cancelled=True, left_members=True)
        with self.assertRaisesRegex(retention.Refuse, "left descendants"):
            rehearsal_operation.require_foreground_outcome(cancelled=False, left_members=True)
        rehearsal_operation.require_foreground_outcome(cancelled=False, left_members=False)

    def test_report_guard_proves_fd_one_and_the_actual_stdout_stream_without_stdin(self):
        stdout = Mock()
        stdout.writable.return_value = True
        stdout.fileno.return_value = 7
        with (patch.object(retention.fcntl, "fcntl", return_value=retention.os.O_WRONLY) as flags,
              patch.object(retention.os, "get_blocking", return_value=True) as blocking,
              patch.object(retention.os, "fstat", return_value=SimpleNamespace(st_mode=stat.S_IFREG)) as stream_stat,
              patch.object(sys, "stdout", stdout)):
            retention.require_entrypoint_report()
            blocking.assert_called_once_with(stdout.fileno.return_value)
            stream_stat.assert_called_once_with(stdout.fileno.return_value)
            self.assertEqual([call.args[0] for call in flags.call_args_list], [1, 7])
            flags.side_effect = [retention.os.O_WRONLY, retention.os.O_RDONLY]
            with self.assertRaisesRegex(retention.Refuse, "writable stdout"):
                retention.require_entrypoint_report()
            blocking.return_value = False
            flags.reset_mock(side_effect=True)
            stream_stat.reset_mock()
            with self.assertRaisesRegex(retention.Refuse, "writable stdout"):
                retention.require_entrypoint_report()
            self.assertEqual([call.args[0] for call in flags.call_args_list], [1])
            stream_stat.assert_not_called()

    def test_installer_policy_rejects_duplicate_fields_from_verified_reader(self):
        with patch.object(rehearsal_operation, "verified_file") as verified:
            verified.return_value = (None, None, b'{"label": "one"}')
            self.assertEqual(rehearsal_storage_contract.read_installer_policy("synthetic"), {"label": "one"})
            verified.return_value = (None, None, b'{"label": "one", "label": "two"}')
            with self.assertRaisesRegex(retention.Refuse, "cannot load installer storage policy") as caught:
                rehearsal_storage_contract.read_installer_policy("synthetic")
            self.assertIn("duplicate", str(caught.exception.__cause__))

    def test_operator_clis_preflight_before_custody_or_file_reads(self):
        patch_read = (rehearsal_storage_contract, "read_installer_policy", {})
        ordinary = {"state": "inert", "headroom_alert": False}
        scenarios = (
            (artifact_operation, "require_entrypoint_stdio",
             ["--root", "/fixture/work", "--lock-file", "/fixture/lease", "--producer-only", "--", "inert"],
             [(artifact_operation, "execute", ordinary)]),
            (artifact_inspect, "require_entrypoint_stdio",
             ["--config", "/fixture/config", "--lock-file", "/fixture/lease"],
             [(artifact_inspect, "inspect", ordinary)]),
            (retention, "require_entrypoint_stdio",
             ["--root", "/fixture/work", "--manifest", "/fixture/manifest", "--lock-file", "/fixture/lease",
              "--current-revision", "current", "--verified-rollback-revision", "rollback"],
             [(retention, "open_lease", MagicMock()), (retention.fcntl, "flock", None),
              (retention, "collect_locked", ordinary)]),
            (rehearsal_operation, "require_entrypoint_report", ROOT_ARGS + LAUNCH_ARGS + POLICY,
             [patch_read, (rehearsal_operation, "execute", ordinary)]),
            (bounded_rehearsal, "require_entrypoint_report", BOUNDED_ARGS + LAUNCH_ARGS + POLICY,
             [patch_read, (bounded_rehearsal, "execute", ordinary)]),
            (prepare_successor, "require_entrypoint_report",
             ["--operation-dir", "/fixture/work",
              "--rehearsal", "/fixture/rehearsal"],
             [(Path, "read_text", "{}"), (prepare_successor, "prepare", ordinary)]),
        )
        recoveries = (
            ("--settle-scoped-failure", POLICY, [patch_read, (bounded_rehearsal, "recover_scoped_failure", ordinary)]),
            ("--settle-supervised", [],
             [(bounded_rehearsal.supervised_equivalent, "recover_prepared", ordinary)]),
            ("--settle-scoped-report", [], [(bounded_rehearsal, "recover_scoped_report", ordinary)]),
            ("--settle-success", [], [(bounded_rehearsal, "recover_successful_disposition", ordinary)]),
        )
        scenarios += tuple((bounded_rehearsal, "require_entrypoint_report", BOUNDED_ARGS + [flag] + extra, effects)
                           for flag, extra, effects in recoveries)
        for module, guard, args, effects in scenarios:
            for valid in (False, True, "write-failure"):
                with self.subTest(module=module.__name__, mode=args[-1], valid=valid), ExitStack() as stack:
                    events = []
                    failure = valid == "write-failure"
                    stdout = stack.enter_context(tempfile.TemporaryFile(mode="w+")) if failure else io.StringIO()
                    stderr = io.StringIO()
                    stack.enter_context(redirect_stdout(stdout))
                    stack.enter_context(redirect_stderr(stderr))
                    stack.enter_context(patch.object(sys, "argv", [module.__name__, *args]))

                    def check_report():
                        events.append("report")
                        if not valid:
                            raise retention.Refuse("inert invalid stdout")

                    stack.enter_context(patch.object(module, guard, side_effect=check_report))
                    if module is artifact_inspect:
                        stack.enter_context(patch.object(module, "require_descriptor",
                                                         side_effect=retention.Refuse("invalid report FD")))
                    for target, name, value in effects:
                        def effect(*args, name=name, value=value, **kwargs):
                            events.append(name)
                            return value
                        stack.enter_context(patch.object(target, name, side_effect=effect))

                    if not valid:
                        if module is artifact_inspect:
                            with self.assertRaises(SystemExit) as stopped:
                                module.main()
                            self.assertEqual(stopped.exception.code, 1)
                        else:
                            with self.assertRaisesRegex(retention.Refuse, "inert invalid stdout"):
                                module.main()
                        self.assertEqual(events, ["report"])
                        self.assertEqual(stdout.getvalue(), "")
                    elif failure:
                        def fail_write(fd, pending):
                            self.assertEqual(fd, stdout.fileno())
                            self.assertTrue(bytes(pending).endswith(b"\n"))
                            events.append("write")
                            raise OSError("inert report write failure")

                        stack.enter_context(patch.object(retention.os, "write", side_effect=fail_write))
                        if module in (artifact_inspect, retention):
                            with self.assertRaises(SystemExit) as stopped:
                                module.main()
                            self.assertEqual(stopped.exception.code, 1)
                        else:
                            with self.assertRaisesRegex(OSError, "inert report write failure"):
                                module.main()
                        self.assertEqual(events, ["report", *(name for _, name, _ in effects), "write"])
                        stdout.seek(0)
                        self.assertEqual(stdout.read(), "")
                    else:
                        module.main()
                        self.assertEqual(events[0], "report")
                        self.assertTrue(all(name in events for _, name, _ in effects))
                        self.assertEqual(json.loads(stdout.getvalue()), ordinary)

    def test_generated_owner_preflights_stdout_before_execute(self):
        with tempfile.TemporaryDirectory() as scratch:
            package = Path(scratch).resolve()
            policy = {name: "/fixture/" + name for name in prepare_rehearsal.FIELDS}
            policy["source_lease_uid"] = policy["source_owner_uid"] = 0
            config = dict(mode="bounded", source="/fixture/source", source_sha256="a" * 64,
                          runner="/fixture/runner", runner_sha256="b" * 64,
                          revision="c" * 40, operation="fixture")
            hashes = supply_scoped_policy(package, policy, config["runner_sha256"])
            self.assertIn("artifact_retention.py", hashes)
            body = prepare_rehearsal.render(config, policy, package)
        for valid in (False, True, "write-failure"):
            with self.subTest(valid=valid):
                sequence = []
                stdout = Mock() if valid == "write-failure" else io.StringIO()
                if valid == "write-failure":
                    stdout.fileno.return_value = 7

                def fail_write(fd, pending):
                    self.assertEqual(fd, 7)
                    self.assertEqual(bytes(pending), b'{"state": "inert"}\n')
                    sequence.append("write")
                    raise OSError("inert generated report write failure")

                def check_report():
                    sequence.append("report")
                    if not valid:
                        raise retention.Refuse("invalid generated report stream")

                def execute(**unused):
                    sequence.append("execute")
                    return {"state": "inert"}

                with (patch.object(sys, "path", list(sys.path)), redirect_stdout(stdout),
                      patch.object(retention, "require_entrypoint_report", side_effect=check_report),
                      patch.dict(sys.modules, {"bounded_rehearsal": SimpleNamespace(execute=execute)})):
                    if valid == "write-failure":
                        with (patch.object(retention.os, "write", side_effect=fail_write) as write,
                              self.assertRaisesRegex(OSError, "inert generated report write failure")):
                            exec(compile(body, "generated-owner-fixture", "exec"), {"__name__": "__main__"})
                        write.assert_called_once()
                        self.assertEqual(sequence, ["report", "execute", "write"])
                    elif valid:
                        exec(compile(body, "generated-owner-fixture", "exec"), {"__name__": "__main__"})
                        self.assertEqual(json.loads(stdout.getvalue()), {"state": "inert"})
                        self.assertEqual(sequence, ["report", "execute"])
                    else:
                        with self.assertRaisesRegex(retention.Refuse, "invalid generated report stream"):
                            exec(compile(body, "generated-owner-fixture", "exec"), {"__name__": "__main__"})
                        self.assertEqual(sequence, ["report"])
                        self.assertEqual(stdout.getvalue(), "")

    def test_checked_writer_finishes_short_writes_and_does_not_retry_a_failed_descriptor(self):
        import errno

        stdout = Mock()
        stdout.fileno.return_value = 7
        seen = []

        def partial(fd, pending):
            self.assertEqual(fd, 7)
            written = bytes(pending[:3])
            seen.append(written)
            return len(written)

        with (patch.object(sys, "stdout", stdout),
              patch.object(retention.os, "write", side_effect=partial)):
            retention.write_report({"state": "inert"})
        self.assertEqual(b"".join(seen), b'{"state": "inert"}\n')

        with (patch.object(sys, "stdout", stdout),
              patch.object(retention.os, "write", side_effect=OSError(errno.EBADF, "inert")) as write,
              self.assertRaises(OSError) as caught):
            retention.write_report('{"state":"inert"}')
        self.assertEqual(caught.exception.errno, errno.EBADF)
        write.assert_called_once()
        stdout.write.assert_not_called()

    def test_report_clis_write_only_through_the_checked_report_writer(self):
        """A bare print can exit zero without delivering its JSON report."""
        import ast
        here = Path(__file__).resolve().parent
        cli_modules = ("artifact_operation", "artifact_inspect", "artifact_schedule", "artifact_retention",
                       "rehearsal_operation", "bounded_rehearsal", "prepare_successor")
        sources = {name: (here / (name + ".py")).read_text() for name in cli_modules}
        # The bounded generated owner is a CLI too; render its text like the test above.
        with tempfile.TemporaryDirectory() as scratch:
            package = Path(scratch).resolve()
            policy = {name: "/fixture/" + name for name in prepare_rehearsal.FIELDS}
            policy["source_lease_uid"] = policy["source_owner_uid"] = 0
            config = dict(mode="bounded", source="/fixture/source", source_sha256="a" * 64,
                          runner="/fixture/runner", runner_sha256="b" * 64,
                          revision="c" * 40, operation="fixture")
            supply_scoped_policy(package, policy, config["runner_sha256"])
            sources["generated bounded owner"] = prepare_rehearsal.render(config, policy, package)
        for name, source in sources.items():
            with self.subTest(module=name):
                stdout_prints = [node.lineno for node in ast.walk(ast.parse(source))
                                 if isinstance(node, ast.Call) and getattr(node.func, "id", None) == "print"
                                 and not any(keyword.arg == "file" for keyword in node.keywords)]
                self.assertEqual(stdout_prints, [], "report through artifact_retention.write_report")

    def test_custody_fixture_roots_are_canonical_with_symlinked_temp_parent(self):
        from artifact_test_fixtures import temporary_root
        import test_failed_cleanup_preparer
        import test_rehearsal_storage_contract
        import test_terminal_receipt_custody

        with tempfile.TemporaryDirectory() as parent:
            original = Path(parent) / "actual"
            original.mkdir()
            linked = Path(parent) / "tmp-link"
            linked.symlink_to(original, target_is_directory=True)
            with patch.object(tempfile, "tempdir", str(linked)):
                for fixture in (test_terminal_receipt_custody.EnrollmentTests(),
                                test_rehearsal_storage_contract.ReportTests()):
                    with self.subTest(fixture=type(fixture).__name__):
                        try:
                            fixture.setUp()
                            self.assertEqual(fixture.root, fixture.root.resolve())
                        finally:
                            self.assertTrue(fixture.doCleanups())
                try:
                    root = temporary_root(self)
                    self.assertEqual(root, root.resolve())
                finally:
                    self.assertTrue(self.doCleanups())
                # This acceptance path renders and calls only a mocked bounded owner.
                test_failed_cleanup_preparer.PreparerCleanupTests(
                    "test_default_has_no_observation_or_cleanup_opt_in").debug()
