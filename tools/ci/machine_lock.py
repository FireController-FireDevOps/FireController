#!/usr/bin/env python3
"""Queue heavy local work (full test runs, pre-deploy checks, deploys) on one machine.

Several agents often share one development machine. Running two race suites or
a race suite and a deploy build at once starves both, and deadline-bound tests
then fail for reasons that have nothing to do with the change under test.
Heavy entry points take one user-wide exclusive lock and wait for it; the
holder is printed while waiting. See tools/ci/README.md#machine-lock.

    python3 tools/ci/machine_lock.py run -- make check-predeploy-steps
    python3 tools/ci/machine_lock.py status

Nested heavy steps started under the holder (for example go-tests.py inside
`make check-predeploy`) reuse its lock instead of waiting on themselves. CI
(CI=true) never takes the lock. FIRECONTROLLER_MACHINE_LOCK=off disables it.

HEAVY_JOB_RUNNER may name a command that this machine runs heavy work through,
for example to share one turn with other projects. It is optional and is taken
before this lock, never after it, so the two cannot block each other.
"""
import contextlib
import ctypes
import errno
import fcntl
import importlib.util
import json
import os
import re
import select
import shlex
import shutil
import signal
import socket
import stat
import subprocess
import sys
import threading
import time
from pathlib import Path

# Deploy and the isolated source-failure guard load this file by absolute
# path, including from Python -I. Resolve the trusted sibling the same way.
_settings_spec = importlib.util.spec_from_file_location(
    "fc_local_check_settings", Path(__file__).resolve().with_name("local_check_settings.py"))
_settings = importlib.util.module_from_spec(_settings_spec)
_settings_spec.loader.exec_module(_settings)
ENV_RUNNER = _settings.ENV_RUNNER

ENV_HOLDER = "FIRECONTROLLER_MACHINE_LOCK_HOLDER"
ENV_SWITCH = "FIRECONTROLLER_MACHINE_LOCK"
ENV_PATH = "FIRECONTROLLER_MACHINE_LOCK_PATH"
REPORT_SECONDS = 60
CANCEL_GRACE_SECONDS = 2
CHILD_POLL_SECONDS = 0.05


def cancellation_signals():
    # Preserve nohup and inherited ignored hangups. Windows has no SIGHUP.
    signals = (signal.SIGINT, signal.SIGTERM)
    if hasattr(signal, "SIGHUP") and signal.getsignal(signal.SIGHUP) != signal.SIG_IGN:
        signals += (signal.SIGHUP,)
    return signals


def lock_path():
    configured = os.environ.get(ENV_PATH, "").strip()
    if configured:
        return Path(configured).resolve()
    cache = os.environ.get("XDG_CACHE_HOME", "").strip() or str(Path.home() / ".cache")
    return (Path(cache) / "firecontroller" / "heavy-work.lock").resolve()


def disabled():
    return os.environ.get("CI", "").lower() == "true" or os.environ.get(ENV_SWITCH, "").lower() == "off"


def _parent_pid(pid):
    if sys.platform == "darwin":
        # macOS does not have procfs. Query the kernel's parent PID through
        # the system ps, not through PATH or another inherited environment value.
        try:
            parent = subprocess.run(
                ["/bin/ps", "-o", "ppid=", "-p", str(pid)],
                check=True, capture_output=True, text=True, timeout=2,
            ).stdout.strip()
            return int(parent) if parent.isascii() and parent.isdecimal() else 0
        except (OSError, subprocess.SubprocessError, ValueError):
            return 0
    try:
        stat = Path(f"/proc/{pid}/stat").read_text()
        return int(stat[stat.rindex(")") + 2:].split()[1])
    except (OSError, ValueError, IndexError):
        return 0


def _ancestors():
    pid, seen = os.getpid(), set()
    while pid > 1 and pid not in seen:
        seen.add(pid)
        pid = _parent_pid(pid)
    return seen


def _metadata_path(path):
    return path.with_name(path.name + ".json")


def _inherited(path):
    """True when an ancestor process holds this exact lock file."""
    value = os.environ.get(ENV_HOLDER, "")
    holder, _, held = value.partition(":")
    if not holder.isdigit() or held != str(path):
        return False
    return int(holder) in _ancestors()


