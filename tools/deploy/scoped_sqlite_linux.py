"""Linux x86-64 disposable-fixture write observer (never used by production).

Run from a dedicated tracer process, not the runner's reaper. This module
requests no credentials or new kernel policy; an unavailable attach refuses.
"""
from dataclasses import dataclass
import ctypes
import errno
import os
import signal
import time

from scoped_sqlite_trace import WriteObservation

_PTRACE_SEIZE = 0x4206
_PTRACE_INTERRUPT = 0x4207
_PTRACE_CONT = 7
_PTRACE_SYSCALL = 24
_PTRACE_GET_SYSCALL_INFO = 0x420E
_PTRACE_DETACH = 17
_INTERRUPT_STOP = (signal.SIGTRAP, 128)
_SYSCALL_STOP = (signal.SIGTRAP | 0x80, 0)
_REFUSAL_DELIVERY_SIGNALS = {signal.SIGURG, signal.SIGTERM, signal.SIGINT, signal.SIGHUP, signal.SIGQUIT}
_WAIT_ALL_THREADS = 0x40000000
_AUDIT_ARCH_X86_64 = 0xC000003E
_WRITES = {1: "write", 18: "pwrite64", 20: "writev", 296: "pwritev", 328: "pwritev2"}


class ScopeRefused(RuntimeError):
    """Trace did not establish qualified fixture write evidence."""


class _ConsumedStopDeadlineExpired(ScopeRefused):
    """A stop was consumed too late for qualification, but is still owned."""


class _SyscallInfo(ctypes.Structure):
    _fields_ = [
        ("op", ctypes.c_ubyte), ("pad", ctypes.c_ubyte * 3),
        ("arch", ctypes.c_uint32), ("ip", ctypes.c_uint64),
        ("sp", ctypes.c_uint64), ("payload", ctypes.c_int64 * 8),
    ]


class LinuxFixtureTraceOS:
    """Thin direct syscalls; no policy setup and no reads of tracee buffers."""

    def __init__(self, tid):
        if os.uname().machine != "x86_64":
            raise ScopeRefused("fixture syscall ABI is unavailable")
        self.tid = tid
        self.stopped = None
        self.terminal_observed = False
        self.libc = ctypes.CDLL(None, use_errno=True)
        self.libc.ptrace.restype = ctypes.c_long
        self.libc.ptrace.argtypes = [
            ctypes.c_uint, ctypes.c_int, ctypes.c_void_p, ctypes.c_void_p
        ]

    def _ptrace(self, code, addr=0, data=0):
        result = self.libc.ptrace(code, self.tid, addr, data)
        if result == -1:
            raise ScopeRefused(f"fixture syscall observer unavailable (errno {ctypes.get_errno()})")
        return result

    def attach(self):
        self._ptrace(_PTRACE_SEIZE, data=1)  # PTRACE_O_TRACESYSGOOD

    def interrupt(self):
        self._ptrace(_PTRACE_INTERRUPT)

    def resume(self, deliver=0):
        self._ptrace(_PTRACE_SYSCALL, data=deliver)
        self.stopped = None

    def detach(self, *, deliver=0):
        if self.stopped is None:
            raise ScopeRefused("fixture detach requires an observed stop")
        self._ptrace(_PTRACE_DETACH, data=deliver)
        self.stopped = None

    def require_interrupt_stop(self, deadline, check_identity=lambda: None, *, check_cancelled=None):
        while True:
            stop = self.wait_stop(deadline, check_cancelled=check_cancelled)
            if stop == _INTERRUPT_STOP:
                return
            if stop != (signal.SIGURG, 0):
                raise ScopeRefused("disposable trace could not establish its interrupt stop")
            check_identity()
            if time.monotonic() >= deadline:
                raise ScopeRefused("fixture syscall observation deadline expired")
            # Preserve Go's delivery without introducing syscall stops before arming.
            self._ptrace(_PTRACE_CONT, data=signal.SIGURG)
            self.stopped = None
            self.interrupt()

    def detach_after_refusal(self, deadline):
        if self.stopped is None:
            self.interrupt()
            try:
                self.wait_stop(deadline)
            except _ConsumedStopDeadlineExpired:
                # Refusal cleanup can use the already-consumed stop below.
                pass
        if self.stopped in (_INTERRUPT_STOP, _SYSCALL_STOP):
            deliver = 0
        elif self.stopped is not None and self.stopped[1] == 0 and self.stopped[0] in _REFUSAL_DELIVERY_SIGNALS:
            # SEIZE reports group stops as events, not event-zero deliveries.
            deliver = self.stopped[0]
        else:
            raise ScopeRefused("disposable trace could not establish its interrupt stop or a verified recovery stop")
        self.detach(deliver=deliver)

    def confirm_terminal(self, deadline):
        """After owner group-stop, collect only this existing nonleader wait."""
        if getattr(self, "terminal_observed", False):
            return True
        while time.monotonic() < deadline:
            try:
                tid, status = os.waitpid(self.tid, os.WNOHANG | _WAIT_ALL_THREADS)
            except OSError:
                return False
            if tid == self.tid and (os.WIFEXITED(status) or os.WIFSIGNALED(status)):
                self.terminal_observed = True
                self.stopped = None
                return True
            time.sleep(0.001)
        return False

    def wait_stop(self, deadline, *, check_cancelled=None):
        while time.monotonic() < deadline:
            if check_cancelled is not None:
                check_cancelled()
            try:
                tid, status = os.waitpid(self.tid, os.WNOHANG | _WAIT_ALL_THREADS)
            except ChildProcessError as exc:
                raise ScopeRefused("fixture task is no longer traceable") from exc
            if tid:
                if not os.WIFSTOPPED(status):
                    if tid == self.tid and (os.WIFEXITED(status) or os.WIFSIGNALED(status)):
                        self.terminal_observed = True
                        self.stopped = None
                    raise ScopeRefused("fixture task exited during observation")
                self.stopped = os.WSTOPSIG(status), status >> 16
                if check_cancelled is not None:
                    check_cancelled()
                if time.monotonic() >= deadline:
                    raise _ConsumedStopDeadlineExpired("fixture syscall observation deadline expired")
                return self.stopped
            time.sleep(0.001)
        raise ScopeRefused("fixture syscall observation deadline expired")

    def info(self):
        info = _SyscallInfo()
        size = self._ptrace(
            _PTRACE_GET_SYSCALL_INFO, ctypes.sizeof(info), ctypes.addressof(info)
        )
        if size < 24 or info.arch != _AUDIT_ARCH_X86_64:
            raise ScopeRefused("fixture syscall ABI differs")
        if info.op == 1 and size >= 80:
            return "entry", info.payload[0], info.payload[1]
        if info.op == 2 and size >= 33:
            return "exit", info.payload[0], info.payload[1] & 0xFF
        raise ScopeRefused("fixture syscall observation incomplete")


