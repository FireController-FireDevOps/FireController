"""Disposable GitHub fixture only. No installed runner or recovery admission."""
from contextlib import closing
import errno
import os
from pathlib import Path
import sqlite3
import subprocess
import time
from unittest.mock import patch

import bounded_rehearsal as bounded
import supervised_failure as supervisor


def qualify(root, outside, wrapper, runner, *, observed=False):
    from qualify_scoped_launches import MODE_LIMIT, REVISION, digest, reclaim_case

    name = "unit-scoped-observed-success-witness" if observed else "unit-scoped-success-witness"
    work = root / name
    source, lease, budget, source_lease, control = (outside / (name + ext)
                                                  for ext in (".sqlite", ".lease", ".budget", ".source", ".control"))
    for path in (source, lease, budget, source_lease, control):
        path.touch(mode=0o600, exist_ok=False)
    control.write_bytes(b"fixture independently protected")
    with closing(sqlite3.connect(source)) as db:
        db.execute("CREATE TABLE fixture(mode TEXT, blocks INTEGER, outside TEXT)")
        db.execute("INSERT INTO fixture VALUES(?,?,?)", ("supervised-success-witness", 0, str(control)))
        db.commit()
    args = dict(root=root, operation=name, source=source, source_sha256=digest(source), lease=lease,
                budget_lease=budget, source_lease=source_lease, runner=runner, runner_sha256=digest(runner),
                revision=REVISION, reserve_bytes=0, max_database_bytes=8*1024**2, supervised=True,
                observe_supervised_failure=observed,
                storage_policy=dict(abi="fc-rehearsal-storage-v1", aggregate_bytes=MODE_LIMIT,
                                    protected_root=str(outside), launcher=str(wrapper), launcher_sha256=digest(wrapper),
                                    qualified_runner_sha256=digest(runner)))
    original_popen, original_wait, original_unlink = subprocess.Popen, supervisor.wait_scoped_cgroup_empty, Path.unlink
    launches = 0
    cuts = 0
    rendezvous_error = None
    ready = work / "output" / "witness-ready"
    release = ready.with_name("witness-release")
    staged = ready.with_name("rehearsal.json")
    canonical = work / "rehearsal.json"

    def launch(command, *pos, **kw):
        nonlocal launches
        if command[0] != "/usr/bin/systemd-run" or command == ["/usr/bin/systemd-run", "--version"]:
            return original_popen(command, *pos, **kw)
        lock_stat = lease.lstat()
        if observed:
            expected = supervisor.observed_command(work, lease, lock_stat, scoped_uid=os.geteuid())
        else:
            expected = supervisor.scoped_report_command(work, lease, lock_stat)
        if launches or command != expected:
            raise RuntimeError("fixture must use exactly one original scoped launch")
        launches += 1
        return original_popen(["/usr/bin/sudo", "-n", "--", *command], *pos, **kw)

    def release_fixture(process, groupfd, events, identity, invocation, deadline):
        nonlocal rendezvous_error
        try:
            give_up = min(deadline, time.monotonic() + 8)
            while not ready.exists():
                if process.poll() is not None or time.monotonic() >= give_up:
                    raise RuntimeError("original producer never reached fixture rendezvous")
                time.sleep(.025)
            if time.monotonic() >= give_up:
                raise RuntimeError("original producer never reached fixture rendezvous")
            with release.open("xb") as handle:
                handle.write(b"release")
        except (RuntimeError, OSError) as exc:
            rendezvous_error = exc
            raise
        return original_wait(process, groupfd, events, identity, invocation, deadline)

    def interrupt_staged(path, *args, **kw):
        nonlocal cuts
        if path == staged:
            before, linked = staged.stat(), canonical.stat()
            if not (before.st_dev, before.st_ino, before.st_nlink) == (linked.st_dev, linked.st_ino, 2):
                raise RuntimeError("fixture did not hit the exact durable link cut")
            cuts += 1
            raise OSError(errno.EIO, "synthetic interrupted report handoff")
        return original_unlink(path, *args, **kw)

    with patch.object(subprocess, "Popen", side_effect=launch), patch.object(supervisor, "wait_scoped_cgroup_empty", side_effect=release_fixture), patch.object(Path, "unlink", interrupt_staged):
        try:
            bounded.execute(**args)
        except bounded.Refuse:
            if cuts != 1:
                if rendezvous_error is not None:
                    raise RuntimeError(f"fixture handoff failed: {rendezvous_error}") from rendezvous_error
                raise
        else:
            raise RuntimeError("fixture did not interrupt the report handoff")
    pending = work / "report-handoff-intent.json"
    intent = bounded.failed_equivalent.read_record(pending)
    witness = intent["result"].get("supervisor_witness")
    supervisor.checked_retained_scoped_supervisor_witness(work, lease, lease.lstat(), witness)
    expected_version = 2 if observed else 1
    if witness["version"] != expected_version:
        raise RuntimeError(f"fixture requires an original v{expected_version} success witness")
    if (launches != 1 or (work / "terminal.json").exists()
            or (work / "write-scope").exists() or digest(staged) != digest(canonical)
            or digest(source) != args["source_sha256"] or control.read_bytes() != b"fixture independently protected"):
        raise RuntimeError("interrupted handoff lost original custody evidence")
    database = work / "data" / "firecontroller.sqlite"
    database_stat = database.stat()
    database_digest = digest(database)
    original = canonical.stat()
    original_digest = digest(canonical)
    recover_args = dict(root=root, operation_name=name, source_lease=source_lease,
                        budget_lease=budget, lease=lease, max_database_bytes=args["max_database_bytes"])
    # Production recovery uses retained proof only, including if the transient
    # unit has been collected. Launching or observing any supervisor is a bug.
    with (
        patch.object(subprocess, "Popen", side_effect=AssertionError("report recovery must not call a supervisor")),
        patch.object(supervisor, "observe_manager", side_effect=AssertionError("report recovery must not observe a supervisor")),
    ):
        result = bounded.recover_scoped_report(**recover_args)
        final = canonical.stat()
        terminal = bounded.failed_equivalent.read_record(work / "terminal.json")
        if (result.get("state") != "passed" or result.get("enrolled") is not False
                or terminal.get("state") != "passed"
                or pending.exists() or staged.exists() or final.st_nlink != 1
                or (original.st_dev, original.st_ino) != (final.st_dev, final.st_ino)
                or digest(canonical) != original_digest
                or terminal.get("report_sha256") != original_digest):
            raise RuntimeError("original supervised report did not settle exactly")
        recovered_database = database.stat()
        if ((recovered_database.st_dev, recovered_database.st_ino) != (database_stat.st_dev, database_stat.st_ino)
                or digest(database) != database_digest):
            raise RuntimeError("report recovery changed the retained database")
        terminal_path = work / "terminal.json"
        settled = [(path, path.stat(), digest(path)) for path in (canonical, terminal_path, database)]
        try:
            bounded.recover_scoped_report(**recover_args)
        except FileNotFoundError as exc:
            if exc.filename is None or Path(exc.filename) != pending:
                raise
        else:
            raise RuntimeError("prior report settlement credited twice")
        for path, original_stat, original_digest in settled:
            current_stat = path.stat()
            if ((current_stat.st_dev, current_stat.st_ino) != (original_stat.st_dev, original_stat.st_ino)
                    or digest(path) != original_digest):
                raise RuntimeError("rejected report replay changed the settled report, receipt or database")
    reclaim_case(root, work, supervised=True)
    if observed:
        print("Original observed-v2 success and exact report recovery after an injected handoff interruption qualified without relaunch", flush=True)
    else:
        print("Original supervised success and exact report recovery after an injected handoff interruption qualified without relaunch", flush=True)