def _describe(meta):
    try:
        info = json.loads(meta.read_text())
    except (OSError, ValueError):
        return "holder unknown (no metadata yet)"
    return "pid {pid} since {started} in {cwd}: {command}".format(**{k: info.get(k, "?") for k in ("pid", "started", "cwd", "command")})


def _runner(path=None):
    """The machine's own heavy-work command as a list, or None to go without one."""
    prefix = shlex.split(os.environ.get(ENV_RUNNER, ""))
    if not prefix or disabled() or _inherited(lock_path() if path is None else path):
        return None
    if not shutil.which(prefix[0]):
        print(f"{ENV_RUNNER} names a command that is not here ({prefix[0]}); continuing without it", file=sys.stderr, flush=True)
        return None
    return prefix


def _end_with_parent(holder_pid):
    """A killed holder must not leave its place in the queue behind (Linux only)."""
    if not sys.platform.startswith("linux"):
        return
    with contextlib.suppress(AttributeError, OSError):
        ctypes.CDLL(None).prctl(1, signal.SIGTERM)
    # Parent-death signals are not retroactive. If the holder disappeared
    # before prctl was armed, exit before executing the queued runner.
    if os.getppid() != holder_pid:
        os._exit(1)


def _watch_runner(read_fd, command, lease_fd=None):
    """Launch shim: keep group custody after an uncatchable holder exit.

    The holder alone owns the pipe's write end. The detached watcher is a
    member of this new session's group until it kills that group or is killed
    by normal holder cleanup. It cannot signal a reused process-group ID.
    The external runner keeps its original group-leader PID and sees no
    additional child to wait for.
    """
    if os.getpid() != os.getpgrp() or os.getpid() != os.getsid(0):
        raise RuntimeError("runner watchdog requires its own session")
    intermediate = os.fork()
    if intermediate == 0:
        try:
            # Establish dispositions before the detached watcher can race with
            # holder cleanup or the launcher can execute the external runner.
            for signum in cancellation_signals():
                signal.signal(signum, signal.SIG_IGN)
            if os.fork() != 0:
                os._exit(0)
            # Do not keep either runner stdio or the Popen error pipe open.
            for name in os.listdir("/dev/fd" if sys.platform == "darwin" else "/proc/self/fd"):
                fd = int(name)
                if fd not in (read_fd, lease_fd):
                    with contextlib.suppress(OSError):
                        os.close(fd)
            # EOF is permanent even if the holder PID is subsequently reused.
            while os.read(read_fd, 1):
                pass
        finally:
            # Never let a setup/read failure silently abandon group custody.
            try:
                # The supervisor may itself have been killed. Retain the
                # phase lease while stopping other groups in our session.
                _drain_session(os.getsid(0))
            finally:
                os.killpg(os.getpgrp(), signal.SIGKILL)
                os._exit(1)
    _, status = os.waitpid(intermediate, 0)
    if status != 0:
        raise RuntimeError("could not start runner watchdog")
    os.close(read_fd)
    if lease_fd is not None:
        os.close(lease_fd)
    os.execvp(command[0], command)


