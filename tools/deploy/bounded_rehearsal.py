#!/usr/bin/env python3
"""Bound schema-rehearsal disk output; never silently discard migrated state."""
from contextlib import ExitStack, contextmanager, suppress
import argparse
import fcntl
import json
import os
from pathlib import Path
import re
import stat
import time

import rehearsal_operation as operation
import failed_equivalent
import supervised_equivalent
from artifact_retention import Refuse, open_lease, require_entrypoint_report, write_report


MAX_RECEIPTS = 1024
SUCCESS_INTENT = 'equivalent-output-disposal-intent.json'
SUCCESS_RECEIPT = 'equivalent-output-disposal.json'



def root_identity(root):
    root = Path(root)
    if not root.is_absolute() or root.resolve() != root:
        raise Refuse('canonical bounded rehearsal root required')
    info = root.lstat()
    if not stat.S_ISDIR(info.st_mode) or info.st_uid != os.geteuid() or info.st_mode & 0o077:
        raise Refuse('private bounded rehearsal root required')
    return info


@contextmanager
def workspace_custody(root):
    """Serialize all bounded producers using this private directory inode."""
    before = root_identity(root)
    fd = os.open(root, os.O_RDONLY | os.O_DIRECTORY | os.O_NOFOLLOW)
    try:
        opened = os.fstat(fd)
        if ((opened.st_dev, opened.st_ino, opened.st_uid, opened.st_mode)
                != (before.st_dev, before.st_ino, before.st_uid, before.st_mode)):
            raise Refuse('bounded rehearsal root changed during open')
        fcntl.flock(fd, fcntl.LOCK_EX | fcntl.LOCK_NB)
        yield fd
    finally:
        os.close(fd)


def require_unmounted_success_workspace(work):
    # Use the same trusted mount inventory as failed disposition. The
    # qualified rehearsal root is an ancestor, not part of this workspace.
    mounts = failed_equivalent.require_unmounted_disposition_workspace(work)
    failed_equivalent.reject_mounted_scaffold(work, mounts)


def admit(root, *, reserve_new=False):
    """Small receipts may remain; one unresolved workspace blocks another copy."""
    # This inspector is pathname-based. It cannot prove descriptor-relative
    # staging through a root replacement; rechecks are not a substitute.
    root = Path(root)
    root_identity(root)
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
            if not intent.exists() and not intent.is_symlink():
                if receipt.exists() or receipt.is_symlink():
                    raise Refuse('missing intent for successful disposition receipt')
                raise Refuse('prior rehearsal output requires explicit disposition before another copy')
            if not receipt.exists() and not receipt.is_symlink():
                raise Refuse('interrupted successful disposition needs explicit recovery under original custody')
            require_unmounted_success_workspace(work)
            record = failed_equivalent.read_record(intent)
            body = failed_equivalent.read_record(receipt)
            if (body != success_receipt(record) or body['operation'] != child.name
                    or record.get('work') != failed_equivalent.identity(work)):
                raise Refuse('unproven rehearsal disposition')
            success_inventory(work, supervised=record['supervised'], removed=True,
                              receipt_present=True, intent_present=True)
            if success_records(work) != record.get('records'):
                raise Refuse('retained rehearsal proof changed')
            operation.sync_directory(work)
            if success_records(work) != record.get('records'):
                raise Refuse('retained rehearsal proof changed')
    return root


def success_inventory(work, *, supervised, removed, receipt_present=False, intent_present=False, report_pending=False):
    """Allow only the artifacts this mode can leave, without deleting its proof."""
    require_unmounted_success_workspace(work)
    required_records = {'started.json', 'terminal.json', 'rehearsal.json'}
    records = set(required_records)
    if supervised:
        records.add('supervisor-start.json')
    if report_pending:
        required_records.add('report-handoff-intent.json')
        records.add('report-handoff-intent.json')
    if receipt_present:
        records.add(SUCCESS_RECEIPT)
    if intent_present:
        records.add(SUCCESS_INTENT)
    empty_dirs = supervised_equivalent.EMPTY_DIRS if supervised else {'tmp'}
    expected_data = None if removed else 'firecontroller.sqlite'
    found_records = set()
    for p in work.iterdir():
        info = p.lstat()
        if info.st_uid != os.geteuid() or stat.S_ISLNK(info.st_mode):
            raise Refuse('unexpected retained rehearsal artifact')
        if p.name in empty_dirs or p.name == 'data':
            contents = expected_data if p.name == 'data' else None
            if (not stat.S_ISDIR(info.st_mode) or p.is_mount()
                    or not operation.directory_has_only(p, contents)):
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
    try:
        opened = os.fstat(fd)
        if (before.st_dev, before.st_ino, before.st_uid, before.st_mode) != (opened.st_dev, opened.st_ino, opened.st_uid, opened.st_mode):
            raise Refuse('source lease changed during open')
        return os.fdopen(fd, 'r+')
    except BaseException:
        # No ExitStack owns this descriptor until fdopen returns successfully.
        with suppress(OSError):
            os.close(fd)
        raise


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


