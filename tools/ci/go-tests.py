#!/usr/bin/env python3
"""Plan and run Go tests as duration-balanced slices on concurrent workers.

Most FireController tests do not call t.Parallel, so one `go test` process
uses about one core. This tool packs whole packages, or the individual
top-level tests of long packages, into bins by recorded duration and runs one
`go test` process per worker at a time. CI uses it for each race shard and
local checks use it to fill every core. See tools/ci/README.md.
"""
import argparse
import concurrent.futures
import importlib.util
import json
import math
import os
import re
import shutil
import signal
import statistics
import subprocess
import sys
import tempfile
import time
from pathlib import Path

# The isolated planner and fixture imports do not add the script directory
# to sys.path. Load only the trusted sibling, as machine_lock does.
_settings_spec = importlib.util.spec_from_file_location(
    "fc_local_check_settings", Path(__file__).resolve().with_name("local_check_settings.py"))
_settings = importlib.util.module_from_spec(_settings_spec)
_settings_spec.loader.exec_module(_settings)
pin_commit, race_flag = _settings.pin_commit, _settings.race_flag

ROOT = Path(__file__).resolve().parents[2]
PREFIX = "github.com/FireController-FireDevOps/FireController/"
DURATIONS = Path(__file__).with_name("go-test-durations.json")
# Unrecorded packages and the unrecorded tests of a split package are planned
# with these estimates. They still run; only their placement is approximate.
UNKNOWN_PACKAGE_SECONDS = 30.0
UNKNOWN_TESTS_SECONDS = 10.0
NAME = re.compile(r"(?:Test|Example|Fuzz)\w*")
# Local runs keep test temp files (mostly SQLite stores, fsync-heavy) in RAM:
# on the WSL disk two SQLite-heavy packages took 35-106 s, on tmpfs about 5 s.
SHM = Path("/dev/shm")
SHM_PREFIX = "fc-go-tests-"
SHM_MIN_FREE = 1536 << 20  # use RAM only while this much tmpfs stays free
SHM_RUN_CAP = 1 << 30  # new calls fall back to disk once a run holds this much
PACKAGE_NAME = re.compile(r"[\w./-]+", re.ASCII)
NONSPACE = re.compile(r"\S")


def duration(seconds):
    if isinstance(seconds, bool) or not isinstance(seconds, (int, float)) or not math.isfinite(seconds) or seconds < 0:
        raise ValueError("invalid test duration")
    return seconds


def read_event(line):
    try:
        event = json.loads(line)
        return event if isinstance(event, dict) else {}
    except json.JSONDecodeError:
        return {}


def anchored(names):
    return "^(" + "|".join(re.escape(name) for name in sorted(set(names))) + ")$"


def load_durations(path=DURATIONS):
    try:
        raw = json.loads(Path(path).read_text(encoding="utf-8"))
    except FileNotFoundError:
        return {}
    packages = raw.get("packages", {})
    result = {}
    for package, record in packages.items():
        tests = {name: duration(seconds) for name, seconds in record.get("tests", {}).items()}
        if any(not NAME.fullmatch(name) for name in tests):
            raise ValueError(f"invalid top-level test name in {package}")
        result[PREFIX.rstrip("/") if package == "." else PREFIX + package] = {"seconds": duration(record.get("seconds", sum(tests.values()))), "tests": tests}
    return result


DECLARED = re.compile(r"^func ((?:Test|Example|Fuzz)(?:[^a-z\W]\w*)?)\(", re.M)


def declared_tests(package):
    """Top-level test names declared in a package's _test.go files."""
    directory = ROOT / package.removeprefix(PREFIX) if package.startswith(PREFIX) else ROOT
    names = set()
    for path in sorted(directory.glob("*_test.go")):
        names.update(DECLARED.findall(path.read_text(encoding="utf-8")))
    names.discard("TestMain")
    return names


def units_for(packages, durations, bins, declared=declared_tests, package_skip=None):
    """Return planning units: whole packages, or one test of a split package.

    A package is split when it alone would take more than half a bin. Its
    recorded tests become separate units. Tests its source declares that the
    record does not name yet (a slice or PR adding tests) also become separate
    units, each estimated at the package's mean recorded test time, so a batch
    of new tests spreads across bins instead of landing in one call. One
    remainder unit still runs every test neither list names, so nothing is
    left out.
    """
    package_skip = package_skip or {}
    total = sum(durations.get(p, {}).get("seconds", UNKNOWN_PACKAGE_SECONDS) for p in packages)
    target = total / bins
    units = []
    for package in packages:
        record = durations.get(package)
        if record is None:
            units.append({"package": package, "seconds": UNKNOWN_PACKAGE_SECONDS})
        elif bins > 1 and record["seconds"] > target / 2 and len(record["tests"]) > 1:
            for name, seconds in record["tests"].items():
                units.append({"package": package, "test": name, "seconds": seconds})
            mean = max(sum(record["tests"].values()) / len(record["tests"]), UNKNOWN_TESTS_SECONDS)
            excluded = set(package_skip.get(package, ()))
            new = sorted(declared(package) - set(record["tests"]) - excluded)
            for name in new:
                units.append({"package": package, "test": name, "seconds": mean})
            units.append({"package": package, "remainder": sorted(set(record["tests"]).union(new, excluded)), "seconds": UNKNOWN_TESTS_SECONDS})
        else:
            units.append({"package": package, "seconds": record["seconds"]})
    return units


