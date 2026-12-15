#!/usr/bin/env python3
"""Plan and run the main workflow's duration-balanced Go race shards."""
import argparse
import importlib
import json
import math
import os
import re
import subprocess
import sys
import tempfile
from dataclasses import dataclass
from pathlib import Path

ROOT = Path(__file__).resolve().parents[2]
DURATIONS = Path(__file__).with_name("go-test-durations.json")
MODULE = "github.com/benhook1013/FireController"
SHARDS = 12
BACKUP = MODULE + "/internal/backup"
# Only packages already sharded on main are eligible for test-level splitting.
SPLIT_PACKAGES = {MODULE + "/internal/" + p for p in ("backup", "reviewexec", "reviews", "reviewruntime")}
UNKNOWN_PACKAGE_SECONDS = 30.0
UNKNOWN_TESTS_SECONDS = 10.0
NAME = re.compile(r"(?:Test|Example|Fuzz)\w*")
PACKAGE_NAME = re.compile(r"[\w./-]+", re.ASCII)
NONSPACE = re.compile(r"\S")
TMPFS = Path("/dev/shm")
TMPFS_MIN_FREE = 1536 * 1024 * 1024


def relative_package(package):
    return "." if package == MODULE else package.removeprefix(MODULE + "/")


def anchored(names):
    return "^(" + "|".join(re.escape(name) for name in sorted(names)) + ")$"


def duration(seconds):
    if not isinstance(seconds, (int, float)) or not math.isfinite(seconds) or seconds < 0:
        raise ValueError("invalid test duration")
    return seconds


def load_durations(path=DURATIONS):
    result = {}
    for name, entry in json.loads(path.read_text(encoding="utf-8"))["packages"].items():
        tests = {test: duration(seconds) for test, seconds in entry.get("tests", {}).items()}
        if any(not NAME.fullmatch(test) for test in tests):
            raise ValueError(f"invalid top-level test name in {name}")
        package = MODULE if name == "." else MODULE + "/" + name
        result[package] = (duration(entry["seconds"]), tests)
    return result


DECLARED = re.compile(r"^func ((?:Test|Example|Fuzz)(?:[^a-z\W]\w*)?)\(", re.M)


def declared_tests(package):
    """Top-level test names declared in a package's _test.go files."""
    directory = ROOT / relative_package(package)
    names = set()
    for path in sorted(directory.glob("*_test.go")):
        names.update(DECLARED.findall(path.read_text(encoding="utf-8")))
    names.discard("TestMain")
    return names


def with_declared(durations, declared=declared_tests):
    """Plan tests a split package declares but the record does not name yet.

    A slice that adds many tests (#139) would otherwise put all of them in the
    one remainder call at a ten-second estimate. Each new name is planned as
    its own unit at the package's mean recorded test time, so new tests
    spread across shards; the remainder still runs anything undeclared.
    """
    result = dict(durations)
    for package in SPLIT_PACKAGES:
        if package not in durations or not durations[package][1]:
            continue
        seconds, tests = durations[package]
        mean = max(sum(tests.values()) / len(tests), UNKNOWN_TESTS_SECONDS)
        new = sorted(declared(package) - set(tests))
        result[package] = (seconds + mean * len(new), {**tests, **{name: mean for name in new}})
    return result


@dataclass(frozen=True)
class Unit:
    package: str
    seconds: float
    test: str = ""
    remainder: bool = False


def ordinary_budget_tests(path=ROOT / "Makefile"):
    """Read the same exact-name exclusions as make test-race.

    The packaged qualification job executes these tests without race
    instrumentation and verifies every literal test name is discoverable.
    """
    assignments = dict(re.findall(r"(?m)^([A-Z_]+) := (.+)$", path.read_text(encoding="utf-8")))
    names = set()
    for value in assignments["ORDINARY_BUDGET_TESTS"].split("|"):
        match = re.fullmatch(r"\$\(([A-Z_]+)\)", value)
        if match is None or not NAME.fullmatch(assignments.get(match[1], "")):
            raise ValueError("invalid ordinary budget test name")
        name = assignments[match[1]]
        if name in names:
            raise ValueError("duplicate ordinary budget test name")
        names.add(name)
    return names


