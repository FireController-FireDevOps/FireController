"""Fail-closed decoder for complete strace writes in a disposable fixture.

A path annotation is not a descriptor pin. The collector must independently
map the tracee, FD and instant to the same retained process/file identities.
"""
import errno
import re

from scoped_sqlite_trace import WriteObservation


_WRITE = re.compile(
    r"(?P<pid>[1-9][0-9]{0,9}) +(?P<sec>[0-9]{1,19})\.(?P<frac>[0-9]{9}) +"
    r"(?P<call>write|writev|pwrite64|pwritev|pwritev2)\("
    r"(?P<fd>[0-9]{1,10})<(?P<path>/[^<>\n]+)>, .+\)"
)
_CAPACITY_RESULT = re.compile(r"-1 (?P<errno>ENOSPC|EDQUOT) \([^()\r\n]+\)")


def decode_capacity_write(line, *, trace_to_monotonic, observe_descriptor):
    """Decode one bounded, complete write. Ignore incomplete/unrelated events."""
    if len(line) > 16384:
        return None
    # Separate the terminal syscall result before interpreting any arguments.
    # Quoted data can contain delimiter spellings but not extend the terminal result.
    call, separator, result = line.rstrip("\n").rpartition(" = ")
    outcome = _CAPACITY_RESULT.fullmatch(result) if separator else None
    match = _WRITE.fullmatch(call.rstrip(" ")) if outcome is not None else None
    if match is None:
        return None
    fields = match.groupdict()
    pid, fd = int(fields["pid"]), int(fields["fd"])
    seconds = int(fields["sec"])
    # Linux PID/FD fields are signed int, and the seconds field is signed 64-bit.
    # Regex width bounds above also keep int conversion work independent of line size.
    if max(pid, fd) > 2**31 - 1 or seconds > 2**63 - 1:
        return None
    event_ns = trace_to_monotonic(seconds * 10**9 + int(fields["frac"]))
    pinned = observe_descriptor(pid, fd, event_ns, fields["path"])
    if pinned is None:
        return None
    birth, device, inode = pinned
    return WriteObservation(
        pid, birth, event_ns, device, inode, fields["call"], -1,
        getattr(errno, outcome.group("errno")),
    )
