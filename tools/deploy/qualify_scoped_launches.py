"""GitHub-hosted disposable VM qualification, not the installed runner proof."""
from contextlib import ExitStack, contextmanager, nullcontext
import errno
import fcntl
import hashlib
import json
import os
from pathlib import Path
import re
import shutil
import sqlite3
import stat
import subprocess
import sys
from unittest.mock import patch

import artifact_retention
import bounded_rehearsal
import supervised_failure
import rehearsal_operation as operation
from rehearsal_storage import parse_mounts
from rehearsal_storage_contract import ScopedFailureOutputUnresolved
from scoped_sqlite_foreground import foreground_trace_hook, trace_owned_foreground


REVISION = "a" * 40
MODE_LIMIT = 48 * 1024**2


def verify_volume_pressure_witness(witness, mode, max_database_bytes):
    assert witness["state"] == "sqlite_full", witness
    assert witness["mode"] == mode and witness["blocked_parent_write"] is True, witness
    assert witness["blocked_outside_write"] is True, witness
    assert 0 < witness["main_bytes"] < max_database_bytes, witness
    # Require the runner's independent oversized-allocation marker. The probe
    # requests 48 MiB on a 32 MiB fixture image; ENOSPC is expected even if
    # empty. This checks marker consistency, not fullness or SQLite causality.
    assert witness["kernel_errno"] == errno.ENOSPC, witness
    if mode == "wal":
        assert witness["wal_peak"] > 0, witness


def digest(path):
    return hashlib.sha256(path.read_bytes()).hexdigest()


CASE_NAME = re.compile(
    r"(?:fg|unit)-(?:wal|temp)-(?:ok|full)(?:-after-reclaim)?|fg-(?:wal|temp)-full-kernel-write|unit-scoped-failure-recovery|unit-scoped-(?:observed-)?success-witness"
)


def require_unmounted_case(root, work):
    """Refuse before deletion if cwd/identity/devices/mount topology changed."""
    if (not root.is_absolute() or root.resolve() != root or work.parent != root
            or work.resolve() != work or not CASE_NAME.fullmatch(work.name)):
        raise RuntimeError("refusing unsafe disposable case path")
    root_info, work_info = root.lstat(), work.lstat()
    if (not stat.S_ISDIR(root_info.st_mode) or not stat.S_ISDIR(work_info.st_mode)
            or root_info.st_dev != work_info.st_dev or work_info.st_uid != os.geteuid()):
        raise RuntimeError("disposable case custody changed")
    with open("/proc/self/mountinfo", encoding="utf-8", errors="surrogateescape", newline="\n") as table:
        mounts = parse_mounts(table)
    if not any(m.target == root and m.filesystem == "ext4"
               and m.device == (os.major(root_info.st_dev), os.minor(root_info.st_dev)) for m in mounts):
        raise RuntimeError("disposable bounded ext4 mount disappeared")
    if any(m.target == work or work in m.target.parents for m in mounts):
        raise RuntimeError("residual fixture child mount refuses reclamation")
    return work_info


# Leave actual SQLite room to write and enough slack for ACK/report metadata.
_BALLAST_FLOOR = 2 * 1024**2
_BALLAST_SLACK = 64 * 1024


def _ballast_space(fd):
    stats = os.fstatvfs(fd)
    if stats.f_frsize <= 0 or not 0 < stats.f_bavail <= stats.f_blocks:
        raise RuntimeError("disposable capacity accounting unavailable")
    return stats.f_bavail * stats.f_frsize, stats.f_blocks * stats.f_frsize


