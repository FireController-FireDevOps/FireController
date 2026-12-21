#!/usr/bin/env python3
"""Bounded storage accounting for an existing, quiescent SQLite snapshot only."""
import argparse
import json
from pathlib import Path
import sqlite3
import stat
import time


class Refuse(ValueError):
    pass


def identity(path):
    info = path.lstat()
    if not stat.S_ISREG(info.st_mode) or path.resolve() != path:
        raise Refuse('canonical regular snapshot required')
    if any(p.exists() or p.is_symlink() for p in (Path(str(path) + suffix) for suffix in ('-wal', '-shm', '-journal'))):
        raise Refuse('snapshot has live or unresolved SQLite sidecars')
    return (info.st_dev, info.st_ino, info.st_size, info.st_mtime_ns, info.st_ctime_ns)


def expected_metadata_pages(pages, page_size, auto_vacuum):
    # SQLite file format §1.4 and §1.8. At an exact collision, a
    # pointer-map page moves one page past the lock-byte page.
    lock_page = (1 << 30) // page_size + 1
    lock_count = int(pages >= lock_page)
    if type(auto_vacuum) is not int or auto_vacuum not in (0, 1, 2):
        raise Refuse('snapshot metadata layout is unsupported')
    if auto_vacuum == 0 or pages < 2:
        return lock_count

    last = pages - (pages == lock_page)
    # The PRAGMA does not expose reserved bytes. Prove the same count
    # for every usable size allowed by the file header, or refuse.
    def pointer_maps(usable):
        return 0 if last < 2 else 1 + (last - 2) // (usable // 5 + 1)

    low = pointer_maps(page_size)
    high = pointer_maps(max(480, page_size - 255))
    if low != high:
        raise Refuse('snapshot metadata layout is unsupported')
    return lock_count + low