def require_stored_success_intent(work, intent):
    try:
        observed = failed_equivalent.read_record(work / SUCCESS_INTENT)
    except OSError as exc:
        raise Refuse('successful disposition intent is unavailable') from exc
    if observed != intent:
        raise Refuse('successful disposition intent changed')


def settle_success(work, intent, args, held):
    """Resume only the originally authorized duplicate removal, not adoption."""
    paths = [str(Path(path)) for path, _ in held]
    identities = [[st.st_dev, st.st_ino] for st in (os.fstat(lock.fileno()) for _, lock in held)]
    def current_custody():
        require_unmounted_success_workspace(work)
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
    failed_equivalent.require_no_source_sidecars(source, 'source sidecar')
    terminal = failed_equivalent.read_record(work / 'terminal.json')
    if (terminal.get('output_sha256') != digest or terminal.get('lease_identity') != identities[-1]
            or success_records(work) != intent['records']):
        raise Refuse('retained rehearsal proof changed')
    output = work / 'data' / 'firecontroller.sqlite'
    has_output = output.exists() or output.is_symlink()
    receipt_path = work / SUCCESS_RECEIPT
    receipt_present = receipt_path.exists() or receipt_path.is_symlink()
    success_inventory(work, supervised=intent['supervised'], removed=not has_output,
                      receipt_present=receipt_present, intent_present=True)
    runner_copy = work / 'migration-runner'
    runner_copy_info = None
    if intent['runner_identity'] is not None:
        _, runner_source = operation.checked_file(intent['runner'], intent['runner_sha256'], 1024**3)
        if [runner_source.st_dev, runner_source.st_ino] != intent['runner_source_identity']:
            raise Refuse('successful disposition runner source identity changed')
    if runner_copy.exists() or runner_copy.is_symlink():
        current, runner_copy_info = operation.checked_file(runner_copy, intent['runner_sha256'], 1024**3)
        if ([runner_copy_info.st_dev, runner_copy_info.st_ino] != intent['runner_identity']
                or runner_copy_info.st_nlink != 1):
            raise Refuse('temporary runner identity changed')
    else:
        current = None
    if receipt_present:
        if has_output or current is not None:
            raise Refuse('disposition receipt conflicts with retained output')
        receipt_info = receipt_path.lstat()
        if failed_equivalent.read_record(receipt_path) != receipt:
            raise Refuse('conflicting successful disposition receipt')
        current_custody()
        operation.sync_directory(work)
        current_custody()
        success_inventory(work, supervised=intent['supervised'], removed=True,
                          receipt_present=True, intent_present=True)
        if (operation.file_identity(receipt_path.lstat()) != operation.file_identity(receipt_info)
                or failed_equivalent.read_record(receipt_path) != receipt
                or failed_equivalent.read_record(work / SUCCESS_INTENT) != intent
                or success_records(work) != intent['records']):
            raise Refuse('successful disposition evidence changed during settlement')
        return
    if has_output:
        database, info = operation.checked_file(output, digest, limit)
        if ([info.st_dev, info.st_ino] != intent['output_identity']
                or info.st_nlink != 1 or info.st_size != intent['bytes']):
            raise Refuse('temporary output identity changed')
    operation.sync_directory(work)
    current_custody()
    if current is not None:
        require_stored_success_intent(work, intent)
        if operation.file_identity(current.lstat()) != operation.file_identity(runner_copy_info):
            raise Refuse('temporary runner identity changed before disposal')
        current.unlink()
    operation.sync_directory(work)
    if has_output:
        require_stored_success_intent(work, intent)
        current_custody()
        if operation.file_identity(database.lstat()) != operation.file_identity(info):
            raise Refuse('temporary output identity changed before disposal')
        database.unlink()
    operation.sync_directory(output.parent)
    success_inventory(work, supervised=intent['supervised'], removed=True, intent_present=True)
    current_custody()
    require_stored_success_intent(work, intent)
    if success_records(work) != intent['records']:
        raise Refuse('retained rehearsal proof changed before receipt publication')
    operation.new_json(receipt_path, receipt)


