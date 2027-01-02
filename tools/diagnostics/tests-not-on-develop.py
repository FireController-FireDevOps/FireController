#!/usr/bin/env python3
"""List tests in a ref, or added by a stack slice, that develop does not have.

The names come from Vitest, unittest and Go's parser, run on a copy of each
revision. See README.md in this folder for use and limits.
"""

from collections import Counter
import json
import os
from pathlib import Path
import re
import subprocess
import sys
import tempfile

HERE = Path(__file__).resolve().parent
GO_INVENTORY = HERE.parent / "ci/go-test-inventory.go"
TEST_FILE = re.compile(r"_test\.go$|(^|/)test_[^/]*\.py$|\.test\.[cm]?[jt]sx?$|\.browser\.mjs$")
# Imports each test module without running a test. A module that cannot be
# imported lists nothing under its own path, which reports it as unread.
PYTHON_INVENTORY = """
import json, os, sys, unittest
def cases(suite):
    for test in suite:
        yield from cases(test) if isinstance(test, unittest.TestSuite) else [test]
files, failed = {}, []
loader = unittest.TestLoader()
for test in cases(loader.discover(sys.argv[1], pattern='test_*.py')):
    if isinstance(test, unittest.loader._FailedTest):
        failed.append(test._testMethodName)
        continue
    source = getattr(sys.modules[type(test).__module__], '__file__', '')
    files.setdefault(os.path.relpath(source), []).append(test.id().rpartition('.')[2])
sys.stderr.writelines(loader.errors)
json.dump({'files': files, 'failed': failed, 'unmatched': max(0, len(loader.errors) - len(failed))}, open(sys.argv[2], 'w'))
"""


def run(*args, **options):
    result = subprocess.run(args, stdout=subprocess.PIPE, **options)
    if result.returncode:
        sys.exit(f"{' '.join(map(str, args[:4]))} failed; nothing was compared")
    return result.stdout


def inventory(commit):
    """Return {test file: [names]} for one commit, and the files nobody could list."""
    with tempfile.TemporaryDirectory() as scratch:
        root, output = Path(scratch).resolve() / "source", Path(scratch) / "names.json"
        root.mkdir()
        top = os.fsdecode(run("git", "rev-parse", "--show-toplevel")).rstrip("\n")
        run("tar", "-x", "-C", root, input=run("git", "-C", top, "archive", commit))
        expected = {str(path.relative_to(root)) for path in root.rglob("*")
                    if path.is_file() and not path.is_symlink() and TEST_FILE.search(path.name)}
        go = sorted(path for path in expected if path.endswith(".go"))
        found = json.loads(run("go", "run", GO_INVENTORY, cwd=root, input=json.dumps(go).encode())) if go else {}

        failed_collections = []
        python_failures, python_successes = set(), set()

        def collect(*command, python_folder=None):
            output.unlink(missing_ok=True)
            # Listers print import noise. Retain discovered names, but a failed
            # lister cannot establish a complete inventory even with an output file.
            result = subprocess.run([*command, output], cwd=root, stdout=subprocess.DEVNULL, check=False)
            if result.returncode:
                failed_collections.append(f"{Path(command[0]).name} test lister exited {result.returncode}")
            if output.exists():
                payload = json.loads(output.read_text())
                if python_folder is not None:
                    files = {path: names for path, names in payload["files"].items() if path in expected}
                    failures = set()
                    for name in payload["failed"]:
                        path = os.path.normpath(os.path.join(python_folder, name.replace(".", os.sep) + ".py"))
                        if path in expected:
                            failures.add(path)
                        else:
                            failed_collections.append(f"Python discovery error in {python_folder}")
                    if payload["unmatched"]:
                        failed_collections.append(f"Python discovery error in {python_folder}")
                    # An alternate package-root invocation can account for a
                    # failed module import, but not an unexplained discovery
                    # error or names from the failing invocation itself.
                    python_failures.update(failures)
                    if not result.returncode:
                        python_successes.update(files.keys() - failures)
                    found.update(files)
                else:
                    found.update({path: names for path, names in payload.items() if path in expected})

        for folder in sorted({os.path.dirname(path) or "." for path in expected if path.endswith(".py")}):
            collect(sys.executable, "-c", PYTHON_INVENTORY, folder, python_folder=folder)
        failed_collections.extend(f"Python discovery error for {path}" for path in python_failures - python_successes)
        if any(not path.endswith((".go", ".py")) for path in expected):
            for package in (root, root / "webapp"):
                if (package / "package-lock.json").exists():
                    run("npm", "ci", "--ignore-scripts", "--no-audit", "--no-fund", "--prefer-offline", cwd=package)
            collect("node", HERE / "list-js-tests.mjs", root)
        return found, sorted(expected - found.keys()) + sorted(set(failed_collections))


def main(refs):
    refs = refs or ["origin/main"]
    sys.stdout.reconfigure(errors="backslashreplace")  # A JS title can hold half a surrogate pair.
    seen, unread = {}, []

    def tests(ref):
        commit = run("git", "rev-parse", "--verify", ref + "^{commit}").decode().strip()
        if commit not in seen:
            seen[commit], missing = inventory(commit)
            unread.extend(f"{ref}: {path}" for path in missing)
        return seen[commit]

    def names(files):
        # Counting keeps a lost test visible when another file reuses its name.
        return Counter(name for listed in files.values() for name in listed)

    develop = tests("origin/develop")
    for base, head in zip(refs, refs[1:]) if len(refs) > 1 else [(None, refs[0])]:
        files = tests(head)
        added = names(files)
        if base:
            added -= names(tests(run("git", "merge-base", base, head).decode().strip()))
        missing = added & (names(files) - names(develop))
        print(f"{head}: {added.total()} tests, {missing.total()} not on develop")
        for name, count in sorted(missing.items()):
            paths = [path for path, listed in sorted(files.items()) if listed.count(name) > develop.get(path, []).count(name)]
            print(f"  {name}" + (f" (x{count})" if count > 1 else "") + f"  [{', '.join(paths)}]")
    if unread:
        sys.exit("INCOMPLETE: test discovery failed or some files could not be listed; lost tests may not show:\n  "
                 + "\n  ".join(unread))


if __name__ == "__main__":
    main(sys.argv[1:])
