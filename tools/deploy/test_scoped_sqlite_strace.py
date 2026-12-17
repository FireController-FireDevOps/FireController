import errno
import shutil
import sqlite3
import tempfile
import unittest
from pathlib import Path

from scoped_sqlite_strace import decode_capacity_write
from scoped_sqlite_trace import require_capacity_write


class ScopedSqliteStraceTest(unittest.TestCase):
    def test_only_complete_scoped_write_with_independent_pin(self):
        line = '41 10.000000035 pwrite64(9</fixture/test-wal>, "x", 1, 0) = -1 ENOSPC (No space left on device)'
        seen = []

        def descriptor(pid, fd, time, path):
            seen.append((pid, fd, time, path))
            if seen[-1] == (41, 9, 35, "/fixture/test-wal"):
                return 2, 3, 4
            return None

        def decode(text):
            return decode_capacity_write(
                text,
                trace_to_monotonic=lambda n: n - 10**10,
                observe_descriptor=descriptor,
            )

        event = decode(line)
        self.assertEqual(event.error, errno.ENOSPC)
        def mismatched_descriptor(pid, fd, time, path):
            self.assertEqual((pid, fd, time, path), (41, 9, 35, "/fixture/test-wal"))
            return 2, 3, 99

        mismatched = decode_capacity_write(
            line, trace_to_monotonic=lambda n: n - 10**10,
            observe_descriptor=mismatched_descriptor,
        )
        self.assertEqual(mismatched.descriptor_inode, 99)
        with self.assertRaises(ValueError):
            require_capacity_write(
                [mismatched], process=(41, 2), target=(3, 4), window=(30, 40), sqlite_code=13,
            )
        self.assertIsNone(decode(line.replace("ENOSPC (No space left on device)", "EIO (I/O error)")))
        self.assertIsNone(decode(line.replace("41 ", "42 ", 1)))
        self.assertIsNone(decode(line.replace("test-wal", "other-wal")))
        self.assertIsNone(decode(line.replace("pwrite64", "fallocate")))
        self.assertIsNone(decode(line.split(" = ", 1)[0]))

    def test_numeric_bounds_refuse_before_scope_callbacks(self):
        line = ('{pid} {seconds}.000000035 pwrite64({fd}</fixture/test-wal>, '
                '"x", 1, 0) = -1 ENOSPC (No space left on device)')

        def unexpected(*_):
            self.fail("malformed numbers must not reach the scope callbacks")

        for field, value in (
            ("pid", "9" * 4301),
            ("fd", "9" * 4301),
            ("seconds", "9" * 4301),
            ("pid", str(2**31)),
            ("fd", str(2**31)),
            ("seconds", str(2**63)),
        ):
            with self.subTest(field=field, width=len(value)):
                fields = dict(pid="41", fd="9", seconds="10")
                fields[field] = value
                self.assertIsNone(decode_capacity_write(
                    line.format(**fields), trace_to_monotonic=unexpected,
                    observe_descriptor=unexpected,
                ))

        parsed = decode_capacity_write(
            line.format(pid=2**31 - 1, fd=0, seconds=2**63 - 1),
            trace_to_monotonic=lambda ns: ns,
            observe_descriptor=lambda *args: (2, 3, 4),
        )
        self.assertEqual(parsed.pid, 2**31 - 1)
        self.assertEqual(parsed.event_ns, (2**63 - 1) * 10**9 + 35)

    def test_real_logical_sqlite_full_does_not_qualify(self):
        with tempfile.TemporaryDirectory() as scratch:
            self.assertGreater(shutil.disk_usage(scratch).free, 2**20)
            with sqlite3.connect(Path(scratch) / "limit.sqlite") as db:
                db.execute("CREATE TABLE t (body BLOB)")
                page_count, = db.execute("PRAGMA page_count").fetchone()
                db.execute(f"PRAGMA max_page_count={page_count}")
                with self.assertRaises(sqlite3.OperationalError) as failure:
                    db.execute("INSERT INTO t VALUES (zeroblob(65536))")
                self.assertEqual(failure.exception.sqlite_errorcode, sqlite3.SQLITE_FULL)
                self.assertGreater(shutil.disk_usage(scratch).free, 2**20)
                with self.assertRaises(ValueError):
                    require_capacity_write(
                        [], process=(41, 2), target=(3, 4), window=(30, 40),
                        sqlite_code=failure.exception.sqlite_errorcode,
                    )