@contextmanager
def _owned_trace_ballast(root_fd, root_dev, name, *, may_release, observer_settled=None):
    # The caller holds the exact, independently verified private mount root.
    before, total = _ballast_space(root_fd)
    size = before - _BALLAST_FLOOR - _BALLAST_SLACK
    if not 0 < size <= total <= MODE_LIMIT:
        raise RuntimeError("disposable volume does not have bounded ballast room")
    fd = os.open(name, os.O_WRONLY | os.O_CREAT | os.O_EXCL | os.O_NOFOLLOW,
                 0o600, dir_fd=root_fd)
    identity = None
    armed = False
    primary = None
    try:
        record = os.fstat(fd)
        if not stat.S_ISREG(record.st_mode) or record.st_dev != root_dev or record.st_uid != os.geteuid() or record.st_nlink != 1:
            raise RuntimeError("disposable ballast identity differs")
        identity = (record.st_dev, record.st_ino)
        os.posix_fallocate(fd, 0, size)
        os.fsync(fd)
        after, final_total = _ballast_space(root_fd)
        if (final_total != total or os.fstat(fd).st_size != size
                or not _BALLAST_FLOOR <= after < min(before, _BALLAST_FLOOR + 4 * _BALLAST_SLACK)):
            raise RuntimeError("disposable ballast did not leave the required positive floor")
        armed = True
        yield
    except BaseException as failure:
        primary = failure
        raise
    finally:
        try:
            observer_unproven = observer_settled is not None and not observer_settled()
            if observer_unproven or (armed and not may_release()):
                diagnostic = RuntimeError(
                    "disposable observer settlement unconfirmed; retained the ballast"
                    if observer_unproven else "disposable owner reap unconfirmed; retained the ballast"
                )
                if primary is None:
                    raise diagnostic
                if hasattr(primary, "add_note"):
                    primary.add_note(str(diagnostic))
                else:
                    diagnostic.__cause__ = primary.__cause__
                    diagnostic.__context__ = primary.__context__
                    raise primary from diagnostic
            else:
                entry = os.stat(name, dir_fd=root_fd, follow_symlinks=False)
                if identity != (entry.st_dev, entry.st_ino) or not stat.S_ISREG(entry.st_mode) or entry.st_nlink != 1:
                    raise RuntimeError("disposable ballast cleanup ownership unconfirmed")
                os.unlink(name, dir_fd=root_fd)
        finally:
            os.close(fd)


@contextmanager
def _trace_ballast(root, work, kind, *, may_release, observer_settled):
    if kind not in ("wal", "temp") or work.name != f"fg-{kind}-full-kernel-write":
        raise RuntimeError("ballast requires the named foreground write witness")
    work_info = require_unmounted_case(root, work)
    expected = root.lstat()
    root_fd = os.open(root, os.O_RDONLY | os.O_DIRECTORY | os.O_NOFOLLOW)
    try:
        actual = os.fstat(root_fd)
        if (not os.path.samestat(expected, actual) or actual.st_dev != work_info.st_dev
                or actual.st_dev == root.parent.stat().st_dev or actual.st_uid != os.geteuid()
                or stat.S_IMODE(actual.st_mode) != 0o700):
            raise RuntimeError("disposable ballast mount identity differs")
        with _owned_trace_ballast(
            root_fd, actual.st_dev, f".{work.name}.ballast", may_release=may_release,
            observer_settled=observer_settled,
        ):
            yield
    finally:
        os.close(root_fd)


def reclaim_case(root, work, *, supervised):
    """Only systemd's known empty root scaffolding needs elevated rmdir."""
    original = require_unmounted_case(root, work)
    if supervised:
        scaffold = work / "root"
        try:
            info = scaffold.lstat()
        except FileNotFoundError:
            pass
        else:
            if (not stat.S_ISDIR(info.st_mode) or info.st_uid != 0
                    or info.st_dev != original.st_dev):
                raise RuntimeError("unexpected systemd root scaffolding")
            # No recursive sudo, no chown and no mount mutation. Nonempty,
            # replaced or still-mounted scaffolding fails rather than being hidden.
            subprocess.run(["/usr/bin/sudo", "-n", "--", "/usr/bin/rmdir", "--", str(scaffold)],
                           check=True)
    current = require_unmounted_case(root, work)
    if (current.st_dev, current.st_ino) != (original.st_dev, original.st_ino):
        raise RuntimeError("disposable case replaced before reclamation")
    shutil.rmtree(work)
    if work.exists() or work.is_symlink():
        raise RuntimeError("disposable case reclamation did not finish")


def known_foreground_pressure(refusal):
    if not isinstance(refusal, ScopedFailureOutputUnresolved):
        return False
    owner = refusal.__cause__
    return (isinstance(owner, operation.KnownForegroundFailure)
            and owner.evidence.get("state") == "failed_foreground_reaped"
            and owner.evidence.get("exit_code") == 45)


