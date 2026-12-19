"""Pure mock coverage of retained failure input validation."""
from contextlib import nullcontext
import stat
import unittest
from pathlib import Path, PurePosixPath
from types import SimpleNamespace
from unittest.mock import Mock, call, mock_open, patch

import failed_equivalent as failed
import supervised_equivalent as supervised
from artifact_retention import Refuse


class FailedScaffoldReadbackTest(unittest.TestCase):
    def test_foreground_checks_captured_tmp_mounts_and_descendants(self):
        work = PurePosixPath("/retained/operation")
        tmp = work / "tmp"
        with patch.object(type(work), "resolve", create=True, new=lambda path: path), \
                patch.object(type(work), "is_mount", create=True, return_value=False), \
                patch.object(failed, "open", mock_open(), create=True):
            for target, accepted in ((PurePosixPath("/"), True), (work / "tmp-other", True),
                                     (tmp, False), (tmp / "child", False)):
                with self.subTest(target=target), patch.object(
                        failed, "parse_mounts", return_value=[SimpleNamespace(target=target)]):
                    if accepted:
                        failed.require_unmounted_disposition_workspace(work)
                    else:
                        with self.assertRaisesRegex(Refuse, "unmounted failure scaffold"):
                            failed.require_unmounted_disposition_workspace(work)

    def test_supervised_uses_captured_mounts_before_inspecting_scaffold_content(self):
        class StandInPath(PurePosixPath):
            def is_dir(self):
                return self == data

            def is_symlink(self):
                return False

            def lstat(self):
                return SimpleNamespace(st_mode=stat.S_IFDIR, st_uid=123)

        work = StandInPath("/retained/operation")
        scaffold, data = work / "run", work / "data"

        def scandir(path):
            if path == work:
                return nullcontext(iter([SimpleNamespace(name="run"), SimpleNamespace(name="data")]))
            if path in (scaffold, data):
                return nullcontext(iter(()))
            raise AssertionError(f"unexpected directory inspection: {path}")

        scan = Mock(side_effect=scandir)
        storage = SimpleNamespace(scandir=scan, geteuid=lambda: 123)
        with (patch.object(supervised, "os", storage), patch.object(supervised.operation, "os", storage)):
            for target in (scaffold, scaffold / "child"):
                scan.reset_mock()
                with (self.subTest(target=target), patch.object(
                        supervised, "require_unmounted_recovery_workspace",
                        return_value=[SimpleNamespace(target=target)])):
                    with self.assertRaisesRegex(Refuse, "unmounted failure scaffold"):
                        supervised.inventory(work, removed=True)
                self.assertNotIn(call(scaffold), scan.call_args_list)
                scan.assert_called_once_with(work)
            scan.reset_mock()
            with patch.object(supervised, "require_unmounted_recovery_workspace",
                              return_value=[SimpleNamespace(target=PurePosixPath("/"))]):
                supervised.inventory(work, removed=True)
            self.assertEqual(scan.call_args_list, [call(work), call(scaffold), call(data)])

    def test_retained_record_decoding_preserves_refusal_and_unique_fields(self):
        path = Path("synthetic-receipt.json")
        with patch.object(failed, "bounded_regular_file") as read:
            read.return_value = (b'{"version": 1}', None)
            self.assertEqual(failed.read_record(path), {"version": 1})
            read.assert_called_once_with(path, failed.operation.MAX_REPORT, private_mask=0o077)
            for content, reason in ((b'{"version":', "invalid failure record"),
                                    (bytes([255]), "invalid failure record"),
                                    (b'{"version":1,"version":2}', "duplicate rehearsal report field")):
                with self.subTest(content=content):
                    read.return_value = (content, None)
                    with self.assertRaisesRegex(Refuse, reason):
                        failed.read_record(path)

    def test_started_inode_requires_the_canonical_integer_pair(self):
        root = Path.cwd()
        started = dict(version=1, kind="replayable-rehearsal-not-enrolled", operation="inert",
                       source_path=str(root / "source"), source_sha256="a" * 64,
                       runner_path=str(root / "runner"), runner_sha256="b" * 64,
                       source_revision="c" * 40, root=str(root), lease_identity=[7, 9])
        proof = dict(started, state="failed_foreground_reaped", exit_code=45, finished_at=100,
                     work_identity=[7, 10], output_identity=[7, 11], output_sha256="d" * 64)
        failed.validate_proof(proof, started)
        for value in ([7.0, 9], [7, 9.0]):
            with self.subTest(value=value), self.assertRaisesRegex(Refuse, "invalid failure inode"):
                failed.validate_proof(proof, dict(started, lease_identity=value))
