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
import os
import re
import shlex
import subprocess
import sys
from pathlib import Path, PurePosixPath

ROOT = Path(__file__).resolve().parents[2]
SKIPS = 'tools/ci/test-coverage-skips.txt'
TEST_FILE = re.compile(r'(^|/)test_[^/]*\.py$')


def tracked(root: Path) -> list[str]:
    # Git hooks and caller shells can carry a different repository's index,
    # worktree and configuration. This proof is for the specified checkout.
    env = {key: value for key, value in os.environ.items() if not key.startswith('GIT_')}
    out = subprocess.run(['git', 'ls-files', '-z'], cwd=root, env=env, check=True, capture_output=True).stdout
    return [p for p in out.decode().split('\0') if p]


# CI currently uses literal make goals, optionally through its source-failure
# wrapper, and the root Makefile's simple named prerequisites and recursive
# recipes. Unknown or dynamic goal expressions are not coverage evidence.
GOAL = re.compile(r'^[A-Za-z0-9_.][A-Za-z0-9_.-]*$')
ASSIGNMENT = re.compile(r'^[A-Za-z_][A-Za-z0-9_]*=')
RUN = re.compile(r'^(\s*)(?:-\s+)?run:\s*(.*)$')
WORKING_DIRECTORY = re.compile(r"""^(\s*)(-\s+)?(?:working-directory|'working-directory'|"working-directory"):\s*(.*)$""")
STEP = re.compile(r'^\s*-\s+')
MAKE_VAR = re.compile(r'^\s*([A-Za-z_][A-Za-z0-9_]*)\s*(:::=|::=|:=|\+=|\?=|!=|=)\s*(.*)$')
SIMPLE_VAR_VALUE = re.compile(r'^[A-Za-z0-9_. $()\t-]*$')
VAR = re.compile(r'\$\(([A-Za-z_][A-Za-z0-9_]*)\)')


def nonroot_workflow_steps(lines: list[str]) -> set[int]:
    """Exclude steps with non-root cwd, and unsupported inherited cwd defaults.

    This deliberately does not resolve YAML expressions or overrides. A
    non-root working directory outside a simple step mapping (e.g. workflow
    or job defaults) makes the whole workflow unsuitable as root-cwd proof.
    """
    excluded = set()

    def indent(line: str) -> int:
        return len(line) - len(line.lstrip())

    for i, line in enumerate(lines):
        if not line.strip() or line.lstrip().startswith('#'):
            continue
        match = WORKING_DIRECTORY.match(line)
        if not match:
            # A flow-style/default mapping may also carry a working directory.
            if re.search(r"""(?:working-directory|'working-directory'|"working-directory")\s*:""", line):
                return set(range(len(lines)))
            continue
        try:
            if shlex.split(match.group(3), comments=True) in (['.'], ['./']):
                continue
        except ValueError:
            pass
        start = i
        if not match.group(2):
            # A normal step key is a sibling of run/name/uses, two spaces
            # inside its sequence marker. The key may follow the run block.
            level = indent(line)
            start -= 1
            while start >= 0 and (not lines[start].strip() or lines[start].lstrip().startswith('#')
                                  or indent(lines[start]) >= level):
                start -= 1
            if start < 0 or indent(lines[start]) != level - 2 or not STEP.match(lines[start]):
                return set(range(len(lines)))
        end = start + 1
        while end < len(lines) and (not lines[end].strip() or lines[end].lstrip().startswith('#')
                                    or indent(lines[end]) > indent(lines[start])):
            end += 1
        excluded.update(range(start, end))
    return excluded


