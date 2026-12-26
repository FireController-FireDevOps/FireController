#!/usr/bin/env python3
"""Queue heavy local work (full test runs, pre-deploy checks, deploys) on one machine.

Several agents often share one development machine. Running two race suites or
a race suite and a deploy build at once starves both, and deadline-bound tests
then fail for reasons that have nothing to do with the change under test.
Heavy entry points take one user-wide exclusive lock and wait for it; the
holder is printed while waiting. See tools/ci/README.md#machine-lock.

    python3 tools/ci/machine_lock.py run -- make check-predeploy-steps
    python3 tools/ci/machine_lock.py status

Nested heavy steps started under the holder (for example go-tests.py inside
`make check-predeploy`) reuse its lock instead of waiting on themselves. CI
(CI=true) never takes the lock. FIRECONTROLLER_MACHINE_LOCK=off disables it.

HEAVY_JOB_RUNNER may name a command that this machine runs heavy work through,
for example to share one turn with other projects. It is optional and is taken
before this lock, never after it, so the two cannot block each other.
"""
import contextlib
import ctypes
import fcntl
import json
import os
import shlex
import shutil
import signal
import subprocess
import sys
import time
from pathlib import Path

ENV_HOLDER = "FIRECONTROLLER_MACHINE_LOCK_HOLDER"
ENV_SWITCH = "FIRECONTROLLER_MACHINE_LOCK"
ENV_PATH = "FIRECONTROLLER_MACHINE_LOCK_PATH"
ENV_RUNNER = "HEAVY_JOB_RUNNER"
REPORT_SECONDS = 60


def lock_path():
    configured = os.environ.get(ENV_PATH, "").strip()
    if configured:
        return Path(configured).resolve()
    cache = os.environ.get("XDG_CACHE_HOME", "").strip() or str(Path.home() / ".cache")
    return (Path(cache) / "firecontroller" / "heavy-work.lock").resolve()


def disabled():
    return os.environ.get("CI", "").lower() == "true" or os.environ.get(ENV_SWITCH, "").lower() == "off"


def _ancestors():
    pid, seen = os.getpid(), set()
    while pid > 1 and pid not in seen:
        seen.add(pid)
        try:
            stat = Path(f"/proc/{pid}/stat").read_text()
        except OSError:
            break
        pid = int(stat[stat.rindex(")") + 2:].split()[1])
    return seen


def _inherited(path):
    """True when an ancestor process holds this exact lock file."""
    value = os.environ.get(ENV_HOLDER, "")
    holder, _, held = value.partition(":")
    if not holder.isdigit() or held != str(path):
        return False
    return int(holder) in _ancestors()


def _describe(meta):
    try:
        info = json.loads(meta.read_text())
    except (OSError, ValueError):
        return "holder unknown (no metadata yet)"
    return "pid {pid} since {started} in {cwd}: {command}".format(**{k: info.get(k, "?") for k in ("pid", "started", "cwd", "command")})


def _runner():
    """The machine's own heavy-work command as a list, or None to go without one."""
    prefix = shlex.split(os.environ.get(ENV_RUNNER, ""))
    if not prefix or disabled() or _inherited(lock_path()):
        return None
    if not shutil.which(prefix[0]):
        print(f"{ENV_RUNNER} names a command that is not here ({prefix[0]}); continuing without it", file=sys.stderr, flush=True)
        return None
    return prefix


def enter_runner(command):
    """Restart this program under the machine's heavy-work command, if there is one."""
    prefix = _runner()
    if prefix:
        # Cleared for the restarted program, so nested steps do not queue again.
        os.execvpe(prefix[0], [*prefix, *command], {k: v for k, v in os.environ.items() if k != ENV_RUNNER})


def _end_with_parent():
    """A killed holder must not leave its place in the queue behind (Linux only)."""
    with contextlib.suppress(AttributeError, OSError):
        ctypes.CDLL(None).prctl(1, signal.SIGTERM)


@contextlib.contextmanager
def _runner_turn():
    """Keep a turn while this process does the work itself, as deploy.py does."""
    prefix = _runner()
    if not prefix:
        yield
        return
    with subprocess.Popen([*prefix, "sh", "-c", "echo ready; exec cat"], stdin=subprocess.PIPE, stdout=subprocess.PIPE,
                          preexec_fn=_end_with_parent) as turn:
        if turn.stdout.readline() != b"ready\n":
            raise SystemExit(turn.wait() or 1)
        previous = os.environ.pop(ENV_RUNNER)
        try:
            yield
        finally:
            os.environ[ENV_RUNNER] = previous
            turn.stdin.close()


@contextlib.contextmanager
def held(label, out=sys.stderr, *, turn=True):
    """Hold the machine lock for the duration of the block, waiting as long as needed.

    turn=False is for a moment's read: it excludes other holders without
    queueing for the machine's heavy-work command."""
    path = lock_path()
    if disabled() or _inherited(path):
        yield
        return
    with _runner_turn() if turn else contextlib.nullcontext(), _locked(path, label, out):
        yield


@contextlib.contextmanager
def _locked(path, label, out):
    path.parent.mkdir(parents=True, exist_ok=True)
    meta = path.with_suffix(".json")
    with open(path, "a+") as handle:
        try:
            fcntl.flock(handle, fcntl.LOCK_EX | fcntl.LOCK_NB)
        except BlockingIOError:
            started = time.monotonic()
            print(f"machine lock busy, waiting: {_describe(meta)}", file=out, flush=True)
            while True:
                try:
                    fcntl.flock(handle, fcntl.LOCK_EX | fcntl.LOCK_NB)
                    break
                except BlockingIOError:
                    time.sleep(2)
                    waited = int(time.monotonic() - started)
                    if waited and waited % REPORT_SECONDS < 2:
                        print(f"machine lock still busy after {waited}s: {_describe(meta)}", file=out, flush=True)
            print(f"machine lock acquired after {int(time.monotonic() - started)}s", file=out, flush=True)
        info = {"pid": os.getpid(), "started": time.strftime("%Y-%m-%dT%H:%M:%SZ", time.gmtime()), "cwd": os.getcwd(), "command": label}
        temp = meta.with_suffix(".json.tmp")
        temp.write_text(json.dumps(info) + "\n")
        temp.replace(meta)
        previous = os.environ.get(ENV_HOLDER)
        os.environ[ENV_HOLDER] = f"{os.getpid()}:{path}"
        try:
            yield
        finally:
            if previous is None:
                os.environ.pop(ENV_HOLDER, None)
            else:
                os.environ[ENV_HOLDER] = previous
            with contextlib.suppress(OSError):
                if json.loads(meta.read_text()).get("pid") == os.getpid():
                    meta.unlink()


def main(argv):
    if argv[:1] == ["status"]:
        path = lock_path()
        meta = path.with_suffix(".json")
        with open(path, "a+") if path.parent.exists() else contextlib.nullcontext() as handle:
            if handle is None:
                print("free")
                return 0
            try:
                fcntl.flock(handle, fcntl.LOCK_EX | fcntl.LOCK_NB)
                print("free")
            except BlockingIOError:
                print("held: " + _describe(meta))
        return 0
    if argv[:1] != ["run"] or "--" not in argv or argv.index("--") + 1 >= len(argv):
        print(__doc__, file=sys.stderr)
        return 2
    command = argv[argv.index("--") + 1:]
    enter_runner([sys.executable, os.path.abspath(__file__), *argv])
    with held(" ".join(command)):
        return subprocess.run(command).returncode


if __name__ == "__main__":
    sys.exit(main(sys.argv[1:]))
