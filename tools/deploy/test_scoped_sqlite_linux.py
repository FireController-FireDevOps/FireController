import errno
import signal
import unittest
from unittest.mock import patch

from scoped_sqlite_linux import LinuxFixtureTraceOS, ScopeRefused, observe_capacity_stop


class FakeOS:
    def __init__(self, *events, stops=()):
        self.events = iter(events)
        self.stops = iter(stops)
        self.delivered = []

    def resume(self, deliver=0):
        self.delivered.append(deliver)

    def wait_stop(self, _deadline):
        return next(self.stops, (signal.SIGTRAP | 0x80, 0))

    def info(self):
        return next(self.events)


class LinuxFixtureObserverTest(unittest.TestCase):
    def setUp(self):
        clock = self.enterContext(patch("scoped_sqlite_linux.time"))
        clock.monotonic.return_value = 1
        clock.monotonic_ns.return_value = 1_000_000_000

    def test_wait_stop_observes_cancel_while_polling(self):
        ops = LinuxFixtureTraceOS.__new__(LinuxFixtureTraceOS)
        ops.tid, ops.stopped = 42, None
        with (patch("scoped_sqlite_linux.os.waitpid", return_value=(0, 0)) as waitpid,
              patch("scoped_sqlite_linux.time.sleep"),
              patch("scoped_sqlite_linux.time.monotonic", return_value=1)):
            check = unittest.mock.Mock(side_effect=[None, ScopeRefused("cancelled")])
            with self.assertRaisesRegex(ScopeRefused, "cancelled"):
                ops.wait_stop(2, check_cancelled=check)
        self.assertEqual(waitpid.call_count, 1)
        self.assertIsNone(ops.stopped)

    def test_wait_stop_keeps_consumed_stop_for_cleanup_on_cancel(self):
        ops = LinuxFixtureTraceOS.__new__(LinuxFixtureTraceOS)
        ops.tid, ops.stopped = 42, None
        status = ((signal.SIGTRAP | 0x80) << 8) | 0x7f
        with (patch("scoped_sqlite_linux.os.waitpid", return_value=(42, status)),
              patch("scoped_sqlite_linux.time.monotonic", return_value=1)):
            check = unittest.mock.Mock(side_effect=[None, ScopeRefused("cancelled")])
            with self.assertRaisesRegex(ScopeRefused, "cancelled"):
                ops.wait_stop(2, check_cancelled=check)
        self.assertEqual(ops.stopped, (signal.SIGTRAP | 0x80, 0))

    def test_consumed_stop_must_be_in_time_to_qualify(self):
        status = (128 << 16) | (signal.SIGTRAP << 8) | 0x7f
        for observed in (1.99, 2.0, 2.01):
            with self.subTest(observed=observed):
                ops = LinuxFixtureTraceOS.__new__(LinuxFixtureTraceOS)
                ops.tid, ops.stopped = 42, None
                with (patch("scoped_sqlite_linux.os.waitpid", return_value=(42, status)) as waitpid,
                      patch("scoped_sqlite_linux.time.monotonic", side_effect=[1, observed]),
                      patch.object(ops, "_ptrace") as ptrace):
                    if observed < 2:
                        ops.require_interrupt_stop(2)
                    else:
                        with self.assertRaisesRegex(ScopeRefused, "deadline expired"):
                            ops.require_interrupt_stop(2)
                    waitpid.assert_called_once()
                    ptrace.assert_not_called()
                    self.assertEqual(ops.stopped, (signal.SIGTRAP, 128))
                    ops.detach_after_refusal(2)
                    ptrace.assert_called_once_with(17, data=0)

    def test_refusal_can_detach_from_late_stop_consumed_during_cleanup(self):
        ops = LinuxFixtureTraceOS.__new__(LinuxFixtureTraceOS)
        ops.tid, ops.stopped = 42, None
        status = (128 << 16) | (signal.SIGTRAP << 8) | 0x7f
        with (patch("scoped_sqlite_linux.os.waitpid", return_value=(42, status)) as waitpid,
              patch("scoped_sqlite_linux.time.monotonic", side_effect=[1, 2]),
              patch.object(ops, "_ptrace") as ptrace):
            ops.detach_after_refusal(2)
        waitpid.assert_called_once()
        self.assertEqual(ptrace.call_args_list, [
            unittest.mock.call(0x4207), unittest.mock.call(17, data=0),
        ])

    def test_initial_interrupt_stop_propagates_cancel_before_and_after_wait(self):
        for reported_stop in (False, True):
            with self.subTest(reported_stop=reported_stop):
                ops = LinuxFixtureTraceOS.__new__(LinuxFixtureTraceOS)
                ops.tid, ops.stopped = 42, None
                status = (128 << 16) | (signal.SIGTRAP << 8) | 0x7f
                result = (42, status) if reported_stop else (0, 0)
                with (patch("scoped_sqlite_linux.os.waitpid", return_value=result) as waitpid,
                      patch("scoped_sqlite_linux.time.sleep"),
                      patch("scoped_sqlite_linux.time.monotonic", return_value=1),
                      patch.object(ops, "_ptrace") as ptrace):
                    check = unittest.mock.Mock(side_effect=[None, ScopeRefused("cancelled")])
                    with self.assertRaisesRegex(ScopeRefused, "cancelled"):
                        ops.require_interrupt_stop(2, check_cancelled=check)
                    waitpid.assert_called_once()
                    ptrace.assert_not_called()
                    self.assertEqual(ops.stopped, (signal.SIGTRAP, 128) if reported_stop else None)

    def test_only_exact_paired_kernel_write_is_emitted(self):
        fds = []
        def pin(fd):
            fds.append(fd)
            return 3, 4
        opts = dict(tid=42, birth=7, check_identity=lambda: None,
                    pin_descriptor=pin, deadline=4)
        fake = FakeOS(("entry", 285, 8), ("exit", -errno.ENOSPC, 1),
                      ("entry", 18, 9), ("exit", -errno.ENOSPC, 1))
        event = observe_capacity_stop(fake, **opts)
        self.assertEqual((event.pid, event.process_start, event.descriptor_inode,
                          event.syscall, event.error), (42, 7, 4, "pwrite64", errno.ENOSPC))
        self.assertEqual(fds, [9])
        with self.assertRaisesRegex(ScopeRefused, "unpaired"):
            observe_capacity_stop(FakeOS(("exit", -errno.ENOSPC, 1)), **opts)


    def test_deadline_covers_final_descriptor_and_identity_validation(self):
        clock_ns = 3_999_999_999

        def pin(_fd):
            return 3, 4

        checks = 0
        def check_identity():
            nonlocal checks, clock_ns
            checks += 1
            if checks == 5:
                clock_ns = 4_000_000_000

        fake = FakeOS(("entry", 18, 9), ("exit", -errno.ENOSPC, 1))
        with (patch("scoped_sqlite_linux.time.monotonic", side_effect=lambda: clock_ns / 1e9),
              patch("scoped_sqlite_linux.time.monotonic_ns", side_effect=lambda: clock_ns)):
            with self.assertRaisesRegex(ScopeRefused, "observation budget exhausted"):
                observe_capacity_stop(
                    fake, tid=42, birth=7, check_identity=check_identity,
                    pin_descriptor=pin, deadline=4,
                )
        self.assertEqual(checks, 5)

    def test_preemption_delivery_is_preserved_without_using_it_as_evidence(self):
        syscall_stop = (signal.SIGTRAP | 0x80, 0)
        checks = []
        pinned = []
        opts = dict(tid=42, birth=7, check_identity=lambda: checks.append(True),
                    pin_descriptor=lambda fd: (pinned.append(fd) or 3, 4),
                    deadline=4)
        fake = FakeOS(("entry", 18, 9), ("exit", -errno.ENOSPC, 1),
                      stops=((signal.SIGURG, 0), syscall_stop, syscall_stop))
        event = observe_capacity_stop(fake, **opts)
        self.assertEqual((event.error, pinned, fake.delivered), (errno.ENOSPC, [9], [0, signal.SIGURG, 0]))
        self.assertEqual(len(checks), 6)
        for stops in (((signal.SIGSTOP, 0),), ((signal.SIGURG, 128),),
                      (syscall_stop, (signal.SIGURG, 0))):
            fake = FakeOS(("entry", 18, 9), stops=stops)
            with self.assertRaisesRegex(ScopeRefused, r"unexpected signal.*signal=\d+, event=\d+"):
                observe_capacity_stop(fake, **opts)
            self.assertNotIn(signal.SIGURG, fake.delivered)
        fake = FakeOS(stops=((signal.SIGURG, 0),))
        with self.assertRaisesRegex(ScopeRefused, "budget exhausted"):
            observe_capacity_stop(fake, max_stops=1, **opts)
        self.assertEqual(pinned, [9])

    def test_refusal_cleanup_detaches_only_from_owned_stop(self):
        from scoped_sqlite_linux import LinuxFixtureTraceOS

        class FakeTrace(LinuxFixtureTraceOS):
            def __init__(self, observed, upcoming=None):
                self.stopped = observed
                self.upcoming = upcoming
                self.calls = []

            def _ptrace(self, code, addr=0, data=0):
                self.calls.append((code, addr, data))

            def wait_stop(self, deadline, *, check_cancelled=None):
                self.calls.append(("wait", deadline))
                self.stopped = self.upcoming
                return self.stopped

        stopped = FakeTrace((signal.SIGURG, 0))
        stopped.detach_after_refusal(123)
        self.assertEqual(stopped.calls, [(17, 0, signal.SIGURG)])
        running = FakeTrace(None, (signal.SIGTRAP, 128))
        running.detach_after_refusal(123)
        self.assertEqual(running.calls, [(0x4207, 0, 0), ("wait", 123), (17, 0, 0)])
        for stop, delivered in (((signal.SIGTRAP | 0x80, 0), 0),
                                ((signal.SIGURG, 0), signal.SIGURG)):
            with self.subTest(stop=stop):
                recovering = FakeTrace(None, stop)
                recovering.detach_after_refusal(123)
                self.assertEqual(recovering.calls, [
                    (0x4207, 0, 0), ("wait", 123), (17, 0, delivered),
                ])
        for observed in (None, (signal.SIGTERM, 0)):
            recovering = FakeTrace(observed, (signal.SIGTERM, 0))
            recovering.detach_after_refusal(123)
            expected = [(17, 0, signal.SIGTERM)]
            if observed is None:
                expected[:0] = [(0x4207, 0, 0), ("wait", 123)]
            self.assertEqual(recovering.calls, expected)

        deadline = 4
        preempted = FakeTrace(None)
        stops = iter(((signal.SIGURG, 0), (signal.SIGTRAP, 128)))

        def next_stop(limit, *, check_cancelled=None):
            preempted.calls.append(("wait", limit))
            preempted.stopped = next(stops)
            return preempted.stopped

        preempted.wait_stop = next_stop
        preempted.require_interrupt_stop(deadline, lambda: preempted.calls.append(("identity",)))
        self.assertEqual(preempted.calls, [
            ("wait", deadline), ("identity",), (7, 0, signal.SIGURG),
            (0x4207, 0, 0), ("wait", deadline),
        ])
        self.assertEqual(preempted.stopped, (signal.SIGTRAP, 128))
        expired = FakeTrace(None, (signal.SIGURG, 0))
        with self.assertRaisesRegex(ScopeRefused, "deadline expired"):
            expired.require_interrupt_stop(0)
        self.assertEqual(len(expired.calls), 1)  # wait only, no resume or arming

        with self.assertRaisesRegex(ScopeRefused, "interrupt stop"):
            FakeTrace(None, (signal.SIGTRAP | 0x80, 0)).require_interrupt_stop(123)
        wrong_stop = FakeTrace(None, (signal.SIGTRAP, 0))
        with self.assertRaisesRegex(ScopeRefused, "interrupt stop"):
            wrong_stop.detach_after_refusal(123)
        self.assertEqual(wrong_stop.calls, [(0x4207, 0, 0), ("wait", 123)])
        with self.assertRaisesRegex(ScopeRefused, "observed stop"):
            FakeTrace(None).detach()


    def test_successful_writes_cannot_qualify_and_refusal_reports_only_counts(self):
        fake = FakeOS(("entry", 18, 99), ("exit", 4096, 0))
        with self.assertRaisesRegex(ScopeRefused, r"budget exhausted .*stops=2, paired writes=1, SIGURG=0"):
            observe_capacity_stop(
                fake, tid=42, birth=7, check_identity=lambda: None,
                pin_descriptor=lambda fd: self.fail("Successful write cannot prove exhaustion"),
                deadline=4, max_stops=2,
            )
