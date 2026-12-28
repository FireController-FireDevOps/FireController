import fcntl
import json
import contextlib
import errno
import os
import select
import shlex
import shutil
import signal
import subprocess
import sys
import tempfile
import time
import unittest
from pathlib import Path
from unittest import mock

import machine_lock

TOOL = Path(__file__).with_name("machine_lock.py")


class MachineLockTest(unittest.TestCase):
    def setUp(self):
        self.dir = tempfile.TemporaryDirectory(prefix="machine lock ")
        self.addCleanup(self.dir.cleanup)
        self.env = {k: v for k, v in os.environ.items() if not k.startswith("FIRECONTROLLER_MACHINE_LOCK") and k not in ("CI", "HEAVY_JOB_RUNNER")}
        self.env["FIRECONTROLLER_MACHINE_LOCK_PATH"] = str(Path(self.dir.name) / "heavy.lock")

    def run_tool(self, *args, **kw):
        proc = subprocess.Popen([sys.executable, str(TOOL), *args], env=self.env, stdout=subprocess.PIPE, stderr=subprocess.PIPE, **kw)
        self.addCleanup(self.cleanup_tool, proc)
        return proc

    @staticmethod
    def cleanup_tool(proc):
        # EOF also releases the holder if an assertion fails before normal release.
        if proc.stdin is not None and not proc.stdin.closed:
            proc.stdin.close()
        try:
            proc.wait(timeout=5)
        except subprocess.TimeoutExpired:
            proc.kill()
            proc.wait(timeout=5)
        finally:
            proc.stdout.close()
            proc.stderr.close()

    def read_notice(self, pipe, description):
        deadline = time.monotonic() + 10
        notice = bytearray()
        while b"\n" not in notice:
            ready, _, _ = select.select([pipe], [], [], max(0, deadline - time.monotonic()))
            self.assertTrue(ready, f"timed out waiting for {description}")
            chunk = os.read(pipe.fileno(), 4096)
            self.assertTrue(chunk, f"process closed its pipe before {description}: {notice!r}")
            notice.extend(chunk)
            self.assertLess(time.monotonic(), deadline, f"timed out waiting for {description}")
        return bytes(notice).split(b"\n", 1)[0]

    def test_second_run_waits_and_names_the_holder(self):
        marker = Path(self.dir.name) / "order"
        holder = (
            "import sys; from pathlib import Path; "
            "p = Path(sys.argv[1]); p.write_text('first\\n'); "
            "print('ready', flush=True); sys.stdin.buffer.read(1); "
            "with_text = p.read_text() + 'first-done\\n'; p.write_text(with_text)"
        )
        contender = (
            "import sys; from pathlib import Path; "
            "p = Path(sys.argv[1]); p.write_text(p.read_text() + 'second\\n')"
        )
        first = self.run_tool("run", "--", sys.executable, "-c", holder, str(marker), "holder-workload", stdin=subprocess.PIPE)
        self.assertEqual(self.read_notice(first.stdout, "holder readiness"), b"ready")
        second = self.run_tool("run", "--", sys.executable, "-c", contender, str(marker))
        try:
            notice = self.read_notice(second.stderr, "contender busy notice")
            self.assertIn(b"machine lock busy, waiting: pid", notice)
            self.assertIn(b"holder-workload", notice)
            self.assertEqual(marker.read_text().split(), ["first"])
        finally:
            first.stdin.close()

        second.communicate(timeout=30)
        first.wait(timeout=10)
        self.assertEqual(first.returncode, 0)
        self.assertEqual(second.returncode, 0)
        self.assertEqual(marker.read_text().split(), ["first", "first-done", "second"])

    def test_setpgid_descendant_stops_before_unlock(self):
        # The fixture changes groups like reviewprocess, ignores TERM and
        # keeps stdout open. Closing stdin releases it even on test failure.
        leader = """
import os, signal
signal.signal(signal.SIGUSR1, lambda *_: os._exit(0))
leader = os.getpid()
if not os.fork():
    os.setpgid(0, 0)
    signal.signal(signal.SIGTERM, signal.SIG_IGN)
    print(leader, flush=True)
    os.read(0, 1)
else:
    os.read(0, 1)
"""
        for cancel in (False, True, None):
            with self.subTest(cancel=cancel):
                proc = self.run_tool("run", "--", sys.executable, "-c", leader, stdin=subprocess.PIPE)
                pid = int(self.read_notice(proc.stdout, "separate process group"))
                if cancel is None:
                    proc.stdin.close()
                elif cancel:
                    proc.terminate()
                else:
                    os.kill(pid, signal.SIGUSR1)
                self.assertEqual(proc.wait(timeout=8), 143 if cancel else 0)
                self.assertTrue(select.select([proc.stdout], [], [], 1)[0], "separate group survived")
                self.assertEqual(proc.stdout.read(1), b"")
                with open(self.env["FIRECONTROLLER_MACHINE_LOCK_PATH"]) as lock:
                    fcntl.flock(lock, fcntl.LOCK_EX | fcntl.LOCK_NB)

    def test_nested_run_reuses_the_held_lock(self):
        proc = self.run_tool("run", "--", sys.executable, str(TOOL), "run", "--", sys.executable, "-c", "pass")
        _, err = proc.communicate(timeout=10)
        self.assertEqual(proc.returncode, 0)
        self.assertNotIn(b"busy", err)

    def test_nested_phase_cannot_outlive_cancelled_machine_turn(self):
        # A delayed inner grace period must not let a detached workload
        # survive the outer owner's escalation. Driver EOF bounds teardown.
        phase = """
import os, signal
signal.signal(signal.SIGTERM, signal.SIG_IGN)
if os.fork():
    os.read(0, 1)
    os._exit(0)
os.setpgid(0, 0)
print("ready", flush=True)
os.read(0, 1)
"""
        nested = """
import sys
sys.path.insert(0, sys.argv[1])
import machine_lock
machine_lock.CANCEL_GRACE_SECONDS = 30
with machine_lock.held("nested"):
    sys.exit(machine_lock.run_held([sys.executable, "-c", sys.argv[2]]))
"""
        for cancel in (True, False):
            with self.subTest(cancel=cancel):
                outer = self.run_tool("run", "--", sys.executable, "-c", nested, str(TOOL.parent),
                                      phase, stdin=subprocess.PIPE)
                self.assertEqual(self.read_notice(outer.stdout, "nested phase"), b"ready")
                path = Path(self.env[machine_lock.ENV_PATH])
                with machine_lock._metadata_path(path).open("r+") as phases:
                    with self.assertRaises(BlockingIOError):
                        fcntl.flock(phases, fcntl.LOCK_EX | fcntl.LOCK_NB)
                if cancel:
                    outer.terminate()
                else:
                    outer.stdin.close()
                self.assertEqual(outer.wait(timeout=10 if cancel else 5), 128 + signal.SIGTERM if cancel else 0)
                ready, _, _ = select.select([outer.stdout], [], [], 2)
                self.assertTrue(ready, "nested phase still owns its pipe after unlock")
                self.assertEqual(os.read(outer.stdout.fileno(), 1), b"")
                with open(self.env[machine_lock.ENV_PATH], "a+") as handle:
                    fcntl.flock(handle, fcntl.LOCK_EX | fcntl.LOCK_NB)

    def test_nested_supervisor_killed_during_normal_phase_cleanup(self):
        # The phase leader exits after the separate group has opened stdout.
        # Stall the supervisor at its final scan, then kill it from outside.
        phase = """
import os, signal
read, write = os.pipe()
if not os.fork():
    os.setpgid(0, 0)
    signal.signal(signal.SIGTERM, signal.SIG_IGN)
    os.write(write, b"x")
    os.read(0, 1)
else:
    os.read(read, 1)
"""
        nested = """
import sys
sys.path.insert(0, sys.argv[1])
import machine_lock
original_drain = machine_lock._drain_session
def pause(*args):
    print("draining", flush=True)
    sys.stdin.buffer.read(1)
    return original_drain(*args)
machine_lock._drain_session = pause
machine_lock.run_held([sys.executable, "-c", sys.argv[2]])
"""
        for cancel in (True, False):
            with self.subTest(cancel=cancel):
                outer = self.run_tool("run", "--", sys.executable, "-c", nested, str(TOOL.parent),
                                      phase, stdin=subprocess.PIPE)
                self.assertEqual(self.read_notice(outer.stdout, "phase scan"), b"draining")
                if cancel:
                    outer.terminate()
                else:
                    outer.stdin.close()
                self.assertEqual(outer.wait(timeout=8 if cancel else 5), 128 + signal.SIGTERM if cancel else 0)
                self.assertTrue(select.select([outer.stdout], [], [], 0)[0], "separate phase group survived")
                self.assertEqual(os.read(outer.stdout.fileno(), 1), b"")

    def test_repeat_signal_during_phase_drain_keeps_machine_lock(self):
        # Hold a phase lease across the outer group's exit. Synchronize with
        # the blocking drain and deliver another signal at that exact point.
        driver = """
import fcntl, os, signal, sys
sys.path.insert(0, sys.argv[1])
import machine_lock
signal.signal(signal.SIGINT, signal.default_int_handler)
machine_lock.CANCEL_GRACE_SECONDS = 0.05
original = fcntl.flock
def flock(handle, operation):
    if operation == fcntl.LOCK_EX:
        os.kill(os.getpid(), signal.SIGINT)
        print("draining", flush=True)
    return original(handle, operation)
fcntl.flock = flock
# EOF gives the separate workload session its own teardown path.
work = 'import sys; print("ready", flush=True); sys.stdin.buffer.read(1)'
sys.exit(machine_lock.main(["run", "--", sys.executable, "-c", work]))
"""
        for cancel in (False, True):
            with self.subTest(cancel=cancel):
                outer = subprocess.Popen([sys.executable, "-c", driver, str(TOOL.parent)],
                                         env=self.env, stdin=subprocess.PIPE,
                                         stdout=subprocess.PIPE, stderr=subprocess.PIPE)
                self.addCleanup(self.cleanup_tool, outer)
                self.assertEqual(self.read_notice(outer.stdout, "workload"), b"ready")
                path = Path(self.env[machine_lock.ENV_PATH])
                if not cancel:
                    # Model assertion-failure cleanup before signaling.
                    # EOF must let the driver settle its separate workload
                    # without resorting to killing the driver.
                    outer.stdin.close()
                    outer.wait(timeout=5)
                    self.assertEqual(self.read_notice(outer.stdout, "phase drain"), b"draining")
                    self.assertTrue(select.select([outer.stdout], [], [], 0)[0],
                                    "workload still owns stdout after EOF teardown")
                    self.assertEqual(os.read(outer.stdout.fileno(), 1), b"")
                    with path.open("a+") as contender:
                        fcntl.flock(contender, fcntl.LOCK_EX | fcntl.LOCK_NB)
                    continue
                with machine_lock._metadata_path(path).open() as phases, path.open("a+") as contender:
                    fcntl.flock(phases, fcntl.LOCK_SH)
                    outer.terminate()
                    self.assertEqual(self.read_notice(outer.stdout, "phase drain"), b"draining")
                    self.assertIsNone(outer.poll())
                    with self.assertRaises(BlockingIOError):
                        fcntl.flock(contender, fcntl.LOCK_EX | fcntl.LOCK_NB)
                self.assertEqual(outer.wait(timeout=10), 128 + signal.SIGTERM)


    def test_direct_holder_defers_second_signal_until_phase_drain(self):
        driver = """
import fcntl, os, signal, sys
sys.path.insert(0, sys.argv[1])
import machine_lock
machine_lock.CANCEL_GRACE_SECONDS = 0.05
original = fcntl.flock
def flock(handle, operation):
    if operation == fcntl.LOCK_EX:
        os.kill(os.getpid(), signal.SIGINT)
        print("draining", flush=True)
    return original(handle, operation)
fcntl.flock = flock
with machine_lock.held("direct"):
    print("ready", flush=True)
    signal.pause()
"""
        self.env["HEAVY_JOB_RUNNER"] = "env"
        outer = subprocess.Popen([sys.executable, "-c", driver, str(TOOL.parent)],
                                 env=self.env, stdout=subprocess.PIPE, stderr=subprocess.PIPE)
        self.addCleanup(self.cleanup_tool, outer)
        self.assertEqual(self.read_notice(outer.stdout, "direct holder"), b"ready")
        path = Path(self.env[machine_lock.ENV_PATH])
        with machine_lock._metadata_path(path).open() as phases, path.open("a+") as contender:
            fcntl.flock(phases, fcntl.LOCK_SH)
            outer.terminate()
            self.assertEqual(self.read_notice(outer.stdout, "phase drain"), b"draining")
            with self.assertRaises(BlockingIOError):
                fcntl.flock(contender, fcntl.LOCK_EX | fcntl.LOCK_NB)
        self.assertEqual(outer.wait(timeout=10), 128 + signal.SIGTERM)
        self.assertFalse(machine_lock._metadata_path(path).exists())

    def test_direct_holder_without_runner_defers_second_term_until_phase_drain(self):
        driver = """
import fcntl, os, signal, sys
sys.path.insert(0, sys.argv[1])
import machine_lock
machine_lock.CANCEL_GRACE_SECONDS = 0.05
original = fcntl.flock
def flock(handle, operation):
    if operation == fcntl.LOCK_EX:
        print("draining", flush=True)
    return original(handle, operation)
fcntl.flock = flock
with machine_lock.held("direct no runner"):
    status = machine_lock.run_held([sys.executable, "-c",
        'import sys; print("ready", flush=True); sys.stdin.buffer.read(1)'])
sys.exit(status)
"""
        self.env.pop("HEAVY_JOB_RUNNER", None)
        outer = subprocess.Popen([sys.executable, "-c", driver, str(TOOL.parent)],
                                 env=self.env, stdin=subprocess.PIPE,
                                 stdout=subprocess.PIPE, stderr=subprocess.PIPE)
        self.addCleanup(self.cleanup_tool, outer)
        self.assertEqual(self.read_notice(outer.stdout, "direct workload"), b"ready")
        path = Path(self.env[machine_lock.ENV_PATH])
        with machine_lock._metadata_path(path).open() as phases, path.open("a+") as contender:
            fcntl.flock(phases, fcntl.LOCK_SH)
            outer.terminate()
            self.assertEqual(self.read_notice(outer.stdout, "phase drain"), b"draining")
            outer.terminate()
            # An unprotected default TERM exits the holder immediately.
            # A protected holder must remain blocked until the phase lease is released.
            with self.assertRaises(subprocess.TimeoutExpired):
                outer.wait(timeout=0.2)
            with self.assertRaises(BlockingIOError):
                fcntl.flock(contender, fcntl.LOCK_EX | fcntl.LOCK_NB)
        self.assertEqual(outer.wait(timeout=8), 128 + signal.SIGTERM)
        self.assertFalse(machine_lock._metadata_path(path).exists())
        with path.open("a+") as contender:
            fcntl.flock(contender, fcntl.LOCK_EX | fcntl.LOCK_NB)

    def test_direct_holder_restores_default_term_after_unlock(self):
        driver = """
import signal, sys
sys.path.insert(0, sys.argv[1])
import machine_lock
signal.signal(signal.SIGTERM, signal.SIG_DFL)
with machine_lock.held("direct no runner"):
    pass
print("unlocked", flush=True)
sys.stdin.buffer.read(1)
"""
        self.env.pop("HEAVY_JOB_RUNNER", None)
        outer = subprocess.Popen([sys.executable, "-c", driver, str(TOOL.parent)],
                                 env=self.env, stdin=subprocess.PIPE,
                                 stdout=subprocess.PIPE, stderr=subprocess.PIPE)
        self.addCleanup(self.cleanup_tool, outer)
        self.assertEqual(self.read_notice(outer.stdout, "unlocked holder"), b"unlocked")
        outer.terminate()
        self.assertEqual(outer.wait(timeout=5), -signal.SIGTERM)

    def test_owned_exit_cleanup_cancellation_reaches_pinned_caller(self):
        reap = machine_lock._reap_owned

        def cancel(child):
            os.kill(os.getpid(), signal.SIGTERM)
            return reap(child)

        with mock.patch.object(machine_lock, "_reap_owned", cancel):
            self.assertEqual(machine_lock._run_owned([sys.executable, "-c", "pass"]), 128 + signal.SIGTERM)

    def test_nested_relative_paths_use_actual_lock_files(self):
        parent = Path(self.dir.name).resolve()
        original, other = parent / "original", parent / "other"
        original.mkdir()
        other.mkdir()
        nested = (
            "import json, os, subprocess, sys; from pathlib import Path; "
            "tool, other = sys.argv[1:]; "
            "read = 'from pathlib import Path; import sys; print(Path(sys.argv[1]).read_text().strip())'; "
            "env = dict(os.environ, FIRECONTROLLER_MACHINE_LOCK_PATH='heavy.lock'); "
            "subprocess.run([sys.executable, tool, 'run', '--', sys.executable, '-c', read, 'heavy.lock.json'], "
            "cwd=other, env=env, check=True, timeout=10); "
            "env['FIRECONTROLLER_MACHINE_LOCK_PATH']='../original/heavy.lock'; "
            "subprocess.run([sys.executable, tool, 'run', '--', sys.executable, '-c', read, '../original/heavy.lock.json'], "
            "cwd=other, env=env, check=True, timeout=10)"
        )
        self.env["FIRECONTROLLER_MACHINE_LOCK_PATH"] = "heavy.lock"
        outer = self.run_tool("run", "--", sys.executable, "-c", nested, str(TOOL.resolve()), str(other), cwd=original)
        out, err = outer.communicate(timeout=25)
        self.assertEqual(outer.returncode, 0, err)
        distinct, same = map(json.loads, out.splitlines())
        self.assertEqual(distinct["cwd"], str(other))
        self.assertNotEqual(distinct["pid"], outer.pid)
        self.assertEqual(same["cwd"], str(original))
        self.assertEqual(same["pid"], outer.pid)

    def test_optional_runner_comes_before_the_lock_and_once(self):
        # Shell runner prefix quoting is also required for a lock path with spaces.
        log, runner = Path(self.dir.name) / "log", Path(self.dir.name) / "runner"
        probe = (
            "import fcntl, os; "
            "lock = open(os.environ['FIRECONTROLLER_MACHINE_LOCK_PATH'], 'a+'); "
            "fcntl.flock(lock, fcntl.LOCK_EX | fcntl.LOCK_NB); "
            "fcntl.flock(lock, fcntl.LOCK_UN); lock.close()"
        )
        runner.write_text(f'#!/bin/sh\n{shlex.join([sys.executable, "-c", probe])} || exit $?\n'
                          f'test -e "{self.dir.name}/heavy.lock.json" && echo locked >> "{log}"\n'
                          f'echo turn "$1" >> "{log}"\nshift\nexec "$@"\n')
        runner.chmod(0o755)
        self.env["HEAVY_JOB_RUNNER"] = f'"{runner}" --quiet'
        # Prove the runner checks the kernel lock, not merely absent metadata.
        with open(self.env["FIRECONTROLLER_MACHINE_LOCK_PATH"], "a+") as lock:
            fcntl.flock(lock, fcntl.LOCK_EX | fcntl.LOCK_NB)
            refused = subprocess.run([str(runner), "--quiet", "true"], env=self.env,
                                     capture_output=True, timeout=5)
            self.assertNotEqual(refused.returncode, 0)
            self.assertFalse(log.exists())
        nested_tool = Path(self.dir.name) / "nested tool.py"
        nested_tool.write_bytes(TOOL.read_bytes())
        nested_tool.with_name("local_check_settings.py").write_bytes(TOOL.with_name("local_check_settings.py").read_bytes())
        inner = shlex.join([sys.executable, str(nested_tool), "run", "--", "sh", "-c", "exit 5"])
        proc = self.run_tool("run", "--", "sh", "-c", inner)
        _, err = proc.communicate(timeout=20)
        self.assertEqual((proc.returncode, log.read_text()), (5, "turn --quiet\n"), err)

        # A program that holds the lock itself keeps one turn for as long.
        held = (
            "import os, subprocess, sys; sys.path.insert(0, sys.argv[1]); import machine_lock\n"
            "with machine_lock.held('x'): subprocess.run([sys.executable, sys.argv[1] + '/machine_lock.py', 'run', '--', 'true'], check=True)\n"
            "print(os.environ['HEAVY_JOB_RUNNER'])"
        )
        log.unlink()
        done = subprocess.run([sys.executable, "-c", held, str(TOOL.parent)], env=self.env, stdout=subprocess.PIPE, text=True, timeout=20)
        self.assertEqual((done.returncode, done.stdout, log.read_text()), (0, f'"{runner}" --quiet\n', "turn --quiet\n"))

        # Parent-death signal is Linux-only. Do not run the /proc fixture elsewhere.
        if sys.platform.startswith("linux"):
            self.check_killed_holder_releases_turn(runner, held)

        # A runner that gives up stops the work; a missing one does not.
        runner.write_text("#!/bin/sh\nexit 75\n")
        proc = self.run_tool("run", "--", "true")
        proc.communicate(timeout=20)
        self.assertEqual(proc.returncode, 75)
        self.env["HEAVY_JOB_RUNNER"] = f'"{Path(self.dir.name) / "missing"}"'
        proc = self.run_tool("run", "--", "true")
        _, err = proc.communicate(timeout=20)
        self.assertEqual(proc.returncode, 0)
        self.assertIn(b"continuing without it", err)

    def test_momentary_read_does_not_enter_external_runner(self):
        runner = Path(self.dir.name) / "runner"
        runner.write_text("#!/bin/sh\nexit 77\n")
        runner.chmod(0o755)
        self.env["HEAVY_JOB_RUNNER"] = f'"{runner}"'
        held = (
            "import sys; sys.path.insert(0, sys.argv[1]); import machine_lock;\n"
            "with machine_lock.held('read', turn=False): machine_lock.main(['status'])"
        )
        result = subprocess.run(
            [sys.executable, "-c", held, str(TOOL.parent)],
            env=self.env, capture_output=True, text=True, timeout=10,
        )
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertIn("held:", result.stdout)
        self.assertIn("read", result.stdout)

    @staticmethod
    def cleanup_holder(holder):
        # The child leader remains ours until wait; never signal a reaped PID.
        if holder.returncode is None:
            try:
                os.killpg(holder.pid, signal.SIGKILL)
            except ProcessLookupError:
                pass
            holder.wait(timeout=5)

    def test_group_settles_a_ready_descendant_before_return_or_exception(self):
        # A descendant holds the only remaining writer. It reports readiness
        # after ignoring TERM. EOF then proves exit, even after leader death.
        helper = ("import os,signal,sys,time; signal.signal(signal.SIGTERM,signal.SIG_IGN); "
                  "os.write(int(sys.argv[1]),b'ready\\n'); time.sleep(20)")
        leader = ("import subprocess,sys; fd=int(sys.argv[1]); "
                  "subprocess.Popen([sys.executable,'-c',sys.argv[2],str(fd)],pass_fds=(fd,)); "
                  "sys.exit(7)")
        for fail in (False, True):
            with self.subTest(fail=fail), contextlib.ExitStack() as stack:
                read, write = os.pipe()
                source = stack.enter_context(os.fdopen(read, 'rb', buffering=0))
                sink = stack.enter_context(os.fdopen(write, 'wb', buffering=0))
                owner = machine_lock.OwnedGroup(
                    [sys.executable, '-c', leader, str(write), helper], pass_fds=(write,))
                stack.enter_context(mock.patch.object(machine_lock, 'CANCEL_GRACE_SECONDS', 0.05))
                expected = self.assertRaisesRegex(RuntimeError, 'observer failed') if fail else contextlib.nullcontext()
                with expected, owner.running():
                    sink.close()
                    self.assertEqual(self.read_notice(source, 'descendant'), b'ready')
                    if fail:
                        raise RuntimeError('observer failed')
                    deadline = time.monotonic() + 3
                    while not owner.ended():
                        self.assertLess(time.monotonic(), deadline)
                        time.sleep(0.01)
                    owner.accept_exit()
                self.assertIsNotNone(owner.child.returncode)
                if not fail:
                    self.assertEqual(owner.status, 7)
                self.assertTrue(select.select([source], [], [], 2)[0], 'a descendant survived')
                self.assertEqual(source.read(1), b'')

    def test_runner_exits_before_ready_with_stdout_still_open(self):
        runner = Path(self.dir.name) / "runner"
        runner.write_text('#!/bin/sh\nprintf "rea"\nsleep 20 &\nexit 75\n')
        runner.chmod(0o755)
        self.env["HEAVY_JOB_RUNNER"] = shlex.join([str(runner)])
        proc = self.run_tool("run", "--", sys.executable, "-c", "print('must not enter')")
        out, err = proc.communicate(timeout=8)
        self.assertEqual(proc.returncode, 75, err)
        self.assertNotIn(b"must not enter", out)

    def test_runner_status_on_stderr_preserves_readiness(self):
        runner = Path(self.dir.name) / "runner"
        runner.write_text('#!/bin/sh\necho "Waiting for turn" >&2\nexec "$@"\n')
        runner.chmod(0o755)
        self.env["HEAVY_JOB_RUNNER"] = shlex.join([str(runner)])
        proc = self.run_tool("run", "--", sys.executable, "-c", "print('entered')")
        out, err = proc.communicate(timeout=10)
        self.assertEqual(proc.returncode, 0, err)
        self.assertEqual(out, b"entered\n")
        self.assertIn(b"Waiting for turn", err)

    def test_runner_bad_stdout_cannot_hold_stdin_open(self):
        runner = Path(self.dir.name) / "runner"
        self.env["HEAVY_JOB_RUNNER"] = shlex.join([str(runner)])
        held = (
            "import sys; sys.path.insert(0, sys.argv[1]); import machine_lock;\n"
            "with machine_lock.held('bad handshake'): print('must not enter')"
        )
        for workload in ('exec "$@"', 'exec sleep 20'):
            with self.subTest(workload=workload):
                runner.write_text(f'#!/bin/sh\nprintf "status\\n"\n{workload}\n')
                runner.chmod(0o755)
                proc = subprocess.Popen([sys.executable, "-c", held, str(TOOL.parent)],
                                        env=self.env, stdout=subprocess.PIPE, stderr=subprocess.PIPE,
                                        start_new_session=True)
                self.addCleanup(self.cleanup_tool, proc)
                out, err = proc.communicate(timeout=8)
                self.assertEqual(proc.returncode, 1, err)
                self.assertNotIn(b"must not enter", out)
                self.assertFalse(Path(self.env["FIRECONTROLLER_MACHINE_LOCK_PATH"]).with_suffix(".lock.json").exists())

    def test_ctrl_c_while_waiting_for_runner_readiness_stops_owned_turn(self):
        self.check_signal_while_waiting_for_runner(signal.SIGINT, 130)

    def test_sigterm_while_waiting_for_runner_readiness_stops_owned_turn(self):
        self.check_signal_while_waiting_for_runner(signal.SIGTERM, 143)

    def check_signal_while_waiting_for_runner(self, signum, expected):
        runner = Path(self.dir.name) / 'runner'
        heartbeat = Path(self.dir.name) / 'runner-heartbeat'
        os.mkfifo(heartbeat)
        # A live writer retains the write end even if it stops writing ticks.
        # EOF proves termination, unlike a short interval of heartbeat silence.
        reader = os.open(heartbeat, os.O_RDONLY | os.O_NONBLOCK)
        try:
            runner.write_text(
                f'#!{sys.executable}\n'
                'import os, signal, time\n'
                'signal.signal(signal.SIGTERM, signal.SIG_IGN)\n'
                f'fd = os.open({str(heartbeat)!r}, os.O_WRONLY | os.O_NONBLOCK)\n'
                'while True:\n'
                '    os.write(fd, b"tick\\n"); time.sleep(0.02)\n'
            )
            runner.chmod(0o755)
            self.env['HEAVY_JOB_RUNNER'] = shlex.join([str(runner)])
            held = (
                "import sys; sys.path.insert(0, sys.argv[1]); import machine_lock;\n"
                "machine_lock._end_with_parent = lambda holder_pid: None\n"
                "machine_lock.CANCEL_GRACE_SECONDS = 0.15\n"
                "try:\n with machine_lock.held('not-ready'): print('must not enter')\n"
                "except KeyboardInterrupt: sys.exit(130)"
            )
            # Disable the Linux parent-death fallback, as on macOS: the
            # independently owned runner never announces ready.
            proc = subprocess.Popen([sys.executable, '-c', held, str(TOOL.parent)], env=self.env,
                                    stdout=subprocess.PIPE, stderr=subprocess.PIPE, start_new_session=True)
            self.addCleanup(self.cleanup_tool, proc)
            deadline = time.monotonic() + 5
            first = b''
            while not first and time.monotonic() < deadline:
                with contextlib.suppress(BlockingIOError):
                    first = os.read(reader, 4096)
                if not first:
                    time.sleep(0.02)
            self.assertTrue(first, "runner did not report a tick")
            proc.send_signal(signum)
            time.sleep(0.05)
            if proc.poll() is None:
                proc.send_signal(signum)
            self.assertEqual(proc.wait(timeout=3), expected)
            deadline = time.monotonic() + 3
            while True:
                ready, _, _ = select.select([reader], [], [], max(0, deadline - time.monotonic()))
                self.assertTrue(ready, "runner retained the heartbeat pipe")
                try:
                    if not os.read(reader, 4096):
                        break
                except BlockingIOError:
                    pass
                self.assertLess(time.monotonic(), deadline, "runner still has its heartbeat pipe open")
            self.assertFalse(Path(self.env['FIRECONTROLLER_MACHINE_LOCK_PATH']).with_suffix('.lock.json').exists())
        finally:
            # Closing the only reader also terminates a fixture whose
            # cancellation failed (its next write raises BrokenPipeError).
            os.close(reader)

    def runner_that_exits_on_marker(self):
        runner, exit_now = (Path(self.dir.name) / name for name in ("runner", "exit-now"))
        runner.write_text(
            f"#!{sys.executable}\n"
            "import sys, time; from pathlib import Path\n"
            "print('ready', flush=True)\n"
            f"deadline = time.monotonic() + 15\n"
            f"while not Path({str(exit_now)!r}).exists() and time.monotonic() < deadline:\n"
            "    time.sleep(0.02)\n"
            "sys.exit(75)\n"
        )
        runner.chmod(0o755)
        self.env["HEAVY_JOB_RUNNER"] = shlex.join([str(runner)])
        return exit_now

    def test_runner_exit_while_waiting_for_local_lock_never_starts_work(self):
        exit_now = self.runner_that_exits_on_marker()
        marker = Path(self.dir.name) / "work-ran"
        with open(self.env["FIRECONTROLLER_MACHINE_LOCK_PATH"], "a+") as lock:
            fcntl.flock(lock, fcntl.LOCK_EX | fcntl.LOCK_NB)
            proc = self.run_tool("run", "--", sys.executable, "-c",
                                 "from pathlib import Path; import sys; Path(sys.argv[1]).touch()", str(marker))
            self.assertIn(b"machine lock busy, waiting:", self.read_notice(proc.stderr, "busy local lock"))
            exit_now.touch()
            _, err = proc.communicate(timeout=8)
            self.assertEqual(proc.returncode, 75, err)
            self.assertFalse(marker.exists())
        self.assertFalse(marker.exists())

    def test_runner_exit_stops_owned_work_group_before_unlock(self):
        exit_now = self.runner_that_exits_on_marker()
        workload = (
            "import signal, time; signal.signal(signal.SIGTERM, signal.SIG_IGN); "
            "print('work-ready', flush=True); time.sleep(20)"
        )
        # Hold the real stop path between TERM and KILL. Waiting for pipe
        # EOF first would miss an unlock that happened during cleanup.
        holder = """
import select, signal, sys
sys.path.insert(0, sys.argv[1])
import machine_lock
send = machine_lock._signal_owned_group
def gated(child, signum, **kwargs):
    send(child, signum, **kwargs)
    if signum == signal.SIGTERM and child.args[-1] == sys.argv[2]:
        print(child.pid, flush=True)
        select.select([sys.stdin], [], [], 10)
machine_lock._signal_owned_group = gated
sys.exit(machine_lock.main(["run", "--", sys.executable, "-c", sys.argv[2]]))
"""
        proc = subprocess.Popen([sys.executable, "-c", holder, str(TOOL.parent), workload],
                                env=self.env, stdin=subprocess.PIPE, stdout=subprocess.PIPE, stderr=subprocess.PIPE)
        self.addCleanup(self.cleanup_tool, proc)
        self.assertEqual(self.read_notice(proc.stdout, "owned workload readiness"), b"work-ready")
        exit_now.touch()
        pid = int(self.read_notice(proc.stdout, "workload termination"))
        try:
            os.kill(pid, 0)
            with open(self.env["FIRECONTROLLER_MACHINE_LOCK_PATH"], "a+") as lock:
                with self.assertRaises(BlockingIOError):
                    fcntl.flock(lock, fcntl.LOCK_EX | fcntl.LOCK_NB)
        finally:
            proc.stdin.close()
            proc.stdin = None
        # communicate also requires the owned workload to close its output
        # pipe; a mere early exit of the holder does not satisfy this test.
        _, err = proc.communicate(timeout=9)
        self.assertEqual(proc.returncode, 75, err)
        with open(self.env["FIRECONTROLLER_MACHINE_LOCK_PATH"], "a+") as lock:
            fcntl.flock(lock, fcntl.LOCK_EX | fcntl.LOCK_NB)

    def test_runner_exit_interrupts_direct_held_body(self):
        exit_now = self.runner_that_exits_on_marker()
        held = (
            "import sys, time; sys.path.insert(0, sys.argv[1]); import machine_lock\n"
            "with machine_lock.held('direct body'):\n"
            "    print('body-ready', flush=True); time.sleep(20); print('must not finish')\n"
        )
        proc = subprocess.Popen([sys.executable, "-c", held, str(TOOL.parent)],
                                env=self.env, stdout=subprocess.PIPE, stderr=subprocess.PIPE,
                                start_new_session=True)
        self.addCleanup(self.cleanup_tool, proc)
        self.assertEqual(self.read_notice(proc.stdout, "direct body readiness"), b"body-ready")
        exit_now.touch()
        out, err = proc.communicate(timeout=8)
        self.assertEqual(proc.returncode, 75, err)
        self.assertNotIn(b"must not finish", out)
        self.assertFalse(Path(self.env["FIRECONTROLLER_MACHINE_LOCK_PATH"]).with_suffix(".lock.json").exists())

    def test_runner_failure_after_normal_input_close_is_not_success(self):
        runner = Path(self.dir.name) / "runner"
        runner.write_text(f"#!{sys.executable}\nimport sys; print('ready', flush=True); sys.stdin.read(); sys.exit(75)\n")
        runner.chmod(0o755)
        self.env["HEAVY_JOB_RUNNER"] = shlex.join([str(runner)])
        proc = self.run_tool("run", "--", "true")
        _, err = proc.communicate(timeout=8)
        self.assertEqual(proc.returncode, 75, err)

    def test_runner_normal_close_settles_background_stderr_before_reaping(self):
        root = Path(self.dir.name)
        runner, marker = root / "runner", root / "helper-ready"
        helper = (
            "import signal, sys, time; from pathlib import Path; "
            "signal.signal(signal.SIGTERM, signal.SIG_IGN); "
            "Path(sys.argv[1]).touch(); time.sleep(12)"
        )
        self.env["HEAVY_JOB_RUNNER"] = shlex.join([str(runner)])
        for status in (0, 75):
            with self.subTest(status=status):
                marker.unlink(missing_ok=True)
                runner.write_text(
                    f"#!{sys.executable}\n"
                    "import subprocess, sys, time; from pathlib import Path\n"
                    "print('ready', flush=True); sys.stdin.read()\n"
                    f"subprocess.Popen({[sys.executable, '-c', helper, str(marker)]!r}, "
                    "stdin=subprocess.DEVNULL, stdout=subprocess.DEVNULL)\n"
                    f"deadline = time.monotonic() + 3\n"
                    f"while not Path({str(marker)!r}).exists() and time.monotonic() < deadline:\n"
                    "    time.sleep(0.02)\n"
                    f"assert Path({str(marker)!r}).exists()\n"
                    f"sys.exit({status})\n"
                )
                runner.chmod(0o755)
                proc = self.run_tool("run", "--", "true")
                # communicate needs EOF on the inherited stderr pipe. Waiting
                # only on the holder would miss a live background helper.
                _, err = proc.communicate(timeout=8)
                self.assertTrue(marker.exists())
                self.assertEqual(proc.returncode, status, err)
                with open(self.env["FIRECONTROLLER_MACHINE_LOCK_PATH"], "a+") as lock:
                    fcntl.flock(lock, fcntl.LOCK_EX | fcntl.LOCK_NB)

    @unittest.skipUnless(sys.platform.startswith("linux"), "requires Linux holder watchdog")
    def test_killed_holder_settles_forked_runner_before_queue_admission(self):
        root = Path(self.dir.name)
        runner, marker = root / "runner", root / "helper-ready"
        helper = (
            "import os, signal, sys, time; from pathlib import Path; "
            "signal.signal(signal.SIGTERM, signal.SIG_IGN); "
            "p = Path(sys.argv[1]); tmp = p.with_suffix('.new'); "
            "tmp.write_text(str(os.getpid())); tmp.replace(p); time.sleep(12)"
        )
        runner.write_text(
            f"#!{sys.executable}\n"
            "import subprocess, time\n"
            f"subprocess.Popen({[sys.executable, '-c', helper, str(marker)]!r}, "
            "stdin=subprocess.DEVNULL, stdout=subprocess.DEVNULL)\n"
            "time.sleep(12)\n"
        )
        runner.chmod(0o755)
        self.env["HEAVY_JOB_RUNNER"] = shlex.join([str(runner)])
        proc = self.run_tool("run", "--", "true")
        deadline = time.monotonic() + 5
        while not marker.exists() and time.monotonic() < deadline:
            time.sleep(0.02)
        self.assertTrue(marker.exists(), "forked helper never entered the queue")
        helper_stat = Path("/proc") / marker.read_text() / "stat"
        self.assertTrue(helper_stat.exists())
        proc.kill()
        # The helper holds inherited stderr and ignores SIGTERM. Its EOF
        # requires the holder-death watcher to settle the group, not simply
        # terminate the original runner or the already-dead holder.
        proc.communicate(timeout=5)
        self.assertEqual(proc.returncode, -signal.SIGKILL)
        deadline = time.monotonic() + 2
        # A process can disappear either before opening its stat file
        # or between opening it and reading it.
        while time.monotonic() < deadline:
            try:
                if helper_stat.read_text().rsplit(") ", 1)[1].split()[0] == "Z":
                    break
            except (FileNotFoundError, ProcessLookupError):
                break
            time.sleep(0.02)
        else:
            self.fail("forked queue helper remained alive after holder death")
        self.assertFalse(Path(self.env["FIRECONTROLLER_MACHINE_LOCK_PATH"]).with_suffix(".lock.json").exists())

    @unittest.skipUnless(sys.platform.startswith("linux"), "requires Linux parent death signaling")
    def test_holder_dies_before_child_arms_parent_death_signal(self):
        root = Path(self.dir.name)
        child_pid, go, ran, runner = (root / name for name in ('child-pid', 'go', 'ran', 'runner'))
        runner.write_text(f'#!/bin/sh\nprintf ran > {shlex.quote(str(ran))}\n')
        runner.chmod(0o755)
        self.env['HEAVY_JOB_RUNNER'] = shlex.join([str(runner)])
        held = (
            "import os, sys, time; from pathlib import Path; sys.path.insert(0, sys.argv[1]); import machine_lock\n"
            "end_with_parent = machine_lock._end_with_parent\n"
            "def delayed(holder_pid):\n"
            "    marker = Path(sys.argv[2]); temporary = marker.with_suffix('.new')\n"
            "    temporary.write_text(str(os.getpid())); temporary.replace(marker)\n"
            "    deadline = time.monotonic() + 5\n"
            "    while not Path(sys.argv[3]).exists():\n"
            "        if time.monotonic() >= deadline: os._exit(2)\n"
            "        time.sleep(0.02)\n"
            "    end_with_parent(holder_pid)\n"
            "machine_lock._end_with_parent = delayed\n"
            "with machine_lock.held('not-ready'): raise AssertionError('unexpected admission')\n"
        )
        holder = subprocess.Popen([sys.executable, "-c", held, str(TOOL.parent), str(child_pid), str(go)],
                                  env=self.env, start_new_session=True)
        self.addCleanup(self.cleanup_holder, holder)
        try:
            deadline = time.monotonic() + 5
            while not child_pid.exists() and time.monotonic() < deadline:
                time.sleep(0.02)
            self.assertTrue(child_pid.exists(), "child did not reach preexec")
            queued = Path("/proc") / child_pid.read_text().strip() / "stat"
            holder.kill()
            holder.wait(timeout=5)
            go.touch()
            deadline = time.monotonic() + 5
            while time.monotonic() < deadline:
                try:
                    if queued.read_text().rsplit(") ", 1)[1].split()[0] == "Z":
                        break
                except (FileNotFoundError, ProcessLookupError):
                    break
                time.sleep(0.02)
            else:
                self.fail("child did not exit after losing its holder before prctl")
            self.assertFalse(ran.exists(), "reparented child executed the queued runner")
        finally:
            go.touch()

    @unittest.skipUnless(sys.platform.startswith("linux"), "requires Linux procfs pipe identity")
    def test_forking_runner_preserves_recursive_make_jobserver(self):
        make = shutil.which("make")
        if make is None or "GNU Make" not in subprocess.check_output([make, "--version"], text=True):
            self.skipTest("requires GNU Make")
        help_text = subprocess.check_output([make, "--help"], text=True)
        style = ["--jobserver-style=pipe"] if "--jobserver-style" in help_text else []
        root = Path(self.dir.name)
        command = shlex.join([sys.executable, str(TOOL.resolve())])
        (root / "Makefile").write_text(
            f"outer:\n\t{command} run -- $(MAKE) inner\n"
            "inner: a b\n"
            f"a b:\n\t{shlex.quote(sys.executable)} pair.py $@\n"
        )
        (root / "pair.py").write_text(
            "import sys, time; from pathlib import Path\n"
            "name = sys.argv[1]; Path(name).touch()\n"
            'other = Path("b" if name == "a" else "a")\n'
            "deadline = time.monotonic() + 4\n"
            "while not other.exists() and time.monotonic() < deadline:\n"
            "    time.sleep(0.02)\n"
            'assert other.exists(), "recursive make lost parallel scheduling"\n'
        )
        runner = root / "runner"
        # Deliberately forks instead of exec-replacing itself; the caller's
        # recursive-Make descriptors must remain in the original holder.
        runner.write_text('#!/bin/sh\nprintf ran > runner-entered\n"$@"\nexit $?\n')
        runner.chmod(0o755)
        env = {k: v for k, v in self.env.items() if k not in
               ("MAKEFLAGS", "MFLAGS", "MAKELEVEL", "GNUMAKEFLAGS")}
        env["HEAVY_JOB_RUNNER"] = shlex.join([str(runner)])
        result = subprocess.run([make, *style, "-j2", "outer"], cwd=root, env=env,
                                capture_output=True, text=True, timeout=12)
        self.assertEqual(result.returncode, 0, result.stdout + result.stderr)
        self.assertNotIn("jobserver unavailable", result.stderr)
        self.assertTrue((root / "runner-entered").exists())

    def test_killed_holder_gets_a_separate_termination_deadline(self):
        runner = Path(self.dir.name) / 'runner'
        waiting = Path(self.dir.name) / 'waiting'
        waiting.write_text('1234')
        holder = mock.Mock(returncode=-9)
        states = iter(('S', 'S', 'Z', 'Z'))
        original_read = Path.read_text

        def read(path, *args, **kwargs):
            if path == Path('/proc/1234/stat'):
                return '1234 (fixture) ' + next(states)
            return original_read(path, *args, **kwargs)

        # Readiness used the first ten seconds. Its deadline must not limit
        # the newly killed holder's runner termination check.
        with mock.patch.object(subprocess, 'Popen', return_value=holder), \
             mock.patch.object(Path, 'read_text', read), \
             mock.patch.object(time, 'monotonic', side_effect=[0, 10.1, 10.2, 10.3]), \
             mock.patch.object(time, 'sleep'):
            self.check_killed_holder_releases_turn(runner, 'inert fixture')
        holder.kill.assert_called_once()
        holder.wait.assert_called_once_with(timeout=5)

    def check_killed_holder_releases_turn(self, runner, held):
        waiting = Path(self.dir.name) / "waiting"
        runner.write_text(f'#!/bin/sh\necho $$ > "{waiting}.new"\nmv "{waiting}.new" "{waiting}"\nexec sleep 20\n')
        holder = subprocess.Popen([sys.executable, "-c", held, str(TOOL.parent)], env=self.env, start_new_session=True)
        self.addCleanup(self.cleanup_holder, holder)
        deadline = time.monotonic() + 10
        while not waiting.exists() and time.monotonic() < deadline:
            time.sleep(0.05)
        self.assertTrue(waiting.exists(), "runner did not report its PID")
        queued = Path("/proc") / waiting.read_text().strip()
        holder.kill()
        holder.wait(timeout=5)
        deadline = time.monotonic() + 10

        def still_running():
            try:
                return (queued / "stat").read_text().split(") ", 1)[1].split()[0] != "Z"
            except (FileNotFoundError, ProcessLookupError):
                return False

        while still_running() and time.monotonic() < deadline:
            time.sleep(0.05)
        self.assertFalse(still_running())

    def test_status_and_exit_code(self):
        proc = self.run_tool("run", "--", sys.executable, "-c", "raise SystemExit(3)")
        proc.communicate(timeout=10)
        self.assertEqual(proc.returncode, 3)
        status = self.run_tool("status")
        out, _ = status.communicate(timeout=10)
        self.assertEqual(out.strip(), b"free")



