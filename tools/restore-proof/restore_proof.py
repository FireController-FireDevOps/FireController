#!/usr/bin/env python3
"""Weekly restore proof: fetch the newest offsite bundle, inspect it, restore
it inactive into a scratch directory, check SQLite integrity and a few
representative reads, then delete the scratch copy and write a redacted
mirror for the daemon (--restore-proof-health-file).

The mirror holds attempt identity, times, state, a short reason code and
bundle size. It never holds paths, provider names or credentials.
"""
import argparse
import ctypes
import datetime
import json
import os
from pathlib import Path
import re
import shutil
import signal
import sqlite3
import stat
import subprocess
import sys
import tempfile
import time

INSTANCE = re.compile(r"^instance_[0-9a-f]{32}$")
RELEASE_MISMATCH = "backup_release_mismatch"
INVOCATION = re.compile(r"[0-9a-f]{32}")
MIRROR_TIMESTAMP = re.compile(r"([0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9]{2}:[0-9]{2}:[0-9]{2})(?:\.([0-9]{1,9}))?Z")
MAX_MIRROR_BUNDLE_BYTES = (1 << 63) - 1  # daemon mirror schema uses int64
MIN_FREE_FACTOR = 3  # fetched archive + bundle + restored copy, with margin
STOP_MARGIN_SECONDS = 120  # to clean up and record the reason before the launcher stops the run
HELPER_STOP_SECONDS = 30  # for a helper asked to stop to cancel its own provider
REAP_SECONDS = 10  # for killed processes to be gone
PR_SET_CHILD_SUBREAPER = 36
RETRY_NEEDS_SECONDS = 1800  # a fetch started later could not be inspected and restored in time


def now():
    return datetime.datetime.now(datetime.timezone.utc).strftime("%Y-%m-%dT%H:%M:%S.%fZ").replace(".000000Z", "Z")


def stamp(value):
    """RFC 3339 with trimmed fraction, matching Go's RFC3339Nano output."""
    head, _, frac = value.rstrip("Z").partition(".")
    frac = frac.rstrip("0")
    return head + ("." + frac if frac else "") + "Z"


def utc_argument(value):
    try:
        instant = datetime.datetime.fromisoformat(
            value[:-1] + "+00:00" if value.endswith("Z") else value)
    except ValueError as error:
        raise argparse.ArgumentTypeError("expected a UTC instant") from error
    if instant.utcoffset() != datetime.timedelta():
        raise argparse.ArgumentTypeError("expected a UTC instant")
    return instant


class Failure(Exception):
    def __init__(self, reason):
        super().__init__(reason)
        self.reason = reason


class HelperStillRunning(Failure):
    """Something the helper started may still write, so its scratch must stay."""

    def __init__(self):
        super().__init__("helper_still_running")


STOP_SIGNALS = (signal.SIGTERM, signal.SIGINT)


class ProofInterrupted(Exception):
    pass


def interrupted(signum, frame):
    # Do not let a repeated stop interrupt exception unwinding or final cleanup.
    for stop in STOP_SIGNALS:
        signal.signal(stop, signal.SIG_IGN)
    raise ProofInterrupted


def read_mirror(path):
    try:
        with open(path, encoding="utf-8") as f:
            value = json.load(f)
    except (OSError, ValueError, RecursionError):
        return {}
    return value if isinstance(value, dict) else {}


def mirror_timestamp_key(value):
    match = MIRROR_TIMESTAMP.fullmatch(value) if isinstance(value, str) else None
    if match is None:
        return None
    second, fraction = match.groups()
    if second == "0001-01-01T00:00:00" and not (fraction or "").strip("0"):
        return None
    try:
        datetime.datetime.fromisoformat(second)
    except ValueError:
        return None
    return second, (fraction or "").ljust(9, "0")


