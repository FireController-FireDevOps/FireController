from contextlib import ExitStack, redirect_stderr, redirect_stdout
import datetime
import fcntl
import http.server
import io
import json
import os
from pathlib import Path
import re
import shutil
import signal
import sqlite3
import stat
import struct
import subprocess
import sys
import tempfile
import threading
import time
from types import SimpleNamespace
import unittest
import urllib.parse
from unittest.mock import call, mock_open, patch


PROOF = Path(__file__).resolve().parent
DEPLOY = PROOF.parent / "deploy"
sys.path.insert(0, str(DEPLOY))
import deploy_host
import helper_generation as generation
import restore_proof


INSTANCE = "instance_" + "a" * 32
INVOCATION_ID = "d" * 32
OLD, NEW = "b" * 40, "c" * 40


def proof_instant(value):
    # The Python launcher supplies microseconds and stamp trims trailing zeroes.
    # Python 3.10 fromisoformat accepts only three or six fractional digits.
    if not re.fullmatch(r"[0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9]{2}:[0-9]{2}:[0-9]{2}(?:\.[0-9]{1,6})?Z", value):
        raise ValueError(value)
    fmt = "%Y-%m-%dT%H:%M:%S.%fZ" if "." in value else "%Y-%m-%dT%H:%M:%SZ"
    return datetime.datetime.strptime(value, fmt).replace(tzinfo=datetime.timezone.utc)


class ProofDeadlineBudget(unittest.TestCase):
    def test_startup_delay_consumes_the_actual_remaining_budget(self):
        now = datetime.datetime(2027, 1, 1, 12, 3, tzinfo=datetime.timezone.utc)
        deadline = now.replace(hour=14, minute=0)
        self.assertEqual(restore_proof.proof_stop_at(deadline, now, 100), 100 + 117 * 60 - 120)
        self.assertEqual(restore_proof.proof_stop_at(now, now, 100), 100 - 120)


class UTCArgumentCompatibility(unittest.TestCase):
    def test_running_proof_accepts_trimmed_microseconds(self):
        second = datetime.datetime(2026, 12, 28, 1, 39, 25, tzinfo=datetime.timezone.utc)
        for fraction, micros in (("", 0), (".7", 700000), (".71", 710000), (".709", 709000),
                                 (".7095", 709500), (".70958", 709580), (".709581", 709581)):
            with self.subTest(fraction=fraction):
                self.assertEqual(proof_instant("2026-12-28T01:39:25" + fraction + "Z"),
                                 second.replace(microsecond=micros))
        for suffix in (".Z", ".1234567Z", ".123", "+01:00", "Zjunk"):
            with self.subTest(suffix=suffix), self.assertRaises(ValueError):
                proof_instant("2026-12-28T01:39:25" + suffix)


    def test_accepts_rfc3339_z_and_equivalent_utc_offset(self):
        zulu = restore_proof.utc_argument("2026-12-07T00:00:00Z")
        offset = restore_proof.utc_argument("2026-12-07T00:00:00+00:00")
        self.assertEqual(zulu, offset)
        self.assertEqual(zulu.utcoffset(), datetime.timedelta())

    def test_rejects_non_utc_and_malformed_values(self):
        for value in ("2026-12-07T00:00:00+01:00", "not-an-instant"):
            with self.subTest(value=value):
                with self.assertRaisesRegex(Exception, "expected a UTC instant"):
                    restore_proof.utc_argument(value)


# Observe actual contention before entering the blocking kernel operation.
OBSERVE_WAIT = """
import fcntl, os, pathlib, sys
sys.path.insert(0, sys.argv.pop(1))
marker = pathlib.Path(sys.argv.pop(1))
import helper_generation
if "TEST_CUSTODY_WAIT" in os.environ:
    helper_generation.RESTORE_PROOF_WAIT_SECONDS = float(os.environ["TEST_CUSTODY_WAIT"])
if "TEST_ACTIVE_BUDGET" in os.environ:
    helper_generation.RESTORE_PROOF_ACTIVE_SECONDS = float(os.environ["TEST_ACTIVE_BUDGET"])
original = fcntl.fcntl
def observe(fd, command, region):
    if command == helper_generation.F_OFD_SETLKW:
        try:
            return original(fd, helper_generation.F_OFD_SETLK, region)
        except BlockingIOError:
            marker.touch()
    return original(fd, command, region)
fcntl.fcntl = observe
sys.exit(helper_generation.main())
"""

FAKE_FCD = """
import json, os, pathlib, sqlite3, sys, time
root = pathlib.Path(os.environ["TEST_ROOT"])
command = sys.argv[1]

def option(name):
    return pathlib.Path(sys.argv[sys.argv.index(name) + 1])

def checkpoint(name):
    pending = root / (name + "-pending")
    pending.write_text(SOURCE)
    pending.replace(root / name)
    while not (root / (name + "-continue")).exists():
        time.sleep(0.01)

if command == "backup-push-batch":
    (root / "batch-scratch").write_text(str(list((root / "work").glob("run-*"))))
    checkpoint("batch")
elif command == "backup-fetch":
    bundle = option("--destination") / "bundle"
    bundle.mkdir(parents=True)
    if SOURCE == os.environ.get("TEST_NEWER_LAYOUT"):
        sys.exit('{"error":{"code":"backup_release_mismatch"}}')
    (bundle / "marker").write_text(SOURCE)
    checkpoint("fetch")
    print(json.dumps({"path": str(bundle), "source_instance_id": INSTANCE, "id": "bundle"}))
elif command == "backup-inspect":
    assert (option("--bundle") / "marker").read_text() == SOURCE
    print(json.dumps({"id": "bundle", "state": "verified"}))
elif command == "restore":
    path = option("--data-dir")
    path.mkdir()
    with sqlite3.connect(path / "firecontroller.sqlite") as db:
        db.executescript('''
            CREATE TABLE jobs (id, title, status, updated_at);
            INSERT INTO jobs VALUES ('one', 'proof', 'active', 1);
            CREATE TABLE grants (id);
            CREATE TABLE review_operations (id, state, updated_at);
        ''')
    print(json.dumps({"source_instance_id": INSTANCE, "bundle_id": "bundle"}))
else:
    raise AssertionError(command)
"""