@dataclass
class TraceStopCounts:
    stops: int = 0
    paired_writes: int = 0
    sigurg: int = 0

    def summary(self):
        return f"stops={self.stops}, paired writes={self.paired_writes}, SIGURG={self.sigurg}"


def observe_capacity_stop(ops, *, tid, birth, check_identity, pin_descriptor,
                          deadline, max_stops=4096, entry_pending=False, counts=None,
                          check_cancelled=None):
    """Observe from an already attached/armed trace stop with bounded work.

    check_identity verifies the original independently held pidfd, owner
    birth, exact executable and lease. pin_descriptor independently checks
    the live descriptor inode/device belongs to the selected fixture WAL/temp.
    entry_pending is only for a verified interruption in a syscall already
    entered before the observation window; its lone exit cannot prove anything.
    """
    pending = None
    deliver = 0
    start = time.monotonic()
    counts = TraceStopCounts() if counts is None else counts

    def progress():
        return f"elapsed={time.monotonic() - start:.3f}s, {counts.summary()}"

    for _ in range(max_stops):
        check_identity()
        if time.monotonic() >= deadline:
            raise ScopeRefused(f"fixture syscall observation deadline expired ({progress()})")
        ops.resume(deliver)
        deliver = 0
        try:
            stop = (ops.wait_stop(deadline) if check_cancelled is None
                    else ops.wait_stop(deadline, check_cancelled=check_cancelled))
            stopsig, event = stop
        except ScopeRefused as exc:
            raise ScopeRefused(f"fixture syscall wait refused ({progress()})") from exc
        counts.stops += 1
        if event == 0 and stopsig == signal.SIGURG and pending is None:
            # Go uses SIGURG for asynchronous preemption. This non-stopping
            # signal with no ptrace event is a delivery stop, not a syscall.
            # Re-deliver it unchanged on the next checked, bounded resume.
            counts.sigurg += 1
            deliver = stopsig
            continue
        if event != 0 or stopsig != (signal.SIGTRAP | 0x80):
            raise ScopeRefused(
                f"unexpected signal during fixture observation (signal={stopsig}, event={event})"
            )
        check_identity()
        stage, first, second = ops.info()
        if stage == "entry":
            if pending is not None:
                raise ScopeRefused("unpaired fixture syscall entry")
            entry_pending = False
            pending = (first, second)
            continue
        if pending is None:
            if entry_pending:
                entry_pending = False
                continue
            raise ScopeRefused("unpaired fixture syscall return")
        syscall, fd = pending
        pending = None
        if syscall not in _WRITES:
            continue
        counts.paired_writes += 1
        if not second or first not in (-errno.ENOSPC, -errno.EDQUOT):
            continue
        dev, ino = pin_descriptor(fd)
        check_identity()
        observed_ns = time.monotonic_ns()
        if observed_ns >= deadline * 1_000_000_000:
            raise ScopeRefused(f"fixture syscall observation budget exhausted ({progress()})")
        return WriteObservation(
            tid, birth, observed_ns, dev, ino, _WRITES[syscall], -1, -first
        )
    raise ScopeRefused(f"fixture syscall observation budget exhausted ({progress()})")