def direct_step_run(lines: list[str], index: int) -> bool:
    """Recognize a direct run key of a job's steps sequence, if not disabled.

    These workflows use simple block-style jobs and two-space step keys.
    Nested mappings (env/with/defaults), arbitrary lists, flow-style
    mappings and other unsupported shapes are not execution evidence.
    """
    def indent(line: str) -> int:
        return len(line) - len(line.lstrip())

    def parent(child: int) -> int | None:
        level = indent(lines[child])
        for prior in range(child - 1, -1, -1):
            line = lines[prior]
            if line.strip() and not line.lstrip().startswith('#') and indent(line) < level:
                return prior
        return None

    def key(line: str, name: str) -> bool:
        return re.fullmatch(r' *' + re.escape(name) + r': *(?:#.*)?', line) is not None

    if lines[index].lstrip().startswith('-'):
        step = index
    else:
        step = parent(index)
        if step is None or not STEP.match(lines[step]) or indent(lines[index]) != indent(lines[step]) + 2:
            return False
    steps = parent(step)
    if steps is None or not key(lines[steps], 'steps'):
        return False
    job = parent(steps)
    if job is None or re.fullmatch(r' *[A-Za-z0-9_-]+: *(?:#.*)?', lines[job]) is None:
        return False
    jobs = parent(job)
    if jobs is None or indent(lines[jobs]) != 0 or not key(lines[jobs], 'jobs'):
        return False

    def shell_default(scope: int | None) -> str | None:
        # Only defaults.run.shell applies here. Never borrow a sibling job's
        # defaults or mistake shell-like text inside a script for metadata.
        for i, line in enumerate(lines):
            if not re.match(r''' *['"]?defaults['"]? *:''', line) or parent(i) != scope:
                continue
            for j in range(i, len(lines)):
                entry = lines[j].strip()
                if not entry or entry.startswith('#'):
                    continue
                if j != i and indent(lines[j]) <= indent(line):
                    break
                match = re.match(r'''['"]?shell['"]? *: *(.*)''', entry)
                if match:
                    return match[1]
                # Flow mappings are outside the supported block grammar.
                if '{' in entry and re.search(r'''['"]?shell['"]? *:''', entry):
                    return ''
        return None

    def yaml_scalar(value: str) -> str:
        # Strip YAML scalar quotes only, not expression-internal quotes.
        scalar = re.split(r'\s+#', value, maxsplit=1)[0].strip()
        if len(scalar) >= 2 and scalar[0] in ("'", '"') and scalar[-1] == scalar[0]:
            scalar = scalar[1:-1].strip()
        return scalar

    def field(start: int, name: str) -> str | None:
        is_step = start == step
        level = indent(lines[start])
        child_level = level + 2 if is_step else indent(lines[steps])
        for i in range(start if is_step else start + 1, len(lines)):
            line = lines[i]
            if not line.strip() or line.lstrip().startswith('#'):
                continue
            if i != start and indent(line) <= level:
                break
            if i == start:
                entry = re.sub(r'^ *- +', '', line)
            elif indent(line) == child_level:
                entry = line.strip()
            else:
                continue
            match = re.fullmatch(rf'''['"]?{name}['"]? *: *(.*)''', entry)
            if not match:
                continue
            value = match[1]
            if re.fullmatch(r'[|>][+-]? *(?:#.*)?', value):
                block = []
                for body in lines[i + 1:]:
                    if body.strip() and indent(body) <= child_level:
                        break
                    block.append(body.strip())
                value = ' '.join(block)
            return value
        return None

    for start in (job, step):
        condition = yaml_scalar(field(start, 'if') or '')
        if re.fullmatch(r'false|\$\{\{\s*false\s*\}\}', condition, re.IGNORECASE):
            return False
    shell = field(step, 'shell')
    if shell is None:
        shell = shell_default(job)
    if shell is None:
        shell = shell_default(None)
    if shell is None:
        return True
    # A custom shell can inspect the temporary file without running it
    # (e.g. bash -n {0}). Only credit ordinary executing shell templates.
    shell = yaml_scalar(shell)
    return shell in ('bash', 'sh', 'cmd', 'pwsh', 'powershell') or re.fullmatch(
        r'(?:/usr/bin/|/bin/)?(?:ba)?sh(?:\s+(?:--noprofile|--norc|-[eux]+|-[eux]*o\s+pipefail))*'
        r'\s+\{0\}', shell) is not None


def workflow_commands(text: str) -> list[str]:
    """Extract root-directory inline and indented run steps, not names/comments."""
    lines = text.splitlines()
    excluded = nonroot_workflow_steps(lines)
    commands = []
    i = 0
    while i < len(lines):
        match = RUN.match(lines[i]) if i not in excluded else None
        if match and not direct_step_run(lines, i):
            match = None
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


def python_arguments(words: list[str]) -> list[str] | None:
    if not words or words[0] not in ('python', 'python3'):
        return None
    args = words[1:]
    while args and args[0] in ('-B', '-I', '-u', '-E', '-s', '-S'):
        args = args[1:]
    return args