class SupervisedPressureCustody:
    """Fixture-only witness for the original exit-45 consumer."""
    def __init__(self, work, lease, consumer):
        self.work, self.lease, self.consumer = work, lease, consumer
        self.lease_stat = os.fstat(consumer.fileno())
        self.launches = 0
        self.proof = None
        self.popen = subprocess.Popen
        self.qualify = supervised_failure.qualify_failure

    def launch_client(self, command, *pos, **kw):
        if command[0] != "/usr/bin/systemd-run" or command == ["/usr/bin/systemd-run", "--version"]:
            return self.popen(command, *pos, **kw)
        expected = supervised_failure.observed_command(
            self.work, self.lease, self.lease_stat, scoped_uid=os.geteuid())
        if command != expected or self.launches:
            raise RuntimeError("fixture changed original observed pressure launch")
        self.launches += 1
        # Same dedicated hosted fixture broker as the clean failure case.
        # Keep this failed unit observable rather than use --collect.
        return self.popen(["/usr/bin/sudo", "-n", "--", *command], *pos, **kw)

    def qualify_failure(self, work, lease, consumer, observed, code):
        if (work != self.work or lease != self.lease or consumer is not self.consumer
                or self.launches != 1 or self.proof is not None or code != 45):
            raise artifact_retention.Refuse("original supervised pressure custody unresolved")
        # Publish nothing: the native qualified proof is retained only in this
        # still-running fixture, under its original consumer lease.
        proof = self.qualify(work, lease, consumer, observed, code)
        self.proof = proof
        return proof

    def verify(self, refusal):
        # Nonempty output is intentional. Any earlier refusal or any other
        # later refusal does not create a qualified disposable pressure case.
        if (self.launches != 1 or self.proof is None
                or not isinstance(refusal, ScopedFailureOutputUnresolved)):
            raise RuntimeError("supervised pressure custody not qualified") from refusal
        operation.require_current_lease(self.lease, self.lease_stat, "fixture pressure")
        fcntl.flock(self.consumer, fcntl.LOCK_EX | fcntl.LOCK_NB)
        supervised_failure.revalidate_qualified_failure(
            self.work, self.lease, self.consumer, self.proof, 45)


def _prepare_launch_fixture(root, outside, wrapper, runner, *, name, kind, blocks, supervised):
    """Create inputs only; the caller owns the lease and launch lifetime."""
    source = outside / (name + ".sqlite")
    lease = outside / (name + ".lock")
    lease.touch(mode=0o600, exist_ok=False)
    control = outside / "write-control"
    control.write_bytes(name.encode())
    connection = sqlite3.connect(source)
    try:
        connection.execute("CREATE TABLE fixture(mode TEXT, blocks INTEGER, outside TEXT)")
        connection.execute("CREATE TABLE pressure(body BLOB)")
        connection.execute("INSERT INTO fixture VALUES(?,?,?)", (kind, blocks, str(control)))
        connection.commit()
    finally:
        connection.close()
    cfg = dict(abi="fc-rehearsal-storage-v1", aggregate_bytes=MODE_LIMIT,
               protected_root=str(outside), launcher=str(wrapper), launcher_sha256=digest(wrapper),
               qualified_runner_sha256=digest(runner))
    args = dict(root=root, lease=lease, source=source, source_sha256=digest(source),
                runner=runner, runner_sha256=digest(runner), revision=REVISION,
                operation=name, storage_policy=cfg, reserve_bytes=0,
                max_database_bytes=8*1024**2, supervised=supervised)
    return args, source, lease, control


