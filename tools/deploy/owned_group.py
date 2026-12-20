"""Own one process group, launched with start_new_session=True, until it is empty.

The leader stays unreaped (waitid with WNOWAIT) until every other member has
exited. While it is unreaped its PID, and so the group ID, cannot be reused,
so signalling the group can only reach processes this owner launched.

wait() attempts settlement before returning or propagating an error. Only
successful settlement confirms that the group is empty; an Unsettled error
may leave members running. During Ctrl-C or exit, Unsettled may instead be
the cause of the propagated exception. Returning or raising from wait()
alone is not proof that it is safe to release a caller's lease.
"""

import contextlib
import os
import signal
import subprocess
import threading
import time


class Cancelled(Exception):
    pass


class Unsettled(Exception):
    """The group did not empty, or the leader could not be reaped."""


class Interrupt:
    def __init__(self):
        self.received = False

    def pending(self):
        return self.received


@contextlib.contextmanager
def deferred_interrupt():
    """Record Ctrl-C instead of raising it, so launch and settlement finish.

    Pass the yielded Interrupt's pending as wait()'s cancelled. Ctrl-C is
    raised as KeyboardInterrupt only when the block ends, after the group has
    settled. Errors other than Cancelled keep propagating unchanged. Only the
    default handler in the main thread is replaced; otherwise this defers
    nothing.
    """
    interrupt = Interrupt()
    if (threading.current_thread() is not threading.main_thread()
            or signal.getsignal(signal.SIGINT) is not signal.default_int_handler):
        yield interrupt
        return

    def record(signum, frame):
        interrupt.received = True

    signal.signal(signal.SIGINT, record)
    try:
        yield interrupt
    except Cancelled as error:
        if interrupt.received:
            raise KeyboardInterrupt() from error
        raise
    finally:
        signal.signal(signal.SIGINT, signal.default_int_handler)
    if interrupt.received:
        raise KeyboardInterrupt()


def require_waitable_child():
    """Only the default SIGCHLD disposition preserves exclusive wait ownership."""
    if signal.getsignal(signal.SIGCHLD) != signal.SIG_DFL:
        raise Unsettled("owned child requires a waitable SIGCHLD disposition")


def leader_exited(process):
    observed = os.waitid(os.P_PID, process.pid, os.WEXITED | os.WNOHANG | os.WNOWAIT)
    return observed is not None


def running_members(pgid):
    """Report whether any member of group pgid still has running work.

    A zombie thread-group leader may still have other threads. Only a verified
    lone zombie has no live threads; uncertain inventory cannot prove emptiness.
    """
    try:
        entries = os.listdir("/proc")
    except OSError as error:
        raise Unsettled("process table unavailable") from error
    for entry in entries:
        if not entry.isdigit():
            continue
        try:
            with open(f"/proc/{entry}/stat", "rb") as stat:
                raw = stat.read()
        except (FileNotFoundError, ProcessLookupError):
            continue  # exited while scanning
        except OSError as error:
            raise Unsettled("process entry unreadable: " + entry) from error
        head, close, tail = raw.rpartition(b")")
        fields = tail.split()
        if not close or len(fields) < 3 or not fields[2].lstrip(b"-").isdigit():
            raise Unsettled("process entry malformed: " + entry)
        if int(fields[2]) != pgid:
            continue
        if fields[0] == b"Z":
            # /proc/PID/stat field 20 is num_threads. The suffix starts
            # at field 3, so it is index 17 after the parenthesized name.
            threads = fields[17] if len(fields) > 17 else b""
            if not threads.isdigit() or threads.startswith(b"0"):
                raise Unsettled("process entry thread count uncertain: " + entry)
            if threads != b"1":
                return True
        elif fields[0] != b"X":
            return True
    return False


def settle(process, grace=1.0, *, settle_observer=None):
    """Stop any remaining members, then reap the leader. Return its exit code."""
    if process.returncode is not None:
        if settle_observer is not None:
            raise Unsettled("leader was reaped before the owned foreground observer settled")
        return process.returncode  # reaped already: never signal by number
    try:
        leader_exited(process)
    except ChildProcessError as error:
        raise Unsettled("leader is no longer this owner's child") from error
    try:
        os.killpg(process.pid, signal.SIGKILL)
    except ProcessLookupError:
        pass
    deadline = time.monotonic() + grace
    if settle_observer is not None and not settle_observer(deadline):
        raise Unsettled("owned foreground observer did not settle")
    while running_members(process.pid) or not leader_exited(process):
        if time.monotonic() >= deadline:
            raise Unsettled("process group did not stop")
        time.sleep(.01)
    _, status = os.waitpid(process.pid, 0)
    process.returncode = os.waitstatus_to_exitcode(status)
    return process.returncode


def wait(process, timeout=None, cancelled=lambda: False, grace=1.0, *, settle_observer=None):
    """Wait for the leader, then settle the group.

    Return (exit code, whether other members were still running when the
    leader exited). Those members are stopped before this returns.
    """
    deadline = None if timeout is None else time.monotonic() + timeout
    observer = {} if settle_observer is None else {"settle_observer": settle_observer}
    try:
        while True:
            if cancelled():
                raise Cancelled()
            exited = leader_exited(process)
            # An exit first observed after the deadline does not count.
            if deadline is not None and time.monotonic() >= deadline:
                raise subprocess.TimeoutExpired(process.args, timeout)
            if exited:
                break
            time.sleep(.01)
        if cancelled():
            raise Cancelled()
        left = running_members(process.pid)
    except BaseException as error:
        try:
            settle(process, grace, **observer)
        except Unsettled as unsettled:
            if isinstance(error, Exception):
                raise unsettled from error
            raise error from unsettled  # Ctrl-C and exit keep propagating
        raise
    return settle(process, grace, **observer), left