def pack(units, bins):
    """Longest-processing-time-first: deterministic and near-balanced."""
    def key(unit):
        return (-unit["seconds"], unit["package"], unit.get("test", ""), "remainder" in unit)
    loads = [0.0] * bins
    result = [[] for _ in range(bins)]
    for unit in sorted(units, key=key):
        index = min(range(bins), key=lambda i: (loads[i], i))
        result[index].append(unit)
        loads[index] += unit["seconds"]
    return result


def invocations(units, skip, package_skip=None):
    """Merge one bin's units into `go test` calls: one per package and kind.

    package_skip adds exact top-level names to every call of that package.
    """
    package_skip = package_skip or {}
    whole, tests, rest = {}, {}, {}
    for unit in units:
        package = unit["package"]
        if "test" in unit:
            entry = tests.setdefault(package, [0.0, []])
            entry[1].append(unit["test"])
        elif "remainder" in unit:
            entry = rest.setdefault(package, [0.0, unit["remainder"]])
        else:
            entry = whole.setdefault(package, [0.0, None])
        entry[0] += unit["seconds"]
    def skips(package, *names):
        return sorted(set(skip).union(package_skip.get(package, ()), *names))

    calls = []
    for package, (seconds, _) in whole.items():
        calls.append({"package": package, "run": ".", "skip": skips(package), "seconds": seconds})
    for package, (seconds, names) in tests.items():
        calls.append({"package": package, "run": anchored(names), "skip": skips(package), "seconds": seconds})
    for package, (seconds, known) in rest.items():
        calls.append({"package": package, "run": ".", "skip": skips(package, known), "seconds": seconds, "remainder": True})
    # Remainders hold unrecorded tests whose real length is unknown; run them
    # first so a long one does not finish alone after every other call.
    return sorted(calls, key=lambda call: (not call.get("remainder"), -call["seconds"], call["package"], call["run"]))


def active_tests(go, packages, race=False):
    """Map each runnable name to the files declaring it in this build."""
    if not packages:
        return {}
    output = subprocess.run([go, "list", race_flag(race), "-json", *packages],
                            cwd=ROOT, check=True, capture_output=True, text=True).stdout
    decoder = json.JSONDecoder()
    files = {}
    position = 0
    while (remaining := NONSPACE.search(output, position)) is not None:
        record, position = decoder.raw_decode(output, remaining.start())
        package = record["ImportPath"]
        if package not in packages or package in files:
            raise ValueError("invalid or duplicate Go test inventory")
        filenames = (record.get("TestGoFiles") or []) + (record.get("XTestGoFiles") or [])
        files[package] = [str(Path(record["Dir"]) / name) for name in filenames]
    if set(files) != set(packages):
        raise ValueError("incomplete Go test inventory")
    # Unlike sharding estimates, these names can exclude a test entirely.
    # Parse declarations instead of guessing from text in fixtures or comments.
    helper = Path(__file__).resolve().with_name("go-test-inventory.go")
    paths = [path for group in files.values() for path in group]
    parsed = json.loads(subprocess.run([go, "run", race_flag(race), str(helper)], cwd=ROOT, check=True,
                                       input=json.dumps(paths), stdout=subprocess.PIPE, text=True).stdout)
    names = {package: {} for package in packages}
    for package, paths in files.items():
        for path in paths:
            for name in parsed[path]:
                names[package].setdefault(name, set()).add(path)
    return names


def predeploy_split(packages, durations, changed, slow, race, plain_tests, race_tests):
    """Split check-predeploy between a plain and a race run.

    Shared tests recorded at `slow` seconds or more run plain; other shared
    tests run with race. Mode-specific tests run in their available mode.
    Unchanged packages run whole in the plain run, with only mode-specific
    race declarations selected in the race run.
    """
    changed = set(changed)
    plain_names, race_skips = {}, {}
    for p in changed:
        plain = plain_tests.get(p, {})
        instrumented = race_tests.get(p, {})
        recorded = durations.get(p, {}).get("tests", {})
        # -run and -skip operate on names. If their declarations differ,
        # select the name in both modes so neither implementation is lost.
        shared = {n for n in plain if plain[n] == instrumented.get(n)}
        race_skips[p] = {n for n in shared if n in recorded and recorded[n] >= slow}
        plain_names[p] = (plain.keys() - shared) | race_skips[p]
    if race:
        selected = [p for p in packages if p in changed]
        adjusted = dict(durations)
        for p in selected:
            if p in durations:
                record = durations[p]
                tests = {n: s for n, s in record["tests"].items() if n in race_tests[p] and n not in race_skips[p]}
                adjusted[p] = {"seconds": max(0.0, record["seconds"] - sum(s for n, s in record["tests"].items() if n not in tests)), "tests": tests}
        # The plain run covers unchanged packages, but cannot execute race-only
        # declarations. Select those names exactly, including different implementations
        # with the same name, without repeating names whose declarations are shared.
        units = [{"package": p, "test": n, "seconds": durations.get(p, {}).get("tests", {}).get(n, UNKNOWN_TESTS_SECONDS)}
                 for p in packages if p not in changed for n in sorted(race_tests.get(p, {}))
                 if race_tests[p][n] != plain_tests.get(p, {}).get(n)]
        return selected, adjusted, {p: sorted(names) for p, names in race_skips.items() if names}, units
    selected = [p for p in packages if p not in changed]
    units = [{"package": p, "test": n, "seconds": durations.get(p, {}).get("tests", {}).get(n, UNKNOWN_TESTS_SECONDS)}
             for p in packages if p in changed for n in sorted(plain_names[p])]
    return selected, durations, {}, units


