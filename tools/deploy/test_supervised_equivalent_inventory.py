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