def _launch_supervised_pressure(root, outside, wrapper, runner, *, supervised, kind, pressure, fresh=False):
    name = f"{'unit' if supervised else 'fg'}-{kind}-{'full' if pressure else 'ok'}"
    if fresh:
        name += "-after-reclaim"
    args, source, lease, control = _prepare_launch_fixture(
        root, outside, wrapper, runner, name=name, kind=kind,
        blocks=256 if pressure else 8, supervised=supervised,
    )
    # Fixture-only escalation of systemd client. The exact launcher's command
    # still executes the packaged runner with User=the unprivileged caller,
    # the existing chroot, private network, read-only bind and actual receipts.
    real_run = subprocess.run
    returns = []
    def tested_systemd(command, **kwargs):
        command = list(command)
        if command[0] == "/usr/bin/systemd-run":
            assert f"--property=User={os.geteuid()}" in command
            assert "--property=PrivateNetwork=yes" in command
            assert "--wait" in command and "--collect" in command
            assert any(x.startswith("--property=BindReadOnlyPaths=") for x in command)
            result = real_run(["/usr/bin/sudo", "-n", "--", *command], **kwargs)
            returns.append(result.returncode)
            return result
        return real_run(command, **kwargs)

    work = root / name
    supervised_pressure = supervised and pressure
    with operation.open_lease(lease, readonly=True) if supervised_pressure else nullcontext() as consumer:
        custody = None
        if supervised_pressure:
            custody = SupervisedPressureCustody(work, lease, consumer)
            args.update(observe_supervised_failure=True, _consumer=consumer)
        pressure_refusal = None
        with (
            patch.object(operation.subprocess, "run", side_effect=tested_systemd)
            if supervised and not custody else nullcontext()
        ), (
            patch.object(subprocess, "Popen", side_effect=custody.launch_client)
            if custody else nullcontext()
        ), (
            patch.object(supervised_failure, "qualify_failure", side_effect=custody.qualify_failure)
            if custody else nullcontext()
        ):
            try:
                result = operation.execute(**args)
            except artifact_retention.Refuse as exc:
                if not pressure:
                    raise
                if not supervised and not known_foreground_pressure(exc):
                    raise
                pressure_refusal = exc
            else:
                assert not pressure, result
                assert result["state"] == "passed" and result["enrolled"] is False
        if supervised and not custody and returns != [0]:
            raise RuntimeError(f"unexpected supervised invocation result: {returns!r}")
        if pressure:
            assert not (work / "terminal.json").exists()
            assert not (work / "rehearsal.json").exists()
            assert not (work / "prepared-successor.json").exists()
            try:
                raw = (work / "output" / "full-observed").read_bytes().split(b"\n", 1)[0]
                witness = json.loads(raw)
            except (OSError, ValueError):
                if pressure_refusal is not None:
                    raise RuntimeError("packaged pressure witness missing or invalid") from pressure_refusal
                raise
            verify_volume_pressure_witness(witness, kind, args["max_database_bytes"])
        else:
            terminal = json.loads((work / "terminal.json").read_text())
            if terminal.get("state") != "passed":
                raise RuntimeError("positive scoped launch terminal receipt did not pass")
            report = work / "rehearsal.json"
            assert terminal["report_sha256"] == digest(report) and report.stat().st_nlink == 1
            assert not (work / "output").exists() and not (work / "write-scope").exists()
            witness = {"state": terminal["state"], "report_sha256": terminal["report_sha256"]}
        assert digest(source) == args["source_sha256"] and lease.stat().st_size == 0
        assert json.loads((work / "started.json").read_text())["operation"] == name
        assert control.read_bytes() == name.encode()
        control.write_bytes(b"outside remains writable")
        assert control.read_bytes() == b"outside remains writable"
        if custody:
            custody.verify(pressure_refusal)
        reclaim_case(root, work, supervised=supervised)
        print(json.dumps(dict(case=name, proof=witness, reclaimed=True), sort_keys=True), flush=True)


class _ForegroundBallastCustody:
    def __init__(self):
        self.owner = None
        self.group_reaped = False

    def record_owner(self, process):
        self.owner = process
        self.group_reaped = False

    def confirm_group_reaped(self, process):
        if process is self.owner and process.returncode is not None:
            self.group_reaped = True

    def may_release(self):
        return self.group_reaped


