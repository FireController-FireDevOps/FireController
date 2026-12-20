import errno
import json
import os
import re
import shutil
import sqlite3
import subprocess
import sys
import time
import unittest
from pathlib import Path

from artifact_test_fixtures import temporary_directory
from scoped_sqlite_strace import decode_capacity_write
from scoped_sqlite_trace import require_capacity_write


# -ttt uses microseconds on older native strace releases.
# Preserve the captured timestamp while padding to decoder width.
def native_trace_line(line):
    return re.sub(
        r"^([1-9][0-9]* +[0-9]+\.)([0-9]{6,9})( +)",
        lambda m: m[1] + m[2].ljust(9, "0") + m[3],
        line, count=1,
    )


class ScopedSqliteStraceTest(unittest.TestCase):
    def test_native_microsecond_capacity_write_reaches_descriptor_observer(self):
        line = (
            '41 10.000035 pwrite64(9</fixture/test-wal>, "x", 1, 0) '
            '= -1 ENOSPC (No space left on device)'
        )
        seen = []

        def descriptor(pid, fd, stamp, path):
            seen.append((pid, fd, stamp, path))
            return 2, 3, 4

        event = decode_capacity_write(
            native_trace_line(line),
            trace_to_monotonic=lambda ns: ns - 10**10,
            observe_descriptor=descriptor,
        )
        self.assertEqual(seen, [(41, 9, 35000, "/fixture/test-wal")])
        self.assertIsNotNone(event)
        self.assertEqual(event.error, errno.ENOSPC)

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

    def test_terminal_capacity_errno_alone_dispatches_observation(self):
        prefix = '41 10.000000035 pwrite64(9</fixture/test-wal>, "record", 6, 0)'
        seen = []

        def descriptor(pid, fd, stamp, path):
            seen.append((pid, fd, stamp, path))
            return 2, 3, 4

        def decode(result):
            return decode_capacity_write(prefix + " = " + result, trace_to_monotonic=lambda ns: ns,
                                         observe_descriptor=descriptor)

        self.assertIsNone(decode("-1 EIO (I/O error)"))
        self.assertIsNone(decode("6"))
        self.assertEqual(seen, [])
        self.assertEqual(decode("-1 ENOSPC (No space left on device)").error, errno.ENOSPC)
        self.assertEqual(decode("-1 EDQUOT (Disk quota exceeded)").error, errno.EDQUOT)
        self.assertEqual(len(seen), 2)

    def test_write_forms_require_complete_top_level_operands(self):
        buffer = r'"a,b\"c"...'
        vector = r'[{iov_base="a,b", iov_len=3}, ...]'
        forms = {
            "write": (buffer, "5"),
            "writev": (vector, "2"),
            "pwrite64": (buffer, "5", "0"),
            "pwritev": (vector, "2", "0"),
            "pwritev2": (vector, "2", "-1", "RWF_DSYNC"),
        }
        seen = []
        def decode(call, fields):
            return decode_capacity_write(
                f'41 10.000000035 {call}(9</fixture/test-wal>, {", ".join(fields)})'
                ' = -1 ENOSPC (No space left on device)',
                trace_to_monotonic=lambda ns: ns,
                observe_descriptor=lambda *args: (seen.append(args) or (2, 3, 4)),
            )

        for call, fields in forms.items():
            with self.subTest(call=call):
                self.assertIsNotNone(decode(call, fields))
                seen.clear()
                for index in range(1, len(fields)):
                    self.assertIsNone(decode(call, fields[:index] + fields[index + 1:]))
                self.assertIsNone(decode(call, fields + ("unexpected",)))
                self.assertEqual(seen, [])
        self.assertIsNotNone(decode("write", ("0x1234", "8")))
        self.assertIsNone(decode("writev", (r'[{iov_base="a,b", iov_len=3}', "1")))

    def test_pwritev2_requires_complete_flags_before_scope_callbacks(self):
        seen = []

        def decode(flags):
            return decode_capacity_write(
                f'41 10.000000035 pwritev2(9</fixture/test-wal>, NULL, 1, -1, {flags})'
                ' = -1 ENOSPC (No space left on device)',
                trace_to_monotonic=lambda ns: (seen.append(ns) or ns),
                observe_descriptor=lambda *args: (seen.append(args) or (2, 3, 4)),
            )

        for flags in ("0", "RWF_DSYNC", "RWF_HIPRI|RWF_DSYNC", "0x20",
                      "0x20 /* RWF_??? */", "RWF_DSYNC|0x20"):
            with self.subTest(flags=flags):
                seen.clear()
                self.assertIsNotNone(decode(flags))
                self.assertEqual(len(seen), 2)

        seen.clear()
        for flags in ("...", "RWF_DSYNC|", "RWF_UNKNOWN", "0x", "0x20 /* RWF_???"):
            with self.subTest(flags=flags):
                self.assertIsNone(decode(flags))
        self.assertEqual(seen, [])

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

    def test_real_logical_sqlite_full_leaves_free_space(self):
        with temporary_directory() as scratch:
            self.assertGreater(shutil.disk_usage(scratch).free, 2**20)
            with sqlite3.connect(Path(scratch) / "limit.sqlite") as db:
                db.execute("CREATE TABLE t (body BLOB)")
                page_count, = db.execute("PRAGMA page_count").fetchone()
                db.execute(f"PRAGMA max_page_count={page_count}")
                with self.assertRaises(sqlite3.OperationalError) as failure:
                    db.execute("INSERT INTO t VALUES (zeroblob(65536))")
                self.assertEqual(failure.exception.sqlite_errorcode, sqlite3.SQLITE_FULL)
                self.assertGreater(shutil.disk_usage(scratch).free, 2**20)

    @unittest.skipUnless(
        os.environ.get("FC_SCOPED_REQUIRE_LOGICAL_FULL_TRACE") == "1",
        "requires the native fixture storage trace qualifier",
    )
    def test_trace_of_real_logical_sqlite_full_does_not_qualify(self):
        controlled_insert = """
import json
import os
from pathlib import Path
import sqlite3
import sys

with sqlite3.connect(sys.argv[1]) as db:
    db.execute("CREATE TABLE t (body BLOB)")
    page_count, = db.execute("PRAGMA page_count").fetchone()
    db.execute(f"PRAGMA max_page_count={page_count}")
    try:
        db.execute("INSERT INTO t VALUES (zeroblob(65536))")
    except sqlite3.OperationalError as failure:
        code = failure.sqlite_errorcode
    else:
        raise AssertionError("the logical page limit did not refuse the insert")
# Record the SQL outcome and child identity, not an observation of kernel writes.
birth = int(Path("/proc/self/stat").read_text().rsplit(")", 1)[1].split()[19])
print(json.dumps([os.getpid(), birth, code]))
"""
        with temporary_directory() as scratch:
            self.assertGreater(shutil.disk_usage(scratch).free, 2**20)
            target = Path(scratch) / "limit.sqlite"
            trace = Path(scratch) / "logical-full.strace"
            window_start = time.monotonic_ns()
            realtime_offset = time.time_ns() - window_start
            result = subprocess.run(
                ["strace", "-f", "-ttt", "-yy", "-e", "trace=write,writev,pwrite64,pwritev,pwritev2",
                 "-o", str(trace), sys.executable, "-B", "-c", controlled_insert, str(target)],
                capture_output=True, text=True, check=True, timeout=15,
            )
            window = (window_start, time.monotonic_ns())
            pid, birth, code = json.loads(result.stdout)
            self.assertEqual(code, sqlite3.SQLITE_FULL)
            self.assertGreater(shutil.disk_usage(scratch).free, 2**20)
            self.assertLess(trace.stat().st_size, 128 * 1024)
            lines = trace.read_text().splitlines()
            # Require a complete real trace of this child, including an actual
            # successful database write during setup. An empty/missing trace
            # or one from a different process cannot qualify the negative.
            self.assertTrue(lines)
            self.assertRegex(lines[-1], rf"^{pid} +[0-9]+\.[0-9]+ +\+\+\+ exited with 0 \+\+\+$")
            self.assertTrue(any(
                re.match(rf"^{pid} +[0-9]+\.[0-9]+ +pwrite64\([0-9]+<{re.escape(str(target))}>,", line)
                and re.search(r"\) += [1-9][0-9]*$", line) for line in lines
            ), "the trace did not include a successful setup write to the disposable database")

            def refuse_unexpected_capacity_write(*_):
                # This optional baseline has no stopped-process pin for a
                # capacity failure. An apparent capacity write invalidates the
                # negative rather than letting an unpinned write disappear.
                self.fail("the logical-FULL control emitted an apparent kernel capacity write")

            observed = [
                event for line in lines
                if (event := decode_capacity_write(
                    native_trace_line(line), trace_to_monotonic=lambda ns: ns - realtime_offset,
                    observe_descriptor=refuse_unexpected_capacity_write,
                )) is not None
            ]
            target_identity = target.stat()
            with self.assertRaisesRegex(ValueError, "no qualifying scoped SQLite capacity write"):
                require_capacity_write(
                    observed, process=(pid, birth),
                    target=(target_identity.st_dev, target_identity.st_ino),
                    window=window, sqlite_code=code,
                )
