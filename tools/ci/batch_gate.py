#!/usr/bin/env python3
"""Check a release candidate before develop gets it, and remember it on this machine.

`make batch-gate` runs this from a checkout with no tracked changes or untracked files. It passes when
CI's newest full run on a claude/batch-test-* branch is green for exactly this commit.
`make batch-gate-local` runs the local checks in a private detached candidate checkout and records their result.
These receipts track candidate qualification; normal deploy.py independently
requires exact successful canonical develop CI and does not read this receipt.
"""
import contextlib
import importlib.util
import json
import os
from pathlib import Path
from tempfile import TemporaryDirectory
import subprocess
import sys

from local_check_settings import batch_makefile_problem, checkout_env, git_output, make_disallowed_mode, materialize_lf, pin_commit, qualification_env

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



def clean_head(env, cwd=None, dependency_links=None):
    def git(*args):
        return git_output(*args, cwd=cwd, env=env)

    # Lowercase tags from -v mark assume-unchanged; S marks skip-worktree,
    # including paths excluded by sparse checkout. Neither can prove that
    # the local sources match HEAD. Inspect the whole index without changing it.
    entries = git("ls-files", "-v", "-z", "--full-name", "--", ":(top)").split("\0")
    if any(entry and (entry[0].islower() or entry[0] == "S") for entry in entries):
        raise SystemExit("batch gate: index contains assume-unchanged or skip-worktree paths; use a complete unflagged checkout")
    # Directory-only ignore patterns do not match symlinks. Exclude only
    # the exact untracked tool links we created and still own.
    pathspec = []
    if dependency_links:
        for name, installed in dependency_links.items():
            link = Path(cwd) / name
            if (not link.is_symlink() or link.readlink() != installed
                    or git("ls-files", "--", ":(top,literal)" + name)):
                raise SystemExit("batch gate: private dependency link changed; nothing recorded")
        pathspec = ["--", ":(top)", *(":(top,exclude,literal)" + name for name in dependency_links)]
    if git("status", "--porcelain", "--untracked-files=all", *pathspec):
        raise SystemExit("batch gate: tracked changes or untracked files exist; commit or remove them first, so the gate covers one exact commit")
    return pin_commit("HEAD", cwd=cwd, env=env)


def hosted_run(commit):
    spec = importlib.util.spec_from_file_location("fc_exact_ci_proof", Path(__file__).with_name("exact-ci-proof.py"))
    proof = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(proof)
    try:
        return proof.exact_batch_push(commit, proof.github_reader())
    except (OSError, subprocess.SubprocessError, ValueError, TypeError, KeyError, AttributeError) as error:
        return False, "GitHub could not be read: %s" % error




@contextlib.contextmanager
def private_checkout(commit, env):
    """Own one detached candidate checkout, retaining only installed tools."""
    source = Path.cwd()
    with TemporaryDirectory(prefix="fc-batch-gate-") as directory:
        checkout = Path(directory) / "checkout"
        try:
            subprocess.run(["git", "worktree", "add", "--detach", "--no-checkout",
                            str(checkout), commit], cwd=source, env=env, check=True,
                           stdout=subprocess.DEVNULL)
            materialize_lf(commit, checkout, env)
            if clean_head(env, cwd=checkout) != commit:
                raise SystemExit("batch gate: private checkout did not materialize the exact commit")
            dependency_links = {}
            for name in ("node_modules", "webapp/node_modules"):
                installed, target = source / name, checkout / name
                if (installed.is_dir() and target.parent.is_dir() and not target.parent.is_symlink()
                        and not target.exists() and not target.is_symlink()):
                    target.symlink_to(installed, target_is_directory=True)
                    dependency_links[name] = installed
            yield checkout, dependency_links
        finally:
            # Only this uniquely-created private worktree is disposable; the
            # caller's checkout and installed dependencies remain untouched.
            if (checkout / ".git").is_file():
                subprocess.run(["git", "worktree", "remove", "--force", str(checkout)],
                               cwd=source, env=env, check=True)


def qualify_local(commit, env):
    # Local checks require the Unix machine-lock implementation; hosted proof
    # remains independently portable. Own one existing lock/runner turn for
    # this qualification so recursive Make checks reuse it and cannot leave a
    # nested separately-owned session behind when this gate is canceled.
    import machine_lock

    # Keep checkout cleanup outside the machine turn: its exit waits for
    # nested independently-owned phase watchdogs before releasing the lease.
    # No private source may be removed while one of those workloads drains.
    with contextlib.ExitStack() as private:
        with machine_lock.held("batch-gate-local " + commit) as turn:
            interrupted = (turn if turn is not None else private).enter_context(
                machine_lock._record_cancellation())
            # Admission may have consumed the external runner and installed
            # the actual holder identity. Preserve the already-sanitized
            # qualification environment and only refresh these custody keys.
            env = dict(env)
            for name in (machine_lock.ENV_RUNNER, machine_lock.ENV_HOLDER):
                if name in os.environ:
                    env[name] = os.environ[name]
                else:
                    env.pop(name, None)
            if interrupted() is not None:
                return 128 + interrupted()
            checkout, dependency_links = private.enter_context(private_checkout(commit, env))
            for target in LOCAL_TARGETS:
                if interrupted() is not None:
                    return 128 + interrupted()
                if problem := batch_makefile_problem(env, cwd=checkout):
                    print("batch gate:", problem, file=sys.stderr)
                    return 1
                if turn is None and machine_lock._inherited(machine_lock.lock_path()):
                    # If an ancestor already owns the machine turn, use its
                    # phase watchdog rather than relying on this gate to
                    # drain an external holder's lease on exit.
                    code = machine_lock.run_held(["make", "-C", str(checkout), target], env=env)
                else:
                    code = machine_lock.run_group(["make", target], interrupted, cwd=checkout, env=env)
                if code:
                    print("batch gate failed at", target, "for", commit, file=sys.stderr)
                    return code
            if problem := batch_makefile_problem(env, cwd=checkout):
                print("batch gate:", problem, file=sys.stderr)
                return 1
            if clean_head(env, cwd=checkout, dependency_links=dependency_links) != commit:
                raise SystemExit("batch gate: private checkout moved to another commit; nothing recorded")
        return 128 + interrupted() if interrupted() is not None else 0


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
    if argv:
        # Keep the caller's original hygiene requirements, then qualify an
        # independent detached checkout that cannot follow a caller ref move.
        if problem := batch_makefile_problem(env):
            print("batch gate:", problem, file=sys.stderr)
            return 1
        status = qualify_local(commit, env)
        if status:
            return status
    if clean_head(env) != commit:
        raise SystemExit("batch gate: the checkout moved to another commit during the run; nothing recorded")
    record(commit)
    print("batch gate passed for", commit)
    return 0


if __name__ == "__main__":
    raise SystemExit(main(sys.argv[1:]))
