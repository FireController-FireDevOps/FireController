#!/usr/bin/env python3
"""Fail a stack or main PR that adds content which was never on develop.

Every change lands on develop first; stack and main PRs are slices of it.
A slice may carry develop code that develop later changed (a later
reconciliation PR brings that in line), and small review fixes. It may not
carry new code that never reached develop.

The check collects every line develop ever added since it left the PR base
(``git log -p BASE..DEVELOP``) plus develop's current tree, then counts the
PR's added lines that appear in neither. Short or punctuation-only lines are
ignored. More than ``--allowance`` such lines fails, listing the worst files.
"""
import argparse
import collections
import subprocess
import sys

MIN_SIGNIFICANT = 8


def git(*args):
    return subprocess.run(["git", *args], check=True, capture_output=True).stdout


def significant(line):
    text = line.strip()
    return len(text) >= MIN_SIGNIFICANT and any(c.isalnum() for c in text)


def added_lines(patch):
    """Yield (path, text) for each added line of a unified diff."""
    path = None
    for raw in patch.splitlines():
        if raw.startswith(b"+++ "):
            target = raw[4:].decode("utf-8", "replace")
            path = None if target == "/dev/null" else target[2:] if target.startswith("b/") else target
        elif raw.startswith(b"+") and path is not None:
            yield path, raw[1:].decode("utf-8", "replace")


def develop_lines(base, develop):
    known = set()
    history = git("log", "-p", "--no-color", "--no-ext-diff", "--format=", f"{base}..{develop}")
    for _, text in added_lines(history):
        if significant(text):
            known.add(text.strip())
    for path in git("ls-tree", "-r", "-z", "--name-only", develop).split(b"\0"):
        if not path:
            continue
        try:
            blob = git("show", develop + ":" + path.decode("utf-8", "surrogateescape"))
        except subprocess.CalledProcessError:
            continue
        if b"\0" in blob[:8000]:
            continue  # binary
        for line in blob.decode("utf-8", "replace").splitlines():
            if significant(line):
                known.add(line.strip())
    return known


def main(argv=None):
    parser = argparse.ArgumentParser(description=__doc__.splitlines()[0])
    parser.add_argument("--base", required=True, help="PR base commit")
    parser.add_argument("--head", required=True, help="PR head commit")
    parser.add_argument("--develop", required=True, help="develop commit")
    parser.add_argument("--allowance", type=int, default=150, help="lines allowed for review fixes")
    args = parser.parse_args(argv)
    fork = git("merge-base", args.base, args.head).decode().strip()
    patch = git("diff", "--no-color", "--no-ext-diff", "--no-renames", fork, args.head)
    known = develop_lines(fork, args.develop)
    missing = collections.Counter()
    for path, text in added_lines(patch):
        if significant(text) and text.strip() not in known:
            missing[path] += 1
    total = sum(missing.values())
    print(f"{total} added line(s) not found on develop (allowance {args.allowance}).")
    for path, count in missing.most_common(15):
        print(f"  {count:5d}  {path}")
    if total > args.allowance:
        print("This PR carries content that never reached develop. Land it on develop first; "
              "stack and main PRs are slices of develop.", file=sys.stderr)
        return 1
    return 0


if __name__ == "__main__":
    sys.exit(main())