@contextlib.contextmanager
def _runner_turn(path):
    """Keep a turn while this process does the work itself, as deploy.py does."""
    prefix = _runner(path)
    if not prefix:
        yield None
        return
    holder_pid = os.getpid()
    signals = cancellation_signals()
    handlers = {signum: signal.getsignal(signum) for signum in signals}
    phase = "starting"
    interrupted = None
    lost = threading.Event()
    stop_monitor = threading.Event()
    completion_lock = threading.Lock()
    turn = None
    watch_read = watch_write = None
    failed_readiness = False

    def raise_interrupt(signum):
        if signum == signal.SIGINT:
            raise KeyboardInterrupt
        raise SystemExit(128 + signum)

    def interrupt(signum, _frame):
        nonlocal interrupted
        if interrupted is None:
            interrupted = signum
        # Do not interrupt Popen before it yields the group leader, or group
        # cleanup before it reaps that leader. Remember those signals instead.
        if phase == "active":
            raise_interrupt(signum)

    def prepare_runner():
        # The child must not inherit the holder's Python cancellation handler
        # before Linux's parent-death signal is armed.
        for signum in signals:
            signal.signal(signum, signal.SIG_DFL)
        _end_with_parent(holder_pid)

    def stop_turn(child):
        nonlocal phase
        phase = "cleanup"
        with contextlib.suppress(OSError):
            child.stdin.close()
        try:
            _stop_owned(child, signal.SIGTERM)
        finally:
            child.stdout.close()

    def runner_failure():
        status = turn.returncode
        return SystemExit(status if status is not None and status > 0 else 1)

    try:
        for signum in signals:
            signal.signal(signum, interrupt)
        if interrupted is not None:
            raise_interrupt(interrupted)
        command = [*prefix, "sh", "-c", "echo ready; exec cat"]
        if sys.platform.startswith("linux"):
            # Only the holder retains the non-inheritable write end. The shim
            # starts before the configured runner can fork any queue helpers.
            watch_read, watch_write = os.pipe()
            command = [sys.executable, str(Path(__file__).resolve()), "_watch_runner", str(watch_read), *command]
        owner = OwnedGroup(command, stop=stop_turn, stdin=subprocess.PIPE, stdout=subprocess.PIPE,
                           preexec_fn=prepare_runner, pass_fds=() if watch_read is None else (watch_read,))
        with owner.running():
            turn = owner.child
            if watch_read is not None:
                os.close(watch_read)
                watch_read = None
            phase = "active"
            if interrupted is not None:
                raise_interrupt(interrupted)

            def check_ended():
                with completion_lock:
                    if not lost.is_set():
                        try:
                            if owner.ended():
                                lost.set()
                        except OSError:
                            # Inability to prove a live turn is also a loss.
                            lost.set()
                    return lost.is_set()

            def require_turn():
                if check_ended():
                    raise SystemExit(1)

            def monitor():
                while not stop_monitor.is_set():
                    if check_ended():
                        # Interrupt only our own holder. The command catches
                        # SIGTERM and settles its owned workload group; a
                        # direct held() block unwinds through our handler.
                        os.kill(holder_pid, signal.SIGTERM)
                        return
                    stop_monitor.wait(CHILD_POLL_SECONDS)

            # A runner can exit with descendants still holding stdout, even
            # midway through the handshake. Check its status between reads.
            ready = b"ready\n"
            received = bytearray()
            while len(received) < len(ready):
                require_turn()
                if not select.select([turn.stdout], [], [], CHILD_POLL_SECONDS)[0]:
                    continue
                chunk = os.read(turn.stdout.fileno(), len(ready) - len(received))
                received.extend(chunk)
                if not chunk or not ready.startswith(received):
                    failed_readiness = True
                    raise SystemExit(1)

            require_turn()
            watcher = threading.Thread(target=monitor, name="machine-lock-runner", daemon=True)
            with _settings.consumed_runner():
                try:
                    def begin_drain():
                        nonlocal phase
                        phase = "cleanup"

                    watcher.start()
                    yield require_turn, begin_drain
                finally:
                    phase = "cleanup"
                    stop_monitor.set()
                    if watcher.ident is not None:
                        watcher.join()
                    check_ended()
            if lost.is_set():
                raise SystemExit(1)
            # EOF gives the runner a chance to report its own status. Even a
            # clean runner uses stop_turn to settle its background helpers.
            turn.stdin.close()
            deadline = time.monotonic() + CANCEL_GRACE_SECONDS
            while not (completed := owner.ended()):
                remaining = deadline - time.monotonic()
                if remaining <= 0:
                    break
                time.sleep(min(CHILD_POLL_SECONDS, remaining))
        if not completed or turn.returncode != 0:
            raise runner_failure()
        if interrupted is not None:
            raise_interrupt(interrupted)
    except SystemExit:
        if turn is not None and (failed_readiness or lost.is_set()):
            raise runner_failure()
        raise
    finally:
        phase = "cleanup"
        for fd in (watch_read, watch_write):
            if fd is not None:
                os.close(fd)
        for signum, handler in handlers.items():
            signal.signal(signum, handler)


class MachineTurn(contextlib.ExitStack):
    """Keep handlers through unlock and lend the actual lock to watchdogs."""
    lock_fd = None


