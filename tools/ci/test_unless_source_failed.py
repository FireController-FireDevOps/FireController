import importlib.util
import io
import json
import sys
import time
import unittest
from pathlib import Path
from unittest.mock import patch

spec = importlib.util.spec_from_file_location('unless_source_failed', Path(__file__).with_name('unless-source-failed.py'))
wrapper = importlib.util.module_from_spec(spec)
spec.loader.exec_module(wrapper)

ENV = {'GH_TOKEN': 't', 'GITHUB_REPOSITORY': 'o/r', 'GITHUB_RUN_ID': '1', 'GITHUB_RUN_ATTEMPT': '2', 'GITHUB_EVENT_NAME': 'push', 'GITHUB_REF': 'refs/heads/develop'}
SLEEP = [sys.executable, '-c', 'import time; time.sleep(30)']
FAILED = [{'id': 23, 'run_id': 1, 'run_attempt': 2, 'name': 'Source and browser checks', 'status': 'completed', 'conclusion': 'failure'}]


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

    def test_read_token_stays_in_wrapper_not_child(self):
        command = [sys.executable, '-c',
                   'import os; assert "GH_TOKEN" not in os.environ; assert os.environ["CUSTOM_TEST_ENV"] == "kept"']
        env = {**ENV, 'CUSTOM_TEST_ENV': 'kept'}
        self.assertEqual(wrapper.run(command, env, read=lambda env: [], poll=0.1), 0)
        self.assertEqual(env['GH_TOKEN'], 't')

    def test_only_exact_completed_source_failure_can_stop_work(self):
        self.assertTrue(wrapper.source_failed(FAILED, ENV))
        for update in ({'run_id': 9}, {'run_attempt': 1}, {'status': 'in_progress'}, {'conclusion': 'cancelled'}):
            self.assertFalse(wrapper.source_failed([dict(FAILED[0], **update)], ENV))
        self.assertFalse(wrapper.source_failed(FAILED * 2, ENV))

    def test_numbered_job_inventory_is_bound_to_run_and_attempt(self):
        good = {'total_count': 1, 'jobs': FAILED}
        with patch.object(wrapper.urllib.request, 'urlopen', return_value=io.BytesIO(json.dumps(good).encode())) as read:
            self.assertEqual(wrapper.read_jobs(ENV), FAILED)
            request = read.call_args.args[0]
            self.assertIn('/actions/runs/1/attempts/2/jobs?', request.full_url)
            self.assertEqual(request.get_header('Authorization'), 'Bearer t')
        for bad in ({'total_count': 2, 'jobs': FAILED},
                    {'total_count': 2, 'jobs': FAILED * 2},
                    {'total_count': 1, 'jobs': [dict(FAILED[0], run_id=9)]},
                    {'total_count': 1, 'jobs': [dict(FAILED[0], run_attempt=1)]}):
            with patch.object(wrapper.urllib.request, 'urlopen', return_value=io.BytesIO(json.dumps(bad).encode())):
                with self.assertRaises(ValueError):
                    wrapper.read_jobs(ENV)

    def test_main_pushes_and_missing_identity_are_not_watched(self):
        self.assertTrue(wrapper.watching(ENV))
        self.assertFalse(wrapper.watching({**ENV, 'GITHUB_REF': 'refs/heads/main'}))
        self.assertTrue(wrapper.watching({**ENV, 'GITHUB_EVENT_NAME': 'pull_request', 'GITHUB_REF': 'refs/heads/main'}))
        for missing in ('GH_TOKEN', 'GITHUB_RUN_ID', 'GITHUB_RUN_ATTEMPT'):
            self.assertFalse(wrapper.watching({k: v for k, v in ENV.items() if k != missing}))
        command = [sys.executable, '-c', 'pass']
        self.assertEqual(wrapper.run(command, {**ENV, 'GITHUB_REF': 'refs/heads/main'}, read=lambda env: FAILED, poll=0.1), 0)


if __name__ == '__main__':
    unittest.main()
