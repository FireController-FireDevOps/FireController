import contextlib
from functools import partial
import importlib.util
import inspect
import io
import shutil
import sys
import json
import os
import subprocess
import time
from unittest import mock
import re
import tempfile
import unittest
from pathlib import Path

ROOT = Path(__file__).resolve().parents[2]
SCRIPT = Path(__file__).with_name("go-tests.py")
SPEC = importlib.util.spec_from_file_location("go_tests", SCRIPT)
GO = importlib.util.module_from_spec(SPEC)
sys.modules[SPEC.name] = GO
SPEC.loader.exec_module(GO)
P = GO.PREFIX


def durations():
    big = {f"TestBig{i:03}": float(i % 7 + 1) for i in range(60)}
    return {
        P + "internal/big": {"seconds": sum(big.values()), "tests": big},
        P + "internal/small": {"seconds": 5.0, "tests": {"TestSmall": 5.0}},
        P + "cmd/fc": {"seconds": 20.0, "tests": {"TestA": 10.0, "TestB": 10.0}},
    }


def plan(packages, record, shards, jobs):
    shard_units = GO.pack(GO.units_for(packages, record, shards * jobs), shards)
    return [[GO.invocations(units, ["TestBudget"]) for units in GO.pack(units, jobs)] for units in shard_units]


class PlanTests(unittest.TestCase):
    def test_isolated_planner_and_fixture_import_use_trusted_sibling(self):
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            (root / "local_check_settings.py").write_text("raise RuntimeError('untrusted module')\n")
            env = dict(os.environ, PYTHONPATH=directory)
            for args in ([str(SCRIPT.resolve()), "plan", "--no-race", "--jobs", "1",
                          "--packages", "./internal/strictjson"],
                         ["-c", "import importlib.util, sys; "
                          "spec = importlib.util.spec_from_file_location('fixture_go_tests', sys.argv[1]); "
                          "module = importlib.util.module_from_spec(spec); sys.modules[spec.name] = module; "
                          "spec.loader.exec_module(module); print(module.race_flag(False))", str(SCRIPT.resolve())]):
                result = subprocess.run([sys.executable, "-I", *args], cwd=root, env=env,
                                        capture_output=True, text=True)
                self.assertEqual(result.returncode, 0, result.stdout + result.stderr)
                self.assertIn("internal/strictjson run=." if args[0] != "-c" else "-race=false", result.stdout)

    packages = [P + "internal/big", P + "internal/small", P + "cmd/fc", P + "internal/new"]

    def selected(self, call, names):
        run = re.compile(call["run"])
        skip = re.compile(GO.anchored(call["skip"])) if call["skip"] else None
        return {n for n in names if run.search(n) and not (skip and skip.fullmatch(n))}

    def test_every_recorded_and_new_test_runs_exactly_once(self):
        record = durations()
        actual = {p: set(r["tests"]) for p, r in record.items()}
        actual[P + "internal/big"] |= {"TestBigNew", "ExampleBig", "FuzzBig"}
        actual[P + "internal/new"] = {"TestNew"}
        for shards, jobs in [(1, 1), (1, 8), (3, 4), (12, 3)]:
            seen = {}
            for workers in plan(self.packages, record, shards, jobs):
                for calls in workers:
                    for call in calls:
                        for name in self.selected(call, actual[call["package"]]):
                            key = (call["package"], name)
                            seen[key] = seen.get(key, 0) + 1
            expected = {(p, n) for p, names in actual.items() for n in names}
            self.assertEqual(set(seen), expected, (shards, jobs))
            self.assertEqual(set(seen.values()), {1}, (shards, jobs))

    def test_declared_new_tests_spread_as_their_own_units(self):
        # A slice adding many tests the record does not know (FireController
        # #139): each is planned at the package mean, not lumped into one
        # remainder, and every test still runs exactly once.
        record = durations()
        new = {f"TestBigAdded{i:02}" for i in range(30)}
        declared = lambda package: set(record[package]["tests"]) | new if package == P + "internal/big" else set()
        actual = {p: set(r["tests"]) for p, r in record.items()}
        actual[P + "internal/big"] |= new | {"TestBigUndeclared"}
        actual[P + "internal/new"] = {"TestNew"}
        units = GO.units_for(self.packages, record, 12, declared)
        mean = max(sum(record[P + "internal/big"]["tests"].values()) / 60, GO.UNKNOWN_TESTS_SECONDS)
        self.assertEqual({u["test"]: u["seconds"] for u in units if u.get("test", "").startswith("TestBigAdded")}, {n: mean for n in new})
        seen = {}
        for units in GO.pack(units, 12):
            for call in GO.invocations(units, []):
                for name in self.selected(call, actual[call["package"]]):
                    seen[(call["package"], name)] = seen.get((call["package"], name), 0) + 1
        self.assertEqual(set(seen), {(p, n) for p, names in actual.items() for n in names})
        self.assertEqual(set(seen.values()), {1})

    def test_declared_tests_reads_package_sources(self):
        self.assertEqual(GO.declared_tests(P + "internal/no-such-package"), set())
        with tempfile.TemporaryDirectory() as root, mock.patch.object(GO, "ROOT", Path(root)):
            package = Path(root, "internal/pkg")
            package.mkdir(parents=True)
            package.joinpath("a_test.go").write_text("func TestMain(m *testing.M) {}\nfunc TestOne(t *testing.T) {}\nfunc Testing(t *testing.T) {}\nfunc Testable() {}\n  func TestIndented() {}\nfunc ExampleOne() {}\nfunc FuzzOne(f *testing.F) {}\n")
            package.joinpath("a.go").write_text("func TestNotATestFile(t *testing.T) {}\n")
            self.assertEqual(GO.declared_tests(P + "internal/pkg"), {"TestOne", "ExampleOne", "FuzzOne"})

    def test_budget_tests_are_always_skipped(self):
        for workers in plan(self.packages, durations(), 3, 4):
            for calls in workers:
                for call in calls:
                    self.assertIn("TestBudget", call["skip"])

    def test_long_packages_split_and_bins_balance(self):
        units = GO.units_for(self.packages, durations(), 8)
        self.assertGreater(sum(u["package"] == P + "internal/big" for u in units), 1)
        self.assertEqual(sum(u["package"] == P + "internal/small" for u in units), 1)
        loads = [sum(u["seconds"] for u in b) for b in GO.pack(units, 8)]
        self.assertLess(max(loads) - min(loads), 8)

    def test_one_bin_runs_whole_packages(self):
        units = GO.units_for(self.packages, durations(), 1)
        self.assertEqual(len(units), len(self.packages))

    def test_plan_is_deterministic(self):
        self.assertEqual(plan(self.packages, durations(), 6, 4), plan(list(reversed(self.packages)), durations(), 6, 4))

    def test_record_keeps_top_level_tests_and_package_time(self):
        with tempfile.TemporaryDirectory() as directory:
            logs = Path(directory) / "logs"
            logs.mkdir()
            events = [
                {"Action": "pass", "Package": P + "internal/x", "Test": "TestOne", "Elapsed": 1.5},
                {"Action": "pass", "Package": P + "internal/x", "Test": "TestOne/sub", "Elapsed": 1.0},
                {"Action": "fail", "Package": P + "internal/x", "Test": "TestTwo", "Elapsed": 2.0},
                {"Action": "pass", "Package": P + "internal/x", "Elapsed": 4.0},
                {"Action": "output", "Package": P + "internal/x", "Output": "ok\n"},
            ]
            (logs / "0000.json").write_text("\n".join(map(json.dumps, events)) + "\nnot json\n")
            path = Path(directory) / "durations.json"
            GO.record(logs, path)
            loaded = GO.load_durations(path)[P + "internal/x"]
            self.assertEqual(loaded["tests"], {"TestOne": 1.5, "TestTwo": 2.0})
            self.assertEqual(loaded["seconds"], 4.0)

    def test_record_takes_the_median_of_several_runs_and_drops_stale_names(self):
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            path = root / "durations.json"
            path.write_text(json.dumps({"packages": {"internal/x": {"seconds": 9.0, "tests": {"TestOld": 9.0, "TestOne": 9.0}}}}))
            runs = []
            for index, (one, two, whole) in enumerate([(1.0, 2.0, 3.0), (3.0, 4.0, 7.0), (9.0, 6.0, 15.0)]):
                run = root / f"run{index}" / "go-test-durations-0-abc"
                run.mkdir(parents=True)
                events = [
                    {"Action": "pass", "Package": P + "internal/x", "Test": "TestOne", "Elapsed": one},
                    {"Action": "pass", "Package": P + "internal/x", "Test": "TestTwo", "Elapsed": two},
                    {"Action": "pass", "Package": P + "internal/x", "Elapsed": whole},
                ]
                (run / "shard-0.json").write_text("\n".join(map(json.dumps, events)) + "\n")
                runs.append(run.parent)
            GO.record(runs, path, replace=True)
            loaded = GO.load_durations(path)[P + "internal/x"]
            self.assertEqual(loaded["tests"], {"TestOne": 3.0, "TestTwo": 4.0})
            self.assertEqual(loaded["seconds"], 7.0)
            # A local run merges: names it did not run keep their record.
            path.write_text(json.dumps({"packages": {"internal/x": {"seconds": 9.0, "tests": {"TestOld": 9.0}}}}))
            GO.record(runs[0], path)
            self.assertEqual(GO.load_durations(path)[P + "internal/x"]["tests"], {"TestOld": 9.0, "TestOne": 1.0, "TestTwo": 2.0})

    def test_balance_warns_only_past_two_minutes(self):
        with tempfile.TemporaryDirectory() as directory:
            for shard, minutes in enumerate([10.0, 10.0, 14.0]):
                folder = Path(directory) / f"go-test-durations-{shard}-abc"
                folder.mkdir()
                events = [{"Action": "pass", "Package": P + "internal/x", "Elapsed": minutes * 60},
                          {"Action": "pass", "Package": P + "internal/x", "Test": "TestOne", "Elapsed": 99.0}]
                (folder / f"shard-{shard}.json").write_text("\n".join(map(json.dumps, events)) + "\n")
            lines = GO.balance(directory)
            self.assertIn("Slowest shard 2 ran 2.7 min past the average (11.3 min).", lines)
            self.assertTrue(lines[-1].startswith("::warning::") and "make race-durations-refresh" in lines[-1])
            self.assertFalse(any(line.startswith("::warning::") for line in GO.balance(directory, warn=3.0)))
        self.assertEqual(len(GO.balance("/nonexistent")), 1)

    def test_balance_report_never_fails_validate(self):
        workflow = (Path(__file__).resolve().parents[2] / ".github/workflows/ci.yml").read_text()
        if "- name: Report race shard balance" in workflow:
            step = workflow[workflow.index("- name: Report race shard balance"):]
            step = step[:step.index("\n\n")]
            self.assertIn("continue-on-error: true", step)
            self.assertIn("go-tests.py balance", step)
        else:
            # S01 retains the existing exact validation workflow; timing
            # reports may be local only and must never enter the gate.
            self.assertNotIn("go-tests.py balance", workflow)
        with mock.patch.object(sys, "argv", ["go-tests.py", "balance", "/nonexistent"]), contextlib.redirect_stdout(io.StringIO()):
            self.assertEqual(GO.main(), 0)

    def test_refresh_expects_ci_shard_count(self):
        workflow = (Path(__file__).resolve().parents[2] / ".github/workflows/ci.yml").read_text()
        shards = inspect.signature(GO.refresh).parameters["shards"].default
        matrix = re.search(r"^        shard: \$\{\{ fromJSON\(needs.changes.outputs.race_shards \|\| '(\[[0-9,]+\])'\) \}\}$", workflow, re.M)
        self.assertIsNotNone(matrix)
        self.assertEqual(json.loads(matrix[1]), list(range(shards)))

    def test_refresh_accepts_only_complete_exact_attempt_evidence(self):
        sha = "a" * 40
        with tempfile.TemporaryDirectory() as directory:
            output = Path(directory) / "durations.json"
            runs = [{"id": 1, "run_attempt": 2, "head_sha": sha},
                    {"id": 2, "run_attempt": 3, "head_sha": sha}]
            event = {"Action": "pass", "Package": GO.MODULE + "/internal/core", "Elapsed": 10}
            def fake(command, **kwargs):
                if command[:2] == ["gh", "api"]:
                    return subprocess.CompletedProcess(command, 0, stdout=json.dumps({"workflow_runs": runs}))
                run_id = int(command[3])
                attempt = runs[run_id - 1]["run_attempt"]
                self.assertEqual(command[command.index("-p") + 1], f"go-test-durations-*-{sha}-attempt-{attempt}")
                target = Path(command[command.index("-D") + 1])
                for shard in range(2):
                    artifact_attempt = 1 if run_id == 1 and shard == 1 else attempt
                    folder = target / f"go-test-durations-{shard}-{sha}-attempt-{artifact_attempt}"
                    folder.mkdir(parents=True)
                    (folder / f"shard-{shard}.json").write_text(json.dumps(event) + "\n")
                return subprocess.CompletedProcess(command, 0)
            with mock.patch.object(GO.subprocess, "run", side_effect=fake), contextlib.redirect_stdout(io.StringIO()) as message:
                GO.refresh(output, runs=1, shards=2)
            self.assertIn("develop runs: 2", message.getvalue())
            self.assertEqual(GO.load_durations(output)[GO.MODULE + "/internal/core"]["seconds"], 20)
            source = json.loads(output.read_text())["source"]
            self.assertIn(f"2 attempt 3 ({sha})", source)
            self.assertNotIn("1 attempt 2", source)

    def test_complete_timing_files_require_each_shard_terminal_package(self):
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            case = {"Action": "pass", "Package": GO.MODULE + "/internal/core", "Test": "TestOne", "Elapsed": 1}
            package = {"Action": "pass", "Package": GO.MODULE + "/internal/core", "Elapsed": 2}
            (root / "shard-0.json").write_text(json.dumps(package) + "\n")
            (root / "shard-1.json").write_text(json.dumps(case) + "\n")
            with self.assertRaisesRegex(ValueError, "missing terminal package"):
                GO.complete_timing_files(root, 2)
            other = {**case, "Package": case["Package"] + "/other"}
            for tail in (case, other):
                with self.subTest(tail=tail):
                    (root / "shard-1.json").write_text(json.dumps(package) + "\n" + json.dumps(tail) + "\n")
                    with self.assertRaisesRegex(ValueError, "missing terminal package"):
                        GO.complete_timing_files(root, 2)
            events = [case, other, package, {**package, "Package": other["Package"]}, case, package]
            (root / "shard-1.json").write_text("".join(json.dumps(event) + "\n" for event in events))
            self.assertEqual(len(GO.complete_timing_files(root, 2)), 2)
            (root / "shard-1.json").write_text(json.dumps(package) + "\n")
            nested = root / "unrelated"
            nested.mkdir()
            (nested / "shard-1.json").write_text(json.dumps(package) + "\n")
            with self.assertRaisesRegex(ValueError, "complete, unique"):
                GO.complete_timing_files(root, 2)

    def test_remainder_calls_run_first_in_their_worker(self):
        for workers in plan(self.packages, durations(), 1, 4):
            for calls in workers:
                flags = [bool(call.get("remainder")) for call in calls]
                self.assertEqual(flags, sorted(flags, reverse=True))

    @staticmethod
    def declarations(inventory):
        return {p: {n: {"fixture_test.go"} for n in names} for p, names in inventory.items()}

    def test_predeploy_split_runs_every_test_once_and_slow_tests_plain(self):
        record = durations()
        actual = {p: set(r["tests"]) for p, r in record.items()}
        actual[P + "internal/big"] |= {"TestBigNew"}
        actual[P + "internal/new"] = {"TestNew"}
        changed = [P + "internal/big", P + "cmd/fc", P + "internal/new"]
        slow = 6.0
        for jobs in (1, 4, 8):
            seen = {}
            for race in (False, True):
                packages, adjusted, package_skip, extra = GO.predeploy_split(
                    self.packages, record, changed, slow, race, self.declarations(actual), self.declarations(actual))
                for units in GO.pack(GO.units_for(packages, adjusted, jobs) + extra, jobs):
                    for call in GO.invocations(units, ["TestBudget"], package_skip):
                        for name in self.selected(call, actual[call["package"]]):
                            seen.setdefault((call["package"], name), []).append(race)
            expected = {(p, n) for p, names in actual.items() for n in names}
            self.assertEqual(set(seen), expected, jobs)
            for (package, name), runs in seen.items():
                self.assertEqual(len(runs), 1, (package, name))
                recorded = record.get(package, {}).get("tests", {}).get(name)
                want_race = package in changed and not (recorded is not None and recorded >= slow)
                self.assertEqual(runs[0], want_race, (package, name))

    def test_predeploy_split_preserves_mode_specific_tests_and_skips(self):
        package = P + "internal/big"
        record = {package: {"seconds": 35, "tests": {"TestSharedSlow": 10, "TestRaceSlow": 11,
                   "TestPlainKnown": 9, "TestSharedFast": 1, "TestDeleted": 4}}}
        plain = {package: {"TestSharedSlow", "TestSharedFast", "TestSharedUnknown",
                           "TestPlainKnown", "TestPlainUnknown", "TestSkipped"}}
        race = {package: {"TestSharedSlow", "TestSharedFast", "TestSharedUnknown",
                          "TestRaceSlow", "TestRaceUnknown", "TestSkipped"}}
        seen = {}
        for mode, inventory in ((False, plain), (True, race)):
            packages, adjusted, package_skip, extra = GO.predeploy_split(
                [package], record, [package], 6, mode, self.declarations(plain), self.declarations(race))
            units = GO.units_for(packages, adjusted, 4, declared=inventory.__getitem__, package_skip=package_skip) + extra
            for bucket in GO.pack(units, 4):
                for call in GO.invocations(bucket, ["TestSkipped"], package_skip):
                    for name in self.selected(call, inventory[package]):
                        seen.setdefault(name, []).append(mode)
        self.assertEqual(seen, {"TestSharedSlow": [False], "TestPlainKnown": [False],
            "TestPlainUnknown": [False], "TestSharedFast": [True], "TestSharedUnknown": [True],
            "TestRaceSlow": [True], "TestRaceUnknown": [True]})

    def test_temp_placement_uses_tmpfs_until_the_cap_then_disk(self):
        with tempfile.TemporaryDirectory() as directory:
            shm = Path(directory)
            env = dict(os.environ)
            env.pop("CI", None)
            with mock.patch.dict(os.environ, env, clear=True):
                placement = GO.TempPlacement(shm=shm, min_free=0, cap=1000)
                try:
                    first = placement.env()
                    self.assertEqual(Path(first["TMPDIR"]).parent, shm)
                    self.assertTrue(Path(first["TMPDIR"]).name.startswith(f"{GO.SHM_PREFIX}{os.getpid()}-"))
                    self.assertNotIn("GOTMPDIR", first)
                    (Path(first["TMPDIR"]) / "store.sqlite").write_bytes(b"x" * 1000)
                    self.assertIsNone(placement.env())
                finally:
                    placement.close()
                self.assertEqual(list(shm.iterdir()), [])
                # Too little free tmpfs, or CI, keeps the default temp directory.
                self.assertIsNone(GO.TempPlacement(shm=shm, min_free=1 << 62).env())
            with mock.patch.dict(os.environ, {**env, "CI": "true"}, clear=True):
                self.assertIsNone(GO.TempPlacement(shm=shm, min_free=0).env())
            self.assertIsNone(GO.TempPlacement(enabled=False, shm=shm, min_free=0).env())

    def test_temp_placement_falls_back_if_tmpfs_directory_creation_fails(self):
        with tempfile.TemporaryDirectory() as directory:
            shm = Path(directory)
            unrelated = shm / 'unrelated'
            unrelated.mkdir()
            env = {**os.environ, 'CI': 'false', 'TMPDIR': '/ordinary-disk', 'GOTMPDIR': '/ordinary-go-temp'}
            with mock.patch.dict(os.environ, env, clear=True), \
                 mock.patch.object(GO.tempfile, 'mkdtemp', side_effect=OSError('tmpfs quota exhausted')) as create:
                placement = GO.TempPlacement(shm=shm, min_free=0)
                create.assert_called_once()
                self.assertIsNone(placement.dir)
                self.assertIsNone(placement.env())
                self.assertEqual(os.environ['TMPDIR'], '/ordinary-disk')
                self.assertEqual(os.environ['GOTMPDIR'], '/ordinary-go-temp')
                placement.close()
                self.assertEqual(list(shm.iterdir()), [unrelated])

    def test_stale_cleanup_removes_dead_runs_and_old_leftovers_only(self):
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            dead = subprocess.Popen(["true"])
            dead.wait()
            for name in (f"{GO.SHM_PREFIX}{dead.pid}-x", f"{GO.SHM_PREFIX}{os.getpid()}-y", "other"):
                (root / name).mkdir()
            GO.clean_stale_runs(root)
            self.assertEqual(sorted(p.name for p in root.iterdir()), sorted([f"{GO.SHM_PREFIX}{os.getpid()}-y", "other"]))
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            for name in ("TestOld1", "go-build1", "TestNew2", "keep-old"):
                (root / name).mkdir()
            old = time.time() - 2 * GO.STALE_SECONDS
            for name in ("TestOld1", "go-build1", "keep-old"):
                os.utime(root / name, (old, old))
            self.assertEqual(GO.clean_stale_temp(root), 2)
            self.assertEqual(sorted(p.name for p in root.iterdir()), ["TestNew2", "keep-old"])

    def test_committed_durations_load(self):
        record = GO.load_durations()
        self.assertTrue(record)
        self.assertTrue(all(r["seconds"] >= 0 for r in record.values()))


