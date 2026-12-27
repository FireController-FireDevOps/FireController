import contextlib
import errno
import importlib.util
import io
import json
import os
import select
import subprocess
import sys
import time
import tempfile
import signal
import unittest
from pathlib import Path
from unittest.mock import patch

spec = importlib.util.spec_from_file_location('unless_source_failed', Path(__file__).with_name('unless-source-failed.py'))
wrapper = importlib.util.module_from_spec(spec)
spec.loader.exec_module(wrapper)

ENV = {'GH_TOKEN': 't', 'GITHUB_REPOSITORY': 'o/r', 'GITHUB_RUN_ID': '1', 'GITHUB_RUN_ATTEMPT': '2', 'GITHUB_EVENT_NAME': 'push', 'GITHUB_REF': 'refs/heads/develop'}
SLEEP = [sys.executable, '-c', 'import time; time.sleep(30)']
FAILED = [{'id': 23, 'run_id': 1, 'run_attempt': 2, 'name': 'Source and browser checks', 'status': 'completed', 'conclusion': 'failure'}]


# The descendant opens the named pipe before reporting readiness and keeps
# that write end until its process exits. Unlike heartbeat silence, observing
# EOF proves the descendant is no longer holding the pipe. The stop marker is
# independent of the wrapper's signal handling and prevents an orphaned fixture
# even when an assertion fails or the wrapper does not stop the group.
DESCENDANT = (
    "import os,signal,time,sys; from pathlib import Path; "
    "signal.signal(signal.SIGTERM, signal.SIG_IGN); "
    "p=Path(sys.argv[1]); alive=os.open(str(p)+'.alive', os.O_WRONLY|os.O_NONBLOCK); "
    "f=open(p, 'a', buffering=1); "
    "exec('while p.parent.exists() and not Path(str(p)+\".stop\").exists():\\n f.write(\"tick\\\\n\"); time.sleep(0.02)')"
)


@contextlib.contextmanager
def descendant_probe(heartbeat):
    pipe = str(heartbeat) + '.alive'
    os.mkfifo(pipe, 0o600)
    fd = os.open(pipe, os.O_RDONLY | os.O_NONBLOCK)

    def exited(timeout):
        ready, _, _ = select.select([fd], [], [], timeout)
        if not ready:
            return False
        try:
            return os.read(fd, 1) == b''
        except BlockingIOError:
            return False

    try:
        yield exited
    finally:
        Path(str(heartbeat) + '.stop').touch()
        # Cleanup is independent of the assertion. The descendant also exits
        # if its temporary directory disappears while starting or running.
        if heartbeat.exists():
            exited(3)
        os.close(fd)