def validate_custody_paths(root, *, budget_lease, source_lease, lease):
    root = Path(root)
    budget = Path(budget_lease)
    if budget == Path(lease) or budget == root or root in budget.parents:
        raise Refuse('separate external budget lease required')
    source_lock = Path(source_lease)
    if source_lock in (budget, Path(lease), root) or root in source_lock.parents:
        raise Refuse('separate external source lease required')


@contextmanager
def bounded_custody(root, *, budget_lease, source_lease, source_lease_uid, lease, readonly_consumer=False,
                    return_root_fd=False):
    validate_custody_paths(root, budget_lease=budget_lease, source_lease=source_lease, lease=lease)
    budget, source_lock = Path(budget_lease), Path(source_lease)
    with workspace_custody(root) as root_fd, ExitStack() as locks:
        custody = locks.enter_context(open_lease(budget))
        fcntl.flock(custody, fcntl.LOCK_EX | fcntl.LOCK_NB)
        source_custody = locks.enter_context(open_source_lease(source_lock, os.geteuid() if source_lease_uid is None else source_lease_uid))
        fcntl.flock(source_custody, fcntl.LOCK_EX | fcntl.LOCK_NB)
        consumer = locks.enter_context(open_lease(lease, readonly=readonly_consumer))
        fcntl.flock(consumer, fcntl.LOCK_EX | fcntl.LOCK_NB)
        held = [(budget, custody), (source_lock, source_custody), (Path(lease), consumer)]
        yield (held, root_fd) if return_root_fd else held


def report_custody(root, held, *, require_single_links=False):
    leases = []
    for path, lock in held:
        opened = os.fstat(lock.fileno())
        if require_single_links and opened.st_nlink != 1:
            raise Refuse('bounded rehearsal lease must have a single link')
        identity = [opened.st_dev, opened.st_ino]
        if failed_equivalent.identity(path) != identity:
            raise Refuse('rehearsal custody lease replaced')
        leases.append([str(path), *identity])
    return {'root_identity': failed_equivalent.identity(root), 'leases': leases}


def _lexical_recovery_custody(custody):
    # Historical consumer paths could be serialized before Path normalization.
    # Path drops only redundant separators and '.', not '..' or symlink hops.
    if not isinstance(custody, dict) or not isinstance(custody.get('leases'), list):
        return custody
    leases = custody['leases']
    if len(leases) != 3 or any(not isinstance(row, list) or len(row) != 3
                               or not isinstance(row[0], str) for row in leases):
        return custody
    return dict(custody, leases=[[str(Path(row[0])), *row[1:]] for row in leases])


def _lexical_failure_provenance(proof):
    if not isinstance(proof, dict) or "bounded_custody" not in proof:
        return proof
    return dict(proof, bounded_custody=_lexical_recovery_custody(proof["bounded_custody"]))


def require_canonical_report(work, revision, report):
    canonical = work / 'rehearsal.json'

    def observe():
        info = canonical.lstat()
        if (not stat.S_ISREG(info.st_mode) or info.st_nlink != 1
                or (info.st_dev, info.st_ino) != tuple(report['report_identity'])):
            raise Refuse('canonical report identity changed')
        return operation.file_identity(info)

    try:
        original = observe()
        if operation.checked_report(canonical, revision) != tuple(report['report_hashes']) or observe() != original:
            raise Refuse('canonical report proof changed')
    except OSError as exc:
        raise Refuse('canonical report is unavailable') from exc


def _disposition_intent_present(path):
    # A failed lookup cannot establish that a durable intent is absent.
    try:
        path.lstat()
    except FileNotFoundError:
        return False
    return True


