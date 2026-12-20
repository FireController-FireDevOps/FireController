from contextlib import nullcontext
import errno
from pathlib import Path
import select
import socket
import stat
import sys
from types import SimpleNamespace
import unittest
from unittest.mock import Mock, patch

import artifact_operation
import artifact_retention
import prepared_release


class ArtifactReviewBoundsTests(unittest.TestCase):
    def test_report_preflight_does_not_dispatch_nonblocking_output(self):
        stream = Mock()
        stream.fileno.return_value = 19
        with (
            patch.object(sys, "stdout", stream),
            patch.object(artifact_retention.os, "get_blocking", return_value=False) as blocking,
            patch.object(artifact_retention, "check_report_pipe") as pipe,
            patch.object(artifact_retention, "require_descriptor") as descriptor,
            self.assertRaisesRegex(artifact_retention.Refuse, "writable stdout required"),
        ):
            artifact_retention.require_entrypoint_report()
        blocking.assert_called_once_with(19)
        descriptor.assert_called_once_with(
            1, readable=False, purpose="writable stdout required for operation report")
        pipe.assert_not_called()
        stream.write.assert_not_called()

    def test_report_preflight_preserves_blocking_output(self):
        stream = Mock()
        stream.fileno.return_value = 19
        with (
            patch.object(sys, "stdout", stream),
            patch.object(artifact_retention.os, "get_blocking", return_value=True),
            patch.object(artifact_retention, "check_report_pipe") as pipe,
            patch.object(artifact_retention, "require_descriptor") as descriptor,
        ):
            artifact_retention.require_entrypoint_report()
        pipe.assert_called_once_with(19)
        self.assertEqual([call.args[0] for call in descriptor.call_args_list], [1, 19])
        stream.write.assert_not_called()

    def test_report_preflight_checks_disconnect_without_waiting(self):
        for kind in (stat.S_IFSOCK, stat.S_IFIFO):
            with self.subTest(kind=kind):
                poller = Mock()
                poller.poll.return_value = []
                with (
                    patch.object(artifact_retention.os, "fstat", return_value=SimpleNamespace(st_mode=kind)),
                    patch.object(artifact_retention.select, "poll", return_value=poller),
                    patch.object(artifact_retention, "check_unix_report_peer") as socket_check,
                ):
                    artifact_retention.check_report_pipe(8)
                    if kind == stat.S_IFSOCK:
                        socket_check.assert_called_once_with(8)
                    else:
                        socket_check.assert_not_called()
                    poller.register.assert_called_once_with(8, 0)
                    poller.poll.assert_called_once_with(0)
                    poller.poll.return_value = [(8, select.POLLHUP)]
                    with self.assertRaisesRegex(OSError, "report stream"):
                        artifact_retention.check_report_pipe(8)
        with (
            patch.object(artifact_retention.os, "fstat", return_value=SimpleNamespace(st_mode=stat.S_IFREG)),
            patch.object(artifact_retention.select, "poll") as poll,
        ):
            artifact_retention.check_report_pipe(8)
            poll.assert_not_called()

    def test_unix_stream_peer_preflight_preserves_descriptor_and_sends_no_payload(self):
        for result in (None, BlockingIOError(errno.EAGAIN, "fixture"), BrokenPipeError(errno.EPIPE, "fixture")):
            with (
                self.subTest(result=result),
                patch.object(artifact_retention.socket, "MSG_DONTWAIT", 64, create=True),
                patch.object(artifact_retention.socket, "MSG_NOSIGNAL", 16384, create=True),
                patch.object(artifact_retention.socket, "getdefaulttimeout", return_value=None),
                patch.object(artifact_retention.socket, "socket") as attach,
            ):
                peer = attach.return_value
                peer.family, peer.type = socket.AF_UNIX, socket.SOCK_STREAM
                peer.send.side_effect = result
                if isinstance(result, BrokenPipeError):
                    with self.assertRaises(BrokenPipeError):
                        artifact_retention.check_unix_report_peer(8)
                else:
                    artifact_retention.check_unix_report_peer(8)
                attach.assert_called_once_with(fileno=8)
                peer.send.assert_called_once_with(b"", 64 | 16384)
                peer.detach.assert_called_once_with()
                peer.close.assert_not_called()

    def test_socket_with_global_timeout_is_not_wrapped_or_reconfigured(self):
        with (
            patch.object(artifact_retention.socket, "MSG_DONTWAIT", 64, create=True),
            patch.object(artifact_retention.socket, "MSG_NOSIGNAL", 16384, create=True),
            patch.object(artifact_retention.socket, "getdefaulttimeout", return_value=0.1),
            patch.object(artifact_retention.socket, "socket") as attach,
            self.assertRaisesRegex(OSError, "without changing its mode"),
        ):
            artifact_retention.check_unix_report_peer(8)
        attach.assert_not_called()

    def test_receipt_path_preflight_only_accepts_absence(self):
        receipt = Path("/fixture/receipt")
        witness = Path("/fixture/receipt.committed")
        for responses, expected in (
            ([FileNotFoundError(), FileNotFoundError()], None),
            ([FileNotFoundError(), OSError(errno.ENAMETOOLONG, "fixture")], "unused terminal receipt path"),
            ([SimpleNamespace(st_mode=stat.S_IFLNK)], "terminal receipt already exists"),
        ):
            with self.subTest(expected=expected), patch.object(artifact_operation.os, "lstat", side_effect=responses) as lookup:
                if expected:
                    with self.assertRaisesRegex(artifact_operation.Refuse, expected):
                        artifact_operation.require_unused_receipt_paths(receipt, witness)
                else:
                    artifact_operation.require_unused_receipt_paths(receipt, witness)
                self.assertEqual([call.args[0] for call in lookup.call_args_list], [receipt, witness][:len(responses)])

    def test_manual_collector_reports_explicit_failure_without_buffering(self):
        argv = ["collector", "--root", "/fixture", "--manifest", "/fixture/manifest",
                "--lock-file", "/fixture/lease", "--current-revision", "a" * 40,
                "--verified-rollback-revision", "b" * 40]
        for apply, outcome in ((False, {"removal_failed": True}),
                               (False, {"headroom_unavailable": True}),
                               (False, {}), (True, {})):
            with self.subTest(apply=apply, outcome=outcome):
                stream = Mock()
                stream.fileno.return_value = 19
                with (
                    patch.object(sys, "argv", argv + (["--apply"] if apply else [])),
                    patch.object(sys, "stdout", stream),
                    patch.object(sys, "stderr", Mock()),
                    patch.object(artifact_retention, "require_entrypoint_stdio"),
                    patch.object(artifact_retention, "open_lease", return_value=nullcontext(17)),
                    patch.object(artifact_retention.fcntl, "flock"),
                    patch.object(artifact_retention, "collect_locked", return_value=outcome) as collect,
                    patch.object(artifact_retention.os, "write", side_effect=[2, OSError(errno.EFBIG, "fixture")]) as write,
                    self.assertRaises(SystemExit) as stopped,
                ):
                    artifact_retention.main()
                self.assertEqual(stopped.exception.code, 1)
                collect.assert_called_once()
                self.assertIs(collect.call_args.args[0].apply, apply)
                self.assertEqual([call.args[0] for call in write.call_args_list], [19, 19])
                first, rest = [bytes(call.args[1]) for call in write.call_args_list]
                self.assertEqual(first[2:], rest)
                stream.write.assert_not_called()
                stream.flush.assert_not_called()

    def test_release_custody_promotes_descriptor_before_yield(self):
        observed = SimpleNamespace(st_dev=2, st_ino=3)
        with (
            patch.object(prepared_release.os, "open", return_value=1),
            patch.object(prepared_release.os, "close") as close,
            patch.object(prepared_release.os, "fstat", return_value=observed),
            patch.object(prepared_release.os, "stat", return_value=observed),
            patch.object(prepared_release.fcntl, "fcntl", return_value=7) as duplicate,
            patch.object(prepared_release.fcntl, "flock") as lock,
        ):
            with prepared_release.custody("inert-lease") as fd:
                self.assertEqual(fd, 7)
                duplicate.assert_called_once_with(1, prepared_release.fcntl.F_DUPFD_CLOEXEC, 3)
                close.assert_called_once_with(1)
                self.assertEqual(lock.call_args.args[0], 7)
            self.assertEqual([args.args[0] for args in close.call_args_list], [1, 7])

    def test_enrollment_overlap_handles_prefix_siblings_and_shared_recovery(self):
        def entry(path, recovery="recovery/copy"):
            return {
                "path": path,
                "recovery_path": recovery,
                "revision": "a" * 40,
                "sha256": "b" * 64,
                "expires_at": 1,
            }

        sibling_only = [entry("a-b/file"), entry("a/b"), entry("a/c")]
        self.assertEqual(artifact_retention.validated_entries({
            "version": 1, "artifacts": sibling_only,
        }), sibling_only)
        for extra in (entry("a"), entry("a/d", "recovery/copy/nested")):
            with self.subTest(extra=extra):
                with self.assertRaisesRegex(artifact_retention.Refuse, "ancestor"):
                    artifact_retention.validated_entries({
                        "version": 1, "artifacts": sibling_only + [extra],
                    })
