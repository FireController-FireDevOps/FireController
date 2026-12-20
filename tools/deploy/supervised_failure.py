"""Observe a fresh producer-owned service; no unit or artifact cleanup."""
from contextlib import ExitStack, contextmanager, nullcontext
from dataclasses import dataclass
import ctypes
import hashlib
import json
import os
from pathlib import Path
import re
import select
import signal
import time
import subprocess
import tempfile
import threading
from typing import Optional
from artifact_retention import Refuse, bounded_json, bounded_regular_file
from rehearsal_operation import new_json, supervised_command, unique_report_fields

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
    if len(body) > limit:
        raise Refuse("normal supervised exit unproven")
    fields = {}
    labels = (b"Finished with result:", b"Main processes terminated with:")
    for line in body.splitlines():
        line = line.lstrip(b" \t")
        for label in labels:
            if line.startswith(label):
                if label in fields:
                    raise Refuse("normal supervised exit unproven")
                fields[label] = line[len(label):].lstrip(b" \t")
                break
    if (fields.get(labels[0]) != b"success" or fields.get(labels[1]) not in (
            b"code=exited/status=0", b"code=exited, status=0/SUCCESS")):
        raise Refuse("normal supervised exit unproven")



def checked_scoped_report_supervisor_witness(work, invocation, launch_sha256,
                                             manager, cgroup, live_group_identity,
                                             empty_group_identity, populated, receipt):
    """Check original private launcher receipt plus positive held-cgroup proof.

    The existing brokered systemd-run --wait holds its reference through
    terminal state and reports the original invocation and native wait status.
    An original-owner observer must supply the live and subsequent cgroup
    descriptor evidence. No post-exit unit lookup or missing path is proof.
    """
    def exact_group(value):
        return (type(value) in (tuple, list) and len(value) == 2
                and all(type(n) is int and 0 < n <= 2**64 - 1 for n in value))

    expected_unit = unit_for(work)
    expected_group = "/system.slice/" + expected_unit
    if (type(invocation) is not str or re.fullmatch(r"[0-9a-f]{32}", invocation) is None
            or invocation == "0" * 32 or type(launch_sha256) is not str
            or re.fullmatch(r"[0-9a-f]{64}", launch_sha256) is None
            or type(manager) is not str or re.fullmatch(r":[0-9]{1,10}\.[0-9]{1,20}", manager) is None
            or cgroup != expected_group or not exact_group(live_group_identity)
            or not exact_group(empty_group_identity)
            or tuple(live_group_identity) != tuple(empty_group_identity)
            or type(populated) is not int or populated != 0 or type(receipt) is not bytes):
        raise Refuse("original supervised report witness unresolved")
    require_normal_exit(receipt, 16384)
    start = ("Running as unit: " + expected_unit + "; invocation ID: " + invocation).encode("ascii")
    if [line for line in receipt.splitlines() if line.startswith(b"Running as unit: ")] != [start]:
        raise Refuse("original supervised report launcher identity unproven")
    return {"version": 1, "unit": expected_unit, "invocation": invocation,
            "launch_sha256": launch_sha256, "manager": manager,
            "cgroup": expected_group, "cgroup_identity": list(live_group_identity),
            "outcome": "normal_exit_and_empty_original_cgroup"}


