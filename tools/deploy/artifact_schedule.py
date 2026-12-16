#!/usr/bin/env python3
"""Inspect one enrollment under existing custody, without applying changes."""
import argparse
import fcntl
import json
import math
import os
from pathlib import Path
import stat
import time
from types import SimpleNamespace

from artifact_retention import Refuse, collect_locked, open_lease


def private_file(path, limit):
    # A FIFO must reach the regular-file check instead of waiting for a writer.
    # O_NONBLOCK does not change ordinary regular-file reads.
    fd = os.open(path, os.O_RDONLY | os.O_NOFOLLOW | os.O_NONBLOCK)
    with os.fdopen(fd, "rb") as f:
        s = os.fstat(f.fileno())
        if not stat.S_ISREG(s.st_mode) or s.st_uid != os.geteuid() or s.st_mode & 0o077 or s.st_size > limit:
            raise Refuse("unsafe scheduler state")
        body = f.read(limit + 1)
        if len(body) > limit:
            raise Refuse("oversized scheduler state")
        return body


def unique_fields(items):
    result = {}
    for key, value in items:
        if key in result:
            raise Refuse("duplicate collector configuration field")
        result[key] = value
    return result


def configuration(path, now):
    c = json.loads(private_file(path, 16384), object_pairs_hook=unique_fields)
    required = {"root", "manifest", "current_revision", "verified_rollback_revision", "valid_until"}
    optional = {"apply", "max_verify_bytes", "min_free_bytes"}
    if not isinstance(c, dict) or not required <= c.keys() or c.keys() - required - optional:
        raise Refuse("invalid collector configuration")
    if type(c["valid_until"]) not in (int, float) or not math.isfinite(c["valid_until"]) or not now < c["valid_until"] <= now + 86400:
        raise Refuse("release custody configuration expired or unbounded")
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
        if not isinstance(c[field], str) or not Path(c[field]).is_absolute() or str(Path(c[field]).resolve()) != c[field]:
            raise Refuse("collector paths must be canonical and absolute")
    c["root"], c["manifest"] = Path(c["root"]), Path(c["manifest"])
    c["apply"] = False
    c.pop("valid_until")
    return SimpleNamespace(**c)



def inspect(config, lock_path):
    # Use the existing collector's lock contract without invoking its apply path.
    with open_lease(lock_path) as lock:
        fcntl.flock(lock, fcntl.LOCK_EX | fcntl.LOCK_NB)
        return collect_locked(configuration(config, time.time()), lock)


def main():
    p = argparse.ArgumentParser(description=__doc__)
    p.add_argument("--config", type=Path, required=True)
    p.add_argument("--lock-file", type=Path, required=True)
    a = p.parse_args()
    try:
        result = inspect(a.config, a.lock_file)
    except (OSError, ValueError, Refuse):
        print('{"state":"refused","action":"inspect enrollment custody"}')
        raise SystemExit(1)
    print(json.dumps(result, sort_keys=True))
    if result["headroom_alert"]:
        raise SystemExit(2)


if __name__ == "__main__":
    main()