class RestoreProofLocalIO(unittest.TestCase):
    def test_mirror_syncs_metadata_and_parent_directory_in_order(self):
        with tempfile.TemporaryDirectory() as temporary:
            path = Path(temporary) / "mirror.json"
            path.write_text(json.dumps({"state": "running"}))
            events = []
            real_fchmod, real_fsync, real_replace = os.fchmod, os.fsync, os.replace

            def chmod(fd, mode):
                self.assertEqual(mode, 0o600)
                events.append("mode")
                real_fchmod(fd, mode)

            def chown(fd, uid, gid):
                self.assertEqual((uid, gid), (os.getuid(), os.getuid()))
                events.append("owner")

            def sync(fd):
                if stat.S_ISDIR(os.fstat(fd).st_mode):
                    self.assertEqual(os.fstat(fd).st_ino, path.parent.stat().st_ino)
                    self.assertEqual(json.loads(path.read_text()), {"state": "succeeded"})
                    events.append("directory_sync")
                else:
                    self.assertEqual(stat.S_IMODE(os.fstat(fd).st_mode), 0o600)
                    self.assertEqual(json.loads(path.read_text()), {"state": "running"})
                    events.append("file_sync")
                real_fsync(fd)

            def replace(source, destination):
                events.append("replace")
                real_replace(source, destination)

            with (patch.object(restore_proof.os, "fchmod", side_effect=chmod),
                  patch.object(restore_proof.os, "fchown", side_effect=chown),
                  patch.object(restore_proof.os, "fsync", side_effect=sync),
                  patch.object(restore_proof.os, "replace", side_effect=replace)):
                restore_proof.write_mirror(path, os.getuid(), {"state": "succeeded"})

            self.assertEqual(events, ["mode", "owner", "file_sync", "replace", "directory_sync"])
            self.assertEqual(list(path.parent.iterdir()), [path])

    def test_check_database_classifies_unreadable_integrity_and_representative_failures(self):
        path = Path("/synthetic/restore/firecontroller.sqlite")
        problem = sqlite3.OperationalError("dummy SQLite failure")
        with patch.object(restore_proof.sqlite3, "connect", side_effect=problem) as connect:
            with self.assertRaisesRegex(restore_proof.Failure, "^restored_database_unreadable$"):
                restore_proof.check_database(path)
        connect.assert_called_once_with(path.as_uri() + "?mode=ro", uri=True)

        for statement, result in (
            ("PRAGMA integrity_check(5)", "integrity_check_failed"),
            ("SELECT count(*) FROM jobs", "representative_read_failed"),
        ):
            with self.subTest(statement=statement), patch.object(restore_proof.sqlite3, "connect") as connect:
                db = connect.return_value

                def execute(sql):
                    if sql == statement:
                        raise sqlite3.DatabaseError("dummy SQLite failure")
                    if sql == "PRAGMA integrity_check(5)":
                        return iter([("ok",)])
                    cursor = db.cursor.return_value
                    cursor.fetchone.return_value = None
                    return cursor

                db.execute.side_effect = execute
                with self.assertRaisesRegex(restore_proof.Failure, "^" + result + "$"):
                    restore_proof.check_database(path)
                db.close.assert_called_once_with()

    def test_check_database_accepts_valid_empty_jobs_without_writes(self):
        with tempfile.TemporaryDirectory() as temporary:
            path = Path(temporary) / "fresh.sqlite"
            db = sqlite3.connect(path)
            try:
                db.executescript("""
                    CREATE TABLE jobs (id PRIMARY KEY, title, status, updated_at);
                    CREATE TABLE grants (id);
                    CREATE TABLE review_operations (id, state, updated_at);
                    CREATE TABLE job_refs (job_id REFERENCES jobs(id));
                """)
            finally:
                db.close()
            original = path.read_bytes()
            restore_proof.check_database(path)
            self.assertEqual(path.read_bytes(), original)
            # Empty jobs is allowed; a broken foreign-key reference still is not.
            db = sqlite3.connect(path)
            try:
                db.execute("PRAGMA foreign_keys=OFF")
                db.execute("INSERT INTO job_refs VALUES ('missing')")
                db.commit()
            finally:
                db.close()
            with self.assertRaisesRegex(restore_proof.Failure, "^foreign_key_check_failed$"):
                restore_proof.check_database(path)

    def test_check_database_opens_legitimate_escaped_local_path_read_only(self):
        with tempfile.TemporaryDirectory() as temporary:
            directory = Path(temporary) / "local #1?"
            directory.mkdir()
            path = directory / "firecontroller.sqlite"
            db = sqlite3.connect(path)
            try:
                db.executescript("""
                    CREATE TABLE jobs (id, title, status, updated_at);
                    CREATE TABLE grants (id);
                    CREATE TABLE review_operations (id, state, updated_at);
                """)
            finally:
                db.close()
            with patch.object(restore_proof.sqlite3, "connect", wraps=sqlite3.connect) as connect:
                restore_proof.check_database(path)
            connect.assert_called_once_with(path.as_uri() + "?mode=ro", uri=True)

    def test_failed_integrity_check_logs_what_sqlite_found(self):
        with tempfile.TemporaryDirectory() as temporary:
            path = Path(temporary) / "firecontroller.sqlite"
            db = sqlite3.connect(path)
            try:
                db.executescript("""
                    CREATE TABLE jobs (id, title);
                    INSERT INTO jobs VALUES (1, 2);
                    CREATE INDEX jobs_by_id ON jobs (id);
                    PRAGMA writable_schema = 1;
                    UPDATE sqlite_schema SET sql = 'CREATE INDEX jobs_by_id ON jobs (title)' WHERE name = 'jobs_by_id';
                """)
            finally:
                db.close()
            errors = io.StringIO()
            with redirect_stderr(errors), self.assertRaisesRegex(restore_proof.Failure, "integrity_check_failed"):
                restore_proof.check_database(path)
            self.assertIn("missing from index jobs_by_id", errors.getvalue())