def go_packages(go, patterns, race=False):
    output = subprocess.run([go, "list", race_flag(race), *patterns],
                            cwd=ROOT, check=True, capture_output=True, text=True).stdout
    packages = output.split()
    if not packages or len(packages) != len(set(packages)) or any(
            not (p == PREFIX.rstrip("/") or p.startswith(PREFIX)) or not PACKAGE_NAME.fullmatch(p) for p in packages):
        raise ValueError("invalid or duplicate Go package inventory")
    return packages


def changed_packages(go, packages, base):
    """Packages whose directory has changes since base, including uncommitted work."""
    def names(*args):
        output = subprocess.check_output(["git", *args], cwd=ROOT, text=True)
        return set(output.rstrip("\0").split("\0")) - {""}
    files = names("diff", "--no-renames", "--name-only", "-z", base, "--")
    files |= names("ls-files", "--others", "--exclude-standard", "-z")
    by_directory = {p.removeprefix(PREFIX) if p.startswith(PREFIX) else ".": p for p in packages}
    selected = set()
    for file in files:
        directory = Path(file).parent
        parts = directory.parts
        if "testdata" in parts:
            directory = Path(*parts[:parts.index("testdata")])
        if file in ("go.mod", "go.sum") or directory.as_posix() not in by_directory:
            return list(packages)
        selected.add(by_directory[directory.as_posix()])
    return [p for p in packages if p in selected]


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


def import_graph(go, packages, race=False):
    """Each package's imports, including test imports in the selected build mode."""
    template = "{{.ImportPath}}{{range .Imports}} {{.}}{{end}}{{range .TestImports}} {{.}}{{end}}{{range .XTestImports}} {{.}}{{end}}"
    output = subprocess.run([go, "list", race_flag(race), "-f", template, *packages],
                            cwd=ROOT, check=True, capture_output=True, text=True).stdout
    return {fields[0]: set(fields[1:]) for fields in map(str.split, output.splitlines()) if fields}


class TempPlacement:
    """Choose each go test call's TMPDIR: a per-run tmpfs directory while it
    has room, otherwise the default disk temp directory. CI (CI=true) always
    uses the default."""

    def __init__(self, enabled=True, shm=SHM, min_free=SHM_MIN_FREE, cap=SHM_RUN_CAP):
        self.shm, self.min_free, self.cap = shm, min_free, cap
        self.dir = None
        self.disk = None
        if enabled and os.environ.get("CI") != "true" and shm.is_dir() and os.access(shm, os.W_OK):
            try:
                clean_stale_runs(shm)
                if not (os.statvfs(shm).f_flag & os.ST_NOEXEC) and self.free() >= min_free:
                    self.dir = Path(tempfile.mkdtemp(prefix=f"{SHM_PREFIX}{os.getpid()}-", dir=shm))
            except OSError:
                # Optional tmpfs placement can fail despite the byte check
                # (inode/quota exhaustion, mount or permission changes).
                # Keep the inherited disk temp environment in that case.
                self.dir = None

    def prepare_disk(self):
        # Own the fallback files and logs as well, even on a disk-only run.
        if os.environ.get("CI") != "true" and os.name == "posix":
            root = Path(tempfile.gettempdir())
            clean_stale_runs(root, require_marker=True)
            self.disk = Path(tempfile.mkdtemp(prefix=f"{SHM_PREFIX}{os.getpid()}-", dir=root))
            (self.disk / ".fc-go-tests").touch()

    def free(self):
        stats = os.statvfs(self.shm)
        return stats.f_bavail * stats.f_frsize

    def env(self):
        """Environment for the next call, or None for the inherited one."""
        if self.dir is None or directory_bytes(self.dir) >= self.cap or self.free() < self.min_free:
            return self.disk_env()
        # go test gives the test binary GOTMPDIR as its TMPDIR when GOTMPDIR is
        # set, so the go command's short-lived link directory shares the run
        # directory (and its cap) with the test files.
        env = {**os.environ, "TMPDIR": str(self.dir)}
        env.pop("GOTMPDIR", None)
        return env

    def disk_env(self):
        if self.disk is not None:
            env = {**os.environ, "TMPDIR": str(self.disk)}
            env.pop("GOTMPDIR", None)
            return env

    def close(self):
        if self.disk is not None:
            shutil.rmtree(self.disk, ignore_errors=True)
            self.disk = None
        if self.dir is not None:
            shutil.rmtree(self.dir, ignore_errors=True)
            self.dir = None


def directory_bytes(path):
    total = 0
    for root, _, files in os.walk(path):
        for name in files:
            try:
                total += os.lstat(os.path.join(root, name)).st_size
            except OSError:
                pass
    return total


def pid_alive(pid):
    try:
        os.kill(pid, 0)
    except ProcessLookupError:
        return False
    except PermissionError:
        return True
    return True