def recover_scoped_report(*, root, budget_lease, source_lease, lease, operation_name,
                          source_lease_uid=None, source_owner_uid=None, max_database_bytes=1024**3,
                          prepare_equivalent_disposition=False):
    """Finish an exact scoped report already qualified by its original owner."""
    if type(prepare_equivalent_disposition) is not bool:
        raise Refuse('equivalent disposition preparation flag must be Boolean')
    from rehearsal_storage_contract import finish_report_handoff, report_mount_identity, resume_report_handoff
    if not re.fullmatch(r'[a-zA-Z0-9_-]{1,80}', operation_name):
        raise Refuse('invalid recovery operation identity')
    root = Path(root)
    with bounded_custody(root, budget_lease=budget_lease, source_lease=source_lease,
                         source_lease_uid=source_lease_uid, lease=lease, readonly_consumer=True) as held:
        work = root / operation_name
        info = work.lstat()
        if not stat.S_ISDIR(info.st_mode) or info.st_uid != os.geteuid() or info.st_mode & 0o077 or work.is_mount():
            raise Refuse('private recovery workspace required')
        pending = work / 'report-handoff-intent.json'
        pending_info = pending.lstat()
        intent = failed_equivalent.read_record(pending)
        started = failed_equivalent.read_record(work / 'started.json')
        result, report = intent.get('result'), intent.get('report')
        if (intent.get('state') != 'scoped_report_handoff_pending'
                or intent.get('operation') != started or set(started) != failed_equivalent.START_FIELDS
                or started['root'] != str(root) or started['operation'] != operation_name
                or intent.get('revision') != started['source_revision']
                or not isinstance(result, dict) or not isinstance(report, dict)
                or result.get('mode') not in ('foreground', 'supervised')
                or type(result.get('exit_code')) is not int or result['exit_code'] != 0
                or type(result.get('finished_at')) not in (int, float)
                or not 0 < result['finished_at'] <= time.time()
                or set(report) != {'work_identity', 'output_identity', 'report_identity', 'report_hashes'}):
            raise Refuse('no exact qualified scoped report intent')
        supervised = result['mode'] == 'supervised'
        if supervised:
            from supervised_failure import checked_retained_scoped_supervisor_witness
            checked_retained_scoped_supervisor_witness(
                work, Path(lease), os.fstat(held[-1][1].fileno()), result.get('supervisor_witness'))
        data = work / 'data'
        source = Path(started['source_path'])
        runner = Path(started['runner_path'])
        if any(path == root or root in path.parents for path in (source, runner)):
            raise Refuse('report inputs are not independent of workspace')
        expected = result.get('bounded_custody')
        if not isinstance(expected, dict):
            raise Refuse('report intent predates bounded recovery custody')
        def current():
            require_unmounted_success_workspace(work)
            if (type(result.get('mount_identity')) is not int
                    or result['mount_identity'] != report_mount_identity(root)):
                raise Refuse('scoped report mount changed')
            if (report_custody(root, held) != _lexical_recovery_custody(expected)
                    or started['lease_identity'] != expected['leases'][-1][1:]):
                raise Refuse('report custody changed')
            for path, lock in held:
                opened = os.fstat(lock.fileno())
                if failed_equivalent.identity(path) != [opened.st_dev, opened.st_ino]:
                    raise Refuse('report lease descriptor changed')
            if (operation.file_identity(pending.lstat()) != operation.file_identity(pending_info)
                    or failed_equivalent.read_record(pending) != intent
                    or failed_equivalent.read_record(work / 'started.json') != started
                    or work.resolve() != work or work.is_mount() or failed_equivalent.identity(work) != report['work_identity']
                    or data.resolve() != data or data.is_mount() or failed_equivalent.identity(data) != result.get('data_identity')):
                raise Refuse('report workspace custody changed')
        current()
        _, source_info = operation.checked_file(source, started['source_sha256'], max_database_bytes, source_owner_uid)
        operation.checked_file(runner, started['runner_sha256'], 128*1024**2)
        failed_equivalent.require_no_source_sidecars(source, 'report source has SQLite sidecar')
        if not operation.directory_has_only(data, 'firecontroller.sqlite'):
            raise Refuse('unexpected report database inventory')
        out_sha, out_info = operation.checked_digest(data / 'firecontroller.sqlite', max_database_bytes, durable=True)
        if (out_sha != result.get('output_sha256') or out_info.st_nlink != 1
                or [out_info.st_dev, out_info.st_ino] != result.get('output_identity')
                or (out_info.st_dev, out_info.st_ino) == (source_info.st_dev, source_info.st_ino)):
            raise Refuse('report database identity changed')
        if prepare_equivalent_disposition and out_sha != started['source_sha256']:
            raise Refuse('recovered output is not byte-equivalent; retain original workspace')
        wrapper = work / 'write-scope'
        def retire_launcher():
            if wrapper.exists() or wrapper.is_symlink():
                launcher_hash = result.get('launcher_sha256')
                if not isinstance(launcher_hash, str) or re.fullmatch(r'[0-9a-f]{64}', launcher_hash) is None:
                    raise Refuse('report recovery lacks original launcher identity')
                _, launcher_info = operation.checked_file(wrapper, launcher_hash, 32 * 1024**2)
                current()
                if ([launcher_info.st_dev, launcher_info.st_ino] != result.get('launcher_identity')
                        or launcher_info.st_nlink != 1
                        or operation.file_identity(wrapper.lstat()) != operation.file_identity(launcher_info)):
                    raise Refuse('report recovery launcher changed')
                wrapper.unlink()
                operation.sync_directory(work)
        report_sha, semantic_sha = resume_report_handoff(
            work, started['source_revision'], **{key: tuple(value) for key, value in report.items()}, require_current=current,
            before_publish=retire_launcher)
        terminal = dict(started, state='passed', finished_at=result['finished_at'], output_sha256=out_sha,
                        report_sha256=report_sha, logical_tables_sha256=semantic_sha, byte_equivalent_recovery=False)
        terminal_path = work / 'terminal.json'

        def current_with_report():
            current()
            require_canonical_report(work, started['source_revision'], report)
            if (not operation.directory_has_only(data, 'firecontroller.sqlite')
                    or operation.file_identity((data / 'firecontroller.sqlite').lstat())
                    != operation.file_identity(out_info)):
                raise Refuse('report database custody changed')

        current()
        operation.sync_directory(data)
        operation.sync_directory(work)
        current_with_report()
        if terminal_path.exists() or terminal_path.is_symlink():
            if failed_equivalent.read_record(terminal_path) != terminal:
                raise Refuse('report terminal receipt differs from original proof')
        else:
            operation.new_json(terminal_path, terminal)
        current_with_report()
        verify_prepared_disposition = _disposition_intent_present(work / SUCCESS_INTENT)
        disposition_prepared = verify_prepared_disposition or prepare_equivalent_disposition
        if disposition_prepared:
            _prepare_success_disposition(
                work, source, data / 'firecontroller.sqlite', out_sha, terminal,
                {'operation': operation_name, 'lease': lease, 'supervised': supervised,
                 'source_owner_uid': source_owner_uid, 'max_database_bytes': max_database_bytes,
                 'runner': runner, 'runner_sha256': started['runner_sha256']},
                held, report_pending=True, require_current=current_with_report,
                output_identity=operation.file_identity(out_info),
                source_identity=operation.file_identity(source_info),
                require_existing=verify_prepared_disposition)
        current_with_report()
        finish_report_handoff(pending, pending_info)
        retention = ('equivalent_disposition_prepared' if disposition_prepared
                     else 'explicit_disposition_required')
        return dict(state='passed', operation=operation_name, enrolled=False, retention=retention)