class SelectionTests(unittest.TestCase):
    def setUp(self):
        # Scope and shallow-worktree routines issue Git commands in-process.
        env = {k: v for k, v in os.environ.items() if not k.startswith("GIT_")}
        env.update(GIT_CONFIG_GLOBAL=os.devnull, GIT_CONFIG_NOSYSTEM="1")
        patcher = mock.patch.dict(os.environ, env, clear=True)
        patcher.start()
        self.addCleanup(patcher.stop)

    def test_predeploy_make_pins_one_base_before_both_passes(self):
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            shutil.copyfile(ROOT / "Makefile", root / "Makefile")
            settings = root / "tools/ci/local_check_settings.py"
            settings.parent.mkdir(parents=True)
            shutil.copyfile(ROOT / "tools/ci/local_check_settings.py", settings)

            def git(*args):
                return subprocess.check_output(["git", *args], cwd=root, text=True,
                                               stderr=subprocess.DEVNULL).strip()

            git("init", "-q")
            git("-c", "user.name=Fixture", "-c", "user.email=fixture@example.test",
                "commit", "--allow-empty", "-qm", "base")
            base = git("rev-parse", "HEAD")
            git("update-ref", "refs/heads/race-base", base)
            git("-c", "user.name=Fixture", "-c", "user.email=fixture@example.test",
                "commit", "--allow-empty", "-qm", "candidate")
            head = git("rev-parse", "HEAD")
            runner = root / "runner.py"
            runner.write_text(
                "import subprocess, sys\n"
                "from pathlib import Path\n"
                "args = sys.argv[1:]\n"
                "with Path('passes').open('a') as output:\n"
                "    output.write(args[1] + ' ' + args[args.index('--predeploy-base') + 1] + '\\n')\n"
                "subprocess.run(['git', 'update-ref', 'refs/heads/race-base', 'HEAD'], check=True)\n"
            )
            env = {k: v for k, v in os.environ.items() if k not in ("MAKEFLAGS", "MFLAGS", "MAKEFILES")}
            command = ["make", "test-predeploy", "MAKE=true", f"GO_TESTS={sys.executable} {runner}"]
            result = subprocess.run([*command, "RACE_BASE=race-base"], cwd=root, env=env,
                                    capture_output=True, text=True)
            self.assertEqual(result.returncode, 0, result.stdout + result.stderr)
            self.assertEqual(git("rev-parse", "race-base"), head)
            self.assertEqual((root / "passes").read_text().splitlines(),
                             [f"--no-race {base}", f"--race {base}"])
            (root / "passes").unlink()
            refused = subprocess.run([*command, "RACE_BASE=missing-base"], cwd=root, env=env,
                                     capture_output=True, text=True)
            self.assertNotEqual(refused.returncode, 0)
            self.assertFalse((root / "passes").exists())

    def test_pr_race_uses_direct_owners_in_both_trees_and_falls_back_when_unknown(self):
        prefix = GO.MODULE + "/"
        core, client, daemon, tool = (prefix + part for part in ("internal/core", "internal/client", "cmd/fcd", "cmd/tool"))
        before = ({core, client, daemon, tool}, {
            "internal/core/service.go": {core},
            "internal/core/schema.sql": {core, daemon},
            "cmd/tool/remove.go": {tool},
        })
        after = ({core, client, daemon}, {
            "internal/core/service.go": {core},
            "internal/core/schema.sql": {core, client},
            "cmd/fcd/new_test.go": {daemon},
        })
        for status, path, expected in [
            ("M", "internal/core/service.go", {core}),
            ("M", "internal/core/schema.sql", {core, client, daemon}),
            ("A", "cmd/fcd/new_test.go", {daemon}),
        ]:
            with self.subTest(path=path):
                self.assertEqual(GO.affected_packages([(status, path)], before, after, lambda _: False), sorted(expected))
        for change in [[], [("M", "go.mod")], [("M", "tools/ci/README.md")],
                       [("M", "cmd/fcd/unknown.json")], [("T", "internal/core/service.go")],
                       [("D", "cmd/tool/remove.go")], [("M", "cmd/fcd/new_test.go")]]:
            with self.subTest(change=change), self.assertRaises(ValueError):
                GO.affected_packages(change, before, after, lambda _: False)

    def test_owned_non_go_paths_keep_their_required_witness(self):
        browser = GO.MODULE + "/internal/webui"
        mcp = GO.MODULE + "/internal/mcpadapter"
        daemon = GO.MODULE + "/cmd/fcd"
        unrelated = GO.MODULE + "/internal/backup"
        wake = GO.MODULE + "/tools/wake"
        core = GO.MODULE + "/internal/core"
        inventory = (
            {browser, mcp, daemon, unrelated, wake, core},
            {"tools/wake/codexresume.go": {wake}},
        )
        cases = [
            ([("M", "webapp/src/App.tsx")], {browser}),
            ([("D", "webapp/src/old.ts")], {browser}),
            ([("M", "webapp/src/project-event-types.ts")], {browser, core}),
            ([("M", "docs/mcp.md")], {mcp}),
            ([("M", "tools/wake/codexresume.go")], {wake}),
            ([("M", "tools/wake/codexresume_socket_other.go")], {wake}),
            ([("M", "tools/packagedsmoke/browser.mjs"), ("M", "docs/mcp.md")], {mcp}),
        ]
        for changes, expected in cases:
            with self.subTest(changes=changes):
                self.assertEqual(GO.affected_packages(changes, inventory, inventory, lambda _: False), sorted(expected))
        for path in ("webapp/package-lock.json", ".github/workflows/ci.yml", "tools/packagedsmoke/other.mjs", "tools/wake/install.sh", "webapp/src/generated/api-types.ts"):
            with self.subTest(path=path), self.assertRaises(ValueError):
                GO.affected_packages([("M", path)], inventory, inventory, lambda _: False)

    @unittest.skipUnless(shutil.which(os.environ.get("GO", "go")), "go is not installed")
    def test_pr_race_scope_checks_actual_packages_and_merge_parents_in_shallow_checkout(self):
        prefix = GO.MODULE + "/"
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            source, shallow = root / "source", root / "shallow"

            def git(cwd, *args):
                return subprocess.check_output(["git", "-C", str(cwd), *args], text=True).strip()

            git(root, "init", "-q", str(source))
            git(source, "config", "user.name", "CI fixture")
            git(source, "config", "user.email", "ci@example.invalid")
            daemon = source / "internal/daemon/daemon.go"
            daemon.parent.mkdir(parents=True)
            daemon.write_text("package daemon\n")
            (source / "go.mod").write_text(f"module {GO.MODULE}\n\ngo 1.27\n")
            client = source / "cmd/fc"
            client.mkdir(parents=True)
            (client / "main.go").write_text(f'package main\nimport _ "{prefix}internal/daemon"\nfunc main() {{}}\n')
            git(source, "add", ".")
            git(source, "commit", "-qm", "base")
            base = git(source, "rev-parse", "HEAD")
            daemon.write_text("package daemon\n\nfunc NewFunction() {}\n")
            git(source, "commit", "-qam", "daemon")
            head = git(source, "rev-parse", "HEAD")
            tree = git(source, "rev-parse", "HEAD^{tree}")
            merge = git(source, "commit-tree", tree, "-p", base, "-p", head, "-m", "merge")
            git(source, "branch", "merge", merge)
            git(root, "clone", "-q", "--depth=1", "--branch", "merge", source.as_uri(), str(shallow))
            git(shallow, "fetch", "-q", "--depth=1", "origin", base)
            daemon_pkg = prefix + "internal/daemon"
            output = io.StringIO()
            go = os.environ.get("GO", "go")
            with (mock.patch.object(GO, "ROOT", shallow),
                  mock.patch.object(GO, "ci_load_durations", return_value={daemon_pkg: (3000, {})})):
                with contextlib.redirect_stdout(output):
                    GO.pr_race_scope(go, base, merge, head)
                self.assertEqual(output.getvalue(), f"packages={daemon_pkg}\nshards=[0]\n")
                with self.assertRaisesRegex(ValueError, "expected PR merge"):
                    GO.pr_race_scope(go, base, merge, base)

    def test_changed_local_files_select_reverse_imports_and_fall_back_for_shared_changes(self):
        leaf = GO.MODULE + "/internal/leaf"
        importer = GO.MODULE + "/internal/importer"
        transitive = GO.MODULE + "/cmd/seam"
        independent = GO.MODULE + "/internal/other"
        packages = [leaf, importer, transitive, independent]
        owners = GO.ci_changed_packages(packages, ["internal/leaf/testdata/fixture.json"])
        self.assertEqual(owners, {leaf})
        imports = {leaf: set(), importer: {leaf}, transitive: {importer}, independent: set()}
        self.assertEqual(GO.with_dependents(owners, (imports,)), {leaf, importer, transitive})
        for path in ("go.mod", ".github/workflows/ci.yml", "internal/deleted/old.go"):
            self.assertEqual(GO.ci_changed_packages(packages, [path]), set(packages))

    def test_changed_files_match_testdata_as_a_directory_component(self):
        parent = GO.MODULE + "/internal/leaf"
        package = parent + "/testdatafoo"
        for path in ("testdatafoo/leaf_test.go", "testdatafoo/testdata/nested/fixture.json"):
            with self.subTest(path=path):
                self.assertEqual(GO.ci_changed_packages([parent, package], [f"internal/leaf/{path}"]), {package})

    @unittest.skipUnless(sys.platform == "linux", "tmpfs shortcut is Linux-only")
    def test_local_tmpfs_keeps_scoped_tests_and_cleans_its_own_directory(self):
        leaf = GO.MODULE + "/internal/leaf"
        other = GO.MODULE + "/internal/elsewhere"
        with tempfile.TemporaryDirectory() as directory:
            tmpfs = Path(directory)
            with (mock.patch.object(GO, "TMPFS", tmpfs),
                  mock.patch.object(GO.os, "statvfs") as stat,
                  mock.patch.object(GO, "pin_commit", return_value="1" * 40) as pin,
                  mock.patch.object(GO, "packages_from", return_value=[leaf, other]),
                  mock.patch.object(GO, "import_graph", return_value={leaf: set(), other: set()}),
                  mock.patch.object(GO.subprocess, "check_output", return_value="internal/leaf/leaf_test.go\0"),
                  mock.patch.object(GO.subprocess, "run") as run,
                  mock.patch.dict(os.environ, {"CI": "false", "GOTMPDIR": "/other"})):
                def check_scratch(command, *, cwd, env):
                    self.assertEqual(command[-1], leaf)
                    path = Path(env["TMPDIR"])
                    self.assertEqual(path.parent, tmpfs)
                    self.assertTrue(path.is_dir())
                    self.assertNotIn("GOTMPDIR", env)
                    return subprocess.CompletedProcess(command, 7)

                stat.return_value.f_flag = 0
                stat.return_value.f_frsize = 4096
                stat.return_value.f_bavail = GO.TMPFS_MIN_FREE // 4096
                run.side_effect = check_scratch
                self.assertEqual(GO.run_changed("go", "base", "1m", True), 7)
                pin.assert_called_once_with("base", GO.ROOT)
                self.assertFalse(list(tmpfs.iterdir()))

                run.side_effect = None
                run.return_value.returncode = 0
                for flags, blocks in [(os.ST_NOEXEC, GO.TMPFS_MIN_FREE // 4096), (0, 1)]:
                    stat.return_value.f_flag = flags
                    stat.return_value.f_bavail = blocks
                    self.assertEqual(GO.run_changed("go", "base", "1m", True), 0)
                    self.assertNotIn("env", run.call_args.kwargs)

    def test_every_recorded_and_new_name_has_one_owner(self):
        backup = GO.BACKUP
        ordinary = GO.MODULE + "/internal/whole"
        new = GO.MODULE + "/internal/new"
        recorded = {f"TestCase{i:03}": float(i % 7 + 1) for i in range(60)}
        durations = {backup: (200, recorded), ordinary: (50, {"TestWhole": 50})}
        packages = [backup, ordinary, new]
        plan = GO.ci_pack(GO.ci_units_for(packages, durations))
        self.assertEqual(plan, GO.ci_pack(GO.ci_units_for(reversed(packages), durations)))
        calls = [call for units in plan for call in GO.ci_invocations(units, durations)]
        names = {backup: [*recorded, "TestCase000", "TestCase000Suffix", "ExampleNew", "FuzzNew"],
                 ordinary: ["TestWhole", "TestNewInWhole"], new: ["TestNew"]}
        for package, inventory in names.items():
            for name in inventory:
                count = sum(c.package == package and re.search(c.run, name) is not None and
                            not (c.skip and re.fullmatch(c.skip, name)) for c in calls)
                self.assertEqual(count, 1, (package, name))
        self.assertEqual(sum(c.remainder for c in calls), 1)

    def test_declared_new_tests_spread_and_each_runs_once(self):
        backup = GO.BACKUP
        recorded = {f"TestCase{i:03}": 20.0 for i in range(60)}
        added = {f"TestAdded{i:02}" for i in range(40)}
        durations = GO.with_declared({backup: (1200, recorded)}, lambda package: set(recorded) | added)
        self.assertEqual({n: durations[backup][1][n] for n in added}, {n: 20.0 for n in added})
        self.assertEqual(durations[backup][0], 1200 + 40 * 20.0)
        plan = GO.ci_pack(GO.ci_units_for([backup], durations))
        calls = [call for units in plan for call in GO.ci_invocations(units, durations)]
        for name in [*recorded, *added, "TestUndeclared"]:
            count = sum(re.search(c.run, name) is not None and not (c.skip and re.fullmatch(c.skip, name)) for c in calls)
            self.assertEqual(count, 1, name)
        # The forty new tests no longer share one call.
        self.assertLess(max(c.seconds for c in calls), 40 * 20.0)

    def test_declared_tests_reads_package_sources(self):
        with tempfile.TemporaryDirectory() as root, mock.patch.object(GO, "ROOT", Path(root)):
            package = Path(root, "internal/pkg")
            package.mkdir(parents=True)
            package.joinpath("a_test.go").write_text("func TestMain(m *testing.M) {}\nfunc TestOne(t *testing.T) {}\nfunc Testing(t *testing.T) {}\n  func TestIndented() {}\nfunc ExampleOne() {}\nfunc FuzzOne(f *testing.F) {}\n")
            package.joinpath("a.go").write_text("func TestNotATestFile(t *testing.T) {}\n")
            self.assertEqual(GO.declared_tests(GO.MODULE + "/internal/pkg"), {"TestOne", "ExampleOne", "FuzzOne"})
            self.assertEqual(GO.declared_tests(GO.MODULE + "/internal/missing"), set())

    def test_remainder_and_its_recorded_names_share_one_invocation(self):
        durations = {GO.BACKUP: (15, {"TestA": 1, "TestB": 4})}
        units = list(GO.ci_units_for([GO.BACKUP], durations))
        call, = GO.ci_invocations([units[0], units[2]], durations)
        self.assertEqual(call.run, ".")
        self.assertEqual(call.skip, "^(TestB)$")
        self.assertEqual(call.timeout, "30m")
        ordinary, = GO.ci_invocations([GO.Unit(GO.MODULE + "/internal/reviews", 1)], {})
        self.assertEqual(ordinary.timeout, "20m")
        self.assertEqual(call.command("go")[:6], ["go", "test", "-race", "-p=1", "-count=1", "-json"])

    def test_ordinary_budget_exclusions_do_not_drop_other_race_tests(self):
        budget = GO.ordinary_budget_tests()
        self.assertIn("TestCurrentSummaryBulkObservationReplacementUsesOrdinaryWriteBudget", budget)
        package = GO.MODULE + "/internal/reviews"
        unsharded = GO.MODULE + "/internal/coordimport"
        omitted = "TestCurrentSummaryBulkObservationReplacementUsesOrdinaryWriteBudget"
        durations = {package: (20, {omitted: 15, "TestRegular": 1})}
        units = list(GO.ci_units_for([package, unsharded], durations, budget))
        self.assertNotIn(omitted, [u.test for u in units])
        calls = GO.ci_invocations(units, durations, budget)
        for name in (package, unsharded):
            call, = [c for c in calls if c.package == name]
            self.assertIsNotNone(re.fullmatch(call.skip, omitted))
            self.assertIsNone(re.fullmatch(call.skip, omitted + "Other"))
            self.assertIsNotNone(re.search(call.run, "TestRegular"))

    def test_real_size_search_witness_runs_on_every_head_and_only_it_leaves_race(self):
        package = GO.MODULE + "/internal/search"
        witness = "TestSearchStaysSmallAtRealSize"
        budget = GO.ordinary_budget_tests()
        self.assertIn(witness, budget)
        calls = GO.ci_invocations(list(GO.ci_units_for([package], {}, budget)), {}, budget)
        call, = calls
        self.assertIsNotNone(re.fullmatch(call.skip, witness))
        self.assertIsNone(re.fullmatch(call.skip, "TestSearchDeadlineRemainsBounded"))
        workflow = (ROOT / ".github/workflows/ci.yml").read_text()
        static = workflow.split("\n  static:\n", 1)[1].split("\n  linux:\n", 1)[0]
        self.assertIn("if: ${{ !cancelled() }}", static)
        self.assertEqual(static.count("if:"), 1)
        self.assertNotIn("continue-on-error:", static)
        self.assertIn("ref: ${{ github.sha }}", static)
        self.assertIn("set -euo pipefail", static)
        self.assertIn("witness=" + witness, static)
        self.assertIn('go test -race=false -json -count=1 -run "^$witness$" ./internal/search', static)
        self.assertIn('.Test == $witness and .Action == "pass"', static)
        self.assertIn('test "$STATIC_RESULT" = success', (ROOT / "tools/ci/validate-ci.sh").read_text())

    def test_adoption_maximum_batch_uses_ordinary_budget_not_race_shards(self):
        package = GO.MODULE + "/internal/adoptionholds"
        witness = "TestAdoptionObligationsMaximumBatchUsesOrdinaryWriteBudget"
        budget = GO.ordinary_budget_tests()
        durations = {package: (20, {witness: 15, "TestConcurrentExactReplayAndSourceCAS": 1})}
        units = list(GO.ci_units_for([package], durations, budget))
        call, = GO.ci_invocations(units, durations, budget)
        self.assertIsNotNone(re.fullmatch(call.skip, witness))
        self.assertIsNone(re.fullmatch(call.skip, "TestConcurrentExactReplayAndSourceCAS"))

    def test_package_inventory_refuses_empty_invalid_and_duplicate_inputs(self):
        for raw in ["", "other.example/package\n", f"{GO.MODULE}/cmd/fcd\n{GO.MODULE}/cmd/fcd\n"]:
            with self.subTest(inventory=raw), mock.patch.object(GO.subprocess, "check_output", return_value=raw):
                with self.assertRaisesRegex(ValueError, "Go package inventory"):
                    GO.packages_from("go")

    def test_record_only_refreshes_from_complete_shard_evidence(self):
        with tempfile.TemporaryDirectory() as directory:
            source = Path(directory)
            output = source / "durations"
            case = {"Package": GO.BACKUP, "Action": "pass", "Elapsed": 1, "Test": "TestSameName"}
            package = {"Package": GO.BACKUP, "Action": "pass", "Elapsed": 2}
            for shard in range(GO.SHARDS - 1):
                (source / f"shard-{shard}.json").write_text(json.dumps(package) + "\n")
            with self.assertRaisesRegex(ValueError, "timing files"):
                GO.ci_record(source, output, 1234)
            last = source / f"shard-{GO.SHARDS - 1}.json"
            last.write_text(json.dumps({**case, "Action": "fail"}) + "\n")
            with self.assertRaisesRegex(ValueError, "failed timing evidence"):
                GO.ci_record(source, output, 1234)
            self.assertFalse(output.exists())
            last.write_text("\n".join(map(json.dumps, [case, case, package])) + "\n")
            self.assertIsNone(GO.ci_record(source, output, 1234))
            self.assertEqual(GO.ci_load_durations(output),
                             {GO.BACKUP: (GO.SHARDS * 2, {"TestSameName": 2})})

    @unittest.skipUnless(shutil.which(os.environ.get("GO", "go")), "go is not installed")
    def test_go_runs_remainder_and_propagates_failure(self):
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            (root / "go.mod").write_text(f"module {GO.MODULE}\n\ngo 1.27\n")
            (root / "go_test.go").write_text("""package example

import "testing"

func TestKnown(t *testing.T) { t.Fatal("known case failure") }
func TestNew(t *testing.T) { t.Log("remainder case passed") }
""")
            passed_logs = root / "passed"
            failed_logs = root / "failed"
            picked = GO.Call(GO.MODULE, "^(TestKnown)$", "", 1, False)
            rest = GO.Call(GO.MODULE, ".", "^(TestKnown)$", 1, True)
            output = io.StringIO()
            go = os.environ.get("GO", "go")
            with mock.patch.object(GO, "ROOT", root), contextlib.redirect_stdout(output):
                self.assertEqual(GO.run_shard(go, [rest], passed_logs), 0)
                self.assertEqual(GO.run_shard(go, [picked], failed_logs), 1)
            self.assertIn("known case failure", output.getvalue())
            for logs, test, action in ((passed_logs, "TestNew", "pass"), (failed_logs, "TestKnown", "fail")):
                log, = logs.glob("*.json")
                events = [json.loads(line) for line in log.read_text().splitlines()]
                self.assertEqual([(e["Test"], e["Action"]) for e in events if "Test" in e], [(test, action)])

    def test_workflow_has_every_slice_and_requires_each_independent_job(self):
        workflow = (ROOT / ".github/workflows/ci.yml").read_text()
        matrix = re.search(
            r"^        shard: \$\{\{ fromJSON\(needs.changes.outputs.race_shards \|\| '(\[[0-9,]+\])'\) \}\}$",
            workflow, re.MULTILINE,
        )
        self.assertIsNotNone(matrix, "Explicit full fallback matrix is required")
        self.assertEqual(json.loads(matrix[1]), list(range(GO.SHARDS)))
        jobs = set(re.findall(r"^  ([\w-]+):$", workflow.split("\njobs:\n", 1)[1], re.MULTILINE))
        self.assertEqual(jobs, {"changes", "static", "linux", "qualification", "container", "native-smoke", "validate"})
        gate = workflow.split("\n  validate:\n", 1)[1]
        needs = re.search(r"^    needs: \[([^\]]+)\]$", gate, re.MULTILINE)
        self.assertIsNotNone(needs)
        required = {name.strip() for name in needs[1].split(",")}
        self.assertEqual(required, jobs - {"validate"})
        for job in required:
            self.assertIn("needs." + job + ".result", gate)
        self.assertIn("if: ${{ always() }}", gate)
        self.assertIn("fail-fast: false", workflow)
        static = workflow.split("\n  static:\n", 1)[1].split("\n  linux:\n", 1)[0]
        linux = workflow.split("\n  linux:\n", 1)[1].split("\n  qualification:\n", 1)[0]
        self.assertEqual(len(re.findall(r"^        run: make vet$", static, re.MULTILINE)), 1)
        self.assertIn('python3 tools/ci/go-tests.py run --shard "$SHARD"', linux)
        self.assertNotIn("vet", linux)
        self.assertIn("run: make workflow-check ci-selection-check fmt-check docs-check browser-check", workflow)
        for command in ["make build", 'make offsite-smoke RCLONE="$RUNNER_TEMP/rclone"']:
            self.assertIn("run: " + command, workflow)
        for command in ["make smoke", "make browser-smoke", "make test-budgets"]:
            self.assertIn("run: python3 -I tools/ci/unless-source-failed.py -- " + command, workflow)
        makefile = (ROOT / "Makefile").read_text()
        self.assertIn("test: test-race\n\t$(MAKE) test-budgets\n\t$(MAKE) vet", makefile)
        self.assertIn("GO_TEST_TIMEOUT ?= 20m", makefile)
        self.assertIn("$(GO_TESTS) run --race", makefile)
        self.assertIn("--timeout '$(GO_TEST_TIMEOUT)'", makefile)
        self.assertIn("--run '$(GO_TEST_RUN)'", makefile)
        self.assertIn("--packages '$(GO_TEST_PACKAGES)'", makefile)
        self.assertIn("GO_TEST_PACKAGES ?= ./...", makefile)
        self.assertIn("GO_TEST_RUN ?= .", makefile)
        self.assertIn("--skip '$(ORDINARY_BUDGET_TESTS)'", makefile)
        budget_target = makefile.split("\ntest-budgets:\n", 1)[1].split("\nvet:\n", 1)[0]
        for test in re.search(r"(?m)^ORDINARY_BUDGET_TESTS := (.+)$", makefile)[1].split("|"):
            self.assertRegex(test, r"^\$\([A-Z_]+\)$")
            self.assertIn(test, budget_target)
        qualification = workflow.split("\n  qualification:\n", 1)[1].split("\n  native-smoke:\n", 1)[0]
        self.assertIn("run: python3 -I tools/ci/unless-source-failed.py -- make test-budgets", qualification)
        self.assertEqual(workflow.count("cache: true"), 1)
        self.assertIn("name: Isolate the race build cache", linux)
        self.assertIn("cache: true\n          cache-dependency-path: go.sum", linux)
        # Only selector can read earlier runs; Linux and qualification also
        # get read-only Actions for the current-run source-failure wrapper.
        body = workflow.split("\n  changes:\n", 1)[1]
        selector, checks = body.split("\n  static:\n", 1)
        self.assertEqual(selector.count("permissions:"), 1)
        self.assertIn("    permissions:\n      contents: read\n      actions: read\n      pull-requests: read\n    outputs:", selector)
        self.assertEqual(checks.count("permissions:"), 3)
        # The one write is validate's Full CI report on the PR head.
        validate = checks.split("\n  validate:\n", 1)[1]
        self.assertIn("    permissions:\n      contents: read\n      statuses: write # Only the Full CI report on the PR head.\n    if:", validate)
        self.assertEqual(re.findall(r"(?m)^\s+[\w-]+:\s*write\b.*$", workflow), ["      statuses: write # Only the Full CI report on the PR head."])
        for job in (linux, qualification):
            self.assertIn("    permissions:\n      contents: read\n      actions: read", job)
            self.assertIn("unless-source-failed.py", job)
        self.assertNotIn("write", "\n".join(line for line in checks.splitlines() if line.strip().startswith(("contents:", "actions:", "pull-requests:"))))
        self.assertNotIn("website_only", workflow)
        self.assertNotIn("secrets.", workflow)

    def test_validate_refuses_every_non_success_family_result(self):
        workflow = (ROOT / ".github/workflows/ci.yml").read_text()
        gate = workflow.split("\n  validate:\n", 1)[1]
        self.assertIn("run: bash tools/ci/validate-ci.sh", gate)
        script = str(ROOT / "tools/ci/validate-ci.sh")
        env = dict(CHANGES_RESULT="success", STATIC_RESULT="success", LINUX_RESULT="success", QUALIFICATION_RESULT="success", CONTAINER_RESULT="success", S01_CONTAINER_REQUIRED="true", NATIVE_RESULT="success", DOCS_ONLY="false", EVENT_NAME="pull_request", BASE_REF="main",
                   SAME_REPOSITORY="true", RACE_PACKAGES="", RACE_SHARDS="", RACE_MODE="full",
                   DEVELOPMENT="false", WEBSITE_ONLY="false", HEAVY_REUSE="false", MACOS_REUSE="false",
                   NATIVE_OS='["windows-latest","macos-latest"]')
        def accepted(values):
            return subprocess.run(["bash", script], env=values, capture_output=True).returncode == 0
        self.assertTrue(accepted(env))
        for family in [name for name in env if name.endswith("_RESULT")]:
            for outcome in ["failure", "cancelled", "skipped", "", "timed_out", "neutral"]:
                with self.subTest(family=family, outcome=outcome):
                    self.assertFalse(accepted(env | {family: outcome}))

        scoped = {"RACE_PACKAGES": GO.MODULE + "/cmd/fc", "RACE_SHARDS": "[0]",
                  "RACE_MODE": "scoped", "NATIVE_OS": '["windows-latest"]'}
        self.assertTrue(accepted(env | scoped | {"BASE_REF": "reslice-stack"}))
        for forbidden in [
            {}, {"BASE_REF": "develop"}, {"BASE_REF": "reslice-stack", "EVENT_NAME": "push"},
            {"BASE_REF": "reslice-stack", "SAME_REPOSITORY": "false"},
            {"BASE_REF": "reslice-stack", "RACE_PACKAGES": ""},
            {"BASE_REF": "reslice-stack", "RACE_SHARDS": ""},
        ]:
            with self.subTest(forbidden=forbidden):
                self.assertFalse(accepted(env | scoped | forbidden))





class LocalRunnerSafetyTests(unittest.TestCase):
    def test_retry_requires_complete_normal_failed_package(self):
        package = P + "internal/fixture"
        def event(action, test=None, **fields):
            return {"Action": action, "Package": package, **({"Test": test} if test else {}), **fields}
        named = [event("start"), event("run", "TestFlaky"), event("fail", "TestFlaky", Elapsed=0.1)]
        terminal = event("fail", Elapsed=0.2)
        with tempfile.TemporaryDirectory() as d:
            log = Path(d) / "call.json"
            cases = [
                (named + [terminal], 1, ["TestFlaky"]),
                (named, 1, []),
                (named + [event("run", "TestExited"), terminal], 1, []),
                (named + [event("output", Output="panic: fixture"), terminal], 1, []),
                (named + [event("output", Output="WARNING: DATA RACE"), terminal], 1, []),
                (named + [event("output", Output="signal: killed\n"), terminal], 1, []),
                (named + [event("output", Output="signal: terminated\n"), terminal], 1, []),
                (named + [event("output", Output="exit status 10\n"), terminal], 1, []),
                (named + [event("output", Output="exit status 128\n"), terminal], 1, []),
                (named + [terminal], 2, []),
                (named + [terminal, event("output", Output="late")], 1, []),
                (named + [{**terminal, "Package": P + "other"}], 1, []),
                (named + [event("run", "TestSkipped"), event("skip", "TestSkipped", Elapsed=0), terminal], 1, ["TestFlaky"]),
            ]
            for events, code, expected in cases:
                with self.subTest(events=events, code=code):
                    log.write_text("\n".join(map(json.dumps, events)) + "\n")
                    self.assertEqual(sorted(GO.retryable_failed_tests(log, package, code)), expected)
            log.write_text("\n".join(map(json.dumps, named)) + "\nnot json\n")
            self.assertEqual(GO.retryable_failed_tests(log, package, 1), {})

    def test_retry_needs_a_matching_test_and_package_pass(self):
        package = P + "internal/fixture"
        def event(action, name=None):
            return json.dumps({"Action": action, "Package": package, "Test": name})
        with tempfile.TemporaryDirectory() as d:
            log = Path(d) / "call.json"
            for name, result, terminal, expected in (
                ("TestSelected", "pass", "pass", True),
                ("TestSelected", "skip", "pass", False),
                ("TestOther", "pass", "pass", False),
                ("TestSelected", "pass", "fail", False),
                ("TestSelected", "pass", None, False),
            ):
                events = [event("start"), event("run", name), event(result, name)]
                if terminal:
                    events.append(event(terminal))
                log.write_text("\n".join(events))
                self.assertEqual(GO.retry_passed(log, package, {"TestSelected"}), expected)

            def nested(parent, child):
                log.write_text("\n".join([event("start"), event("run", "TestA"), event("run", "TestA/sub"),
                                          event(child, "TestA/sub"), event(parent, "TestA"), event(parent)]))
            nested("fail", "fail")
            groups = GO.retryable_failed_tests(log, package, 1)
            self.assertEqual(groups, {"TestA": {"TestA", "TestA/sub"}})
            nested("pass", "skip")
            self.assertFalse(GO.retry_passed(log, package, groups["TestA"]))
            nested("pass", "pass")
            self.assertTrue(GO.retry_passed(log, package, groups["TestA"]))

    def test_failed_tests_retry_in_separate_invocations_and_count_each_call_once(self):
        from types import SimpleNamespace

        package = P + "internal/fixture"
        for scenario, names, persistent, cancelled in [
            ("all flaky", ["TestAlpha", "TestBeta"], set(), False),
            ("partial recovery", ["TestAlpha", "TestBeta"], {"TestBeta"}, False),
            ("all persistent", ["TestAlpha", "TestBeta"], {"TestAlpha", "TestBeta"}, False),
            ("over cap", [f"TestFailure{i}" for i in range(GO.RETRY_MAX_TESTS + 1)], set(), False),
            ("cancel between retries", ["TestAlpha", "TestBeta"], set(), True),
        ]:
            with self.subTest(scenario=scenario), tempfile.TemporaryDirectory() as d:
                args = SimpleNamespace(race=False, timeout="1m", cache=True, retry_failed=True, record=False)
                call = {"package": package, "run": ".", "skip": ["TestBudget"]}
                logs = Path(d) / "logs"
                invocations = []
                interrupted = None

                def event(action, test=None, **fields):
                    return {"Action": action, "Package": package, **({"Test": test} if test else {}), **fields}

                def run_call(go, selected, race, timeout, log_dir, index, cache=False, env=None, owner=None):
                    nonlocal interrupted
                    invocations.append((selected["run"], tuple(selected["skip"]), cache, index))
                    log = Path(log_dir) / f"{index:04}.json"
                    if len(invocations) == 1:
                        rows = [event("start")]
                        for name in names:
                            rows.extend([event("run", name), event("output", name, Output=f"initial {name} failed\n"), event("fail", name)])
                        rows.append(event("fail"))
                        code = 1
                    else:
                        name, = [name for name in names if re.fullmatch(selected["run"], name)]
                        code = int(name in persistent)
                        state = "fail" if code else "pass"
                        rows = [event("start"), event("run", name), event("output", name, Output=f"retry {name} {state}\n"),
                                event(state, name), event(state)]
                        if cancelled:
                            interrupted = 143
                    log.write_text("\n".join(map(json.dumps, rows)) + "\n")
                    return code, 0.1, log

                owner = SimpleNamespace(status=lambda: interrupted)
                output = io.StringIO()
                with mock.patch.object(GO, "run_call", side_effect=run_call), contextlib.redirect_stdout(output):
                    result = GO.run_logged("fixture-go", args, 1, [[call]], ["TestBudget"], "fixture", logs, owner=owner)
                text = output.getvalue()
                expected_names = [] if len(names) > GO.RETRY_MAX_TESTS else names[:1] if cancelled else names
                self.assertEqual(invocations, [(".", ("TestBudget",), True, 0)] +
                                 [(GO.anchored([name]), ("TestBudget",), False, i + 1) for i, name in enumerate(expected_names)])
                if cancelled:
                    self.assertEqual(result, 143)
                    self.assertNotIn("calls passed", text)
                    continue
                self.assertEqual(result, int(bool(persistent) or len(names) > GO.RETRY_MAX_TESTS))
                self.assertNotIn("-1 calls passed", text)
                for name in expected_names:
                    self.assertIn(f"{'FAIL ' if name in persistent else 'flaky'} retry internal/fixture {name}", text)
                if persistent or not expected_names:
                    self.assertIn("0 calls passed, 1 failed", text)
                    self.assertIn("initial Test", text)
                    for name in persistent:
                        self.assertIn(f"-run {GO.anchored([name])}", text)
                        self.assertIn(f"retry {name} fail", text)
                else:
                    self.assertIn("0 calls passed, 1 flaky (passed on retry), 0 failed", text)

    def test_direct_runner_restores_signal_handlers_on_success_and_exception(self):
        import signal
        before = {sig: signal.getsignal(sig) for sig in (signal.SIGTERM, signal.SIGINT)}
        for fail in (False, True):
            with self.subTest(fail=fail):
                try:
                    with GO.LocalRunOwner(None, False):
                        self.assertNotEqual(signal.getsignal(signal.SIGTERM), before[signal.SIGTERM])
                        if fail:
                            raise RuntimeError("fixture refusal")
                except RuntimeError:
                    self.assertTrue(fail)
                self.assertEqual({sig: signal.getsignal(sig) for sig in before}, before)

    def test_nonempty_log_directory_is_preserved_and_refused_before_build(self):
        from types import SimpleNamespace
        with tempfile.TemporaryDirectory() as d:
            logs = Path(d)
            old = logs / "0001.json"
            old.write_text("old run evidence")
            args = SimpleNamespace(race=False, keep_logs=logs)
            with mock.patch.object(GO.subprocess, "run") as build, contextlib.redirect_stderr(io.StringIO()):
                self.assertEqual(GO.run_workers("unused", args, 1, [], []), 1)
                build.assert_not_called()
            self.assertEqual(old.read_text(), "old run evidence")
            with self.assertRaisesRegex(ValueError, "must be empty"):
                GO.run_shard("unused", [], logs)
            self.assertEqual(old.read_text(), "old run evidence")

    def test_direct_owned_completion_reaps_darwin_zombie_group(self):
        import errno
        import machine_lock
        import signal
        child = mock.Mock(pid=1234, returncode=None)
        child.wait.return_value = 7
        owner = GO.LocalRunOwner(machine_lock, inherited=False)
        with mock.patch.object(machine_lock.sys, "platform", "darwin"), mock.patch.object(GO.subprocess, "Popen", return_value=child) as spawn, mock.patch.object(machine_lock, "_child_completion", return_value=contextlib.nullcontext(lambda: True)), mock.patch.object(machine_lock.os, "killpg", side_effect=PermissionError(errno.EPERM, "not permitted")) as kill, mock.patch.object(machine_lock.subprocess, "check_output", return_value="1234 1234 Z\n"):
            self.assertEqual(owner.run(["fixture"]), 7)
        spawn.assert_called_once_with(["fixture"], cwd=ROOT, start_new_session=True)
        kill.assert_called_once_with(1234, signal.SIGKILL)
        child.wait.assert_called_once_with()

    def test_fixed_dispatch_equivalent_equals_and_separated_options(self):
        module = GO.MODULE + "/internal/core"
        fixed = [
            ("run", "--shard=0", "--logs=logs"),
            ("run", "--shard", "0", "--logs", "logs"),
            ("record", "logs", "--run-id=123"),
            ("record", "logs", "--run-id", "123"),
            ("plan", "--shard=0", "--packages=" + module),
            ("plan", "--shard", "0", "--packages", module),
            ("plan", "--shard", "0"),
            ("plan", "--shards=12", "--shard=0"),
            ("plan", "--shards", "2", "--shard", "0", "--packages", module),
        ]
        for args in fixed:
            with self.subTest(args=args), mock.patch.object(sys, "argv", ["go-tests.py", *args]), mock.patch.object(GO, "ci_main", return_value=73) as run:
                self.assertEqual(GO.main(), 73)
                run.assert_called_once_with()
        for args in [
            ("run", "--keep-logs=logs"),
            ("record", "logs", "--durations=other"),
            ("plan", "--shard=0", "--packages=./..."),
            ("plan", "--shard=0", "--jobs=2"),
            ("plan", "--shard=0", "--run=TestOne"),
            ("plan", "--shard=0", "--slow-seconds=5"),
            ("plan", "--shards", "2", "--shard", "0"),
            ("plan", "--shards=2", "--shard=0"),
        ]:
            with self.subTest(args=args):
                self.assertFalse(GO.is_fixed_ci_command(args))


@unittest.skipUnless(sys.platform.startswith("linux"), "requires Linux process-group and lock observation")
class LocalRunnerCancellationTests(unittest.TestCase):
    @unittest.skipUnless(shutil.which("flock"), "requires util-linux flock")
    def test_direct_external_runner_turn_survives_launcher_cancellation(self):
        import fcntl
        import shlex
        import signal
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            fake = root / "go"
            external, local = root / "external.lock", root / "local.lock"
            ready, term_seen, release, cleanup = (root / name for name in
                                                   ("ready", "term-seen", "release", "cleanup"))
            probe = root / "probe.py"
            # Hold the real group-stop path after TERM but before its grace
            # period, so scheduler delays cannot make this lock observation
            # depend on a two-second race.
            probe.write_text(f"""
import runpy, signal, sys, time
from pathlib import Path
sys.path.insert(0, {str(SCRIPT.parent)!r})
import machine_lock
real_stop = machine_lock._stop_owned
def gated_stop(child, signum, **options):
    real_signal = machine_lock._signal_owned_group
    def gated_signal(owned, sig, **kwargs):
        real_signal(owned, sig, **kwargs)
        if owned is child and sig == signal.SIGTERM and {str(fake)!r} in child.args:
            Path({str(cleanup)!r}).touch()
            deadline = time.monotonic() + 10
            while not Path({str(release)!r}).exists() and time.monotonic() < deadline:
                time.sleep(.01)
    machine_lock._signal_owned_group = gated_signal
    try:
        return real_stop(child, signum, **options)
    finally:
        machine_lock._signal_owned_group = real_signal
machine_lock._stop_owned = gated_stop
sys.argv = sys.argv[1:]
runpy.run_path(sys.argv[0], run_name="__main__")
""")
            # The only workload is this disposable fake Go process. Record TERM
            # but remain alive until the test allows cleanup to continue.
            fake.write_text("#!" + sys.executable + "\n" + f"""
import os, signal, sys, time
from pathlib import Path
args = sys.argv[1:]
if args[0] == "list":
    print({(GO.MODULE + "/fixture/a")!r})
    sys.exit(0)
if "^$" in args:
    sys.exit(0)
signal.signal(signal.SIGTERM, lambda *_: Path({str(term_seen)!r}).touch())
Path({str(ready)!r}).write_text(str(os.getpid()))
deadline = time.monotonic() + 12
while not Path({str(release)!r}).exists() and time.monotonic() < deadline:
    time.sleep(.01)
""")
            fake.chmod(0o700)
            env = {k: v for k, v in os.environ.items() if k not in {
                "CI", "FIRECONTROLLER_MACHINE_LOCK", "FIRECONTROLLER_MACHINE_LOCK_HOLDER",
                "HEAVY_JOB_RUNNER"}}
            env.update(GO=str(fake), FIRECONTROLLER_MACHINE_LOCK_PATH=str(local),
                       HEAVY_JOB_RUNNER=shlex.join([shutil.which("flock"), "--close", str(external)]))
            proc = subprocess.Popen([sys.executable, str(probe), str(SCRIPT), "run", "--no-race",
                                     "--jobs=1", "--disk-temp"], cwd=ROOT, env=env,
                                    stdout=subprocess.PIPE, stderr=subprocess.PIPE, text=True)
            try:
                deadline = time.monotonic() + 5
                while not ready.exists() and proc.poll() is None and time.monotonic() < deadline:
                    time.sleep(.01)
                self.assertTrue(ready.exists(), "disposable fake Go workload never started")
                with external.open("a+") as outer, local.open("a+") as inner:
                    for handle in (outer, inner):
                        with self.assertRaises(BlockingIOError):
                            fcntl.flock(handle, fcntl.LOCK_EX | fcntl.LOCK_NB)
                    proc.send_signal(signal.SIGTERM)
                    deadline = time.monotonic() + 5
                    while not (term_seen.exists() and cleanup.exists()) and proc.poll() is None and time.monotonic() < deadline:
                        time.sleep(.01)
                    # The original launcher PID must still own the external
                    # turn while the admitted workload settles.
                    with self.assertRaises(BlockingIOError, msg="external turn escaped while Go workload remained admitted"):
                        fcntl.flock(outer, fcntl.LOCK_EX | fcntl.LOCK_NB)
                    self.assertTrue(term_seen.exists() and cleanup.exists(), "the owned Go workload was not canceled and held for cleanup")
                    with self.assertRaises(BlockingIOError):
                        fcntl.flock(inner, fcntl.LOCK_EX | fcntl.LOCK_NB)
                    release.touch()
                    stdout, stderr = proc.communicate(timeout=8)
                    self.assertEqual(proc.returncode, 128 + signal.SIGTERM, (stdout, stderr))
                    for handle in (outer, inner):
                        fcntl.flock(handle, fcntl.LOCK_EX | fcntl.LOCK_NB)
            finally:
                release.touch()
                if proc.poll() is None:
                    proc.send_signal(signal.SIGTERM)
                try:
                    proc.communicate(timeout=15)
                except subprocess.TimeoutExpired:
                    proc.kill()
                    proc.communicate(timeout=15)

    def test_direct_build_cancellation_holds_lock_through_owned_group_cleanup(self):
        self.exercise("build", inherited=False)

    def test_direct_active_worker_cancellation_stops_queued_calls(self):
        self.exercise("worker", inherited=False)

    def test_inherited_wrapper_cancellation_keeps_child_in_owned_group(self):
        self.exercise("worker", inherited=True)

    def test_killed_direct_runner_retains_lock_until_its_workload_stops(self):
        for mode in ("build", "worker", "retry"):
            with self.subTest(mode=mode):
                self.exercise(mode, inherited=False, kill=True)

    def exercise(self, mode, inherited, kill=False):
        import fcntl
        import signal
        with tempfile.TemporaryDirectory() as d:
            root = Path(d)
            fake = root / "go"
            ready, calls = root / "ready", root / "calls"
            lock = root / "machine.lock"
            grandchild = root / "grandchild-ready"
            cleanup_started, cleanup_release = root / "cleanup-started", root / "cleanup-release"
            probe = root / "cleanup-probe.py"
            # Pause after TERM, or at watchdog takeover after SIGKILL.
            # Inspect the lock while cleanup is blocked, independent of speed.
            probe.write_text(f"""
import runpy, sys, time
from pathlib import Path
sys.path.insert(0, {str(SCRIPT.parent)!r})
import machine_lock
def gate():
    Path({str(cleanup_started)!r}).touch()
    deadline = time.monotonic() + 30
    while not Path({str(cleanup_release)!r}).exists() and time.monotonic() < deadline:
        time.sleep(.01)

if sys.argv[1] == "_watch_phase":
    drain = machine_lock._drain_session
    def gated_drain(sid):
        if Path({str(ready)!r}).exists():
            gate()
        drain(sid)
    machine_lock._drain_session = gated_drain
    sys.exit(machine_lock.main(sys.argv[1:]))
if {kill!r}:
    # Launch the real watchdog via this instrumented entry point.
    machine_lock.__file__ = __file__
real_stop = machine_lock._stop_owned
def gated_stop(child, signum, **options):
    real_signal = machine_lock._signal_owned_group
    def gated_signal(owned, sig, **kwargs):
        real_signal(owned, sig, **kwargs)
        if owned is child and sig == signum:
            gate()
    machine_lock._signal_owned_group = gated_signal
    try:
        real_stop(child, signum, **options)
    finally:
        machine_lock._signal_owned_group = real_signal
mode, args = sys.argv[1], sys.argv[2:]
machine_lock._stop_owned = gated_stop
if mode == "inherited":
    sys.exit(machine_lock.main(args))
sys.argv = args
runpy.run_path(args[0], run_name="__main__")
""")
            # Only this synthetic workload owns the child. It ignores TERM
            # to force the actual group cleanup rather than the happy path.
            packages = GO.MODULE + "/fixture/a\n" + GO.MODULE + "/fixture/b"
            fake.write_text("#!" + sys.executable + "\n" + rf"""
import json, os, signal, subprocess, sys, time
from pathlib import Path
args = sys.argv[1:]
if args[0] == "list":
    print({packages!r})
    sys.exit(0)
phase = "build" if "^$" in args else "retry" if "TestAgain" in args[args.index("-run") + 1] else "worker"
with open({str(calls)!r}, "a") as log:
    log.write(phase + "\n")
if {mode == "retry"!r} and phase == "worker":
    for action, test in [("start", None), ("run", "TestAgain"), ("fail", "TestAgain"), ("fail", None)]:
        print(json.dumps({{"Package": args[-1], "Action": action, "Test": test}}))
    sys.exit(1)
if phase != {mode!r}:
    sys.exit(0)
p = subprocess.Popen([sys.executable, "-c", "import os,signal,time; from pathlib import Path; signal.signal(signal.SIGTERM, signal.SIG_IGN); ready=Path({str(grandchild)!r}); pending=ready.with_suffix('.tmp'); pending.write_text(str(os.getpid())); pending.replace(ready); time.sleep(60)"])
while not Path({str(grandchild)!r}).exists():
    time.sleep(.01)
ready = Path({str(ready)!r})
ready_temp = ready.with_suffix(".tmp")
ready_temp.write_text(json.dumps([os.getpid(), os.getpgid(0), p.pid]))
ready_temp.replace(ready)
time.sleep(60)
""")
            fake.chmod(0o700)
            env = {k: v for k, v in os.environ.items() if k not in {
                "CI", "FIRECONTROLLER_MACHINE_LOCK", "FIRECONTROLLER_MACHINE_LOCK_HOLDER",
                "HEAVY_JOB_RUNNER"}}
            env.update(GO=str(fake), FIRECONTROLLER_MACHINE_LOCK_PATH=str(lock))
            args = [str(SCRIPT), "run", "--no-race", "--jobs=1", "--disk-temp"]
            if mode == "retry":
                args.append("--retry-failed")
            if kill:
                args.append("--keep-logs=" + str(root / "logs"))
            if inherited:
                command = [sys.executable, str(probe), "inherited", "run", "--", sys.executable, *args]
            else:
                command = [sys.executable, str(probe), "direct", *args]
            child = subprocess.Popen(command, env=env, cwd=ROOT, stdout=subprocess.PIPE, stderr=subprocess.PIPE, text=True)
            try:
                deadline = time.monotonic() + 5
                while not ready.exists() and child.poll() is None and time.monotonic() < deadline:
                    time.sleep(.02)
                self.assertTrue(ready.exists(), "fake workload never reached the cancellation gate")
                leader, pgid, descendant = json.loads(ready.read_text())
                self.assertNotEqual(pgid, os.getpgrp(), "fixture joined the invoking test's group")
                self.assertEqual(leader == pgid, not inherited, "nested workload escaped its wrapper group")
                if kill:
                    self.assertFalse(any(fd.resolve() == lock.resolve() for fd in Path(f"/proc/{leader}/fd").iterdir()))
                    child.kill()
                    self.assertEqual(child.wait(timeout=5), -signal.SIGKILL)
                else:
                    child.send_signal(signal.SIGTERM)
                deadline = time.monotonic() + 10
                while not cleanup_started.exists() and (kill or child.poll() is None) and time.monotonic() < deadline:
                    time.sleep(.02)
                self.assertTrue(cleanup_started.exists(), "owned cleanup never reached its gate")
                descendant_state = Path(f"/proc/{descendant}/stat").read_text().rsplit(")", 1)[1].split()[0]
                self.assertNotEqual(descendant_state, "Z", "cleanup gate did not retain the live TERM-resistant descendant")
                with lock.open("a+") as handle:
                    with self.assertRaises(BlockingIOError):
                        fcntl.flock(handle, fcntl.LOCK_EX | fcntl.LOCK_NB)
                    cleanup_release.touch()
                    stdout, stderr = child.communicate(timeout=8)
                    self.assertEqual(child.returncode, -signal.SIGKILL if kill else 128 + signal.SIGTERM, (stdout, stderr))
                    deadline = time.monotonic() + 5
                    while True:
                        try:
                            fcntl.flock(handle, fcntl.LOCK_EX | fcntl.LOCK_NB)
                            break
                        except BlockingIOError:
                            if not kill or time.monotonic() >= deadline:
                                raise
                            time.sleep(.01)
                try:
                    state = Path(f"/proc/{descendant}/stat").read_text().rsplit(") ", 1)[1].split()[0]
                except (FileNotFoundError, ProcessLookupError):
                    pass  # The descendant was reaped before or during the read.
                else:
                    self.assertEqual(state, "Z", "owned descendant still alive after the lock released")
                expected = {"build": ["build"], "worker": ["build", "worker"],
                            "retry": ["build", "worker", "worker", "retry"]}
                self.assertEqual(calls.read_text().splitlines(), expected[mode])
            finally:
                cleanup_release.touch()
                if kill and child.poll() is not None:
                    child.stdout.close()
                    child.stderr.close()
                if child.poll() is None:
                    child.send_signal(signal.SIGTERM)
                    try:
                        child.communicate(timeout=8)
                    except subprocess.TimeoutExpired:
                        # Only the spawned runner, and fixture children have
                        # their own short natural bound even on test failure.
                        child.kill()
                        child.communicate(timeout=65)


GO_BIN = shutil.which(os.environ.get("GO", "go"))
FIXTURE_TEST = """package {name}

import (
	"os"
	"path/filepath"
	"testing"
)

func Test{title}(t *testing.T) {{
	dir := t.TempDir()
	if out := os.Getenv("FC_FIXTURE_TMP_OUT"); out != "" {{
		if err := os.WriteFile(filepath.Join(out, "{name}"), []byte(filepath.Dir(dir)), 0o600); err != nil {{
			t.Fatal(err)
		}}
	}}
	if "{name}" == "fail" {{
		t.Fatal("fixture failure marker")
	}}
}}
"""


@unittest.skipUnless(GO_BIN, "go is not installed")
class RunEndToEndTests(unittest.TestCase):
    """Run main() through `run` on a tiny Go module: build, tmpfs placement,
    logged calls, failure output, --record, --keep-logs and cleanup."""

    def setUp(self):
        temp = tempfile.TemporaryDirectory()
        self.addCleanup(temp.cleanup)
        self.root = Path(temp.name)
        self.module = self.root / "module"
        for name in ("pass", "fail"):
            (self.module / name).mkdir(parents=True)
            (self.module / name / "fixture_test.go").write_text(FIXTURE_TEST.format(name=name, title=name.title()))
        (self.module / "go.mod").write_text("module example.com/fixture\n\ngo 1.22\n")
        self.shm = self.root / "shm"
        self.shm.mkdir()
        self.out = self.root / "out"
        self.out.mkdir()
        env = {"FIRECONTROLLER_MACHINE_LOCK": "off", "FC_FIXTURE_TMP_OUT": str(self.out), "GO": GO_BIN, "GOFLAGS": "-mod=mod"}
        env = {k: v for k, v in {**os.environ, **env}.items() if k != "CI" and not k.startswith("GIT_")}
        env.update(GIT_CONFIG_GLOBAL=os.devnull, GIT_CONFIG_NOSYSTEM="1")
        for patcher in (mock.patch.dict(os.environ, env, clear=True), mock.patch.object(GO, "ROOT", self.module),
                        mock.patch.object(GO, "PREFIX", "example.com/fixture/"), mock.patch.object(GO, "SHM", self.shm),
                        mock.patch.object(GO, "TempPlacement", partial(GO.TempPlacement, min_free=0)),
                        mock.patch.object(GO, "clean_stale_temp", lambda *a, **k: 0)):
            patcher.start()
            self.addCleanup(patcher.stop)

    def main(self, *argv):
        output = io.StringIO()
        with mock.patch.object(sys, "argv", ["go-tests.py", *argv]), contextlib.redirect_stdout(output):
            code = GO.main()
        return code, output.getvalue()

    def test_passing_run_uses_tmpfs_records_and_cleans_up(self):
        durations, logs = self.root / "durations.json", self.root / "logs"
        shutil.rmtree(self.module / "fail")
        code, output = self.main("run", "--race", "--jobs", "2",
                                 "--durations", str(durations), "--record", "--keep-logs", str(logs))
        self.assertEqual(code, 0, output)
        self.assertIn("race tests: 1 calls passed, 0 failed", output)
        used = Path((self.out / "pass").read_text())
        self.assertEqual(used.parent.parent, self.shm, "test temp files were not placed on the tmpfs directory")
        self.assertEqual(list(self.shm.iterdir()), [], "the run's tmpfs directory was not removed")
        self.assertIn("TestPass", GO.load_durations(durations)["example.com/fixture/pass"]["tests"])
        self.assertTrue(list(logs.glob("*.json")), "--keep-logs directory was not kept")

    def test_failing_run_reports_the_failure_on_disk_temp(self):
        code, output = self.main("run", "--no-race", "--jobs", "2", "--packages", "./...", "--disk-temp")
        self.assertEqual(code, 1, output)
        self.assertIn("FAIL fail", output)
        self.assertIn("fixture failure marker", output)
        self.assertIn("1 calls passed, 1 failed", output)
        self.assertNotEqual(Path((self.out / "pass").read_text()).parent.parent, self.shm)
        self.assertEqual(list(self.shm.iterdir()), [])

    def test_explicit_nonfixed_shard_count_reaches_local_planner(self):
        # No local-only option may accidentally make this test pass dispatch.
        code, output = self.main("plan", "--shards", "2", "--shard", "0")
        self.assertEqual(code, 0, output)
        self.assertIn("worker 0:", output)
        self.assertRegex(output, r"(?:pass|fail) run=\.")
        self.assertEqual(list(self.out.iterdir()), [])

    def test_plan_lists_calls_without_running(self):
        code, output = self.main("plan", "--no-race", "--jobs", "1", "--packages", "./...")
        self.assertEqual(code, 0, output)
        self.assertIn("pass run=.", output)
        self.assertIn("fail run=.", output)
        self.assertEqual(list(self.out.iterdir()), [])

    def git_fixture(self):
        def git(*args):
            subprocess.run(["git", "-C", str(self.module), *args], check=True, capture_output=True)
        (self.module / "pass" / "pass.go").write_text("package pass\n")
        (self.module / "user").mkdir()
        (self.module / "user" / "fixture_test.go").write_text(FIXTURE_TEST.format(name="user", title="User"))
        (self.module / "user" / "import_test.go").write_text('package user\n\nimport _ "example.com/fixture/pass"\n')
        git("init", "-q")
        git("config", "user.name", "Fixture")
        git("config", "user.email", "fixture@example.invalid")
        git("add", ".")
        git("commit", "-qm", "base")
        with (self.module / "pass" / "fixture_test.go").open("a") as f:
            f.write("\n// changed\n")

    def test_changed_since_and_predeploy_split_select_packages_from_git(self):
        self.git_fixture()
        code, output = self.main("run", "--no-race", "--jobs", "1", "--changed-since", "HEAD", "--disk-temp")
        # The changed package and the package whose tests import it, not the unrelated one.
        self.assertEqual((code, sorted(p.name for p in self.out.iterdir())), (0, ["pass", "user"]), output)
        for path in self.out.iterdir():
            path.unlink()
        # The plain half of check-predeploy runs only unchanged packages here
        # (the changed one has no recorded slow tests).
        code, output = self.main("run", "--no-race", "--jobs", "1", "--predeploy-base", "HEAD", "--disk-temp")
        self.assertEqual((code, sorted(p.name for p in self.out.iterdir())), (1, ["fail", "user"]), output)

    def test_predeploy_real_go_build_modes_preserve_plain_and_race_only(self):
        self.git_fixture()
        package = self.module / "pass"
        def fixture(filename, tag, pkg, name):
            (package / filename).write_text(
                f"//go:build {tag}\n\npackage {pkg}\n\nimport \"testing\"\n"
                f"func {name}(t *testing.T) {{}}\n")
        fixture("plain_test.go", "!race", "pass", "TestPlainOnly")
        fixture("race_test.go", "race", "pass_test", "TestRaceOnly")
        fixture("plain_external_test.go", "!race", "pass_test", "TestPlainExternal")
        # A name can identify different tests in the two builds, including
        # one internal and one external test selected together.
        fixture("plain_same_test.go", "!race", "pass", "TestSame")
        fixture("plain_slow_test.go", "!race", "pass", "TestSlow")
        fixture("race_slow_test.go", "race", "pass", "TestSlow")
        (package / "shared_test.go").write_text(
            'package pass_test\nimport "testing"\n'
            'func TestSame(t *testing.T) {}\n'
            '/*\nfunc TestPlainOnly(t *testing.T) {}\n*/\n'
            'const source = `\nfunc TestPlainExternal(t *testing.T) {}\n`\n')

        durations = self.root / "mode-durations.json"
        durations.write_text(json.dumps({"packages": {"pass": {"seconds": 20,
            "tests": {"TestRaceOnly": 15, "TestPass": 1, "TestSlow": 12}}}}))
        seen = {}
        for mode in (False, True):
            logs = self.root / ("race-logs" if mode else "plain-logs")
            # Ambient Go defaults must not make the two inventories or test executables
            # use the same mode. Each pass must explicitly override the opposing flag.
            with mock.patch.dict(os.environ, {"GOFLAGS": "-mod=mod " + ("-race=false" if mode else "-race")}):
                code, output = self.main("run", "--race" if mode else "--no-race",
                    "--jobs", "2", "--packages", "./pass/...", "--predeploy-base", "HEAD",
                    "--durations", str(durations), "--keep-logs", str(logs), "--disk-temp")
            self.assertEqual(code, 0, output)
            for log in logs.glob("*.json"):
                for line in log.read_text().splitlines():
                    event = GO.read_event(line)
                    if event and event.get("Action") == "run" and event.get("Test"):
                        seen.setdefault(event["Test"], []).append(mode)
        self.assertEqual(seen, {"TestPlainOnly": [False], "TestPlainExternal": [False],
                                "TestPass": [True], "TestRaceOnly": [True],
                                "TestSame": [False, False, True], "TestSlow": [False, True]})

    def test_predeploy_unchanged_package_runs_race_only_without_repeating_shared(self):
        self.git_fixture()
        package = self.module / "user"
        (package / "race_test.go").write_text(
            '//go:build race\n\npackage user\nimport "testing"\n'
            'func TestUnchangedRaceOnly(t *testing.T) { t.Fatal("race-only failure marker") }\n'
            'func TestVariant(t *testing.T) {}\n')
        (package / "plain_test.go").write_text(
            '//go:build !race\n\npackage user\nimport "testing"\n'
            'func TestVariant(t *testing.T) {}\n')
        # Commit only the unchanged package's fixture; pass remains changed.
        subprocess.run(["git", "-C", str(self.module), "add", "user"], check=True)
        subprocess.run(["git", "-C", str(self.module), "commit", "-qm", "unchanged modes"], check=True)
        seen = {}
        for mode in (False, True):
            logs = self.root / ("unchanged-race" if mode else "unchanged-plain")
            code, output = self.main("run", "--race" if mode else "--no-race",
                "--jobs", "1", "--packages", "./pass ./user", "--predeploy-base", "HEAD",
                "--keep-logs", str(logs), "--disk-temp")
            self.assertEqual(code, int(mode), output)
            if mode:
                self.assertIn("race-only failure marker", output)
            for log in logs.glob("*.json"):
                for line in log.read_text().splitlines():
                    event = GO.read_event(line)
                    if event and event.get("Action") == "run" and event.get("Test"):
                        seen.setdefault(event["Test"], []).append(mode)
        self.assertEqual(seen, {"TestPass": [True], "TestUser": [False],
                                "TestUnchangedRaceOnly": [True], "TestVariant": [False, True]})

    def test_restricted_selection_traverses_unrequested_imports(self):
        middle = self.module / "middle"
        middle.mkdir()
        (middle / "middle.go").write_text('package middle\nimport _ "example.com/fixture/pass"\n')
        for name, tag in (("top", ""), ("tagged", "//go:build race\n\n")):
            folder = self.module / name
            folder.mkdir()
            (folder / "top.go").write_text(f"package {name}\n")
            (folder / "top_test.go").write_text(
                f'{tag}package {name}_test\nimport _ "example.com/fixture/middle"\n')
        self.git_fixture()
        for mode in ("--race", "--no-race"):
            for patterns in ("./top ./tagged ./pass ./fail", "./top ./tagged ./fail"):
                with self.subTest(mode=mode, patterns=patterns):
                    code, output = self.main("plan", mode, "--changed-since", "HEAD", "--packages", patterns)
                    self.assertEqual(code, 0, output)
                    self.assertIn("top run=.", output)
                    self.assertEqual("tagged run=." in output, mode == "--race", output)
                    self.assertEqual("pass run=." in output, "./pass" in patterns, output)
                    for excluded in ("middle", "user", "fail"):
                        self.assertNotIn(excluded + " run=.", output)

    def test_changed_since_race_includes_race_tag_only_test_importer(self):
        race_user = self.module / "raceuser"
        race_user.mkdir()
        (race_user / "fixture_test.go").write_text(FIXTURE_TEST.format(name="raceuser", title="RaceUser"))
        (race_user / "race_import_test.go").write_text(
            '//go:build race\n\npackage raceuser_test\n\nimport _ "example.com/fixture/pass"\n')
        self.git_fixture()
        common = ("--jobs", "1", "--changed-since", "HEAD")
        with mock.patch.dict(os.environ, {"GOFLAGS": "-mod=mod -race"}):
            code, plain = self.main("plan", "--no-race", *common)
        self.assertEqual(code, 0, plain)
        self.assertIn("pass run=.", plain)
        self.assertIn("user run=.", plain)
        self.assertNotIn("raceuser run=.", plain)
        with mock.patch.dict(os.environ, {"GOFLAGS": "-mod=mod -race=false"}):
            code, race = self.main("plan", "--race", *common)
        self.assertEqual(code, 0, race)
        self.assertIn("raceuser run=.", race)
        self.assertNotIn("fail run=.", race)
        code, output = self.main("run", "--race", *common, "--disk-temp")
        self.assertEqual((code, sorted(p.name for p in self.out.iterdir())), (0, ["pass", "raceuser", "user"]), output)

    def test_record_command_merges_kept_logs(self):
        logs, durations = self.root / "logs", self.root / "durations.json"
        self.assertEqual(self.main("run", "--no-race", "--jobs", "1", "--packages", "./pass/...", "--keep-logs", str(logs), "--disk-temp")[0], 0)
        self.assertEqual(self.main("record", str(logs), "--durations", str(durations))[0], 0)
        self.assertIn("TestPass", GO.load_durations(durations)["example.com/fixture/pass"]["tests"])

    def test_custom_main_can_exit_after_a_complete_named_failure(self):
        broken = self.module / "custom"
        broken.mkdir()
        marker = self.root / "custom-failed"
        (broken / "fixture_test.go").write_text(f"""package custom

import (
    "os"
    "testing"
)

func TestMain(m *testing.M) {{
    if m.Run() != 0 {{ os.Exit(10) }}
}}
func TestOnce(t *testing.T) {{
    if _, err := os.Stat({json.dumps(str(marker))}); err != nil {{
        if err := os.WriteFile({json.dumps(str(marker))}, nil, 0o600); err != nil {{
            t.Fatal(err)
        }}
        t.Fatal("custom failure")
    }}
}}
""")
        code, output = self.main("run", "--no-race", "--jobs", "1", "--packages", "./custom/...", "--retry-failed", "--disk-temp")
        self.assertEqual(code, 1, output)
        self.assertIn("custom failure", output)
        self.assertNotIn("flaky retry", output)

    def test_named_failure_followed_by_abnormal_exit_cannot_retry_to_green(self):
        broken = self.module / "broken"
        broken.mkdir()
        marker = self.root / "named-failed"
        (broken / "fixture_test.go").write_text(f"""package broken

import (
    "os"
    "testing"
)

func TestNamedFailure(t *testing.T) {{
    if _, err := os.Stat({json.dumps(str(marker))}); err != nil {{
        if err := os.WriteFile({json.dumps(str(marker))}, nil, 0o600); err != nil {{
            t.Fatal(err)
        }}
        t.Fatal("named failure")
    }}
}}
func TestAbnormalExit(t *testing.T) {{ os.Exit(10) }}
""")
        code, output = self.main("run", "--no-race", "--jobs", "1", "--packages", "./broken/...", "--retry-failed", "--disk-temp")
        self.assertEqual(code, 1, output)
        self.assertTrue(marker.exists(), output)
        self.assertIn("named failure", output)
        self.assertNotIn("flaky retry", output)
        self.assertNotIn("FAIL  retry", output)

    def test_named_failure_followed_by_signal_cannot_retry_to_green(self):
        broken = self.module / "killed"
        broken.mkdir()
        marker = self.root / "named-failed"
        (broken / "fixture_test.go").write_text(f"""package killed

import (
    "os"
    "testing"
)

func TestNamedFailure(t *testing.T) {{
    if _, err := os.Stat({json.dumps(str(marker))}); err != nil {{
        if err := os.WriteFile({json.dumps(str(marker))}, nil, 0o600); err != nil {{
            t.Fatal(err)
        }}
        t.Fatal("named failure")
    }}
}}
func TestMain(m *testing.M) {{
    code := m.Run()
    if code != 0 {{
        // Only terminate this disposable test binary, never another process.
        self, err := os.FindProcess(os.Getpid())
        if err != nil {{ panic(err) }}
        if err := self.Signal(os.Kill); err != nil {{ panic(err) }}
    }}
    os.Exit(code)
}}
""")
        code, output = self.main("run", "--no-race", "--jobs", "1", "--packages", "./killed/...", "--retry-failed", "--disk-temp")
        self.assertEqual(code, 1, output)
        self.assertTrue(marker.exists(), output)
        self.assertIn("named failure", output)
        self.assertIn("signal: killed", output)
        self.assertNotIn("flaky retry", output)
        self.assertNotIn("FAIL  retry", output)

    def test_retry_failed_reports_a_flaky_test_and_keeps_real_failures(self):
        flaky = self.module / "flaky"
        flaky.mkdir()
        marker = self.root / "flaky's-marker"
        (flaky / "fixture_test.go").write_text(f"""package flaky

import (
	"os"
	"testing"
)

func TestFlakyOnce(t *testing.T) {{
	if _, err := os.Stat({json.dumps(str(marker))}); err != nil {{
		if err := os.WriteFile({json.dumps(str(marker))}, nil, 0o600); err != nil {{
			t.Fatal(err)
		}}
		t.Fatal("first run fails")
	}}
}}
""")
        code, output = self.main("run", "--no-race", "--jobs", "1", "--packages", "./flaky/...", "--retry-failed", "--disk-temp")
        self.assertEqual(code, 0, output)
        self.assertIn("flaky retry flaky TestFlakyOnce", output)
        self.assertIn("--- flaky (failed, then passed on retry): example.com/fixture/flaky TestFlakyOnce", output)
        self.assertIn("0 calls passed, 1 flaky (passed on retry), 0 failed", output)
        # A test that fails again stays a failure; without the flag nothing retries.
        code, output = self.main("run", "--no-race", "--jobs", "1", "--packages", "./fail/...", "--retry-failed", "--disk-temp")
        self.assertEqual(code, 1, output)
        self.assertIn("FAIL  retry fail TestFail", output)
        self.assertIn("0 calls passed, 1 failed", output)
        self.assertTrue(marker.exists(), "Go used a different marker path")
        marker.unlink()
        source = flaky / "fixture_test.go"
        source.write_text(source.read_text().replace('t.Fatal("first run fails")\n\t}', 't.Fatal("first run fails")\n\t}\n\tt.Skip("unavailable")'))
        code, output = self.main("run", "--no-race", "--jobs", "1", "--packages", "./flaky/...", "--retry-failed", "--disk-temp")
        self.assertEqual(code, 1, output)
        self.assertIn("retry missing a confirmed pass for TestFlakyOnce", output)
        marker.unlink()
        code, output = self.main("run", "--no-race", "--jobs", "1", "--packages", "./flaky/...", "--disk-temp")
        self.assertEqual(code, 1, output)
        self.assertNotIn("retry", output)


if __name__ == "__main__":
    unittest.main()