def clean_stale_runs(shm=SHM, *, require_marker=False):
    """Remove private directories of runs that are no longer alive (a killed run cannot clean up)."""
    for entry in shm.glob(SHM_PREFIX + "*"):
        match = re.fullmatch(re.escape(SHM_PREFIX) + r"([1-9]\d{0,8})-.+", entry.name)
        if not match or entry.is_symlink() or not entry.is_dir():
            continue
        if require_marker and not (entry / ".fc-go-tests").is_file():
            continue
        try:
            if entry.stat().st_uid == os.getuid() and not pid_alive(int(match[1])):
                shutil.rmtree(entry, ignore_errors=True)
        except FileNotFoundError:
            pass  # another runner cleaned up first


def run_call(go, call, race, timeout, log_dir, index, cache=False, env=None, owner=None):
    command = [go, "test", "-json", *([] if cache else ["-count=1"]), f"-timeout={timeout}", "-run", call["run"]]
    command.append(race_flag(race))
    if call["skip"]:
        command += ["-skip", anchored(call["skip"])]
    command.append(call["package"])
    log = Path(log_dir) / f"{index:04}.json"
    started = time.monotonic()
    with log.open("x", encoding="utf-8") as output:
        code = (owner.run(command, stdout=output, stderr=subprocess.STDOUT, env=env)
                if owner else subprocess.run(command, cwd=ROOT, stdout=output, stderr=subprocess.STDOUT, env=env).returncode)
    return code, time.monotonic() - started, log


# A call whose failures look like a real breakage is not retried.
RETRY_MAX_TESTS = 5


def completed_tests(log, package, expected):
    """Read exact test outcomes only from a complete ordinary package run."""
    running, finished = set(), {}
    started, terminal = False, False
    try:
        lines = log.read_text(encoding="utf-8").splitlines()
    except UnicodeError:
        return {}
    for line in lines:
        event = read_event(line)
        if not event or event.get("Package") != package or terminal:
            return {}
        action, test = event.get("Action"), event.get("Test")
        if action == "start" and test is None and not started:
            started = True
        elif not started:
            return {}
        elif action == "run" and isinstance(test, str) and test not in running and test not in finished:
            running.add(test)
        elif action in ("pass", "fail", "skip") and test is not None:
            if not isinstance(test, str) or test not in running:
                return {}
            running.remove(test)
            finished[test] = action
            if action == "fail" and "/" not in test:
                if not NAME.fullmatch(test):
                    return {}
        elif action in ("pass", "fail", "skip") and test is None:
            if action != expected or running:
                return {}
            terminal = True
        elif action == "output":
            output = event.get("Output", "")
            if not isinstance(output, str) or re.search(r"(?m)^(?:panic:|fatal error:|WARNING: DATA RACE|runtime:|signal:|exit status (?!1\b)|\*\*\* Test (?:killed|I/O incomplete))", output):
                return {}
        elif action not in ("pause", "cont", "bench"):
            return {}
    return finished if terminal else {}


def retryable_failed_tests(log, package, code):
    if code != 1:
        return {}
    # go test can suppress the exit status after printing test output.
    # A custom TestMain can fail after m.Run(), indistinguishable in JSON
    # from a normal named failure. Keep such calls failed without retry.
    directory = ROOT / package.removeprefix(PREFIX) if package.startswith(PREFIX) else ROOT
    if any(b"TestMain" in path.read_bytes() for path in directory.glob("*_test.go")):
        return {}
    tests = completed_tests(log, package, "fail")
    groups = {}
    for name, action in tests.items():
        if action == "fail":
            parent = name.partition("/")[0]
            if tests.get(parent) != "fail":
                return {}
            groups.setdefault(parent, set()).add(name)
    return groups


def retry_passed(log, package, required):
    # A skipped subtest can leave its parent green. Require every original
    # failure in this group to have a matching pass in the retry.
    tests = completed_tests(log, package, "pass")
    return all(tests.get(name) == "pass" for name in required) and "fail" not in tests.values()


def failure_text(log):
    """Plain go test output for a failed call, from its JSON events."""
    text = []
    for line in log.read_text(encoding="utf-8", errors="replace").splitlines():
        try:
            event = json.loads(line)
        except json.JSONDecodeError:
            text.append(line + "\n")
            continue
        if event.get("Action") == "output":
            text.append(event.get("Output", ""))
    return "".join(text)


def observe(log_dir):
    """Top-level test and package call durations from one run's JSON logs."""
    observed = {}
    for log in sorted(Path(log_dir).glob("**/*.json")):
        for line in log.read_text(encoding="utf-8", errors="replace").splitlines():
            try:
                event = json.loads(line)
            except json.JSONDecodeError:
                continue
            package, test, action = event.get("Package", ""), event.get("Test"), event.get("Action")
            if not isinstance(package, str) or not (package == PREFIX.rstrip("/") or package.startswith(PREFIX)) or action not in ("pass", "fail", "skip") or "Elapsed" not in event:
                continue
            elapsed = duration(event["Elapsed"])
            entry = observed.setdefault(package[len(PREFIX):] if package.startswith(PREFIX) else ".", {"seconds": 0.0, "tests": {}})
            if test is None:
                entry["seconds"] += elapsed
            elif isinstance(test, str) and NAME.fullmatch(test):
                entry["tests"][test] = entry["tests"].get(test, 0.0) + elapsed
    return observed