def recover_scoped_failure(*, root, budget_lease, source_lease, lease, operation_name,
                           storage_policy, source_lease_uid=None, source_owner_uid=None,
                           max_database_bytes=1024**3):
    """Resume only scaffold cleanup after an exactly qualified original failure."""
    from rehearsal_storage import inspect_candidate
    from rehearsal_storage_contract import (bounded_failure_provenance,
                                             publish_scoped_launch_failure, validate_policy)
    if not re.fullmatch(r"[a-zA-Z0-9_-]{1,80}", operation_name):
        raise Refuse("invalid recovery operation identity")
    root = Path(root)
    with bounded_custody(root, budget_lease=budget_lease, source_lease=source_lease,
                         source_lease_uid=source_lease_uid, lease=lease, readonly_consumer=True) as held:
        work = root / operation_name
        info = work.lstat()
        if (not stat.S_ISDIR(info.st_mode) or work.resolve() != work or work.is_mount()
                or info.st_uid != os.geteuid() or info.st_mode & 0o077):
            raise Refuse("private failure recovery workspace required")
        pending = work / "scoped-failure-intent.json"
        pending_info = pending.lstat()
        intent = failed_equivalent.read_record(pending)
        started = failed_equivalent.read_record(work / "started.json")
        proof = intent.get("recovery")
        evidence = intent.get("evidence")
        state = evidence.get("state") if isinstance(evidence, dict) else None
        supervised = state == "qualified_supervised_failure_evidence_only"
        terminal = evidence.get("supervisor") if supervised else None
        if (
            intent.get("state") != "scoped_failure_cleanup_pending"
            or not isinstance(proof, dict) or proof.get("version") != 1
            or state not in ("failed_foreground_reaped", "qualified_supervised_failure_evidence_only")
            or set(started) != failed_equivalent.START_FIELDS
            or any(evidence.get(key) != value for key, value in started.items())
            or started["root"] != str(root) or started["operation"] != operation_name
            or type(evidence.get("exit_code")) is not int or evidence["exit_code"] == 0
            or (supervised and evidence["exit_code"] < 0)
            or (not supervised and not -64 <= evidence["exit_code"] <= 255)
            or (supervised and (not isinstance(terminal, dict)
                                or terminal.get("work_identity") != [info.st_dev, info.st_ino]))
            or (not supervised and (evidence.get("work_identity") != [info.st_dev, info.st_ino]
                or type(evidence.get("finished_at")) not in (float, int)
                or not 0 < evidence["finished_at"] <= time.time()))
        ):
            raise Refuse("no exact versioned qualified failure intent")
        for name in ("terminal.json", "failure.json" if supervised else "supervised-failure.json", "report-handoff-intent.json"):
            if (work / name).exists() or (work / name).is_symlink():
                raise Refuse("conflicting retained failure outcome")
        policy = validate_policy(storage_policy, started["runner_sha256"])
        if policy["launcher_sha256"] != intent.get("launcher_sha256"):
            raise Refuse("scoped failure launcher differs")
        source, runner = Path(started["source_path"]), Path(started["runner_path"])
        if any(path == root or root in path.parents for path in (source, runner)):
            raise Refuse("failure inputs are not independent of workspace")
        _, source_info = operation.checked_file(source, started["source_sha256"], max_database_bytes, source_owner_uid)
        operation.checked_file(runner, started["runner_sha256"], 128 * 1024**2)
        failed_equivalent.require_no_source_sidecars(source, "failure source has SQLite sidecar")
        data = work / "data"
        with inspect_candidate(root, protected_root=policy["protected_root"],
                               max_bytes=policy["aggregate_bytes"]) as mount:
            def current():
                for path, lock in held:
                    opened = os.fstat(lock.fileno())
                    if failed_equivalent.identity(path) != [opened.st_dev, opened.st_ino]:
                        raise Refuse("failure recovery lease descriptor changed")
                custody = report_custody(root, held)
                current_proof = bounded_failure_provenance(root, data, mount, custody, held[-1][1])
                if (custody["leases"][-1][1:] != started["lease_identity"]
                        or current_proof != _lexical_failure_provenance(proof)
                        or operation.file_identity(pending.lstat()) != operation.file_identity(pending_info)
                        or failed_equivalent.read_record(pending) != intent
                        or failed_equivalent.read_record(work / "started.json") != started):
                    raise Refuse("failure recovery custody changed")
            current()
            output = data / "firecontroller.sqlite"
            out_sha, out = operation.checked_digest(output, max_database_bytes)
            if (out_sha != evidence.get("output_sha256") or out.st_nlink != 1
                    or [out.st_dev, out.st_ino] != evidence.get("output_identity")
                    or (out.st_dev, out.st_ino) == (source_info.st_dev, source_info.st_ino)):
                raise Refuse("failure database identity differs")
            if supervised:
                import supervised_failure
                import supervised_equivalent
                supervised_equivalent.validate_record(work, evidence)

            def check():
                current()
                if supervised:
                    supervised_failure.revalidate_qualified_failure(
                        work, Path(lease), held[-1][1], terminal, evidence["exit_code"])
                if operation.file_identity(output.lstat()) != operation.file_identity(out):
                    raise Refuse("failure database identity changed during settlement")

            check()
            publish_scoped_launch_failure(work, policy["launcher_sha256"], evidence, recovery=proof,
                                          require_current=check)
    return {"state": state, "operation": operation_name,
            "retention": "explicit_disposition_required", "enrolled": False}