def ordered_observation(observed, *floors):
    """Keep a mirror's timestamps ordered despite a backwards wall-clock step."""
    valid = (value for value in (observed, *floors) if mirror_timestamp_key(value) is not None)
    return stamp(max(valid, key=mirror_timestamp_key))


def previous_success_floor(previous, instance):
    if previous.get("instance_id") != instance:
        return None
    success = previous.get("last_success_at")
    success_key = mirror_timestamp_key(success)
    observation_key = mirror_timestamp_key(previous.get("observed_at"))
    if success_key is not None and observation_key is not None and success_key <= observation_key:
        return success
    return None


def retain_mirror_metadata(previous, mirror):
    if previous.get("instance_id") != mirror["instance_id"]:
        return
    last_success = previous.get("last_success_at")
    success_key = mirror_timestamp_key(last_success)
    if success_key is not None and success_key <= mirror_timestamp_key(mirror["observed_at"]):
        mirror["last_success_at"] = stamp(last_success)
    bundle_bytes = previous.get("bundle_bytes")
    if type(bundle_bytes) is int and 0 <= bundle_bytes <= MAX_MIRROR_BUNDLE_BYTES:
        mirror["bundle_bytes"] = bundle_bytes


def write_mirror(path, uid, value):
    directory = os.path.dirname(path)
    fd, temp = tempfile.mkstemp(prefix=".restore-proof-", dir=directory)
    try:
        with os.fdopen(fd, "w", encoding="utf-8") as f:
            json.dump(value, f, separators=(",", ":"))
            f.write("\n")
            f.flush()
            os.fchmod(f.fileno(), 0o600)
            if uid is not None:
                os.fchown(f.fileno(), uid, uid)
            os.fsync(f.fileno())
        os.replace(temp, path)
        directory_fd = os.open(directory or ".", os.O_RDONLY | os.O_DIRECTORY)
        try:
            os.fsync(directory_fd)
        finally:
            os.close(directory_fd)
    finally:
        if os.path.exists(temp):
            os.unlink(temp)


def children():
    found = set()
    for listing in Path("/proc/self/task").glob("*/children"):
        found.update(int(pid) for pid in listing.read_text().split())
    return found


def end_children(before):
    """Kill and reap everything started since `before`, or say that it could not.

    This process adopts orphans, so what a helper left behind is a child here,
    whatever process group it runs in."""
    give_up = time.monotonic() + REAP_SECONDS
    while left := children() - before:
        if time.monotonic() > give_up:
            raise HelperStillRunning
        for pid in left:
            try:
                os.kill(pid, signal.SIGKILL)
                os.waitpid(pid, os.WNOHANG)
            except (ProcessLookupError, ChildProcessError):
                pass
        time.sleep(0.02)


# False from just before a helper starts until everything it started is known to
# be gone. A stop request can replace any exception, so main asks this instead.
helpers_ended = True


def fcd(fds, *args, timeout):
    """Run one helper command. Nothing it started outlives this call, unless helpers_ended is False."""
    global helpers_ended
    if ctypes.CDLL(None, use_errno=True).prctl(PR_SET_CHILD_SUBREAPER, 1, 0, 0, 0) != 0:
        raise OSError(ctypes.get_errno(), "cannot adopt the helper's processes")
    before = children()
    # Custody follows an active child if the proof process is terminated.
    helpers_ended = False
    try:
        process = subprocess.Popen([f"/proc/self/fd/{fds[0]}", *args], stdout=subprocess.PIPE,
                                   stderr=subprocess.PIPE, text=True, pass_fds=fds)
    except OSError:
        helpers_ended = True  # it never started
        raise
    try:
        stdout, stderr = process.communicate(timeout=timeout)
    except BaseException:
        process.terminate()
        try:
            process.wait(HELPER_STOP_SECONDS)
        except subprocess.TimeoutExpired:
            pass
        raise
    finally:
        # A stop request that arrives now waits until the processes are gone.
        signal.pthread_sigmask(signal.SIG_BLOCK, STOP_SIGNALS)
        try:
            end_children(before)
            process.wait()
            helpers_ended = True
        finally:
            process.stdout.close()
            process.stderr.close()
            signal.pthread_sigmask(signal.SIG_UNBLOCK, STOP_SIGNALS)
    if process.returncode != 0:
        try:
            code = json.loads(stderr.strip().splitlines()[-1])["error"]["code"]
        except (ValueError, KeyError, IndexError, TypeError):
            code = "command_failed"
        raise Failure(re.sub(r"[^a-z0-9_]", "_", str(code).lower())[:60] or "command_failed")
    try:
        value = json.loads(stdout)
    except (ValueError, RecursionError):
        raise Failure("invalid_helper_output") from None
    if not isinstance(value, dict):
        raise Failure("invalid_helper_output")
    return value


