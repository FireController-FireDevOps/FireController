"""GitHub-hosted disposable VM qualification, not the installed runner proof."""
from contextlib import nullcontext
import errno
import hashlib
import json
import os
from pathlib import Path
import shutil
import sqlite3
import subprocess
import sys
from unittest.mock import patch

import artifact_retention
import rehearsal_operation as operation


REVISION = "a" * 40
MODE_LIMIT = 48 * 1024**2


def digest(path):
    return hashlib.sha256(path.read_bytes()).hexdigest()


def launch(root, outside, wrapper, runner, *, supervised, kind, pressure, fresh=False):
    name = f"{'unit' if supervised else 'fg'}-{kind}-{'full' if pressure else 'ok'}"
    if fresh:
        name += "-after-reclaim"
    source = outside / (name + ".sqlite")
    lease = outside / (name + ".lock")
    lease.touch(mode=0o600, exist_ok=False)
    control = outside / "write-control"
    control.write_bytes(name.encode())
    connection = sqlite3.connect(source)
    try:
        connection.execute("CREATE TABLE fixture(mode TEXT, blocks INTEGER, outside TEXT)")
        connection.execute("CREATE TABLE pressure(body BLOB)")
        connection.execute("INSERT INTO fixture VALUES(?,?,?)", (kind, 256 if pressure else 8, str(control)))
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
    def tested_systemd(command, **kwargs):
        command = list(command)
        if command[0] == "/usr/bin/systemd-run":
            assert f"--property=User={os.geteuid()}" in command
            assert "--property=PrivateNetwork=yes" in command
            assert any(x.startswith("--property=BindReadOnlyPaths=") for x in command)
            command = ["/usr/bin/sudo", "-n", "--", *command]
        return real_run(command, **kwargs)

    work = root / name
    with patch.object(operation.subprocess, "run", side_effect=tested_systemd) if supervised else nullcontext():
        try:
            result = operation.execute(**args)
        except artifact_retention.Refuse:
            if not pressure:
                raise
        else:
            assert not pressure, result
            assert result["state"] == "passed" and result["enrolled"] is False
    if pressure:
        assert not (work / "terminal.json").exists()
        assert not (work / "rehearsal.json").exists()
        assert not (work / "prepared-successor.json").exists()
        raw = (work / "output" / "full-observed").read_bytes().split(b"\n", 1)[0]
        witness = json.loads(raw)
        assert witness["state"] == "sqlite_full", witness
        assert witness["mode"] == kind and witness["blocked_parent_write"] is True, witness
        assert witness["blocked_outside_write"] is True, witness
        assert 0 < witness["main_bytes"] < args["max_database_bytes"], witness
        assert witness["kernel_errno"] in (errno.ENOSPC, errno.EDQUOT), witness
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
    print(json.dumps(dict(case=name, proof=witness), sort_keys=True), flush=True)
    # Remove only the case named above on the already-admitted isolated mount.
    shutil.rmtree(work)


def main():
    root, outside, wrapper, runner = map(Path, sys.argv[1:])
    if (os.environ.get("RUNNER_ENVIRONMENT") != "github-hosted"
            or os.environ.get("GITHUB_EVENT_NAME") != "pull_request"
            or os.environ.get("GITHUB_ACTIONS") != "true" or os.geteuid() == 0):
        raise SystemExit("refusing non-disposable or privileged fixture")
    for supervised in (False, True):
        for kind in ("wal", "temp"):
            for pressure in (False, True):
                launch(root, outside, wrapper, runner, supervised=supervised,
                       kind=kind, pressure=pressure)


if __name__ == "__main__":
    main()
