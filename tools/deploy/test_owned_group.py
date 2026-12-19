"""Real-process checks for the owned process group."""
import os
import subprocess
import sys
import unittest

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


if __name__ == "__main__":
    unittest.main()