def clear_scratch(path):
    try:
        shutil.rmtree(path)
    except FileNotFoundError:
        # A failed fetch need not have created its destination. An absent
        # child is different: older Python versions can raise while the root
        # still exists, so verify the destination before allowing a retry.
        try:
            os.lstat(path)
        except FileNotFoundError:
            return
        except (OSError, ProofInterrupted):
            pass
        raise Failure("scratch_cleanup_failed") from None
    except (OSError, ProofInterrupted):
        raise Failure("scratch_cleanup_failed") from None


def open_directory(path, *, trusted=False):
    """Open an absolute directory without following any path component."""
    if not os.path.isabs(path) or os.path.normpath(path) != path:
        raise OSError("not a canonical absolute directory")
    flags = os.O_RDONLY | os.O_DIRECTORY | os.O_NOFOLLOW
    fd = os.open("/", flags)
    try:
        for component in path.split("/")[1:]:
            if trusted:
                info = os.fstat(fd)
                if info.st_uid != 0 or info.st_mode & 0o022:
                    raise OSError("untrusted directory")
            child = os.open(component, flags, dir_fd=fd)
            os.close(fd)
            fd = child
        if trusted:
            info = os.fstat(fd)
            if info.st_uid != 0 or info.st_mode & 0o022:
                raise OSError("untrusted directory")
        return fd
    except BaseException:
        os.close(fd)
        raise


def inode(info):
    return info.st_dev, info.st_ino


def managed_scratch_custody(work, work_fd, lease_fd):
    """Only the installed service's dedicated root and inherited OFD qualify."""
    if not work.endswith("/restore-proof-work"):
        return False
    base = work.removesuffix("/restore-proof-work")
    script = base + "/operator-health-tools/restore_proof.py"
    offsite = base + "/operator-offsite-v1"
    if os.path.abspath(__file__) != script:
        return False
    try:
        trusted_fd = open_directory(work, trusted=True)
        try:
            info = os.fstat(trusted_fd)
            if (inode(info) != inode(os.fstat(work_fd)) or info.st_uid != 0
                    or info.st_gid != 0 or stat.S_IMODE(info.st_mode) != 0o700):
                return False
        finally:
            os.close(trusted_fd)
        unit_dir = open_directory("/etc/systemd/system", trusted=True)
        try:
            unit_fd = os.open("firecontroller-restore-proof.service",
                              os.O_RDONLY | os.O_NOFOLLOW | os.O_NONBLOCK, dir_fd=unit_dir)
            with os.fdopen(unit_fd, encoding="utf-8") as unit:
                info = os.fstat(unit.fileno())
                if not stat.S_ISREG(info.st_mode) or info.st_uid != 0 or stat.S_IMODE(info.st_mode) != 0o644:
                    return False
                lines = unit.read().split("\n")
        finally:
            os.close(unit_dir)
        # Match the installer-rendered command and its actual configured data root.
        expected = (f"ExecStart=/usr/bin/python3 -I {offsite}/helper_generation.py restore-proof "
                    f"--selector {offsite}/helper-generation.json --releases {offsite}/releases {script} "
                    f"--config {offsite}/google/offsite.json --work {work} "
                    f"--mirror {base}/operator-health/restore-proof.json --mirror-uid 65532")
        if [line for line in lines if line.startswith("ExecStart=")] != [expected]:
            return False
        if "User=root" not in lines or "UMask=0077" not in lines:
            return False
        lease_dir = open_directory(offsite, trusted=True)
        try:
            named_fd = os.open("helper-generation.json.lease",
                               os.O_RDONLY | os.O_NOFOLLOW | os.O_NONBLOCK, dir_fd=lease_dir)
            try:
                info = os.fstat(named_fd)
                if (not stat.S_ISREG(info.st_mode) or info.st_uid != 0 or stat.S_IMODE(info.st_mode) != 0o640
                        or inode(info) != inode(os.fstat(lease_fd))):
                    return False
                # fdinfo describes locks on this open file description, not locks
                # held by another description of the same inode. Never acquire
                # or replace a lease here; the existing launcher must hold it.
                with open(f"/proc/self/fdinfo/{lease_fd}", encoding="ascii") as fdinfo:
                    return has_backup_lease(fdinfo.read(), info)
            finally:
                os.close(named_fd)
        finally:
            os.close(lease_dir)
    except (OSError, ValueError, UnicodeError):
        return False


