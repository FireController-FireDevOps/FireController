"""Validate descriptor-specific evidence from the disposable backend fixture."""
import argparse
from pathlib import Path
import re


def has_expected_write(lines, operation, mode, *, full):
    path = re.escape(str(operation))
    if mode == "wal":
        expected = path + r"/data/proof\.sqlite3-wal"
        annotation_end = r">"
    elif mode == "temp":
        # SQLite can open an anonymous temporary file with O_TMPFILE. Its
        # kernel fd name is #<inode>, and strace 5.19+ places (deleted)
        # outside the brackets. Require that marker for anonymous files.
        expected = path + r"/tmp/(?:etilqs_[A-Za-z0-9]+|(?P<anonymous>#[1-9][0-9]*))"
        annotation_end = r"(?(anonymous)(?: \(deleted\)>|>\(deleted\))|(?: \(deleted\)>|>\(deleted\)|>))"
    else:
        raise ValueError("unknown fixture mode")
    writes = r"pwrite64|pwritev|write"
    def expression(operations, result):
        return re.compile(
            rf"^\s*(?:(?P<pid>[0-9]+)\s+)?(?:{operations})\("
            rf"(?P<fd>[0-9]+)<(?P<path>{expected}){annotation_end}"
            rf"(?:,.*)?\)\s+=\s+{result}"
        )

    success = expression(writes, r"[1-9][0-9]*(?: |$)")
    exhaustion = expression(writes + r"|fsync|fdatasync|fallocate", r"-1 (?:ENOSPC|EDQUOT)(?: |$)")
    def descriptor(match):
        return match["pid"], match["fd"], match["path"]

    # Invalidate by descriptor slot, not the path annotation on close. A
    # split close is invalidated at entry, conservatively even if it fails.
    close = re.compile(r"^\s*(?:(?P<pid>[0-9]+)\s+)?close\((?P<fd>[0-9]+)(?=<|\)|\s)")
    wrote, at_limit = set(), set()
    for line in lines:
        released = close.match(line)
        if released:
            slot = released["pid"], released["fd"]
            wrote = {key for key in wrote if key[:2] != slot}
            at_limit = {key for key in at_limit if key[:2] != slot}
            continue
        write = success.search(line)
        if write:
            if not full:
                return True
            wrote.add(descriptor(write))
        failure = exhaustion.search(line) if full else None
        if failure:
            at_limit.add(descriptor(failure))
        if wrote & at_limit:
            return True
    return False


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("trace", type=Path)
    parser.add_argument("operation", type=Path)
    parser.add_argument("mode", choices=("wal", "temp"))
    parser.add_argument("outcome", choices=("under_limit", "sqlite_full"))
    args = parser.parse_args()
    with args.trace.open(encoding="utf-8", errors="surrogateescape") as lines:
        if not has_expected_write(lines, args.operation, args.mode, full=args.outcome == "sqlite_full"):
            parser.exit(1, "missing descriptor-specific SQLite fixture evidence\n")


if __name__ == "__main__":
    main()