def unwrap_command(words: list[str]) -> list[str]:
    # The wrapper must be the script Python executes, not a later argument.
    args = python_arguments(words)
    if args and args[:2] == ['tools/ci/unless-source-failed.py', '--']:
        return args[2:]
    return words


def segment_make_goals(segment: str, recursive: bool) -> set[str]:
    """Recognize one literal make invocation, with no shell evaluation."""
    try:
        words = shlex.split(segment)
    except ValueError:
        return set()
    # Make environment overrides can affect conditional variables, just as
    # command-line assignments alter the prerequisites Make actually selects.
    # Neither is interpreted by this narrow root-Makefile proof grammar.
    if words and (ASSIGNMENT.match(words[0]) or words[0] == 'env'):
        return set()
    if recursive and words and words[0] == '$(CHECK_MACHINE_LOCK)':
        words.pop(0)
    words = unwrap_command(words)
    if not words or words[0] not in ('make', 'gmake', '$(MAKE)', '${MAKE}'):
        return set()
    # Options such as -C/-f could select a different Makefile; do not
    # claim root coverage from one. Unknown options fail closed.
    args = words[1:]
    if any(arg.startswith('-') for arg in args):
        return set()
    goals = set()
    for word in args:
        if not GOAL.fullmatch(word):
            return set()
        goals.add(word)
    return goals


def make_invocations(command: str, recursive: bool = False) -> list[frozenset[str]]:
    """Keep each literal invocation's requested goals separate for MAKECMDGOALS."""
    return [frozenset(goals) for segment in shell_segments(command)
            if (goals := segment_make_goals(segment, recursive))]


def expand_make_value(value: str, variables: dict[str, str], resolving: frozenset[str] = frozenset()) -> str | None:
    """Expand only known simple Make variables; unresolved expressions prove nothing."""
    if not SIMPLE_VAR_VALUE.fullmatch(value):
        return None

    def replacement(match: re.Match) -> str:
        name = match.group(1)
        if name in resolving or name not in variables:
            return '$'
        expanded = expand_make_value(variables[name], variables, resolving | {name})
        return expanded if expanded is not None else '$'

    expanded = VAR.sub(replacement, value)
    return expanded if not any(char in expanded for char in '$()') else None


def make_condition(line: str, goals: frozenset[str]) -> bool | None:
    """Support literal equality and the repository's exact literal-goal filter."""
    match = re.fullmatch(r'(ifeq|ifneq)\s+\(([A-Za-z0-9_.-]*),([A-Za-z0-9_.-]*)\)', line)
    if match:
        equal = match.group(2) == match.group(3)
    else:
        match = re.fullmatch(
            r'(ifeq|ifneq)\s+\(\$\(filter ([A-Za-z0-9_.-]+),\$\(MAKECMDGOALS\)\),\)', line)
        if not match:
            return None
        equal = match.group(2) not in goals
    return equal if match.group(1) == 'ifeq' else not equal


