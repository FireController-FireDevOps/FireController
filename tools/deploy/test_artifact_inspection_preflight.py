"""Inert path, argument and report preflight contract checks."""
from contextlib import redirect_stderr, redirect_stdout
import errno
import io
import json
from pathlib import Path
import stat
import sys
from types import SimpleNamespace
import unittest
from unittest.mock import Mock, call, patch

import artifact_retention as retention
import artifact_schedule as inspector


def entry(path, recovery):
    return dict(path=path, recovery_path=recovery, revision="c" * 40,
                sha256="d" * 64, expires_at=0, terminal=True, kind="build")


def manifest(*entries):
    return dict(version=1, artifacts=list(entries))


class ArtifactInspectionPreflightTests(unittest.TestCase):
    def test_enrolled_paths_compare_components_and_allow_shared_recovery(self):
        for source, other_source, other_recovery in (
            ("out", "out/copy", "safe"),
            ("out/copy", "output", "out"),
            ("out", "other", "safe/copy"),
        ):
            with self.subTest(source=source, other_source=other_source, other_recovery=other_recovery):
                with self.assertRaisesRegex(retention.Refuse, "ancestor"):
                    retention.validated_entries(manifest(entry(source, "safe"), entry(other_source, other_recovery)))
        entries = manifest(entry("one", "safe/copy"), entry("one-extra", "safe/copy"))
        self.assertEqual(retention.validated_entries(entries), entries["artifacts"])

    def test_dry_run_rechecks_recovery_before_eligibility(self):
        def file(inode):
            return SimpleNamespace(st_dev=1, st_ino=inode, st_size=2, st_mtime_ns=3, st_ctime_ns=4)

        source, recovery = file(11), file(12)
        root = Path.cwd().resolve()
        for last, expected in ((recovery, "eligible"), (file(13), "retained"), (FileNotFoundError(), "retained")):
            with self.subTest(last=last):
                inputs = [(root / "out", source), (root / "out", source), (root / "safe", recovery),
                          (root / "out", source), last if isinstance(last, Exception) else (root / "safe", last)]
                with patch.object(retention, "regular", side_effect=inputs) as regular, \
                     patch.object(retention, "digest", side_effect=[("d" * 64, source), ("d" * 64, recovery)]) as digest, \
                     patch.object(retention.os, "statvfs", return_value=SimpleNamespace(f_bavail=1, f_frsize=1), create=True):
                    result = retention.run(root, manifest(entry("out", "safe")), "a" * 40, "b" * 40, [], now=1)
                self.assertEqual(regular.call_args_list, [
                    call(root, "out"), call(root, "out"), call(root, "safe"),
                    call(root, "out"), call(root, "safe"),
                ])
                self.assertEqual(digest.call_args_list, [
                    call(root / "out", source), call(root / "safe", recovery, durable_root=None),
                ])
                self.assertEqual(result["files"][0]["state"], expected)
                if expected == "retained":
                    self.assertEqual(result["files"][0]["reason"], "changed_during_verification")

    def test_invalid_args_emit_generic_refusal_and_never_dispatch(self):
        for argv, stdout_usable, code in ((["--config", "unused", "--lock-file", "unused", "--unknown-secret"], True, 1),
                                           ([], False, 1), (["--help"], True, 0)):
            with self.subTest(argv=argv):
                stdout, stderr = io.StringIO(), io.StringIO()
                with patch.object(sys, "argv", ["inspector", *argv]), redirect_stdout(stdout), redirect_stderr(stderr), \
                     patch.object(inspector, "require_descriptor"), \
                     patch.object(inspector, "require_report_stream", side_effect=None if stdout_usable else retention.Refuse()), \
                     patch.object(inspector, "inspect") as inspect, self.assertRaises(SystemExit) as exit:
                    inspector.main()
                self.assertEqual(exit.exception.code, code)
                inspect.assert_not_called()
                if code == 1:
                    self.assertNotIn("unknown-secret", stderr.getvalue())
                    self.assertIn("usage:", stderr.getvalue())
                    self.assertIn("Invalid enrollment inspection arguments.", stderr.getvalue())
                    self.assertEqual(stdout.getvalue(), inspector.REFUSAL_REPORT + "\n" if stdout_usable else "")
                else:
                    self.assertIn("usage:", stdout.getvalue())

    def test_reported_headroom_alert_still_exits_two(self):
        output = io.StringIO()
        with patch.object(sys, "argv", ["inspector", "--config", "x", "--lock-file", "y"]), redirect_stdout(output), \
             patch.object(inspector, "require_entrypoint_stdio"), \
             patch.object(inspector, "inspect", return_value={"headroom_alert": True}) as inspected, \
             self.assertRaises(SystemExit) as exit:
            inspector.main()
        self.assertEqual(exit.exception.code, 2)
        inspected.assert_called_once_with(Path("x"), Path("y"))
        self.assertEqual(json.loads(output.getvalue()), {"headroom_alert": True})

    def test_report_write_failure_exits_one_without_buffered_output(self):
        valid = ["inspector", "--config", "x", "--lock-file", "y"]
        for args in (valid, valid + ["--unsupported"]):
            with self.subTest(args=args):
                stream = Mock()
                stream.fileno.return_value = 19
                with patch.object(sys, "argv", args), patch.object(sys, "stdout", stream), \
                     redirect_stderr(io.StringIO()), patch.object(inspector, "require_entrypoint_stdio"), \
                     patch.object(inspector, "require_descriptor"), patch.object(inspector, "require_report_stream"), \
                     patch.object(inspector, "inspect", return_value={"headroom_alert": True}) as inspected, \
                     patch.object(inspector.os, "write", side_effect=[2, OSError(errno.EFBIG, "fixture")]) as write, \
                     self.assertRaises(SystemExit) as exit:
                    inspector.main()
                self.assertEqual(exit.exception.code, 1)
                if args == valid:
                    inspected.assert_called_once_with(Path("x"), Path("y"))
                else:
                    inspected.assert_not_called()
                self.assertEqual(write.call_count, 2)
                original, rest = [bytes(call.args[1]) for call in write.call_args_list]
                self.assertEqual(rest, original[2:])
                self.assertEqual(write.call_args.args[0], 19)
                stream.write.assert_not_called()
                stream.flush.assert_not_called()

    def test_report_pipe_preflight_inspects_only_existing_error(self):
        poller = Mock()
        poll_error = 8
        fake_select = SimpleNamespace(poll=Mock(return_value=poller), POLLERR=poll_error, POLLHUP=16, POLLNVAL=32)
        with patch.object(retention, "select", fake_select), \
             patch.object(retention.os, "fstat", return_value=SimpleNamespace(st_mode=stat.S_IFIFO)):
            poller.poll.return_value = []
            retention.check_report_pipe(19)
            poller.register.assert_called_once_with(19, 0)
            poller.poll.assert_called_once_with(0)
            poller.poll.return_value = [(19, poll_error)]
            with self.assertRaisesRegex(OSError, "unavailable"):
                retention.check_report_pipe(19)
