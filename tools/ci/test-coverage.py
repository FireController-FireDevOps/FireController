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
import ast
import fnmatch
import re
import shlex
import subprocess
import sys
from pathlib import Path, PurePosixPath

ROOT = Path(__file__).resolve().parents[2]
SKIPS = 'tools/ci/test-coverage-skips.txt'
TEST_FILE = re.compile(r'(^|/)test_[^/]*\.py$')


def tracked(root: Path) -> list[str]:
    out = subprocess.run(['git', 'ls-files', '-z'], cwd=root, check=True, capture_output=True).stdout
    return [p for p in out.decode().split('\0') if p]


# CI currently uses literal make goals, optionally through its source-failure
# wrapper, and the root Makefile's simple named prerequisites and recursive
# recipes. Unknown or dynamic goal expressions are not coverage evidence.
GOAL = re.compile(r'^[A-Za-z0-9_.][A-Za-z0-9_.-]*$')
ASSIGNMENT = re.compile(r'^[A-Za-z_][A-Za-z0-9_]*=')
RUN = re.compile(r'^(\s*)(?:-\s+)?run:\s*(.*)$')
MAKE_RULE = re.compile(r'^([A-Za-z0-9_. -]+):(?!=)(.*)$')
SIMPLE_VAR = re.compile(r'^([A-Za-z_][A-Za-z0-9_]*)\s*(?::=|\?=|=)\s*([A-Za-z0-9_. $()\t-]+)$')
VAR = re.compile(r'\$\(([A-Za-z_][A-Za-z0-9_]*)\)')


def workflow_commands(text: str) -> list[str]:
    """Extract inline and indented run steps; names/comments are not commands."""
    lines = text.splitlines()
    commands = []
    i = 0
    while i < len(lines):
        match = RUN.match(lines[i])
        i += 1
        if not match:
            continue
        indent, value = len(match.group(1)), match.group(2).strip()
        if lines[i - 1].lstrip().startswith("-"):
            indent += 2
        if value.startswith(('|', '>')):
            block = []
            while i < len(lines):
                line = lines[i]
                if line.strip() and len(line) - len(line.lstrip()) <= indent:
                    break
                i += 1
                if line.strip() and not line.lstrip().startswith('#'):
                    block.append(line.strip())
            commands.append((' ' if value.startswith('>') else '\n').join(block))
        elif value and not value.startswith('#'):
            # Conventional single-quoted YAML inline strings are common.
            # Keep their shell command text, including inner quoted arguments.
            if value[0] in "\"'" and value[-1] == value[0]:
                value = value[1:-1]
            commands.append(value)
    return commands


def make_goals(command: str, recursive: bool = False) -> set[str]:
    """Recognize literal named targets only in actual make command positions."""
    goals = set()
    # The repository's conventional continuation joins do not alter targets.
    for line in command.replace('\\\n', ' ').splitlines():
        if line.lstrip().startswith('#'):
            continue
        try:
            lex = shlex.shlex(line.lstrip('@+-'), posix=True, punctuation_chars=';&|')
            lex.whitespace_split = True
            tokens = list(lex)
        except ValueError:
            continue
        # Find shell command starts, not mentions inside echo/printf strings.
        segments = [[]]
        for token in tokens:
            if token in (';', '&&', '||', '|', '&'):
                segments.append([])
            else:
                segments[-1].append(token)
        for words in segments:
            while words and (ASSIGNMENT.match(words[0]) or words[0] in ('env', 'then', 'do')):
                words.pop(0)
            if recursive and words and words[0] == '$(CHECK_MACHINE_LOCK)':
                words.pop(0)
            if words and words[0] in ('python', 'python3') and 'tools/ci/unless-source-failed.py' in words and '--' in words:
                words = words[words.index('--') + 1:]
            if not words or words[0] not in ('make', 'gmake', '$(MAKE)', '${MAKE}'):
                continue
            # Options such as -C/-f could select a different Makefile; do not
            # claim root coverage from one. Unknown options fail closed.
            args = words[1:]
            if any(arg.startswith('-') for arg in args):
                continue
            for word in args:
                if ASSIGNMENT.match(word):
                    continue
                if not GOAL.fullmatch(word):
                    break
                goals.add(word)
    return goals


