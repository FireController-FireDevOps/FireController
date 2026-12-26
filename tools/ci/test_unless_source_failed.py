import importlib.util
import sys
import time
import unittest
from pathlib import Path

spec = importlib.util.spec_from_file_location('unless_source_failed', Path(__file__).with_name('unless-source-failed.py'))
wrapper = importlib.util.module_from_spec(spec)
spec.loader.exec_module(wrapper)

ENV = {'GH_TOKEN': 't', 'GITHUB_REPOSITORY': 'o/r', 'GITHUB_RUN_ID': '1', 'GITHUB_EVENT_NAME': 'push', 'GITHUB_REF': 'refs/heads/develop'}
SLEEP = [sys.executable, '-c', 'import time; time.sleep(30)']
FAILED = [{'name': 'Source and browser checks', 'conclusion': 'failure'}]


class UnlessSourceFailedTests(unittest.TestCase):
    def test_stops_the_step_once_source_checks_fail(self):
        started = time.monotonic()
        self.assertEqual(wrapper.run(SLEEP, ENV, read=lambda env: FAILED, poll=0.1), 1)
        self.assertLess(time.monotonic() - started, 10)

    def test_keeps_the_command_result_otherwise(self):
        pending = [{'name': 'Source and browser checks', 'conclusion': None}, {'name': 'other', 'conclusion': 'failure'}]
        command = [sys.executable, '-c', 'import time, sys; time.sleep(0.5); sys.exit(3)']
        self.assertEqual(wrapper.run(command, ENV, read=lambda env: pending, poll=0.1), 3)

    def test_provider_errors_never_stop_the_command(self):
        def broken(env):
            raise OSError('unavailable')
        command = [sys.executable, '-c', 'import time; time.sleep(0.5)']
        self.assertEqual(wrapper.run(command, ENV, read=broken, poll=0.1), 0)

    def test_main_pushes_and_missing_identity_are_not_watched(self):
        self.assertTrue(wrapper.watching(ENV))
        self.assertFalse(wrapper.watching({**ENV, 'GITHUB_REF': 'refs/heads/main'}))
        self.assertTrue(wrapper.watching({**ENV, 'GITHUB_EVENT_NAME': 'pull_request', 'GITHUB_REF': 'refs/heads/main'}))
        self.assertFalse(wrapper.watching({k: v for k, v in ENV.items() if k != 'GH_TOKEN'}))
        command = [sys.executable, '-c', 'pass']
        self.assertEqual(wrapper.run(command, {**ENV, 'GITHUB_REF': 'refs/heads/main'}, read=lambda env: FAILED, poll=0.1), 0)


if __name__ == '__main__':
    unittest.main()