def inspect(path, *, timeout=5.0, max_objects=1024):
    if not 0 < timeout <= 30 or type(max_objects) is not int or not 1 <= max_objects <= 1024:
        raise Refuse('invalid inspection budget')
    path = Path(path)
    before = identity(path)
    started = time.monotonic()
    # Immutable is correct only for the caller's existing offline snapshot.
    # It prevents SQLite creating/writing SHM or journals; never use on the live DB.
    connection = sqlite3.connect(path.as_uri() + '?mode=ro&immutable=1', uri=True)
    try:
        connection.execute('PRAGMA query_only=ON')
        connection.execute('PRAGMA temp_store=MEMORY')
        connection.set_progress_handler(lambda: time.monotonic() - started >= timeout, 1000)
        page_size = connection.execute('PRAGMA page_size').fetchone()[0]
        pages = connection.execute('PRAGMA page_count').fetchone()[0]
        free = connection.execute('PRAGMA freelist_count').fetchone()[0]
        if type(pages) is not int or type(free) is not int or not 0 <= free < pages:
            raise Refuse('snapshot page totals are unqualified')
        if type(page_size) is not int or page_size not in (512, 1024, 2048, 4096, 8192, 16384, 32768, 65536) or pages * page_size != before[2]:
            raise Refuse('snapshot file size is unqualified')
        # Use only schema metadata to reject ambiguous name resolution, never
        # invoke a snapshot-defined object in place of SQLite's statistics.
        if connection.execute(
            "SELECT EXISTS(SELECT 1 FROM main.sqlite_schema WHERE name='dbstat' COLLATE NOCASE)"
        ).fetchone() == (1,):
            raise Refuse('snapshot statistics source is unqualified')
        rows = connection.execute('''SELECT d.name, COUNT(*), SUM(d.pgsize), SUM(d.payload), SUM(d.unused),
            CASE WHEN d.name='sqlite_schema' THEN 'sqlite_schema' ELSE s.tbl_name END,
            CASE WHEN d.name='sqlite_schema' THEN 'table' ELSE s.type END,
            MAX(CASE WHEN d.pagetype IN ('internal','leaf','overflow') THEN 0 ELSE 1 END)
            FROM dbstat('main') AS d LEFT JOIN sqlite_schema AS s ON s.name=d.name AND s.type IN ('table','index')
            GROUP BY d.name ORDER BY d.name LIMIT ?''', (max_objects + 1,)).fetchall()
        if len(rows) > max_objects:
            raise Refuse('snapshot object budget exceeded')
        if any(row[7] != 0 for row in rows):
            raise Refuse('snapshot page accounting is unqualified')
        if not rows or any(type(row[1]) is not int or row[1] <= 0 or row[2] != row[1] * page_size for row in rows):
            raise Refuse('snapshot page accounting is unqualified')
        object_pages = sum(row[1] for row in rows)
        metadata_pages = pages - free - object_pages
        if metadata_pages < 0 or metadata_pages != expected_metadata_pages(
            pages, page_size, connection.execute('PRAGMA auto_vacuum').fetchone()[0],
        ):
            raise Refuse('snapshot page accounting is unqualified')
        # Uniqueness must hold across objects, not just within each aggregate.
        ownership = connection.execute(
            "SELECT COUNT(*), COUNT(DISTINCT pageno), MIN(pageno), MAX(pageno) FROM dbstat('main')"
        ).fetchone()
        if ownership is None or any(type(value) is not int for value in ownership):
            raise Refuse('snapshot page accounting is unqualified')
        seen, distinct, first, last = ownership
        if seen != object_pages or distinct != seen or not 1 <= first <= last <= pages:
            raise Refuse('snapshot page accounting is unqualified')
        if time.monotonic() - started >= timeout:
            raise Refuse('snapshot inspection deadline exceeded')
        # The header's count is not an independent check of freelist pages.
        # Ask SQLite to check main's physical structure under the same budget.
        if connection.execute('PRAGMA main.quick_check(1)').fetchone() != ('ok',):
            raise Refuse('snapshot storage structure is unqualified')
        if time.monotonic() - started >= timeout:
            raise Refuse('snapshot inspection deadline exceeded')
        if identity(path) != before:
            raise Refuse('snapshot changed during inspection')
        objects = [dict(name=r[0], pages=r[1], allocated_bytes=r[2], payload_bytes=r[3], unused_bytes=r[4],
                        owner_table=r[5], object_type=r[6]) for r in rows]
        owners = {}
        unattributed = 0
        for obj in objects:
            if obj['owner_table'] is None or obj['object_type'] not in ('table', 'index'):
                unattributed += obj['allocated_bytes']
                continue
            owner = owners.setdefault(obj['owner_table'], dict(table=obj['owner_table'], table_bytes=0, index_bytes=0, total_bytes=0))
            owner[obj['object_type'] + '_bytes'] += obj['allocated_bytes']
            owner['total_bytes'] += obj['allocated_bytes']
        tables = sorted(owners.values(), key=lambda item: (-item['total_bytes'], item['table']))
        return dict(state='complete', source_kind='offline_snapshot', file_bytes=before[2], page_size=page_size,
                    pages=pages, free_pages=free, free_bytes=free * page_size, objects=objects,
                    object_bytes=object_pages * page_size, tables=tables, unattributed_bytes=unattributed,
                    # dbstat omits the pointer map and lock-byte page as well as free pages.
                    metadata_pages=metadata_pages, metadata_bytes=metadata_pages * page_size,
                    note='Unused page bytes are not a safe deletion or VACUUM recommendation.')
    finally:
        connection.close()


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('--offline-snapshot', type=Path, required=True)
    parser.add_argument('--timeout', type=float, default=5.0)
    args = parser.parse_args()
    try:
        result = inspect(args.offline_snapshot, timeout=args.timeout)
    except (Refuse, OSError, sqlite3.Error, ValueError):
        # Never emit filesystem paths, row values or raw database/provider errors.
        print(json.dumps(dict(state='unavailable', reason='snapshot_or_inspection_unqualified')))
        return 1
    print(json.dumps(result, sort_keys=True))
    return 0


if __name__ == '__main__':
    raise SystemExit(main())
