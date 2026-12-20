"""Real-process checks for the owned process group."""
import signal
import subprocess
import sys
import unittest
from types import SimpleNamespace
from unittest.mock import mock_open, patch

import owned_group

# The leader starts a descendant in its own group, reports its PID, and exits.
LEAVES_DESCENDANT = (
    "import subprocess, sys; "
    "child = subprocess.Popen([sys.executable, '-c', 'import time; time.sleep(30)']); "
    "print(child.pid, flush=True)"
)


def alive(pid):
    try:
        with open(f"/proc/{pid}/stat", "rb") as stat:
            return stat.read().rsplit(b")", 1)[1].split()[0] != b"Z"
    except FileNotFoundError:
        return False


class OwnedGroupTests(unittest.TestCase):
    def launch(self, code):
        return subprocess.Popen([sys.executable, "-c", code], start_new_session=True,
                                stdout=subprocess.PIPE, text=True)

    def test_descendant_left_after_leader_exit_is_reported_and_stopped(self):
        process = self.launch(LEAVES_DESCENDANT)
        descendant = int(process.stdout.readline())
        code, left = owned_group.wait(process, timeout=10)
        process.stdout.close()
        self.assertEqual((code, left), (0, True))
        self.assertFalse(alive(descendant))
        self.assertFalse(owned_group.running_members(process.pid))

    def test_clean_exit_reports_no_members(self):
        process = self.launch("print(0, flush=True)")
        process.stdout.readline()
        self.assertEqual(owned_group.wait(process, timeout=10), (0, False))
        process.stdout.close()

    def test_interrupt_stops_the_whole_group_before_propagating(self):
        process = self.launch(LEAVES_DESCENDANT + "; import time; time.sleep(30)")
        descendant = int(process.stdout.readline())

        def interrupted():
            raise KeyboardInterrupt()

        with self.assertRaises(KeyboardInterrupt):
            owned_group.wait(process, timeout=10, cancelled=interrupted)
        process.stdout.close()
        self.assertIsNotNone(process.returncode)
        self.assertFalse(alive(descendant))

    def test_reaped_leader_is_never_signalled_again(self):
        process = SimpleNamespace(pid=41, returncode=0)
        with patch.object(owned_group.os, "killpg") as kill_group:
            self.assertEqual(owned_group.settle(process), 0)
        kill_group.assert_not_called()

    def test_deadline_settles_synthetic_descendant_before_raising(self):
        process = SimpleNamespace(pid=41, args=["synthetic"], returncode=None)
        descendants = {"worker"}

        def kill_group(pgid, sig):
            self.assertEqual((pgid, sig), (41, signal.SIGKILL))
            descendants.clear()

        def reap(pid, options):
            self.assertEqual((pid, options), (41, 0))
            self.assertFalse(descendants)
            return pid, 0

        with (patch.object(owned_group, "leader_exited", side_effect=[False, False, True]),
              patch.object(owned_group, "running_members", side_effect=lambda _: bool(descendants)),
              patch.object(owned_group.os, "killpg", side_effect=kill_group) as stop,
              patch.object(owned_group.os, "waitpid", side_effect=reap),
              patch.object(owned_group.time, "monotonic", side_effect=[0, 2, 3]),
              self.assertRaises(subprocess.TimeoutExpired)):
            owned_group.wait(process, timeout=1)

        stop.assert_called_once_with(41, signal.SIGKILL)
        self.assertEqual(process.returncode, 0)
        self.assertFalse(descendants)