@contextmanager
def observe_manager():
    # Read the broker owner only; the native launcher owns the unit reference.
    sd = ctypes.CDLL("libsystemd.so.0")
    ptr = ctypes.c_void_p
    sd.sd_bus_open_system.argtypes = [ctypes.POINTER(ptr)]
    sd.sd_bus_unref.argtypes = [ptr]
    sd.sd_bus_unref.restype = ptr
    sd.sd_bus_message_unref.argtypes = [ptr]
    sd.sd_bus_message_unref.restype = ptr
    sd.sd_bus_set_method_call_timeout.argtypes = [ptr, ctypes.c_uint64]
    sd.sd_bus_call_method.argtypes = [ptr, ctypes.c_char_p, ctypes.c_char_p, ctypes.c_char_p,
                                     ctypes.c_char_p, ptr, ctypes.POINTER(ptr), ctypes.c_char_p]
    sd.sd_bus_message_read.argtypes = [ptr, ctypes.c_char_p]
    bus = ptr()

    def check(rc):
        if rc < 0:
            raise OSError(-rc, "supervisor manager read refused")

    def call(destination, path, interface, method, value, read=False):
        reply = ptr()
        try:
            check(sd.sd_bus_call_method(bus, destination, path, interface, method, None,
                                        ctypes.byref(reply), b"s", ctypes.c_char_p(value)))
            if read:
                out = ctypes.c_char_p()
                check(sd.sd_bus_message_read(reply, b"s", ctypes.byref(out)))
                return out.value.decode("ascii")
        finally:
            sd.sd_bus_message_unref(reply)

    def manager():
        dbus = b"org.freedesktop.DBus"
        return call(dbus, b"/org/freedesktop/DBus", dbus, b"GetNameOwner", b"org.freedesktop.systemd1", read=True)

    try:
        check(sd.sd_bus_open_system(ctypes.byref(bus)))
        check(sd.sd_bus_set_method_call_timeout(bus, 2_000_000))
        owner = manager()
        yield owner, manager
    finally:
        sd.sd_bus_unref(bus)


@contextmanager
def observe_optional_manager():
    with ExitStack() as stack:
        try:
            observation = stack.enter_context(observe_manager())
        except OSError:
            # Only original, normal live completion remains possible.
            observation = (None, None)
        yield observation


def pinned_populated(fd):
    fields = dict(line.split() for line in os.pread(fd, 1024, 0).splitlines())
    if fields.get(b"populated") not in (b"0", b"1"):
        raise RuntimeError("original cgroup occupancy unavailable")
    return int(fields[b"populated"])


def scoped_report_command(work, lease, lease_stat):
    from rehearsal_launch_contract import supervised
    return supervised(supervised_command(work, lease, lease_stat), runner_uid=os.geteuid())


def scoped_report_command_sha256(command):
    return hashlib.sha256(json.dumps(command, separators=(",", ":")).encode()).hexdigest()


_OBSERVED_SCOPED_LAUNCH = "failure-observed-scoped"


@dataclass(frozen=True)
class ObservedScopedExit:
    """Private launch result; one outcome cannot authorize both pathways."""
    code: int
    failure_binding: Optional[dict] = None
    success_witness: Optional[dict] = None

    def __post_init__(self):
        if (type(self.code) is not int
                or (self.failure_binding is not None
                    and (self.code <= 0 or type(self.failure_binding) is not dict))
                or (self.success_witness is not None
                    and (self.code != 0 or type(self.success_witness) is not dict))):
            raise Refuse("contradictory scoped supervisor observation")


def observed_scoped_start_digest(work, lease, lease_stat):
    """Bind the exact failure-observing launch without deriving terminal state."""
    work, lease = Path(work), Path(lease)
    lease_identity = [lease_stat.st_dev, lease_stat.st_ino]
    if (ident(lease) != lease_identity
            or os.path.lexists(work / "supervisor-observed.json")):
        raise Refuse("conflicting original scoped supervisor start")
    expected_command = observed_command(work, lease, lease_stat, scoped_uid=os.geteuid())
    launch_sha = scoped_report_command_sha256(expected_command)
    expected = {
        "version": 1, "unit": unit_for(work), "work": str(work),
        "work_identity": ident(work), "lease": str(lease),
        "lease_identity": lease_identity, "command_sha256": launch_sha,
    }

    def unique_fields(pairs):
        fields = dict(pairs)
        if len(fields) != len(pairs):
            raise Refuse("duplicate original scoped supervisor start field")
        return fields

    try:
        body, info = bounded_regular_file(work / "supervisor-start.json", 16 * 1024,
                                          private_mask=0o077)
        actual = json.loads(body, object_pairs_hook=unique_fields)
    except (OSError, ValueError, RecursionError) as exc:
        raise Refuse("original scoped supervisor start unavailable") from exc
    if (info.st_nlink != 1 or type(actual) is not dict or type(actual.get("version")) is not int
            or any(type(identity) is not list
                   or any(type(part) is not int for part in identity)
                   for identity in (actual.get("work_identity"), actual.get("lease_identity")))
            or actual != expected):
        raise Refuse("original scoped supervisor start changed")
    return launch_sha, hashlib.sha256(body).hexdigest()


