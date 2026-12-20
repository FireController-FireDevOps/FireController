"""Use synthetic child events only; never launch or instrument a process."""
from pathlib import Path
from types import SimpleNamespace
import unittest
from unittest.mock import patch

import owned_group
from scoped_sqlite_foreground import _recover_refused_detach, foreground_trace_hook
from scoped_sqlite_linux import LinuxFixtureTraceOS, ScopeRefused


class OwnedObserverTerminalTest(unittest.TestCase):
    def exercise_refusal(self, terminal_available):
        events = []
        leader = SimpleNamespace(pid=1312, returncode=None, args=[])
        observer = LinuxFixtureTraceOS.__new__(LinuxFixtureTraceOS)
        observer.tid, observer.stopped, observer.terminal_observed = 1313, None, False
        refused = ScopeRefused("original observation refusal")
        observer.detach_after_refusal = unittest.mock.Mock(side_effect=ScopeRefused("detach refused"))

        def observe(*_):
            _recover_refused_detach(observer, refused, lambda: None)
            raise refused

        def wait_event(pid, _flags):
            events.append(("wait", pid))
            if pid == observer.tid and not terminal_available:
                raise ChildProcessError("synthetic unavailable status")
            return pid, 0

        op = SimpleNamespace(wait_foreground=lambda p, timeout, cancelled, **kw:
                             owned_group.wait(p, timeout, cancelled, **kw)[0])
        with (patch("owned_group.leader_exited", return_value=True),
              patch("owned_group.running_members", return_value=False),
              patch("owned_group.os.killpg", side_effect=lambda pid, _sig: events.append(("stop", pid))),
              patch("owned_group.os.waitpid", side_effect=wait_event),
              patch("scoped_sqlite_foreground.os.getpgid", return_value=leader.pid),
              patch("scoped_sqlite_foreground.os.pidfd_open", return_value=99),
              patch("scoped_sqlite_foreground.os.close"),
              foreground_trace_hook(op, private_work=Path("/tmp").resolve(), observe=observe)):
            expected = owned_group.Cancelled if terminal_available else owned_group.Unsettled
            with self.assertRaises(expected):
                op.wait_foreground(leader, 4, lambda: False)

        self.assertEqual(events[:2], [("stop", leader.pid), ("wait", observer.tid)])
        if terminal_available:
            self.assertEqual(events[2:], [("wait", leader.pid)])
            self.assertEqual(leader.returncode, 0)
        else:
            self.assertEqual(events[2:], [])
            self.assertIsNone(leader.returncode)
        self.assertEqual(observer.terminal_observed, terminal_available)

    def test_original_refusal_settles_traced_thread_before_leader(self):
        self.exercise_refusal(terminal_available=True)

    def test_missing_thread_terminal_status_does_not_claim_leader_reaped(self):
        self.exercise_refusal(terminal_available=False)

    def test_already_reaped_leader_does_not_signal_or_confirm_new_owner(self):
        leader = SimpleNamespace(pid=1312, returncode=0)
        settle_observer = unittest.mock.Mock()
        with patch("owned_group.os.killpg") as signal_group:
            with self.assertRaises(owned_group.Unsettled):
                owned_group.settle(leader, settle_observer=settle_observer)
        signal_group.assert_not_called()
        settle_observer.assert_not_called()

    def test_unconfirmed_identity_does_not_register_a_terminal_wait(self):
        def wrong_identity():
            raise ScopeRefused("identity changed")

        refused = ScopeRefused("observation refused")
        observer = LinuxFixtureTraceOS.__new__(LinuxFixtureTraceOS)
        observer.terminal_observed = False
        with patch.object(observer, "detach_after_refusal") as detach:
            _recover_refused_detach(observer, refused, wrong_identity)
        detach.assert_not_called()
        self.assertFalse(hasattr(refused, "settle_owned_observer"))
