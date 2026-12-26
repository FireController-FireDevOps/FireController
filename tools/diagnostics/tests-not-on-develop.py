#!/usr/bin/env python3
"""List tests in a ref, or added by a stack slice, that develop does not have.

Tests are matched by name. See README.md in this folder for use and limits.
"""

import re
import subprocess
import sys

PATTERN = (
    r"^func (Test|Fuzz)[A-Za-z0-9_]*\(|^[[:blank:]]*(async )?def test_"
    r"|^\s*(it|test)(\.each\(.*\)[[:blank:]]*|\.skipIf\(.*\)[[:blank:]]*)?\("
)
# Go/Python names and supported single-line JS test call forms. Resolve the
# modifier argument boundary separately; a string or nested call can itself
# contain the apparent ")(" boundary and must not be mistaken for a title.
NAME = re.compile(r"^func (\w+)\(|^\s*(?:async )?def (test_\w*)")
JS_CALL = re.compile(r"^\s*(?:it|test)(?:\.(each|skipIf))?\(")


def quoted_end(line, start):
    """Find a single-line quoted literal's end, keeping raw escape spelling."""
    quote = line[start]
    index = start + 1
    while index < len(line):
        if line[index] == "\\":
            index += 2
        elif line[index] == quote:
            return index
        else:
            index += 1
    return None


def modifier_end(line, start):
    """Find the matching modifier ')' without consuming quoted delimiters."""
    closing = {"(": ")", "[": "]", "{": "}"}
    stack = [")"]
    while start < len(line):
        char = line[start]
        if char in "'\"`":
            end = quoted_end(line, start)
            if end is None:
                return None
            start = end + 1
            continue
        if line.startswith("/*", start):
            end = line.find("*/", start + 2)
            if end == -1:
                return None
            start = end + 2
            continue
        if line.startswith("//", start):
            return None
        if char in closing:
            stack.append(closing[char])
        elif char in closing.values():
            if char != stack.pop():
                return None
            if not stack:
                return start
        start += 1
    return None


def js_name(line):
    match = JS_CALL.match(line)
    if match is None:
        return None
    start = match.end()
    if match[1]:
        end = modifier_end(line, start)
        if end is None:
            return None
        suffix = line[end + 1:].lstrip(" \t")
        if not suffix.startswith("("):
            return None
        title = suffix[1:].lstrip(" \t")
    else:
        title = line[start:].lstrip(" \t")
    if not title or title[0] not in "'\"`":
        return None
    end = quoted_end(title, 0)
    return title[1:end] if end is not None and end > 1 else None


# Pathspecs are rooted at the selected repository, not the caller's cwd.
FILES = tuple(":(top,glob)**/" + pattern for pattern in ("*_test.go", "*.py", "*.test.ts", "*.test.tsx"))


def git(*args, allowed=(0,)):
    result = subprocess.run(["git", *args], capture_output=True, text=True)
    if result.returncode not in allowed:
        sys.exit(f"git {args[0]} failed: {result.stderr.strip()}")
    return result.stdout


def names(ref):
    git("rev-parse", "--verify", "--quiet", ref + "^{commit}")
    # git grep exits 1 when nothing matches.
    output = git("grep", "--no-color", "--no-line-number", "--no-column", "-hE", PATTERN, ref, "--", *FILES, allowed=(0, 1))
    found = set()
    for line in output.splitlines():
        match = NAME.search(line)
        name = (match[1] or match[2]) if match else js_name(line)
        if name:
            found.add(name)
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
