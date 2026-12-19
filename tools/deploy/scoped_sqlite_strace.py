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
    r"(?P<fd>[0-9]{1,10})<(?P<path>/[^<>\n]+)>, (?P<arguments>[^\r\n]+)\)"
)
_CAPACITY_RESULT = re.compile(r"-1 (?P<errno>ENOSPC|EDQUOT) \([^()\r\n]+\)")

_WRITE_ARITY = {"write": 2, "writev": 2, "pwrite64": 3, "pwritev": 3, "pwritev2": 4}
_POINTER = re.compile(r"NULL|0x[0-9a-fA-F]+")
_BUFFER = re.compile(r'"(?:[^"\\]|\\.)*"(?:\.\.\.)?')

_RWF_NAME = r"RWF_(?:HIPRI|DSYNC|SYNC|NOWAIT|APPEND|NOAPPEND|ATOMIC|DONTCACHE|NOSIGNAL)"
_RWF_HEX = r"0x[0-9a-fA-F]{1,16}"
_PWRITEV2_FLAGS = re.compile(
    rf"0|{_RWF_HEX}(?: /\* RWF_\?\?\? \*/)?|"
    rf"{_RWF_NAME}(?:\|{_RWF_NAME}){{0,8}}(?:\|{_RWF_HEX})?"
)


def _write_arguments_complete(call, text):
    fields = []
    stack = []
    quoted = escaped = False
    start = 0
    for index, char in enumerate(text):
        if quoted:
            if escaped:
                escaped = False
            elif char == '\\':
                escaped = True
            elif char == '"':
                quoted = False
        elif char == '"':
            quoted = True
        elif char in '[{(':
            stack.append({'[': ']', '{': '}', '(': ')'}[char])
        elif char in ']})':
            if not stack or char != stack.pop():
                return False
        elif char == ',' and not stack:
            fields.append(text[start:index].strip())
            start = index + 1
    fields.append(text[start:].strip())
    if quoted or stack or len(fields) != _WRITE_ARITY[call] or not all(fields):
        return False
    data, count, *rest = fields
    if not _POINTER.fullmatch(data):
        if call in {"write", "pwrite64"}:
            if not _BUFFER.fullmatch(data):
                return False
        elif not (data.startswith('[') and data.endswith(']')):
            return False
    if not re.fullmatch(r'[0-9]+', count):
        return False
    if rest and re.fullmatch(r'-?[0-9]+', rest[0]) is None:
        return False
    return call != 'pwritev2' or _PWRITEV2_FLAGS.fullmatch(rest[1]) is not None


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
    if not _write_arguments_complete(fields["call"], fields["arguments"]):
        return None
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
