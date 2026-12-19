"""Real-process checks for the owned process group."""
import os
import signal
import subprocess
import sys
import unittest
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
        process = self.launch("print(0, flush=True)")
        process.stdout.readline()
        process.wait()
        process.stdout.close()
        self.assertEqual(owned_group.settle(process), 0)


class DeferredInterruptTests(unittest.TestCase):
    """Ctrl-C during launch or settlement is raised only after the group settles."""

    def launch(self, code):
        return subprocess.Popen([sys.executable, "-c", code], start_new_session=True,
                                stdout=subprocess.PIPE, text=True)

    def test_interrupt_during_launch_settles_the_group_then_raises(self):
        seen = {}
        with self.assertRaises(KeyboardInterrupt):
            with owned_group.deferred_interrupt() as interrupt:
                os.kill(os.getpid(), signal.SIGINT)  # as if during Popen
                process = self.launch(LEAVES_DESCENDANT + "; import time; time.sleep(30)")
                seen["descendant"] = int(process.stdout.readline())
                seen["process"] = process
                owned_group.wait(process, timeout=10, cancelled=interrupt.pending)
        seen["process"].stdout.close()
        self.assertIsNotNone(seen["process"].returncode)
        self.assertFalse(alive(seen["descendant"]))
        self.assertIs(signal.getsignal(signal.SIGINT), signal.default_int_handler)

    def test_interrupt_during_settlement_is_raised_after_it(self):
        process = self.launch(LEAVES_DESCENDANT)
        descendant = int(process.stdout.readline())
        real_settle = owned_group.settle

        def interrupted_settle(*args):
            os.kill(os.getpid(), signal.SIGINT)
            return real_settle(*args)

        with self.assertRaises(KeyboardInterrupt), \
                patch.object(owned_group, "settle", interrupted_settle):
            with owned_group.deferred_interrupt() as interrupt:
                self.assertEqual(owned_group.wait(process, timeout=10,
                                                  cancelled=interrupt.pending), (0, True))
        process.stdout.close()
        self.assertFalse(alive(descendant))
        self.assertIs(signal.getsignal(signal.SIGINT), signal.default_int_handler)

    def test_launch_error_without_interrupt_is_unchanged(self):
        with self.assertRaises(FileNotFoundError):
            with owned_group.deferred_interrupt():
                subprocess.Popen(["/nonexistent/launch"], start_new_session=True)
        self.assertIs(signal.getsignal(signal.SIGINT), signal.default_int_handler)

    def test_custom_handler_is_left_alone(self):
        def custom(signum, frame):
            pass

        previous = signal.signal(signal.SIGINT, custom)
        try:
            with owned_group.deferred_interrupt() as interrupt:
                self.assertIs(signal.getsignal(signal.SIGINT), custom)
                self.assertFalse(interrupt.pending())
        finally:
            signal.signal(signal.SIGINT, previous)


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

    def test_running_and_zombie_members(self):
        self.assertTrue(self.scan(lambda pid: b"41 (a b) S 1 7 7" if pid == "41" else b"42 (x) S 1 8 8"))
        self.assertFalse(self.scan(lambda pid: b"41 (a) Z 1 7 7" if pid == "41" else b"42 (x) S 1 8 8"))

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
