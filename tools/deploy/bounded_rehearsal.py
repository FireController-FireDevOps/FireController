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
SUCCESS_INTENT = 'equivalent-output-disposal-intent.json'
SUCCESS_RECEIPT = 'equivalent-output-disposal.json'



def admit(root, *, reserve_new=False, _recover=None):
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
            receipt = work / SUCCESS_RECEIPT
            intent = work / SUCCESS_INTENT
            if intent.exists() or intent.is_symlink():
                if receipt.exists():
                    record = failed_equivalent.read_record(intent)
                    body = failed_equivalent.read_record(receipt)
                    if body != success_receipt(record) or body['operation'] != child.name:
                        raise Refuse('unproven rehearsal disposition')
                    success_inventory(work, supervised=record['supervised'], removed=True,
                                      receipt_present=True, intent_present=True)
                    if success_records(work) != record.get('records'):
                        raise Refuse('retained rehearsal proof changed')
                    operation.sync_directory(work)
                    continue
                if _recover is None:
                    raise Refuse('interrupted successful disposition needs original custody')
                _recover(work, failed_equivalent.read_record(intent))
                continue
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


def success_inventory(work, *, supervised, removed, receipt_present=False, intent_present=False):
    """Allow only the artifacts this mode can leave, without deleting its proof."""
    required_records = {'started.json', 'terminal.json', 'rehearsal.json'}
    records = set(required_records)
    if supervised:
        records.add('supervisor-start.json')
    if receipt_present:
        records.add(SUCCESS_RECEIPT)
    if intent_present:
        records.add(SUCCESS_INTENT)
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


def success_records(work):
    paths = ['started.json', 'terminal.json', 'rehearsal.json']
    supervisor = work / 'supervisor-start.json'
    if supervisor.exists() or supervisor.is_symlink():
        paths.append(supervisor.name)
    return {name: operation.checked_digest(work / name, operation.MAX_REPORT)[0] for name in paths}


def success_receipt(intent):
    if (intent.get('state') != 'successful_equivalent_disposal_prepared'
            or type(intent.get('supervised')) is not bool
            or type(intent.get('bytes')) is not int or intent['bytes'] < 0
            or not isinstance(intent.get('records'), dict)):
        raise Refuse('invalid successful disposition intent')
    return {'state': 'verified_equivalent_output_removed', 'operation': intent.get('operation'),
            'supervised': intent['supervised'], 'sha256': intent.get('sha256'),
            'source': intent.get('source'), 'logical_bytes_removed': intent.get('bytes')}