def record(log_dirs, path=DURATIONS, replace=False, source="Manually supplied Go test JSON logs (mode and scope unverified); unobserved timing hints retained"):
    """Merge top-level test and package durations from JSON logs into the file.

    Each directory holds one run's logs. With several runs, each test and
    package gets its median, so one slow runner does not move the split.
    replace drops a recorded package's tests that no run reported (renamed
    or deleted); use it only for full-suite runs.
    """
    if isinstance(log_dirs, (str, Path)):
        log_dirs = [log_dirs]
    try:
        existing = json.loads(Path(path).read_text(encoding="utf-8"))
    except FileNotFoundError:
        existing = {"packages": {}}
    packages = existing.setdefault("packages", {})
    before = json.dumps(packages, sort_keys=True)
    runs = [observe(d) for d in log_dirs]
    for package in sorted(set().union(*runs)):
        seen = [run[package] for run in runs if package in run]
        names = set().union(*(entry["tests"] for entry in seen))
        tests = {n: round(statistics.median(e["tests"][n] for e in seen if n in e["tests"]), 2) for n in names}
        current = packages.setdefault(package, {"seconds": 0.0, "tests": {}})
        if replace:
            current["tests"] = tests
        else:
            current.setdefault("tests", {}).update(tests)
        # Split runs report each call separately; keep the larger whole figure.
        calls = statistics.median(entry["seconds"] for entry in seen)
        current["seconds"] = round(max(calls, sum(current["tests"].values())), 2)
        current["tests"] = dict(sorted(current["tests"].items()))
    existing["packages"] = dict(sorted(packages.items()))
    if before != json.dumps(packages, sort_keys=True):
        existing["source"] = source
        # The previous source/supplement described different measured values.
        existing.pop("supplement", None)
    Path(path).write_text(json.dumps(existing, indent=1, sort_keys=True) + "\n", encoding="utf-8")


def module_package(package):
    return isinstance(package, str) and (package == PREFIX.rstrip("/") or package.startswith(PREFIX))


def complete_timing_files(directory, shards=12):
    logs = sorted(Path(directory).glob("**/shard-*.json"))
    expected = {f"shard-{shard}.json" for shard in range(shards)}
    if len(logs) != shards or {log.name for log in logs} != expected:
        raise ValueError("expected complete, unique shard timing files")
    for log in logs:
        terminal = False
        pending = set()
        for line in log.read_text(encoding="utf-8").splitlines():
            event = read_event(line)
            if (event.get("Action") not in {"pass", "skip"} or "Elapsed" not in event
                    or not module_package(event.get("Package", ""))):
                raise ValueError(f"incomplete or failed timing evidence: {log.name}")
            duration(event["Elapsed"])
            # A package can appear in multiple calls. A test after its
            # terminal opens another call that must also finish.
            if event.get("Test") is None:
                terminal = True
                pending.discard(event["Package"])
            else:
                pending.add(event["Package"])
        if not terminal or pending:
            raise ValueError(f"missing terminal package timing evidence: {log.name}")
    return logs


def refresh(path=DURATIONS, runs=6, shards=12, repository=PREFIX.removeprefix("github.com/").rstrip("/")):
    """Record the median of the latest successful develop push runs' race timings."""
    listing = json.loads(subprocess.run(
        ["gh", "api", f"repos/{repository}/actions/workflows/ci.yml/runs?branch=develop&event=push&status=success&per_page=30"],
        check=True, capture_output=True, text=True).stdout)
    with tempfile.TemporaryDirectory(prefix="fc-race-durations-") as directory:
        used, witnesses = [], []
        for run in listing["workflow_runs"]:
            run_id, attempt, sha = run.get("id"), run.get("run_attempt"), run.get("head_sha")
            if (not isinstance(run_id, int) or run_id < 1 or not isinstance(attempt, int) or attempt < 1
                    or not isinstance(sha, str) or not re.fullmatch(r"[0-9a-f]{40}", sha)):
                continue
            target = Path(directory) / str(run_id)
            # Select only the exact successful attempt's artifacts. A partial
            # rerun must not accidentally combine proof from earlier attempts.
            pattern = f"go-test-durations-*-{sha}-attempt-{attempt}"
            done = subprocess.run(["gh", "run", "download", str(run_id), "-R", repository, "-p", pattern, "-D", str(target)],
                                  capture_output=True, text=True)
            # A run that reused heavy results or lost a shard has no full set.
            if done.returncode == 0:
                try:
                    logs = complete_timing_files(target, shards)
                    if any(log.parent.name != f"go-test-durations-{log.stem.removeprefix('shard-')}-{sha}-attempt-{attempt}" for log in logs):
                        raise ValueError("timings belong to another comparison or attempt")
                except ValueError:
                    continue
                used.append(target)
                witnesses.append(f"{run_id} attempt {attempt} ({sha})")
            if len(used) == runs:
                break
        if not used:
            raise SystemExit("no successful develop run with a full set of race timings")
        record(used, path, replace=True, source="Median of verified successful develop push race timing artifacts: " + "; ".join(witnesses) + "; unobserved package timing hints retained")
    print(f"recorded the median of {len(used)} develop runs: " + " ".join(p.name for p in used))


BALANCE_WARN_MINUTES = 2.0


