#!/usr/bin/env python3
"""Create a fresh, leased migration rehearsal and retain replay provenance.

This is not a collector: it never enrolls or adopts existing output.
Explicit disposable mode removes only this successful invocation's temporary DB.
The trusted foreground runner must preserve the lease in every descendant.
"""
import argparse
from contextlib import nullcontext, suppress
import fcntl
import hashlib
import json
import os
from pathlib import Path
import re
import signal
import stat
import subprocess
import tempfile
import threading
import time

import owned_group
from artifact_retention import Refuse, bounded_json, lease_environment, open_lease, require_entrypoint_report, validate_lease, write_report


MAX_REPORT = 1024 * 1024
DEFAULT_MAX_DATABASE_BYTES = 1024**3



def require_foreground_outcome(*, cancelled, left_members):
    # Neither outcome permits a successful receipt; preserve explicit cancellation.
    if cancelled:
        raise ForegroundCancelled("foreground rehearsal cancelled")
    if left_members:
        raise Refuse("rehearsal left descendants")


def directory_has_only(directory, filename=None):
    """Read only enough entries to prove emptiness or an exact singleton."""
    with os.scandir(directory) as entries:
        first = next(entries, None)
        if filename is None:
            return first is None
        return first is not None and first.name == filename and next(entries, None) is None


class KnownForegroundFailure(Refuse):
    """Invocation-local termination evidence, never historical cleanup authority."""
    def __init__(self, evidence):
        super().__init__("rehearsal failed")
        self.evidence = evidence



class KnownSupervisedFailure(Refuse):
    """Fresh qualified service failure; distinct from foreground authority."""
    def __init__(self, evidence):
        super().__init__("rehearsal failed")
        self.evidence = evidence


def file_identity(info):
    return (info.st_dev, info.st_ino, info.st_mode, info.st_uid, info.st_nlink,
            info.st_size, info.st_mtime_ns, info.st_ctime_ns)


def copy_verified_input(path, expected, output, limit):
    """Copy exactly the verified regular inode, never exceeding its bound."""
    try:
        fd = os.open(path, os.O_RDONLY | os.O_NOFOLLOW | os.O_NONBLOCK)
    except OSError as exc:
        raise Refuse("unable to open verified input safely for copy") from exc
    try:
        before = os.fstat(fd)
        if (not stat.S_ISREG(before.st_mode) or not 0 <= before.st_size <= limit
                or file_identity(before) != file_identity(expected)
                or file_identity(path.lstat()) != file_identity(before)):
            raise Refuse("verified input changed before copy")
        original = os.fdopen(fd, "rb")
    except BaseException:
        with suppress(OSError):
            os.close(fd)
        raise
    with original:
        remaining = before.st_size
        while remaining:
            chunk = original.read(min(65536, remaining))
            if not chunk:
                raise Refuse("verified input shortened during copy")
            written = output.write(chunk)
            if type(written) is not int or written != len(chunk):
                raise Refuse("verified input copy did not accept a full chunk")
            remaining -= written
        if (original.read(1) or file_identity(os.fstat(original.fileno())) != file_identity(before)
                or file_identity(path.lstat()) != file_identity(before)):
            raise Refuse("verified input changed during copy")


def verified_file(path, limit, owner_uid=None, *, durable=False, retain_bytes=False):
    """Hash, optionally capture/sync, and rebind one bounded opened file."""
    path = Path(path)
    if not path.is_absolute():
        raise Refuse("input must be canonical")
    try:
        resolved = path.resolve()
    except (OSError, RuntimeError) as exc:
        raise Refuse("unable to resolve rehearsal file canonically") from exc
    if resolved != path:
        raise Refuse("input must be canonical")
    try:
        fd = os.open(path, os.O_RDONLY | os.O_NOFOLLOW | os.O_NONBLOCK)
    except OSError as exc:
        raise Refuse("unable to open rehearsal file safely") from exc
    try:
        before = os.fstat(fd)
        if (not stat.S_ISREG(before.st_mode) or before.st_uid != (os.geteuid() if owner_uid is None else owner_uid)
                or before.st_mode & 0o022 or before.st_size > limit):
            raise Refuse("unsafe or oversized input")
        source = os.fdopen(fd, "rb")
    except BaseException:
        with suppress(OSError):
            os.close(fd)
        raise
    with source:
        checksum = hashlib.sha256()
        remaining = limit
        body = bytearray() if retain_bytes else None
        while chunk := source.read(min(65536, remaining + 1)):
            if len(chunk) > remaining:
                raise Refuse("unsafe or oversized input")
            remaining -= len(chunk)
            checksum.update(chunk)
            if body is not None:
                body.extend(chunk)
        if durable:
            os.fsync(source.fileno())
        after = os.fstat(source.fileno())
        if (limit - remaining != before.st_size or file_identity(before) != file_identity(after)
                or file_identity(after) != file_identity(path.lstat())):
            raise Refuse("rehearsal file changed during verification")
    return checksum.hexdigest(), after, bytes(body) if body is not None else None