def units_for(packages, durations, ordinary=()):
    for package in packages:
        seconds, tests = durations.get(package, (UNKNOWN_PACKAGE_SECONDS, {}))
        if package in SPLIT_PACKAGES and tests:
            for test, test_seconds in tests.items():
                if test not in ordinary:
                    yield Unit(package, test_seconds, test)
            yield Unit(package, max(seconds - sum(tests.values()), UNKNOWN_TESTS_SECONDS), remainder=True)
        else:
            yield Unit(package, seconds)


def pack(units, count=SHARDS):
    """Use the develop planner's deterministic longest-processing-time-first rule."""
    loads = [0.0] * count
    bins = [[] for _ in loads]
    for unit in sorted(units, key=lambda u: (-u.seconds, u.package, u.test, u.remainder)):
        shard = min(range(count), key=lambda index: (loads[index], index))
        bins[shard].append(unit)
        loads[shard] += unit.seconds
    return bins


@dataclass(frozen=True)
class Call:
    package: str
    run: str
    skip: str
    seconds: float
    remainder: bool

    @property
    def timeout(self):
        # Preserve main's current backup headroom and other invocation deadlines.
        return "30m" if self.package == BACKUP else "20m"

    def command(self, go):
        command = [go, "test", "-race", "-p=1", "-count=1", "-json", "-timeout=" + self.timeout, "-run", self.run]
        if self.skip:
            command.extend(["-skip", self.skip])
        return command + [self.package]


def invocations(units, durations, ordinary=()):
    """Coalesce each package into one invocation per shard."""
    groups = {}
    for unit in units:
        groups.setdefault(unit.package, []).append(unit)
    calls = []
    for package, group in groups.items():
        selected = {unit.test for unit in group if unit.test}
        remainder = any(unit.remainder for unit in group)
        # The remainder runs every unrecorded test and any recorded test
        # assigned to its own shard. Only names assigned elsewhere are skipped.
        skip = set(durations[package][1]) - selected if remainder else set()
        if remainder or not selected:
            skip.update(ordinary)
        calls.append(Call(package, anchored(selected) if selected and not remainder else ".",
                          anchored(skip) if skip else "", sum(unit.seconds for unit in group), remainder))
    return sorted(calls, key=lambda c: (not c.remainder, -c.seconds, c.package))


def module_package(package):
    return package == MODULE or package.startswith(MODULE + "/")


def packages_from(go, selected=()):
    args = ["-mod=readonly", "-race", *selected] if selected else ["./..."]
    if selected and any(not module_package(package) or not PACKAGE_NAME.fullmatch(package) for package in selected):
        raise ValueError("invalid scoped Go package")
    packages = subprocess.check_output([go, "list", *args], cwd=ROOT, text=True).splitlines()
    if not packages or len(packages) != len(set(packages)) or any(not module_package(p) for p in packages):
        raise ValueError("empty, duplicate or unexpected Go package inventory")
    if selected and set(packages) != set(selected):
        raise ValueError("scoped Go package inventory changed")
    return packages


def with_dependents(selected, graphs):
    """selected plus every package whose code or tests import one of them, transitively."""
    reverse = {}
    for graph in graphs:
        for package, imports in graph.items():
            for imported in imports:
                reverse.setdefault(imported, set()).add(package)
    selected, pending = set(selected), list(selected)
    while pending:
        dependents = reverse.get(pending.pop(), set()) - selected
        selected.update(dependents)
        pending.extend(dependents)
    return selected


def import_graph(go, packages):
    """Each package's imports, including its test imports."""
    template = "{{.ImportPath}}{{range .Imports}} {{.}}{{end}}{{range .TestImports}} {{.}}{{end}}{{range .XTestImports}} {{.}}{{end}}"
    output = subprocess.run([go, "list", "-f", template, *packages],
                            cwd=ROOT, check=True, capture_output=True, text=True).stdout
    return {fields[0]: set(fields[1:]) for fields in map(str.split, output.splitlines()) if fields}


