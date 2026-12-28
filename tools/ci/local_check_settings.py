#!/usr/bin/env python3
"""Local check inputs: immutable comparisons and inherited execution settings.

A focused local invocation still permits explicit package, toolchain and
worker selection. An exact batch qualification uses committed Make coverage
and deadlines, with no inherited Make or Go options that can skip work.
These policies never select or relax mandatory hosted checks.
"""
import argparse
import contextlib
import os
from pathlib import Path
import re
import subprocess
import sys

PUSH_BASE = "origin/develop"
ZERO = "0" * 40
ENV_RUNNER = "HEAVY_JOB_RUNNER"
MAKE_OPTIONS = (
    "MAKE", "MAKEFILES", "MAKEFLAGS", "GNUMAKEFLAGS", "MAKEOVERRIDES", "MFLAGS",
)
COVERAGE_OPTIONS = (
    "RACE_BASE", "PREDEPLOY_SLOW_SECONDS", "GO_TEST_PACKAGES", "GO_TEST_RUN",
    "GO_TEST_SHARDS", "GO_TEST_SHARD", "GO_TEST_TIMEOUT",
)


def checkout_env():
    # Hooks and other Git callers may point at a different index or checkout.
    env = {k: v for k, v in os.environ.items() if not k.startswith("GIT_")}
    # A local replacement ref can otherwise change the tree behind an exact
    # commit ID. Inspect and qualify the genuine object, regardless of caller.
    env["GIT_NO_REPLACE_OBJECTS"] = "1"
    return env


def qualification_env():
    env = checkout_env()
    for name in (*MAKE_OPTIONS, *COVERAGE_OPTIONS):
        env.pop(name, None)
    # Also disables persisted go env -w test filters.
    env.update(GOFLAGS="", GOENV="off")
    return env



def batch_makefile_problem(env, cwd=None):
    """Only the committed Makefile may be selected, including by submakes."""
    try:
        # Inspect actual directory entries: on a case-insensitive filesystem,
        # probing Path("makefile").exists() also finds the real Makefile.
        root = Path.cwd() if cwd is None else Path(cwd)
        names = {entry.name for entry in root.iterdir()}
        alternate = sorted(name for name in names
                           if name != "Makefile" and name.casefold() in ("gnumakefile", "makefile"))
        if alternate:
            return "alternate default Makefile present: " + ", ".join(alternate)
        makefile = root / "Makefile"
        if ("Makefile" not in names or not makefile.is_file() or makefile.is_symlink()
                or git_output("ls-tree", "--name-only", "HEAD", "--", "Makefile", cwd=cwd, env=env) != "Makefile"):
            return "the committed regular Makefile is required"
    except (OSError, subprocess.CalledProcessError):
        return "the committed Makefile could not be verified"
    return None


def runner_env():
    # A process already admitted by the optional heavy-work runner must not
    # enter that same queue again. Do not remove this setting before admission.
    return {k: v for k, v in os.environ.items() if k != ENV_RUNNER}


@contextlib.contextmanager
def consumed_runner():
    previous = os.environ.pop(ENV_RUNNER)
    try:
        yield
    finally:
        os.environ[ENV_RUNNER] = previous


def race_flag(race):
    # The explicit test/list mode overrides ambient GOFLAGS, including -race.
    return "-race" if race else "-race=false"


def git_output(*args, cwd=None, env=None):
    return subprocess.run(["git", *args], cwd=cwd, env=env, check=True, capture_output=True, text=True).stdout.strip()


def pin_commit(ref, cwd=None, env=None):
    """Resolve once to a commit object; never interpret a ref as an option."""
    return git_output("rev-parse", "--verify", "--end-of-options", ref + "^{commit}", cwd=cwd, env=env)


def format_base(ref="", head="HEAD", cwd=None):
    if ref:
        return pin_commit(ref, cwd)
    return git_output("merge-base", pin_commit(head, cwd), PUSH_BASE, cwd=cwd)


def push_base(remote, local, cwd=None):
    if remote != ZERO:
        try:
            return pin_commit(remote, cwd)
        except subprocess.CalledProcessError:
            pass
    return format_base(head=local, cwd=cwd)


def materialize_lf(commit, cwd=None, env=None):
    """Check the complete committed tree, not inherited EOL/sparse settings."""
    subprocess.run(["git", "-c", "core.autocrlf=false", "-c", "core.eol=lf",
                    "read-tree", "--reset", "-u", "--no-sparse-checkout", commit],
                   cwd=cwd, env=env, check=True)


def isolated_format(source, checkout, commit, base):
    """Use the pinned private commit and its own Git metadata for formatting."""
    # Git calling hooks may export a foreign index, worktree, or repository.
    local = set(git_output("rev-parse", "--local-env-vars").split())
    env = {k: v for k, v in os.environ.items() if k not in local}
    env["GIT_NO_REPLACE_OBJECTS"] = "1"
    materialize_lf(commit, checkout, env)
    if git_output("rev-parse", "HEAD", cwd=checkout, env=env) != commit:
        raise ValueError("private formatter checkout changed commit")
    # Keep the committed formatter config, reusing installed tools only.
    for name in ("node_modules", "webapp/node_modules"):
        installed, target = source / name, checkout / name
        if (installed.is_dir() and target.parent.is_dir() and not target.parent.is_symlink()
                and not target.exists() and not target.is_symlink()):
            target.symlink_to(installed, target_is_directory=True)
    env.update(PRE_PUSH_COMMITTED="1", PRE_PUSH_CHECKOUT_ONLY="")
    return subprocess.run([str(source / "tools/ci/pre-push-check.sh"), base],
                          cwd=checkout, env=env).returncode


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


def main(argv=None):
    parser = argparse.ArgumentParser(description=__doc__)
    sub = parser.add_subparsers(dest="command", required=True)
    for name in ("pin", "format-base"):
        p = sub.add_parser(name)
        p.add_argument("ref")
    push = sub.add_parser("push-base")
    push.add_argument("remote")
    push.add_argument("local")
    isolated = sub.add_parser("isolated-format")
    isolated.add_argument("source", type=Path)
    isolated.add_argument("checkout", type=Path)
    isolated.add_argument("commit")
    isolated.add_argument("base")
    args = parser.parse_args(argv)
    try:
        if args.command == "pin":
            print(pin_commit(args.ref))
        elif args.command == "format-base":
            print(format_base(args.ref))
        elif args.command == "push-base":
            print(push_base(args.remote, args.local))
        else:
            return isolated_format(args.source, args.checkout, args.commit, args.base)
    except (OSError, subprocess.CalledProcessError, ValueError) as error:
        print("local checks: " + str(error), file=sys.stderr)
        return 1
    return 0


if __name__ == "__main__":
    sys.exit(main())
