"""Opt-in producer-owned equivalent failure output, never historical adoption."""
from contextlib import nullcontext
import fcntl
import hashlib
import os
import stat
import re
import math
from pathlib import Path
import rehearsal_operation as operation
from artifact_retention import Refuse, bounded_json, bounded_regular_file, open_lease
from rehearsal_storage import StorageRefusal, parse_mounts


def identity(path):
    s=Path(path).lstat()
    return [s.st_dev,s.st_ino]


def read_record(path):
    # JSON escaping several canonical paths can exceed their pathname byte lengths.
    data, _ = bounded_regular_file(path, operation.MAX_REPORT, private_mask=0o077)
    try:
        body = bounded_json(data, object_pairs_hook=operation.unique_report_fields)
    except Refuse:
        raise
    except ValueError as error:
        raise Refuse('invalid failure record') from error
    if not isinstance(body, dict):
        raise Refuse('invalid failure record')
    return body


START_FIELDS={'version','kind','source_path','source_sha256','runner_path','runner_sha256','source_revision','operation','root','lease_identity'}
FAIL_FIELDS=START_FIELDS|{'state','exit_code','finished_at','work_identity','output_identity','output_sha256'}


def _finite_timestamp(value):
    if type(value) not in (int, float):
        return False
    try:
        return math.isfinite(value)
    except OverflowError:
        return False


def validate_proof(proof, started):
    if (not isinstance(proof,dict) or set(proof)!=FAIL_FIELDS
            or not isinstance(started,dict) or set(started)!=START_FIELDS
            or started!={k:proof[k] for k in START_FIELDS}
            or type(proof['version']) is not int or proof['version']!=1
            or type(started['version']) is not int or started['version']!=1
            or proof['kind']!='replayable-rehearsal-not-enrolled'
            or proof['state']!='failed_foreground_reaped'
            or type(proof['exit_code']) is not int or proof['exit_code']==0
            or not _finite_timestamp(proof['finished_at'])):
        raise Refuse('invalid complete failure identity')
    for name in ('source_sha256','runner_sha256','output_sha256'):
        if not isinstance(proof[name],str) or not re.fullmatch('[0-9a-f]{64}',proof[name]):raise Refuse('invalid failure digest')
    if not isinstance(proof['source_revision'],str) or not re.fullmatch('[0-9a-f]{40}',proof['source_revision']):raise Refuse('invalid failure revision')
    if not isinstance(proof['operation'],str) or not re.fullmatch('[a-zA-Z0-9_-]{1,80}',proof['operation']):raise Refuse('invalid failure operation')
    for name in ('source_path','runner_path','root'):
        if not isinstance(proof[name],str) or not Path(proof[name]).is_absolute():raise Refuse('invalid failure path')
    for value in (started['lease_identity'], proof['lease_identity'], proof['work_identity'], proof['output_identity']):
        if not isinstance(value,list) or len(value)!=2 or any(type(n) is not int or n<0 for n in value):raise Refuse('invalid failure inode')


def require_failure_artifacts(work, allowed, message):
    for path in work.iterdir():
        if path.is_symlink() or path.name not in allowed | {'tmp'}:
            raise Refuse(message)
        if path.name == 'tmp' and (not path.is_dir() or any(path.iterdir())):
            raise Refuse(message)


require_no_source_sidecars = operation.require_no_source_sidecars


def reject_mounted_scaffold(path, mounts):
    if not mounts or any(mount.target == path or path in mount.target.parents for mount in mounts):
        raise Refuse("cannot verify unmounted failure scaffold")