def make_recipes(text: str, goals: frozenset[str], existing: set[str]) -> tuple[dict[str, set[str]], dict[str, list[str]]]:
    dependencies: dict[str, set[str]] = {}
    recipes: dict[str, list[str]] = {}
    variables: dict[str, str] = {}
    defined: set[str] = set()
    phony: set[str] = set()
    current: list[str] = []
    started_recipe = False
    conditions: list[tuple[bool, bool, bool]] = []
    active = True
    for line in text.replace('\\\n', ' ').splitlines():
        if line.startswith('\t'):
            if active:
                for target in current:
                    if not started_recipe:
                        # In ordinary rules a later recipe replaces an earlier
                        # recipe for the same target; prerequisites accumulate.
                        recipes[target] = []
                    recipes.setdefault(target, []).append(line.strip())
                started_recipe = True
            continue
        line = line.split('#', 1)[0].strip()
        if not line:
            continue
        current = []
        started_recipe = False

        directive = line.split(None, 1)[0]
        if directive in ('ifeq', 'ifneq', 'ifdef', 'ifndef'):
            result = make_condition(line, goals) if active else False
            if result is None:
                # We cannot prove which rules or assignments an unknown
                # conditional supplies/replaces in this invocation.
                return {}, {}
            conditions.append((active, result, False))
            active = active and result
            continue
        if directive == 'else':
            if line != 'else' or not conditions or conditions[-1][2]:
                return {}, {}
            parent, result, _ = conditions[-1]
            conditions[-1] = (parent, result, True)
            active = parent and not result
            continue
        if directive == 'endif':
            if line != 'endif' or not conditions:
                return {}, {}
            parent, _, _ = conditions.pop()
            active = parent
            continue
        if not active:
            continue

        variable = MAKE_VAR.fullmatch(line)
        if variable:
            name, operator, value = variable.groups()
            # These affect how Make invokes recipes, even if never referenced.
            if name in ('MAKECMDGOALS', 'SHELL', 'MAKE', 'MAKEFLAGS', 'GNUMAKEFLAGS',
                        'MAKEFILES', 'MAKEOVERRIDES', 'MFLAGS', 'PATH', 'VPATH', 'BASH_ENV', 'ENV'):
                return {}, {}
            # Conditional assignment tests whether a variable was defined,
            # even if its value is empty or unsupported. Simply expanded
            # values capture the current definitions now; recursive ones
            # retain their expression until a rule is read.
            if operator != '?=' or name not in defined:
                defined.add(name)
                if operator in (':=', '::='):
                    expanded = expand_make_value(value, variables)
                    variables.pop(name, None)
                    if expanded is not None:
                        variables[name] = expanded
                elif operator in ('=', '?=') and SIMPLE_VAR_VALUE.fullmatch(value):
                    variables[name] = value
                else:
                    variables.pop(name, None)
            continue

        targets, colon, prereqs = line.partition(':')
        if not colon or directive in ('include', '-include', 'sinclude', 'define', 'endef',
                                       'override', 'export', 'unexport', 'private', 'vpath'):
            # Includes, define/eval and other directives could supply
            # different rules or alter how recipes run.
            return {}, {}
        targets = expand_make_value(targets, variables)
        if targets is None or not targets.split():
            return {}, {}
        target_names = targets.split()
        if any(not GOAL.fullmatch(target) for target in target_names):
            return {}, {}
        if target_names != ['.PHONY'] and any(target.startswith('.') for target in target_names):
            return {}, {}
        current = target_names
        prereqs, sep, inline = prereqs.partition(';')
        halves = [expand_make_value(part, variables) for part in prereqs.split('|')]
        if len(halves) > 2 or any(part is None for part in halves):
            return {}, {}
        prereqs = ' | '.join(halves)
        # Order-only prerequisites use a literal separator. Reject the
        # entire invocation if any other prerequisite is unsupported.
        if any(not GOAL.fullmatch(prereq) and prereq != '|' for prereq in prereqs.split()):
            return {}, {}
        if current == ['.PHONY']:
            phony.update(prereqs.split())
            current = []
            continue
        for target in current:
            dependencies.setdefault(target, set()).update(p for p in prereqs.split() if p != '|')
            # A semicolon supplies a recipe even when its command is empty.
            if sep:
                recipes[target] = [inline.strip()]
                started_recipe = True
    # Make can skip an existing target as up to date. Its prerequisites
    # still run, and a phony declaration may follow the recipe.
    for target in existing - phony:
        recipes.pop(target, None)
    return (dependencies, recipes) if not conditions else ({}, {})


def make_coverage_commands(text: str, commands: list[str], existing: set[str]) -> list[str]:
    """Traverse prerequisites under each invocation; recursive Make starts a new one."""
    pending = {goals for command in commands for goals in make_invocations(command)}
    visited_invocations: set[frozenset[str]] = set()
    found = []
    while pending:
        goals = pending.pop()
        if goals in visited_invocations:
            continue
        visited_invocations.add(goals)
        dependencies, recipes = make_recipes(text, goals, existing)
        targets = set(goals)
        visited_targets = set()
        while targets:
            target = targets.pop()
            if target in visited_targets:
                continue
            visited_targets.add(target)
            targets.update(dependencies.get(target, ()))
            for command in recipes.get(target, ()):
                found.append(command)
                pending.update(make_invocations(command, recursive=True))
    return found


