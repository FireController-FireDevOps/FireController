"""Explicit fresh supervised duplicate disposal; never adopts old operations."""
from contextlib import nullcontext
import fcntl
import hashlib
import os
import re
from pathlib import Path
import stat
import failed_equivalent as common
import rehearsal_operation as operation
import supervised_failure as supervisor
from artifact_retention import Refuse, open_lease
from rehearsal_storage import StorageRefusal, parse_mounts

EMPTY_DIRS={'dev','etc','proc','root','run','sys','tmp','usr','var'}
RECORDS={'started.json','supervisor-start.json','supervisor-observed.json','supervised-failure.json'}
INTENT='supervised-disposal-intent.json'
RECEIPT='supervised-equivalent-disposal.json'


def validate_record(work, proof):
    fields=common.START_FIELDS|{'state','exit_code','supervisor','output_sha256','output_identity'}
    if not isinstance(proof,dict) or set(proof)!=fields or proof['state']!='qualified_supervised_failure_evidence_only':
        raise Refuse('invalid supervised failure schema')
    started=common.read_record(work/'started.json')
    terminal=proof['supervisor']
    if not isinstance(terminal,dict) or type(terminal.get('exit_code')) is not int or terminal.get('state')!='known_failed_unit' or terminal.get('exit_code')!=proof['exit_code']:
        raise Refuse('invalid supervised terminal binding')
    # Reuse the strict shared field validator only for scalar/start identity
    # validation. This does not turn supervised evidence into foreground authority.
    typed={k:proof[k] for k in common.START_FIELDS}
    typed.update(state='failed_foreground_reaped',exit_code=proof['exit_code'],finished_at=0,
        work_identity=terminal.get('work_identity'),output_identity=proof['output_identity'],output_sha256=proof['output_sha256'])
    common.validate_proof(typed,started)
    if proof['root']!=str(work.parent) or proof['operation']!=work.name or terminal.get('work')!=str(work):
        raise Refuse('supervised operation mismatch')
    if common.identity(work) != terminal['work_identity']:
        raise Refuse('supervised workspace identity changed')
    observed=common.read_record(work/'supervisor-observed.json')
    start=common.read_record(work/'supervisor-start.json')
    if type(observed.get('version')) is not int or observed.get('version')!=1 or type(start.get('version')) is not int:raise Refuse('invalid supervised binding version')
    if terminal!=dict(observed,state='known_failed_unit',exit_code=proof['exit_code']) or start!={k:v for k,v in observed.items() if k not in ('invocation','cgroup')}:
        raise Refuse('supervised observation changed')
    if observed.get('unit')!=supervisor.unit_for(work) or observed.get('cgroup')!='/system.slice/'+supervisor.unit_for(work):
        raise Refuse('supervised unit mismatch')
    return observed


def verify_root_scaffold(work, path, info):
    """Recognize only the inert systemd scaffold; never remove it here."""
    if (not stat.S_ISDIR(info.st_mode) or info.st_uid != 0
            or info.st_dev != work.lstat().st_dev):
        raise Refuse("unexpected systemd root scaffold")
    try:
        with open("/proc/self/mountinfo", encoding="utf-8", errors="surrogateescape") as table:
            mounts = parse_mounts(table)
        if not mounts or any(m.target == path or path in m.target.parents for m in mounts):
            raise Refuse("cannot verify unmounted systemd root scaffold")
        if any(path.iterdir()):
            raise Refuse("nonempty systemd root scaffold")
        current = path.lstat()
    except (OSError, StorageRefusal) as exc:
        raise Refuse("cannot verify systemd root scaffold") from exc
    if (current.st_dev, current.st_ino, current.st_uid, current.st_mode) != (
            info.st_dev, info.st_ino, info.st_uid, info.st_mode):
        raise Refuse("systemd root scaffold changed")


