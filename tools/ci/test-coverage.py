#!/usr/bin/env python3
"""Fail when a Python test file in the repository is not run by CI.

CI runs Python tests through `unittest discover -s DIR -p PATTERN` lines in
the Makefile and the workflows. A test file no such line reaches never runs,
however green CI is. A file that must not run in CI goes on the skip list,
one `path  reason` line each, so every exception is named and explained.

Go and webapp tests are run whole-tree by their own runners and are not
checked here.
"""
from __future__ import annotations

import argparse
import fnmatch
import re
import subprocess
import sys
from pathlib import Path, PurePosixPath

ROOT = Path(__file__).resolve().parents[2]
SKIPS = 'tools/ci/test-coverage-skips.txt'
RUNNERS = ('Makefile', '.github/workflows/*.yml')
TEST_FILE = re.compile(r'(^|/)test_[^/]*\.py$')
# Matches both `discover -s DIR -p 'PAT'` and the list form
# `"discover", "-s", "DIR", "-p", "PAT"` used inside python -c.
DISCOVER = re.compile(r'''discover['",\s]+-s['",\s]+([^'",\s]+)['",\s]+-p['",\s]+([^'",\s]+)''')


def tracked(root: Path) -> list[str]:
    out = subprocess.run(['git', 'ls-files', '-z'], cwd=root, check=True, capture_output=True).stdout
    return [p for p in out.decode().split('\0') if p]


def discover_lines(root: Path, files: list[str]) -> list[tuple[str, str]]:
    found = []
    for path in files:
        if not any(fnmatch.fnmatch(path, glob) for glob in RUNNERS):
            continue
        text = (root / path).read_text(encoding='utf-8')
        executable = "\n".join(line for line in text.splitlines() if not line.lstrip().startswith('#'))
        found.extend((m.group(1).rstrip('/'), m.group(2)) for m in DISCOVER.finditer(executable))
    return found


def covered(path: str, lines: list[tuple[str, str]]) -> bool:
    # unittest discovery only descends into packages; every test file here
    # sits directly in its start folder, so a nested file counts as missed.
    p = PurePosixPath(path)
    return any(str(p.parent) == start and fnmatch.fnmatchcase(p.name, pattern) for start, pattern in lines)


def read_skips(root: Path) -> tuple[dict[str, str], list[str]]:
    skips, problems = {}, []
    file = root / SKIPS
    if not file.exists():
        return skips, problems
    for number, raw in enumerate(file.read_text(encoding='utf-8').splitlines(), 1):
        line = raw.strip()
        if not line or line.startswith('#'):
            continue
        path, _, reason = line.partition(' ')
        if not reason.strip():
            problems.append(f'{SKIPS}:{number}: {path} needs a reason after the path')
        skips[path] = reason.strip()
    return skips, problems


def check(root: Path) -> list[str]:
    files = tracked(root)
    lines = discover_lines(root, files)
    tests = sorted(p for p in files if TEST_FILE.search(p))
    skips, problems = read_skips(root)
    for path in tests:
        runs = covered(path, lines)
        if not runs and path not in skips:
            problems.append(f'{path} is not run by CI: add it to a unittest discover line, or to {SKIPS} with a reason')
        if runs and path in skips:
            problems.append(f'{path} is run by CI but still listed in {SKIPS}: remove the entry')
    for path in sorted(set(skips) - set(tests)):
        problems.append(f'{SKIPS} lists {path}, which is not a tracked test file: remove the entry')
    return problems


def main(argv: list[str]) -> int:
    parser = argparse.ArgumentParser(description=__doc__.splitlines()[0])
    parser.add_argument('--root', type=Path, default=ROOT)
    args = parser.parse_args(argv)
    problems = check(args.root)
    for problem in problems:
        print(problem, file=sys.stderr)
    return 1 if problems else 0


if __name__ == '__main__':
    sys.exit(main(sys.argv[1:]))
