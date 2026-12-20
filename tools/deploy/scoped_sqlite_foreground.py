"""Qualification-only adapter around the unchanged foreground owner/reaper."""
from contextlib import contextmanager
import os
from pathlib import Path
import time
from unittest.mock import patch


def _safe_observer_refusal(failure):
    from scoped_sqlite_linux import ScopeRefused

    if not isinstance(failure, ScopeRefused):
        return type(failure).__name__
    cause = failure.__cause__
    inner = f"; cause={cause}" if isinstance(cause, ScopeRefused) else ""
    counters = getattr(failure, "stop_counts", "")
    cleanup = getattr(failure, "detach_refusal", "")
    return f"{failure}{inner}{counters}{cleanup}"


def _retain_observer_diagnostic(failure: BaseException, *, attach_to: BaseException | None = None) -> None:
    # The owner has already been called; exception notes need no pipe I/O.
    try:
        target = failure if attach_to is None else attach_to
        target.add_note("Disposable foreground observer refused: " + _safe_observer_refusal(failure))
    except Exception:
        pass


@contextmanager
def foreground_trace_hook(operation, *, private_work, observe, record_owner=None):
    """Observe only the launched owner's exact Popen; always delegate reaping.

    The observer receives a live pidfd, an absolute deadline, and cancellation. A
    successful observation must detach before returning; no tracer is
    installed in the general rehearsal operation.
    """
    private_work = Path(private_work)
    if not private_work.is_absolute() or private_work.resolve() != private_work:
        raise ValueError("noncanonical disposable foreground root")
    original = operation.wait_foreground
    results = []
    invoked = False

    def wait(process, timeout, cancelled):
        nonlocal invoked
        end = time.monotonic() + timeout
        failure = None
        try:
            if invoked or cancelled():
                raise RuntimeError("no eligible disposable foreground launch")
            invoked = True
            if process.pid <= 0 or os.getpgid(process.pid) != process.pid:
                raise RuntimeError("unexpected disposable foreground session owner")
            if record_owner is not None:
                record_owner(process)
            pidfd = os.pidfd_open(process.pid)
            try:
                # Reserve time for the unchanged owner to retire and reap the process.
                observer_deadline = min(end - 1, time.monotonic() + 28)
                if observer_deadline <= time.monotonic():
                    raise RuntimeError("no bounded foreground observation window")
                results.append(observe(process.pid, pidfd, private_work, observer_deadline, cancelled))
            finally:
                os.close(pidfd)
        except BaseException as exc:
            failure = exc
        settle_observer = getattr(failure, "settle_owned_observer", None)
        observer = {} if settle_observer is None else {"settle_observer": settle_observer}
        try:
            code = original(
                process, max(0, end - time.monotonic()),
                lambda: cancelled() or failure is not None, **observer,
            )
        except Exception as reap_failure:
            if failure is not None and not isinstance(failure, Exception):
                _retain_observer_diagnostic(failure)
                raise failure from reap_failure
            if failure is not None:
                if reap_failure.__cause__ is not None or reap_failure.__suppress_context__:
                    _retain_observer_diagnostic(failure, attach_to=reap_failure)
                    raise
                _retain_observer_diagnostic(failure)
                raise reap_failure from failure
            raise
        if failure is not None:
            _retain_observer_diagnostic(failure)
            if not isinstance(failure, Exception):
                raise failure
            raise RuntimeError("disposable foreground trace refused") from failure
        return code

    with patch.object(operation, "wait_foreground", wait):
        yield results


def _recover_refused_detach(ops, refused, check_identity):
    from scoped_sqlite_linux import ScopeRefused

    # Use the same exact tracer and reserved cleanup budget. A changed identity
    # leaves the owner to retain its unsettled result without another detach.
    if getattr(ops, "terminal_observed", False) is True:
        return
    recovery_deadline = time.monotonic() + 0.25
    identity_confirmed = False
    try:
        check_identity()
        identity_confirmed = True
        if time.monotonic() >= recovery_deadline:
            raise ScopeRefused("disposable detach recovery budget expired")
        ops.detach_after_refusal(recovery_deadline)
    except (ScopeRefused, OSError) as detach_failure:
        if identity_confirmed:
            # The owner already stops its own process group. Use its existing
            # budget to collect this originally attached nonleader before
            # waiting for the leader; do not signal a task by its numeric ID.
            refused.settle_owned_observer = ops.confirm_terminal
        detail = str(detach_failure) if isinstance(detach_failure, ScopeRefused) else type(detach_failure).__name__
        refused.add_note(f"disposable trace detach unconfirmed: {detail}")
        if isinstance(refused, ScopeRefused):
            refused.detach_refusal = f"; detach unconfirmed: {detail}"


def _detach_completed_observation(ops, check_identity, counts):
    from scoped_sqlite_linux import ScopeRefused

    try:
        ops.detach()
    except ScopeRefused as refused:
        _recover_refused_detach(ops, refused, check_identity)
        # Resource cleanup never turns a refused observation into evidence.
        refused.stop_counts = f"; final counters: {counts.summary()}"
        raise


