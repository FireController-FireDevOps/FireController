"""Observe a fresh producer-owned service; no unit or artifact cleanup."""
import hashlib
import json
import os
from pathlib import Path
import re
import subprocess
import tempfile
from artifact_retention import Refuse, bounded_regular_file
from rehearsal_operation import new_json, supervised_command

FIELDS=('LoadState','ActiveState','SubState','InvocationID','ControlGroup','MainPID','ControlPID','Result','ExecMainStatus')

def unit_for(work):
    return 'fc-rehearsal-'+hashlib.sha256(str(work).encode()).hexdigest()[:24]+'.service'

def properties(unit):
    result=subprocess.run(['/usr/bin/systemctl','show',unit,'--no-pager']+['--property='+x for x in FIELDS],capture_output=True,text=True,timeout=5,check=True)
    if len(result.stdout)>16384:raise Refuse('supervisor observation oversized')
    values={}
    for line in result.stdout.splitlines():
        key,value=line.split('=',1)
        if key not in FIELDS or key in values:raise Refuse('supervisor observation schema')
        values[key]=value
    if set(values)!=set(FIELDS):raise Refuse('incomplete supervisor observation')
    return values


def ident(path):
    s=Path(path).lstat();return [s.st_dev,s.st_ino]


def require_invocation_launcher(launcher):
    """Reject name-only systemd clients before creating the operation."""
    try:
        version = subprocess.run([launcher, '--version'], stdout=subprocess.PIPE,
                                 stderr=subprocess.DEVNULL, timeout=5, check=True,
                                 env=dict(os.environ, LC_ALL='C')).stdout
    except (OSError, subprocess.SubprocessError) as exc:
        raise Refuse('cannot qualify supervisor launcher') from exc
    first_line = version.split(b'\n', 1)[0] if len(version) <= 8192 else b''
    release = re.match(rb'systemd ([0-9]{1,4})(?=[. \t(]|$)', first_line)
    # Upstream v255 first emits the exact unit + invocation ID for services.
    # A supported version alone is never evidence: require the actual receipt.
    if release is None or int(release[1]) < 255:
        raise Refuse('supervisor launcher requires systemd 255 or newer with exact invocation receipts')



def require_normal_exit(body, limit):
    # Type=exec may report a signal as a clean unit result. Require the
    # manager-reported child wait code and status as well as launcher success.
    lines = [line.lstrip(b" \t") for line in body.splitlines()]
    normal_status = (  # Exact upstream v252/v255 and v256+ forms; other forms refuse.
        [b'Main processes terminated with: code=exited/status=0'],
        [b'Main processes terminated with: code=exited, status=0/SUCCESS'],
    )
    if (len(body) > limit or
            [line for line in lines if line.startswith(b'Finished with result: ')]
            != [b'Finished with result: success'] or
            [line for line in lines if line.startswith(b'Main processes terminated with: ')]
            not in normal_status):
        raise Refuse("normal supervised exit unproven")


def checked_scoped_report_supervisor_witness(work, invocation, launch_sha256,
                                             manager, live_group_identity, terminal):
    """Normalize an original-owner terminal sample before report publication.

    A future qualified same-connection observer must take and authenticate
    the live cgroup identity and then obtain both terminal samples from the
    held cgroup descriptor and original manager. This is not an observer,
    does not authenticate a later file, and is deliberately not wired to
    either existing launcher or recovery path.
    """
    def exact_id(value):
        return (type(value) is str and re.fullmatch(r"[0-9a-f]{32}", value)
                and value != "0" * 32)

    expected_unit = unit_for(work)
    expected_group = "/system.slice/" + expected_unit
    fields = {"manager", "unit", "invocation", "state", "job_pending",
              "result", "wait_code", "wait_status", "main_pid", "control_pid",
              "cgroup", "cgroup_identity", "populated"}
    if (not exact_id(invocation) or type(launch_sha256) is not str
            or re.fullmatch(r"[0-9a-f]{64}", launch_sha256) is None
            or type(manager) is not str or re.fullmatch(r":[0-9]{1,10}\.[0-9]{1,20}", manager) is None
            or type(live_group_identity) not in (tuple, list) or len(live_group_identity) != 2
            or any(type(n) is not int or not 0 < n <= 2**64 - 1 for n in live_group_identity)
            or type(terminal) is not dict or set(terminal) != fields):
        raise Refuse("original supervised report witness unavailable")

    if (terminal["manager"] != manager or terminal["unit"] != expected_unit
            or terminal["invocation"] != invocation or terminal["state"] != "inactive"
            or terminal["job_pending"] is not False or terminal["result"] != "success"
            or terminal["wait_code"] != "exited" or terminal["cgroup"] != expected_group
            or type(terminal["cgroup_identity"]) not in (tuple, list)
            or tuple(terminal["cgroup_identity"]) != tuple(live_group_identity)
            or any(type(n) is not int for n in terminal["cgroup_identity"])
            or any(type(terminal[k]) is not int or terminal[k] != 0
                   for k in ("wait_status", "main_pid", "control_pid", "populated"))):
        raise Refuse("original supervised report witness unresolved")
    return {"version": 1, "unit": expected_unit, "invocation": invocation,
            "launch_sha256": launch_sha256, "manager": manager,
            "cgroup": expected_group, "cgroup_identity": list(live_group_identity),
            "outcome": "normal_exit_and_empty_original_cgroup"}


