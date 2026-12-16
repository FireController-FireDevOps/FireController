#!/usr/bin/env python3
"""Bound schema-rehearsal disk output; never silently discard migrated state."""
from contextlib import ExitStack
import argparse
import fcntl
import json
import os
from pathlib import Path
import stat

import rehearsal_operation as operation
import failed_equivalent
import supervised_equivalent
from artifact_retention import Refuse, open_lease


MAX_RECEIPTS = 1024


def admit(root, *, reserve_new=False):
    """Small receipts may remain; one unresolved workspace blocks another copy."""
    root = Path(root)
    if not root.is_absolute() or root.resolve() != root:
        raise Refuse('canonical bounded rehearsal root required')
    info = root.lstat()
    if not stat.S_ISDIR(info.st_mode) or info.st_uid != os.geteuid() or info.st_mode & 0o077:
        raise Refuse('private bounded rehearsal root required')
    with os.scandir(root) as children:
        for index, child in enumerate(children):
            if index >= MAX_RECEIPTS - int(reserve_new):
                raise Refuse('rehearsal receipt budget reached')
            if not child.is_dir(follow_symlinks=False):
                raise Refuse('unknown bounded rehearsal entry')
            work = root / child.name
            if (work / supervised_equivalent.RECEIPT).exists():
                supervised_equivalent.verify_disposed(work)
                operation.sync_directory(work)
                continue
            if (work / 'failed-equivalent-disposal.json').exists():
                failed_equivalent.verify_disposed(work)
                operation.sync_directory(work)
                continue
            receipt = work / 'equivalent-output-disposal.json'
            if not receipt.exists() or (work / 'data' / 'firecontroller.sqlite').exists():
                raise Refuse('prior rehearsal output requires explicit disposition before another copy')
            body = failed_equivalent.read_record(receipt)
            supervised = body.get('supervised', False)
            if (body.get('state') != 'verified_equivalent_output_removed'
                    or body.get('operation') != child.name or type(supervised) is not bool):
                raise Refuse('unproven rehearsal disposition')
            success_inventory(work, supervised=supervised, removed=True, receipt_present=True)
            operation.sync_directory(work)
    return root


def success_inventory(work, *, supervised, removed, receipt_present=False):
    """Allow only the artifacts this mode can leave, without deleting its proof."""
    required_records = {'started.json', 'terminal.json', 'rehearsal.json'}
    records = set(required_records)
    if supervised:
        records.add('supervisor-start.json')
    if receipt_present:
        records.add('equivalent-output-disposal.json')
    empty_dirs = supervised_equivalent.EMPTY_DIRS if supervised else {'tmp'}
    expected_data = set() if removed else {'firecontroller.sqlite'}
    found_records = set()
    for p in work.iterdir():
        info = p.lstat()
        if info.st_uid != os.geteuid() or stat.S_ISLNK(info.st_mode):
            raise Refuse('unexpected retained rehearsal artifact')
        if p.name in empty_dirs or p.name == 'data':
            contents = expected_data if p.name == 'data' else set()
            if (not stat.S_ISDIR(info.st_mode) or p.is_mount()
                    or {child.name for child in p.iterdir()} != contents):
                raise Refuse('unresolved rehearsal directory')
        elif p.name in records:
            if not stat.S_ISREG(info.st_mode) or info.st_nlink != 1 or info.st_size > operation.MAX_REPORT:
                raise Refuse('unsafe retained rehearsal proof')
            found_records.add(p.name)
        elif supervised and p.name == 'artifact.lease':
            if not stat.S_ISREG(info.st_mode) or info.st_size != 0 or info.st_nlink != 1 or info.st_mode & 0o022:
                raise Refuse('unsafe lease mountpoint')
        elif supervised and not removed and p.name == 'migration-runner':
            if not stat.S_ISREG(info.st_mode) or info.st_nlink != 1:
                raise Refuse('unsafe staged rehearsal runner')
        else:
            raise Refuse('unexpected retained rehearsal artifact')
    if not required_records <= found_records:
        raise Refuse('missing retained rehearsal proof')
    if not (work / 'data').is_dir():
        raise Refuse('missing rehearsal data directory')


def open_source_lease(path, uid):
    path = Path(path)
    if not path.is_absolute() or path.resolve() != path:
        raise Refuse('canonical source lease required')
    before = path.lstat()
    if not stat.S_ISREG(before.st_mode) or before.st_uid != uid or before.st_mode & 0o077:
        raise Refuse('unexpected source lease ownership or mode')
    fd = os.open(path, os.O_RDWR | os.O_NOFOLLOW | os.O_NONBLOCK)
    opened = os.fstat(fd)
    if (before.st_dev, before.st_ino, before.st_uid, before.st_mode) != (opened.st_dev, opened.st_ino, opened.st_uid, opened.st_mode):
        os.close(fd)
        raise Refuse('source lease changed during open')
    return os.fdopen(fd, 'r+')