def checked_observed_scoped_report_witness(work, lease, lease_stat, launch_sha256,
                                            invocation, manager, cgroup, live_identity,
                                            empty_identity, populated, receipt):
    """Seal only original-launch evidence observed by the owning process."""
    expected_launch, start_digest = observed_scoped_start_digest(work, lease, lease_stat)
    if launch_sha256 != expected_launch:
        raise Refuse("original observed scoped supervisor command changed")
    witness = checked_scoped_report_supervisor_witness(
        work, invocation, launch_sha256, manager, cgroup, live_identity,
        empty_identity, populated, receipt)
    return dict(witness, version=2, launch_variant=_OBSERVED_SCOPED_LAUNCH,
                start_sha256=start_digest)


def checked_retained_scoped_supervisor_witness(work, lease, lease_stat, witness):
    fields = {"version", "unit", "invocation", "launch_sha256", "manager",
              "cgroup", "cgroup_identity", "outcome"}
    unit = unit_for(work)
    if type(witness) is not dict or type(witness.get("version")) is not int:
        raise Refuse("original scoped supervisor report witness changed or unavailable")
    if witness["version"] == 1:
        if (os.path.lexists(Path(work) / "supervisor-start.json")
                or os.path.lexists(Path(work) / "supervisor-observed.json")):
            raise Refuse("ordinary scoped witness cannot qualify an observed launch")
        expected_launch = scoped_report_command_sha256(scoped_report_command(work, lease, lease_stat))
    elif witness["version"] == 2:
        fields |= {"launch_variant", "start_sha256"}
        expected_launch, start_digest = observed_scoped_start_digest(work, lease, lease_stat)
        if (witness.get("launch_variant") != _OBSERVED_SCOPED_LAUNCH
                or witness.get("start_sha256") != start_digest):
            raise Refuse("original observed scoped supervisor start digest changed")
    else:
        raise Refuse("unknown original scoped supervisor witness version")
    if (set(witness) != fields
            or witness["unit"] != unit or witness["cgroup"] != "/system.slice/" + unit
            or witness["outcome"] != "normal_exit_and_empty_original_cgroup"
            or type(witness["invocation"]) is not str
            or re.fullmatch(r"[0-9a-f]{32}", witness["invocation"]) is None
            or witness["invocation"] == "0" * 32
            or type(witness["manager"]) is not str
            or re.fullmatch(r":[0-9]{1,10}\.[0-9]{1,20}", witness["manager"]) is None
            or type(witness["cgroup_identity"]) is not list or len(witness["cgroup_identity"]) != 2
            or any(type(n) is not int or not 0 < n <= 2**64 - 1 for n in witness["cgroup_identity"])
            or witness["launch_sha256"] != expected_launch):
        raise Refuse("original scoped supervisor report witness changed or unavailable")


@contextmanager
def pin_scoped_report_cgroup(group):
    groupfd = os.open("/sys/fs/cgroup" + group, os.O_RDONLY | os.O_DIRECTORY | os.O_NOFOLLOW)
    try:
        events = os.open("cgroup.events", os.O_RDONLY | os.O_NOFOLLOW, dir_fd=groupfd)
        try:
            info = os.fstat(groupfd)
            yield groupfd, events, [info.st_dev, info.st_ino]
        finally:
            os.close(events)
    finally:
        os.close(groupfd)