def inventory(work, *, removed, database_removed=False):
    if not (work/'data').is_dir() or (work/'data').is_symlink():raise Refuse('missing sandbox data directory')
    allowed=RECORDS|EMPTY_DIRS|{'data','artifact.lease','rehearsal.json',INTENT,RECEIPT}
    if not removed:allowed.add('migration-runner')
    for p in work.iterdir():
        s=p.lstat()
        if p.name=='root' and s.st_uid==0:
            verify_root_scaffold(work,p,s)
            continue
        if p.name not in allowed or stat.S_ISLNK(s.st_mode) or s.st_uid!=os.geteuid():raise Refuse('unknown sandbox artifact')
        if p.name in EMPTY_DIRS:
            if not stat.S_ISDIR(s.st_mode) or any(p.iterdir()):raise Refuse('nonempty sandbox mountpoint')
        elif p.name=='data':
            expected=[] if removed or database_removed else ['firecontroller.sqlite']
            if not stat.S_ISDIR(s.st_mode) or sorted(x.name for x in p.iterdir())!=expected:raise Refuse('unknown sandbox data')
        elif p.name=='migration-runner':
            if not stat.S_ISREG(s.st_mode) or s.st_nlink!=1:raise Refuse('unsafe staged runner')
        elif p.name=='artifact.lease':
            if not stat.S_ISREG(s.st_mode) or s.st_size!=0 or s.st_nlink!=1:raise Refuse('unsafe lease mountpoint')
        elif not stat.S_ISREG(s.st_mode) or s.st_size>operation.MAX_REPORT or s.st_nlink!=1:
            raise Refuse('unsafe retained failure proof')


def sync(path):
    fd=os.open(path,os.O_RDONLY|os.O_DIRECTORY)
    try:os.fsync(fd)
    finally:os.close(fd)


def lease_bindings(held):
    """Bind each original lease path and open inode in custody acquisition order."""
    if len(held) != 3:
        raise Refuse('three original supervised leases required')
    bindings = []
    for path, fd in held:
        path = Path(path)
        opened = os.fstat(fd.fileno())
        identity = [opened.st_dev, opened.st_ino]
        if not path.is_absolute() or path.resolve() != path or common.identity(path) != identity:
            raise Refuse('supervised lease replaced')
        bindings.append([str(path), *identity])
    if len({tuple(binding[1:]) for binding in bindings}) != 3:
        raise Refuse('separate supervised lease identities required')
    return bindings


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


def prepared_intent(work, intent, proof, held):
    fields = {'version', 'state', 'evidence', 'database_bytes', 'runner_bytes',
              'runner_identity', 'original_leases'}
    if (not isinstance(intent, dict) or set(intent) != fields
            or type(intent['version']) is not int or intent['version'] != 2
            or intent['state'] != 'prepared' or intent['evidence'] != proof
            or proof['output_sha256'] != proof['source_sha256']
            or type(intent['database_bytes']) is not int or intent['database_bytes'] < 0
            or type(intent['runner_bytes']) is not int or intent['runner_bytes'] <= 0
            or not isinstance(intent['runner_identity'], list)
            or len(intent['runner_identity']) != 2
            or any(type(n) is not int or n < 0 for n in intent['runner_identity'])
            or not valid_lease_bindings(intent['original_leases'])
            or intent['original_leases'] != lease_bindings(held)
            or intent['original_leases'][-1][1:] != proof['lease_identity']):
        raise Refuse('invalid supervised continuation intent or original lease identity')
    if common.identity(work) != proof['supervisor']['work_identity']:
        raise Refuse('supervised workspace identity changed')


def require_unmounted_recovery_workspace(work):
    directories = (work, work / 'data')
    for directory in directories:
        if directory.resolve() != directory or directory.is_mount():
            raise Refuse('supervised recovery workspace or data is mounted or noncanonical')
    # is_mount() cannot identify a bind mount that leaves device/inode unchanged.
    try:
        with open("/proc/self/mountinfo", encoding="utf-8", errors="surrogateescape") as table:
            mounts = parse_mounts(table)
    except (OSError, StorageRefusal) as exc:
        raise Refuse("cannot establish supervised recovery mount inventory") from exc
    if not mounts or any(mount.target in directories for mount in mounts):
        raise Refuse("supervised recovery workspace or data is mounted or unqualified")