def has_backup_lease(fdinfo, info):
    locks = [line.split() for line in fdinfo.split("\n") if line.startswith("lock:")]
    if len(locks) != 1:
        return False
    lock = locks[0]
    if len(lock) != 9 or lock[2:6] != ["OFDLCK", "ADVISORY", "WRITE", "-1"] or lock[7:] != ["0", "0"]:
        return False
    identity = lock[6].split(":")
    try:
        return (len(identity) == 3 and int(identity[0], 16) == os.major(info.st_dev)
                and int(identity[1], 16) == os.minor(info.st_dev) and int(identity[2]) == info.st_ino)
    except ValueError:
        return False


def sweep_abandoned_scratch(work, lease_fd):
    """Never remove leftovers outside the attested managed root."""
    try:
        root_fd = open_directory(work)
        try:
            names = [name for name in os.listdir(root_fd) if name.startswith("run-")]
            if not names:
                return
            if not managed_scratch_custody(work, root_fd, lease_fd):
                raise Failure("scratch_leftovers_unmanaged")
            if not shutil.rmtree.avoids_symlink_attacks:
                raise Failure("scratch_cleanup_failed")
            # Refuse a foreign entry (including a symlink) before deleting any.
            if any(not stat.S_ISDIR(os.stat(name, dir_fd=root_fd, follow_symlinks=False).st_mode)
                   for name in names):
                raise Failure("scratch_cleanup_failed")
            for name in names:
                shutil.rmtree(name, dir_fd=root_fd)
        finally:
            os.close(root_fd)
    except OSError:
        raise Failure("scratch_cleanup_failed") from None


def tree_bytes(root):
    total = 0
    for base, _, files in os.walk(root):
        for name in files:
            try:
                total += os.lstat(os.path.join(base, name)).st_size
            except OSError:
                pass
    return total


def check_database(path):
    uri = Path(path).absolute().as_uri()
    try:
        db = sqlite3.connect(uri + "?mode=ro", uri=True)
    except sqlite3.Error:
        raise Failure("restored_database_unreadable") from None
    try:
        try:
            # The scratch copy is deleted, so the host journal keeps what SQLite found.
            found = [row[0] for row in db.execute("PRAGMA integrity_check(5)")]
        except sqlite3.Error:
            raise Failure("integrity_check_failed") from None
        if found != ["ok"]:
            print("integrity_check with SQLite", sqlite3.sqlite_version + ":", *found, sep="\n", file=sys.stderr)
            raise Failure("integrity_check_failed")
        if db.execute("PRAGMA foreign_key_check").fetchone() is not None:
            raise Failure("foreign_key_check_failed")
        # Representative reads across coordination, access and review domains.
        # An installation may have no jobs; the inspected bundle proves the content.
        db.execute("SELECT count(*) FROM jobs").fetchone()
        db.execute("SELECT id,title,status FROM jobs ORDER BY updated_at DESC LIMIT 1").fetchall()
        db.execute("SELECT count(*) FROM grants").fetchone()
        db.execute("SELECT id,state,updated_at FROM review_operations ORDER BY updated_at DESC LIMIT 1").fetchall()
    except sqlite3.Error:
        raise Failure("representative_read_failed") from None
    finally:
        db.close()