def launch(root, outside, wrapper, runner, *, supervised, kind, pressure, fresh=False, trace_observer=None):
    if supervised and pressure:
        if trace_observer is not None:
            raise RuntimeError("foreground trace cannot observe a supervised launch")
        return _launch_supervised_pressure(
            root, outside, wrapper, runner, supervised=supervised, kind=kind,
            pressure=pressure, fresh=fresh,
        )
    if trace_observer is not None and (supervised or not pressure or fresh):
        raise ValueError('tracing requires the disposable foreground pressure case before reclamation')
    name = f"{'unit' if supervised else 'fg'}-{kind}-{'full' if pressure else 'ok'}"
    if fresh:
        name += "-after-reclaim"
    if trace_observer is not None:
        name += "-kernel-write"
    blocks = 257 if trace_observer is not None else 256 if pressure else 8
    args, source, lease, control = _prepare_launch_fixture(
        root, outside, wrapper, runner, name=name, kind=kind, blocks=blocks, supervised=supervised,
    )
    # Fixture-only escalation of systemd client. The exact launcher's command
    # still executes the packaged runner with User=the unprivileged caller,
    # the existing chroot, private network, read-only bind and actual receipts.
    real_run = subprocess.run
    returns = []
    def tested_systemd(command, **kwargs):
        command = list(command)
        if command[0] == "/usr/bin/systemd-run":
            assert f"--property=User={os.geteuid()}" in command
            assert "--property=PrivateNetwork=yes" in command
            assert "--wait" in command and "--collect" in command
            assert any(x.startswith("--property=BindReadOnlyPaths=") for x in command)
            result = real_run(["/usr/bin/sudo", "-n", "--", *command], **kwargs)
            returns.append(result.returncode)
            return result
        return real_run(command, **kwargs)

    work = root / name
    ballast = ExitStack()
    custody = _ForegroundBallastCustody()
    if trace_observer is not None:
        args["_foreground_group_reaped"] = custody.confirm_group_reaped
    if trace_observer is True:
        def trace_observer(pid, pidfd, private_work, deadline, cancelled):
            require_unmounted_case(root, private_work)
            # This callback alone can allocate ballast. Start with no observer
            # proof; only the existing successful return proves detachment.
            settled = False
            result = trace_owned_foreground(
                pid, pidfd, private_work, deadline, cancelled, root=root, lease=lease, runner=runner, kind=kind,
                before_arm=lambda: ballast.enter_context(
                    _trace_ballast(
                        root, private_work, kind, may_release=custody.may_release,
                        observer_settled=lambda: settled,
                    )
                ),
            )
            settled = True
            return result
    foreground = (
        foreground_trace_hook(operation, private_work=work, observe=trace_observer, record_owner=custody.record_owner)
        if trace_observer is not None else nullcontext()
    )
    pressure_refusal = None
    with ballast, foreground as observations, (
        patch.object(operation.subprocess, "run", side_effect=tested_systemd)
        if supervised else nullcontext()
    ):
        try:
            result = operation.execute(**args)
        except artifact_retention.Refuse as exc:
            if not pressure or (trace_observer is not None and not observations):
                raise
            if not supervised and not known_foreground_pressure(exc):
                raise
            pressure_refusal = exc
        else:
            assert not pressure, result
            assert result["state"] == "passed" and result["enrolled"] is False
    if supervised and returns != [45 if pressure else 0]:
        raise RuntimeError(f"unexpected supervised invocation result: {returns!r}")
    if pressure:
        assert not (work / "terminal.json").exists()
        assert not (work / "rehearsal.json").exists()
        assert not (work / "prepared-successor.json").exists()
        try:
            raw = (work / "output" / "full-observed").read_bytes().split(b"\n", 1)[0]
            witness = json.loads(raw)
        except (OSError, ValueError):
            if pressure_refusal is not None:
                raise RuntimeError("packaged pressure witness missing or invalid") from pressure_refusal
            raise
        if trace_observer is None:
            verify_volume_pressure_witness(witness, kind, args["max_database_bytes"])
        else:
            assert witness["state"] == "sqlite_full", witness
            assert witness["mode"] == kind and witness["blocked_parent_write"] is True, witness
            assert witness["blocked_outside_write"] is True, witness
            assert 0 < witness["main_bytes"] < args["max_database_bytes"], witness
            assert "kernel_errno" not in witness and witness["sqlite_code"] & 255 == 13, witness
            assert len(observations) == 1 and observations[0] in (errno.ENOSPC, errno.EDQUOT)
            witness["kernel_errno"] = observations[0]
            if kind == "wal":
                assert witness["wal_peak"] > 0, witness
    else:
        terminal = json.loads((work / "terminal.json").read_text())
        if terminal.get("state") != "passed":
            raise RuntimeError("positive scoped launch terminal receipt did not pass")
        report = work / "rehearsal.json"
        assert terminal["report_sha256"] == digest(report) and report.stat().st_nlink == 1
        assert not (work / "output").exists() and not (work / "write-scope").exists()
        witness = {"state": terminal["state"], "report_sha256": terminal["report_sha256"]}
    assert digest(source) == args["source_sha256"] and lease.stat().st_size == 0
    assert json.loads((work / "started.json").read_text())["operation"] == name
    assert control.read_bytes() == name.encode()
    control.write_bytes(b"outside remains writable")
    assert control.read_bytes() == b"outside remains writable"
    reclaim_case(root, work, supervised=supervised)
    print(json.dumps(dict(case=name, proof=witness, reclaimed=True), sort_keys=True), flush=True)