class RestoreProofRetainedMetadata(unittest.TestCase):
    def test_keeps_valid_current_instance_metadata(self):
        for size in (0, 5, (1 << 63) - 1):
            for timestamp, canonical in (
                ("2026-12-06T23:59:59.999999999Z", "2026-12-06T23:59:59.999999999Z"),
                ("2026-12-06T23:59:59.123450Z", "2026-12-06T23:59:59.12345Z"),
                ("2026-12-07T00:00:00.0Z", "2026-12-07T00:00:00Z"),
            ):
                with self.subTest(size=size, timestamp=timestamp):
                    mirror = {"instance_id": INSTANCE, "observed_at": "2026-12-07T00:00:00Z"}
                    restore_proof.retain_mirror_metadata(
                        {"instance_id": INSTANCE, "last_success_at": timestamp, "bundle_bytes": size}, mirror
                    )
                    self.assertEqual(mirror["last_success_at"], canonical)
                    self.assertEqual(mirror["bundle_bytes"], size)

    def test_drops_invalid_fields_independently(self):
        stamp = "2026-12-07T00:00:00Z"
        for timestamp in (None, 12, "0001-01-01T00:00:00Z", "2026-02-30T00:00:00Z",
                          "2026-12-07T00:00:00+00:00", "0001-01-01T00:00:00.0Z",
                          "2026-12-07T00:00:00.000000001Z"):
            with self.subTest(timestamp=timestamp):
                mirror = {"instance_id": INSTANCE, "observed_at": stamp}
                restore_proof.retain_mirror_metadata(
                    {"instance_id": INSTANCE, "last_success_at": timestamp, "bundle_bytes": 5}, mirror
                )
                self.assertNotIn("last_success_at", mirror)
                self.assertEqual(mirror["bundle_bytes"], 5)
        for size in (None, True, -1, 1 << 63, 4.0, "5"):
            with self.subTest(size=size):
                mirror = {"instance_id": INSTANCE, "observed_at": stamp}
                restore_proof.retain_mirror_metadata(
                    {"instance_id": INSTANCE, "last_success_at": stamp, "bundle_bytes": size}, mirror
                )
                self.assertEqual(mirror["last_success_at"], stamp)
                self.assertNotIn("bundle_bytes", mirror)

    def test_ignores_other_instance_metadata(self):
        stamp = "2026-12-07T00:00:00Z"
        mirror = {"instance_id": INSTANCE, "observed_at": stamp}
        restore_proof.retain_mirror_metadata(
            {"instance_id": "instance_" + "b" * 32, "last_success_at": stamp, "bundle_bytes": 5}, mirror
        )
        self.assertEqual(mirror, {"instance_id": INSTANCE, "observed_at": stamp})

    def test_backwards_clock_keeps_custody_and_valid_prior_success_ordered(self):
        instance = INSTANCE
        custody = "2026-12-07T00:00:00Z"
        previous = {"instance_id": instance, "observed_at": "2026-12-07T00:01:00Z",
                    "last_success_at": "2026-12-07T00:00:59.000000001Z"}
        sampled = "2026-12-06T23:59:59Z"
        floor = restore_proof.previous_success_floor(previous, instance)
        running = restore_proof.ordered_observation(sampled, custody, floor)
        self.assertEqual(running, previous["last_success_at"])
        self.assertEqual(restore_proof.ordered_observation(sampled, running), running)
        self.assertEqual(restore_proof.ordered_observation(sampled, custody), custody)
        self.assertIsNone(restore_proof.previous_success_floor(previous, "different-instance"))
        self.assertIsNone(restore_proof.previous_success_floor(
            {**previous, "observed_at": custody}, instance
        ))

    def test_disk_check_uses_only_valid_retained_byte_count(self):
        stamp = "2026-12-07T00:00:00Z"
        for size, reason, fetches in ((5, "insufficient_disk", 0), ("unknown", "invalid_helper_output", 1)):
            with self.subTest(size=size):
                previous = {"instance_id": INSTANCE, "last_success_at": stamp, "bundle_bytes": size}
                output, mirrors = io.StringIO(), []
                with (patch.dict(os.environ, {"INVOCATION_ID": INVOCATION_ID}),
                      patch.object(restore_proof, "now", return_value=stamp),
                      patch.object(restore_proof, "open", create=True,
                                   return_value=io.StringIO(json.dumps({"instance_id": INSTANCE}))),
                      patch.object(restore_proof, "read_mirror", return_value=previous),
                      patch.object(restore_proof, "write_mirror",
                                   side_effect=lambda path, uid, value: mirrors.append(value.copy())),
                      patch.object(restore_proof, "clear_scratch"),
                      patch.object(restore_proof.os, "makedirs"),
                      patch.object(restore_proof, "sweep_abandoned_scratch"),
                      patch.object(restore_proof.os, "statvfs", return_value=os.statvfs_result(
                          (2, 2, 0, 0, 7, 0, 0, 0, 0, 0)
                      )),
                      patch.object(restore_proof.tempfile, "mkdtemp", return_value="/synthetic/scratch"),
                      patch.object(restore_proof.signal, "signal"),
                      patch.object(restore_proof, "fcd",
                                   side_effect=restore_proof.Failure("invalid_helper_output")) as command,
                      redirect_stdout(output)):
                    status = restore_proof.main([
                        "--fcd-fd", "3", "--lease-fd", "4", "--custody-acquired-at", stamp,
                        "--attempt-deadline-at", "2026-12-07T02:00:00Z", "--config", "/synthetic/config",
                        "--work", "/synthetic/work", "--mirror", "/synthetic/mirror", "--fetch-attempts", "1",
                    ])
                self.assertEqual(status, 1)
                self.assertEqual(command.call_count, fetches)
                self.assertEqual(json.loads(output.getvalue()),
                                 {"state": "failed", "reason": reason, "free_bytes_before": 14})
                self.assertEqual([mirror["state"] for mirror in mirrors], ["running", "failed"])
                for mirror in mirrors:
                    self.assertEqual(mirror["last_success_at"], stamp)
                    self.assertEqual(mirror.get("bundle_bytes"), 5 if not fetches else None)


    def test_repeated_stop_does_not_interrupt_cleanup_or_final_mirror(self):
        stamp = "2026-12-07T00:00:00Z"
        for first_signal, reason in ((signal.SIGTERM, "proof_interrupted"), (signal.SIGINT, "proof_interrupted"),
                                     (None, "unexpected_error")):
            with self.subTest(first_signal=first_signal):
                handlers, mirrors, cleanups = {}, [], []
                output = io.StringIO()
                previous = {"instance_id": INSTANCE, "last_success_at": stamp, "bundle_bytes": 5}

                def install(sig, new_handler):
                    handlers[sig] = new_handler

                def send(sig):
                    if callable(handlers[sig]):
                        handlers[sig](sig, None)

                def send_ignored():
                    for sig in (signal.SIGTERM, signal.SIGINT):
                        self.assertEqual(handlers[sig], signal.SIG_IGN)
                        send(sig)

                def fetch(*_args, **_kwargs):
                    if first_signal:
                        try:
                            send(first_signal)
                        except restore_proof.ProofInterrupted:
                            send_ignored()
                            raise
                        self.fail("the first signal did not interrupt proof work")
                    raise RuntimeError("synthetic proof failure")

                def cleanup(path):
                    send_ignored()
                    cleanups.append(path)

                with (patch.dict(os.environ, {"INVOCATION_ID": INVOCATION_ID}),
                      patch.object(restore_proof, "now", return_value=stamp),
                      patch.object(restore_proof, "open", create=True,
                                   return_value=io.StringIO(json.dumps({"instance_id": INSTANCE}))),
                      patch.object(restore_proof, "read_mirror", return_value=previous),
                      patch.object(restore_proof, "write_mirror",
                                   side_effect=lambda path, uid, value: mirrors.append(value.copy())),
                      patch.object(restore_proof, "clear_scratch", side_effect=cleanup),
                      patch.object(restore_proof.os, "makedirs"),
                      patch.object(restore_proof, "sweep_abandoned_scratch"),
                      patch.object(restore_proof.os, "statvfs", return_value=os.statvfs_result(
                          (4096, 4096, 0, 100, 100, 0, 0, 0, 0, 0)
                      )),
                      patch.object(restore_proof.tempfile, "mkdtemp", return_value="/synthetic/scratch"),
                      patch.object(restore_proof.signal, "signal", side_effect=install),
                      patch.object(restore_proof, "fcd", side_effect=fetch),
                      redirect_stdout(output)):
                    status = restore_proof.main([
                        "--fcd-fd", "3", "--lease-fd", "4", "--custody-acquired-at", stamp,
                        "--attempt-deadline-at", "2026-12-07T02:00:00Z", "--config", "/synthetic/config",
                        "--work", "/synthetic/work", "--mirror", "/synthetic/mirror", "--fetch-attempts", "1",
                    ])
                self.assertEqual(status, 1)
                self.assertEqual(json.loads(output.getvalue())["reason"], reason)
                self.assertEqual(cleanups, ["/synthetic/scratch"])
                self.assertEqual([state["state"] for state in mirrors], ["running", "failed"])
                self.assertEqual(mirrors[-1]["reason"], reason)
                self.assertEqual(mirrors[-1]["last_success_at"], stamp)


