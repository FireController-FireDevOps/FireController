"""Fixture-only host observer orchestration, with an injected syscall backend.

The backend must arm against the exact disposable task before returning. It
owns syscall-stop timing and descriptor observations; it must never infer
those from an after-exit path lookup.
"""
from dataclasses import dataclass
import json
import os
from pathlib import Path
import re
import stat
import tempfile
import time

from scoped_sqlite_trace import qualify_scoped_capture


@dataclass(frozen=True)
class ReadyTask:
    pid: int
    tid: int
    nonce: str
    deadline_ns: int


def _read_ready(output):
    fd = os.open(output / "trace-ready", os.O_RDONLY | os.O_NOFOLLOW | os.O_NONBLOCK)
    with os.fdopen(fd, "rb") as stream:
        props = os.fstat(stream.fileno())
        if not stat.S_ISREG(props.st_mode) or props.st_nlink != 1 or props.st_mode & 0o077:
            raise ValueError("unsafe fixture ready record")
        raw = stream.read(257)
    if len(raw) > 256:
        raise ValueError("fixture ready record exceeds bound")
    obj = json.loads(raw)
    if (
        not isinstance(obj, dict)
        or set(obj) != {"pid", "tid", "nonce", "deadline_ns"}
        or type(obj["pid"]) is not int
        or type(obj["tid"]) is not int
        or type(obj["deadline_ns"]) is not int
        or not 0 < obj["deadline_ns"] < 2**63
        or min(obj["pid"], obj["tid"]) <= 0
        or not isinstance(obj["nonce"], str)
        or re.fullmatch(r"[0-9a-f]{32}", obj["nonce"]) is None
    ):
        raise ValueError("invalid fixture ready identity")
    return ReadyTask(**obj)


def _require_ready_budget(ready):
    now = time.monotonic_ns()
    # The exact fixture publishes a 10s context; never trust a longer budget.
    if not 0 < ready.deadline_ns - now <= 10_000_000_000:
        raise ValueError("fixture trace readiness deadline expired or invalid")


def _publish_ack(output, ready, verify):
    with tempfile.NamedTemporaryFile(dir=output) as pending:
        pending.write((ready.nonce + "\n").encode("ascii"))
        pending.flush()
        os.fsync(pending.fileno())
        verify()
        _require_ready_budget(ready)
        os.link(pending.name, output / "trace-armed", follow_symlinks=False)


def observe_disposable_fixture(output, *, backend, require_scope, read_receipt):
    """Arm, acknowledge once, then read and validate the bounded capture.

    require_scope must verify private directory/lease ownership, no symlinks,
    exact ext4 mount, runner exec inode, and PID/TID birth relationship to
    the owned child or unit. No default backend: unavailable tracing refuses
    qualification without acknowledging the runner.
    """
    output = Path(output)
    require_scope(output, None)
    ready = _read_ready(output)
    scope = require_scope(output, ready)
    _require_ready_budget(ready)
    if backend is None:
        raise ValueError("disposable syscall observer is unavailable")
    with backend.arm(ready, scope) as session:
        if not session.is_armed(ready, scope):
            raise ValueError("disposable syscall observer did not arm")
        def verify():
            if require_scope(output, ready) != scope or _read_ready(output) != ready:
                raise ValueError("fixture identity changed before trace acknowledgement")

        _publish_ack(output, ready, verify)
        receipt, pin = read_receipt(session)
        if pin.process != (ready.tid, scope.thread_birth) or pin.mount_device != scope.mount_device:
            raise ValueError("trace pin is not the armed fixture thread/mount")
        return qualify_scoped_capture(
            pin, receipt, read_events=session.events, require_current_pin=session.verify_pin
        )
