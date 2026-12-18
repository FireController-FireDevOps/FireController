"""Pure mock coverage of retained failure input validation."""
import stat
import unittest
from pathlib import Path, PurePosixPath
from types import SimpleNamespace
from unittest.mock import mock_open, patch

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
        work = PurePosixPath("/retained/operation")
        data, scaffold = work / "data", work / "run"
        info = SimpleNamespace(st_mode=stat.S_IFDIR, st_uid=7)
        def children(path):
            if path == work:
                return iter((data, scaffold))
            if path == data:
                return iter(())
            raise AssertionError("a mounted scaffold must not have its contents inspected")

        with patch.object(type(work), "is_dir", create=True, return_value=True), \
                patch.object(type(work), "is_symlink", create=True, return_value=False), \
                patch.object(type(work), "lstat", create=True, return_value=info), \
                patch.object(type(work), "iterdir", create=True, new=children), \
                patch.object(supervised.os, "geteuid", create=True, return_value=7), \
                patch.object(supervised.operation, "directory_has_only",
                             side_effect=lambda path, expected: path == data and expected is None):
            for target in (scaffold, scaffold / "child"):
                with self.subTest(target=target), patch.object(
                        supervised, "require_unmounted_recovery_workspace",
                        return_value=[SimpleNamespace(target=target)]):
                    with self.assertRaisesRegex(Refuse, "unmounted failure scaffold"):
                        supervised.inventory(work, removed=True)
            with patch.object(supervised, "require_unmounted_recovery_workspace",
                              return_value=[SimpleNamespace(target=PurePosixPath("/"))]), \
                    patch.object(type(work), "iterdir", create=True,
                                 new=lambda path: iter(()) if path == scaffold else children(path)):
                supervised.inventory(work, removed=True)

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
