"""Disposable GitHub fixture only. No installed runner or recovery admission."""
from contextlib import ExitStack, closing, contextmanager
import ctypes
import errno
import hashlib
import json
import os
from pathlib import Path
import sqlite3
import subprocess
import time
from unittest.mock import patch

import bounded_rehearsal as bounded
import rehearsal_operation as operation
import rehearsal_storage_contract as storage
import supervised_failure as supervisor


@contextmanager
def hold_original_unit(unit):
    # Keep this reference on one brokered libsystemd connection. A standalone
    # busctl RefUnit call drops its reference on exit.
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
            raise OSError(-rc, "fixture system bus call refused")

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
        call(owner.encode(), b"/org/freedesktop/systemd1", b"org.freedesktop.systemd1.Manager",
             b"RefUnit", unit.encode())
        yield owner, manager
    finally:
        sd.sd_bus_unref(bus)


def pinned_populated(fd):
    fields = dict(line.split() for line in os.pread(fd, 1024, 0).splitlines())
    if fields.get(b"populated") not in (b"0", b"1"):
        raise RuntimeError("original cgroup occupancy unavailable")
    return int(fields[b"populated"])


def qualify(root, outside, wrapper, runner):
    from qualify_scoped_launches import MODE_LIMIT, REVISION, digest, reclaim_case

    name = "unit-scoped-success-witness"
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
                storage_policy=dict(abi="fc-rehearsal-storage-v1", aggregate_bytes=MODE_LIMIT,
                                    protected_root=str(outside), launcher=str(wrapper), launcher_sha256=digest(wrapper),
                                    qualified_runner_sha256=digest(runner)))
    original_run, original_prepare, original_unlink = subprocess.run, storage.prepare_report_handoff, Path.unlink
    witness = None
    launches = 0
    cuts = 0
    unit = supervisor.unit_for(work)
    expected_group = "/system.slice/" + unit
    ready = work / "output" / "witness-ready"
    release = ready.with_name("witness-release")
    staged = ready.with_name("rehearsal.json")
    canonical = work / "rehearsal.json"

    def observe(command, **kwargs):
        nonlocal launches, witness
        if command[0] != "/usr/bin/systemd-run":
            return original_run(command, **kwargs)
        if (command.count("--wait") != 1 or "--collect" not in command or "--pipe" in command
                or f"--unit={unit.removesuffix('.service')}" not in command
                or f"--property=User={os.geteuid()}" not in command
                or "--property=PrivateNetwork=yes" not in command
                or not any(x.startswith("--property=BindReadOnlyPaths=") for x in command)
                or any(f"--property=Standard{stream}=null" not in command for stream in ("Input", "Output", "Error"))):
            raise RuntimeError("fixture original launcher contract changed")
        timeout = min(kwargs.pop("timeout"), 25)
        launches += 1
        with subprocess.Popen(["/usr/bin/sudo", "-n", "--", *command], **kwargs) as process:
            deadline = time.monotonic() + 8
            while not ready.exists():
                if process.poll() is not None or time.monotonic() >= deadline:
                    raise RuntimeError("original producer never reached fixture rendezvous")
                time.sleep(0.025)
            owner, current_manager = held_manager.enter_context(hold_original_unit(unit))
            if current_manager() == owner:
                live = supervisor.properties(unit)
                invocation = live["InvocationID"]
                if live["ActiveState"] != "active" or live["ControlGroup"] != expected_group:
                    raise RuntimeError("original unit did not expose a live matching cgroup")
                groupfd = os.open("/sys/fs/cgroup" + expected_group, os.O_RDONLY | os.O_DIRECTORY | os.O_NOFOLLOW)
                try:
                    events = os.open("cgroup.events", os.O_RDONLY | os.O_NOFOLLOW, dir_fd=groupfd)
                    try:
                        info = os.fstat(groupfd)
                        identity = [info.st_dev, info.st_ino]
                        if pinned_populated(events) != 1 or supervisor.properties(unit) != live or current_manager() != owner:
                            raise RuntimeError("original unit changed before release")
                        with release.open("xb") as handle:
                            handle.write(b"release")
                        if process.wait(timeout=timeout) != 0:
                            raise RuntimeError("original supervisor did not complete successfully")
                        final = supervisor.properties(unit)
                        receipt = kwargs["stderr"]
                        receipt.seek(0)
                        content = receipt.read(16385)
                        supervisor.require_normal_exit(content, 16384)
                        prefix = ("Running as unit: " + unit + "; invocation ID: ").encode()
                        launch = [line for line in content.splitlines() if line.startswith(b"Running as unit: ")]
                        if launch != [prefix + invocation.encode()] or current_manager() != owner:
                            raise RuntimeError("successful terminal read lacks original launch identity")
                        still = os.fstat(groupfd)
                        if final["LoadState"] != "loaded" or (still.st_dev, still.st_ino) != tuple(identity):
                            raise RuntimeError("original manager or cgroup pin unavailable")
                        try:
                            populated = pinned_populated(events)
                        except (OSError, ValueError, RuntimeError) as exc:
                            raise RuntimeError("original held cgroup events unavailable after supervisor exit") from exc
                        if supervisor.properties(unit) != final or current_manager() != owner:
                            raise RuntimeError("original manager or unit changed during terminal cgroup qualification")
                        terminal = dict(manager=owner, unit=unit, invocation=final["InvocationID"],
                                        state=final["ActiveState"], job_pending=False, result=final["Result"],
                                        wait_code="exited", wait_status=int(final["ExecMainStatus"]),
                                        main_pid=int(final["MainPID"]), control_pid=int(final["ControlPID"]),
                                        cgroup=expected_group, cgroup_identity=identity, populated=populated)
                        witness = supervisor.checked_scoped_report_supervisor_witness(
                            work, invocation, hashlib.sha256(json.dumps(command, separators=(",", ":")).encode()).hexdigest(),
                            owner, identity, terminal)
                    finally:
                        os.close(events)
                finally:
                    os.close(groupfd)
            else:
                raise RuntimeError("fixture lost its original manager")
        return subprocess.CompletedProcess(command, 0)

    def fixture_intent(root_path, revision, identity, result, require_current):
        if witness is None or result["mode"] != "supervised" or result["exit_code"] != 0:
            raise RuntimeError("fixture lacks live witnessed original success")
        return original_prepare(root_path, revision, identity, dict(result, supervisor_witness=witness), require_current)

    def interrupt_staged(path, *args, **kw):
        nonlocal cuts
        if path == staged:
            before, linked = staged.stat(), canonical.stat()
            if not (before.st_dev, before.st_ino, before.st_nlink) == (linked.st_dev, linked.st_ino, 2):
                raise RuntimeError("fixture did not hit the exact durable link cut")
            cuts += 1
            raise OSError(errno.EIO, "synthetic interrupted report handoff")
        return original_unlink(path, *args, **kw)

    with ExitStack() as held_manager, patch.object(subprocess, "run", side_effect=observe), patch.object(storage, "prepare_report_handoff", side_effect=fixture_intent), patch.object(Path, "unlink", interrupt_staged):
        try:
            bounded.execute(**args)
        except bounded.Refuse:
            if cuts != 1:
                raise
        else:
            raise RuntimeError("fixture did not interrupt the report handoff")
    intent = bounded.failed_equivalent.read_record(work / "report-handoff-intent.json")
    if (witness is None or intent["result"].get("supervisor_witness") != witness
            or launches != 1 or (work / "terminal.json").exists()
            or (work / "write-scope").exists() or digest(staged) != digest(canonical)
            or digest(source) != args["source_sha256"] or control.read_bytes() != b"fixture independently protected"):
        raise RuntimeError("interrupted handoff lost original custody evidence")
    reclaim_case(root, work, supervised=True)
    print("Original supervised success and exact report interruption qualified; recovery remains unwired", flush=True)