def require_unmounted_disposition_workspace(work):
    directories = (work, work / 'data')
    for directory in directories:
        if directory.resolve() != directory or directory.is_mount():
            raise Refuse('disposition workspace or data is mounted or noncanonical')
    # is_mount() cannot identify a bind mount that leaves device/inode unchanged.
    try:
        with open("/proc/self/mountinfo", encoding="utf-8", errors="surrogateescape", newline="\n") as table:
            mounts = parse_mounts(table)
    except (OSError, StorageRefusal) as exc:
        raise Refuse("cannot establish disposition mount inventory") from exc
    if not mounts or any(mount.target in directories for mount in mounts):
        raise Refuse("disposition workspace or data is mounted or unqualified")
    reject_mounted_scaffold(work / "tmp", mounts)
    return mounts


def require_bounded_report(work):
    try:
        info = (work / 'rehearsal.json').lstat()
    except FileNotFoundError:
        return  # A failed runner may never have created a report.
    if (not stat.S_ISREG(info.st_mode) or info.st_uid != os.geteuid()
            or info.st_nlink != 1 or info.st_size > operation.MAX_REPORT):
        raise Refuse('unsafe retained failure report')


def invocation_identity(args, root):
    # Match the producer's lexical Path spelling, never resolve symlinks.
    return {'root':str(root),'operation':args['operation'],'source_path':str(Path(args['source'])),
        'source_sha256':args['source_sha256'],'runner_path':str(Path(args['runner'])),
        'runner_sha256':args['runner_sha256'],'source_revision':args['revision']}


def valid_lease_bindings(bindings):
    return (
        isinstance(bindings, list) and len(bindings) == 3
        and all(isinstance(item, list) and len(item) == 3 and isinstance(item[0], str)
                and Path(item[0]).is_absolute()
                and all(type(value) is int and value >= 0 for value in item[1:])
                for item in bindings)
        and len({item[0] for item in bindings}) == 3
        and len({tuple(item[1:]) for item in bindings}) == 3
    )


def lease_bindings(held):
    bindings = []
    for path, fd in held:
        path = Path(path)
        s = os.fstat(fd.fileno())
        if path.resolve() != path or identity(path) != [s.st_dev, s.st_ino]:
            raise Refuse('failed disposition lease changed')
        bindings.append([str(path), s.st_dev, s.st_ino])
    if not valid_lease_bindings(bindings):
        raise Refuse('three distinct original failed-disposition leases required')
    return bindings


def dispose(args, failure, held_locks, *, _consumer=None):
    # Only the catch site surrounding this invocation may call this helper.
    # The durable record alone is deliberately not an enrollment API.
    if not isinstance(failure, operation.KnownForegroundFailure):
        raise Refuse('known invocation failure required')
    proof=failure.evidence
    root=Path(args['root']);work=root/args['operation']
    validate_proof(proof,read_record(work/'started.json'))
    output=work/'data/firecontroller.sqlite'
    limit=args.get('max_database_bytes',1024**3)
    if args.get('supervised') or proof['state']!='failed_foreground_reaped':
        raise Refuse('supervised failure remains unresolved')
    expected=invocation_identity(args,root)
    if any(proof.get(k)!=v for k,v in expected.items()):
        raise Refuse('failure invocation identity mismatch')
    if proof['output_sha256']!=args['source_sha256']:
        return 0  # Unique failure state is diagnostic/recovery material.
    lease_context = open_lease(args['lease']) if _consumer is None else nullcontext(_consumer)
    with lease_context as consumer:
        fcntl.flock(consumer,fcntl.LOCK_EX|fcntl.LOCK_NB)
        def validate():
            require_unmounted_disposition_workspace(work)
            for path,fd in held_locks+[(args['lease'],consumer)]:
                s=os.fstat(fd.fileno())
                if identity(path)!=[s.st_dev,s.st_ino]:raise Refuse('custody lease replaced')
            if identity(args['lease'])!=proof['lease_identity'] or identity(work)!=proof['work_identity']:
                raise Refuse('failure custody identity changed')
            if not same_json_record(read_record(work/'failure.json'), proof):
                raise Refuse('failure proof changed')
            started=read_record(work/'started.json')
            validate_proof(proof,started)
            allowed={'started.json','failure.json','rehearsal.json','data','failed-disposal-intent.json'}
            require_failure_artifacts(work, allowed, 'unexpected failure artifact')
            require_bounded_report(work)
            if not operation.directory_has_only(work/'data', 'firecontroller.sqlite'):
                raise Refuse('unexpected data or sidecar')
            require_no_source_sidecars(args['source'], 'source sidecar')
            operation.checked_file(args['source'],args['source_sha256'],limit,args.get('source_owner_uid'))
            operation.checked_file(args['runner'],args['runner_sha256'],128*1024**2)
            _,s=operation.checked_file(output,args['source_sha256'],limit)
            if [s.st_dev,s.st_ino]!=proof['output_identity'] or s.st_nlink!=1:
                raise Refuse('failure output identity changed')
            if identity(args['source'])==[s.st_dev,s.st_ino]:raise Refuse('source aliases output')
            return s
        info=validate()
        intent={'version':2,'state':'failed_equivalent_disposal_prepared','evidence':proof,'bytes':info.st_size,
                'original_leases':lease_bindings(held_locks+[(args['lease'],consumer)])}
        operation.new_json(work/'failed-disposal-intent.json',intent)
        validate()
        output.unlink()
        fd=os.open(output.parent,os.O_RDONLY|os.O_DIRECTORY)
        try:os.fsync(fd)
        finally:os.close(fd)
        require_unmounted_disposition_workspace(work)
        operation.new_json(work/'failed-equivalent-disposal.json',dict(intent,state='failed_equivalent_output_removed'))
        return info.st_size


