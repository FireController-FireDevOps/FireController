from contextlib import nullcontext
import os
from pathlib import Path
from types import SimpleNamespace
import unittest
from unittest.mock import patch

from artifact_test_fixtures import temporary_directory
from qualify_scoped_launches import _BALLAST_FLOOR, _ForegroundBallastCustody, _owned_trace_ballast


class ScopedTraceBallastTest(unittest.TestCase):
    def test_bounded_allocation_retained_until_owner_reaps(self):
        for disposition in ("reaped_group_empty", "refused_leader_only", "unrelated_proof", "not_terminal"):
            with self.subTest(disposition=disposition), temporary_directory() as path:
                custody = _ForegroundBallastCustody()
                owner = SimpleNamespace(returncode=None)
                custody.record_owner(owner)
                reaped = disposition == "reaped_group_empty"
                root = Path(path)
                root_fd = os.open(root, os.O_RDONLY | os.O_DIRECTORY)
                try:
                    total = 16 << 20
                    before = 10 << 20

                    def allocate(fd, offset, size):
                        self.assertEqual(offset, 0)
                        self.assertLess(size, before - _BALLAST_FLOOR)
                        # Mock successful allocation without filling the filesystem.
                        os.ftruncate(fd, size)

                    def space(fd):
                        self.assertEqual(fd, root_fd)
                        allocated = (root / "ballast").stat().st_size if (root / "ballast").exists() else 0
                        return before - allocated, total

                    with (patch("qualify_scoped_launches._ballast_space", side_effect=space),
                          patch("qualify_scoped_launches.os.posix_fallocate", side_effect=allocate),
                          self.assertRaisesRegex(RuntimeError, "reap unconfirmed") if not reaped else nullcontext()):
                        with _owned_trace_ballast(root_fd, root.stat().st_dev, "ballast", may_release=custody.may_release):
                            self.assertTrue((root / "ballast").is_file())
                            if disposition != "not_terminal":
                                owner.returncode = 45
                            if disposition in ("reaped_group_empty", "not_terminal"):
                                custody.confirm_group_reaped(owner)
                            elif disposition == "unrelated_proof":
                                custody.confirm_group_reaped(SimpleNamespace(returncode=45))
                    self.assertEqual((root / "ballast").exists(), not reaped)
                finally:
                    os.close(root_fd)

    def test_no_allocation_below_floor_and_preserves_existing_entry(self):
        with temporary_directory() as path:
            root = Path(path)
            root_fd = os.open(root, os.O_RDONLY | os.O_DIRECTORY)
            try:
                with (patch("qualify_scoped_launches._ballast_space", return_value=(_BALLAST_FLOOR, 16 << 20)),
                      self.assertRaisesRegex(RuntimeError, "bounded ballast room")):
                    with _owned_trace_ballast(root_fd, root.stat().st_dev, "ballast", may_release=lambda: True):
                        self.fail("no floor")
                (root / "ballast").write_text("unowned marker")
                with (patch("qualify_scoped_launches._ballast_space", return_value=(10 << 20, 16 << 20)),
                      self.assertRaises(FileExistsError)):
                    with _owned_trace_ballast(root_fd, root.stat().st_dev, "ballast", may_release=lambda: True):
                        self.fail("replaced an existing marker")
                self.assertEqual((root / "ballast").read_text(), "unowned marker")
            finally:
                os.close(root_fd)
