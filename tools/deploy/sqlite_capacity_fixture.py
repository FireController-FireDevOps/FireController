"""Disposable CI witness only; never use on a production or shared volume.

Run only through the host-side disposable volume qualification in
qualify_fixture_storage.sh, outside the packaged launcher. The launcher-internal
/data path is not an admitted candidate. The host-side job records a separate
syscall trace; SQLITE_FULL alone is not counted as proof.
"""
import argparse
from contextlib import ExitStack, contextmanager, nullcontext
import json
import os
from pathlib import Path
import sqlite3

from rehearsal_storage import StorageRefusal, opened_mount_id


CHUNK = 256 * 1024
TEMP_SAMPLE_MINIMUM = 2 * 1024 * 1024  # Match the qualified CI TEMP sample size.
FIXTURE_CEILING = 96 * 1024 * 1024
DATABASE_CEILING = 8 * 1024 * 1024


def run(directory, kind, total_bytes, emit):
    """Bounded real SQLite WAL/temp growth, preserving a small main DB."""
    directory = Path(directory)
    if (kind not in {"wal", "temp"} or type(total_bytes) is not int
            or not 0 < total_bytes <= FIXTURE_CEILING or total_bytes % CHUNK
            or (kind == "wal" and total_bytes < 2 * CHUNK)
            or (kind == "temp" and total_bytes < TEMP_SAMPLE_MINIMUM)):
        raise ValueError("exact bounded fixture size and mode required")
    db = directory / "proof.sqlite3"
    fd = os.open(db, os.O_CREAT | os.O_EXCL | os.O_WRONLY | os.O_NOFOLLOW, 0o600)
    os.close(fd)
    connection = sqlite3.connect(db)
    written, wal_peak = 0, 0
    try:
        if connection.execute("PRAGMA journal_mode=WAL").fetchone() != ("wal",):
            raise RuntimeError("fixture WAL mode was not enabled")
        connection.execute("PRAGMA wal_autocheckpoint=0")
        connection.execute("PRAGMA synchronous=FULL")
        connection.execute("PRAGMA temp_store=FILE")
        if connection.execute("PRAGMA temp_store").fetchone() != (1,):
            raise RuntimeError("fixture temp store is not file-backed")
        connection.execute("CREATE TABLE payload (body BLOB NOT NULL)")
        connection.commit()
        connection.execute("PRAGMA wal_checkpoint(TRUNCATE)")
        initial = db.stat().st_size
        if not 0 < initial < DATABASE_CEILING:
            raise RuntimeError("fixture main DB is outside its initial size bounds")
        connection.execute("BEGIN IMMEDIATE")
        target = "main.payload"
        if kind == "temp":
            connection.execute("CREATE TEMP TABLE payload (body BLOB NOT NULL)")
            target = "temp.payload"
        # Use a small cache to force writes while the transaction remains open.
        connection.execute("PRAGMA main.cache_size=-512")
        connection.execute("PRAGMA temp.cache_size=-512")
        wal = db.with_name(db.name + "-wal")
        try:
            for _ in range(total_bytes // CHUNK):
                connection.execute(f"INSERT INTO {target} VALUES (randomblob(?))", (CHUNK,))
                written += CHUNK
                db_bytes = db.stat().st_size
                if db_bytes != initial:
                    raise RuntimeError("fixture main DB changed during uncommitted growth")
                wal_peak = max(wal_peak, wal.stat().st_size)
            if kind == "wal" and wal_peak <= 0:
                raise RuntimeError("uncommitted page spill not observed")
            result = "under_limit"
        except sqlite3.OperationalError as error:
            if error.sqlite_errorcode != sqlite3.SQLITE_FULL:
                raise
            if db.stat().st_size != initial:
                raise RuntimeError("main DB reached an unrelated limit")
            result = "sqlite_full"
        emit(dict(outcome=result, mode=kind, payload_bytes=written, main_db_bytes=initial,
                  main_db_ceiling=DATABASE_CEILING, wal_peak_observed=wal_peak))
        return result
    finally:
        connection.close()


@contextmanager
def fixture_temp_directory(data, root_fd):
    """Bind both data and temp to the exact inspected disposable mount."""
    tmp = data.parent / "tmp"
    flags = os.O_RDONLY | os.O_DIRECTORY | os.O_NOFOLLOW | os.O_CLOEXEC
    with ExitStack() as descriptors:
        root_mount = opened_mount_id(root_fd)
        for path in (data, tmp):
            fd = os.open(path, flags)
            descriptors.callback(os.close, fd)
            pinned = os.fstat(fd)
            if opened_mount_id(fd) != root_mount:
                raise StorageRefusal("fixture data and temp must be on the inspected mount")
            if not os.access(".", os.W_OK | os.X_OK, dir_fd=fd, effective_ids=True):
                raise StorageRefusal("fixture data and temp directories must be writable")
            live = path.lstat()
            if (live.st_dev, live.st_ino) != (pinned.st_dev, pinned.st_ino):
                raise StorageRefusal("fixture directory changed during admission")
        names = ("SQLITE_TMPDIR", "TMPDIR")
        previous = {name: os.environ.get(name) for name in names}
        try:
            for name in names:
                os.environ[name] = str(tmp)
            yield
        finally:
            for name, value in previous.items():
                if value is None:
                    os.environ.pop(name, None)
                else:
                    os.environ[name] = value


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("directory", type=Path)
    parser.add_argument("mode", choices=("wal", "temp"))
    parser.add_argument("bytes", type=int)
    parser.add_argument("expect", choices=("under_limit", "sqlite_full"),
                        help="SQLite outcome only; TEMP spill requires the independent syscall trace")
    args = parser.parse_args()
    # Outside the enforced launcher no CLI fixture may pressure a normal volume.
    from rehearsal_storage import inspect_candidate

    if args.directory.name != "data":
        parser.error("canonical per-operation data directory required")
    try:
        resolved = args.directory.resolve()
    except (OSError, RuntimeError):
        parser.error("canonical per-operation data directory required")
    if resolved != args.directory:
        parser.error("canonical per-operation data directory required")
    # The exact job supplies a separately mounted, <= 48 MiB filesystem;
    # this independent metadata check is not the cap or an enforcement claim.
    with inspect_candidate(
        args.directory.parent.parent, protected_root="/", max_bytes=48 * 1024**2
    ) as root_fd:
        scope = fixture_temp_directory(args.directory, root_fd) if args.mode == "temp" else nullcontext()
        with scope:
            result = run(args.directory, args.mode, args.bytes,
                         lambda value: print(json.dumps(value, sort_keys=True)))
        return 0 if result == args.expect else 1


if __name__ == "__main__":
    raise SystemExit(main())
