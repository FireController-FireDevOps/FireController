"""Private command-building candidate; a command vector is not launch proof."""
from pathlib import Path
import re


def check_foreground_lease_fd(lease_fd):
    # Match the packaged write-scope launcher's integer descriptor contract.
    if type(lease_fd) is not int or not 3 <= lease_fd <= 1048575:
        raise ValueError("foreground lease descriptor outside launcher range")


def foreground(work, *, lease_fd):
    work = Path(work)
    if not work.is_absolute() or work.resolve() != work:
        raise ValueError("canonical work and read-only leased descriptor required")
    check_foreground_lease_fd(lease_fd)
    return [str(work / "write-scope"), str(work), str(lease_fd),
            str(work / "migration-runner"), "--data-dir", str(work / "data"),
            "--report", str(work / "output" / "rehearsal.json")]


def supervised(command, *, runner_uid):
    """Adapt only the exact current pattern; preserve systemd receipt options."""
    if type(runner_uid) is not int or not 0 < runner_uid < 4294967295:
        raise ValueError("dedicated unprivileged supervised uid required")
    indices = [i for i, s in enumerate(command) if s == "/migration-runner"]
    if len(indices) != 1 or command[0] != "/usr/bin/systemd-run":
        raise ValueError("unknown supervisor launch pattern")
    pivot = indices[0]
    props, args = list(command[:pivot]), list(command[pivot + 1:])
    if (len(args) != 10 or args[:6] != ["--data-dir", "/data", "--report",
                                        "/rehearsal.json", "--lease-file", "/artifact.lease"]
            or args[6] != "--lease-device" or not args[7].isdecimal()
            or args[8] != "--lease-inode" or not args[9].isdecimal()
            or any(p.startswith(("--property=User=", "--property=BindReadOnlyPaths=")) for p in props)):
        raise ValueError("supervisor arguments have changed")
    prefix = "--property=BindPaths="
    bind = [i for i, p in enumerate(props) if p.startswith(prefix)]
    if len(bind) != 1 or not re.fullmatch(r"/[A-Za-z0-9_./-]+:/artifact\.lease", props[bind[0]][len(prefix):]):
        raise ValueError("exact read-only consumer lease bind required")
    props[bind[0]] = "--property=BindReadOnlyPaths=" + props[bind[0]][len(prefix):]
    args[3] = "/output/rehearsal.json"
    return [*props, f"--property=User={runner_uid}", "/write-scope", "/", "-",
            "/migration-runner", *args]