def recover_prepared(*, root, budget_lease, source_lease, lease, operation_name,
                     source_lease_uid=None, source_owner_uid=None, max_database_bytes=1024**3):
    """Continue only the named v2 supervised disposition with a retained staged runner."""
    from bounded_rehearsal import bounded_custody

    if not re.fullmatch(r'[a-zA-Z0-9_-]{1,80}', operation_name):
        raise Refuse('invalid supervised recovery operation identity')
    root, lease = Path(root), Path(lease)
    with bounded_custody(root, budget_lease=budget_lease, source_lease=source_lease,
                         source_lease_uid=source_lease_uid, lease=lease,
                         readonly_consumer=True) as held:
        work = root / operation_name
        info = work.lstat()
        if not stat.S_ISDIR(info.st_mode) or info.st_uid != os.geteuid() or info.st_mode & 0o077:
            raise Refuse('private supervised recovery workspace required')
        require_unmounted_recovery_workspace(work)
        proof = common.read_record(work / 'supervised-failure.json')
        observed = validate_record(work, proof)
        intent = common.read_record(work / INTENT)
        prepared_intent(work, intent, proof, held)
        if os.path.lexists(work / RECEIPT):
            raise Refuse('supervised disposition already has a receipt')
        if supervisor.qualify_failure(work, lease, held[-1][1], observed, proof['exit_code']) != proof['supervisor']:
            raise Refuse('supervised terminal identity changed')
        source, runner = Path(proof['source_path']), Path(proof['runner_path'])
        if any(path.resolve() != path for path in (root, source, runner)):
            raise Refuse('canonical supervised argument required')
        common.require_no_source_sidecars(source, 'supervised source sidecar')
        _, original_db = operation.checked_file(source, proof['source_sha256'], max_database_bytes, source_owner_uid)
        _, original_runner = operation.checked_file(runner, proof['runner_sha256'], 128*1024**2)
        inventory(work, removed=False, database_removed=True)
        runner_copy = work / 'migration-runner'
        # A v2 intent never proves that the final runner removal was
        # authorized before an interruption. Keep refusing absent-only proof.
        def require_staged_runner():
            _, staged = operation.checked_file(runner_copy, proof['runner_sha256'], 128*1024**2)
            staged_id = [staged.st_dev, staged.st_ino]
            if (staged_id != intent['runner_identity'] or staged.st_size != intent['runner_bytes']
                    or staged.st_nlink != 1 or common.identity(runner_copy) != staged_id
                    or staged_id in ([original_db.st_dev, original_db.st_ino],
                                     [original_runner.st_dev, original_runner.st_ino])):
                raise Refuse('retained supervised runner changed')
        if ([original_db.st_dev, original_db.st_ino] == proof['output_identity']
                or original_db.st_size != intent['database_bytes']):
            raise Refuse('protected supervised database changed')
        require_staged_runner()
        if (common.read_record(work / INTENT) != intent
                or common.read_record(work / 'supervised-failure.json') != proof):
            raise Refuse('retained supervised recovery evidence changed')
        prepared_intent(work, intent, proof, held)
        if supervisor.qualify_failure(work, lease, held[-1][1], observed, proof['exit_code']) != proof['supervisor']:
            raise Refuse('supervised terminal identity changed')
        sync(work / 'data')
        require_unmounted_recovery_workspace(work)
        prepared_intent(work, intent, proof, held)
        require_staged_runner()
        if supervisor.qualify_failure(work, lease, held[-1][1], observed, proof['exit_code']) != proof['supervisor']:
            raise Refuse('supervised terminal identity changed')
        runner_copy.unlink()
        sync(work)
        inventory(work, removed=True)
        receipt = dict(intent, state='verified_supervised_equivalents_removed')
        operation.new_json(work / RECEIPT, receipt)
        return receipt