@contextlib.contextmanager
def held(label, out=sys.stderr, *, path=None, turn=True):
    """Hold the machine lock for the duration of the block, waiting as long as needed.

    turn=False is for a moment's read: it excludes other holders without
    queueing for the machine's heavy-work command."""
    path = lock_path() if path is None else Path(path).resolve()
    if disabled() or _inherited(path):
        yield
        return
    with _runner_turn(path) if turn else contextlib.nullcontext() as runner:
        # A supervised command installs its handlers only once admitted.
        # Restore them after _locked drains every phase and releases the lock,
        # but before the external runner restores its own original handlers.
        require_turn, begin_drain = runner or (None, None)
        with MachineTurn() as after_unlock, _locked(path, label, out) as lock_fd:
            after_unlock.lock_fd = lock_fd
            try:
                if require_turn is not None:
                    require_turn()
                yield after_unlock
            finally:
                # A direct holder still has the runner's raising handler.
                # Remember cancellation throughout the blocking phase drain.
                if begin_drain is not None:
                    begin_drain()


@contextlib.contextmanager
def _locked(path, label, out):
    path.parent.mkdir(parents=True, exist_ok=True)
    meta = _metadata_path(path)
    with contextlib.ExitStack() as after_unlock, open(path, "a+") as handle:
        try:
            fcntl.flock(handle, fcntl.LOCK_EX | fcntl.LOCK_NB)
        except BlockingIOError:
            started = time.monotonic()
            print(f"machine lock busy, waiting: {_describe(meta)}", file=out, flush=True)
            while True:
                try:
                    fcntl.flock(handle, fcntl.LOCK_EX | fcntl.LOCK_NB)
                    break
                except BlockingIOError:
                    time.sleep(2)
                    waited = int(time.monotonic() - started)
                    if waited and waited % REPORT_SECONDS < 2:
                        print(f"machine lock still busy after {waited}s: {_describe(meta)}", file=out, flush=True)
            print(f"machine lock acquired after {int(time.monotonic() - started)}s", file=out, flush=True)
        info = {"pid": os.getpid(), "started": time.strftime("%Y-%m-%dT%H:%M:%SZ", time.gmtime()), "cwd": os.getcwd(), "command": label}
        temp = meta.with_suffix(".json.tmp")
        temp.write_text(json.dumps(info) + "\n")
        temp.replace(meta)
        # This turn's metadata has a fresh inode. A nested phase watchdog
        # keeps a shared lock on it through group cleanup, even if the outer
        # group kills the phase supervisor during its grace period.
        with meta.open("r+") as phases:
            previous = os.environ.get(ENV_HOLDER)
            os.environ[ENV_HOLDER] = f"{os.getpid()}:{path}"
            try:
                # Closing this descriptor releases the flock only after the
                # last watchdog closes its copy. Never explicitly unlock it.
                yield handle.fileno()
            finally:
                # Direct held() callers without an external runner may have
                # already restored the workload's temporary signal handlers.
                # Defer any further cancellation until the phase leases drain
                # and the actual lock descriptor has closed.
                after_unlock.enter_context(_defer_drain_cancellation())
                if previous is None:
                    os.environ.pop(ENV_HOLDER, None)
                else:
                    os.environ[ENV_HOLDER] = previous
                fcntl.flock(phases, fcntl.LOCK_EX)
                with contextlib.suppress(OSError):
                    if os.path.samestat(meta.stat(), os.fstat(phases.fileno())):
                        meta.unlink()


@contextlib.contextmanager
def _child_completion(pid):
    """Report exit without reaping the group leader."""
    waitid = getattr(os, "waitid", None)
    if waitid is not None:
        yield lambda: waitid(os.P_PID, pid, os.WEXITED | os.WNOHANG | os.WNOWAIT) is not None
        return
    # macOS Python before 3.13 has kqueue but no os.waitid.
    with select.kqueue() as queue:
        event = select.kevent(
            pid, filter=select.KQ_FILTER_PROC,
            flags=select.KQ_EV_ADD | select.KQ_EV_ONESHOT,
            fflags=select.KQ_NOTE_EXIT,
        )
        try:
            queue.control([event], 0, 0)
        except ProcessLookupError:
            # Our only child may already have exited. We never reaped it.
            yield lambda: True
        else:
            yield lambda: bool(queue.control(None, 1, 0))


def _darwin_group_only_zombies(pid):
    """Prove the unreaped leader's group has no live processes after EPERM."""
    try:
        listing = subprocess.check_output(["/bin/ps", "-axo", "pid=,pgid=,stat="], text=True, timeout=5)
        leader = False
        for line in listing.splitlines():
            if not line.strip():
                continue
            process, group, state = line.split()
            process, group = int(process), int(group)
            if group != pid:
                continue
            if not state.startswith("Z"):
                return False
            if process == pid:
                leader = True
        # Do not infer an empty or unreadable process listing proves exit.
        return leader
    except (OSError, subprocess.SubprocessError, ValueError):
        return False