def run_observed(work, lease, lease_identity, command, *, timeout=210, scoped_uid=None):
    """Caller owns freshly created private work and producer budget/source custody.

    Caller releases consumer lease for service handoff, then reacquires it before
    qualifying the returned binding. This function never declares safe disposal.
    """
    work=Path(work);unit=unit_for(work)
    if not work.is_absolute() or work.resolve()!=work or ident(lease)!=lease_identity:
        raise Refuse('supervisor operation identity')
    # Rebuild the exact supported command, isolating runner output from the
    # launcher receipt; output still must not reach a log or the caller.
    expected = observed_command(work, Path(lease), Path(lease).lstat(), scoped_uid=scoped_uid)
    if command != expected:
        raise Refuse('retained exact supervisor command required')
    if properties(unit)['LoadState']!='not-found':raise Refuse('supervisor unit already exists')
    binding={'version':1,'unit':unit,'work':str(work),'work_identity':ident(work),
        'lease':str(lease),'lease_identity':lease_identity,
        'command_sha256':hashlib.sha256(json.dumps(command,separators=(',',':')).encode()).hexdigest()}
    new_json(work/'supervisor-start.json',binding)
    cgroup='/system.slice/'+unit
    prefix=b'Running as unit: '+unit.encode('ascii')+b'; invocation ID: '
    limit=16384
    with tempfile.TemporaryFile(dir=work) as launcher_output:
        child=subprocess.Popen(command,stdout=subprocess.DEVNULL,stderr=launcher_output,
            env=dict(os.environ, LC_ALL='C', LANG='C', SYSTEMD_COLORS='off', SYSTEMD_LOG_COLOR='0', SYSTEMD_LOG_TARGET='console',
                     SYSTEMD_LOG_LEVEL='info', SYSTEMD_LOG_LOCATION='0',
                     SYSTEMD_LOG_TIME='0', SYSTEMD_LOG_TID='0'))
        try:
            code=child.wait(timeout=timeout)
        except BaseException as error:
            # Reap only the waiting client. This says nothing about whether
            # systemd's service or descendants stopped.
            if child.poll() is None:
                child.terminate()
                try:child.wait(timeout=5)
                except subprocess.TimeoutExpired:
                    child.kill()
                    child.wait(timeout=5)
            else:
                child.wait()
            if isinstance(error, subprocess.TimeoutExpired):
                raise Refuse('supervisor client deadline; service unresolved') from None
            raise
        if code<0:
            return code,None
        launcher_output.seek(0)
        receipt=launcher_output.read(limit+1)
    if code == 0:
        require_normal_exit(receipt, limit)
        return code, None
    receipts=[line for line in receipt.splitlines() if line.startswith(b'Running as unit: ')]
    if len(receipt)>limit or len(receipts)!=1:
        return code,None
    line=receipts[0]
    invocation=line[len(prefix):] if line.startswith(prefix) else None
    if invocation is None or not re.fullmatch(rb'[0-9a-f]{32}',invocation) or invocation==b'0'*32:
        return code,None
    # The launcher binds the exact invocation independently of its runtime
    # duration. qualify_failure still revalidates terminal state and cgroup
    # emptiness synchronously while holding the original consumer lease.
    observed=dict(binding,invocation=invocation.decode('ascii'),cgroup=cgroup)
    new_json(work/'supervisor-observed.json',observed)
    return code,observed


