#!/usr/bin/env python3
"""Plan or publish prepared, fast-forward stack heads in one Git transaction."""

import argparse
import shlex
import subprocess


def git_output(*args):
    return subprocess.run(
        ["git", *args], check=True, capture_output=True, text=True
    ).stdout.strip()


def is_ancestor(ancestor, descendant):
    result = subprocess.run(
        ["git", "--no-replace-objects", "merge-base", "--is-ancestor", ancestor, descendant]
    )
    if result.returncode not in (0, 1):
        result.check_returncode()
    return result.returncode == 0


def stack_push_command(remote, branches):
    if remote.startswith("-"):
        raise ValueError("use a configured Git remote name")
    if len(git_output("remote", "get-url", "--push", "--all", remote).splitlines()) != 1:
        raise ValueError("the remote must have exactly one push destination")

    if len(branches) != len(set(branches)):
        raise ValueError("list each branch once, from parent to child")
    leases, updates = [], []
    parent = None
    for branch in branches:
        if branch.casefold() in {"main", "develop"}:
            raise ValueError(f"{branch} is a protected target, not a stack branch")
        ref = f"refs/heads/{branch}"
        tracking = f"refs/remotes/{remote}/{branch}"
        git_output("check-ref-format", ref)
        git_output("check-ref-format", tracking)
        try:
            current = git_output("rev-parse", "--verify", f"{tracking}^{{commit}}")
            prepared = git_output("rev-parse", "--verify", f"{ref}^{{commit}}")
        except subprocess.CalledProcessError as err:
            raise ValueError(f"{branch} needs a local branch and a fetched remote-tracking ref") from err

        if not is_ancestor(current, prepared):
            raise ValueError(f"{branch} is not a fast-forward of {remote}/{branch}")
        if parent is not None:
            parent_branch, parent_head = parent
            if not is_ancestor(parent_head, prepared):
                raise ValueError(f"{branch} does not contain the prepared head of {parent_branch}")
        parent = (branch, prepared)
        leases.append(f"--force-with-lease={ref}:{current}")
        updates.append(f"{prepared}:{ref}")

    return ["git", "push", "--atomic", "--no-follow-tags", *leases, "--", remote, *updates]


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--push", action="store_true", help="publish the verified plan")
    parser.add_argument("remote")
    parser.add_argument("branches", nargs="+", help="local branch names, from parent to child")
    args = parser.parse_args()

    try:
        command = stack_push_command(args.remote, args.branches)
    except (ValueError, subprocess.CalledProcessError) as err:
        detail = err.stderr.strip() if getattr(err, "stderr", None) else str(err)
        parser.exit(1, f"{detail}\n")

    print(shlex.join(command), flush=True)
    if args.push:
        return subprocess.run(command).returncode
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