def qualify_supervised_failure_recovery(root, outside, wrapper, runner):
    """Separate disposable case: retain the live failed invocation across recovery."""
    name = "unit-scoped-failure-recovery"
    work = root / name
    source = outside / (name + ".sqlite")
    if source.exists() or source.is_symlink():
        raise RuntimeError("supervised recovery source reuse refused")
    lease, budget, source_lease = (outside / (name + suffix) for suffix in (".lease", ".budget", ".source"))
    for path in (lease, budget, source_lease):
        path.touch(mode=0o600, exist_ok=False)
    control = outside / (name + ".control")
    with control.open("xb") as f:
        f.write(b"outside control unchanged")
    connection = sqlite3.connect(source)
    try:
        connection.execute("CREATE TABLE fixture(mode TEXT, blocks INTEGER, outside TEXT)")
        connection.execute("INSERT INTO fixture VALUES(?,?,?)", ("supervised-failure", 0, str(control)))
        connection.commit()
    finally:
        connection.close()
    sha = digest(source)
    policy = dict(abi="fc-rehearsal-storage-v1", aggregate_bytes=MODE_LIMIT,
                  protected_root=str(outside), launcher=str(wrapper), launcher_sha256=digest(wrapper),
                  qualified_runner_sha256=digest(runner))
    policy_path = outside / (name + ".policy.json")
    operation.new_json(policy_path, policy)
    database_cap = 8 * 1024**2
    filesystem = os.statvfs(root)
    available = filesystem.f_bavail * filesystem.f_frsize
    required = database_cap + operation.MAX_REPORT + runner.stat().st_size + wrapper.stat().st_size
    if available < required:
        raise RuntimeError(f"disposable supervised fixture needs {required} bytes, only {available} available")
    args = dict(root=root, lease=lease, budget_lease=budget, source_lease=source_lease,
                source=source, source_sha256=sha, runner=runner, runner_sha256=digest(runner),
                revision=REVISION, operation=name, storage_policy=policy, reserve_bytes=0, max_database_bytes=database_cap,
                supervised=True, observe_supervised_failure=True)
    real_popen, real_unlink = subprocess.Popen, Path.unlink
    launches = []
    interrupted = []

    def launch_client(command, *pos, **kwargs):
        if command[0] != "/usr/bin/systemd-run" or command == ["/usr/bin/systemd-run", "--version"]:
            return real_popen(command, *pos, **kwargs)
        expected = supervised_failure.observed_command(work, lease, lease.lstat(), scoped_uid=os.geteuid())
        if command != expected or "--wait" not in command or "--collect" in command:
            raise RuntimeError("unexpected observed supervisor command")
        if (f"--property=User={os.geteuid()}" not in command or "--property=PrivateNetwork=yes" not in command
                or not any(part.startswith("--property=BindReadOnlyPaths=") for part in command)):
            raise RuntimeError("observed fixture lost existing sandbox properties")
        launches.append(command)
        return real_popen(["/usr/bin/sudo", "-n", "--", *command], *pos, **kwargs)

    def interrupt_scaffold(path, *pos, **kwargs):
        if path == work / "write-scope" and not interrupted:
            interrupted.append(path)
            raise OSError(errno.EIO, "synthetic owner-only scaffold interruption")
        return real_unlink(path, *pos, **kwargs)

    with patch.object(subprocess, "Popen", side_effect=launch_client), patch.object(Path, "unlink", interrupt_scaffold):
        try:
            bounded_rehearsal.execute(**args)
        except artifact_retention.Refuse as exc:
            if str(exc) != "scoped failure cleanup remains unresolved" or len(interrupted) != 1:
                raise
        else:
            raise RuntimeError("supervised fixture did not stop at the injected interruption")
    if len(launches) != 1:
        raise RuntimeError("unexpected number of supervised launches")
    pending = work / "scoped-failure-intent.json"
    intent = bounded_rehearsal.failed_equivalent.read_record(pending)
    evidence = intent["evidence"]
    verdict = evidence["supervisor"]
    unit = supervised_failure.unit_for(work)
    original = supervised_failure.properties(unit)
    if (evidence.get("exit_code") != 46 or verdict["unit"] != unit
            or original["InvocationID"] != verdict["invocation"] or original["ActiveState"] != "failed"
            or original["ExecMainStatus"] != "46" or original["MainPID"] != "0" or original["ControlPID"] != "0"
            or (work / "output").exists() or not (work / "write-scope").is_file()
            or (work / "supervised-failure.json").exists()):
        raise RuntimeError("original supervised interruption was not retained exactly")
    database = work / "data/firecontroller.sqlite"
    before, db_sha = database.stat(), digest(database)
    if db_sha != sha:
        raise RuntimeError("clean-failure fixture changed the copied database before recovery")
    # The CLI has no explicit database cap; invoke its exact recovery handler
    # with the same fixture cap as launch. CLI routing is covered separately.
    from rehearsal_storage_contract import read_installer_policy
    with patch.object(subprocess, "Popen", side_effect=launch_client):
        result = bounded_rehearsal.recover_scoped_failure(
            root=root, operation_name=name, source_lease=source_lease, budget_lease=budget, lease=lease,
            storage_policy=read_installer_policy(policy_path), max_database_bytes=database_cap,
        )
    if result.get("state") != evidence["state"] or result.get("enrolled") is not False:
        raise RuntimeError("supervised fixture recovery returned an unexpected result")
    after = database.stat()
    if (len(launches) != 1 or pending.exists() or (work / "write-scope").exists()
            or (work / "terminal.json").exists() or (work / "supervised-equivalent-disposal.json").exists()
            or bounded_rehearsal.failed_equivalent.read_record(work / "supervised-failure.json") != evidence
            or (before.st_dev, before.st_ino) != (after.st_dev, after.st_ino)
            or digest(database) != db_sha or digest(source) != sha or control.read_bytes() != b"outside control unchanged"):
        raise RuntimeError("supervised recovery changed retained fixtures or relaunched a consumer")
    if supervised_failure.properties(unit) != original:
        raise RuntimeError("original supervisor verdict changed during recovery")
    reclaim_case(root, work, supervised=True)