class RestoreProofManagedScratchGuard(unittest.TestCase):
    def test_fdinfo_requires_the_exact_inherited_write_lock(self):
        fd = os.memfd_create("synthetic-proof-lease")
        self.addCleanup(os.close, fd)
        region = struct.pack("@hhqqi0q", fcntl.F_WRLCK, os.SEEK_SET, 0, 1, 0)
        info = os.fstat(fd)
        def read(descriptor):
            return Path(f"/proc/self/fdinfo/{descriptor}").read_text()
        self.assertFalse(restore_proof.has_backup_lease(read(fd), info))
        fcntl.fcntl(fd, getattr(fcntl, "F_OFD_SETLK", 37), region)
        locked = read(fd)
        self.assertTrue(restore_proof.has_backup_lease(locked, info))
        other = os.open(f"/proc/self/fd/{fd}", os.O_RDWR)
        self.addCleanup(os.close, other)
        self.assertFalse(restore_proof.has_backup_lease(read(other), info))
        for malformed in (locked.replace(" WRITE ", " READ "), locked.replace(" 0 0", " 0 1"),
                          locked.replace("OFDLCK", "POSIX"), locked + locked):
            self.assertFalse(restore_proof.has_backup_lease(malformed, info))
        self.assertFalse(restore_proof.has_backup_lease(
            locked, SimpleNamespace(st_dev=info.st_dev, st_ino=info.st_ino + 1)
        ))

    def test_installed_default_and_custom_root_bind_the_named_lease(self):
        for base in ("/var/lib/firecontroller", "/srv/custom-controller"):
            with self.subTest(base=base):
                work = base + "/restore-proof-work"
                script = base + "/operator-health-tools/restore_proof.py"
                offsite = base + "/operator-offsite-v1"
                unit = ("User=root\nUMask=0077\n"
                        f"ExecStart=/usr/bin/python3 -I {offsite}/helper_generation.py restore-proof "
                        f"--selector {offsite}/helper-generation.json --releases {offsite}/releases {script} "
                        f"--config {offsite}/google/offsite.json --work {work} "
                        f"--mirror {base}/operator-health/restore-proof.json --mirror-uid 65532\n")
                def info(ino, mode, uid=0, gid=0):
                    return SimpleNamespace(st_dev=os.makedev(8, 1), st_ino=ino,
                                           st_mode=mode, st_uid=uid, st_gid=gid)
                root = info(1, stat.S_IFDIR | 0o700)
                lease = info(2, stat.S_IFREG | 0o640, gid=65532)
                stats = {9: root, 10: root, 12: info(3, stat.S_IFREG | 0o644), 14: lease, 15: lease}
                for problem in ("none", "wrong-root-mode", "wrong-root-owner", "wrong-named-inode",
                                "wrong-lease-mode", "wrong-unit", "missing-lock"):
                    with self.subTest(problem=problem):
                        altered = stats.copy()
                        if problem == "wrong-root-mode":
                            altered[10] = altered[9] = info(1, stat.S_IFDIR | 0o770)
                        elif problem == "wrong-root-owner":
                            altered[10] = altered[9] = info(1, stat.S_IFDIR | 0o700, uid=123)
                        elif problem == "wrong-named-inode":
                            altered[14] = info(4, stat.S_IFREG | 0o640)
                        elif problem == "wrong-lease-mode":
                            altered[14] = altered[15] = info(2, stat.S_IFREG | 0o660)
                        unit_file = mock_open(read_data=unit.replace("--work " + work, "--work /other")
                                              if problem == "wrong-unit" else unit)
                        unit_file.return_value.fileno.return_value = 12
                        fdinfo = mock_open(read_data="" if problem == "missing-lock"
                                           else "lock: 1: OFDLCK ADVISORY WRITE -1 08:01:2 0 0\n")
                        with (patch.object(restore_proof, "__file__", script),
                              patch.object(restore_proof, "open_directory", side_effect=[10, 11, 13]),
                              patch.object(restore_proof.os, "open", side_effect=[12, 14]),
                              patch.object(restore_proof.os, "close"),
                              patch.object(restore_proof.os, "fstat", side_effect=altered.__getitem__),
                              patch.object(restore_proof.os, "fdopen", unit_file),
                              patch.object(restore_proof, "open", fdinfo, create=True)):
                            self.assertEqual(restore_proof.managed_scratch_custody(work, 9, 15), problem == "none")
                with (patch.object(restore_proof, "__file__", script),
                      patch.object(restore_proof, "open_directory") as opening):
                    self.assertFalse(restore_proof.managed_scratch_custody("/other/restore-proof-work", 9, 15))
                    opening.assert_not_called()

    def test_managed_sweep_is_fd_relative_and_arbitrary_root_reports_leftovers(self):
        for managed in (True, False):
            with (
                self.subTest(managed=managed),
                patch.object(restore_proof, "open_directory", return_value=17),
                patch.object(restore_proof, "managed_scratch_custody", return_value=managed),
                patch.object(restore_proof.os, "listdir", return_value=["run-old", "operator-notes"]),
                patch.object(restore_proof.os, "stat", return_value=SimpleNamespace(st_mode=stat.S_IFDIR)),
                patch.object(restore_proof.os, "close"),
                patch.object(restore_proof.shutil, "rmtree") as remove,
            ):
                if managed:
                    restore_proof.sweep_abandoned_scratch("/synthetic/work", 15)
                    remove.assert_called_once_with("run-old", dir_fd=17)
                else:
                    with self.assertRaisesRegex(restore_proof.Failure, "^scratch_leftovers_unmanaged$"):
                        restore_proof.sweep_abandoned_scratch("/synthetic/work", 15)
                    remove.assert_not_called()

    def test_symlinked_root_and_child_fail_without_removal(self):
        with (patch.object(restore_proof.os, "open", side_effect=[17, OSError("symlink")]) as opened,
              patch.object(restore_proof.os, "close"),
              patch.object(restore_proof.shutil, "rmtree") as remove):
            with self.assertRaisesRegex(restore_proof.Failure, "^scratch_cleanup_failed$"):
                restore_proof.sweep_abandoned_scratch("/symlink", 15)
            opened.assert_called_with("symlink", os.O_RDONLY | os.O_DIRECTORY | os.O_NOFOLLOW, dir_fd=17)
            remove.assert_not_called()
        with (patch.object(restore_proof, "open_directory", return_value=17),
              patch.object(restore_proof, "managed_scratch_custody", return_value=True),
              patch.object(restore_proof.os, "listdir", return_value=["run-old", "run-link"]),
              patch.object(restore_proof.os, "stat", side_effect=[
                  SimpleNamespace(st_mode=stat.S_IFDIR), SimpleNamespace(st_mode=stat.S_IFLNK)]),
              patch.object(restore_proof.os, "close"),
              patch.object(restore_proof.shutil, "rmtree") as remove):
            with self.assertRaisesRegex(restore_proof.Failure, "^scratch_cleanup_failed$"):
                restore_proof.sweep_abandoned_scratch("/synthetic/work", 15)
            remove.assert_not_called()