def checked_digest(path, limit, owner_uid=None, *, durable=False):
    digest, info, _ = verified_file(path, limit, owner_uid, durable=durable)
    return digest, info


def durable_failure_digest(path, limit):
    """Make the exact failed database and its directory entry durable before evidence."""
    digest, info = checked_digest(path, limit, durable=True)
    sync_directory(path.parent)
    if file_identity(path.lstat()) != file_identity(info):
        raise Refuse("failed rehearsal database changed during sync")
    return digest, info


def require_no_source_sidecars(source, message):
    source = Path(source)
    for suffix in ('-wal', '-shm', '-journal'):
        try:
            source.with_name(source.name + suffix).lstat()
        except FileNotFoundError:
            continue
        except OSError as error:
            raise Refuse(message) from error
        raise Refuse(message)


def checked_file(path, expected, limit, owner_uid=None):
    actual, info = checked_digest(path, limit, owner_uid)
    if actual != expected:
        raise Refuse("input identity mismatch")
    return Path(path), info


def sync_directory(path):
    fd = os.open(path, os.O_RDONLY | os.O_DIRECTORY)
    try:
        os.fsync(fd)
    finally:
        os.close(fd)


def new_json(path, data):
    from artifact_retention import publish_new_json

    publish_new_json(path, data)


def unique_report_fields(pairs):
    fields = {}
    for name, value in pairs:
        if name in fields:
            raise Refuse("duplicate rehearsal report field")
        fields[name] = value
    return fields


def checked_report(path, revision):
    digest, _, body = verified_file(path, MAX_REPORT, durable=True, retain_bytes=True)
    try:
        report = bounded_json(body, object_pairs_hook=unique_report_fields)
    except Refuse:
        raise
    except ValueError as error:
        raise Refuse("invalid rehearsal report JSON") from error
    expected = {"state": "passed", "source_revision": revision,
                "harness": "candidate-specific-schema-init-v1",
                "existing_table_counts_unchanged": True,
                "existing_table_logical_digests_unchanged": True,
                "provider_workers_constructed": False}
    if not isinstance(report, dict) or set(report) != set(expected) | {"tables"}:
        raise Refuse("unexpected rehearsal report")
    for key, value in expected.items():
        if type(report[key]) is not type(value) or report[key] != value:
            raise Refuse("rehearsal proof refused")
    tables = report["tables"]
    if not isinstance(tables, dict) or not tables or len(tables) > 4096:
        raise Refuse("bounded nonempty table proof required")
    for name, proof in tables.items():
        if (not isinstance(name, str) or not name or len(name) > 1024
                or not isinstance(proof, dict) or set(proof) != {"rows", "sha256"}
                or type(proof["rows"]) is not int or proof["rows"] < 0
                or not isinstance(proof["sha256"], str)
                or not re.fullmatch(r"[0-9a-f]{64}", proof["sha256"])):
            raise Refuse("invalid table proof")
    semantic = hashlib.sha256(json.dumps(tables, sort_keys=True, separators=(",", ":")).encode()).hexdigest()
    return digest, semantic


def validate_supervised_paths(work, lease):
    for path in (work, lease):
        if not re.fullmatch(r"/[A-Za-z0-9_./-]+", str(path)):
            raise Refuse("supervised paths require literal systemd-safe characters")


def supervised_command(work, lease, lock_stat, *, observe_failure=False):
    # Exact existing deployment isolation; no host-root fallback and no timer.
    validate_supervised_paths(work, lease)
    unit = "fc-rehearsal-" + hashlib.sha256(str(work).encode()).hexdigest()[:24]
    flags = [] if observe_failure else ["--property=StandardInput=null",
                                       "--property=StandardOutput=null",
                                       "--property=StandardError=null"]
    return ["/usr/bin/systemd-run", "--unit=" + unit, "--wait", "--collect",
            *flags, "--property=Type=exec", "--property=RootDirectory=" + str(work),
            "--property=WorkingDirectory=/", "--property=CPUQuota=100%",
            "--property=MemoryMax=512M", "--property=MemorySwapMax=0",
            "--property=RuntimeMaxSec=180", "--property=TimeoutStopSec=5",
            "--property=KillMode=control-group", "--property=PrivateNetwork=yes",
            "--property=PrivateDevices=yes", "--property=MountAPIVFS=yes",
            "--property=NoNewPrivileges=yes", "--property=BindPaths=" + str(lease) + ":/artifact.lease",
            "/migration-runner", "--data-dir", "/data", "--report", "/rehearsal.json",
            "--lease-file", "/artifact.lease", "--lease-device", str(lock_stat.st_dev),
            "--lease-inode", str(lock_stat.st_ino)]


