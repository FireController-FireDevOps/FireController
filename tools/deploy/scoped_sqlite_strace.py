"""Fail-closed decoder for complete strace writes in a disposable fixture.

A path annotation is not a descriptor pin. The collector must independently
map the tracee, FD and instant to the same retained process/file identities.
"""
import errno
import re

from scoped_sqlite_trace import WriteObservation


_WRITE = re.compile(
    r"(?P<pid>[1-9][0-9]*) +(?P<sec>[0-9]+)\.(?P<frac>[0-9]{9}) +"
    r"(?P<call>write|writev|pwrite64|pwritev|pwritev2)\("
    r"(?P<fd>[0-9]+)<(?P<path>/[^<>\n]+)>, .+\) += -1 "
    r"(?P<errno>ENOSPC|EDQUOT) \([^\n]+\)"
)


def decode_capacity_write(line, *, trace_to_monotonic, observe_descriptor):
    """Decode one bounded, complete write. Ignore incomplete/unrelated events."""
    if len(line) > 16384:
        return None
    match = _WRITE.fullmatch(line.rstrip("\n"))
    if match is None:
        return None
    fields = match.groupdict()
    pid, fd = int(fields["pid"]), int(fields["fd"])
    event_ns = trace_to_monotonic(int(fields["sec"]) * 10**9 + int(fields["frac"]))
    pinned = observe_descriptor(pid, fd, event_ns, fields["path"])
    if pinned is None:
        return None
    birth, device, inode = pinned
    return WriteObservation(
        pid, birth, event_ns, device, inode, fields["call"], -1,
        getattr(errno, fields["errno"]),
    )