def _signal_owned_group(child, signum, *, leader_exited=False):
    """Signal only an unreaped owned group, tolerating Darwin zombie EPERM."""
    if child.returncode is not None:
        raise RuntimeError("cannot signal a reaped owned group")
    try:
        os.killpg(child.pid, signum)
    except ProcessLookupError:
        pass
    except PermissionError as error:
        # Darwin can return EPERM when only zombies remain. A live leader or
        # any live member must still surface the actual signaling failure.
        if error.errno != errno.EPERM or sys.platform != "darwin" or child.returncode is not None:
            raise
        if not leader_exited:
            try:
                with _child_completion(child.pid) as ended:
                    leader_exited = ended()
            except OSError:
                raise error
        if not leader_exited or not _darwin_group_only_zombies(child.pid):
            raise


def _session_members(sid):
    """Find live members even if they changed process group or were orphaned."""
    if sys.platform.startswith("linux"):
        for entry in os.listdir("/proc"):
            if not entry.isdecimal():
                continue
            pid = int(entry)
            try:
                if os.getsid(pid) != sid:
                    continue
                state = Path("/proc", entry, "stat").read_bytes().rsplit(b") ", 1)[1]
                if not state.startswith((b"Z", b"X")):
                    yield pid
            except (FileNotFoundError, ProcessLookupError):
                continue
    else:
        listing = subprocess.check_output(["/bin/ps", "-axo", "pid=,pgid=,stat="], text=True, timeout=5)
        for line in listing.splitlines():
            process, _, state = line.split()
            pid = int(process)
            with contextlib.suppress(ProcessLookupError):
                if pid > 1 and not state.startswith("Z") and os.getsid(pid) == sid:
                    yield pid


def _kill_member(pid, sid):
    if hasattr(os, "pidfd_open") and hasattr(signal, "pidfd_send_signal"):
        try:
            fd = os.pidfd_open(pid)
            try:
                if os.getsid(pid) == sid:
                    signal.pidfd_send_signal(fd, signal.SIGKILL)
                return
            finally:
                os.close(fd)
        except OSError as error:
            if error.errno != errno.ENOSYS:
                raise
    # macOS and older kernels have no pidfds. Recheck the session directly
    # before signalling and never reuse a group ID from an earlier scan.
    if os.getsid(pid) == sid:
        os.kill(pid, signal.SIGKILL)


def _drain_session(sid, timeout=None):
    # The unreaped leader pins the session ID. A Go test can put a fixture
    # in its own group with Setpgid, so killing just the first group misses
    # it. Recheck after opening the pidfd and rescan for forks during exit.
    deadline = None if timeout is None else time.monotonic() + timeout
    # A fork can land after the directory listing but before its parent
    # exits. Confirm an empty pass with a fresh listing.
    empty = False
    while True:
        members = [pid for pid in _session_members(sid) if pid > 1 and pid != os.getpid()]
        if not members and empty:
            return
        empty = not members
        if deadline is not None and time.monotonic() >= deadline:
            raise subprocess.TimeoutExpired(f"draining session {sid}", timeout)
        for pid in members:
            with contextlib.suppress(ProcessLookupError):
                _kill_member(pid, sid)
        if members:
            time.sleep(0.01)


def _reap_owned(child):
    """Finish a normally exited leader's group while its PID is still ours."""
    _signal_owned_group(child, signal.SIGKILL, leader_exited=True)
    _drain_session(child.pid)
    return child.wait()


def _stop_owned(child, signum, *, grace=None, timeout=None, drain_phase=None):
    if child.returncode is not None:
        return
    _signal_owned_group(child, signum)
    # Keep the leader unreaped even when it exits before its descendants.
    time.sleep(CANCEL_GRACE_SECONDS if grace is None else grace)
    if drain_phase is not None:
        drain_phase()
    _signal_owned_group(child, signal.SIGKILL)
    _drain_session(child.pid, timeout)
    if timeout is None:
        child.wait()
    else:
        child.wait(timeout=timeout)


