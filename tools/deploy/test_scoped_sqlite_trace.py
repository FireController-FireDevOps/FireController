from dataclasses import replace
import errno
import sqlite3
import unittest

from scoped_sqlite_trace import WriteObservation, require_capacity_write


class ScopedSqliteTraceTest(unittest.TestCase):
    def test_exact_capacity_write_only(self):
        event = WriteObservation(41, 2, 35, 3, 4, "pwrite64", -1, errno.ENOSPC)
        options = dict(process=(41, 2), target=(3, 4), window=(30, 40), sqlite_code=13)
        self.assertEqual(require_capacity_write([event], **options), errno.ENOSPC)
        self.assertEqual(require_capacity_write([replace(event, event_ns=30)], **options), errno.ENOSPC)
        self.assertEqual(
            require_capacity_write([replace(event, error=errno.EIO), event], **options),
            errno.ENOSPC,
        )
        with self.assertRaisesRegex(ValueError, "no qualifying scoped SQLite capacity result"):
            require_capacity_write([event], **dict(options, sqlite_code=sqlite3.SQLITE_IOERR))
        # A logical SQLite size limit is not proof of a kernel write failure.
        for observation in [
            [],
            [replace(event, pid=42)],
            [replace(event, process_start=1)],
            [replace(event, descriptor_inode=5)],
            [replace(event, descriptor_device=5)],
            [replace(event, returned=1)],
            [replace(event, error=errno.EIO)],
            [replace(event, event_ns=29)],
            [replace(event, event_ns=40)],
            [replace(event, returned=4096, error=0)],
            [replace(event, syscall="fallocate")],
        ]:
            with self.subTest(observation=observation), self.assertRaises(ValueError):
                require_capacity_write(observation, **options)

    def test_mock_foreground_capture_rechecks_frozen_owner_provenance(self):
        from scoped_sqlite_trace import ScopedTracePin, ScopedTraceReceipt, qualify_scoped_capture

        event = WriteObservation(41, 2, 35, 3, 4, "pwrite64", -1, errno.ENOSPC)
        pin = ScopedTracePin((41, 2), (3, 4), 3, (30, 40))
        receipt = ScopedTraceReceipt(13)
        calls = []

        def require_pin(current):
            self.assertEqual(current, pin)
            calls.append("verify")

        def capture(current):
            self.assertEqual(current, pin)
            calls.append("capture")
            def events():
                calls.append("read")
                yield event
            return events()

        self.assertEqual(
            qualify_scoped_capture(
                pin, receipt, read_events=capture, require_current_pin=require_pin
            ),
            errno.ENOSPC,
        )
        self.assertEqual(calls, ["verify", "capture", "read", "verify"])
        with self.assertRaises(ValueError):
            qualify_scoped_capture(
                replace(pin, mount_device=99),
                receipt,
                read_events=capture,
                require_current_pin=require_pin,
            )
        self.assertEqual(calls, ["verify", "capture", "read", "verify"])

    def test_mock_foreground_capture_propagates_post_capture_pin_refusal(self):
        from scoped_sqlite_trace import ScopedTracePin, ScopedTraceReceipt, qualify_scoped_capture

        event = WriteObservation(41, 2, 35, 3, 4, "pwrite64", -1, errno.ENOSPC)
        pin = ScopedTracePin((41, 2), (3, 4), 3, (30, 40))
        refusal = ValueError("synthetic post-capture pin refusal")
        calls = []

        def require_pin(current):
            self.assertEqual(current, pin)
            calls.append("verify")
            if calls == ["verify", "read", "verify"]:
                raise refusal

        def capture(current):
            self.assertEqual(current, pin)
            calls.append("read")
            yield event

        with self.assertRaises(ValueError) as error:
            qualify_scoped_capture(
                pin, ScopedTraceReceipt(13), read_events=capture, require_current_pin=require_pin
            )
        self.assertIs(error.exception, refusal)
        self.assertEqual(calls, ["verify", "read", "verify"])
