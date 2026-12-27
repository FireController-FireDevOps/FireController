#!/usr/bin/env python3
"""Check a release candidate before develop gets it, and remember it on this machine.

`make batch-gate` runs this from a checkout with no tracked changes or untracked files. It passes when
CI's newest full run on a claude/batch-test-* branch is green for exactly this commit.
`make batch-gate-local` runs the local checks instead and records their result.
These receipts track candidate qualification; normal deploy.py independently
requires exact successful canonical develop CI and does not read this receipt.
"""
import contextlib
import importlib.util
import json
import os
from pathlib import Path
import subprocess
import sys

from local_check_settings import batch_makefile_problem, checkout_env, git_output, make_disallowed_mode, pin_commit, qualification_env

LOCAL_TARGETS = ("check-predeploy", "build", "browser-smoke")
KEEP = 40  # bound the local candidate qualification history


def receipt():
    return Path.home() / ".local/state/firecontroller/batch-gate.json"


def passed():
    """Commits whose gate passed here, newest first; none when nothing readable is recorded."""
    try:
        commits = json.loads(receipt().read_text())
    except (OSError, ValueError):
        return []
    return [c for c in commits if isinstance(c, str)] if isinstance(commits, list) else []


@contextlib.contextmanager
def receipt_lock(path):
    """Unconditional stable-file lock, independent of optional heavy-work gates."""
    with path.open("a+b") as handle:
        if os.name == "nt":
            # A byte-range lock on a stable file also works on the originally
            # portable hosted-gate command when run from native Windows.
            # The region may extend beyond the end of the empty lock file.
            import msvcrt
            handle.seek(0)
            msvcrt.locking(handle.fileno(), msvcrt.LK_LOCK, 1)
            try:
                yield
            finally:
                handle.seek(0)
                msvcrt.locking(handle.fileno(), msvcrt.LK_UNLCK, 1)
        else:
            # Same advisory primitive as the Linux/macOS machine lock.
            import fcntl
            fcntl.flock(handle, fcntl.LOCK_EX)
            yield


def record(commit):
    path = receipt()
    path.parent.mkdir(parents=True, exist_ok=True)
    # Lock a stable sibling, not the atomically replaced receipt inode. The
    # receipt is user-wide, so independent checkout processes must serialize
    # this whole read-modify-replace even when the heavy-work lock is disabled.
    lock = path.with_name(path.name + ".lock")
    with receipt_lock(lock):
        temporary = path.with_name(path.name + ".%d.tmp" % os.getpid())
        try:
            temporary.write_text(json.dumps([commit, *(c for c in passed() if c != commit)][:KEEP]))
            os.replace(temporary, path)
        finally:
            temporary.unlink(missing_ok=True)



def clean_head(env):
    def git(*args):
        return git_output(*args, env=env)

    # Lowercase tags from -v mark assume-unchanged; S marks skip-worktree,
    # including paths excluded by sparse checkout. Neither can prove that
    # the local sources match HEAD. Inspect the whole index without changing it.
    entries = git("ls-files", "-v", "-z", "--full-name", "--", ":(top)").split("\0")
    if any(entry and (entry[0].islower() or entry[0] == "S") for entry in entries):
        raise SystemExit("batch gate: index contains assume-unchanged or skip-worktree paths; use a complete unflagged checkout")
    if git("status", "--porcelain", "--untracked-files=all"):
        raise SystemExit("batch gate: tracked changes or untracked files exist; commit or remove them first, so the gate covers one exact commit")
    return pin_commit("HEAD", env=env)


def hosted_run(commit):
    spec = importlib.util.spec_from_file_location("fc_exact_ci_proof", Path(__file__).with_name("exact-ci-proof.py"))
    proof = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(proof)
    try:
        return proof.exact_batch_push(commit, proof.github_reader())
    except (OSError, subprocess.SubprocessError, ValueError, TypeError, KeyError) as error:
        return False, "GitHub could not be read: %s" % error




def main(argv):
    if argv not in ([], ["--local"]):
        raise SystemExit("usage: batch_gate.py [--local]")
    if argv:
        for name in ("MAKEFLAGS", "GNUMAKEFLAGS"):
            if mode := make_disallowed_mode(os.environ.get(name, "")):
                print("batch gate: refusing inherited Make", mode, "mode in", name, file=sys.stderr)
                return 1
    # Resolve inherited settings once for this qualification. The final
    # source check reuses them, but still rereads HEAD and index.
    env = qualification_env() if argv else checkout_env()
    commit = clean_head(env)
    if not argv:
        green, detail = hosted_run(commit)
        print("batch gate:", detail, file=sys.stdout if green else sys.stderr)
        if not green:
            return 1
    # Run top-level targets with the committed recipes. Ambient makefiles
    # or options can substitute recipes or suppress their failures even if
    # the caller did not request an explicit dry run or ignore-errors mode.
    for target in LOCAL_TARGETS if argv else ():
        if problem := batch_makefile_problem(env):
            print("batch gate:", problem, file=sys.stderr)
            return 1
        code = subprocess.run(["make", target], env=env).returncode
        if code:
            print("batch gate failed at", target, "for", commit, file=sys.stderr)
            return code
    if argv and (problem := batch_makefile_problem(env)):
        print("batch gate:", problem, file=sys.stderr)
        return 1
    if clean_head(env) != commit:
        raise SystemExit("batch gate: the checkout moved to another commit during the run; nothing recorded")
    record(commit)
    print("batch gate passed for", commit)
    return 0


if __name__ == "__main__":
    raise SystemExit(main(sys.argv[1:]))