def balance(log_dir, warn=BALANCE_WARN_MINUTES):
    """Report how far the slowest race shard ran past the average one.

    Reads each shard's timing file (shard-N.json) from one CI run and sums
    its package times. Returns the report lines; never fails the run.
    """
    shards = {}
    for path in sorted(Path(log_dir).glob("**/shard-*.json")):
        total = 0.0
        for line in path.read_text(encoding="utf-8", errors="replace").splitlines():
            try:
                event = json.loads(line)
            except json.JSONDecodeError:
                continue
            if event.get("Test") is None and event.get("Action") in ("pass", "fail") and "Elapsed" in event:
                total += event["Elapsed"]
        shards[path.stem] = total / 60
    if len(shards) < 2:
        return [f"Race shard balance: {len(shards)} shard timing file(s) found; nothing to compare."]
    mean = statistics.mean(shards.values())
    slowest = max(shards, key=shards.get)
    gap = shards[slowest] - mean
    lines = [f"Race shard test minutes: " + " ".join(f"{name.removeprefix('shard-')}={minutes:.1f}" for name, minutes in sorted(shards.items(), key=lambda item: int(item[0].removeprefix("shard-"))))]
    lines.append(f"Slowest shard {slowest.removeprefix('shard-')} ran {gap:.1f} min past the average ({mean:.1f} min).")
    if gap > warn:
        lines.append(f"::warning::The slowest race shard ran {gap:.1f} min past the average. The recorded test timings have drifted: run make race-durations-refresh and commit the result with the next batch.")
    return lines


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    sub = parser.add_subparsers(dest="command", required=True)
    plan_parser = sub.add_parser("plan", help="print the calls one shard would run")
    run_parser = sub.add_parser("run", help="run a shard's calls on concurrent workers")
    record_parser = sub.add_parser("record", help="record full-suite go test -json timing logs (one directory per run; the median of several) in the durations file")
    record_parser.add_argument("logs", type=Path, nargs="+")
    record_parser.add_argument("--durations", type=Path, default=DURATIONS)
    balance_parser = sub.add_parser("balance", help="report how far the slowest race shard of one CI run ran past the average (never fails)")
    balance_parser.add_argument("logs", type=Path)
    refresh_parser = sub.add_parser("refresh", help="record the median race timings of the latest successful develop push runs (needs gh)")
    refresh_parser.add_argument("--runs", type=int, default=6)
    refresh_parser.add_argument("--durations", type=Path, default=DURATIONS)
    for p in (plan_parser, run_parser):
        p.add_argument("--packages", default="./...", help="go list patterns, space separated")
        p.add_argument("--shards", type=int, default=1)
        p.add_argument("--shard", type=int, default=0)
        p.add_argument("--jobs", type=int, default=0, help="concurrent go test processes (default: CPU count, at most 8)")
        p.add_argument("--race", action=argparse.BooleanOptionalAction, default=True)
        p.add_argument("--run", default=".", help="custom -run filter; disables test splitting")
        p.add_argument("--skip", default="", help="exact top-level test names to skip, separated by |")
        p.add_argument("--changed-since", metavar="REF", help="only packages with changes since REF (including uncommitted work) and the packages that import them")
        p.add_argument("--durations", type=Path, default=DURATIONS)
        p.add_argument("--predeploy-base", metavar="REF", help="check-predeploy split: with --race, changed packages minus slow tests; with --no-race, unchanged packages plus the slow tests of changed ones")
        p.add_argument("--slow-seconds", type=float, default=10.0, help="recorded race seconds from which --predeploy-base runs a test without race")
    run_parser.add_argument("--timeout", default="20m")
    run_parser.add_argument("--keep-logs", type=Path, help="write go test -json logs here")
    run_parser.add_argument("--record", action="store_true", help="update the durations file from this run")
    run_parser.add_argument("--cache", action="store_true", help="allow go test result caching (local reruns); CI always runs fresh")
    run_parser.add_argument("--retry-failed", action="store_true", help="rerun each failed test once; report one that then passes as flaky instead of failing (local checks only)")
    run_parser.add_argument("--disk-temp", action="store_true", help="keep test temp files on disk instead of a capped tmpfs directory")
    args = parser.parse_args()
    if args.command == "record":
        record(args.logs, args.durations)
        return 0
    if args.command == "balance":
        try:
            print("\n".join(balance(args.logs)))
        except Exception as error:  # a report only: never fail the run
            print(f"Race shard balance could not be read: {error}")
        return 0
    if args.command == "refresh":
        refresh(args.durations, args.runs)
        return 0
    go = os.environ.get("GO", "go")
    if args.command == "run" and os.environ.get("CI") == "true" and (args.cache or args.retry_failed):
        parser.error("CI requires fresh tests and does not accept retry-to-pass")
    if args.shards < 1 or not 0 <= args.shard < args.shards:
        parser.error("invalid shard selection")
    jobs = args.jobs or min(8, os.cpu_count() or 1)
    skip = [name for name in args.skip.split("|") if name]
    if any(not NAME.fullmatch(name) for name in skip):
        parser.error("--skip takes exact top-level test names")
    if args.command == "run" and args.record and (
            not args.race or args.shards != 1
            or args.run != "." or skip or args.changed_since or args.predeploy_base
            or args.cache or args.retry_failed):
        parser.error("--record requires a full, unfiltered, unsharded fresh race run of selected packages without retry")
    if args.predeploy_base and (args.changed_since or args.run != "." or args.shards != 1):
        parser.error("--predeploy-base excludes --changed-since, --run and sharding")
    if args.command == "run":
        # File permission tests expect this, whatever the calling shell uses.
        os.umask(0o022)
    # Pin local moving refs before any planning reads or test invocations.
    for field in ("changed_since", "predeploy_base"):
        if ref := getattr(args, field):
            try:
                setattr(args, field, pin_commit(ref, ROOT))
            except (OSError, subprocess.CalledProcessError) as error:
                parser.error(f"invalid {field} commit: {error}")
    packages = go_packages(go, args.packages.split(), race=args.race)
    if args.changed_since:
        # Requested patterns restrict the result, not intermediate imports.
        universe = packages
        if args.packages.split() != ["./..."]:
            universe = list(dict.fromkeys([*go_packages(go, ["./..."], race=args.race), *packages]))
        changed = changed_packages(go, universe, args.changed_since)
        selected = with_dependents(changed, (import_graph(go, universe, race=args.race),)) if changed else set()
        packages = [p for p in packages if p in selected]
        if not packages:
            print("No Go packages changed since " + args.changed_since)
            return 0
    durations = load_durations(args.durations)
    if args.run != ".":
        durations = {p: {"seconds": r["seconds"], "tests": {}} for p, r in durations.items()}
    package_skip, extra_units = {}, []
    declared = declared_tests
    if args.predeploy_base:
        other_packages = go_packages(go, args.packages.split(), race=not args.race)
        plain_packages, race_packages = (other_packages, packages) if args.race else (packages, other_packages)
        changed = set(changed_packages(go, list(dict.fromkeys(plain_packages + race_packages)), args.predeploy_base))
        plain_tests = active_tests(go, plain_packages)
        race_tests = active_tests(go, race_packages, race=True)
        packages, durations, package_skip, extra_units = predeploy_split(packages, durations, changed, args.slow_seconds, args.race, plain_tests, race_tests)
        if args.race:
            declared = lambda p: set(race_tests[p])
        if not packages and not extra_units:
            print("No Go tests for this half of check-predeploy")
            return 0
    shard_units = pack(units_for(packages, durations, args.shards * jobs, declared=declared, package_skip=package_skip) + extra_units, args.shards)[args.shard]
    workers = [invocations(units, skip, package_skip) for units in pack(shard_units, jobs)]
    if args.run != ".":
        workers = [[dict(call, run=args.run) for call in calls] for calls in workers]
    if args.command == "plan":
        for index, calls in enumerate(workers):
            print(f"worker {index}: {sum(c['seconds'] for c in calls):.0f}s planned")
            for call in calls:
                print(f"  {call['package'][len(PREFIX):]} run={call['run'][:80]} skip={len(call['skip'])} ~{call['seconds']:.0f}s")
        return 0
    if not any(workers):
        parser.error("empty shard")
    sys.path.insert(0, str(Path(__file__).resolve().parent))
    import machine_lock
    inherited = machine_lock._inherited(machine_lock.lock_path())
    with machine_lock.held("go-tests.py " + " ".join(sys.argv[1:])) as turn:
        with LocalRunOwner(machine_lock, inherited, turn.lock_fd if turn else None) as owner:
            placement = TempPlacement(enabled=not args.disk_temp, shm=SHM)
            try:
                placement.prepare_disk()
                result = run_workers(go, args, jobs, workers, skip, placement, owner)
            finally:
                placement.close()
            return owner.status() or result