def trace_owned_foreground(pid, pidfd, work, deadline, cancelled, *, root, lease, runner, kind, before_arm):
    """Actual Linux observer for the explicitly selected disposable case only."""
    import hashlib
    import select
    import stat

    from scoped_sqlite_linux import LinuxFixtureTraceOS, ScopeRefused, TraceStopCounts, observe_capacity_stop
    from scoped_sqlite_observer import _publish_ack, _read_ready, _require_ready_budget
    from scoped_sqlite_proc import _birth, observe_stopped_descriptor

    def require_uncancelled():
        if cancelled():
            raise ScopeRefused("disposable foreground trace cancelled")

    require_uncancelled()
    lease_stat = lease.stat()
    expected_lease = (lease_stat.st_dev, lease_stat.st_ino)
    with runner.open("rb") as runner_stream:
        runner_sha = hashlib.file_digest(runner_stream, "sha256").digest()
    work_stat = work.lstat()
    mount_device = root.stat().st_dev
    if (
        work.parent != root or work.resolve() != work
        or not stat.S_ISDIR(work_stat.st_mode) or work_stat.st_uid != os.geteuid()
        or work_stat.st_dev != mount_device or lease_stat.st_dev == mount_device
    ):
        raise ScopeRefused("disposable foreground trace root differs")
    output = work / "output"
    proc = Path("/proc") / str(pid)
    poller = select.poll()
    poller.register(pidfd, select.POLLIN)
    while True:
        require_uncancelled()
        try:
            ready = _read_ready(output)
            break
        except FileNotFoundError:
            if poller.poll(0):
                raise ScopeRefused("disposable fixture exited before trace readiness") from None
            if time.monotonic() >= deadline:
                raise ScopeRefused("disposable fixture never reached trace readiness") from None
            time.sleep(0.01)
    if ready.pid != pid or ready.tid == pid:
        raise ScopeRefused("trace readiness is not from the owned nonleader task")
    task = proc / "task" / str(ready.tid)
    birth = _birth(task)[1]
    if not os.path.samestat(Path("/proc/self/ns/time").stat(), (task / "ns/time").stat()):
        raise ScopeRefused("fixture and observer monotonic clocks use different namespaces")
    _require_ready_budget(ready)
    setup_deadline = min(deadline, ready.deadline_ns / 1_000_000_000)
    staged = work / "migration-runner"
    staged_stat = staged.lstat()
    executable = (staged_stat.st_dev, staged_stat.st_ino)
    with staged.open("rb") as stream:
        before = os.fstat(stream.fileno())
        if executable != (before.st_dev, before.st_ino) or runner_sha != hashlib.file_digest(stream, "sha256").digest():
            raise ScopeRefused("disposable fixture executable differs")

    def matches_lease(path):
        try:
            candidate = path.stat()
        except FileNotFoundError:
            return False
        return (candidate.st_dev, candidate.st_ino) == expected_lease

    def check_identity():
        actual = (task / "exe").stat()
        current_work = work.lstat()
        if (
            poller.poll(0) or _birth(task)[1] != birth
            or executable != (actual.st_dev, actual.st_ino)
            or not matches_lease(lease)
            or (current_work.st_dev, current_work.st_ino) != (work_stat.st_dev, work_stat.st_ino)
        ):
            raise ScopeRefused("disposable task, executable, lease or work identity changed")

    if not any(matches_lease(fd) for fd in (task / "fd").iterdir()):
        raise ScopeRefused("owned fixture did not inherit the retained lease")
    def check_before_resume() -> None:
        check_identity()
        require_uncancelled()
        if time.monotonic() >= deadline:
            raise ScopeRefused("disposable trace setup deadline expired")

    def check_setup():
        check_before_resume()
        if time.monotonic() >= setup_deadline:
            raise ScopeRefused("disposable trace readiness deadline expired")

    check_setup()
    ops = LinuxFixtureTraceOS(ready.tid)
    check_setup()
    ops.attach()
    counts = TraceStopCounts()
    try:
        check_setup()
        ops.interrupt()
        ops.require_interrupt_stop(setup_deadline, check_setup, check_cancelled=require_uncancelled)
        check_setup()
        before_arm()
        check_setup()

        def verify_ready():
            if _read_ready(output) != ready:
                raise ScopeRefused("disposable ready nonce or deadline changed")
            check_setup()

        # Arming uses the short fixture budget; observing the resumed SQL
        # pressure retains the independently bounded host capture window.
        _publish_ack(output, ready, verify_ready)

        def pin(fd):
            descriptor = observe_stopped_descriptor(
                ready.tid, fd, birth=birth, executable=executable, mount_device=mount_device
            )
            path = Path(os.readlink(task / "fd" / str(fd)).removesuffix(" (deleted)"))
            if descriptor is None or (
                path != work / "data" / "firecontroller.sqlite-wal"
                if kind == "wal" else path.parent != work / "tmp"
            ):
                raise ScopeRefused("capacity error was not on the expected fixture WAL/temp")
            return descriptor[1:]

        event = observe_capacity_stop(
            ops, tid=ready.tid, birth=birth, check_identity=check_before_resume,
            pin_descriptor=pin, deadline=deadline, max_stops=65536, entry_pending=True, counts=counts,
            check_cancelled=require_uncancelled,
        )
    except BaseException as refused:
        _recover_refused_detach(ops, refused, check_identity)
        if isinstance(refused, ScopeRefused):
            refused.stop_counts = f"; final counters: {counts.summary()}"
        elif isinstance(refused, Exception):
            safe = ScopeRefused(f"unexpected observer failure ({type(refused).__name__})")
            safe.stop_counts = f"; final counters: {counts.summary()}"
            settle_observer = getattr(refused, "settle_owned_observer", None)
            if settle_observer is not None:
                safe.settle_owned_observer = settle_observer
            raise safe from refused
        raise
    else:
        _detach_completed_observation(ops, check_identity, counts)
        return event.error
