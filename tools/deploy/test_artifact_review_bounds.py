import select
import stat
from types import SimpleNamespace
import unittest
from unittest.mock import Mock, patch

import artifact_retention
import prepared_release


class ArtifactReviewBoundsTests(unittest.TestCase):
    def test_report_preflight_checks_disconnect_without_waiting(self):
        for kind in (stat.S_IFSOCK, stat.S_IFIFO):
            with self.subTest(kind=kind):
                poller = Mock()
                poller.poll.return_value = []
                with (
                    patch.object(artifact_retention.os, "fstat", return_value=SimpleNamespace(st_mode=kind)),
                    patch.object(artifact_retention.select, "poll", return_value=poller),
                ):
                    artifact_retention.check_report_pipe(8)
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