def changed_packages(packages, files):
    """Map local changes to Go packages; unknown shared inputs require a full pass."""
    by_directory = {relative_package(package): package for package in packages}
    selected = set()
    for file in files:
        directory = Path(file).parent
        parts = directory.parts
        if "testdata" in parts:
            directory = Path(*parts[:parts.index("testdata")])
        relative = directory.as_posix()
        if relative not in by_directory or file in ("go.mod", "go.sum"):
            return set(packages)
        selected.add(by_directory[relative])
    return selected


def run_changed(go, base, timeout, tmpfs=False):
    def names(*args):
        output = subprocess.check_output(["git", *args], cwd=ROOT, text=True)
        return set(output.rstrip("\0").split("\0")) - {""}

    packages = packages_from(go)
    files = names("diff", "--no-renames", "--name-only", "-z", base, "--")
    files |= names("ls-files", "--others", "--exclude-standard", "-z")
    selected = changed_packages(packages, files)
    if not selected:
        print("No changed Go packages.")
        return 0
    if len(selected) < len(packages):
        selected = with_dependents(selected, (import_graph(go, packages),))
    print("Checking " + ", ".join(sorted(selected)), flush=True)
    cmd = [go, "test", "-p=2", "-timeout=" + timeout, *sorted(selected)]
    if tmpfs and sys.platform == "linux" and len(selected) < len(packages) and os.environ.get("CI") != "true":
        scratch = None
        try:
            stat = os.statvfs(TMPFS)
            if not (stat.f_flag & os.ST_NOEXEC) and stat.f_bavail * stat.f_frsize >= TMPFS_MIN_FREE:
                scratch = tempfile.TemporaryDirectory(prefix="fc-test-changed-", dir=TMPFS)
        except OSError:
            # Optional acceleration; the existing on-disk path is always available.
            pass
        if scratch is not None:
            with scratch as path:
                print("Using temporary files on " + str(TMPFS), flush=True)
                environment = {**os.environ, "TMPDIR": path}
                # Go uses GOTMPDIR for the test process as well when it is set.
                environment.pop("GOTMPDIR", None)
                return subprocess.run(cmd, cwd=ROOT, env=environment).returncode
    return subprocess.run(cmd, cwd=ROOT).returncode


def race_inventory(go, root):
    """Ordinary packages and their active sources, embeds and imports for Linux CI."""
    fields = ("GoFiles", "CgoFiles", "TestGoFiles", "XTestGoFiles", "EmbedFiles", "TestEmbedFiles", "XTestEmbedFiles")
    output = subprocess.check_output(
        [go, "list", "-mod=readonly", "-race", "-json", "./..."],
        cwd=root, text=True, timeout=70,
    )
    packages, owners = {}, {}
    decode = json.JSONDecoder().raw_decode
    offset = 0
    while (start := NONSPACE.search(output, offset)) is not None:
        record, offset = decode(output, start.start())
        package = record["ImportPath"]
        if not module_package(package) or not PACKAGE_NAME.fullmatch(package) or package in packages:
            raise ValueError("invalid or duplicate Go package")
        directory = Path(record["Dir"]).relative_to(root)
        packages[package] = set().union(*(record.get(field) or () for field in ("Imports", "TestImports", "XTestImports")))
        for field in fields:
            for name in record.get(field) or ():
                owners.setdefault((directory / name).as_posix(), set()).add(package)
    if not packages:
        raise ValueError("empty Go package inventory")
    return packages, owners


