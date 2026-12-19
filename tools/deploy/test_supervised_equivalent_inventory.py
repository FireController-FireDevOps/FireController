"""Inert scaffold checks; never mount or remove anything with privilege."""
from pathlib import Path
import stat
from tempfile import TemporaryDirectory
from types import SimpleNamespace
import unittest
from unittest.mock import patch

from artifact_retention import Refuse
import supervised_equivalent as subject


class SupervisedInventoryTest(unittest.TestCase):
    def test_recovery_requires_mount_inventory_without_exact_workspace_aliases(self):
        with TemporaryDirectory() as directory:
            work = Path(directory).resolve()
            data = work / "data"
            data.mkdir()
            with patch.object(Path, "is_mount", return_value=False), \
                    patch.object(subject.common, "open", create=True):
                with patch.object(subject.common, "parse_mounts", return_value=[SimpleNamespace(target=Path("/"))]):
                    subject.require_unmounted_recovery_workspace(work)
                for mount_points in ([work], [data], []):
                    with self.subTest(mount_points=mount_points), patch.object(
                            subject.common, "parse_mounts", return_value=[SimpleNamespace(target=p) for p in mount_points]):
                        with self.assertRaisesRegex(Refuse, "mounted or unqualified"):
                            subject.require_unmounted_recovery_workspace(work)

    def test_disposition_entry_points_refuse_before_inventory_or_receipt_read(self):
        work = Path("/inert/operation")
        with patch.object(subject.common, "require_unmounted_disposition_workspace",
                          side_effect=Refuse("fixture mounted")) as guard, \
                patch.object(subject.common, "read_record") as records:
            with self.assertRaisesRegex(Refuse, "fixture mounted"):
                subject.common.verify_disposed(work)
            guard.assert_called_once_with(work)
            records.assert_not_called()
        with patch.object(subject, "require_unmounted_recovery_workspace",
                          side_effect=Refuse("fixture mounted")) as guard, \
                patch.object(Path, "is_dir") as inspect:
            with self.assertRaisesRegex(Refuse, "fixture mounted"):
                subject.inventory(work, removed=True)
            guard.assert_called_once_with(work)
            inspect.assert_not_called()

    def test_scaffold_checks_identity_mount_and_content(self):
        with TemporaryDirectory() as directory:
            work = Path(directory).resolve()
            scaffold = work / "root"
            scaffold.mkdir()
            info = scaffold.lstat()
            owner = SimpleNamespace(st_dev=info.st_dev, st_ino=info.st_ino, st_mode=info.st_mode, st_uid=0)
            original_lstat = Path.lstat

            def as_systemd(path, **kwargs):
                return owner if path == scaffold else original_lstat(path, **kwargs)

            with patch.object(Path, "lstat", as_systemd):
                with patch.object(subject, "parse_mounts", return_value=[SimpleNamespace(target=Path("/"))]):
                    subject.verify_root_scaffold(work, scaffold, owner)
                    (scaffold / "unexpected").touch()
                    with self.assertRaisesRegex(Refuse, "nonempty"):
                        subject.verify_root_scaffold(work, scaffold, owner)
                with patch.object(subject, "parse_mounts", return_value=[SimpleNamespace(target=scaffold)]):
                    with self.assertRaisesRegex(Refuse, "unmounted"):
                        subject.verify_root_scaffold(work, scaffold, owner)
                with patch.object(subject, "parse_mounts", return_value=[]):
                    with self.assertRaisesRegex(Refuse, "unmounted"):
                        subject.verify_root_scaffold(work, scaffold, owner)
                with self.assertRaisesRegex(Refuse, "unexpected"):
                    subject.verify_root_scaffold(work, scaffold, SimpleNamespace(**{**vars(owner), "st_mode": stat.S_IFLNK}))
                with self.assertRaisesRegex(Refuse, "unexpected"):
                    subject.verify_root_scaffold(work, scaffold, SimpleNamespace(**{**vars(owner), "st_dev": info.st_dev + 1}))
