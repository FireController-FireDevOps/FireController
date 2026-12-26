#!/usr/bin/env python3
"""List tests in a ref, or added by a stack slice, that develop does not have.

Tests are matched by name. See README.md in this folder for use and limits.
"""

import re
import subprocess
import sys

PATTERN = (
    r"^func (Test|Fuzz)[A-Za-z0-9_]*\(|^[[:blank:]]*(async )?def test_"
    r"|^\s*(it|test)(\.each\(.*\)|\.skipIf\(.*\))?\("
)
# Keep raw title spelling while scanning an escaped character as one unit.
# A matching quote ends the literal only when it is not escaped.
NAME = re.compile(
    r"func (\w+)\(|def (test_\w+)|(?:it|test)(?:\.\w+\(.*?\))?\([ \t]*(['\"`])((?:\\[^\r\n]|(?!\3)[^\\\r\n])+)\3"
)
FILES = ("*_test.go", "*.py", "*.test.ts", "*.test.tsx")


def git(*args, allowed=(0,)):
    result = subprocess.run(["git", *args], capture_output=True, text=True)
    if result.returncode not in allowed:
        sys.exit(f"git {args[0]} failed: {result.stderr.strip()}")
    return result.stdout


def names(ref):
    git("rev-parse", "--verify", "--quiet", ref + "^{commit}")
    # git grep exits 1 when nothing matches.
    output = git("grep", "--no-color", "-hE", PATTERN, ref, "--", *FILES, allowed=(0, 1))
    found = set()
    for line in output.splitlines():
        match = NAME.search(line)
        if match:
            found.add(match[1] or match[2] or match[4])
    return found


def main(refs):
    refs = refs or ["origin/main"]
    develop = names("origin/develop")
    if len(refs) == 1:
        added = [(refs[0], names(refs[0]))]
    else:
        added = [
            (head, names(head) - names(git("merge-base", base, head).strip()))
            for base, head in zip(refs, refs[1:])
        ]
    for head, tests in added:
        missing = sorted(tests - develop)
        print(f"{head}: {len(tests)} tests, {len(missing)} not on develop")
        for name in missing:
            print("  " + name)


if __name__ == "__main__":
    main(sys.argv[1:])