def affected_packages(changes, before, after, docs_eligible):
    old_packages, old_owners = before
    new_packages, new_owners = after
    selected = set()
    for status, path in changes:
        if status in ("A", "M") and docs_eligible(path):
            continue
        if status in ("A", "M", "D"):
            if path == "tools/packagedsmoke/browser.mjs":
                # The required packaged browser smoke runs this driver.
                continue
            if path == "docs/mcp.md":
                # TestMCPDocumentInventoryMatchesSDKDiscovery reads this file.
                selected.add(MODULE + "/internal/mcpadapter")
                continue
            if path.startswith("webapp/src/"):
                # Source/browser and packaged checks build the embed. Race its Go consumers.
                selected.add(MODULE + "/internal/webui")
                if path == "webapp/src/project-event-types.ts":
                    selected.add(MODULE + "/internal/core")
                elif path == "webapp/src/generated/api-types.ts":
                    raise ValueError("generated browser API types have no verified main Go owner")
                continue
            if Path(path).parent == Path("tools/wake") and path.endswith(".go"):
                # A platform-specific source can belong to wake while inactive on Linux.
                selected.add(MODULE + "/tools/wake")
                continue
        if path.startswith((".github/", "tools/", "webapp/", "internal/webui/assets/")):
            raise ValueError(f"shared build or CI input changed: {path!r}")
        if (status not in ("A", "M", "D")
                or status != "A" and path not in old_owners
                or status != "D" and path not in new_owners):
            raise ValueError(f"no exact race package mapping for {path!r}")
        selected.update(old_owners.get(path, ()))
        selected.update(new_owners.get(path, ()))
    if not selected:
        raise ValueError("no affected Go packages")
    selected = with_dependents(selected, (old_packages, new_packages))
    if not selected <= new_packages.keys():
        raise ValueError("a selected package was removed")
    return sorted(selected)


def pr_race_scope(go, base, head, pr_head, max_shards):
    """Print a complete scoped matrix or fail so CI uses its full matrix."""
    checks = importlib.import_module("development-checks")

    def git(*args):
        return subprocess.check_output(["git", *args], cwd=ROOT, text=True, timeout=30).strip()

    if not all(re.fullmatch(r"[0-9a-f]{40}", sha) for sha in (base, head, pr_head)):
        raise ValueError("missing exact comparison")
    # A shallow Actions checkout hides parents from git log/show.
    headers = git("cat-file", "commit", head).split("\n\n", 1)[0].splitlines()
    parents = [line.removeprefix("parent ") for line in headers if line.startswith("parent ")]
    if git("rev-parse", "HEAD") != head or parents != [base, pr_head]:
        raise ValueError("checkout is not the expected PR merge")
    changes = checks.diff(base, head, cwd=ROOT)
    if any(path in ("go.mod", "go.sum") for _, path in changes):
        raise ValueError("Go module inputs changed")
    with tempfile.TemporaryDirectory(prefix="fc-race-base-") as directory:
        git("worktree", "add", "--quiet", "--detach", directory, base)
        try:
            before = race_inventory(go, Path(directory))
            after = race_inventory(go, ROOT)
        finally:
            git("worktree", "remove", "--force", directory)
    selected = affected_packages(changes, before, after, checks.docs_eligible)
    if len(selected) == len(after[0]):
        raise ValueError("the affected packages cover the full suite")
    durations = with_declared(load_durations())
    seconds = sum(durations.get(p, (UNKNOWN_PACKAGE_SECONDS, {}))[0] for p in selected)
    shards = min(max_shards, max(1, math.ceil(seconds / 480)))
    units = list(units_for(selected, durations, ordinary_budget_tests()))
    shards = min(shards, len(units))
    if not all(pack(units, shards)):
        raise ValueError("the scoped race matrix contains an empty shard")
    print("packages=" + " ".join(selected))
    print("shards=" + json.dumps(list(range(shards)), separators=(",", ":")))


def read_event(line):
    try:
        event = json.loads(line)
        return event if isinstance(event, dict) else {}
    except json.JSONDecodeError:
        return {}


def run_shard(go, calls, log_dir):
    log_dir.mkdir(parents=True, exist_ok=True)
    failed = False
    for index, call in enumerate(calls):
        command = call.command(go)
        with (log_dir / f"{index:03}.json").open("w", encoding="utf-8") as log:
            with subprocess.Popen(command, cwd=ROOT, stdout=subprocess.PIPE, encoding="utf-8", errors="replace") as child:
                for line in child.stdout:
                    event = read_event(line)
                    if not event:
                        print(line, end="", flush=True)
                    elif "Output" in event:
                        print(event["Output"], end="", flush=True)
                    elif event.get("Action") in {"pass", "fail", "skip"} and "Elapsed" in event:
                        log.write(line)
                failed = child.wait() != 0 or failed
    return int(failed)