def execute(*, budget_lease, source_lease, source_lease_uid=None, discard_failed_equivalent=False, **args):
    if type(discard_failed_equivalent) is not bool:
        raise Refuse("explicit failure disposal mode required")
    if args.get('discard_passed_output'):
        raise Refuse('bounded producer forbids unverified automatic disposal')
    root = Path(args['root'])
    budget = Path(budget_lease)
    if budget == Path(args['lease']) or budget == root or root in budget.parents:
        raise Refuse('separate external budget lease required')
    source_lock = Path(source_lease)
    if source_lock in (budget, Path(args['lease']), root) or root in source_lock.parents:
        raise Refuse('separate external source lease required')
    with ExitStack() as locks:
        custody = locks.enter_context(open_lease(budget))
        fcntl.flock(custody, fcntl.LOCK_EX | fcntl.LOCK_NB)
        source_custody = locks.enter_context(open_source_lease(source_lock, os.geteuid() if source_lease_uid is None else source_lease_uid))
        fcntl.flock(source_custody, fcntl.LOCK_EX | fcntl.LOCK_NB)
        admit(root, reserve_new=True)
        consumer = locks.enter_context(open_lease(args['lease']))
        fcntl.flock(consumer, fcntl.LOCK_EX | fcntl.LOCK_NB)
        try:
            result = operation.execute(**args, _consumer=consumer)
        except operation.KnownForegroundFailure as failure:
            if discard_failed_equivalent:
                failed_equivalent.dispose(args, failure, [(budget,custody),(source_lock,source_custody)], _consumer=consumer)
            raise  # Removing a redundant copy never turns a failed rehearsal into success.
        except operation.KnownSupervisedFailure as failure:
            if discard_failed_equivalent:
                supervised_equivalent.dispose(args,failure,[(budget,custody),(source_lock,source_custody)], _consumer=consumer)
            raise
        work = root / args['operation']
        source, _ = operation.checked_file(args['source'], args['source_sha256'], args.get('max_database_bytes', 1024**3), args.get('source_owner_uid'))
        terminal = failed_equivalent.read_record(work / 'terminal.json')
        output = work / 'data' / 'firecontroller.sqlite'
        output_sha, output_info = operation.checked_digest(output, args.get('max_database_bytes', 1024**3))
        if output_sha != terminal['output_sha256']:
            raise Refuse('rehearsal output changed after completion')
        if output_sha != args['source_sha256']:
            return dict(result, retention='explicit_disposition_required', retained_database_bytes=output_info.st_size)
        # This invocation created the exact duplicate; retain the original and all proofs.
        # Keep the original consumer descriptor through receipt publication.
        for path, held in ((budget, custody), (source_lock, source_custody), (args['lease'], consumer)):
            opened = os.fstat(held.fileno())
            if failed_equivalent.identity(path) != [opened.st_dev, opened.st_ino]:
                raise Refuse('rehearsal custody lease replaced')
        if failed_equivalent.identity(args['lease']) != terminal.get('lease_identity'):
            raise Refuse('rehearsal consumer lease does not match completion')
        supervised = args.get('supervised') is True
        success_inventory(work, supervised=supervised, removed=False)
        operation.checked_file(source, output_sha, args.get('max_database_bytes', 1024**3), args.get('source_owner_uid'))
        current, info = operation.checked_file(output, output_sha, args.get('max_database_bytes', 1024**3))
        if info.st_nlink != 1:
            raise Refuse('temporary output acquired another link')
        runner_copy = work / 'migration-runner'
        if runner_copy.exists():
            operation.checked_file(args['runner'], args['runner_sha256'], 1024**3)
            runner_copy, runner_info = operation.checked_file(runner_copy, args['runner_sha256'], 1024**3)
            if runner_info.st_nlink != 1:
                raise Refuse('temporary runner acquired another link')
            runner_copy.unlink()
            supervised_equivalent.sync(work)
        current.unlink()
        fd = os.open(current.parent, os.O_RDONLY | os.O_DIRECTORY)
        try:
            os.fsync(fd)
        finally:
            os.close(fd)
        success_inventory(work, supervised=supervised, removed=True)
        operation.new_json(work / 'equivalent-output-disposal.json', {
            'state':'verified_equivalent_output_removed', 'operation':args['operation'],
            'supervised':supervised, 'sha256':output_sha, 'source':str(source), 'logical_bytes_removed':info.st_size})
        return dict(result, retention='verified_equivalent_output_removed')


def main():
    p = argparse.ArgumentParser(description=__doc__)
    for name in ('budget-lease','source-lease','root','lease','source','source-sha256','runner','runner-sha256','revision','operation'):
        p.add_argument('--'+name, required=True)
    p.add_argument('--source-owner-uid', type=int)
    p.add_argument('--source-lease-uid', type=int)
    p.add_argument('--supervised', action='store_true')
    print(json.dumps(execute(**vars(p.parse_args())), sort_keys=True))


if __name__ == '__main__':
    main()