class RestoreProofScratchCleanup(unittest.TestCase):
    def setUp(self):
        # These fixtures use a fixed custody/deadline pair. Keep the wall
        # clock at custody acquisition while tests exercise monotonic time.
        class FixtureDateTime(datetime.datetime):
            @classmethod
            def now(cls, tz=None):
                return cls(2026, 12, 7, tzinfo=datetime.timezone.utc).astimezone(tz)

        wall_clock = patch.object(restore_proof.datetime, "datetime", FixtureDateTime)
        wall_clock.start()
        self.addCleanup(wall_clock.stop)
        temporary = tempfile.TemporaryDirectory()
        self.addCleanup(temporary.cleanup)
        self.root = Path(temporary.name)
        self.work = self.root / "work"
        self.mirror = self.root / "mirror.json"
        self.config = self.root / "offsite.json"
        self.config.write_text(json.dumps({"instance_id": INSTANCE}))
        self.previous = {"instance_id": INSTANCE, "last_success_at": "2026-12-06T00:00:00Z", "bundle_bytes": 5}
        self.mirror.write_text(json.dumps(self.previous))

    def run_proof(self, fetch_attempts="2", install_handler=None):
        output = io.StringIO()
        with (patch.dict(os.environ, {"INVOCATION_ID": INVOCATION_ID}),
              patch.object(restore_proof.signal, "signal", side_effect=install_handler), redirect_stdout(output)):
            status = restore_proof.main(self.arguments(3, 4, fetch_attempts))
        return status, json.loads(output.getvalue())

    def arguments(self, fcd_fd, lease_fd, fetch_attempts="1"):
        return ["--fcd-fd", str(fcd_fd), "--lease-fd", str(lease_fd),
                "--custody-acquired-at", "2026-12-07T00:00:00Z", "--attempt-deadline-at", "2026-12-07T02:00:00Z",
                "--config", str(self.config), "--work", str(self.work),
                "--mirror", str(self.mirror), "--fetch-attempts", fetch_attempts]

    def test_sigint_during_retry_sleep_publishes_failed_mirror_and_protects_cleanup(self):
        handlers = {}
        clear = restore_proof.clear_scratch
        write = restore_proof.write_mirror

        def install(sig, handler):
            self.assertIn(sig, (signal.SIGTERM, signal.SIGINT))
            handlers[sig] = handler

        def send(sig):
            if callable(handlers[sig]):
                handlers[sig](sig, None)

        def failed_fetch(*_args, **_kwargs):
            (next(self.work.iterdir()) / "scratch-data").write_bytes(b"inert fixture")
            raise restore_proof.Failure("synthetic_fetch_failed")

        def interrupt_sleep(_seconds):
            send(signal.SIGINT)
            self.fail("SIGINT did not interrupt retry sleep")

        def repeated_signals():
            for sig in (signal.SIGINT, signal.SIGTERM):
                self.assertEqual(handlers[sig], signal.SIG_IGN)
                send(sig)

        def observe_cleanup(path):
            if Path(path).name.startswith("run-"):
                repeated_signals()
            clear(path)

        def observe_mirror(path, uid, body):
            if body["state"] != "running":
                repeated_signals()
            write(path, uid, body)

        with (patch.object(restore_proof, "fcd", side_effect=failed_fetch),
              patch.object(restore_proof.time, "sleep", side_effect=interrupt_sleep),
              patch.object(restore_proof, "clear_scratch", side_effect=observe_cleanup),
              patch.object(restore_proof, "write_mirror", side_effect=observe_mirror)):
            status, report = self.run_proof(install_handler=install)
        self.assertEqual((status, report["state"], report["reason"]), (1, "failed", "proof_interrupted"))
        mirror = json.loads(self.mirror.read_text())
        self.assertEqual((mirror["state"], mirror["reason"]), ("failed", "proof_interrupted"))
        self.assertEqual(mirror["completed_at"], mirror["observed_at"])
        self.assertEqual(mirror["last_success_at"], self.previous["last_success_at"])
        self.assertEqual(mirror["bundle_bytes"], self.previous["bundle_bytes"])
        self.assertEqual(list(self.work.iterdir()), [])

    def assert_cleanup_failure(self, status, report):
        self.assertEqual(status, 1)
        self.assertEqual((report["state"], report["reason"]), ("failed", "scratch_cleanup_failed"))
        self.assertLessEqual(set(report), {"state", "reason", "free_bytes_before"})
        mirror = json.loads(self.mirror.read_text())
        self.assertEqual((mirror["state"], mirror["reason"]), ("failed", "scratch_cleanup_failed"))
        self.assertEqual(mirror["last_success_at"], self.previous["last_success_at"])
        self.assertEqual(mirror["bundle_bytes"], self.previous["bundle_bytes"])
        self.assertEqual(mirror["completed_at"], mirror["observed_at"])
        self.assertNotIn(str(self.root), self.mirror.read_text())

    def test_non_object_previous_mirror_can_publish_running_then_failed(self):
        write = restore_proof.write_mirror
        for prior in ("[]", "null", '"scalar"'):
            with self.subTest(prior=prior):
                self.mirror.write_text(prior)
                observations = []

                def observe(path, uid, body):
                    observations.append(body.copy())
                    write(path, uid, body)

                with (patch.object(restore_proof, "write_mirror", side_effect=observe),
                      patch.object(restore_proof, "fcd", side_effect=restore_proof.Failure("synthetic_fetch_failed")),
                      patch.object(restore_proof.time, "sleep")):
                    status, report = self.run_proof()
                self.assertEqual((status, report["state"]), (1, "failed"))
                self.assertEqual([body["state"] for body in observations], ["running", "failed"])
                final = json.loads(self.mirror.read_text())
                self.assertEqual(final["reason"], "fetch_failed")
                self.assertNotIn("last_success_at", final)
                self.assertNotIn("bundle_bytes", final)
                self.assertEqual(list(self.work.iterdir()), [])

    def test_invalid_helper_stdout_retries_after_cleanup_and_preserves_previous_result(self):
        self.work.mkdir()
        unrelated = self.work / "unrelated-sentinel"
        unrelated.write_text("not owned by this run")
        attempts = []

        start = subprocess.Popen

        def synthetic_start(argv, **kwargs):
            self.assertEqual(argv[1], "backup-fetch")
            destination = Path(argv[-1])
            self.assertFalse(destination.exists(), "retry kept earlier incomplete fetch")
            destination.mkdir()
            (destination / "partial").touch()
            attempts.append(destination)
            return start(["echo", "{" if len(attempts) == 1 else "[]"], **{**kwargs, "pass_fds": ()})

        with (patch.object(restore_proof.subprocess, "Popen", side_effect=synthetic_start),
              patch.object(restore_proof.time, "sleep") as sleep,
              patch.object(restore_proof, "check_database") as database):
            status, report = self.run_proof()
        self.assertEqual((status, report["state"], report["reason"]), (1, "failed", "invalid_helper_output"))
        self.assertEqual(len(attempts), 2)
        self.assertEqual(attempts[0], attempts[1])
        # Waiting for a real process to end also sleeps, for a moment at a time.
        self.assertEqual(sleep.call_args_list.count(call(600)), 1)
        database.assert_not_called()
        mirror = json.loads(self.mirror.read_text())
        self.assertEqual((mirror["state"], mirror["reason"]), ("failed", "invalid_helper_output"))
        self.assertEqual(mirror["last_success_at"], self.previous["last_success_at"])
        self.assertEqual(mirror["bundle_bytes"], self.previous["bundle_bytes"])
        self.assertNotIn(str(self.root), self.mirror.read_text())
        self.assertEqual(list(self.work.iterdir()), [unrelated])
        self.assertEqual(unrelated.read_text(), "not owned by this run")

    def test_final_cleanup_failure_never_publishes_success(self):
        def synthetic_command(fds, command, *args, timeout):
            if command == "backup-fetch":
                bundle = Path(args[-1]) / "dummy"
                bundle.mkdir(parents=True)
                return {"path": str(bundle), "source_instance_id": INSTANCE, "id": "synthetic"}
            if command == "backup-inspect":
                return {"id": "synthetic", "state": "verified"}
            self.assertEqual(command, "restore")
            Path(args[3]).mkdir()
            return {"source_instance_id": INSTANCE, "bundle_id": "synthetic"}

        with (patch.object(restore_proof, "fcd", side_effect=synthetic_command),
              patch.object(restore_proof, "check_database") as database,
              patch.object(restore_proof.shutil, "rmtree", side_effect=PermissionError(str(self.root)))):
            status, report = self.run_proof()
        database.assert_called_once()
        self.assert_cleanup_failure(status, report)
        self.assertEqual(len(list(self.work.iterdir())), 1)

    @unittest.skipIf(sys.version_info < (3, 11), "rmtree(dir_fd=) needs Python 3.11; the server has it")
    def test_next_run_clears_an_abandoned_scratch_copy_or_fails(self):
        self.work.mkdir()
        (self.work / "run-abandoned").mkdir()
        (self.work / "operator-notes").mkdir()
        with (patch.object(restore_proof, "managed_scratch_custody", return_value=True),
              patch.object(restore_proof, "fcd", side_effect=restore_proof.Failure("invalid_helper_output")),
              patch.object(restore_proof.time, "sleep")):
            status, report = self.run_proof()
            self.assertEqual((status, report["reason"]), (1, "invalid_helper_output"))
            self.assertEqual([path.name for path in self.work.iterdir()], ["operator-notes"])
            (self.work / "run-abandoned").mkdir()
            with patch.object(restore_proof.shutil, "rmtree", side_effect=PermissionError):
                self.assert_cleanup_failure(*self.run_proof())
            self.assertTrue((self.work / "run-abandoned").exists())

    def test_failed_fetch_cleanup_with_retained_destination_stops_before_retry(self):
        remove = shutil.rmtree

        def failed_fetch(fds, command, *args, timeout):
            self.assertEqual(command, "backup-fetch")
            Path(args[-1]).mkdir()
            raise restore_proof.Failure("synthetic_fetch_failed")

        def interrupted_fetch_cleanup(path, *args, **kwargs):
            if Path(path).name == "fetched":
                raise FileNotFoundError(str(self.root / "omitted-child"))
            return remove(path, *args, **kwargs)

        with (patch.object(restore_proof, "fcd", side_effect=failed_fetch) as command,
              patch.object(restore_proof.shutil, "rmtree", side_effect=interrupted_fetch_cleanup),
              patch.object(restore_proof.time, "sleep") as sleep):
            status, report = self.run_proof()
        command.assert_called_once()
        sleep.assert_not_called()
        self.assert_cleanup_failure(status, report)
        self.assertEqual(list(self.work.iterdir()), [])

    def test_scratch_stays_unless_every_helper_process_is_known_to_be_gone(self):
        def still_running(_before):
            raise restore_proof.HelperStillRunning

        def still_running_with_a_stop_waiting(before):
            os.kill(os.getpid(), signal.SIGTERM)  # blocked until fcd unblocks it
            still_running(before)

        def stop_before_the_processes_are_ended(how, signals):
            if how == signal.SIG_BLOCK:
                raise restore_proof.ProofInterrupted

        cases = (("end_children", still_running), ("end_children", still_running_with_a_stop_waiting),
                 ("end_children", PermissionError("synthetic")), ("pthread_sigmask", stop_before_the_processes_are_ended))
        for index, (name, effect) in enumerate(cases):
            with (self.subTest(effect=effect), open("/bin/true", "rb") as helper, open(self.config, "rb") as lease,
                  patch.object(self, "work", self.root / f"work-{index}"),
                  patch.object(restore_proof, "helpers_ended", True), ExitStack() as cleanup):
                self.mirror.write_text(json.dumps(self.previous))
                for stop in restore_proof.STOP_SIGNALS:
                    cleanup.callback(signal.signal, stop, signal.getsignal(stop))
                target = restore_proof if name == "end_children" else restore_proof.signal
                output = io.StringIO()
                with (patch.dict(os.environ, {"INVOCATION_ID": INVOCATION_ID}), redirect_stdout(output),
                      patch.object(target, name, side_effect=effect) as injected, patch.object(restore_proof, "clear_scratch") as clear):
                    status = restore_proof.main(self.arguments(helper.fileno(), lease.fileno()))
                injected.assert_called()
                report = json.loads(output.getvalue())
                self.assertEqual((status, report["state"], report["reason"]), (1, "failed", "helper_still_running"))
                self.assertEqual(json.loads(self.mirror.read_text())["reason"], "helper_still_running")
                clear.assert_not_called()

    def test_a_helper_that_never_started_leaves_nothing_behind(self):
        with (open(self.config, "rb") as not_a_program, patch.object(restore_proof.signal, "signal"),
              patch.dict(os.environ, {"INVOCATION_ID": INVOCATION_ID}), redirect_stdout(io.StringIO()) as output):
            restore_proof.main(self.arguments(not_a_program.fileno(), not_a_program.fileno()))
        self.assertEqual(json.loads(output.getvalue())["reason"], "unexpected_error")
        self.assertEqual(list(self.work.iterdir()), [])

    def test_absent_fetch_destination_allows_bounded_retry(self):
        with (patch.object(restore_proof, "fcd", side_effect=restore_proof.Failure("synthetic_fetch_failed")) as command,
              patch.object(restore_proof.time, "sleep") as sleep):
            status, report = self.run_proof()
        self.assertEqual(status, 1)
        self.assertEqual(report["reason"], "fetch_failed")
        self.assertEqual(command.call_count, 2)
        sleep.assert_called_once()
        self.assertEqual(list(self.work.iterdir()), [])

    def test_stages_share_the_two_hour_budget_and_name_their_own_failure(self):
        for slow, reason, commands in (("backup-fetch", "fetch_failed", ["backup-fetch", "backup-fetch"]),
                                       ("restore", "timed_out", ["backup-fetch", "backup-inspect", "restore"])):
            with self.subTest(slow=slow):
                clock, calls = [0.0], []

                def command(fds, name, *args, timeout):
                    calls.append(name)
                    self.assertLessEqual(clock[0] + timeout, 7200 - restore_proof.STOP_MARGIN_SECONDS)
                    if name == slow:
                        clock[0] += timeout
                        raise restore_proof.subprocess.TimeoutExpired(name, timeout)
                    clock[0] += min(timeout, 2900)
                    return {"path": "bundle", "id": "synthetic", "state": "verified", "source_instance_id": INSTANCE}

                def sleep(seconds):
                    clock[0] += seconds

                with (patch.object(restore_proof, "fcd", side_effect=command),
                      patch.object(restore_proof.time, "monotonic", side_effect=lambda: clock[0]),
                      patch.object(restore_proof.time, "sleep", side_effect=sleep)):
                    status, report = self.run_proof("5")
                self.assertEqual((status, report["reason"], calls), (1, reason, commands))
                self.assertEqual(json.loads(self.mirror.read_text())["reason"], reason)