class OwnedGroup:
    """The sole owner of a new session, including while readiness is pending.

    Install the caller's signal recorder before entering. Never poll/wait the
    Popen directly. Only an observed and accepted exit skips graceful stop.
    """
    def __init__(self, command, *, stop=None, drain_phase=None, **options):
        self.drain_phase = drain_phase
        self.command = command
        self.options = options
        self.stop = stop or (lambda child: _stop_owned(child, signal.SIGTERM))
        self.exited = self.accepted = False

    @contextlib.contextmanager
    def running(self):
        if hasattr(self, "child"):
            raise RuntimeError("a group owner cannot be reused")
        self.child = subprocess.Popen(self.command, start_new_session=True, **self.options)
        try:
            with _child_completion(self.child.pid) as self._observe:
                yield self
        except BaseException:
            self.stop(self.child)
            raise
        else:
            if self.accepted:
                if self.drain_phase is not None:
                    self.drain_phase()
                self.status = _reap_owned(self.child)
            else:
                self.stop(self.child)

    def ended(self):
        # kqueue delivers a one-shot event on older macOS.
        if not self.exited:
            self.exited = self._observe()
        return self.exited

    def accept_exit(self):
        if not self.exited:
            raise RuntimeError("cannot accept an unobserved child exit")
        self.accepted = True


def run_group(command, interrupted, *, drain_phase=None, **options):
    """A workload with no handshake or provider checks."""
    def cancel(child):
        signum = interrupted() or signal.SIGTERM
        if drain_phase is not None:
            _stop_owned(child, signum, drain_phase=drain_phase)
        else:
            _stop_owned(child, signum)

    with OwnedGroup(command, stop=cancel, drain_phase=drain_phase, **options).running() as group:
        while not interrupted() and not group.ended():
            time.sleep(CHILD_POLL_SECONDS)
        signum = interrupted()
        if not signum:
            group.accept_exit()
    return 128 + signum if signum else group.status


def _make_jobserver_fds(command):
    """Keep only an inherited anonymous jobserver pipe from recursive make.

    Linux procfs verifies both endpoints against the parent make. On other
    systems leave numeric jobservers to make's existing serial fallback.
    """
    if not sys.platform.startswith("linux") or Path(command[0]).name not in {"make", "gmake"}:
        return ()
    flags = re.findall(r"(?:^|\s)--jobserver-(?:auth|fds)=([^\s]+)", os.environ.get("MAKEFLAGS", ""))
    if len(flags) != 1:
        return ()
    pair = re.fullmatch(r"([0-9]{1,10}),([0-9]{1,10})", flags[0])
    if pair is None:  # Named FIFO jobservers don't need inherited descriptors.
        return ()
    read_fd, write_fd = map(int, pair.groups())
    if not (3 <= read_fd < 2**31 and 3 <= write_fd < 2**31) or read_fd == write_fd:
        return ()
    executable = shutil.which(command[0])
    parent = Path("/proc") / str(os.getppid())
    try:
        if not executable or not (parent / "exe").samefile(executable):
            return ()
        read_stat = os.fstat(read_fd)
        write_stat = os.fstat(write_fd)
        if not (
            stat.S_ISFIFO(read_stat.st_mode)
            and stat.S_ISFIFO(write_stat.st_mode)
            and read_stat.st_ino
            and os.path.samestat(read_stat, write_stat)
        ):
            return ()
        pipe = f"pipe:[{read_stat.st_ino}]"
        for fd, access in ((read_fd, os.O_RDONLY), (write_fd, os.O_WRONLY)):
            if (
                not os.get_inheritable(fd)
                or fcntl.fcntl(fd, fcntl.F_GETFL) & os.O_ACCMODE != access
                or os.readlink(parent / "fd" / str(fd)) != pipe
            ):
                return ()
    except (OSError, ValueError):
        return ()
    return read_fd, write_fd



def run_held(command, *, env=None):
    """Run an owned workload while the caller retains its existing machine turn."""
    path = lock_path()
    if not _inherited(path) or os.environ[ENV_HOLDER] == f"{os.getpid()}:{path}":
        return _run_owned(command, env=env)

    # Keep per-phase cleanup on normal exit. If the ancestor escalates
    # first, pipe EOF tells the phase watchdog to kill its own group.
    with _metadata_path(path).open() as lease:
        fcntl.flock(lease, fcntl.LOCK_SH | fcntl.LOCK_NB)
        if (not os.path.samestat(os.fstat(lease.fileno()), _metadata_path(path).stat())
                or str(json.load(lease)["pid"]) != os.environ[ENV_HOLDER].partition(":")[0]):
            raise RuntimeError("machine turn ended before phase admission")
        with watched_command(command, lease.fileno()) as (shim, fds, drain):
            return _run_owned(shim, fds, env=env, drain_phase=drain)


