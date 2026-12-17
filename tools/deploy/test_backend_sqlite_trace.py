"""Synthetic, nonprivileged evidence checks for the backend trace."""
from pathlib import Path
import unittest
from verify_backend_sqlite_trace import has_expected_write


class BackendTraceTest(unittest.TestCase):
    operation = Path("/fixture/volume/wal-full")

    def test_wal_uses_only_the_exact_database_wal(self):
        wal = '17 pwrite64(4</fixture/volume/wal-full/data/proof.sqlite3-wal>, "x", 1, 0) = 1'
        unrelated = '17 write(5</fixture/volume/wal-full/data/unrelated>, "x", 1) = -1 ENOSPC (full)'
        full = wal.replace("= 1", "= -1 ENOSPC (full)")
        self.assertTrue(has_expected_write([wal], self.operation, "wal", full=False))
        self.assertFalse(has_expected_write([wal, unrelated], self.operation, "wal", full=True))
        self.assertFalse(has_expected_write([full], self.operation, "wal", full=True))
        self.assertTrue(has_expected_write([wal, full], self.operation, "wal", full=True))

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