# Starts a writer in a process group of its own, as the real helper starts its
# provider. The writer ignores a polite stop and holds the output pipe open.
FAKE_HELPER = """#!/usr/bin/python3
import os, pathlib, signal, subprocess, sys, time
mode, root = sys.argv[1], pathlib.Path(sys.argv[2])
writer = subprocess.Popen([sys.executable, "-c", '''
import os, pathlib, signal, sys, time
signal.signal(signal.SIGTERM, signal.SIG_IGN)
root = pathlib.Path(sys.argv[1])
(root / "writer.tmp").write_text(str(os.getpid()))
(root / "writer.tmp").rename(root / "writer")
while True:
    (root / "part").write_text("x")
    time.sleep(0.01)
''', str(root)], start_new_session=True)
while not (root / "writer").exists():
    time.sleep(0.01)
def stop(*_):
    writer.kill()
    writer.wait()
    (root / "cancelled").touch()
    sys.exit(1)
if mode == "leaves":
    print("{}")
    sys.exit(0)
signal.signal(signal.SIGTERM, stop if mode == "polite" else signal.SIG_IGN)
time.sleep(60)
"""


class RestoreProofHelperProcesses(unittest.TestCase):
    def helper(self, mode, timeout):
        temporary = tempfile.TemporaryDirectory()
        self.addCleanup(temporary.cleanup)
        root = Path(temporary.name)
        script = root / "helper"
        script.write_text(FAKE_HELPER)
        script.chmod(0o500)
        fd = os.open(script, os.O_RDONLY)
        self.addCleanup(os.close, fd)
        bystander = subprocess.Popen(["sleep", "60"])
        self.addCleanup(lambda: (bystander.kill(), bystander.wait()))
        try:
            with patch.object(restore_proof, "HELPER_STOP_SECONDS", 0.5 if mode == "stubborn" else 5):
                return root, restore_proof.fcd((fd,), mode, str(root), timeout=timeout)
        except subprocess.TimeoutExpired as error:
            return root, error
        finally:
            with self.assertRaises(ProcessLookupError):
                os.kill(int((root / "writer").read_text()), 0)
            self.assertIsNone(bystander.poll(), "an unrelated child was stopped")

    def test_a_timeout_ends_the_helper_and_its_provider_before_returning(self):
        root, outcome = self.helper("stubborn", 1)
        self.assertIsInstance(outcome, subprocess.TimeoutExpired)
        self.assertFalse((root / "cancelled").exists())
        root, outcome = self.helper("polite", 1)
        self.assertIsInstance(outcome, subprocess.TimeoutExpired)
        self.assertTrue((root / "cancelled").exists(), "the helper had no chance to cancel its provider")

    def test_a_process_the_helper_left_behind_is_ended_too(self):
        # Detached from the output pipe, as a daemonised leftover would be.
        with patch(__name__ + ".FAKE_HELPER", FAKE_HELPER.replace("start_new_session=True", "start_new_session=True, stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL")):
            self.assertEqual(self.helper("leaves", 5)[1], {})

    def test_processes_that_cannot_be_ended_are_reported(self):
        with patch.object(restore_proof, "children", return_value={1, 2}), \
                patch.object(restore_proof, "REAP_SECONDS", 0.05), \
                patch.object(restore_proof.os, "kill") as kill, patch.object(restore_proof.os, "waitpid"), \
                self.assertRaisesRegex(restore_proof.Failure, "helper_still_running"):
            restore_proof.end_children({1})
        self.assertEqual({call.args[0] for call in kill.call_args_list}, {2})