def recover_successful_disposition(*, root, budget_lease, source_lease, lease, operation_name,
                                   source_lease_uid=None, source_owner_uid=None,
                                   max_database_bytes=1024**3):
    """Explicitly finish an already-authorized duplicate removal for one named operation."""
    if not re.fullmatch(r'[a-zA-Z0-9_-]{1,80}', operation_name):
        raise Refuse('invalid recovery operation identity')
    root = Path(root)
    with bounded_custody(root, budget_lease=budget_lease, source_lease=source_lease,
                         source_lease_uid=source_lease_uid, lease=lease, readonly_consumer=True) as held:
        work = root / operation_name
        info = work.lstat()
        if not stat.S_ISDIR(info.st_mode) or info.st_uid != os.geteuid() or info.st_mode & 0o077:
            raise Refuse('private recovery workspace required')
        intent = failed_equivalent.read_record(work / SUCCESS_INTENT)
        settle_success(work, intent, {'source_owner_uid': source_owner_uid,
                                      'max_database_bytes': max_database_bytes}, held)
        return success_receipt(intent)


def _prepare_success_disposition(work, source, output, output_sha, terminal, args, held, *,
                                report_pending=False, require_current=None, output_identity=None, source_identity=None,
                                require_existing=False):
    if report_pending and require_current is None:
        raise Refuse('original scoped report proof required for disposition preparation')
    # This invocation created the exact duplicate; retain the original and all proofs.
    # Keep the original consumer descriptor through receipt publication.
    for path, lock in held:
        opened = os.fstat(lock.fileno())
        if failed_equivalent.identity(path) != [opened.st_dev, opened.st_ino]:
            raise Refuse('rehearsal custody lease replaced')
    if failed_equivalent.identity(args['lease']) != terminal.get('lease_identity'):
        raise Refuse('rehearsal consumer lease does not match completion')
    supervised = args.get('supervised') is True
    path = work / SUCCESS_INTENT
    present = report_pending and _disposition_intent_present(path)
    if require_existing and not present:
        raise Refuse('original prepared disposition is missing')
    success_inventory(work, supervised=supervised, removed=False,
                      intent_present=present, report_pending=report_pending)
    _, source_info = operation.checked_file(source, output_sha, args.get('max_database_bytes', 1024**3), args.get('source_owner_uid'))
    if source_identity is not None and operation.file_identity(source_info) != source_identity:
        raise Refuse('recovered disposition source identity changed')
    _, info = operation.checked_file(output, output_sha, args.get('max_database_bytes', 1024**3))
    if (info.st_nlink != 1 or
            (output_identity is not None and operation.file_identity(info) != output_identity)):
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
    if require_current is not None:
        require_current()
    require_unmounted_success_workspace(work)
    if present:
        if failed_equivalent.read_record(path) != intent:
            raise Refuse('recovered disposition intent differs from original proof')
        operation.sync_directory(work)
    else:
        operation.new_json(path, intent)
    return intent


