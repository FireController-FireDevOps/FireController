import contextlib
import importlib.util
import io
import json
import os
import re
import shutil
import subprocess
import sys
import tempfile
import unittest
from pathlib import Path
from unittest import mock

ROOT = Path(__file__).resolve().parents[2]
SCRIPT = Path(__file__).with_name("go-tests.py")
SPEC = importlib.util.spec_from_file_location("go_tests", SCRIPT)
GO = importlib.util.module_from_spec(SPEC)
sys.modules[SPEC.name] = GO
SPEC.loader.exec_module(GO)


class SelectionTests(unittest.TestCase):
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
                  mock.patch.object(GO, "load_durations", return_value={daemon_pkg: (3000, {})})):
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
        owners = GO.changed_packages(packages, ["internal/leaf/testdata/fixture.json"])
        self.assertEqual(owners, {leaf})
        imports = {leaf: set(), importer: {leaf}, transitive: {importer}, independent: set()}
        self.assertEqual(GO.with_dependents(owners, (imports,)), {leaf, importer, transitive})
        for path in ("go.mod", ".github/workflows/ci.yml", "internal/deleted/old.go"):
            self.assertEqual(GO.changed_packages(packages, [path]), set(packages))

    def test_changed_files_match_testdata_as_a_directory_component(self):
        parent = GO.MODULE + "/internal/leaf"
        package = parent + "/testdatafoo"
        for path in ("testdatafoo/leaf_test.go", "testdatafoo/testdata/nested/fixture.json"):
            with self.subTest(path=path):
                self.assertEqual(GO.changed_packages([parent, package], [f"internal/leaf/{path}"]), {package})

    @unittest.skipUnless(sys.platform == "linux", "tmpfs shortcut is Linux-only")
    def test_local_tmpfs_keeps_scoped_tests_and_cleans_its_own_directory(self):
        leaf = GO.MODULE + "/internal/leaf"
        other = GO.MODULE + "/internal/elsewhere"
        with tempfile.TemporaryDirectory() as directory:
            tmpfs = Path(directory)
            with (mock.patch.object(GO, "TMPFS", tmpfs),
                  mock.patch.object(GO.os, "statvfs") as stat,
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
        plan = GO.pack(GO.units_for(packages, durations))
        self.assertEqual(plan, GO.pack(GO.units_for(reversed(packages), durations)))
        calls = [call for units in plan for call in GO.invocations(units, durations)]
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
        plan = GO.pack(GO.units_for([backup], durations))
        calls = [call for units in plan for call in GO.invocations(units, durations)]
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
        units = list(GO.units_for([GO.BACKUP], durations))
        call, = GO.invocations([units[0], units[2]], durations)
        self.assertEqual(call.run, ".")
        self.assertEqual(call.skip, "^(TestB)$")
        self.assertEqual(call.timeout, "30m")
        ordinary, = GO.invocations([GO.Unit(GO.MODULE + "/internal/reviews", 1)], {})
        self.assertEqual(ordinary.timeout, "20m")
        self.assertEqual(call.command("go")[:6], ["go", "test", "-race", "-p=1", "-count=1", "-json"])

    def test_ordinary_budget_exclusions_do_not_drop_other_race_tests(self):
        budget = GO.ordinary_budget_tests()
        self.assertIn("TestCurrentSummaryBulkObservationReplacementUsesOrdinaryWriteBudget", budget)
        package = GO.MODULE + "/internal/reviews"
        unsharded = GO.MODULE + "/internal/coordimport"
        omitted = "TestCurrentSummaryBulkObservationReplacementUsesOrdinaryWriteBudget"
        durations = {package: (20, {omitted: 15, "TestRegular": 1})}
        units = list(GO.units_for([package, unsharded], durations, budget))
        self.assertNotIn(omitted, [u.test for u in units])
        calls = GO.invocations(units, durations, budget)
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
        calls = GO.invocations(list(GO.units_for([package], {}, budget)), {}, budget)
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
        units = list(GO.units_for([package], durations, budget))
        call, = GO.invocations(units, durations, budget)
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
                GO.record(source, output, 1234)
            last = source / f"shard-{GO.SHARDS - 1}.json"
            last.write_text(json.dumps({**case, "Action": "fail"}) + "\n")
            with self.assertRaisesRegex(ValueError, "failed timing evidence"):
                GO.record(source, output, 1234)
            self.assertFalse(output.exists())
            last.write_text("\n".join(map(json.dumps, [case, case, package])) + "\n")
            self.assertIsNone(GO.record(source, output, 1234))
            self.assertEqual(GO.load_durations(output),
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
        self.assertEqual(jobs, {"changes", "static", "linux", "qualification", "native-smoke", "validate"})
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
        for command in ["make build", "make smoke", "make browser-smoke", 'make offsite-smoke RCLONE="$RUNNER_TEMP/rclone"']:
            self.assertIn("run: " + command, workflow)
        makefile = (ROOT / "Makefile").read_text()
        self.assertIn("test: test-race\n\t$(MAKE) vet", makefile)
        self.assertIn("GO_TEST_TIMEOUT ?= 20m", makefile)
        self.assertIn("test -race -p=2 -timeout='$(GO_TEST_TIMEOUT)' -run '$(GO_TEST_RUN)' $(GO_TEST_PACKAGES)", makefile)
        self.assertIn("GO_TEST_PACKAGES ?= ./...", makefile)
        self.assertIn("GO_TEST_RUN ?= .", makefile)
        self.assertIn(" -skip '^($(ORDINARY_BUDGET_TESTS))$$'", makefile)
        budget_target = makefile.split("\ntest-budgets:\n", 1)[1].split("\nvet:\n", 1)[0]
        for test in re.search(r"(?m)^ORDINARY_BUDGET_TESTS := (.+)$", makefile)[1].split("|"):
            self.assertRegex(test, r"^\$\([A-Z_]+\)$")
            self.assertIn(test, budget_target)
        qualification = workflow.split("\n  qualification:\n", 1)[1].split("\n  native-smoke:\n", 1)[0]
        self.assertIn("run: make test-budgets", qualification)
        self.assertEqual(workflow.count("cache: true"), 1)
        self.assertIn("name: Isolate the race build cache", linux)
        self.assertIn("cache: true\n          cache-dependency-path: go.sum", linux)
        # Only the selector reads earlier Actions runs, and only that.
        body = workflow.split("\n  changes:\n", 1)[1]
        selector, checks = body.split("\n  static:\n", 1)
        self.assertEqual(selector.count("permissions:"), 1)
        self.assertIn("    permissions:\n      contents: read\n      actions: read\n      pull-requests: read\n    outputs:", selector)
        self.assertNotIn("permissions:", checks)
        self.assertNotIn("website_only", workflow)
        self.assertNotIn("secrets.", workflow)

    def test_validate_refuses_every_non_success_family_result(self):
        workflow = (ROOT / ".github/workflows/ci.yml").read_text()
        gate = workflow.split("\n  validate:\n", 1)[1]
        self.assertIn("run: bash tools/ci/validate-ci.sh", gate)
        script = str(ROOT / "tools/ci/validate-ci.sh")
        env = dict(CHANGES_RESULT="success", STATIC_RESULT="success", LINUX_RESULT="success", QUALIFICATION_RESULT="success", NATIVE_RESULT="success", DOCS_ONLY="false", EVENT_NAME="pull_request", BASE_REF="main",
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



if __name__ == "__main__":
    unittest.main()