class HeldDownload(http.server.BaseHTTPRequestHandler):
    """Just enough S3 for one backup whose archive download never finishes."""
    protocol_version = "HTTP/1.1"

    def log_message(self, *_):
        pass

    def do_HEAD(self):
        self.do_GET()

    def do_GET(self):
        path, _, query = self.path.partition("?")
        name = urllib.parse.unquote(path).removeprefix("/bucket/")
        sizes = {key: len(body) for key, body in self.server.objects.items()} | {self.server.archive: ARCHIVE_BYTES}
        if name in sizes:
            self.send_response(200)
            self.send_header("Content-Length", str(sizes[name]))
            self.send_header("ETag", '"' + "0" * 32 + '"')
            self.send_header("Last-Modified", "Mon, 07 Dec 2026 00:00:00 GMT")
            self.end_headers()
            if self.command == "HEAD":
                return
            if name != self.server.archive:
                self.wfile.write(self.server.objects[name])
                return
            self.close_connection = True
            try:
                while not self.server.stopped.wait(0.02):
                    self.wfile.write(bytes(4096))
                    self.server.flowing.set()
            except OSError:
                self.server.dropped.set()
            return
        prefix = urllib.parse.parse_qs(query).get("prefix", [""])[0]
        rows = "".join("<Contents><Key>%s</Key><Size>%d</Size><LastModified>2026-12-07T00:00:00.000Z</LastModified>"
                       "<ETag>&quot;%s&quot;</ETag><StorageClass>STANDARD</StorageClass></Contents>" % (key, size, "0" * 32)
                       for key, size in sorted(sizes.items()) if "prefix=" in query and key.startswith(prefix))
        body = ("<ListBucketResult><Name>bucket</Name><IsTruncated>false</IsTruncated>" + rows + "</ListBucketResult>").encode()
        self.send_response(200 if "prefix=" in query else 404)
        self.send_header("Content-Type", "application/xml")
        self.send_header("Content-Length", str(len(body)))
        self.end_headers()
        if self.command != "HEAD":
            self.wfile.write(body)


ARCHIVE_BYTES = 64 << 20


@unittest.skipUnless(os.environ.get("FC_TEST_RCLONE") and os.environ.get("FC_TEST_FCD"),
                     "make offsite-smoke runs this with the pinned rclone and a built fcd")
class RestoreProofRealTransport(unittest.TestCase):
    """The real helper and rclone, stopped while rclone is writing a download from a local server."""

    def setUp(self):
        temporary = tempfile.TemporaryDirectory()
        self.addCleanup(temporary.cleanup)
        self.root = Path(temporary.name).resolve()
        self.rclone = Path(os.environ["FC_TEST_RCLONE"]).resolve()
        backup = "backup_" + "b" * 32
        receipt = json.dumps({"version": 1, "id": backup, "instance_id": INSTANCE, "snapshot_finished_at": "2026-12-07T00:00:00Z",
                              "event_sequence": 1, "archive_sha256": "0" * 64, "archive_bytes": ARCHIVE_BYTES}).encode()
        self.server = http.server.ThreadingHTTPServer(("127.0.0.1", 0), HeldDownload)
        self.server.daemon_threads = True
        prefix = "backups/" + INSTANCE + "/"
        self.server.objects = {prefix + "latest.json": receipt, prefix + backup + "/receipt.json": receipt}
        self.server.archive = prefix + backup + "/archive.tar.gz"
        self.server.flowing, self.server.dropped, self.server.stopped = (threading.Event() for _ in range(3))
        threading.Thread(target=self.server.serve_forever, daemon=True).start()
        self.addCleanup(self.server.server_close)
        self.addCleanup(self.server.shutdown)
        self.addCleanup(self.server.stopped.set)
        for name in ("source", "state"):
            (self.root / name).mkdir(mode=0o700)
        self.private("rclone.conf", "[store]\ntype = s3\nprovider = Other\naccess_key_id = fixture\nsecret_access_key = fixture\n"
                     "endpoint = http://127.0.0.1:%d\nregion = us-east-1\nforce_path_style = true\n" % self.server.server_port)
        self.private("offsite.json", json.dumps({
            "version": 1, "source_root": str(self.root / "source"), "instance_id": INSTANCE, "state_dir": str(self.root / "state"),
            "rclone_binary": str(self.rclone), "rclone_config": str(self.root / "rclone.conf"), "remote": "store:bucket/backups",
            "keep": 1, "timeout": "5m", "max_bundle_bytes": 1 << 30}))
        self.private("lease", "")

    def private(self, name, text):
        (self.root / name).write_text(text)
        (self.root / name).chmod(0o600)

    def transfers(self):
        """This test's own rclone processes, found by their private configuration."""
        found = []
        for process in Path("/proc").glob("[0-9]*"):
            try:
                arguments = (process / "cmdline").read_bytes().split(b"\0")
            except OSError:
                continue
            if arguments[0] == os.fsencode(self.rclone) and os.fsencode(self.root / "rclone.conf") in arguments:
                found.append(int(process.name))
        return found

    def downloaded(self):
        return sum(path.stat().st_size for path in (self.root / "state").rglob("fetch.tar.gz*"))

    def wait_until(self, ready):
        deadline = time.monotonic() + 30
        while not ready():
            if time.monotonic() > deadline:
                return False
            time.sleep(0.01)
        return True

    def test_rclone_has_stopped_writing_before_scratch_is_cleared(self):
        real_fcd, real_clear = restore_proof.fcd, restore_proof.clear_scratch
        for mode in ("timed out", "helper killed", "stop requested"):
            with self.subTest(mode=mode):
                self.server.flowing.clear()
                self.server.dropped.clear()
                seen = {"writing": False, "at clean-up": []}

                def stop_while_writing(helper):
                    if not self.wait_until(self.server.flowing.is_set):
                        return
                    before = self.downloaded()
                    seen["writing"] = self.wait_until(lambda: self.downloaded() > before) and len(self.transfers()) == 1
                    if mode == "helper killed":
                        os.kill(helper(), signal.SIGKILL)
                    elif mode == "stop requested":
                        os.kill(os.getpid(), signal.SIGTERM)

                def fcd(fds, *arguments, timeout):
                    known = restore_proof.children()
                    watcher = threading.Thread(target=stop_while_writing, daemon=True,
                                               args=(lambda: next(iter(restore_proof.children() - known)),))
                    watcher.start()
                    try:
                        return real_fcd(fds, *arguments, timeout=8 if mode == "timed out" else 60)
                    finally:
                        watcher.join()

                def clear_scratch(path):
                    seen["at clean-up"].append((self.transfers(), self.downloaded()))
                    real_clear(path)

                for stop in restore_proof.STOP_SIGNALS:
                    self.addCleanup(signal.signal, stop, signal.getsignal(stop))
                with (open(os.environ["FC_TEST_FCD"], "rb") as helper, open(self.root / "lease", "r+b") as lease,
                      patch.dict(os.environ, {"INVOCATION_ID": INVOCATION_ID}), redirect_stdout(io.StringIO()) as output,
                      patch.object(restore_proof, "fcd", fcd), patch.object(restore_proof, "clear_scratch", clear_scratch)):
                    status = restore_proof.main([
                        "--fcd-fd", str(helper.fileno()), "--lease-fd", str(lease.fileno()),
                        "--custody-acquired-at", "2026-12-07T00:00:00Z", "--attempt-deadline-at", "2026-12-07T02:00:00Z",
                        "--config", str(self.root / "offsite.json"), "--work", str(self.root / "work"),
                        "--mirror", str(self.root / "mirror.json"), "--fetch-attempts", "1"])
                reason = "proof_interrupted" if mode == "stop requested" else "fetch_failed"
                self.assertEqual((status, json.loads(output.getvalue())["reason"]), (1, reason))
                self.assertTrue(seen["writing"], "rclone was not writing when it was stopped")
                self.assertTrue(seen["at clean-up"])
                self.assertEqual({tuple(running) for running, _ in seen["at clean-up"]}, {()}, "rclone was alive at clean-up")
                self.assertTrue(self.server.dropped.wait(5), "the download stayed open")
                self.assertEqual({size for _, size in seen["at clean-up"]}, {self.downloaded()}, "the download grew after clean-up")
                self.assertEqual(list((self.root / "work").iterdir()), [])