def same_json_record(left, right):
    """Compare decoded JSON without Python's bool/int/float coercions."""
    pending = [(left, right)]
    while pending:
        a, b = pending.pop()
        if type(a) is not type(b):
            return False
        if isinstance(a, dict):
            if a.keys() != b.keys():
                return False
            pending.extend((a[key], b[key]) for key in a)
        elif isinstance(a, list):
            if len(a) != len(b):
                return False
            pending.extend(zip(a, b))
        elif a != b:
            return False
    return True


def verify_disposed(work):
    require_unmounted_disposition_workspace(work)
    receipt=read_record(work/'failed-equivalent-disposal.json')
    intent=read_record(work/'failed-disposal-intent.json')
    proof=read_record(work/'failure.json')
    validate_proof(proof,read_record(work/'started.json'))
    fields={'version','state','evidence','bytes'}
    if receipt.get('version')==2:
        fields.add('original_leases')
        bindings=receipt.get('original_leases')
        if not valid_lease_bindings(bindings) or bindings[-1][1:]!=proof['lease_identity']:
            raise Refuse('unproven original failed disposition leases')
    if (set(receipt)!=fields or type(receipt['version']) is not int or receipt['version'] not in (1,2)
            or receipt['state']!='failed_equivalent_output_removed'
            or not same_json_record(receipt['evidence'], proof) or type(receipt['bytes']) is not int or receipt['bytes']<0
            or (receipt['bytes']==0 and proof['output_sha256']!=hashlib.sha256(b'').hexdigest())
            or type(intent.get('version')) is not int
            or not same_json_record(intent, dict(receipt, state='failed_equivalent_disposal_prepared'))
            or proof.get('operation')!=work.name or proof.get('root')!=str(work.parent)
            or proof.get('work_identity')!=identity(work)
            or proof.get('state')!='failed_foreground_reaped'
            or proof.get('output_sha256')!=proof.get('source_sha256')):
        raise Refuse('unproven failed disposition')
    allowed={'started.json','failure.json','rehearsal.json','data','failed-disposal-intent.json','failed-equivalent-disposal.json'}
    require_failure_artifacts(work, allowed, 'unexpected retained failure artifact')
    require_bounded_report(work)
    if not (work/'data').is_dir() or any((work/'data').iterdir()):raise Refuse('unresolved failed data')