def record(directory, output, run_id):
    """Collect elapsed events from the 12 artifacts of one successful run."""
    logs = sorted(directory.glob("*.json"))
    if {log.name for log in logs} != {f"shard-{shard}.json" for shard in range(SHARDS)}:
        raise ValueError(f"expected {SHARDS} shard timing files from the same run")
    packages = {}
    for log in logs:
        if not log.stat().st_size:
            raise ValueError(f"empty shard timing file: {log.name}")
        for line in log.read_text(encoding="utf-8").splitlines():
            event = read_event(line)
            package, test = event.get("Package", ""), event.get("Test")
            if event.get("Action") not in {"pass", "skip"} or "Elapsed" not in event:
                raise ValueError(f"incomplete or failed timing evidence: {log.name}")
            if package != MODULE and not package.startswith(MODULE + "/"):
                raise ValueError(f"unknown package in {log.name}")
            entry = packages.setdefault(relative_package(package), {"seconds": 0.0})
            elapsed = duration(event["Elapsed"])
            if test is None:
                entry["seconds"] = round(entry["seconds"] + elapsed, 2)
            elif package in SPLIT_PACKAGES and NAME.fullmatch(test):
                # Multiple Go implementations of one name are one scheduling unit.
                tests = entry.setdefault("tests", {})
                tests[test] = round(tests.get(test, 0.0) + elapsed, 2)
    output.write_text(json.dumps({"source": f"main CI run {run_id}", "packages": packages},
                                 indent=1, sort_keys=True) + "\n", encoding="utf-8")


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    sub = parser.add_subparsers(dest="command", required=True)
    scope = sub.add_parser("pr-race-scope", help="plan only affected race packages from an exact PR merge")
    scope.add_argument("--base", required=True)
    scope.add_argument("--head", required=True)
    scope.add_argument("--pr-head", required=True)
    scope.add_argument("--max-shards", type=int, choices=range(1, SHARDS + 1), default=SHARDS)
    for command in ("plan", "run"):
        shard = sub.add_parser(command)
        shard.add_argument("--shard", type=int, choices=range(SHARDS), required=True)
        shard.add_argument("--shards", type=int, choices=range(1, SHARDS + 1), default=SHARDS)
        shard.add_argument("--packages", nargs="+", default=())
        if command == "run":
            shard.add_argument("--logs", type=Path, required=True)
    changed = sub.add_parser("changed", help="run local plain tests for changed and importing packages")
    changed.add_argument("--base", required=True)
    changed.add_argument("--timeout", default="20m")
    changed.add_argument("--tmpfs", action="store_true", help="use /dev/shm for a focused local run if it has space")
    refresh = sub.add_parser("record")
    refresh.add_argument("directory", type=Path)
    refresh.add_argument("--run-id", type=int, required=True)
    args = parser.parse_args()
    try:
        if args.command == "record":
            record(args.directory, DURATIONS, args.run_id)
            return 0
        go = os.environ.get("GO", "go")
        if args.command == "changed":
            return run_changed(go, args.base, args.timeout, args.tmpfs)
        if args.command == "pr-race-scope":
            pr_race_scope(go, args.base, args.head, args.pr_head, args.max_shards)
            return 0
        if args.shard >= args.shards or (not args.packages and args.shards != SHARDS):
            raise ValueError("invalid shard count for the selected packages")
        durations = with_declared(load_durations())
        ordinary = ordinary_budget_tests()
        units = units_for(packages_from(go, args.packages), durations, ordinary)
        calls = invocations(pack(units, args.shards)[args.shard], durations, ordinary)
        if not calls:
            raise ValueError(f"empty Go race shard {args.shard}")
        if args.command == "plan":
            for call in calls:
                print(json.dumps(call.__dict__))
            return 0
        return run_shard(go, calls, args.logs)
    except (ValueError, OSError, subprocess.SubprocessError, TypeError, KeyError) as error:
        parser.exit(1, f"Go race planning failed: {error}\n")


if __name__ == "__main__":
    sys.exit(main())
