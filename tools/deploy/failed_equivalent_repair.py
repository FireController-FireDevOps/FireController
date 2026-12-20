"""Bounded completion of an already-unlinked equivalent output; never deletes."""
import os
from pathlib import Path
import re
import stat

import bounded_rehearsal
import failed_equivalent as failed
import rehearsal_operation as operation
from artifact_retention import Refuse


def settle_absent(args, *, budget_lease, source_lease, source_lease_uid=None):
    if args.get('supervised'):
        raise Refuse('supervised failure remains unresolved')
    root = Path(args['root'])
    lease = Path(args['lease'])
    if not re.fullmatch(r'[a-zA-Z0-9_-]{1,80}', args['operation']):
        raise Refuse('invalid repair operation')
    with bounded_rehearsal.bounded_custody(
            root, budget_lease=budget_lease, source_lease=source_lease,
            source_lease_uid=source_lease_uid, lease=lease, readonly_consumer=True,
            return_root_fd=True) as (held, root_fd):
        return _settle_absent(args, held, root_fd)


def _settle_absent(args, held, root_fd):
    root = Path(args['root'])
    work = root / args['operation']
    data = work / 'data'

    def require_root():
        if operation.file_identity(bounded_rehearsal.root_identity(root)) != operation.file_identity(os.fstat(root_fd)):
            raise Refuse('repair workspace root changed')

    require_root()
    work_info = work.lstat()
    if (not stat.S_ISDIR(work_info.st_mode) or work_info.st_uid != os.geteuid()
            or work_info.st_mode & 0o077 or work.resolve() != work or work.is_mount()):
        raise Refuse('private repair workspace required')
    proof = failed.read_record(work / 'failure.json')
    started = failed.read_record(work / 'started.json')
    failed.validate_proof(proof, started)
    intent_path = work / 'failed-disposal-intent.json'
    intent = failed.read_record(intent_path)
    if (set(intent) != {'version','state','evidence','bytes','original_leases'}
            or type(intent['version']) is not int or intent['version'] != 2
            or intent['state'] != 'failed_equivalent_disposal_prepared'
            or not failed.same_json_record(intent['evidence'], proof)
            or not failed.valid_lease_bindings(intent['original_leases'])):
        raise Refuse('unqualified interrupted intent')
    expected = failed.invocation_identity(args, root)
    if any(proof.get(k) != v for k,v in expected.items()) or proof['output_sha256'] != args['source_sha256']:
        raise Refuse('repair invocation mismatch')

    def require_current():
        require_root()
        if (failed.lease_bindings(held) != intent['original_leases']
                or intent['original_leases'][-1][1:] != proof['lease_identity']
                or failed.identity(work) != proof['work_identity']
                or failed.read_record(intent_path) != intent
                or not failed.same_json_record(failed.read_record(work / 'failure.json'), proof)
                or failed.read_record(work / 'started.json') != started):
            raise Refuse('repair custody changed')

    require_current()
    receipt_path = work / 'failed-equivalent-disposal.json'
    receipt = dict(intent, state='failed_equivalent_output_removed')
    receipt_present = os.path.lexists(receipt_path)
    allowed = {'started.json','failure.json','rehearsal.json','data','failed-disposal-intent.json'}
    if receipt_present:
        allowed.add(receipt_path.name)
    failed.require_failure_artifacts(work, allowed, 'unknown repair artifact')
    failed.require_bounded_report(work)
    data_info = data.lstat()
    def require_empty_data():
        failed.require_unmounted_disposition_workspace(work)
        current = data.lstat()
        if (not stat.S_ISDIR(current.st_mode) or data.resolve() != data or data.is_mount()
                or operation.file_identity(current) != operation.file_identity(data_info)
                or any(data.iterdir())):
            raise Refuse('repair never removes remaining output or uses changed data')
    require_empty_data()
    failed.require_no_source_sidecars(args['source'], 'repair source sidecar')
    _, source = operation.checked_file(args['source'], args['source_sha256'],
                                      args.get('max_database_bytes',1024**3), args.get('source_owner_uid'))
    operation.checked_file(args['runner'], args['runner_sha256'], 128*1024**2)
    if type(intent['bytes']) is not int or intent['bytes'] != source.st_size:
        raise Refuse('repair byte identity mismatch')
    if receipt_present:
        failed.verify_disposed(work)
        original_receipt = receipt_path.lstat()
        if failed.read_record(receipt_path) != receipt:
            raise Refuse('conflicting failed disposal receipt')

    data_fd = os.open(data, os.O_RDONLY | os.O_DIRECTORY | os.O_NOFOLLOW)
    try:
        if operation.file_identity(os.fstat(data_fd)) != operation.file_identity(data_info):
            raise Refuse('repair data directory changed before sync')
        os.fsync(data_fd)
    finally:
        os.close(data_fd)
    require_current()
    require_empty_data()
    if receipt_present:
        operation.sync_directory(work)
        require_current()
        require_empty_data()
        if (operation.file_identity(receipt_path.lstat()) != operation.file_identity(original_receipt)
                or failed.read_record(receipt_path) != receipt):
            raise Refuse('failed disposal receipt changed during settlement')
        failed.verify_disposed(work)
    else:
        operation.new_json(receipt_path, receipt)
    return {'state':'failed_equivalent_output_removed','failure_preserved':True}