class UnlessSourceFailedTests(unittest.TestCase):
    def test_stops_the_step_once_source_checks_fail(self):
        started = time.monotonic()
        with patch.object(wrapper, "STOP_GRACE_SECONDS", 0.1):
            self.assertEqual(wrapper.run(SLEEP, ENV, read=lambda env: FAILED, poll=0.1), 1)
        self.assertLess(time.monotonic() - started, 10)

    def test_descendant_probe_rejects_a_live_silent_writer_and_cleans_up(self):
        with tempfile.TemporaryDirectory() as temp:
            heartbeat = Path(temp) / "heartbeat"
            child = None
            try:
                with descendant_probe(heartbeat) as descendant_exited:
                    # Keep the descriptor open without a heartbeat, modelling
                    # a paused or quiet descendant.
                    script = (
                        "import os,sys,time; from pathlib import Path; "
                        "p=Path(sys.argv[1]); alive=os.open(str(p)+'.alive', os.O_WRONLY|os.O_NONBLOCK); "
                        "p.touch(); "
                        "exec('while p.parent.exists() and not Path(str(p)+\".stop\").exists():\\n time.sleep(0.02)')"
                    )
                    child = subprocess.Popen([sys.executable, '-c', script, str(heartbeat)])
                    deadline = time.monotonic() + 3
                    while not heartbeat.exists() and time.monotonic() < deadline:
                        time.sleep(0.02)
                    self.assertTrue(heartbeat.exists())
                    self.assertFalse(descendant_exited(0.1))
            finally:
                if child is not None:
                    try:
                        self.assertEqual(child.wait(timeout=3), 0)
                    except subprocess.TimeoutExpired:
                        child.kill()
                        child.wait(timeout=3)
                        raise

    def test_termination_kills_descendant_even_if_group_leader_exits_on_term(self):
        with tempfile.TemporaryDirectory() as temp, \
             descendant_probe(Path(temp) / "heartbeat") as descendant_exited:
            heartbeat = Path(temp) / "heartbeat"
            child = DESCENDANT
            leader = (
                "import subprocess,sys,time; "
                "subprocess.Popen([sys.executable,'-c',sys.argv[1],sys.argv[2]]); "
                "time.sleep(30)"
            )
            def read(_):
                return FAILED if heartbeat.exists() and heartbeat.stat().st_size else []
            with patch.object(wrapper, "STOP_GRACE_SECONDS", 0.15):
                self.assertEqual(wrapper.run([sys.executable, "-c", leader, child, str(heartbeat)],
                                             ENV, read=read, poll=0.05), 1)
            self.assertTrue(heartbeat.exists())
            self.assertTrue(descendant_exited(0), "descendant still holds its pipe")

    def test_sigterm_stops_owned_group_even_without_watching_or_during_provider_read(self):
        for watched in (False, True):
            with self.subTest(watched=watched), tempfile.TemporaryDirectory() as temp, \
                 descendant_probe(Path(temp) / "heartbeat") as descendant_exited:
                heartbeat = Path(temp) / "heartbeat"
                reading = Path(temp) / "reading"
                child = DESCENDANT
                leader = (
                    "import subprocess,sys,time; "
                    "subprocess.Popen([sys.executable,'-c',sys.argv[1],sys.argv[2]]); "
                    "time.sleep(3)"
                )
                script = (
                    "import importlib.util, json, sys, time; from pathlib import Path;\n"
                    "spec=importlib.util.spec_from_file_location('wrapper', sys.argv[1]); "
                    "w=importlib.util.module_from_spec(spec); spec.loader.exec_module(w); "
                    "w.STOP_GRACE_SECONDS=0.15;\n"
                    "def read(_):\n Path(sys.argv[2]).touch(); time.sleep(30); return []\n"
                    "sys.exit(w.run([sys.executable,'-c',sys.argv[3],sys.argv[4],sys.argv[5]], "
                    "json.loads(sys.argv[6]), read=read, poll=0.05))"
                )
                proc = subprocess.Popen([sys.executable, '-c', script, str(Path(wrapper.__file__)),
                                         str(reading), leader, child, str(heartbeat), json.dumps(ENV if watched else {})],
                                        stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL)
                try:
                    deadline = time.monotonic() + 2
                    while (not heartbeat.exists() or (watched and not reading.exists())) and time.monotonic() < deadline:
                        time.sleep(0.02)
                    self.assertTrue(heartbeat.exists())
                    if watched:
                        self.assertTrue(reading.exists())
                    proc.send_signal(signal.SIGTERM)
                    time.sleep(0.05)
                    if proc.poll() is None:
                        proc.send_signal(signal.SIGTERM)
                    self.assertEqual(proc.wait(timeout=3), 128 + signal.SIGTERM)
                    self.assertTrue(descendant_exited(0), "descendant still holds its pipe")
                finally:
                    if proc.poll() is None:
                        proc.terminate()
                        try:
                            proc.wait(timeout=3)
                        except subprocess.TimeoutExpired:
                            proc.kill()
                            proc.wait(timeout=3)

    @unittest.skipUnless(hasattr(os, 'waitid'), 'requires non-reaping child exit observation')
    def test_sigterm_at_leader_exit_retains_descendant_custody(self):
        with tempfile.TemporaryDirectory() as temp, \
             descendant_probe(Path(temp) / "heartbeat") as descendant_exited:
            heartbeat = Path(temp) / "heartbeat"
            child = DESCENDANT
            leader = (
                "import subprocess,sys,time; from pathlib import Path; "
                "subprocess.Popen([sys.executable,'-c',sys.argv[1],sys.argv[2]]); "
                "p=Path(sys.argv[2]); deadline=time.monotonic()+2; "
                "exec('while not (p.exists() and p.stat().st_size) and time.monotonic()<deadline:\\n time.sleep(0.01)')"
            )
            original_waitid, original_waitpid = os.waitid, os.waitpid
            exited = []

            def interrupt(pid):
                if not exited:
                    exited.append(pid)
                    os.kill(os.getpid(), signal.SIGTERM)
                    os.kill(os.getpid(), signal.SIGTERM)

            def observe(*args):
                result = original_waitid(*args)
                if result is not None and result.si_pid:
                    interrupt(result.si_pid)
                return result

            def reap(pid, options):
                result = original_waitpid(pid, options)
                if result[0]:
                    interrupt(result[0])
                return result

            # Inject the real signal at the actual kernel-reported leader exit,
            # whether the implementation sees it via waitid or reaps it first.
            with patch.object(wrapper.os, 'waitid', side_effect=observe), \
                 patch.object(wrapper.os, 'waitpid', side_effect=reap), \
                 patch.object(wrapper, 'STOP_GRACE_SECONDS', 0.15):
                status = wrapper.run([sys.executable, '-c', leader, child, str(heartbeat)], {})
            self.assertEqual(status, 128 + signal.SIGTERM)
            self.assertEqual(len(exited), 1)
            self.assertTrue(heartbeat.exists())
            self.assertTrue(descendant_exited(0), "descendant still holds its pipe")
            with self.assertRaises(ChildProcessError):
                original_waitpid(exited[0], os.WNOHANG)

    def test_normal_leader_exit_settles_children_before_returning_status(self):
        for name, run in (("wrapper", lambda command: wrapper.run(command, {})),
                          ("held", wrapper.machine_lock.run_held)):
            with self.subTest(name=name), tempfile.TemporaryDirectory() as temp, \
                 descendant_probe(Path(temp) / "heartbeat") as exited:
                heartbeat = Path(temp) / "heartbeat"
                leader = """
import subprocess, sys, time
from pathlib import Path
subprocess.Popen([sys.executable, '-c', sys.argv[1], sys.argv[2]])
path = Path(sys.argv[2])
deadline = time.monotonic() + 3
while not (path.exists() and path.stat().st_size):
    if time.monotonic() >= deadline:
        raise SystemExit(1)
    time.sleep(0.01)
raise SystemExit(7)
"""
                self.assertEqual(run([sys.executable, '-c', leader, DESCENDANT, str(heartbeat)]), 7)
                self.assertTrue(exited(0), "a descendant still holds the pipe at return")

    def test_sigterm_after_completion_decision_keeps_normal_exit_status(self):
        original_waitpid = os.waitpid
        reaped = []

        def reap(pid, options):
            result = original_waitpid(pid, options)
            if result[0]:
                reaped.append(result[0])
                os.kill(os.getpid(), signal.SIGTERM)
            return result

        with patch.object(wrapper.os, 'waitpid', side_effect=reap):
            status = wrapper.run([sys.executable, '-c', 'raise SystemExit(7)'], {})
        self.assertEqual(status, 7)
        self.assertEqual(len(reaped), 1)

    def test_run_restores_prior_sigterm_handler(self):
        original = signal.getsignal(signal.SIGTERM)
        self.assertEqual(wrapper.run([sys.executable, '-c', 'pass'], {}), 0)
        self.assertIs(signal.getsignal(signal.SIGTERM), original)

    def test_reaped_leader_is_never_signaled(self):
        with patch.object(wrapper.os, "killpg") as kill:
            process = unittest.mock.Mock(returncode=0, pid=123)
            wrapper.stop(process)
            kill.assert_not_called()

    def test_stop_wait_is_bounded_after_kill(self):
        with patch.object(wrapper.machine_lock, "_session_members", return_value=[]), \
             patch.object(wrapper.os, "killpg") as kill, patch.object(wrapper.time, "sleep"):
            process = unittest.mock.Mock(returncode=None, pid=123)
            wrapper.stop(process)
            self.assertEqual(kill.call_args_list, [
                unittest.mock.call(123, signal.SIGTERM), unittest.mock.call(123, signal.SIGKILL)])
            process.wait.assert_called_once_with(timeout=wrapper.STOP_KILL_WAIT_SECONDS)

    def test_darwin_zombie_only_group_permission_error_still_reaps(self):
        process = unittest.mock.Mock(returncode=None, pid=123)
        denied = PermissionError(errno.EPERM, 'operation not permitted')
        with patch.object(wrapper.os, 'killpg', side_effect=[None, denied]) as kill, \
             patch.object(wrapper.machine_lock.sys, 'platform', 'darwin'), \
             patch.object(wrapper.machine_lock, '_child_completion') as observe, \
             patch.object(wrapper.machine_lock.subprocess, 'check_output', return_value='123 123 Z\n124 123 Z\n'), \
             patch.object(wrapper.time, 'sleep') as sleep:
            observe.return_value.__enter__.return_value.return_value = True
            wrapper.stop(process)
        self.assertEqual(kill.call_args_list, [unittest.mock.call(123, signal.SIGTERM),
                                               unittest.mock.call(123, signal.SIGKILL)])
        sleep.assert_called_once_with(wrapper.STOP_GRACE_SECONDS)
        process.wait.assert_called_once_with(timeout=wrapper.STOP_KILL_WAIT_SECONDS)

    def test_darwin_live_or_unproven_group_permission_error_is_not_suppressed(self):
        for exited, listing in ((False, '123 123 S\n'), (True, '123 123 Z\n124 123 S\n'),
                                (True, ''), (True, 'malformed')):
            with self.subTest(exited=exited, listing=listing):
                process = unittest.mock.Mock(returncode=None, pid=123)
                denied = PermissionError(errno.EPERM, 'operation not permitted')
                with patch.object(wrapper.os, 'killpg', side_effect=[None, denied]), \
                     patch.object(wrapper.machine_lock.sys, 'platform', 'darwin'), \
                     patch.object(wrapper.machine_lock, '_child_completion') as observe, \
                     patch.object(wrapper.machine_lock.subprocess, 'check_output', return_value=listing), \
                     patch.object(wrapper.time, 'sleep'):
                    observe.return_value.__enter__.return_value.return_value = exited
                    with self.assertRaises(PermissionError):
                        wrapper.stop(process)
                process.wait.assert_not_called()

    def test_isolated_cli_loads_sibling_and_preserves_child_result(self):
        result = subprocess.run([sys.executable, '-I', str(Path(wrapper.__file__)), '--',
                                 sys.executable, '-c', 'raise SystemExit(7)'], timeout=5)
        self.assertEqual(result.returncode, 7)

    def test_isolated_cli_translates_actual_child_signal_status(self):
        for sig in (signal.SIGTERM, signal.SIGKILL):
            with self.subTest(sig=sig):
                env = dict(os.environ)
                env.pop("GH_TOKEN", None)
                result = subprocess.run([sys.executable, '-I', str(Path(wrapper.__file__)), '--',
                                         sys.executable, '-c',
                                         'import os, sys; os.kill(os.getpid(), int(sys.argv[1]))',
                                         str(int(sig))], env=env, timeout=5)
                self.assertEqual(result.returncode, 128 + sig)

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
        missing_attempt = dict(FAILED[0])
        del missing_attempt['run_attempt']
        # Only the exact numbered transport boundary can establish the
        # omitted attempt label; an arbitrary injected reader cannot.
        self.assertFalse(wrapper.source_failed([missing_attempt], ENV))
        with patch.object(wrapper.urllib.request, 'urlopen',
                          return_value=io.BytesIO(json.dumps({'total_count': 1, 'jobs': [missing_attempt]}).encode())):
            jobs = wrapper.read_jobs(ENV)
            self.assertEqual(jobs, FAILED)
            self.assertTrue(wrapper.source_failed(jobs, ENV))
            self.assertNotIn('run_attempt', missing_attempt)
        for bad in ({'total_count': 2, 'jobs': FAILED},
                    {'total_count': 2, 'jobs': FAILED * 2},
                    {'total_count': 1, 'jobs': [dict(FAILED[0], run_id=9)]},
                    {'total_count': 1, 'jobs': [dict(FAILED[0], run_attempt=1)]},
                    {'total_count': 1, 'jobs': [dict(FAILED[0], run_attempt=None)]},
                    {'total_count': 1, 'jobs': [dict(FAILED[0], run_attempt="2")]},
                    {'total_count': 1, 'jobs': [dict(missing_attempt, run_id=True)]},
                    {'total_count': 1, 'jobs': [dict(missing_attempt, run_id=9)]}):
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