def discovery_args(words: list[str]) -> list[tuple[str, str]]:
    """Only the supported complete discovery invocation covers a file."""
    if len(words) == 7 and words[:4] == ['-m', 'unittest', 'discover', '-s'] and words[5] == '-p':
        directory = PurePosixPath(words[4])
        if words[4] and not directory.is_absolute() and '..' not in directory.parts:
            return [(str(directory), words[6])]
    return []


def python_list_discovery(source: str) -> list[tuple[str, str]]:
    """Recognize complete supported Python wrappers, not merely later calls.

    The small AST grammar is intentionally fail closed: unknown statements,
    control flow, rebinding, cwd/environment changes or early exit may mean a
    visually present discovery never runs in the repository root.
    """
    try:
        tree = ast.parse(source)
    except SyntaxError:
        return []
    # Imports may be grouped or ordered differently; no aliases or other
    # modules can be interpreted safely by this coverage proof.
    imports = set()
    body = list(tree.body)
    while body and isinstance(body[0], ast.Import):
        for alias in body.pop(0).names:
            if alias.asname is not None or alias.name not in ('os', 'subprocess', 'sys', 'tempfile'):
                return []
            imports.add(alias.name)
    if not {'subprocess', 'sys'} <= imports:
        return []

    found = []
    for statement in body:
        if not isinstance(statement, (ast.Expr, ast.Assign)):
            continue
        value = statement.value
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
        # Ignore only the validated discovery argv when comparing executable
        # shape. Everything around it must still match the supported wrapper.
        value.args[0] = ast.parse('[DISCOVERY]', mode='eval').body
    if len(found) != 1:
        return []
    templates = [
        'subprocess.run([DISCOVERY])',
        'code = subprocess.run([DISCOVERY]).returncode; sys.exit(code)',
    ]
    if {'os', 'tempfile'} <= imports:
        # Makefile's deploy fixtures deliberately create a symlinked TMPDIR;
        # these exact setup/cleanup operations do not change the working dir.
        templates.append('d = tempfile.TemporaryDirectory(); link = os.path.join(d.name, "tmp"); '
                         'os.symlink(d.name, link); code = subprocess.run([DISCOVERY], '
                         'env={**os.environ, "TMPDIR": link}).returncode; d.cleanup(); sys.exit(code)')
    shape = ast.dump(ast.Module(body=body, type_ignores=[]))
    return found if any(shape == ast.dump(ast.parse(template)) for template in templates) else []


# We do not execute or interpret a shell program. Recognize only conventional
# success chains for the fixed CI setup, not arbitrary conditional commands.
SHELL_COMPOUND = frozenset(('if', 'then', 'elif', 'else', 'fi', 'for', 'while', 'until',
                            'do', 'done', 'case', 'esac', 'select', 'function', 'coproc',
                            'exit', 'exec', 'return', 'eval', 'source', '.', 'break', 'continue',
                            'cd', 'pushd', 'popd', 'builtin', 'command', 'set', 'trap',
                            'alias', 'unalias', 'shopt', 'enable', 'export', 'unset'))
MAKE_COMMAND_VARS = ('$(MAKE)', '${MAKE}', '$(CHECK_MACHINE_LOCK)')


def supported_and_predecessor(segment: str) -> bool:
    if segment_make_goals(segment, recursive=True) or segment_discovery_commands(segment):
        return True
    try:
        words = shlex.split(segment)
    except ValueError:
        return False
    # The CI recipes set the test fixture umask before discovery. A literal
    # true/colon or echo is also conventional setup; do not infer the result
    # of an arbitrary command, dynamic expression or shell predicate.
    return (words in (['true'], [':'])
            or len(words) == 2 and words[0] == 'umask' and re.fullmatch(r'[0-7]{3,4}', words[1]) is not None
            or bool(words) and words[0] == 'echo' and all('$' not in word and '`' not in word for word in words[1:]))


