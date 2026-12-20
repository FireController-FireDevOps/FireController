from contextlib import contextmanager
from dataclasses import replace
from pathlib import Path
from types import SimpleNamespace
import errno
import json
import time
from unittest.mock import patch
import unittest

from artifact_test_fixtures import temporary_directory
from scoped_sqlite_observer import observe_disposable_fixture
from scoped_sqlite_trace import ScopedTracePin, ScopedTraceReceipt, WriteObservation


class ObserverTest(unittest.TestCase):
    def test_exact_armed_thread_and_inode_only(self):
        expected = WriteObservation(42, 7, 35, 3, 4, "pwrite64", -1, errno.ENOSPC)
        for event, accepted, arm in [
            (expected, True, True),
            (replace(expected, pid=43), False, True),
            (replace(expected, descriptor_inode=5), False, True),
            (None, False, True),
            (expected, False, False),
        ]:
            with self.subTest(event=event, arm=arm), temporary_directory() as temp:
                output = Path(temp)
                (output / "trace-ready").write_text(json.dumps(dict(pid=41, tid=42, nonce="a" * 32, deadline_ns=time.monotonic_ns() + 5*10**9)))
                (output / "trace-ready").chmod(0o600)
                ack = output / "trace-armed"
                scope = SimpleNamespace(thread_birth=7, mount_device=3)

                @contextmanager
                def arm_fixture(ready, pinned):
                    self.assertEqual((ready.pid, ready.tid, pinned), (41, 42, scope))
                    self.assertFalse(ack.exists())
                    yield SimpleNamespace(
                        is_armed=lambda ready, pinned: arm,
                        events=lambda pin: [] if event is None else [event],
                        verify_pin=lambda pin: None,
                    )

                def receive(session):
                    self.assertEqual(ack.read_text(), "a" * 32 + "\n")
                    return ScopedTraceReceipt(13), ScopedTracePin((42, 7), (3, 4), 3, (30, 40))

                options = dict(
                    backend=SimpleNamespace(arm=arm_fixture),
                    require_scope=lambda path, ready: scope,
                    read_receipt=receive,
                )
                if accepted:
                    self.assertEqual(observe_disposable_fixture(output, **options), errno.ENOSPC)
                else:
                    with self.assertRaises(ValueError):
                        observe_disposable_fixture(output, **options)
                self.assertEqual(ack.exists(), arm)

    def test_scope_or_deadline_change_after_arm_never_publishes_ack(self):
        for drift, pattern in [
            ("scope", "identity changed"),
            ("deadline", "readiness deadline"),
        ]:
            with self.subTest(drift=drift), temporary_directory() as temp:
                output = Path(temp)
                ready = output / "trace-ready"
                ready.write_text(json.dumps(dict(pid=41, tid=42, nonce="a" * 32, deadline_ns=20)))
                ready.chmod(0o600)
                clock, scope = 10, object()

                @contextmanager
                def arm_fixture(ready, pinned):
                    def report_armed(*_args):
                        nonlocal scope, clock
                        if drift == "scope":
                            scope = object()
                        else:
                            clock = 20
                        return True
                    yield SimpleNamespace(is_armed=report_armed)

                with patch("scoped_sqlite_observer.time.monotonic_ns", side_effect=lambda: clock):
                    with self.assertRaisesRegex(ValueError, pattern):
                        observe_disposable_fixture(
                            output, backend=SimpleNamespace(arm=arm_fixture),
                            require_scope=lambda *_args: scope,
                            read_receipt=lambda *_args: self.fail("refusal read a receipt"),
                        )
                self.assertFalse((output / "trace-armed").exists())