@contextlib.contextmanager
def watched_command(command, lease_fd):
    """Transfer a copy of the lease at spawn, before the workload can start."""
    supervisor, watcher = socket.socketpair()
    with supervisor, watcher:
        def drain_phase():
            # Signal EOF and wait for the watchdog to finish draining
            # before killing its group. If this supervisor dies anywhere
            # in the handoff, the watchdog still owns the shared lease.
            watcher.close()
            supervisor.shutdown(socket.SHUT_WR)
            supervisor.recv(1)

        shim = [sys.executable, str(Path(__file__).resolve()), "_watch_phase",
                str(watcher.fileno()), str(lease_fd), *command]
        yield shim, (watcher.fileno(), lease_fd), drain_phase


@contextlib.contextmanager
def _record_cancellation():
    """Remember the first signal without interrupting group or lock cleanup."""
    interrupted = None

    def remember_signal(signum, _frame):
        nonlocal interrupted
        if interrupted is None:
            interrupted = signum

    signals = cancellation_signals()
    handlers = {signum: signal.getsignal(signum) for signum in signals}
    try:
        for signum in signals:
            signal.signal(signum, remember_signal)
        yield lambda: interrupted
    finally:
        for signum, handler in handlers.items():
            signal.signal(signum, handler)


@contextlib.contextmanager
def _defer_drain_cancellation():
    """Restore and notify the prior handler only after the lock is released."""
    handlers = {signum: signal.getsignal(signum) for signum in cancellation_signals()}
    with _record_cancellation() as interrupted:
        yield
    if (signum := interrupted()) is not None:
        handler = handlers[signum]
        if handler == signal.SIG_DFL:
            raise SystemExit(128 + signum)
        if callable(handler):
            handler(signum, None)


def _run_owned(command, pass_fds=(), *, env=None, drain_phase=None):
    with _record_cancellation() as interrupted:
        if interrupted() is not None:
            return 128 + interrupted()
        status = run_group(command, interrupted, pass_fds=pass_fds, env=env, drain_phase=drain_phase)
    return 128 + interrupted() if interrupted() is not None else status


def main(argv):
    if argv[:1] == ["_watch_phase"]:
        _watch_runner(int(argv[1]), argv[3:], int(argv[2]))
        raise AssertionError("phase exec returned")
    if argv[:1] == ["_watch_runner"] and sys.platform.startswith("linux"):
        _watch_runner(int(argv[1]), argv[2:])
        raise AssertionError("runner exec returned")
    if argv[:1] == ["status"]:
        path = lock_path()
        meta = _metadata_path(path)
        with open(path, "a+") if path.parent.exists() else contextlib.nullcontext() as handle:
            if handle is None:
                print("free")
                return 0
            try:
                fcntl.flock(handle, fcntl.LOCK_EX | fcntl.LOCK_NB)
                print("free")
            except BlockingIOError:
                print("held: " + _describe(meta))
        return 0
    if argv[:1] != ["run"] or "--" not in argv or argv.index("--") + 1 >= len(argv):
        print(__doc__, file=sys.stderr)
        return 2
    command = argv[argv.index("--") + 1:]
    # Inspect inherited descriptors before any lock/runner file can reuse one.
    pass_fds = _make_jobserver_fds(command)
    path = None if disabled() else lock_path()
    if path is None or _inherited(path):
        return subprocess.run(command, pass_fds=pass_fds).returncode
    # Keep the verified recursive-Make descriptors in this process. A
    # forking external runner would break the original parent identity.
    with held(" ".join(command), path=path) as after_unlock:
        interrupted = after_unlock.enter_context(_record_cancellation())
        if interrupted() is not None:
            return 128 + interrupted()
        status = run_group(command, interrupted, pass_fds=pass_fds)
    return 128 + interrupted() if interrupted() is not None else status


if __name__ == "__main__":
    sys.exit(main(sys.argv[1:]))