@contextmanager
def _defer_supervisor_client_interrupt():
    """Defer an interrupt until the caller owns or has settled its client."""
    pending = None

    def defer_interrupt(signum, frame):
        nonlocal pending
        pending = signum, frame

    original = signal.getsignal(signal.SIGINT) if threading.current_thread() is threading.main_thread() else None
    try:
        if callable(original):
            signal.signal(signal.SIGINT, defer_interrupt)
        yield
    finally:
        if callable(original):
            signal.signal(signal.SIGINT, original)
    if pending is not None:
        original(*pending)


def _stop_scoped_report_client(process):
    # Process is the waiting client we started, not the service it observes.
    with _defer_supervisor_client_interrupt():
        if process.poll() is None:
            process.terminate()
            try:
                process.wait(timeout=5)
            except subprocess.TimeoutExpired:
                process.kill()
                process.wait(timeout=5)


@contextmanager
def _owned_supervisor_client(command, receipt):
    # Replay a launch interruption only within the scope that owns the handle.
    process = None
    try:
        with _defer_supervisor_client_interrupt():
            process = subprocess.Popen(command, stdout=subprocess.DEVNULL, stderr=receipt,
                env=dict(os.environ, LC_ALL="C", LANG="C", SYSTEMD_COLORS="off", SYSTEMD_LOG_COLOR="0",
                         SYSTEMD_LOG_TARGET="console", SYSTEMD_LOG_LEVEL="info",
                         SYSTEMD_LOG_LOCATION="0", SYSTEMD_LOG_TIME="0", SYSTEMD_LOG_TID="0"))
        yield process
    except BaseException:
        if process is not None:
            _stop_scoped_report_client(process)
        raise


def _reap_scoped_report_client(process, deadline):
    remaining = deadline - time.monotonic()
    if remaining <= 0:
        raise Refuse("supervisor client deadline; service unresolved")
    try:
        code = process.wait(timeout=remaining)
    except subprocess.TimeoutExpired:
        raise Refuse("supervisor client deadline; service unresolved") from None
    if time.monotonic() >= deadline:
        raise Refuse("supervisor client deadline; service unresolved")
    return code


def wait_scoped_cgroup_empty(process, groupfd, events, identity, invocation, deadline):
    poller = select.poll()
    poller.register(events, select.POLLPRI | select.POLLERR | select.POLLHUP)
    while time.monotonic() < deadline:
        try:
            populated = pinned_populated(events)
        except (OSError, RuntimeError, ValueError):
            # A lost or unreadable pinned observation is never proof of emptiness.
            return None
        if populated == 0:
            pinned = os.fstat(groupfd)
            return invocation, identity, [pinned.st_dev, pinned.st_ino], populated
        if process.poll() is not None:
            # Client exit is not proof of emptiness. The original pinned
            # descriptor may still supply one final sample before the deadline.
            if time.monotonic() < deadline:
                try:
                    if pinned_populated(events) == 0:
                        pinned = os.fstat(groupfd)
                        return invocation, identity, [pinned.st_dev, pinned.st_ino], 0
                except (OSError, RuntimeError, ValueError):
                    pass
            return None
        poller.poll(25)
    return None


def observe_original_scoped_group(process, unit, group, owner, current_manager, deadline):
    """Only an original live group held through its empty observation qualifies."""
    pin_deadline = min(deadline, time.monotonic() + 10)
    while owner is not None and process.poll() is None and time.monotonic() < pin_deadline:
        live = properties(unit)
        invocation = live["InvocationID"]
        if live["ActiveState"] == "active" and live["ControlGroup"] == group and invocation and invocation != "0" * 32:
            with pin_scoped_report_cgroup(group) as (groupfd, events, identity):
                if pinned_populated(events) != 1 or properties(unit) != live or current_manager() != owner:
                    raise Refuse("original scoped supervisor changed before cgroup pin")
                return wait_scoped_cgroup_empty(process, groupfd, events, identity, invocation, deadline)
        time.sleep(.025)
    return None