def run_supervised(work, command):
    # Without --pipe (and with explicit null unit streams), the trusted
    # launcher's own terminal summary cannot be supplied by the runner.
    limit = 16384
    with tempfile.TemporaryFile(dir=work) as receipt:
        result = subprocess.run(command, stdout=subprocess.DEVNULL, stderr=receipt,
                                timeout=210, env=dict(os.environ, LC_ALL='C', LANG='C',
                                    SYSTEMD_COLORS='off', SYSTEMD_LOG_COLOR='0', SYSTEMD_LOG_TARGET='console',
                                    SYSTEMD_LOG_LEVEL='info', SYSTEMD_LOG_LOCATION='0',
                                    SYSTEMD_LOG_TIME='0', SYSTEMD_LOG_TID='0'))
        if result.returncode != 0:
            return result.returncode
        receipt.seek(0)
        body = receipt.read(limit + 1)
    from supervised_failure import require_normal_exit

    require_normal_exit(body, limit)
    return 0


def require_current_lease(lease, lock_stat, mode):
    try:
        current = Path(lease).lstat()
    except OSError:
        raise Refuse(mode + " lease identity changed") from None
    if (current.st_dev, current.st_ino) != (lock_stat.st_dev, lock_stat.st_ino):
        raise Refuse(mode + " lease identity changed")


class ForegroundCancelled(Refuse):
    pass


class ForegroundDescendants(Refuse):
    """The settled foreground group had outlived its leader."""


def finish_foreground_wait(cancelled, descendant_refusal):
    """Report a recorded cancellation before a settled-descendant refusal."""
    if cancelled:
        if descendant_refusal is not None:
            raise ForegroundCancelled("foreground rehearsal cancelled") from descendant_refusal
        raise ForegroundCancelled("foreground rehearsal cancelled")
    if descendant_refusal is not None:
        raise descendant_refusal


def wait_foreground(process, timeout, cancelled=lambda: False, *, settle_observer=None):
    """Wait for the owned foreground group; a refusal can leave cleanup unconfirmed."""
    try:
        observer = {} if settle_observer is None else {"settle_observer": settle_observer}
        code, process.left_members = owned_group.wait(process, timeout, cancelled, **observer)
    except owned_group.Cancelled:
        raise ForegroundCancelled("foreground rehearsal cancelled") from None
    except subprocess.TimeoutExpired:
        raise Refuse("rehearsal deadline exceeded") from None
    except owned_group.Unsettled as error:
        raise Refuse("foreground rehearsal owner reap unconfirmed") from error
    return code


def require_foreground_group_gone(process):
    # owned_group stops the group before it reaps the leader, so a reaped
    # leader means the group is gone; members that outlived it still refuse.
    if process.returncode is None:
        raise Refuse("foreground rehearsal owner reap unconfirmed")
    if getattr(process, "left_members", False):
        raise ForegroundDescendants("rehearsal left descendants")


def notify_failed_foreground_reap(process, notify):
    # This exact session leader is the freshly launched Popen. Its owner wait
    # records returncode only after collecting terminal status.
    if notify is None or process.returncode is None:
        return
    try:
        require_foreground_group_gone(process)
        notify(process)
    except Exception:
        # Keep ballast on uncertain custody and do not replace the wait error.
        return


def wait_and_notify_foreground(process, timeout, cancelled, notify):
    """Settle the foreground owner and notify custody under deferred handlers."""
    try:
        code = wait_foreground(process, timeout, cancelled)
        if cancelled():
            raise ForegroundCancelled("foreground rehearsal cancelled")
    except BaseException:
        notify_failed_foreground_reap(process, notify)
        raise
    require_foreground_group_gone(process)
    if notify is not None:
        notify(process)
    return code


def read_reaped_scoped_failure_provenance(evidence, read, *args):
    """Report the reaped exit even if its separate recovery proof is unavailable."""
    try:
        return read(*args)
    except Refuse as error:
        # Keep the custody refusal terminal; the exit is diagnostic only.
        reaped = KnownForegroundFailure(evidence)
        reaped.__cause__ = error.__cause__
        raise error from reaped
    except OSError as error:
        reaped = KnownForegroundFailure(evidence)
        reaped.__cause__ = error
        raise Refuse("scoped failure recovery provenance unavailable") from reaped