class OwnedGroupSignalTests(unittest.TestCase):
    def test_no_kernel_pidfd_support_still_rechecks_the_session(self):
        with mock.patch.object(os, "pidfd_open", side_effect=OSError(errno.ENOSYS, "unsupported"), create=True), \
             mock.patch.object(signal, "pidfd_send_signal", create=True), \
             mock.patch.object(os, "getsid", side_effect=[456, 789]), mock.patch.object(os, "kill") as kill:
            machine_lock._kill_member(123, 456)
            machine_lock._kill_member(124, 456)
            kill.assert_called_once_with(123, signal.SIGKILL)

    def test_session_scan_rechecks_after_a_fork_and_exit(self):
        # A parent can fork after the directory listing and die before its
        # own state is read, leaving the first pass apparently empty.
        pid = os.getpid() + 1
        with mock.patch.object(machine_lock, "_session_members", side_effect=[[], [pid], [], []]), \
             mock.patch.object(os, "getsid", return_value=456), \
             mock.patch.object(os, "pidfd_open", return_value=42, create=True), \
             mock.patch.object(os, "close"), \
             mock.patch.object(signal, "pidfd_send_signal", create=True) as send:
            machine_lock._drain_session(456)
            send.assert_called_once_with(42, signal.SIGKILL)

    def test_drain_rechecks_membership_and_honours_stop_timeout(self):
        with mock.patch.object(machine_lock, "_session_members", side_effect=[[os.getpid() + 1], [], []]), \
             mock.patch.object(os, "getsid", return_value=789), \
             mock.patch.object(os, "pidfd_open", return_value=42, create=True), \
             mock.patch.object(os, "close") as close, \
             mock.patch.object(signal, "pidfd_send_signal", create=True) as send, \
             mock.patch.object(os, "kill") as kill:
            machine_lock._drain_session(456)
            send.assert_not_called()
            kill.assert_not_called()
            close.assert_called_once_with(42)
        with mock.patch.object(machine_lock, "_session_members", return_value=[os.getpid() + 1]):
            with self.assertRaises(subprocess.TimeoutExpired):
                machine_lock._drain_session(456, timeout=0)


    def test_darwin_eperm_requires_exact_unreaped_zombie_only_group(self):
        child = mock.Mock(pid=1234, returncode=None)
        eperm = PermissionError(errno.EPERM, "not permitted")
        for name, listing, allowed in [
            ("zombies", "1234 1234 Z+\n1235 1234 Z\n7777 7777 S\n", True),
            ("live-member", "1234 1234 Z\n1235 1234 S\n", False),
            ("live-leader", "1234 1234 R\n", False),
            ("missing-leader", "1235 1234 Z\n", False),
            ("wrong-group", "1234 9999 Z\n", False),
            ("empty", "", False),
            ("malformed", "1234 1234 Z\nunknown\n", False),
            ("unreadable", OSError("ps failure"), False),
            ("timeout", subprocess.TimeoutExpired("ps", 5), False),
        ]:
            with self.subTest(name=name), mock.patch.object(machine_lock.sys, "platform", "darwin"), mock.patch.object(machine_lock.os, "killpg", side_effect=eperm) as kill, mock.patch.object(machine_lock.subprocess, "check_output", side_effect=listing if isinstance(listing, Exception) else None, return_value=listing) as census:
                if allowed:
                    machine_lock._signal_owned_group(child, signal.SIGKILL, leader_exited=True)
                else:
                    with self.assertRaises(PermissionError) as error:
                        machine_lock._signal_owned_group(child, signal.SIGKILL, leader_exited=True)
                    self.assertIs(error.exception, eperm)
                kill.assert_called_once_with(1234, signal.SIGKILL)
                census.assert_called_once_with(["/bin/ps", "-axo", "pid=,pgid=,stat="], text=True, timeout=5)
                child.wait.assert_not_called()

    def test_live_or_unknown_leader_and_non_darwin_eperm_fail_closed(self):
        child = mock.Mock(pid=1234, returncode=None)
        eperm = PermissionError(errno.EPERM, "not permitted")
        for platform, ended in [("darwin", False), ("linux", True)]:
            with self.subTest(platform=platform), mock.patch.object(machine_lock.sys, "platform", platform), mock.patch.object(machine_lock.os, "killpg", side_effect=eperm), mock.patch.object(machine_lock, "_child_completion", return_value=contextlib.nullcontext(lambda: ended)), mock.patch.object(machine_lock.subprocess, "check_output") as census:
                with self.assertRaises(PermissionError):
                    machine_lock._signal_owned_group(child, signal.SIGKILL)
                census.assert_not_called()
        with mock.patch.object(machine_lock.os, "killpg", side_effect=ProcessLookupError):
            machine_lock._signal_owned_group(child, signal.SIGKILL)
        child.returncode = 0
        with mock.patch.object(machine_lock.os, "killpg") as kill:
            with self.assertRaises(RuntimeError):
                machine_lock._signal_owned_group(child, signal.SIGKILL)
            kill.assert_not_called()

    def test_cancel_reaps_leader_after_final_zombie_eperm(self):
        child = mock.Mock(pid=1234, returncode=None)
        with mock.patch.object(machine_lock.sys, "platform", "darwin"), mock.patch.object(machine_lock.os, "killpg", side_effect=[None, PermissionError(errno.EPERM, "not permitted")]) as kill, mock.patch.object(machine_lock, "CANCEL_GRACE_SECONDS", 0), mock.patch.object(machine_lock, "_child_completion", return_value=contextlib.nullcontext(lambda: True)), mock.patch.object(machine_lock.subprocess, "check_output", return_value="1234 1234 Z\n"):
            machine_lock._stop_owned(child, signal.SIGTERM)
        self.assertEqual(kill.call_args_list, [mock.call(1234, signal.SIGTERM), mock.call(1234, signal.SIGKILL)])
        child.wait.assert_called_once_with()


if __name__ == "__main__":
    unittest.main()