def scoped_report_launcher_invocation(unit, receipt):
    """An older name-only launcher can confirm live success, not recovery."""
    prefix = b"Running as unit: "
    starts = [line for line in receipt.splitlines() if line.startswith(prefix)]
    exact = prefix + unit.encode("ascii")
    if starts == [exact]:
        return None
    invoked = exact + b"; invocation ID: "
    if len(starts) == 1 and starts[0].startswith(invoked):
        invocation = starts[0][len(invoked):]
        if re.fullmatch(rb"[0-9a-f]{32}", invocation) and invocation != b"0" * 32:
            return invocation.decode("ascii")
    raise Refuse("original supervised report launcher identity unproven")


def run_scoped_report(work, lease, lease_stat, command):
    """Observe the original scoped successful run; no references or unit writes."""
    if command != scoped_report_command(work, lease, lease_stat):
        raise Refuse("exact scoped supervisor command required")
    unit = unit_for(work)
    group = "/system.slice/" + unit
    if properties(unit)["LoadState"] != "not-found":
        raise Refuse("scoped supervisor unit already exists")
    deadline = time.monotonic() + 210
    with observe_optional_manager() as (owner, current_manager), tempfile.TemporaryFile(dir=work) as receipt:
        observation_error = None
        sample = None
        with _owned_supervisor_client(command, receipt) as process:
            try:
                # A fast or already-vanished process cannot qualify. The producer
                # does not infer an empty cgroup from a later missing name.
                sample = observe_original_scoped_group(process, unit, group, owner, current_manager, deadline)
            except (OSError, ValueError, RuntimeError, subprocess.SubprocessError) as exc:
                observation_error = exc
            code = _reap_scoped_report_client(process, deadline)
        if code != 0:
            return code, None
        receipt.seek(0)
        body = receipt.read(16385)
        require_normal_exit(body, 16384)
        receipt_invocation = scoped_report_launcher_invocation(unit, body)
        if receipt_invocation is None:
            # Ordinary v252 completion is supported, but cannot authorize recovery.
            return code, None
        if sample is not None and receipt_invocation != sample[0]:
            raise Refuse("original supervised report launcher identity unproven")
        supervisor_unchanged = False
        if observation_error is None and sample is not None:
            try:
                supervisor_unchanged = current_manager() == owner
            except OSError:
                pass
        if not supervisor_unchanged:
            # The existing checked launcher receipt can finish this live run.
            # It cannot authorize recovery after an interruption.
            return code, None
        invocation, live_identity, empty_identity, populated = sample
        proof = checked_scoped_report_supervisor_witness(
            work, invocation, scoped_report_command_sha256(command), owner,
            group, live_identity, empty_identity, populated, body)
        return code, proof


def run_observed(work, lease, lease_identity, command, *, timeout=210, scoped_uid=None):
    result = _run_observed(work, lease, lease_identity, command,
                           timeout=timeout, scoped_uid=scoped_uid)
    return result.code, result.failure_binding


def run_observed_scoped_report(work, lease, lease_stat, command):
    return _run_observed(work, lease, [lease_stat.st_dev, lease_stat.st_ino], command,
                         scoped_uid=os.geteuid(), success_scope=lease_stat)