def execute(*, budget_lease, source_lease, source_lease_uid=None, discard_failed_equivalent=False, **args):
    if type(discard_failed_equivalent) is not bool:
        raise Refuse("explicit failure disposal mode required")
    if args.get('discard_passed_output'):
        raise Refuse('bounded producer forbids unverified automatic disposal')
    storage_policy = args.get('storage_policy')
    if storage_policy is not None:
        from rehearsal_storage_contract import validate_policy
        validate_policy(storage_policy, args['runner_sha256'])
    root = Path(args['root'])
    with bounded_custody(root, budget_lease=budget_lease, source_lease=source_lease,
                         source_lease_uid=source_lease_uid, lease=args['lease'],
                         readonly_consumer=storage_policy is not None) as held:
        consumer = held[-1][1]
        original_custody = report_custody(root, held, require_single_links=True)
        admit(root, reserve_new=True)
        prepared = None
        def before_scoped_disposition(work, source, output, output_sha, terminal,
                                      source_stat, output_stat, require_current):
            nonlocal prepared
            if output_sha != args['source_sha256']:
                raise Refuse('scoped disposition requires exact equivalent output')
            def require_original_custody():
                require_current()
                if report_custody(root, held) != original_custody:
                    raise Refuse('scoped disposition lease or workspace changed')
                for path, lock in held:
                    info = os.fstat(lock.fileno())
                    if failed_equivalent.identity(path) != [info.st_dev, info.st_ino]:
                        raise Refuse('scoped disposition lease descriptor changed')

            prepared = _prepare_success_disposition(
                work, source, output, output_sha, terminal, args, held,
                report_pending=True, require_current=require_original_custody,
                output_identity=operation.file_identity(output_stat),
                source_identity=operation.file_identity(source_stat))
            require_original_custody()
        try:
            result = operation.execute(**args, _consumer=consumer,
                                       _bounded_report_custody=original_custody,
                                       _before_scoped_disposition=before_scoped_disposition)
        except (operation.KnownForegroundFailure, operation.KnownSupervisedFailure) as failure:
            if discard_failed_equivalent:
                disposer = (failed_equivalent.dispose if isinstance(failure, operation.KnownForegroundFailure)
                            else supervised_equivalent.dispose)
                try:
                    disposer(args, failure, held[:-1], _consumer=consumer)
                except Exception as disposal_error:
                    # Report the cleanup error without replacing the invocation's
                    # failure classification or retrying the retained intent.
                    raise failure from disposal_error
            raise  # Removing a redundant copy never turns a failed rehearsal into success.
        work = root / args['operation']
        source, _ = operation.checked_file(args['source'], args['source_sha256'], args.get('max_database_bytes', 1024**3), args.get('source_owner_uid'))
        terminal = failed_equivalent.read_record(work / 'terminal.json')
        output = work / 'data' / 'firecontroller.sqlite'
        output_sha, output_info = operation.checked_digest(output, args.get('max_database_bytes', 1024**3))
        if output_sha != terminal['output_sha256']:
            raise Refuse('rehearsal output changed after completion')
        if output_sha != args['source_sha256']:
            return dict(result, retention='explicit_disposition_required', retained_database_bytes=output_info.st_size)
        if storage_policy is not None and prepared is None:
            raise Refuse('scoped equivalent disposition was not prepared by the original owner')
        intent = prepared if prepared is not None else _prepare_success_disposition(
            work, source, output, output_sha, terminal, args, held)
        settle_success(work, intent, args, held)
        return dict(result, retention='verified_equivalent_output_removed')


