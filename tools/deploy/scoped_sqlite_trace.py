"""Pure validator for fixture-scoped kernel write observations.

A hosted collector must establish process birth, descriptor identity and time
window independently. Do not build observations from SQLite result strings,
fd path labels alone, or filesystem probes outside the observed SQL operation.
"""
from dataclasses import dataclass
import errno


@dataclass(frozen=True)
class WriteObservation:
    pid: int
    process_start: int
    event_ns: int
    descriptor_device: int
    descriptor_inode: int
    syscall: str
    returned: int
    error: int


def require_capacity_write(
    observations, *, process, target, window, sqlite_code
):
    """Require the exact already-pinned WAL/temp descriptor and SQL window."""
    if sqlite_code & 255 != 13 or window[0] >= window[1]:
        raise ValueError("no qualifying scoped SQLite capacity result")
    for event in observations:
        if (
            (event.pid, event.process_start) == process
            and (event.descriptor_device, event.descriptor_inode) == target
            and window[0] <= event.event_ns < window[1]
            and event.syscall in {"write", "pwrite64", "writev", "pwritev", "pwritev2"}
            and event.returned == -1
            and event.error in {errno.ENOSPC, errno.EDQUOT}
        ):
            return event.error
    raise ValueError("no qualifying scoped SQLite capacity write")


@dataclass(frozen=True)
class ScopedTracePin:
    """Independent owner observations; path labels are not descriptor identity."""
    process: tuple[int, int]
    descriptor: tuple[int, int]
    mount_device: int
    window: tuple[int, int]


@dataclass(frozen=True)
class ScopedTraceReceipt:
    """Runner's SQL result only, not a claim about the kernel write."""
    sqlite_code: int


def qualify_scoped_capture(pin, receipt, *, read_events, require_current_pin):
    """Collector seam for foreground and supervised disposable harnesses.

    The caller must provide a bounded capture session armed before releasing
    the runner. It independently pins executable/lease, process birth, mount,
    and WAL or temp descriptor while live, then freezes that association
    before releasing it. require_current_pin checks that frozen provenance,
    not mere PID existence after the runner is reaped. read_events returns
    observations from that session only, never from the runner's JSON.
    """
    if (
        len(pin.process) != 2
        or len(pin.descriptor) != 2
        or len(pin.window) != 2
        or min(*pin.process, *pin.descriptor, *pin.window) <= 0
        or pin.descriptor[0] != pin.mount_device
    ):
        raise ValueError("invalid scoped capture pin")
    require_current_pin(pin)
    # Bound iterable consumption even if the injected collector is buggy.
    from itertools import islice

    observations = tuple(islice(read_events(pin), 4097))
    if len(observations) > 4096:
        raise ValueError("scoped capture exceeds observation budget")
    require_current_pin(pin)
    return require_capacity_write(
        observations,
        process=pin.process,
        target=pin.descriptor,
        window=pin.window,
        sqlite_code=receipt.sqlite_code,
    )