def proof_stop_at(deadline, wall_now, monotonic_now):
    return monotonic_now + (deadline - wall_now).total_seconds() - STOP_MARGIN_SECONDS


def main(argv=None):
    p = argparse.ArgumentParser(description=__doc__)
    p.add_argument("--fcd-fd", required=True, type=int, help="open helper from the generation launcher")
    p.add_argument("--previous-fcd-fd", type=int, help="open helper of the release before it, for a copy made before the upgrade")
    p.add_argument("--lease-fd", required=True, type=int, help="open backup exclusion lease from the launcher")
    p.add_argument("--custody-acquired-at", required=True, type=utc_argument)
    p.add_argument("--attempt-deadline-at", required=True, type=utc_argument)
    p.add_argument("--config", required=True, help="one offsite destination configuration")
    p.add_argument("--work", required=True, help="private scratch root, emptied after every run")
    p.add_argument("--mirror", required=True, help="redacted result mirror read by the daemon")
    p.add_argument("--mirror-uid", type=int, help="daemon user that must own the mirror")
    p.add_argument("--fetch-attempts", type=int, default=3)
    p.add_argument("--retry-seconds", type=int, default=600)
    a = p.parse_args(argv)
    invocation = os.environ.get("INVOCATION_ID", "")
    if not INVOCATION.fullmatch(invocation):
        p.error("expected a systemd invocation ID")
    if a.attempt_deadline_at <= a.custody_acquired_at:
        p.error("attempt deadline must follow storage custody acquisition")
    stop_at = proof_stop_at(a.attempt_deadline_at, datetime.datetime.now(datetime.timezone.utc), time.monotonic())

    def within(limit):
        return max(10, min(limit, stop_at - time.monotonic()))

    fds = (a.fcd_fd, a.lease_fd)
    previous = read_mirror(a.mirror)
    with open(a.config, encoding="utf-8") as f:
        instance = json.load(f).get("instance_id", "")
    if not INSTANCE.match(instance):
        raise SystemExit("offsite configuration has no instance identity")
    custody = stamp(a.custody_acquired_at.isoformat().removesuffix("+00:00"))
    deadline = stamp(a.attempt_deadline_at.isoformat().removesuffix("+00:00"))
    mirror = {"version": 2, "instance_id": instance, "attempt_id": invocation,
              "custody_acquired_at": custody, "attempt_deadline_at": deadline,
              "observed_at": ordered_observation(now(), custody, previous_success_floor(previous, instance)),
              "state": "running", "last_attempt_at": custody}
    retain_mirror_metadata(previous, mirror)
    report = {"state": "failed"}
    scratch = None
    try:
        for stop in STOP_SIGNALS:
            signal.signal(stop, interrupted)
        write_mirror(a.mirror, a.mirror_uid, mirror)
        os.makedirs(a.work, mode=0o700, exist_ok=True)
        sweep_abandoned_scratch(a.work, a.lease_fd)
        scratch = tempfile.mkdtemp(prefix="run-", dir=a.work)
        stat = os.statvfs(a.work)
        free = stat.f_bavail * stat.f_frsize
        expected = mirror.get("bundle_bytes", 0)
        report["free_bytes_before"] = free
        if expected and free < expected * MIN_FREE_FACTOR:
            raise Failure("insufficient_disk")
        fetched = os.path.join(scratch, "fetched")
        attempt = 0
        while True:
            attempt += 1
            try:
                summary = fcd(fds, "backup-fetch", "--config", a.config, "--destination", fetched, timeout=within(3600))
                break
            except HelperStillRunning:
                raise
            except (Failure, subprocess.TimeoutExpired) as failure:
                clear_scratch(fetched)
                if isinstance(failure, Failure) and failure.reason == RELEASE_MISMATCH:
                    # Another attempt with the same helper cannot succeed.
                    if a.previous_fcd_fd is None or fds[0] == a.previous_fcd_fd:
                        raise
                    fds, attempt = (a.previous_fcd_fd, a.lease_fd), 0
                    report["used_previous_release"] = True
                    continue
                if attempt >= a.fetch_attempts or stop_at - time.monotonic() < a.retry_seconds + RETRY_NEEDS_SECONDS:
                    if isinstance(failure, Failure) and failure.reason == "invalid_helper_output":
                        raise
                    raise Failure("fetch_failed") from None
                time.sleep(a.retry_seconds)
        bundle = summary["path"]
        report.update(bundle_id=summary.get("id"), snapshot_finished_at=summary.get("snapshot_finished_at"))
        if summary.get("source_instance_id") != instance:
            raise Failure("bundle_instance_mismatch")
        inspected = fcd(fds, "backup-inspect", "--bundle", bundle, "--timeout", "45m", timeout=within(3000))
        if inspected.get("id") != summary.get("id") or inspected.get("state") != "verified":
            raise Failure("inspect_mismatch")
        restored = os.path.join(scratch, "restored")
        result = fcd(fds, "restore", "--bundle", bundle, "--data-dir", restored, "--timeout", "45m", timeout=within(3000))
        if result.get("source_instance_id") != instance or result.get("bundle_id") != summary.get("id"):
            raise Failure("restore_mismatch")
        check_database(os.path.join(restored, "firecontroller.sqlite"))
        report.update(state="succeeded", bundle_bytes=tree_bytes(bundle), restored_bytes=tree_bytes(restored), scratch_peak_bytes=tree_bytes(scratch))
        mirror["state"] = "succeeded"
    except Failure as failure:
        mirror["state"], mirror["reason"] = "failed", failure.reason
        report["reason"] = failure.reason
    except subprocess.TimeoutExpired:
        mirror["state"], mirror["reason"] = "failed", "timed_out"
        report["reason"] = "timed_out"
    except ProofInterrupted:
        mirror["state"], mirror["reason"] = "failed", "proof_interrupted"
        report.update(state="failed", reason="proof_interrupted")
    except Exception:  # noqa: BLE001 - every unexpected failure must still publish a failed state
        mirror["state"], mirror["reason"] = "failed", "unexpected_error"
        report["reason"] = "unexpected_error"
    finally:
        # Custody is released only after synchronous cleanup and final publication.
        for stop in STOP_SIGNALS:
            signal.signal(stop, signal.SIG_IGN)
        if not helpers_ended:
            # The next run removes scratch that had to stay.
            mirror["state"], mirror["reason"] = "failed", HelperStillRunning().reason
            report = {"state": "failed", "reason": mirror["reason"]}
        elif scratch is not None:
            try:
                clear_scratch(scratch)
            except Failure as failure:
                mirror["state"], mirror["reason"] = "failed", failure.reason
                report = {"state": "failed", "reason": failure.reason}
        ended = ordered_observation(now(), mirror["observed_at"])
        mirror["observed_at"] = mirror["completed_at"] = ended
        if mirror["state"] == "succeeded":
            mirror["last_success_at"] = ended
            mirror["bundle_bytes"] = report["bundle_bytes"]
        write_mirror(a.mirror, a.mirror_uid, mirror)
    print(json.dumps(report))
    return 0 if mirror["state"] == "succeeded" else 1


if __name__ == "__main__":
    sys.exit(main())