def main():
    p = argparse.ArgumentParser(description=__doc__)
    for name in ('budget-lease','source-lease','root','lease','operation'):
        p.add_argument('--'+name, required=True)
    launch_inputs = ('source', 'source-sha256', 'runner', 'runner-sha256', 'revision')
    for name in launch_inputs:
        p.add_argument('--'+name)
    p.add_argument('--source-owner-uid', type=int)
    p.add_argument('--source-lease-uid', type=int)
    p.add_argument('--supervised', action='store_true')
    recovery = p.add_mutually_exclusive_group()
    recovery.add_argument('--settle-supervised', action='store_true',
                          help='continue only the original supervised v2 equivalent-copy disposition')
    recovery.add_argument('--settle-success', action='store_true', help='finish only the named prior successful disposition')
    recovery.add_argument('--settle-scoped-report', action='store_true', help='finish only the original qualified scoped report handoff')
    recovery.add_argument('--settle-scoped-failure', action='store_true', help='finish only the original qualified failure scaffold cleanup')
    p.add_argument('--prepare-equivalent-disposition', action='store_true',
                   help='with --settle-scoped-report, authorize later disposal of a verified byte-equivalent copy')
    p.add_argument('--storage-policy-file')
    options = vars(p.parse_args())
    require_entrypoint_report()
    policy_file = options.pop('storage_policy_file')
    launch_keys = [name.replace('-', '_') for name in launch_inputs]
    settle_report = options.pop('settle_scoped_report')
    settle_failure = options.pop('settle_scoped_failure')
    settle_supervised = options.pop('settle_supervised')
    prepare_disposition = options.pop('prepare_equivalent_disposition')
    if prepare_disposition and not settle_report:
        p.error('--prepare-equivalent-disposition requires --settle-scoped-report')
    if settle_report:
        options['prepare_equivalent_disposition'] = prepare_disposition
    if options.pop('settle_success') or settle_report or settle_failure or settle_supervised:
        if (policy_file is not None) != settle_failure or options.pop('supervised') or any(options[key] is not None for key in launch_keys):
            p.error('recovery uses the original intent, not new runner inputs')
        for key in launch_keys:
            del options[key]
        options['operation_name'] = options.pop('operation')
        if settle_failure:
            from rehearsal_storage_contract import read_installer_policy
            result = recover_scoped_failure(**options, storage_policy=read_installer_policy(policy_file))
        elif settle_supervised:
            result = supervised_equivalent.recover_prepared(**options)
        else:
            result = (recover_scoped_report if settle_report else recover_successful_disposition)(**options)
    else:
        if policy_file is None:
            p.error('--storage-policy-file is required when starting a rehearsal')
        from rehearsal_storage_contract import read_installer_policy
        options['storage_policy'] = read_installer_policy(policy_file)
        for flag, key in zip(launch_inputs, launch_keys):
            if options[key] is None:
                p.error(f'--{flag} is required when starting a rehearsal')
        result = execute(**options)
    write_report(result)


if __name__ == '__main__':
    main()