def observed_command(work, lease, lock_stat, *, scoped_uid=None):
    command=supervised_command(work,lease,lock_stat,observe_failure=True)
    runner=command.index('/migration-runner')
    flags=[part for part in command[:runner] if part not in ('--pipe','--collect')]
    flags+=['--property=StandardInput=null','--property=StandardOutput=null','--property=StandardError=null']
    observed = flags+command[runner:]
    if scoped_uid is not None:
        from rehearsal_launch_contract import supervised
        observed = supervised(observed, runner_uid=scoped_uid)
    return observed



def qualify_failure(work, lease, consumer, observed, code):
    """Synchronous terminal revalidation under caller-held same consumer lease."""
    work=Path(work)
    if not observed or type(code) is not int or code<=0:raise Refuse('unknown supervised failure')
    opened=os.fstat(consumer.fileno())
    if (observed.get('work')!=str(work) or observed.get('work_identity')!=ident(work)
            or observed.get('lease')!=str(lease) or observed.get('lease_identity')!=ident(lease)
            or [opened.st_dev,opened.st_ino]!=observed.get('lease_identity')):
        raise Refuse('supervisor custody changed')
    try:
        saved = json.loads(bounded_regular_file(work/'supervisor-observed.json', 16 * 1024)[0])
        start = json.loads(bounded_regular_file(work/'supervisor-start.json', 16 * 1024)[0])
    except (OSError, ValueError, RecursionError) as exc:
        raise Refuse('invalid supervisor record') from exc
    if saved!=observed or start!={k:v for k,v in observed.items() if k not in ('invocation','cgroup')}:
        raise Refuse('supervisor durable binding changed')
    unit=unit_for(work)
    if observed.get('unit')!=unit or observed.get('cgroup')!='/system.slice/'+unit:raise Refuse('supervisor namespace changed')
    before=properties(unit)
    expected={'LoadState':'loaded','ActiveState':'failed','SubState':'failed','InvocationID':observed['invocation'],
        'MainPID':'0','ControlPID':'0','Result':'exit-code','ExecMainStatus':str(code)}
    if any(before.get(k)!=v for k,v in expected.items()):raise Refuse('supervisor outcome unresolved')
    group=Path('/sys/fs/cgroup')/observed['cgroup'].lstrip('/')
    current_group=before['ControlGroup']
    if current_group not in ('',observed['cgroup']):raise Refuse('supervisor cgroup changed')
    try:
        group.lstat()
    except FileNotFoundError:
        if current_group:
            raise Refuse('reported supervisor cgroup is not visible') from None
    except OSError:
        raise Refuse('supervisor cgroup observation unavailable') from None
    else:
        if not current_group:
            raise Refuse('supervisor cgroup disappearance unresolved')
        try:
            events=dict(line.split() for line in (group/'cgroup.events').read_text().splitlines())
        except (ValueError,OSError):
            raise Refuse('supervisor cgroup observation unavailable') from None
        if events.get('populated')!='0':raise Refuse('supervisor descendants remain')
    if properties(unit)!=before or ident(lease)!=observed['lease_identity'] or ident(work)!=observed['work_identity']:
        raise Refuse('supervisor changed during qualification')
    return dict(observed,exit_code=code,state='known_failed_unit')


def revalidate_qualified_failure(work, lease, consumer, proof, code):
    """Offline recovery may not substitute a stale or collected unit for the exact failed invocation."""
    if (not isinstance(proof, dict) or proof.get('state') != 'known_failed_unit'
            or type(code) is not int or code <= 0 or proof.get('exit_code') != code):
        raise Refuse('retained supervised failure is not qualified')
    observed = {key: value for key, value in proof.items() if key not in ('state', 'exit_code')}
    try:
        current = qualify_failure(work, lease, consumer, observed, code)
    except (OSError, ValueError, subprocess.SubprocessError) as exc:
        raise Refuse('exact supervised failure no longer observable') from exc
    if current != proof:
        raise Refuse('qualified supervised failure changed')