def main():
    if not __debug__:
        raise SystemExit("fixture qualification requires Python assertions enabled")
    if len(sys.argv) not in (5, 6):
        raise SystemExit("unexpected fixture qualification arguments")
    root, outside, wrapper, runner = map(Path, sys.argv[1:5])
    mode = sys.argv[5] if len(sys.argv) == 6 else None
    if (os.environ.get("RUNNER_ENVIRONMENT") != "github-hosted"
            or os.environ.get("GITHUB_EVENT_NAME") != "pull_request"
            or os.environ.get("GITHUB_ACTIONS") != "true" or os.geteuid() == 0):
        raise SystemExit("refusing non-disposable or privileged fixture")
    if mode in ("--witness-supervised-success", "--witness-observed-supervised-success"):
        from qualify_supervised_report_witness import qualify
        qualify(root, outside, wrapper, runner, observed=mode == "--witness-observed-supervised-success")
    elif mode == "--settle-supervised-failure":
        qualify_supervised_failure_recovery(root, outside, wrapper, runner)
    elif mode == "--trace-foreground":
        for kind in ("wal", "temp"):
            launch(root, outside, wrapper, runner, supervised=False, kind=kind,
                   pressure=True, trace_observer=True)
    elif mode is None:
        run_matrix(root, outside, wrapper, runner)
    else:
        raise SystemExit("unexpected fixture qualification arguments")


def run_matrix(root, outside, wrapper, runner):
    for supervised in (False, True):
        for kind in ("wal", "temp"):
            for pressure, fresh in ((False, False), (True, False), (False, True)):
                launch(root, outside, wrapper, runner, supervised=supervised,
                       kind=kind, pressure=pressure, fresh=fresh)


if __name__ == "__main__":
    main()