def dispose(args, failure, held_locks, *, _consumer=None):
    if not isinstance(failure,operation.KnownSupervisedFailure):raise Refuse('fresh supervised invocation required')
    # Match the producer's lexical Path normalization, without resolving
    # symlinks or broadening what counts as a canonical protected path.
    paths={name:Path(args[name]) for name in ('root','source','runner','lease')}
    if any(not path.is_absolute() or path.resolve()!=path for path in paths.values()):
        raise Refuse('canonical supervised argument required')
    args=dict(args, **paths)
    work=args['root']/args['operation'];proof=failure.evidence
    observed=validate_record(work,proof)
    if proof['output_sha256']!=args['source_sha256']:return 0
    expected={'root':str(args['root']),'operation':args['operation'],'source_path':str(args['source']),
        'source_sha256':args['source_sha256'],'runner_path':str(args['runner']),'runner_sha256':args['runner_sha256'],'source_revision':args['revision']}
    if any(proof[k]!=v for k,v in expected.items()):raise Refuse('supervised argument mismatch')
    output=work/'data/firecontroller.sqlite';runner_copy=work/'migration-runner'
    lease_context = open_lease(args['lease']) if _consumer is None else nullcontext(_consumer)
    with lease_context as consumer:
        fcntl.flock(consumer,fcntl.LOCK_EX|fcntl.LOCK_NB)
        def custody():
            for path,fd in held_locks+[(args['lease'],consumer)]:
                s=os.fstat(fd.fileno())
                if common.identity(path)!=[s.st_dev,s.st_ino]:raise Refuse('supervised lease replaced')
            if common.read_record(work/'supervised-failure.json')!=proof:raise Refuse('supervised failure changed')
            validate_record(work,proof)
            if supervisor.qualify_failure(work,Path(args['lease']),consumer,observed,proof['exit_code'])!=proof['supervisor']:
                raise Refuse('supervised terminal identity changed')
            common.require_no_source_sidecars(args['source'], 'source sidecar')
            operation.checked_file(args['source'],args['source_sha256'],args.get('max_database_bytes',1024**3),args.get('source_owner_uid'))
            operation.checked_file(args['runner'],args['runner_sha256'],128*1024**2)
        custody();inventory(work,removed=False)
        _,db=operation.checked_file(output,args['source_sha256'],args.get('max_database_bytes',1024**3))
        _,runner=operation.checked_file(runner_copy,args['runner_sha256'],128*1024**2)
        if [db.st_dev,db.st_ino]!=proof['output_identity'] or db.st_nlink!=1 or runner.st_nlink!=1:
            raise Refuse('supervised duplicate identity changed')
        if common.identity(args['source'])==[db.st_dev,db.st_ino] or common.identity(args['runner'])==[runner.st_dev,runner.st_ino]:raise Refuse('protected input aliases duplicate')
        if runner.st_size<=0:raise Refuse("supervised runner is empty")
        intent={'version':2,'state':'prepared','evidence':proof,'database_bytes':db.st_size,'runner_bytes':runner.st_size,
                'runner_identity':[runner.st_dev,runner.st_ino],
                'original_leases':lease_bindings(held_locks+[(args['lease'],consumer)])}
        operation.new_json(work/INTENT,intent)
        custody();inventory(work,removed=False)
        if common.identity(output)!=proof['output_identity']:raise Refuse('database identity changed')
        operation.checked_file(output,args['source_sha256'],args.get('max_database_bytes',1024**3))
        output.unlink();sync(work/'data')
        custody()
        if common.identity(runner_copy)!=intent['runner_identity']:raise Refuse('runner identity changed')
        operation.checked_file(runner_copy,args['runner_sha256'],128*1024**2)
        runner_copy.unlink();sync(work)
        inventory(work,removed=True)
        operation.new_json(work/RECEIPT,dict(intent,state='verified_supervised_equivalents_removed'))
        return db.st_size+runner.st_size


def verify_disposed(work):
    receipt=common.read_record(work/RECEIPT);intent=common.read_record(work/INTENT)
    fields={'version','state','evidence','database_bytes','runner_bytes','runner_identity'}
    if receipt.get('version')==2:
        fields.add('original_leases')
        if not valid_lease_bindings(receipt.get('original_leases')):
            raise Refuse('invalid retained supervised lease bindings')
    if (not isinstance(receipt,dict) or set(receipt)!=fields or type(receipt['version']) is not int or receipt['version'] not in (1,2)
            or receipt['state']!='verified_supervised_equivalents_removed' or type(intent.get('version')) is not int
            or intent!=dict(receipt,state='prepared')):raise Refuse('invalid supervised disposition')
    database_bytes, runner_bytes = receipt['database_bytes'], receipt['runner_bytes']
    if type(database_bytes) is not int or database_bytes < 0 or type(runner_bytes) is not int or runner_bytes <= 0:
        raise Refuse('invalid supervised byte counts')
    rid=receipt['runner_identity']
    if not isinstance(rid,list) or len(rid)!=2 or any(type(x) is not int or x<0 for x in rid):raise Refuse('invalid runner identity')
    proof=common.read_record(work/'supervised-failure.json')
    validate_record(work,proof)
    if receipt['version']==2 and receipt['original_leases'][-1][1:]!=proof['lease_identity']:
        raise Refuse('retained supervised consumer lease changed')
    if (receipt['evidence'] != proof or proof['output_sha256'] != proof['source_sha256']
            or (database_bytes == 0 and proof['output_sha256'] != hashlib.sha256(b'').hexdigest())):
        raise Refuse('invalid supervised equivalence')
    inventory(work,removed=True)