def _run_observed(work, lease, lease_identity, command, *, timeout=210, scoped_uid=None, success_scope=None):
    """Caller owns freshly created private work and producer budget/source custody.

    Caller releases consumer lease for service handoff, then reacquires it before
    qualifying the returned binding. This function never declares safe disposal.
    """
    work=Path(work);unit=unit_for(work)
    if not work.is_absolute() or work.resolve()!=work or ident(lease)!=lease_identity:
        raise Refuse('supervisor operation identity')
    if success_scope is not None and (scoped_uid != os.geteuid()
            or [success_scope.st_dev, success_scope.st_ino] != lease_identity):
        raise Refuse("scoped supervisor success observation custody changed")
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
    manager = observe_optional_manager() if success_scope is not None else nullcontext((None, None))
    sample = None
    with manager as (owner, current_manager), tempfile.TemporaryFile(dir=work) as launcher_output:
        deadline = time.monotonic() + timeout if success_scope is not None else None
        with _owned_supervisor_client(command, launcher_output) as child:
            if owner is not None:
                try:
                    sample = observe_original_scoped_group(child, unit, cgroup, owner, current_manager, deadline)
                except (OSError, ValueError, RuntimeError, subprocess.SubprocessError):
                    # A missing success proof must not change the failure observer.
                    sample = None
            if deadline is not None:
                code = _reap_scoped_report_client(child, deadline)
            else:
                try:
                    code = child.wait(timeout=timeout)
                except subprocess.TimeoutExpired:
                    raise Refuse("supervisor client deadline; service unresolved") from None
        if code<0:
            return ObservedScopedExit(code)
        launcher_output.seek(0)
        receipt=launcher_output.read(limit+1)
        if code == 0:
            require_normal_exit(receipt, limit)
            if success_scope is not None:
                receipt_invocation = scoped_report_launcher_invocation(unit, receipt)
                if receipt_invocation is None:
                    # Name-only identifies this live exit, never a recovery witness.
                    return ObservedScopedExit(code)
                if sample is not None and receipt_invocation != sample[0]:
                    raise Refuse("original supervised report launcher identity unproven")
            if sample is None:
                return ObservedScopedExit(code)
            try:
                unchanged = current_manager() == owner
            except OSError:
                unchanged = False
            if not unchanged:
                return ObservedScopedExit(code)
            invocation, live_identity, empty_identity, populated = sample
            proof = checked_observed_scoped_report_witness(
                work, lease, success_scope, binding["command_sha256"], invocation,
                owner, cgroup, live_identity, empty_identity, populated, receipt)
            return ObservedScopedExit(code, success_witness=proof)
    receipts=[line for line in receipt.splitlines() if line.startswith(b'Running as unit: ')]
    if len(receipt)>limit or len(receipts)!=1:
        return ObservedScopedExit(code)
    line=receipts[0]
    invocation=line[len(prefix):] if line.startswith(prefix) else None
    if invocation is None or not re.fullmatch(rb'[0-9a-f]{32}',invocation) or invocation==b'0'*32:
        return ObservedScopedExit(code)
    # The launcher binds the exact invocation independently of its runtime
    # duration. qualify_failure still revalidates terminal state and cgroup
    # emptiness synchronously while holding the original consumer lease.
    observed=dict(binding,invocation=invocation.decode('ascii'),cgroup=cgroup)
    new_json(work/'supervisor-observed.json',observed)
    return ObservedScopedExit(code, failure_binding=observed)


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
    invocation = observed.get('invocation')
    if (type(invocation) is not str or re.fullmatch(r'[0-9a-f]{32}', invocation) is None
            or invocation == '0' * 32):
        raise Refuse('invalid supervisor invocation')
    opened=os.fstat(consumer.fileno())
    if (observed.get('work')!=str(work) or observed.get('work_identity')!=ident(work)
            or observed.get('lease')!=str(lease) or observed.get('lease_identity')!=ident(lease)
            or [opened.st_dev,opened.st_ino]!=observed.get('lease_identity')):
        raise Refuse('supervisor custody changed')
    try:
        saved = bounded_json(bounded_regular_file(work/'supervisor-observed.json', 16 * 1024)[0],
                             object_pairs_hook=unique_report_fields)
        start = bounded_json(bounded_regular_file(work/'supervisor-start.json', 16 * 1024)[0],
                             object_pairs_hook=unique_report_fields)
    except (OSError, ValueError, RecursionError) as exc:
        raise Refuse('invalid supervisor record') from exc
    if saved!=observed or start!={k:v for k,v in observed.items() if k not in ('invocation','cgroup')}:
        raise Refuse('supervisor durable binding changed')
    unit=unit_for(work)
    if observed.get('unit')!=unit or observed.get('cgroup')!='/system.slice/'+unit:raise Refuse('supervisor namespace changed')
    before=properties(unit)
    expected={'LoadState':'loaded','ActiveState':'failed','SubState':'failed','InvocationID':invocation,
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
