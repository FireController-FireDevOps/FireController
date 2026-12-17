"""GitHub-hosted disposable VM qualification, not the installed runner proof."""
from contextlib import nullcontext
import errno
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
import rehearsal_operation as operation
from rehearsal_storage import parse_mounts
from scoped_sqlite_foreground import foreground_trace_hook, trace_owned_foreground


REVISION = "a" * 40
MODE_LIMIT = 48 * 1024**2


def digest(path):
    return hashlib.sha256(path.read_bytes()).hexdigest()


CASE_NAME = re.compile(
    r"(?:fg|unit)-(?:wal|temp)-(?:ok|full)(?:-after-reclaim)?|fg-(?:wal|temp)-full-kernel-write"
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
    with open("/proc/self/mountinfo", encoding="utf-8", errors="surrogateescape") as table:
        mounts = parse_mounts(table)
    if not any(m.target == root and m.filesystem == "ext4"
               and m.device == (os.major(root_info.st_dev), os.minor(root_info.st_dev)) for m in mounts):
        raise RuntimeError("disposable bounded ext4 mount disappeared")
    if any(m.target == work or work in m.target.parents for m in mounts):
        raise RuntimeError("residual fixture child mount refuses reclamation")
    return work_info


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


def launch(root, outside, wrapper, runner, *, supervised, kind, pressure, fresh=False, trace_observer=None):
    if trace_observer is not None and (supervised or not pressure):
        raise ValueError('tracing requires the disposable foreground pressure case')
    name = f"{'unit' if supervised else 'fg'}-{kind}-{'full' if pressure else 'ok'}"
    if fresh:
        name += "-after-reclaim"
    if trace_observer is not None:
        name += "-kernel-write"
    source = outside / (name + ".sqlite")
    lease = outside / (name + ".lock")
    lease.touch(mode=0o600, exist_ok=False)
    control = outside / "write-control"
    control.write_bytes(name.encode())
    connection = sqlite3.connect(source)
    try:
        connection.execute("CREATE TABLE fixture(mode TEXT, blocks INTEGER, outside TEXT)")
        connection.execute("CREATE TABLE pressure(body BLOB)")
        connection.execute("INSERT INTO fixture VALUES(?,?,?)", (kind, 257 if trace_observer is not None else 256 if pressure else 8, str(control)))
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
    if trace_observer is True:
        def trace_observer(pid, pidfd, private_work, deadline):
            require_unmounted_case(root, private_work)
            print(f"{name}: starting bounded observation of the verified fixture", flush=True)
            try:
                observed_errno = trace_owned_foreground(
                    pid, pidfd, private_work, deadline, root=root, lease=lease, runner=runner, kind=kind,
                )
            except Exception as exc:
                print(f"{name}: observer refused ({type(exc).__name__}); reaping remains required",
                      flush=True)
                raise
            print(f"{name}: matched write and detached; awaiting fixture exit and cleanup", flush=True)
            return observed_errno
    foreground = (
        foreground_trace_hook(operation, private_work=work, observe=trace_observer)
        if trace_observer is not None else nullcontext()
    )
    pressure_refusal = None
    with foreground as observations, (
        patch.object(operation.subprocess, "run", side_effect=tested_systemd)
        if supervised else nullcontext()
    ):
        try:
            result = operation.execute(**args)
        except artifact_retention.Refuse as exc:
            if not pressure or (trace_observer is not None and not observations):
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
        assert witness["state"] == "sqlite_full", witness
        assert witness["mode"] == kind and witness["blocked_parent_write"] is True, witness
        assert witness["blocked_outside_write"] is True, witness
        assert 0 < witness["main_bytes"] < args["max_database_bytes"], witness
        if trace_observer is None:
            assert witness["kernel_errno"] in (errno.ENOSPC, errno.EDQUOT), witness
        else:
            assert "kernel_errno" not in witness and witness["sqlite_code"] & 255 == 13, witness
            assert len(observations) == 1 and observations[0] in (errno.ENOSPC, errno.EDQUOT)
            witness["kernel_errno"] = observations[0]
        if kind == "wal":
            assert witness["wal_peak"] > 0, witness
    else:
        terminal = json.loads((work / "terminal.json").read_text())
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


def main():
    trace_foreground = len(sys.argv) == 6 and sys.argv[5] == "--trace-foreground"
    root, outside, wrapper, runner = map(Path, sys.argv[1:5])
    if len(sys.argv) != (6 if trace_foreground else 5):
        raise SystemExit("unexpected fixture qualification arguments")
    if (os.environ.get("RUNNER_ENVIRONMENT") != "github-hosted"
            or os.environ.get("GITHUB_EVENT_NAME") != "pull_request"
            or os.environ.get("GITHUB_ACTIONS") != "true" or os.geteuid() == 0):
        raise SystemExit("refusing non-disposable or privileged fixture")
    if trace_foreground:
        for kind in ("wal", "temp"):
            launch(root, outside, wrapper, runner, supervised=False, kind=kind,
                   pressure=True, trace_observer=True)
    else:
        run_matrix(root, outside, wrapper, runner)


def run_matrix(root, outside, wrapper, runner):
    for supervised in (False, True):
        for kind in ("wal", "temp"):
            for pressure, fresh in ((False, False), (True, False), (False, True)):
                launch(root, outside, wrapper, runner, supervised=supervised,
                       kind=kind, pressure=pressure, fresh=fresh)


if __name__ == "__main__":
    main()
