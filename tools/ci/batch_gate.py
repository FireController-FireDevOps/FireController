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
import re
import subprocess
import sys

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


def checkout_env():
    # Hooks and other Git callers may point at a different index or checkout.
    return {k: v for k, v in os.environ.items() if not k.startswith("GIT_")}


def clean_head():
    def git(*args):
        return subprocess.run(["git", *args], env=checkout_env(), check=True, capture_output=True, text=True).stdout.strip()

    # Lowercase tags from -v mark assume-unchanged; S marks skip-worktree,
    # including paths excluded by sparse checkout. Neither can prove that
    # the local sources match HEAD. Inspect the whole index without changing it.
    entries = git("ls-files", "-v", "-z", "--full-name", "--", ":(top)").split("\0")
    if any(entry and (entry[0].islower() or entry[0] == "S") for entry in entries):
        raise SystemExit("batch gate: index contains assume-unchanged or skip-worktree paths; use a complete unflagged checkout")
    if git("status", "--porcelain", "--untracked-files=all"):
        raise SystemExit("batch gate: tracked changes or untracked files exist; commit or remove them first, so the gate covers one exact commit")
    return git("rev-parse", "HEAD")


def hosted_run(commit):
    spec = importlib.util.spec_from_file_location("fc_exact_ci_proof", Path(__file__).with_name("exact-ci-proof.py"))
    proof = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(proof)
    try:
        return proof.exact_batch_push(commit, proof.github_reader())
    except (OSError, subprocess.SubprocessError, ValueError, TypeError, KeyError) as error:
        return False, "GitHub could not be read: %s" % error



def make_disallowed_mode(flags):
    """Recognize inherited GNU Make modes that do not prove recipe success."""
    # MAKEFLAGS/GNUMAKEFLAGS use blank-separated words with backslash escapes.
    # The first compact group may omit its leading dash. Variables and values
    # following '--', and attached option arguments, are not short flags.
    words = [re.sub(r"\\(.)", r"\1", word)
             for word in re.findall(r"(?:\\.|[^\s\\])+", flags)]
    if not words:
        return None
    if not words[0].startswith("-") and "=" not in words[0]:
        words[0] = "-" + words[0]
    argument_options = {
        "directory", "eval", "file", "makefile", "include-dir",
        "old-file", "assume-old", "what-if", "new-file", "assume-new",
        "jobserver-auth", "jobserver-fds", "jobserver-style",
    }
    long_modes = {
        "ignore-errors": "ignore-errors",
        "dry-run": "dry-run",
        "just-print": "dry-run",
        "recon": "dry-run",
        "touch": "touch",
    }
    short_modes = {"i": "ignore-errors", "n": "dry-run", "t": "touch"}
    skip_argument = False
    for word in words:
        if skip_argument:
            skip_argument = False
            continue
        if word == "--":
            break
        if word.startswith("--"):
            name, equals, _ = word[2:].partition("=")
            # GNU getopt accepts unambiguous long-option abbreviations.
            for option, mode in long_modes.items():
                if len(name) >= 2 and option.startswith(name):
                    return mode
            skip_argument = not equals and name in argument_options
        elif word.startswith("-"):
            for index, letter in enumerate(word[1:], 1):
                if letter in short_modes:
                    return short_modes[letter]
                if letter in "CEfIoW":
                    skip_argument = index == len(word) - 1
                    break  # required argument: attached remainder or next word
                if letter in "jlO":
                    break  # optional argument, if any, is attached
    return None


def main(argv):
    if argv not in ([], ["--local"]):
        raise SystemExit("usage: batch_gate.py [--local]")
    if argv:
        for name in ("MAKEFLAGS", "GNUMAKEFLAGS"):
            if mode := make_disallowed_mode(os.environ.get(name, "")):
                print("batch gate: refusing inherited Make", mode, "mode in", name, file=sys.stderr)
                return 1
    commit = clean_head()
    if not argv:
        green, detail = hosted_run(commit)
        print("batch gate:", detail, file=sys.stdout if green else sys.stderr)
        if not green:
            return 1
    # Run top-level targets with the committed recipes. Ambient makefiles
    # or options can substitute recipes or suppress their failures even if
    # the caller did not request an explicit dry run or ignore-errors mode.
    env = checkout_env()
    # Keep worker and scratch-space settings, but take coverage and deadlines
    # from the checked-out Makefile, including its branch-specific race base.
    for name in ("MAKEFILES", "MAKEFLAGS", "GNUMAKEFLAGS", "MAKEOVERRIDES", "MFLAGS",
                 "RACE_BASE", "PREDEPLOY_SLOW_SECONDS", "GO_TEST_PACKAGES", "GO_TEST_RUN",
                 "GO_TEST_SHARDS", "GO_TEST_SHARD", "GO_TEST_TIMEOUT"):
        env.pop(name, None)
    # -short and -skip can suppress the budget proof, even via go env -w.
    env.update(GOFLAGS="", GOENV="off")
    for target in LOCAL_TARGETS if argv else ():
        code = subprocess.run([env.get("MAKE", "make"), target], env=env).returncode
        if code:
            print("batch gate failed at", target, "for", commit, file=sys.stderr)
            return code
    if clean_head() != commit:
        raise SystemExit("batch gate: the checkout moved to another commit during the run; nothing recorded")
    record(commit)
    print("batch gate passed for", commit)
    return 0


if __name__ == "__main__":
    raise SystemExit(main(sys.argv[1:]))