class DeferredInterruptTests(unittest.TestCase):
    """Drive interrupt delivery without using real signals or processes."""

    def mock_signals(self, initial):
        def set_handler(_signum, handler):
            previous, self.handler = self.handler, handler
            return previous

        self.handler = initial
        their_signal = SimpleNamespace(SIGINT=signal.SIGINT,
                                       default_int_handler=signal.default_int_handler,
                                       getsignal=lambda _: self.handler, signal=set_handler)
        return patch.object(owned_group, "signal", their_signal)

    def test_waitable_child_refuses_nondefault_sigchld_before_launch(self):
        for disposition in (signal.SIG_DFL, signal.SIG_IGN, lambda *_: None, None):
            with self.subTest(disposition=disposition):
                fake = SimpleNamespace(SIGCHLD=signal.SIGCHLD, SIG_DFL=signal.SIG_DFL,
                                       getsignal=lambda _: disposition)
                with patch.object(owned_group, "signal", fake):
                    if disposition == signal.SIG_DFL:
                        owned_group.require_waitable_child()
                    else:
                        with self.assertRaisesRegex(owned_group.Unsettled, "waitable SIGCHLD"):
                            owned_group.require_waitable_child()

    def test_interrupt_during_launch_settles_the_group_then_raises(self):
        process = SimpleNamespace(pid=41)
        with (self.mock_signals(signal.default_int_handler),
              patch.object(owned_group, "settle", return_value=0) as settle):
            with self.assertRaises(KeyboardInterrupt):
                with owned_group.deferred_interrupt() as interrupt:
                    self.handler(signal.SIGINT, None)
                    owned_group.wait(process, cancelled=interrupt.pending)
            settle.assert_called_once_with(process, 1.0)
            self.assertIs(self.handler, signal.default_int_handler)

    def test_interrupt_during_settlement_is_raised_after_it(self):
        process = SimpleNamespace(pid=41)
        result = None

        def interrupted_settle(*_args):
            self.handler(signal.SIGINT, None)
            return 0

        with (self.mock_signals(signal.default_int_handler),
              patch.object(owned_group, "leader_exited", return_value=True),
              patch.object(owned_group, "running_members", return_value=True),
              patch.object(owned_group, "settle", side_effect=interrupted_settle) as settle):
            with self.assertRaises(KeyboardInterrupt):
                with owned_group.deferred_interrupt() as interrupt:
                    result = owned_group.wait(process, cancelled=interrupt.pending)
            self.assertEqual(result, (0, True))
            settle.assert_called_once_with(process, 1.0)
            self.assertIs(self.handler, signal.default_int_handler)

    def test_launch_error_without_interrupt_is_unchanged(self):
        with self.mock_signals(signal.default_int_handler):
            with self.assertRaises(FileNotFoundError):
                with owned_group.deferred_interrupt():
                    raise FileNotFoundError("synthetic launch refusal")
            self.assertIs(self.handler, signal.default_int_handler)

    def test_custom_handler_is_left_alone(self):
        def custom(signum, frame):
            pass

        for handler in (custom, signal.SIG_IGN):
            with self.subTest(handler=handler), self.mock_signals(handler):
                with owned_group.deferred_interrupt() as interrupt:
                    self.assertIs(self.handler, handler)
                    self.assertFalse(interrupt.pending())


class RunningMembersEvidenceTests(unittest.TestCase):
    """Only proven absence counts as an empty group."""

    def scan(self, stat_for):
        def fake_open(path, mode="r"):
            result = stat_for(path.split("/")[2])
            if isinstance(result, BaseException):
                raise result
            return mock_open(read_data=result)()
        with patch.object(owned_group.os, "listdir", return_value=["self", "41", "42"]), \
                patch("builtins.open", side_effect=fake_open):
            return owned_group.running_members(7)

    def test_vanished_entries_count_as_absent(self):
        for gone in (FileNotFoundError(), ProcessLookupError()):
            with self.subTest(gone=type(gone).__name__):
                self.assertFalse(self.scan(lambda pid: gone if pid == "41" else b"42 (x) S 1 8 8"))

    @staticmethod
    def zombie_stat(threads, pgid=b"7"):
        fields = [b"Z", b"1", pgid, *([b"0"] * 14), threads, b"0"]
        return b"41 (fixture name)) " + b" ".join(fields)

    def test_running_and_zombie_members(self):
        self.assertTrue(self.scan(lambda pid: b"41 (a b) S 1 7 7" if pid == "41" else b"42 (x) S 1 8 8"))
        self.assertFalse(self.scan(lambda pid: self.zombie_stat(b"1") if pid == "41" else b"42 (x) S 1 8 8"))

    def test_zombie_with_additional_threads_is_not_empty(self):
        self.assertTrue(self.scan(
            lambda pid: self.zombie_stat(b"2") if pid == "41" else b"42 (x) S 1 8 8"))
        self.assertFalse(self.scan(
            lambda pid: self.zombie_stat(b"2", pgid=b"8") if pid == "41" else b"42 (x) S 1 8 8"))

    def test_uncertain_zombie_thread_count_does_not_prove_an_empty_group(self):
        for raw in (b"41 (a) Z 1 7 7", self.zombie_stat(b"unknown"), self.zombie_stat(b"0")):
            with (self.subTest(raw=raw),
                  self.assertRaisesRegex(owned_group.Unsettled, "thread count uncertain")):
                self.scan(lambda pid: raw if pid == "41" else b"42 (x) S 1 8 8")

    def test_unreadable_entry_is_uncertain(self):
        for error in (PermissionError(), OSError(5, "I/O error")):
            with self.subTest(error=type(error).__name__), self.assertRaises(owned_group.Unsettled):
                self.scan(lambda pid: error if pid == "41" else b"42 (x) S 1 8 8")

    def test_malformed_entry_is_uncertain(self):
        for raw in (b"", b"41 no parenthesis S 1 7 7", b"41 (a) S", b"41 (a) S 1 seven 7"):
            with self.subTest(raw=raw), self.assertRaises(owned_group.Unsettled):
                self.scan(lambda pid: raw if pid == "41" else b"42 (x) S 1 8 8")

    def test_unreadable_table_is_uncertain(self):
        with patch.object(owned_group.os, "listdir", side_effect=PermissionError()), \
                self.assertRaises(owned_group.Unsettled):
            owned_group.running_members(7)


if __name__ == "__main__":
    unittest.main()