class RestoreProofExclusion(unittest.TestCase):
    def setUp(self):
        temporary = tempfile.TemporaryDirectory()
        self.addCleanup(temporary.cleanup)
        self.root = Path(temporary.name)
        self.selector = self.root / "generation.json"
        self.phase = self.root / "phase.lock"
        self.phase.touch(mode=0o600)
        self.releases = self.root / "releases"
        self.work = self.root / "work"
        self.mirror = self.root / "mirror.json"
        self.config = self.root / "offsite.json"
        self.config.write_text(json.dumps({"instance_id": INSTANCE}))
        self.old = self.write_helper(OLD)
        self.new = self.write_helper(NEW)
        self.lease = generation.ensure_generation_lease(self.selector, self.phase)
        generation.write_record(self.selector, self.old, access_from=self.phase)

    def write_helper(self, source):
        path = self.releases / source / "fcd"
        path.parent.mkdir(parents=True)
        path.write_text(f"#!/usr/bin/python3\nSOURCE = {source!r}\nINSTANCE = {INSTANCE!r}\n" + FAKE_FCD)
        path.chmod(0o555)
        return {"source": source, "sha256": generation.sha256(path)}

    def start(self, role, **fixture_environment):
        marker = self.root / (role + "-waiting")
        common = ["--selector", str(self.selector), "--releases", str(self.releases)]
        if role == "batch":
            template = [str(self.releases / OLD / "fcd"), "backup-push-batch", "--config", str(self.config)]
            args = ["launch", "--role", "batch", *common, "--argv-b64", generation._encode_argv(template)]
        else:
            args = ["restore-proof", *common, str(PROOF / "restore_proof.py"),
                    "--config", str(self.config), "--work", str(self.work),
                    "--mirror", str(self.mirror), "--fetch-attempts", "1"]
        process = subprocess.Popen(
            [sys.executable, "-c", OBSERVE_WAIT, str(DEPLOY), str(marker), *args],
            env={**os.environ, "TEST_ROOT": str(self.root), "FC_OFFSITE_BATCH_ACTIVE_TIMEOUT": "75m",
                 "INVOCATION_ID": INVOCATION_ID, **fixture_environment},
            start_new_session=True, stdout=subprocess.PIPE, stderr=subprocess.PIPE, text=True,
        )
        self.addCleanup(self.stop, process)
        return process

    def stop(self, process):
        if process.poll() is None:
            os.killpg(process.pid, signal.SIGKILL)
        process.communicate(timeout=5)

    def wait_for(self, filename, process):
        path = self.root / filename
        deadline = time.monotonic() + 5
        while not path.exists() and process.poll() is None and time.monotonic() < deadline:
            time.sleep(0.01)
        if process.poll() is not None:
            self.fail(f"exited while waiting for {filename}: {process.communicate()}")
        self.assertTrue(path.exists(), filename)
        return path.read_text()

    def finish(self, process):
        stdout, stderr = process.communicate(timeout=5)
        self.assertEqual(process.returncode, 0, (stdout, stderr))

    def test_proof_waits_for_batch_before_allocating_scratch(self):
        batch = self.start("batch")
        self.wait_for("batch", batch)
        proof = self.start("proof")
        self.wait_for("proof-waiting", proof)
        self.assertFalse(self.work.exists())
        self.assertFalse(self.mirror.exists())
        before_release = datetime.datetime.now(datetime.timezone.utc)
        (self.root / "batch-continue").touch()
        self.finish(batch)
        self.wait_for("fetch", proof)
        running = json.loads(self.mirror.read_text())
        self.assertEqual(running["version"], 2)
        self.assertEqual(running["state"], "running")
        self.assertEqual(running["attempt_id"], INVOCATION_ID)
        self.assertNotIn("completed_at", running)
        custody = proof_instant(running["custody_acquired_at"])
        deadline = proof_instant(running["attempt_deadline_at"])
        self.assertGreaterEqual(custody, before_release)
        self.assertEqual(deadline - custody, datetime.timedelta(hours=2))
        self.assertEqual(running["last_attempt_at"], running["custody_acquired_at"])
        (self.root / "fetch-continue").touch()
        self.finish(proof)
        result = json.loads(self.mirror.read_text())
        self.assertEqual(result["state"], "succeeded")
        for field in ("attempt_id", "custody_acquired_at", "attempt_deadline_at"):
            self.assertEqual(result[field], running[field])
        self.assertEqual(result["completed_at"], result["observed_at"])
        self.assertEqual(result["last_success_at"], result["completed_at"])
        self.assertEqual(list(self.work.iterdir()), [])

    def test_custody_wait_expires_without_creating_an_attempt(self):
        batch = self.start("batch")
        self.wait_for("batch", batch)
        proof = self.start("proof", TEST_CUSTODY_WAIT="0.1")
        _, stderr = proof.communicate(timeout=5)
        self.assertEqual(proof.returncode, 1)
        self.assertIn("timed out waiting for storage custody", stderr)
        self.assertFalse(self.work.exists())
        self.assertFalse(self.mirror.exists())
        (self.root / "batch-continue").touch()
        self.finish(batch)

    def test_active_budget_interrupts_an_unfinished_proof(self):
        proof = self.start("proof", TEST_ACTIVE_BUDGET="2")
        self.wait_for("fetch", proof)
        proof.communicate(timeout=5)
        self.assertEqual(proof.returncode, 124)
        result = json.loads(self.mirror.read_text())
        self.assertEqual((result["state"], result["reason"]), ("failed", "proof_interrupted"))
        self.assertEqual(list(self.work.iterdir()), [])

    def test_batch_waits_for_proof_but_deploy_can_switch_and_prune(self):
        proof = self.start("proof")
        self.assertEqual(self.wait_for("fetch", proof), OLD)
        batch = self.start("batch")
        self.wait_for("batch-waiting", batch)
        self.assertFalse((self.root / "batch").exists())

        with deploy_host.flock_wait(self.lease), deploy_host.flock_wait(self.phase):
            generation.write_record(self.selector, self.new)
            shutil.rmtree(self.releases / OLD)

        # Inspection and inactive restore use the same executable after unlink.
        (self.root / "fetch-continue").touch()
        self.finish(proof)
        self.assertEqual(json.loads(self.mirror.read_text())["state"], "succeeded")
        self.assertEqual(self.wait_for("batch", batch), NEW)
        self.assertEqual((self.root / "batch-scratch").read_text(), "[]")
        with self.assertRaisesRegex(deploy_host.DeployError, "another host deploy holds"):
            deploy_host.flock_wait(self.lease)
        (self.root / "batch-continue").touch()
        self.finish(batch)

    def test_copy_from_before_the_upgrade_uses_the_previous_release(self):
        generation.write_record(self.selector, self.new, self.old, access_from=self.phase)
        proof = self.start("proof", TEST_NEWER_LAYOUT=NEW)
        self.assertEqual(self.wait_for("fetch", proof), OLD)
        (self.root / "fetch-continue").touch()
        stdout, stderr = proof.communicate(timeout=5)
        self.assertEqual(proof.returncode, 0, (stdout, stderr))
        self.assertTrue(json.loads(stdout)["used_previous_release"])
        self.assertEqual(json.loads(self.mirror.read_text())["state"], "succeeded")

    def test_copy_no_kept_release_can_read_names_the_mismatch(self):
        proof = self.start("proof", TEST_NEWER_LAYOUT=OLD)
        proof.communicate(timeout=5)
        self.assertEqual(proof.returncode, 1)
        result = json.loads(self.mirror.read_text())
        self.assertEqual((result["state"], result["reason"]), ("failed", "backup_release_mismatch"))

    def test_terminated_proof_cleans_scratch_before_releasing_batch(self):
        previous = {"version": 1, "instance_id": INSTANCE, "last_success_at": "2026-12-06T00:00:00Z", "bundle_bytes": 5}
        self.mirror.write_text(json.dumps(previous))
        proof = self.start("proof")
        self.wait_for("fetch", proof)
        batch = self.start("batch")
        self.wait_for("batch-waiting", batch)

        proof.terminate()
        proof.communicate(timeout=5)
        result = json.loads(self.mirror.read_text())
        self.assertEqual(result["state"], "failed")
        self.assertEqual(result["reason"], "proof_interrupted")
        self.assertEqual(result["last_success_at"], previous["last_success_at"])
        self.assertEqual(result["bundle_bytes"], previous["bundle_bytes"])
        self.assertEqual(result["completed_at"], result["observed_at"])
        self.wait_for("batch", batch)
        self.assertEqual((self.root / "batch-scratch").read_text(), "[]")
        (self.root / "batch-continue").touch()
        self.finish(batch)


if __name__ == "__main__":
    unittest.main()