def publish_reaped_scoped_failure(storage, work, launcher_sha, evidence, recovery, *, require_current=None):
    try:
        storage.publish_scoped_launch_failure(
            work, launcher_sha, evidence, recovery=recovery, require_current=require_current)
    except Refuse as exc:
        # Preserve refusal as the outcome (especially nonempty output), while
        # retaining independently established, invocation-local reaping facts.
        reaped = KnownForegroundFailure(evidence)
        reaped.__cause__ = exc.__cause__
        raise exc from reaped


def require_scoped_failure_database(copied, output_stat):
    if file_identity(copied.lstat()) != file_identity(output_stat):
        raise Refuse("scoped failure database identity changed")


def require_scoped_retained_database(data, copied, data_stat, output_stat):
    if data.is_mount() or file_identity(data.lstat()) != file_identity(data_stat):
        raise Refuse("scoped report data directory changed")
    with os.scandir(data) as entries:
        first = next(entries, None)
        if first is None or first.name != copied.name or next(entries, None) is not None:
            raise Refuse("scoped report database inventory changed")
    if file_identity(copied.lstat()) != file_identity(output_stat):
        raise Refuse("scoped report database identity changed")


def _finish_scoped_report_owned(storage, pending, pending_stat, require_current, *,
                                equivalent, prepare_disposition):
    require_current()
    if equivalent and prepare_disposition is not None:
        if file_identity(pending.lstat()) != file_identity(pending_stat):
            raise Refuse("scoped report intent changed")
        prepare_disposition()
        require_current()
    storage.finish_report_handoff(pending, pending_stat)