class LocalRunOwner:
    """Stop new calls on cancellation and settle admitted children before unlock.

    Direct runs own each group. Under a verified ancestor holder, keep children
    in the wrapper's group so its TERM/KILL still reaches the entire workload.
    A signal aimed at only that nested runner stops new calls and waits for its
    active calls; it cannot safely signal an ancestor's group itself.
    """
    def __init__(self, machine_lock, inherited, lock_fd=None):
        self.machine_lock = machine_lock
        self.inherited = inherited
        self.lock_fd = lock_fd
        self.interrupted = None

    def __enter__(self):
        signals = self.machine_lock.cancellation_signals() if self.machine_lock else (signal.SIGINT, signal.SIGTERM)
        self.handlers = {sig: signal.getsignal(sig) for sig in signals}
        for sig in self.handlers:
            signal.signal(sig, self.remember)
        return self

    def __exit__(self, *_):
        for sig, handler in self.handlers.items():
            signal.signal(sig, handler)

    def remember(self, signum, _frame):
        if self.interrupted is None:
            self.interrupted = signum

    def status(self):
        return 128 + self.interrupted if self.interrupted is not None else None

    def run(self, command, **kwargs):
        if self.interrupted is not None:
            return self.status()
        if self.inherited:
            return subprocess.Popen(command, cwd=ROOT, start_new_session=False, **kwargs).wait()
        if self.lock_fd is None:
            return self.machine_lock.run_group(command, lambda: self.interrupted, cwd=ROOT, **kwargs)
        with self.machine_lock.watched_command(command, self.lock_fd) as (shim, fds, drain):
            return self.machine_lock.run_group(shim, lambda: self.interrupted, cwd=ROOT,
                                               pass_fds=fds, drain_phase=drain, **kwargs)


def fresh_log_dir(path):
    """Preserve previous evidence; never mix a new call with stale run logs."""
    path.mkdir(parents=True, exist_ok=True)
    if any(path.iterdir()):
        raise ValueError("test log directory must be empty; choose a new directory")


