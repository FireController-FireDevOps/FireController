"""Synthetic, nonprivileged evidence checks for the backend trace."""
from pathlib import PurePosixPath
import unittest
from verify_backend_sqlite_trace import has_expected_write


class BackendTraceTest(unittest.TestCase):
    operation = PurePosixPath("/fixture/volume/wal-full")

    def test_wal_uses_only_the_exact_database_wal(self):
        wal = '17 pwrite64(4</fixture/volume/wal-full/data/proof.sqlite3-wal>, "x", 1, 0) = 1'
        unrelated = '17 write(5</fixture/volume/wal-full/data/unrelated>, "x", 1) = -1 ENOSPC (full)'
        full = wal.replace("= 1", "= -1 ENOSPC (full)")
        unrelated_write = unrelated.replace("= -1 ENOSPC (full)", "= 1")
        self.assertFalse(has_expected_write([unrelated_write], self.operation, "wal", full=False))
        self.assertFalse(has_expected_write([unrelated_write, unrelated], self.operation, "wal", full=True))
        self.assertTrue(has_expected_write([wal], self.operation, "wal", full=False))
        self.assertFalse(has_expected_write([wal, unrelated], self.operation, "wal", full=True))
        self.assertFalse(has_expected_write([full], self.operation, "wal", full=True))
        self.assertTrue(has_expected_write([wal, full], self.operation, "wal", full=True))
        self.assertFalse(has_expected_write([full, wal], self.operation, "wal", full=True))
        self.assertTrue(has_expected_write([full, wal, full], self.operation, "wal", full=True))

    def test_wal_evidence_resets_at_descriptor_close(self):
        path = "/fixture/volume/wal-full/data/proof.sqlite3-wal"
        wrote = f'17 pwrite64(4<{path}>, "x", 1, 0) = 1'
        full = f'17 fsync(4<{path}>) = -1 ENOSPC (full)'
        for close in (f"17 close(4<{path}>) = 0", "17 close(4 <unfinished ...>"):
            with self.subTest(close=close):
                self.assertFalse(has_expected_write([wrote, close, full], self.operation, "wal", full=True))
                self.assertFalse(has_expected_write([full, close, wrote], self.operation, "wal", full=True))
                self.assertTrue(has_expected_write([wrote, close, wrote, full], self.operation, "wal", full=True))
        other_process = f"18 close(4<{path}>) = 0"
        self.assertTrue(has_expected_write([wrote, other_process, full], self.operation, "wal", full=True))

    def test_temp_is_bound_to_designated_tmp_and_its_deleted_file(self):
        temp = '17 pwrite64(4</fixture/volume/wal-full/tmp/etilqs_Ag123 (deleted)>, "x", 1, 0) = 1'
        wrong = temp.replace("/tmp/", "/data/")
        full = temp.replace("= 1", "= -1 EDQUOT (quota)")
        self.assertTrue(has_expected_write([temp], self.operation, "temp", full=False))
        self.assertFalse(has_expected_write([wrong], self.operation, "temp", full=False))
        self.assertFalse(has_expected_write([temp, full.replace("/tmp/", "/data/")], self.operation, "temp", full=True))
        self.assertFalse(has_expected_write([temp, full.replace("etilqs_Ag123", "etilqs_Other1")], self.operation, "temp", full=True))
        self.assertTrue(has_expected_write([temp, full], self.operation, "temp", full=True))
        self.assertFalse(has_expected_write([temp, full], self.operation, "wal", full=True))


    def test_temp_accepts_only_deleted_anonymous_inode_in_exact_fixture_tmp(self):
        named = '17 pwrite64(4</fixture/volume/wal-full/tmp/etilqs_Ag123>(deleted), "x", 1, 0) = 1'
        anonymous = named.replace("etilqs_Ag123", "#1154834")
        self.assertTrue(has_expected_write([named], self.operation, "temp", full=False))
        self.assertTrue(has_expected_write([anonymous], self.operation, "temp", full=False))
        self.assertFalse(has_expected_write([anonymous.replace("(deleted)", "")], self.operation, "temp", full=False))
        self.assertFalse(has_expected_write([anonymous.replace("/tmp/", "/data/")], self.operation, "temp", full=False))
        self.assertFalse(has_expected_write([anonymous.replace("#1154834", "#arbitrary")], self.operation, "temp", full=False))
        self.assertFalse(has_expected_write([anonymous], self.operation, "wal", full=False))

        exhausted = (
            '17 fsync(4</fixture/volume/wal-full/tmp/#1154834>(deleted)) = -1 ENOSPC (full)'
        )
        self.assertTrue(has_expected_write([anonymous, exhausted], self.operation, "temp", full=True))
        self.assertFalse(has_expected_write([exhausted], self.operation, "temp", full=True))
        for unrelated in (
            exhausted.replace("17 fsync", "18 fsync"),
            exhausted.replace("fsync(4", "fsync(5"),
            exhausted.replace("#1154834", "#1154835"),
            exhausted.replace("ENOSPC", "EIO"),
            exhausted.replace("(deleted)", ""),
        ):
            with self.subTest(unrelated=unrelated):
                self.assertFalse(has_expected_write([anonymous, unrelated], self.operation, "temp", full=True))
