#!/usr/bin/env python3
"""Run the Python CI suites and require test evidence for every tracked test file.

Each directory gets a fresh interpreter so same-named modules, import paths and
suite environment stay isolated. Make, workflow and shell text are never proof.
"""
import argparse
import inspect
import json
import os
import re
import subprocess
import sys
import tempfile
import unittest
from pathlib import Path

# Keep the same discovery order as ci-selection-check.
SUITES = ("ci", "deploy", "install", "diagnostics", "release", "restore-proof", "recovery", "heartbeat")
ROOT = Path(__file__).resolve().parents[2]
SKIPS = 'tools/ci/test-coverage-skips.txt'
TEST_FILE = re.compile(r'(^|/)test_[^/]*\.py$')


def tracked(root: Path) -> list[str]:
    # Git hooks and caller shells can carry a different repository's index,
    # worktree and configuration. This proof is for the specified checkout.
    env = {key: value for key, value in os.environ.items() if not key.startswith('GIT_')}
    out = subprocess.run(['git', 'ls-files', '-z'], cwd=root, env=env, check=True, capture_output=True).stdout
    return [p for p in out.decode().split('\0') if p]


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


def check(root: Path, executed=()) -> list[str]:
    files = tracked(root)
    tests = sorted(p for p in files if TEST_FILE.search(p))
    skips, problems = read_skips(root)
    for path in tests:
        runs = path in executed
        if not runs and path not in skips:
            problems.append(f'{path} is not run by CI: include it in a Python CI suite or add it to {SKIPS} with a reason')
        if runs and path in skips:
            problems.append(f'{path} is run by CI but still listed in {SKIPS}: remove the entry')
    for path in sorted(set(skips) - set(tests)):
        problems.append(f'{SKIPS} lists {path}, which is not a tracked test file: remove the entry')
    return problems


class RecordingResult(unittest.TextTestResult):
    """Only credit files that actually contribute a test to this run."""
    def __init__(self, *args, **kwargs):
        super().__init__(*args, **kwargs)
        self.files = set()

    def addSuccess(self, test):
        super().addSuccess(test)
        self.credit(test)

    def addExpectedFailure(self, test, err):
        super().addExpectedFailure(test, err)
        self.credit(test)

    def credit(self, test):
        if isinstance(test, unittest.FunctionTestCase):
            # The suite wrapper belongs to unittest, not the tested source.
            # Credit only the actual Python callable run by the standard wrapper;
            # a custom wrapper or an opaque callable is not source evidence.
            if type(test).runTest is not unittest.FunctionTestCase.runTest:
                return
            function = getattr(test, '_testFunc', None)
            if inspect.ismethod(function):
                function = function.__func__
            if not inspect.isfunction(function):
                return
            source = inspect.getsourcefile(function)
            if not source or not Path(source).is_file():
                return
        else:
            module = sys.modules.get(type(test).__module__)
            source = getattr(module, '__file__', None)
        if source:
            path = Path(source).resolve()
            if path.is_relative_to(Path.cwd()):
                self.files.add(path.relative_to(Path.cwd()).as_posix())


def run_suite(directory, output):
    suite = unittest.TestLoader().discover(directory, pattern='test_*.py')
    result = unittest.TextTestRunner(resultclass=RecordingResult).run(suite)
    if not result.wasSuccessful():
        return 1
    output.write_text(json.dumps(sorted(result.files)), encoding='utf-8')
    return 0


def run_suites(root, suites=SUITES):
    executed = set()
    env = dict(os.environ)
    env.pop('GITHUB_OUTPUT', None)
    with tempfile.TemporaryDirectory() as tmp:
        scratch = Path(tmp).resolve()
        for index, name in enumerate(suites):
            # Exercise noncanonical paths in the deployment suite.
            child_env = env.copy()
            if name == 'deploy':
                link = scratch / 'tmp'
                link.symlink_to(scratch, target_is_directory=True)
                child_env['TMPDIR'] = str(link)
            output = scratch / f'{index}.json'
            # Keep deploy fixtures private even under a group-writable parent umask.
            subprocess.run([sys.executable, '-B', str(Path(__file__).resolve()),
                            '--suite', 'tools/' + name, '--output', str(output)],
                           cwd=root, env=child_env, umask=0o022, check=True)
            # A subprocess exiting zero before the result is recorded is not a pass.
            executed.update(json.loads(output.read_text(encoding='utf-8')))
    return executed


def main(argv):
    parser = argparse.ArgumentParser(description=__doc__.splitlines()[0])
    parser.add_argument('--root', type=Path, default=ROOT)
    parser.add_argument('--suite', help=argparse.SUPPRESS)
    parser.add_argument('--output', type=Path, help=argparse.SUPPRESS)
    args = parser.parse_args(argv)
    if args.suite and args.output:
        # Python inserts the launcher's directory in script mode. Let discovery
        # add only its own suite directory, as `python -m unittest discover` does.
        if (not getattr(sys.flags, 'safe_path', False) and sys.path
                and Path(sys.path[0]).resolve() == Path(__file__).resolve().parent):
            del sys.path[0]
        return run_suite(args.suite, args.output)
    if args.suite or args.output:
        parser.error('supply both child options or neither')
    root = args.root.resolve()
    try:
        executed = run_suites(root)
    except (OSError, subprocess.CalledProcessError, ValueError) as error:
        print(f'Python test suite failed: {error}', file=sys.stderr)
        return 1
    problems = check(root, executed)
    for problem in problems:
        print(problem, file=sys.stderr)
    if problems:
        return 1
    if destination := os.environ.get('GITHUB_OUTPUT'):
        with open(destination, 'a', encoding='utf-8') as stream:
            print('python_tests=passed', file=stream)
    return 0


if __name__ == '__main__':
    sys.exit(main(sys.argv[1:]))