def execute(root, lease, source, source_sha256, runner, runner_sha256, revision,
            operation, *, timeout=180, max_database_bytes=DEFAULT_MAX_DATABASE_BYTES, reserve_bytes=1024**3, supervised=False, discard_passed_output=False, source_owner_uid=None, observe_supervised_failure=False, storage_policy=None, _consumer=None, _bounded_report_custody=None, _foreground_group_reaped=None, _before_scoped_disposition=None):
    if type(observe_supervised_failure) is not bool or (observe_supervised_failure and not supervised):
        raise Refuse("explicit supervised observation mode required")
    if type(discard_passed_output) is not bool:
        raise Refuse("explicit disposable-output mode required")
    if type(supervised) is not bool:
        raise Refuse("explicit supervisor mode required")
    if supervised and timeout != 180:
        raise Refuse("supervised deadline is fixed")
    if not re.fullmatch(r"[0-9a-f]{40}", revision):
        raise Refuse("exact revision required")
    if not re.fullmatch(r"[a-zA-Z0-9_-]{1,80}", operation):
        raise Refuse("new operation identity required")
    if any(not isinstance(v, str) or not re.fullmatch(r"[0-9a-f]{64}", v)
           for v in (source_sha256, runner_sha256)):
        raise Refuse("exact input hashes required")
    if (type(timeout) not in (int, float) or not 0 < timeout <= 600
            or type(max_database_bytes) is not int or not 0 < max_database_bytes <= 8 * 1024**3
            or type(reserve_bytes) is not int or reserve_bytes < 0):
        raise Refuse("bounded operation budgets required")
    root = Path(root)
    if not root.is_absolute() or root.resolve() != root:
        raise Refuse("canonical operation root required")
    st = root.stat()
    if not stat.S_ISDIR(st.st_mode) or st.st_uid != os.geteuid() or st.st_mode & 0o077:
        raise Refuse("private operator root required")
    # The bounded producer can lend its held descriptor without releasing it
    # between terminal evidence and duplicate disposition.
    lease_path = Path(lease)
    if not lease_path.is_absolute() or lease_path.resolve() != lease_path:
        raise Refuse("lease must have a canonical absolute path")
    scope = storage_policy is not None
    storage_context = nullcontext(None)
    if scope:
        import rehearsal_launch_contract as scoped_launcher
        import rehearsal_storage_contract as scoped_storage
        scoped_storage.validate_policy(storage_policy, runner_sha256)
        storage_context = scoped_storage.admit(storage_policy, runner_sha256, root)
    with storage_context as storage, (
        open_lease(lease_path, readonly=scope) if _consumer is None else nullcontext(_consumer)
    ) as lock:
        validate_lease(lock)
        if scope and not supervised:
            scoped_launcher.check_foreground_lease_fd(lock.fileno())
        if scope and fcntl.fcntl(lock.fileno(), fcntl.F_GETFL) & os.O_ACCMODE != os.O_RDONLY:
            raise Refuse("scoped rehearsal requires read-only consumer lease")
        require_current_lease(lease_path, os.fstat(lock.fileno()), "consumer")
        fcntl.flock(lock, fcntl.LOCK_EX | fcntl.LOCK_NB)
        source, source_stat = checked_file(source, source_sha256, max_database_bytes, source_owner_uid)
        runner, runner_stat = checked_file(runner, runner_sha256, 128 * 1024**2)
        if not os.access(runner, os.X_OK):
            raise Refuse("runner is not executable")
        # Inputs and lease are installation-owned outside disposable work roots.
        for path in (source, runner, Path(lease)):
            if path == root or root in path.parents:
                raise Refuse("protected input overlaps operation root")
        if (source_stat.st_dev, source_stat.st_ino) == (runner_stat.st_dev, runner_stat.st_ino):
            raise Refuse("protected inputs alias")
        require_no_source_sidecars(source, "standalone snapshot required")
        fs = os.fstatvfs(storage[0]) if scope else os.statvfs(root)
        launcher_size = storage[2].st_size if scope else 0
        if scope:
            protected = os.statvfs(storage_policy["protected_root"])
            if protected.f_bavail * protected.f_frsize < reserve_bytes:
                raise Refuse("insufficient protected host reserve")
        if fs.f_bavail * fs.f_frsize < ((0 if scope else reserve_bytes) +
                                      max_database_bytes + MAX_REPORT + runner_stat.st_size + launcher_size):
            raise Refuse("insufficient rehearsal headroom")
        work = root / operation
        lock_stat = os.fstat(lock.fileno())
        observe_scoped_report = bool(supervised and scope and _bounded_report_custody is not None and not observe_supervised_failure)
        report_supervisor_witness = None
        if supervised:
            if observe_supervised_failure:
                import supervised_failure as supervisor
                command = supervisor.observed_command(work, Path(lease), lock_stat, **(
                    {"scoped_uid": os.geteuid()} if scope else {}))
                supervisor.require_invocation_launcher(command[0])
            else:
                command = supervised_command(work, Path(lease), lock_stat)
                if scope:
                    command = scoped_launcher.supervised(command, runner_uid=os.geteuid())
                if observe_scoped_report:
                    import supervised_failure as supervisor
                    supervisor.require_invocation_launcher(command[0])
        if scope:
            scoped_storage.require_pinned_root(root, storage[0])
        if not supervised:
            try:
                owned_group.require_waitable_child()
            except owned_group.Unsettled as error:
                raise Refuse(str(error)) from error
        work.mkdir(mode=0o700)  # Existing, failed and crashed operations are never adopted.
        sync_directory(root)
        identity = {"version": 1, "kind": "replayable-rehearsal-not-enrolled",
                    "source_path": str(source), "source_sha256": source_sha256,
                    "runner_path": str(runner), "runner_sha256": runner_sha256,
                    "source_revision": revision, "operation": operation,
                    "root": str(root), "lease_identity": [lock_stat.st_dev, lock_stat.st_ino]}
        new_json(work / "started.json", identity)
        data = work / "data"
        data.mkdir(mode=0o700)
        copied = data / "firecontroller.sqlite"
        fd = os.open(copied, os.O_WRONLY | os.O_CREAT | os.O_EXCL | os.O_NOFOLLOW, 0o600)
        with os.fdopen(fd, "wb") as output:
            copy_verified_input(source, source_stat, output, max_database_bytes)
            output.flush()
            os.fsync(output.fileno())
        checked_file(copied, source_sha256, max_database_bytes)
        report = work / "rehearsal.json"
        staged_runner = work / "migration-runner"
        with staged_runner.open("xb") as output:
            copy_verified_input(runner, runner_stat, output, 128 * 1024**2)
            output.flush()
            os.fsync(output.fileno())
        staged_runner.chmod(0o500)
        checked_file(staged_runner, runner_sha256, 128 * 1024**2)
        if scope:
            (work / "tmp").mkdir(mode=0o700)
            (work / "output").mkdir(mode=0o700)
            wrapper = work / "write-scope"
            with wrapper.open("xb") as output:
                copy_verified_input(storage[1], storage[2], output, 32 * 1024**2)
                output.flush()
                os.fsync(output.fileno())
            wrapper.chmod(0o500)
            checked_file(wrapper, storage_policy["launcher_sha256"], 32 * 1024**2)
            scoped_storage.require_pinned_root(root, storage[0])
        if supervised:
            # Staging and finalization hold the host lease. The actual static runner
            # acquires the same bind-mounted inode inside the service's RootDirectory.
            # There is no terminal receipt (and no enrollment) across either handoff.
            if not scope:
                (work / "tmp").mkdir(mode=0o700)
            observed_supervisor = None
            fcntl.flock(lock, fcntl.LOCK_UN)
            try:
                if observe_supervised_failure:
                    if scope and _bounded_report_custody is not None:
                        outcome = supervisor.run_observed_scoped_report(work, Path(lease), lock_stat, command)
                        code, observed_supervisor = outcome.code, outcome.failure_binding
                        report_supervisor_witness = outcome.success_witness
                    else:
                        code, observed_supervisor = supervisor.run_observed(
                            work, Path(lease), [lock_stat.st_dev, lock_stat.st_ino], command, **(
                                {"scoped_uid": os.geteuid()} if scope else {}))
                elif observe_scoped_report:
                    code, report_supervisor_witness = supervisor.run_scoped_report(work, Path(lease), lock_stat, command)
                else:
                    code = run_supervised(work, command)
            except subprocess.TimeoutExpired:
                # Do not rerun or assume client death stopped the external service.
                # The unit's deadline and KillMode remain systemd's responsibility.
                raise Refuse("supervisor outcome unresolved") from None
            try:
                fcntl.flock(lock, fcntl.LOCK_EX | fcntl.LOCK_NB)
            except BlockingIOError:
                raise Refuse("supervisor outcome unresolved") from None
            require_current_lease(lease, lock_stat, "supervised")
            checked_file(staged_runner, runner_sha256, 128 * 1024**2)
        else:
            cancelled = False

            def terminate(_signum, _frame):
                # Record intent without unwinding Popen before it returns the child.
                nonlocal cancelled
                cancelled = True

            main_thread = threading.current_thread() is threading.main_thread()
            previous = {}
            descendant_refusal = None
            try:
                if main_thread:
                    for signum in (signal.SIGTERM, signal.SIGINT):
                        previous[signum] = signal.signal(signum, terminate)
                if cancelled:
                    raise ForegroundCancelled("foreground rehearsal cancelled")
                command = (scoped_launcher.foreground(work, lease_fd=lock.fileno()) if scope else
                           [str(staged_runner), "--data-dir", str(data), "--report", str(report)])
                try:
                    owned_group.require_waitable_child()
                except owned_group.Unsettled as error:
                    raise Refuse(str(error)) from error
                process = subprocess.Popen(command,
                                           cwd=work, start_new_session=True, pass_fds=(lock.fileno(),),
                                           env=dict(os.environ, **lease_environment(lock, exclusive=True)),
                                           stdin=subprocess.DEVNULL if scope else None,
                                           stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL)
                try:
                    code = wait_and_notify_foreground(process, timeout, lambda: cancelled, _foreground_group_reaped)
                except ForegroundDescendants as refusal:
                    # Keep the refusal pending until deferred handlers are restored.
                    descendant_refusal = refusal
            finally:
                for signum, handler in reversed(tuple(previous.items())):
                    signal.signal(signum, handler)
            finish_foreground_wait(cancelled, descendant_refusal)
            try:
                staged_runner.unlink()
            except OSError as error:
                if code != 0:
                    diagnostic = f"Settled foreground runner exit code: {code}"
                    if hasattr(error, "add_note"):
                        error.add_note(diagnostic)
                    else:
                        raise error from RuntimeError(diagnostic)
                raise
        if code != 0:
            # A systemd client exit does not prove the external unit is gone.
            # Only a reaped foreground child with no remaining process group
            # qualifies. Timeouts and uncertain descendants remain unclassified.
            if not supervised:
                require_current_lease(lease, lock_stat, "foreground")
                checked_file(source, source_sha256, max_database_bytes, source_owner_uid)
                checked_file(runner, runner_sha256, 128 * 1024**2)
                output_sha, output_stat = durable_failure_digest(copied, max_database_bytes)
                work_stat = work.lstat()
                evidence = dict(identity, state="failed_foreground_reaped",
                    exit_code=code, finished_at=time.time(),
                    work_identity=[work_stat.st_dev, work_stat.st_ino],
                    output_identity=[output_stat.st_dev, output_stat.st_ino],
                    output_sha256=output_sha)
                if scope:
                    recovery = None
                    if _bounded_report_custody is not None:
                        recovery = read_reaped_scoped_failure_provenance(
                            evidence, scoped_storage.bounded_failure_provenance,
                            root, data, storage[0], _bounded_report_custody, lock)

                    def check():
                        require_current_lease(lease, lock_stat, "foreground")
                        if recovery is not None and scoped_storage.bounded_failure_provenance(
                                root, data, storage[0], _bounded_report_custody, lock) != recovery:
                            raise Refuse("foreground failure custody changed")
                        require_scoped_failure_database(copied, output_stat)

                    publish_reaped_scoped_failure(
                        scoped_storage, work, storage_policy["launcher_sha256"], evidence,
                        recovery, require_current=check)
                else:
                    new_json(work / "failure.json", evidence)
                raise KnownForegroundFailure(evidence)
            if observe_supervised_failure:
                # Distinct evidence only. Foreground disposal must not consume
                # supervised proofs until sandbox disposition is qualified.
                supervisor_proof = supervisor.qualify_failure(
                    work, Path(lease), lock, observed_supervisor, code)
                checked_file(source, source_sha256, max_database_bytes, source_owner_uid)
                checked_file(runner, runner_sha256, 128 * 1024**2)
                output_sha, output_stat = durable_failure_digest(copied, max_database_bytes)
                supervised_evidence = dict(identity,
                    state="qualified_supervised_failure_evidence_only", exit_code=code,
                    supervisor=supervisor_proof, output_sha256=output_sha,
                    output_identity=[output_stat.st_dev, output_stat.st_ino])
                if scope:
                    recovery = None
                    if _bounded_report_custody is not None:
                        recovery = scoped_storage.bounded_failure_provenance(
                            root, data, storage[0], _bounded_report_custody, lock)

                    def check():
                        if recovery is not None:
                            if scoped_storage.bounded_failure_provenance(
                                    root, data, storage[0], _bounded_report_custody, lock) != recovery:
                                raise Refuse("supervised failure custody changed")
                            supervisor.revalidate_qualified_failure(work, Path(lease), lock, supervisor_proof, code)
                        require_scoped_failure_database(copied, output_stat)

                    scoped_storage.publish_scoped_launch_failure(
                        work, storage_policy["launcher_sha256"], supervised_evidence,
                        recovery=recovery, require_current=check)
                else:
                    new_json(work / "supervised-failure.json", supervised_evidence)
                raise KnownSupervisedFailure(supervised_evidence)
            raise Refuse("rehearsal failed")
        # A successful consumer may change DB bytes; only replay provenance is claimed.
        checked_file(source, source_sha256, max_database_bytes, source_owner_uid)
        checked_file(runner, runner_sha256, 128 * 1024**2)
        require_no_source_sidecars(source, "recovery source acquired a SQLite sidecar")
        if not directory_has_only(data, "firecontroller.sqlite"):
            raise Refuse("unexpected rehearsal data or active SQLite sidecar")
        output_sha, output_stat = checked_digest(copied, max_database_bytes, durable=True)
        if (output_stat.st_dev, output_stat.st_ino) == (source_stat.st_dev, source_stat.st_ino):
            raise Refuse("output aliases recovery source")
        mode = "supervised" if supervised else "foreground"
        finished_at = time.time()
        if scope:
            report_mount = scoped_storage.report_mount_identity(root, storage[0])
            def require_report_custody():
                scoped_storage.require_pinned_root(root, storage[0])
                if report_mount != scoped_storage.report_mount_identity(root):
                    raise Refuse("scoped report mount changed")
                require_current_lease(lease, lock_stat, mode)
            require_report_custody()
            _, wrapper_stat = checked_file(wrapper, storage_policy["launcher_sha256"], 32 * 1024**2)
            if not directory_has_only(work / "tmp"):
                raise Refuse("scoped runner retained temporary files")
            report_supervisor = {}
            if report_supervisor_witness is not None:
                supervisor.checked_retained_scoped_supervisor_witness(work, Path(lease), lock_stat, report_supervisor_witness)
                report_supervisor = {
                    "supervisor_witness": report_supervisor_witness,
                }
            scoped_data_stat = data.lstat()

            def require_report_handoff_inputs():
                require_report_custody()
                require_scoped_retained_database(data, copied, scoped_data_stat, output_stat)

            pending_report, pending_stat, pins = scoped_storage.prepare_report_handoff(
                work, revision, identity, {
                    "mode": mode, "exit_code": code, "finished_at": finished_at,
                    "bounded_custody": _bounded_report_custody,
                    "mount_identity": report_mount,
                    "data_identity": [scoped_data_stat.st_dev, scoped_data_stat.st_ino],
                    "output_sha256": output_sha,
                    "output_identity": [output_stat.st_dev, output_stat.st_ino],
                    "launcher_sha256": storage_policy["launcher_sha256"],
                    "launcher_identity": [wrapper_stat.st_dev, wrapper_stat.st_ino],
                    **report_supervisor,
                }, require_report_handoff_inputs)
            require_report_custody()
            if file_identity(wrapper.lstat()) != file_identity(wrapper_stat):
                raise Refuse("scoped report launcher changed")
            wrapper.unlink()
            report_sha, semantic_sha = scoped_storage.resume_report_handoff(
                work, revision, **pins, require_current=require_report_custody)
            def require_canonical_report():
                require_report_custody()
                canonical_report_stat = report.lstat()
                if ((canonical_report_stat.st_dev, canonical_report_stat.st_ino) != tuple(pins["report_identity"])
                        or canonical_report_stat.st_nlink != 1
                        or checked_report(report, revision) != (report_sha, semantic_sha)
                        or file_identity(report.lstat()) != file_identity(canonical_report_stat)):
                    raise Refuse("scoped canonical report changed before publication or settlement")
                return canonical_report_stat
        else:
            report_sha, semantic_sha = checked_report(report, revision)
        terminal = dict(identity, state="passed", finished_at=finished_at,
                        output_sha256=output_sha, report_sha256=report_sha,
                        logical_tables_sha256=semantic_sha, byte_equivalent_recovery=False)
        # Make both output directory entries durable before publishing success.
        sync_directory(data)
        sync_directory(work)
        require_current_lease(lease, lock_stat, mode)
        if scope:
            canonical_report_stat = require_canonical_report()
            require_scoped_retained_database(data, copied, scoped_data_stat, output_stat)
        new_json(work / "terminal.json", terminal)
        if scope:
            terminal_stat = (work / "terminal.json").lstat()
            def prepare_disposition():
                def require_equivalent_custody():
                    require_report_custody()
                    if (file_identity(pending_report.lstat()) != file_identity(pending_stat)
                            or [work.lstat().st_dev, work.lstat().st_ino] != list(pins["work_identity"])
                            or data.is_mount() or file_identity(data.lstat()) != file_identity(scoped_data_stat)
                            or file_identity((work / "terminal.json").lstat()) != file_identity(terminal_stat)
                            or file_identity(copied.lstat()) != file_identity(output_stat)
                            or file_identity(report.lstat()) != file_identity(canonical_report_stat)):
                        raise Refuse("scoped original disposition custody changed")
                _before_scoped_disposition(work, source, copied, output_sha, terminal,
                                          source_stat, output_stat, require_equivalent_custody)

            def require_current_report():
                require_canonical_report()
                if output_sha != source_sha256 or _before_scoped_disposition is None:
                    require_scoped_retained_database(data, copied, scoped_data_stat, output_stat)

            _finish_scoped_report_owned(
                scoped_storage, pending_report, pending_stat, require_current_report,
                equivalent=output_sha == source_sha256,
                prepare_disposition=prepare_disposition if _before_scoped_disposition is not None else None)
        if discard_passed_output:
            # Only the freshly created output is eligible. Historical, failed or
            # uncertain operations are never adopted or recursively collected.
            # This is a disposable-test policy, NOT byte-equivalent recovery.
            current, current_stat = checked_file(copied, output_sha, max_database_bytes)
            if (current_stat.st_dev, current_stat.st_ino) != (output_stat.st_dev, output_stat.st_ino):
                raise Refuse("temporary output identity changed")
            if current_stat.st_nlink != 1:
                raise Refuse("temporary output acquired another link")
            require_current_lease(lease, lock_stat, mode)
            current.unlink()
            fd = os.open(data, os.O_RDONLY | os.O_DIRECTORY)
            try:
                os.fsync(fd)
            finally:
                os.close(fd)
            new_json(work / "disposal.json", {
                "state": "passed_temporary_database_discarded",
                "policy": "disposable-successful-rehearsal-v1",
                "output_sha256": output_sha, "logical_tables_sha256": semantic_sha,
                "source_sha256": source_sha256, "runner_sha256": runner_sha256,
                "logical_bytes_discarded": current_stat.st_size,
                "byte_equivalent_recovery": False})
        return {"state": "passed", "operation": operation, "enrolled": False}


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    for name in ("root", "lease", "source", "source-sha256", "runner", "runner-sha256", "revision", "operation"):
        parser.add_argument("--" + name, required=True)
    parser.add_argument("--supervised", action="store_true")
    parser.add_argument("--discard-passed-output", action="store_true",
                        help="discard only the new successful temporary database; preserve proofs and inputs")
    parser.add_argument("--storage-policy-file", required=True)
    args = vars(parser.parse_args())
    require_entrypoint_report()
    from rehearsal_storage_contract import read_installer_policy
    args["storage_policy"] = read_installer_policy(args.pop("storage_policy_file"))
    write_report(execute(**args))


if __name__ == "__main__":
    main()