def run_workers(go, args, jobs, workers, skip, placement=None, owner=None):
    mode = "race" if args.race else "plain"
    if args.keep_logs:
        try:
            fresh_log_dir(args.keep_logs)
        except ValueError as error:
            print(str(error), file=sys.stderr)
            return 1
    if owner and owner.status() is not None:
        return owner.status()
    all_packages = sorted({call["package"] for calls in workers for call in calls})
    print(f"Building {len(all_packages)} {mode} test packages", flush=True)
    build = [go, "test", "-count=1", "-run", "^$", f"-p={jobs}", race_flag(args.race), *all_packages]
    env = placement.disk_env() if placement else None
    code = (owner.run(build, env=env, stdout=subprocess.DEVNULL) if owner else
            subprocess.run(build, env=env, cwd=ROOT, stdout=subprocess.DEVNULL).returncode)
    if owner and owner.status() is not None:
        return owner.status()
    if code != 0:
        if owner:
            owner.run(build, env=env)
            if owner.status() is not None:
                return owner.status()
        else:
            subprocess.run(build, env=env, cwd=ROOT)
        return 1
    temp_dir = None if args.keep_logs else Path(tempfile.mkdtemp(prefix="fc-go-tests-", dir=placement.disk if placement else None))
    log_dir = args.keep_logs or temp_dir
    try:
        return run_logged(go, args, jobs, workers, skip, mode, log_dir, placement, owner)
    finally:
        # Logs are only read during the run; a kept directory is the caller's.
        if temp_dir:
            shutil.rmtree(temp_dir, ignore_errors=True)


def run_logged(go, args, jobs, workers, skip, mode, log_dir, placement=None, owner=None):
    fresh_log_dir(log_dir)
    started = time.monotonic()
    failed = []
    counter = iter(range(1_000_000))

    def worker(calls):
        results = []
        for call in calls:
            if owner and owner.status() is not None:
                break
            env = placement.env() if placement else None
            code, seconds, log = run_call(go, call, args.race, args.timeout, log_dir, next(counter), args.cache, env, owner)
            label = call["package"][len(PREFIX):] + ("" if call["run"] == "." and len(call["skip"]) <= len(skip) else " (slice)")
            print(f"{'ok  ' if code == 0 else 'FAIL'} {label} {seconds:.0f}s", flush=True)
            results.append((code, call, log))
        return results

    with concurrent.futures.ThreadPoolExecutor(max_workers=jobs) as pool:
        for results in pool.map(worker, workers):
            failed += [(code, call, log) for code, call, log in results if code != 0]
    if owner and owner.status() is not None:
        return owner.status()
    # --retry-failed: run each failed test once more, alone. One that passes
    # is reported as flaky rather than failing the whole check; it is never
    # hidden. More than RETRY_MAX_TESTS failures in a call, or a failure with
    # no named test (build error, panic), are treated as real and not retried.
    flaky = []
    flaky_calls = 0
    retry_failures = []
    if args.retry_failed and failed:
        still = []
        for code, call, log in failed:
            if owner and owner.status() is not None:
                return owner.status()
            groups = retryable_failed_tests(log, call["package"], code)
            names = sorted(groups)
            if not names or len(names) > RETRY_MAX_TESTS:
                still.append((code, call, log))
                continue
            recovered = []
            unresolved = []
            for name in names:
                if owner and owner.status() is not None:
                    return owner.status()
                retry = dict(call, run=anchored([name]), skip=skip)
                env = placement.env() if placement else None
                retry_code, seconds, retry_log = run_call(go, retry, args.race, args.timeout, log_dir, next(counter), False, env, owner)
                if owner and owner.status() is not None:
                    return owner.status()
                if retry_code == 0 and not retry_passed(retry_log, call["package"], groups[name]):
                    print(f"retry missing a confirmed pass for {name}", flush=True)
                    retry_code = 1
                label = call["package"][len(PREFIX):]
                print(f"{'flaky' if retry_code == 0 else 'FAIL '} retry {label} {name} {seconds:.0f}s", flush=True)
                if retry_code == 0:
                    recovered.append(name)
                else:
                    unresolved.append((retry_code, retry, retry_log))
            if recovered:
                flaky.append((call, log, recovered))
            if unresolved:
                # A retry is evidence for just its selected test. Retain
                # the original failed call and each persistent retry log,
                # but count that call only once in the summary.
                still.append((code, call, log))
                retry_failures.extend(unresolved)
            else:
                flaky_calls += 1
        failed = still
    for call, log, names in flaky:
        print(f"\n--- flaky (failed, then passed on retry): {call['package']} {' '.join(names)}", flush=True)
        sys.stdout.write(failure_text(log))
    for _, call, log in failed + retry_failures:
        print(f"\n--- output of failed {call['package']} -run {call['run'][:200]}", flush=True)
        sys.stdout.write(failure_text(log))
    flaky_note = f", {flaky_calls} flaky (passed on retry)" if flaky_calls else ""
    print(f"\n{mode} tests: {sum(map(len, workers)) - len(failed) - flaky_calls} calls passed{flaky_note}, {len(failed)} failed, {time.monotonic() - started:.0f}s on {jobs} workers")
    if owner and owner.status() is not None:
        return owner.status()
    if args.record and not failed and not flaky:
        record(log_dir, args.durations, source="Local fresh whole-package race run of selected packages; unobserved timing hints retained")
    if owner and owner.status() is not None:
        return owner.status()
    return 1 if failed else 0


if __name__ == "__main__":
    sys.exit(main())
