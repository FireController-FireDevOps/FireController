#!/usr/bin/env python3
"""Inspect one enrollment under existing custody, without applying changes."""
import argparse
from collections import Counter
import fcntl
import io
import json
import math
import os
import re
import sys
from pathlib import Path
import time
from types import SimpleNamespace

# The documented direct inspection must not write a cache during local imports.
if __name__ == "__main__":
    sys.dont_write_bytecode = True

from artifact_retention import (Refuse, bounded_json, bounded_regular_file, collect_locked,
                                open_lease, require_descriptor, require_entrypoint_stdio, require_report_stream)


REFUSAL_REPORT = '{"state":"refused","action":"inspect enrollment custody"}'


def unique_fields(items):
    result = {}
    for key, value in items:
        if key in result:
            raise Refuse("duplicate collector configuration field")
        result[key] = value
    return result


def canonical_path(value, message):
    path = Path(value)
    try:
        if path.is_absolute() and str(path.resolve()) == str(value):
            return path
    except (OSError, RuntimeError, ValueError) as exc:
        raise Refuse(message) from exc
    raise Refuse(message)


def configuration(path, now):
    data, _ = bounded_regular_file(path, 16384, private_mask=0o077)
    c = bounded_json(data, object_pairs_hook=unique_fields)
    required = {"root", "manifest", "current_revision", "verified_rollback_revision", "valid_until"}
    optional = {"apply", "max_verify_bytes", "min_free_bytes"}
    if not isinstance(c, dict) or not required <= c.keys() or c.keys() - required - optional:
        raise Refuse("invalid collector configuration")
    valid_until = c["valid_until"]
    if (type(valid_until) not in (int, float)
            or type(valid_until) is float and not math.isfinite(valid_until)
            or not now < valid_until <= now + 86400):
        raise Refuse("release custody configuration expired or unbounded")
    current = c["current_revision"]
    rollback = c["verified_rollback_revision"]
    if (not all(isinstance(revision, str) and re.fullmatch(r"[0-9a-f]{40}", revision)
                for revision in (current, rollback)) or current == rollback):
        raise Refuse("distinct current and verified rollback revisions required")
    if type(c.get("apply", False)) is not bool:
        raise Refuse("invalid collection mode")
    if c.get("apply", False):
        raise Refuse("enrollment inspection never applies changes")
    for field, default, minimum, maximum in (("max_verify_bytes", 1024**3, 1, 1024**3), ("min_free_bytes", 0, 0, 2**63-1)):
        value = c.get(field, default)
        if type(value) is not int or not minimum <= value <= maximum:
            raise Refuse("invalid collector budget")
        c[field] = value
    for field in ("root", "manifest"):
        message = "collector paths must be canonical and absolute"
        if not isinstance(c[field], str):
            raise Refuse(message)
        c[field] = canonical_path(c[field], message)
    c["apply"] = False
    return SimpleNamespace(**c)



def inspect(config, lock_path):
    # Use the existing collector's lock contract without invoking its apply path.
    # Translate resolution exceptions from the shared lease boundary without
    # catching failures from later inspection work.
    try:
        lease = open_lease(lock_path, readonly=True)
    except RuntimeError as exc:
        raise Refuse("lease must have a canonical absolute path") from exc
    with lease as lock:
        fcntl.flock(lock, fcntl.LOCK_EX | fcntl.LOCK_NB)
        custody = configuration(config, time.time())
        result = collect_locked(custody, lock)
        if not time.time() < custody.valid_until:
            raise Refuse("release custody configuration expired during inspection")
    if result.get("headroom_unavailable"):
        raise Refuse("inspection headroom unavailable")
    return {
        "mode": result["mode"],
        "dispositions": dict(Counter(row["state"] for row in result["files"])),
        "reasons": dict(Counter(row["reason"] for row in result["files"] if "reason" in row)),
        "verified_bytes": result["verified_bytes"],
        "removed_attributed_allocated_bytes": result["removed_attributed_allocated_bytes"],
        "free_bytes": result["free_bytes"],
        "headroom_alert": result["headroom_alert"],
    }


def write_report(report):
    line = report + "\n"
    stream = sys.stdout
    if isinstance(stream, io.StringIO):
        stream.write(line)
        return
    # Avoid pending TextIOWrapper bytes (and an implicit shutdown retry) if
    # writing the report fails. Use the same descriptor checked in preflight.
    fd = stream.fileno()
    remaining = memoryview(line.encode("utf-8"))
    while remaining:
        count = os.write(fd, remaining)
        if count <= 0:
            raise OSError("operation report write made no progress")
        remaining = remaining[count:]


def report_refusal(diagnostic=None):
    try:
        require_descriptor(1, readable=False, purpose="writable stdout required for operation report")
        require_report_stream()
        write_report(REFUSAL_REPORT)
    except (OSError, ValueError):
        if diagnostic is not None and sys.stderr is not None:
            try:
                print(diagnostic, file=sys.stderr)
            except (OSError, ValueError):
                pass


class InspectionArgumentParser(argparse.ArgumentParser):
    def error(self, message):
        diagnostic = "Invalid enrollment inspection arguments."
        if sys.stderr is not None:
            try:
                self.print_usage(sys.stderr)
                print(diagnostic, file=sys.stderr)
            except (OSError, ValueError):
                pass
        report_refusal()
        raise SystemExit(1)


def main():
    p = InspectionArgumentParser(description=__doc__)
    p.add_argument("--config", type=Path, required=True)
    p.add_argument("--lock-file", type=Path, required=True)
    a = p.parse_args()
    try:
        require_entrypoint_stdio()
    except Refuse as exc:
        report_refusal(str(exc))
        raise SystemExit(1) from None
    try:
        result = inspect(a.config, a.lock_file)
    except (OSError, ValueError):
        report_refusal()
        raise SystemExit(1)
    try:
        write_report(json.dumps(result, sort_keys=True))
    except (OSError, ValueError):
        raise SystemExit(1) from None
    if result["headroom_alert"]:
        raise SystemExit(2)


if __name__ == "__main__":
    main()
