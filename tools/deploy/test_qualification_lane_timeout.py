"""Inert proof that an interrupted qualification lane unwinds its owned client.

No systemd, mount or real qualification runs: a Python parent owns a sleeping
stand-in client through the real owned-client scope. GNU timeout status is
checked separately from client cleanup.
"""
import os
from pathlib import Path
import re
import shutil
import signal
import subprocess
import sys
import tempfile
import textwrap
import time
import unittest
from unittest.mock import patch

HERE = Path(__file__).resolve().parent
LANE_TIMEOUT = re.compile(r'timeout --foreground --signal=(\w+) --kill-after=(\d+)s (\d+)s')

OWNER = textwrap.dedent('''
    import sys
    sys.path.insert(0, sys.argv[1])
    import supervised_failure
    with open(sys.argv[2], "w") as pidfile, open(sys.argv[3], "wb") as receipt:
        with supervised_failure._owned_supervisor_client(["sleep", "60"], receipt) as process:
            pidfile.write(f"{process.pid}\\n")
            pidfile.flush()
            process.wait()
''')


def alive(pid: int) -> bool:
    try:
        os.kill(pid, 0)
    except ProcessLookupError:
        return False
    # A zombie is gone for this purpose; only its parent's reap remains.
    stat = Path(f'/proc/{pid}/stat')
    try:
        state = stat.read_text().split(')')[-1].split()[0]
    except FileNotFoundError:
        return False
    return state != 'Z'


class QualificationLaneTimeoutTests(unittest.TestCase):
    def test_client_liveness_uses_one_stat_read(self):
        for record, expected in ((None, False), ("42 (fixture) Z ", False),
                                 ("42 (fixture) S ", True)):
            with self.subTest(record=record):
                with patch.object(os, "kill"), patch.object(Path, "read_text") as read:
                    if record is None:
                        read.side_effect = FileNotFoundError
                    else:
                        read.return_value = record
                    self.assertIs(alive(42), expected)
                    read.assert_called_once_with()

    def test_every_lane_times_out_with_an_interrupt_and_cleanup_headroom(self):
        script = (HERE / 'qualify_fixture_storage.sh').read_text()
        lanes = LANE_TIMEOUT.findall(script)
        self.assertEqual(len(lanes), 4)
        for signal_name, kill_after, duration in lanes:
            self.assertEqual(signal_name, 'INT')
            self.assertGreater(int(duration), 0, 'lane timeout must be enabled')
            # _stop_scoped_report_client waits 5s after terminate and 5s after kill.
            self.assertGreater(int(kill_after), 10)

    @unittest.skipUnless(sys.platform.startswith('linux') and shutil.which('timeout') and shutil.which('sleep'), 'GNU timeout on Linux')
    def test_gnu_timeout_reports_lane_failure(self):
        result = subprocess.run(
            ['timeout', '--foreground', '--signal=INT', '--kill-after=15s', '0.1s',
             'sleep', '60'], capture_output=True, text=True, timeout=20, check=False)
        self.assertEqual(result.returncode, 124, result.stderr)

    @unittest.skipUnless(sys.platform.startswith('linux') and shutil.which('sleep'), 'sleep on Linux')
    def test_interrupt_unwinds_the_owned_client_and_the_lane_still_fails(self):
        with tempfile.TemporaryDirectory() as root:
            pidfile, receipt = Path(root) / 'client.pid', Path(root) / 'receipt'
            owner = subprocess.Popen(
                [sys.executable, '-I', '-c', OWNER, str(HERE), str(pidfile), str(receipt)],
                stdout=subprocess.PIPE, stderr=subprocess.PIPE, text=True, start_new_session=True)
            completed = False
            try:
                deadline = time.monotonic() + 10
                while time.monotonic() < deadline and owner.poll() is None:
                    try:
                        marker = pidfile.read_text()
                    except FileNotFoundError:
                        marker = ''
                    if marker.endswith('\n'):
                        pid = int(marker)
                        break
                    time.sleep(0.02)
                else:
                    self.fail('fixture owner did not report a started client')
                self.assertTrue(alive(pid), 'fixture client exited before interruption')
                owner.send_signal(signal.SIGINT)
                _, stderr = owner.communicate(timeout=12)
                self.assertEqual(owner.returncode, -signal.SIGINT, stderr)
                self.assertFalse(alive(pid), 'the owned client outlived its interrupted lane')
                completed = True
            finally:
                if not completed:
                    # This group belongs only to our disposable fixture.
                    try:
                        os.killpg(owner.pid, signal.SIGKILL)
                    except ProcessLookupError:
                        pass
                    owner.communicate(timeout=5)


if __name__ == '__main__':
    unittest.main()