def shell_segments(command: str) -> list[str]:
    """Recognize simple sequential and && lists, not unsupported shell branches.

    An || arm is conditional, and the other arm can mask a failure. Neither
    arm of such a list proves coverage. Pipelines and asynchronous commands
    likewise are not supported evidence.
    """
    command = '\n'.join(line.lstrip('@+-') for line in command.replace('\\\n', ' ').splitlines())
    segments: list[str] = []
    group: list[str] = []
    unsupported = False
    unsupported_control = False
    start = 0
    quote = None
    escaped = False

    def finish(end: int, *, newline: bool = False) -> None:
        nonlocal unsupported, unsupported_control
        segment = command[start:end]
        if newline and group and not segment.strip():
            # A newline (possibly after a comment) may follow a control
            # operator without ending its command list.
            return
        if segment.strip():
            group.append(segment)
        for item in group:
            try:
                words = shlex.split(item)
            except ValueError:
                unsupported_control = True
                continue
            while words and ASSIGNMENT.match(words[0]):
                words.pop(0)
            # Changes to shell state can disable later commands in the
            # same block. Support only our literal strict-mode preamble.
            if words == ['set', '-euo', 'pipefail']:
                continue
            if words and words[0] in SHELL_COMPOUND:
                unsupported_control = True
        if not unsupported and all(supported_and_predecessor(item) for item in group[:-1]):
            segments.extend(group)
        group.clear()
        unsupported = False

    i = 0
    while i < len(command):
        char = command[i]
        if escaped:
            escaped = False
        elif char == '\\' and quote != "'":
            escaped = True
        elif quote:
            if char == quote:
                quote = None
        elif char in "\"'":
            quote = char
        elif char == '$' and any(command.startswith(var, i) for var in MAKE_COMMAND_VARS):
            # These literal substitutions are the supported recursive Make
            # commands, not general shell expressions or grouping.
            i += len(next(var for var in MAKE_COMMAND_VARS if command.startswith(var, i))) - 1
        elif char in '(){}\x60' or command.startswith('<<', i):
            # Unquoted compound/grouped syntax and here-documents can contain
            # commands that are not executed at all. Reject the entire block.
            return []
        elif char in '*?[':
            # Only quoted or escaped wildcards are literal arguments. Shell
            # expansion depends on the files present when the workflow runs.
            unsupported = True
        elif char in '&|':
            group.append(command[start:i])
            if command[i:i + 2] == '&&':
                i += 1
            else:
                unsupported = True
                if command[i:i + 2] == '||':
                    i += 1
            start = i + 1
        elif char in ';\n':
            finish(i, newline=char == '\n')
            start = i + 1
        elif char == '#' and (i == start or command[i - 1].isspace()):
            end = command.find('\n', i)
            if end < 0:
                finish(i)
                return [] if unsupported_control else segments
            finish(i, newline=True)
            i = end
            start = i + 1
        i += 1
    finish(len(command))
    return [] if unsupported_control or quote else segments


def segment_discovery_commands(segment: str) -> list[tuple[str, str]]:
    """Recognize one literal executable discovery command."""
    try:
        words = shlex.split(segment)
    except ValueError:
        return []
    while words and (ASSIGNMENT.match(words[0]) or words[0] == 'env'):
        words.pop(0)
    args = python_arguments(unwrap_command(words))
    if args is None:
        return []
    if len(args) == 2 and args[0] == '-c':
        return python_list_discovery(args[1])
    return discovery_args(args)


def discovery_commands(command: str) -> list[tuple[str, str]]:
    """Find literal executable discovery commands, not printed examples."""
    return [pair for segment in shell_segments(command) for pair in segment_discovery_commands(segment)]


def discover_lines(root: Path, files: list[str]) -> list[tuple[str, str]]:
    commands = []
    for path in files:
        workflow = PurePosixPath(path)
        if workflow.parent == PurePosixPath('.github/workflows') and workflow.suffix in ('.yml', '.yaml'):
            commands.extend(workflow_commands((root / path).read_text(encoding='utf-8')))
    if 'Makefile' in files:
        existing = {path.split('/', 1)[0] for path in files} | {'.', '..', '.git'}
        commands.extend(make_coverage_commands((root / 'Makefile').read_text(encoding='utf-8'), commands, existing))
    return [pair for command in commands for pair in discovery_commands(command)]


def covered(path: str, lines: list[tuple[str, str]]) -> bool:
    # unittest discovery only descends into packages; every test file here
    # sits directly in its start folder, so a nested file counts as missed.
    p = PurePosixPath(path)
    # unittest skips filenames outside its module-name grammar even when
    # the glob matches. Every path here already starts with test_.
    if not re.fullmatch(r'\w+\.py', p.name):
        return False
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