def settle_success(work, intent, args, held):
    """Resume only the originally authorized duplicate removal, not adoption."""
    paths = [str(Path(path)) for path, _ in held]
    identities = [[st.st_dev, st.st_ino] for st in (os.fstat(lock.fileno()) for _, lock in held)]
    def current_custody():
        if [failed_equivalent.identity(path) for path, _ in held] != identities:
            raise Refuse('rehearsal custody lease replaced')
    current_custody()
    receipt = success_receipt(intent)
    if (set(intent) != {'state', 'operation', 'leases', 'lease_identities', 'work',
                       'supervised', 'records', 'source', 'sha256', 'source_identity',
                       'output_identity', 'bytes', 'runner', 'runner_sha256', 'runner_identity',
                       'runner_source_identity'}
            or intent['state'] != 'successful_equivalent_disposal_prepared'
            or intent['operation'] != work.name or intent['leases'] != paths
            or intent['lease_identities'] != identities
            or intent['work'] != failed_equivalent.identity(work)):
        raise Refuse('successful disposition intent custody mismatch')
    digest = intent['sha256']
    limit = args.get('max_database_bytes', 1024**3)
    source = Path(intent['source'])
    _, source_info = operation.checked_file(source, digest, limit, args.get('source_owner_uid'))
    if [source_info.st_dev, source_info.st_ino] != intent['source_identity']:
        raise Refuse('successful disposition source identity changed')
    if any(Path(str(source) + suffix).exists() for suffix in ('-wal', '-shm', '-journal')):
        raise Refuse('source sidecar')
    terminal = failed_equivalent.read_record(work / 'terminal.json')
    if (terminal.get('output_sha256') != digest or terminal.get('lease_identity') != identities[-1]
            or success_records(work) != intent['records']):
        raise Refuse('retained rehearsal proof changed')
    output = work / 'data' / 'firecontroller.sqlite'
    has_output = output.exists() or output.is_symlink()
    success_inventory(work, supervised=intent['supervised'], removed=not has_output,
                      intent_present=True)
    runner_copy = work / 'migration-runner'
    if intent['runner_identity'] is not None:
        _, runner_source = operation.checked_file(intent['runner'], intent['runner_sha256'], 1024**3)
        if [runner_source.st_dev, runner_source.st_ino] != intent['runner_source_identity']:
            raise Refuse('successful disposition runner source identity changed')
    if runner_copy.exists() or runner_copy.is_symlink():
        current, info = operation.checked_file(runner_copy, intent['runner_sha256'], 1024**3)
        if [info.st_dev, info.st_ino] != intent['runner_identity'] or info.st_nlink != 1:
            raise Refuse('temporary runner identity changed')
    else:
        current = None
    if has_output:
        database, info = operation.checked_file(output, digest, limit)
        if ([info.st_dev, info.st_ino] != intent['output_identity']
                or info.st_nlink != 1 or info.st_size != intent['bytes']):
            raise Refuse('temporary output identity changed')
    operation.sync_directory(work)
    current_custody()
    if current is not None:
        current.unlink()
    operation.sync_directory(work)
    if has_output:
        database.unlink()
    operation.sync_directory(output.parent)
    success_inventory(work, supervised=intent['supervised'], removed=True, intent_present=True)
    operation.new_json(work / SUCCESS_RECEIPT, receipt)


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
        consumer = locks.enter_context(open_lease(args['lease']))
        fcntl.flock(consumer, fcntl.LOCK_EX | fcntl.LOCK_NB)
        held = [(budget, custody), (source_lock, source_custody), (args['lease'], consumer)]
        admit(root, reserve_new=True, _recover=lambda work, intent: settle_success(work, intent, args, held))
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
        for path, lock in held:
            opened = os.fstat(lock.fileno())
            if failed_equivalent.identity(path) != [opened.st_dev, opened.st_ino]:
                raise Refuse('rehearsal custody lease replaced')
        if failed_equivalent.identity(args['lease']) != terminal.get('lease_identity'):
            raise Refuse('rehearsal consumer lease does not match completion')
        supervised = args.get('supervised') is True
        success_inventory(work, supervised=supervised, removed=False)
        _, source_info = operation.checked_file(source, output_sha, args.get('max_database_bytes', 1024**3), args.get('source_owner_uid'))
        _, info = operation.checked_file(output, output_sha, args.get('max_database_bytes', 1024**3))
        if info.st_nlink != 1:
            raise Refuse('temporary output acquired another link')
        runner_copy = work / 'migration-runner'
        runner_identity = runner_source_identity = None
        if runner_copy.exists():
            _, runner_source = operation.checked_file(args['runner'], args['runner_sha256'], 1024**3)
            _, runner_info = operation.checked_file(runner_copy, args['runner_sha256'], 1024**3)
            if runner_info.st_nlink != 1:
                raise Refuse('temporary runner acquired another link')
            runner_identity = [runner_info.st_dev, runner_info.st_ino]
            runner_source_identity = [runner_source.st_dev, runner_source.st_ino]
        intent = {'state': 'successful_equivalent_disposal_prepared', 'operation': args['operation'],
                  'leases': [str(Path(path)) for path, _ in held],
                  'lease_identities': [failed_equivalent.identity(path) for path, _ in held],
                  'work': failed_equivalent.identity(work), 'supervised': supervised,
                  'records': success_records(work), 'source': str(source), 'sha256': output_sha,
                  'source_identity': [source_info.st_dev, source_info.st_ino],
                  'output_identity': [info.st_dev, info.st_ino], 'bytes': info.st_size,
                  'runner': str(Path(args['runner'])), 'runner_sha256': args['runner_sha256'],
                  'runner_identity': runner_identity, 'runner_source_identity': runner_source_identity}
        operation.new_json(work / SUCCESS_INTENT, intent)
        settle_success(work, intent, args, held)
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