def make_recipes(text: str) -> tuple[dict[str, set[str]], dict[str, list[str]]]:
    dependencies: dict[str, set[str]] = {}
    recipes: dict[str, list[str]] = {}
    variables: dict[str, str] = {}
    current: list[str] = []
    for line in text.replace('\\\n', ' ').splitlines():
        if line.startswith('\t'):
            if not line.lstrip().startswith('#'):
                for target in current:
                    recipes.setdefault(target, []).append(line.strip())
            continue
        line = line.split('#', 1)[0].rstrip()
        if not line.strip():
            continue
        current = []
        variable = SIMPLE_VAR.fullmatch(line)
        if variable:
            variables[variable.group(1)] = variable.group(2)
            continue
        rule = MAKE_RULE.fullmatch(line)
        if not rule:
            continue
        targets, prereqs = rule.groups()
        current = [target for target in targets.split() if GOAL.fullmatch(target) and not target.startswith('.')]
        # Support declared simple variable prerequisites, not evaluated Make
        # functions or shell expressions. Inline recipes follow a semicolon.
        prereqs, sep, inline = prereqs.partition(';')
        for _ in range(8):
            expanded = VAR.sub(lambda m: variables.get(m.group(1), m.group(0)), prereqs)
            if expanded == prereqs:
                break
            prereqs = expanded
        for target in current:
            dependencies.setdefault(target, set()).update(p for p in prereqs.split() if GOAL.fullmatch(p))
            if sep and inline.strip():
                recipes.setdefault(target, []).append(inline.strip())
    return dependencies, recipes


def discovery_args(words: list[str]) -> list[tuple[str, str]]:
    """Only the supported complete discovery invocation covers a file."""
    if len(words) == 7 and words[:4] == ['-m', 'unittest', 'discover', '-s'] and words[5] == '-p':
        return [(words[4].rstrip('/'), words[6])]
    return []


def python_list_discovery(source: str) -> list[tuple[str, str]]:
    """Recognize direct subprocess.run([...]) statements in a Python command."""
    try:
        tree = ast.parse(source)
    except SyntaxError:
        return []
    found = []
    for statement in tree.body:
        if not isinstance(statement, (ast.Expr, ast.Assign)):
            continue
        value = statement.value
        # The deploy fixture retains its subprocess return code explicitly.
        if isinstance(value, ast.Attribute) and value.attr == 'returncode':
            value = value.value
        if (not isinstance(value, ast.Call) or not isinstance(value.func, ast.Attribute)
                or not isinstance(value.func.value, ast.Name) or value.func.value.id != 'subprocess'
                or value.func.attr != 'run' or not value.args or not isinstance(value.args[0], ast.List)):
            continue
        items = value.args[0].elts
        if (not items or not isinstance(items[0], ast.Attribute) or items[0].attr != 'executable'
                or not isinstance(items[0].value, ast.Name) or items[0].value.id != 'sys'
                or not all(isinstance(item, ast.Constant) and isinstance(item.value, str) for item in items[1:])):
            continue
        found.extend(discovery_args([item.value for item in items[1:]]))
    return found


def shell_segments(line: str) -> list[str]:
    """Split conventional shell command separators outside quotes/escapes."""
    segments = []
    start = 0
    quote = None
    escaped = False
    for i, char in enumerate(line):
        if escaped:
            escaped = False
            continue
        if char == '\\' and quote != "'":
            escaped = True
            continue
        if quote:
            if char == quote:
                quote = None
            continue
        if char in "\"'":
            quote = char
        elif char in ';&|':
            segments.append(line[start:i])
            start = i + 1
        elif char == '#' and (i == start or line[i - 1].isspace()):
            return [*segments, line[start:i]]
    return [*segments, line[start:]]


def discovery_commands(command: str) -> list[tuple[str, str]]:
    """Find literal executable discovery commands, not printed examples."""
    found = []
    for line in command.replace('\\\n', ' ').splitlines():
        for segment in shell_segments(line.lstrip('@+-')):
            try:
                words = shlex.split(segment)
            except ValueError:
                continue
            while words and (ASSIGNMENT.match(words[0]) or words[0] in ('env', 'then', 'do')):
                words.pop(0)
            if not words or words[0] not in ('python', 'python3'):
                continue
            args = words[1:]
            while args and args[0] in ('-B', '-I', '-u', '-E', '-s', '-S'):
                args = args[1:]
            if args[:2] == ['tools/ci/unless-source-failed.py', '--'] and args[2:3] in (['python'], ['python3']):
                args = args[3:]
                while args and args[0] in ('-B', '-I', '-u', '-E', '-s', '-S'):
                    args = args[1:]
            if len(args) == 2 and args[0] == '-c':
                found.extend(python_list_discovery(args[1]))
            else:
                found.extend(discovery_args(args))
    return found


def discover_lines(root: Path, files: list[str]) -> list[tuple[str, str]]:
    commands = []
    for path in files:
        if fnmatch.fnmatch(path, '.github/workflows/*.yml'):
            commands.extend(workflow_commands((root / path).read_text(encoding='utf-8')))
    if 'Makefile' in files:
        deps, recipes = make_recipes((root / 'Makefile').read_text(encoding='utf-8'))
        pending = set().union(*(make_goals(command) for command in commands))
        visited = set()
        while pending:
            target = pending.pop()
            if target in visited:
                continue
            visited.add(target)
            pending.update(deps.get(target, ()))
            for command in recipes.get(target, ()):
                commands.append(command)
                pending.update(make_goals(command, recursive=True))
    return [pair for command in commands for pair in discovery_commands(command)]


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
