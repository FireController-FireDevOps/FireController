"""Preview gate ownership without invoking the actual lock or any workload."""

import os
from pathlib import Path
import shutil
import subprocess
import tempfile
import unittest
from unittest.mock import patch


MAKEFILE = Path(__file__).resolve().parents[2] / "Makefile"


# The fixtures assert this Makefile's defaults, not a caller's local test
# selection. Explicit command-line overrides in individual tests still win.
MAKE_FIXTURE_ENV = {
    "MAKEFLAGS", "MFLAGS", "MAKELEVEL", "MAKEOVERRIDES", "GNUMAKEFLAGS",
    "GO", "GOFMT", "ACTIONLINT", "RCLONE", "RACE_BASE", "PREDEPLOY_SLOW_SECONDS",
    "GO_TEST_PACKAGES", "GO_TEST_RUN", "GO_TEST_TIMEOUT", "GO_TEST_TMPFS",
    "GO_TEST_JOBS", "GO_TEST_SHARDS", "GO_TEST_SHARD", "FC_TEST_LOCK_HELD",
}


def make_fixture_env():
    return {k: v for k, v in os.environ.items() if k not in MAKE_FIXTURE_ENV}


@unittest.skipUnless(shutil.which("make") and os.name == "posix", "requires GNU Make on POSIX")
class MakeGatePreviewTest(unittest.TestCase):
    def preview(self, mode, *goals):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            shutil.copyfile(MAKEFILE, root / "Makefile")
            env = make_fixture_env()
            # If make attempts any real command instead of showing the preview,
            # record it and fail; the recursive make process itself is real.
            for name in ("python3", "go", "gofmt", "npm", "node", "actionlint", "git", "fixture-lock"):
                command = root / name
                command.write_text("#!/bin/sh\nprintf '%s\\n' \"$0\" >> calls\nexit 99\n")
                command.chmod(0o755)
            env["PATH"] = str(root) + os.pathsep + env["PATH"]
            run = subprocess.run(
                ["make", mode, "--no-print-directory", "-j2", "MACHINE_LOCK=fixture-lock", "ACTIONLINT=actionlint",
                 "GO=go", "GOFMT=gofmt", *goals],
                cwd=root, env=env, capture_output=True, text=True, check=True, timeout=15,
            )
            self.assertFalse((root / "calls").exists())
            self.assertNotIn("fixture-lock", run.stdout)
            return run.stdout

    def test_locked_check_previews_each_explicit_owned_step_once(self):
        for goals in (("check",), ("check", "test-race", "test-budgets", "vet", "browser-check"),
                      ("test-race", "browser-check", "check-steps", "check")):
            with self.subTest(goals=goals):
                output = self.preview("-n", *goals)
                for step in (
                    "tools/ci/go-tests.py run --race --jobs",
                    "go list -race=false ./...",
                    "go vet ./...",
                    "npm --prefix webapp run check",
                    "npm run docs:check",
                ):
                    self.assertEqual(output.count(step), 1, msg=step)

    def test_standalone_race_and_unrelated_build_keep_recipes(self):
        self.assertIn("tools/ci/go-tests.py run --race --jobs", self.preview("-n", "test-race"))
        output = self.preview("-n", "check", "build")
        self.assertEqual(output.count("go build -trimpath"), 3)

    def test_independent_maintenance_goals_remain_visible_with_check(self):
        commands = (
            ("hooks", "git config core.hooksPath .githooks"),
            ("pre-push-check", "tools/ci/pre-push-check.sh 'fixture-base'"),
            ("race-durations-refresh", "python3 tools/ci/go-tests.py refresh"),
        )
        goals = tuple(goal for goal, _ in commands)
        for combined in (goals, ("check", *goals), (*goals, "check")):
            with self.subTest(goals=combined):
                output = self.preview("-n", "BASE=fixture-base", *combined)
                for _, recipe in commands:
                    self.assertEqual(output.count(recipe), 1, msg=recipe)
                if "check" in combined:
                    self.assertEqual(output.count("tools/ci/go-tests.py run --race --jobs"), 1)

    def test_predeploy_keeps_balanced_work_and_only_available_browser_checks(self):
        output = self.preview("--dry-run", "check-predeploy")
        self.assertIn("tools/ci/go-tests.py run --no-race --cache", output)
        self.assertIn("tools/ci/go-tests.py run --race --cache", output)
        self.assertEqual(output.count("python3 tools/ci/local_check_settings.py pin -- 'origin/main'"), 1)
        self.assertEqual(output.count('--predeploy-base "$base"'), 2)
        self.assertEqual(output.count("--slow-seconds 3"), 2)
        self.assertNotIn("npm --prefix webapp run snapshot", output)

    def test_existing_local_selection_and_timeout_controls(self):
        race = self.preview("-n", "test-race", "GO_TEST_TIMEOUT=7m", "GO_TEST_PACKAGES=./internal/core", "GO_TEST_RUN=TestCore")
        self.assertIn("--timeout '7m'", race)
        self.assertIn("--packages './internal/core'", race)
        self.assertIn("--run 'TestCore'", race)
        self.assertIn("--disk-temp", race)
        self.assertNotIn("--disk-temp", self.preview("-n", "test-race", "GO_TEST_TMPFS=1"))
        changed = self.preview("-n", "test-changed", "GO_TEST_TIMEOUT=7m", "GO_TEST_TMPFS=1")
        self.assertIn("go-tests.py changed --base 'origin/main' --timeout '7m' --tmpfs", changed)
        self.assertNotIn("--skip", changed)

    def test_inherited_make_defaults_cannot_change_fixture_expectations(self):
        with patch.dict(os.environ, {'GO_TEST_PACKAGES': './inherited', 'GO_TEST_RUN': 'Inherited',
                                    'GO_TEST_TIMEOUT': '2m', 'GO_TEST_TMPFS': '1',
                                    'GO_TEST_JOBS': '7', 'GO_TEST_SHARDS': '8', 'GO_TEST_SHARD': '4',
                                    'RACE_BASE': 'inherited/base', 'PREDEPLOY_SLOW_SECONDS': '99'}):
            race = self.preview('-n', 'test-race')
            self.assertIn("--timeout '20m'", race)
            self.assertIn("--packages './...'", race)
            self.assertIn("--run '.'", race)
            self.assertIn('--disk-temp', race)
            self.assertIn('--jobs 0 --shards 1 --shard 0', race)
            predeploy = self.preview('-n', 'check-predeploy')
            self.assertEqual(predeploy.count("python3 tools/ci/local_check_settings.py pin -- 'origin/main'"), 1)
            self.assertEqual(predeploy.count('--predeploy-base "$base"'), 2)
            self.assertEqual(predeploy.count('--slow-seconds 3'), 2)
            overridden = self.preview('-n', 'test-race', 'GO_TEST_TIMEOUT=7m', 'GO_TEST_TMPFS=1')
            self.assertIn("--timeout '7m'", overridden)
            self.assertNotIn('--disk-temp', overridden)

    def test_standalone_heavy_targets_queue_behind_the_lock(self):
        makefile = MAKEFILE.read_text()
        for goal in ("test-budgets", "smoke", "browser-smoke", "offsite-smoke"):
            with self.subTest(goal=goal):
                self.assertIn(f"\n{goal}:\n\t$(CHECK_MACHINE_LOCK) $(MAKE) {goal}-steps\n", makefile)
                self.assertIn(" test ", self.preview("-n", goal))

    def test_existing_smoke_and_budget_checks_remain(self):
        browser = self.preview("-n", "browser-smoke-steps")
        smoke = self.preview("-n", "smoke-steps")
        for name in ("TestPackagedProjectManagementSmoke", "TestPackagedTextAuthoringSmoke", "TestPackagedRetainedStateRestartSmoke"):
            self.assertIn(name, smoke)
        for name in ("TestBrowserFailureDiagnosticsRetained", "TestPictureHarnessBoundsMissingOpenAndHTTP", "TestPagePictureServiceRejectsOversizedBody"):
            self.assertIn(name, browser)
        self.assertNotIn("TestPackagedReviewArchiveSmoke", browser)
        core = "github.com/FireController-FireDevOps/FireController/internal/core"
        backfill = "TestBackfillLargeHistoryRunsOnlineAndReadsStayCorrect"
        self.assertIn(f"{core}) budget_tests='{backfill}'", self.preview("-n", "test-budgets-steps"))
        # The race suite keeps its smaller run of the same test.
        self.assertNotIn(backfill, self.preview("-n", "test-race"))

DOCS_GO_STEP = "go test -count=1 -run ^TestDocumentedCommandsAndToolsExist$ ./internal/cli"
BROWSER_TYPES_STEP = "go test -count=1 ./tools/browsertypes"
RACE_STEP = "go-tests run --race"
BUDGET_PACKAGE = "github.com/FireController-FireDevOps/FireController/internal/reviewruntime"
BUDGET_TEST = "TestHostedCompletionUnchangedPollingSurvivesJournalLimitAndRestart"
BUDGET_STEPS = (
    "go list -race=false ./...",
    f"go test -race=false -list ^{BUDGET_TEST}$ {BUDGET_PACKAGE}",
    f"go test -race=false -v -count=1 -timeout=20m -run ^{BUDGET_TEST}$ {BUDGET_PACKAGE}",
)
SELECTION_FIXTURES = (
    ("ci", "test_marker.py", "ci-selection"),
    ("deploy", "test_marker.py", "deploy-selection"),
    ("install", "test_marker.py", "install-selection"),
    ("diagnostics", "test_marker.py", "diagnostics-selection"),
    ("release", "test_package_clients.py", "release-selection"),
    ("release", "test_other_release.py", "release-other-selection"),
    ("restore-proof", "test_marker.py", "restore-proof-selection"),
    ("recovery", "test_marker.py", "recovery-selection"),
    ("heartbeat", "test_marker.py", "heartbeat-selection"),
)
SELECTION_STEPS = (
    *(marker for _, _, marker in SELECTION_FIXTURES),
    "coverage-selection",
    "node --test tools/pageshot/capture-boundaries.test.mjs tools/pageshot/profile.test.mjs"
    " tools/pageshot/retention-and-failures.test.mjs tools/pageshot/service-startup.test.mjs",
)


@unittest.skipUnless(shutil.which("make") and os.name == "posix", "requires GNU Make on POSIX")
class MakeCheckTest(unittest.TestCase):
    def setUp(self):
        tmp = tempfile.TemporaryDirectory()
        self.addCleanup(tmp.cleanup)
        self.root = Path(tmp.name)
        shutil.copyfile(MAKEFILE, self.root / "Makefile")
        (self.root / "tools/ci").mkdir(parents=True)
        (self.root / "tools/ci/machine_lock.py").write_text(
            "import os, subprocess, sys\n"
            "from pathlib import Path\n"
            "assert sys.argv[1:3] == ['run', '--']\n"
            "env = dict(os.environ)\n"
            "if not env.get('FC_TEST_LOCK_HELD'):\n"
            "    with Path('calls').open('a') as calls:\n"
            "        calls.write('lock\\n')\n"
            "env['FC_TEST_LOCK_HELD'] = '1'\n"
            "sys.exit(subprocess.call(sys.argv[3:], env=env))\n"
        )
        (self.root / "tools/ci/go-tests.py").write_text(
            "import sys\n"
            "from pathlib import Path\n"
            "assert sys.argv[1:3] == ['run', '--race']\n"
            "assert all(flag in sys.argv for flag in ('--jobs', '--shards', '--shard', '--packages', '--run', '--skip'))\n"
            "with Path('calls').open('a') as calls:\n"
            "    calls.write('go-tests ' + ' '.join(sys.argv[1:3]) + '\\n')\n"
        )
        # Exercise the real suite runner so a missing directory or broken
        # discovery is visible even when the Make command stays unchanged.
        script = self.root / "tools/ci/test-coverage.py"
        shutil.copyfile(Path(__file__).with_name("test-coverage.py"), script.with_name("suite.py"))
        script.write_text(
            "import subprocess, sys\n"
            "from pathlib import Path\n"
            "subprocess.run([sys.executable, 'tools/ci/suite.py'], check=True)\n"
            "with Path('calls').open('a') as calls:\n"
            "    calls.write('coverage-selection\\n')\n"
        )
        for suite, fixture, marker in SELECTION_FIXTURES:
            directory = self.root / "tools" / suite
            directory.mkdir(exist_ok=True)
            verify_deploy_environment = (
                "        self.assertTrue(Path(os.environ['TMPDIR']).is_symlink())\n"
                "        self.assertNotEqual(Path(os.environ['TMPDIR']), Path(os.environ['TMPDIR']).resolve())\n"
                "        previous = os.umask(0o022)\n"
                "        os.umask(previous)\n"
                "        self.assertEqual(previous, 0o022)\n"
            ) if suite == "deploy" else ""
            (directory / fixture).write_text(
                "import os\n"
                "import unittest\n"
                "from pathlib import Path\n"
                "class MarkerTest(unittest.TestCase):\n"
                "    def test_discovery(self):\n"
                + verify_deploy_environment
                + "        with Path('calls').open('a') as calls:\n"
                f"            calls.write({(marker + chr(10))!r})\n"
            )
        git_env = {k: v for k, v in os.environ.items() if not k.startswith("GIT_")}
        for command in (["init", "-q"], ["add", "tools"]):
            subprocess.run(["git", *command], cwd=self.root, check=True, env=git_env)
        for name in ("go", "gofmt", "actionlint", "npm", "node"):
            command = self.root / name
            script = f'#!/bin/sh\nprintf "%s\\n" "{name} $*" >> calls\n'
            if name == "go":
                script += (
                    f'if [ "$1" = list ]; then printf "%s\\n" "{BUDGET_PACKAGE}";\n'
                    f'elif [ "$1 $2 $3" = "test -race=false -list" ]; then printf "%s\\n" "{BUDGET_TEST}"; fi\n'
                )
            command.write_text(script)
            command.chmod(0o755)

    def make(self, *args):
        env = make_fixture_env()
        env["PATH"] = str(self.root) + os.pathsep + env["PATH"]
        return subprocess.run(
            ["make", "--no-print-directory", "GO=go", "GOFMT=gofmt", "ACTIONLINT=actionlint", *args],
            cwd=self.root,
            env=env,
            capture_output=True,
            text=True,
            check=True,
            timeout=30,
        )

    def test_skipped_or_overridden_recipes_cannot_report_a_successful_suite(self):
        # A green Make exit alone cannot satisfy the next workflow step.
        output = self.root / 'step-output'
        with patch.dict(os.environ, {'GITHUB_OUTPUT': str(output)}):
            self.make('ci-selection-check')
            self.assertEqual(output.read_text(), 'python_tests=passed\n')
            output.unlink()
            true = shutil.which("true")
            self.assertIsNotNone(true, "requires the portable true utility")
            for args in (('-n',), (f'SHELL={true}',)):
                with self.subTest(args=args):
                    self.make(*args, 'ci-selection-check')
                    self.assertFalse(output.exists())
            with (self.root / 'Makefile').open('a') as makefile:
                makefile.write('\nci-selection-check: ;\n')
            self.make('ci-selection-check')
            self.assertFalse(output.exists())

    def test_check_dry_run_prints_steps_without_running_lock_or_workloads(self):
        output = self.make("-n", "check").stdout
        self.assertIn("tools/ci/go-tests.py run --race", output)
        self.assertIn("go vet", output)
        self.assertIn("npm run docs:check", output)
        self.assertNotIn("machine_lock.py", output)
        self.assertFalse((self.root / "calls").exists())

    def read_steps(self, *args):
        calls = self.root / "calls"
        calls.unlink(missing_ok=True)
        self.make(*args)
        steps = calls.read_text().splitlines()
        return sorted("actionlint" if s.startswith("actionlint -") else s.rstrip() for s in steps)

    def check_steps(self):
        return sorted((
            "actionlint",
            *SELECTION_STEPS,
            BROWSER_TYPES_STEP,
            "npm --prefix webapp run check",
            "gofmt -l cmd internal tools",
            RACE_STEP,
            "go vet ./...",
            DOCS_GO_STEP,
            "npm run docs:check",
            *BUDGET_STEPS,
        ))

    def test_check_shares_all_explicit_check_steps(self):
        goals = (
            "check-steps", "workflow-check", "ci-selection-check", "browser-check",
            "fmt-check", "test", "docs-check", "test-race", "test-budgets", "vet",
        )
        expected = sorted(("lock", *self.check_steps()))
        for args in (("check",), ("-j2", "check", "test-race"), ("-j2", "test-race", "check"),
                     ("-j4", "check", *goals), ("-j4", *goals, "check")):
            with self.subTest(args=args):
                self.assertEqual(self.read_steps(*args), expected)

    def test_check_steps_still_work_without_check(self):
        expected = {
            "workflow-check": ["actionlint"],
            "ci-selection-check": SELECTION_STEPS,
            "browser-check": [BROWSER_TYPES_STEP, "npm --prefix webapp run check"],
            "fmt-check": ["gofmt -l cmd internal tools"],
            "test": ["lock", RACE_STEP, "go vet ./...", *BUDGET_STEPS],
            "test-budgets": ["lock", *BUDGET_STEPS],
            "test-race": [RACE_STEP],
            "vet": ["go vet ./..."],
            "docs-check": [DOCS_GO_STEP, "npm run docs:check"],
        }
        for goal, steps in expected.items():
            with self.subTest(goal=goal):
                self.assertEqual(self.read_steps(goal), sorted(steps))
        self.assertEqual(self.read_steps("check-steps"), sorted(("lock", *self.check_steps())))

    def test_check_does_not_swallow_an_unrelated_goal(self):
        steps = self.read_steps("-j2", "check", "build")
        build_steps = [s for s in steps if s.startswith("go build ")]
        self.assertEqual(len(build_steps), 3)
        self.assertEqual(
            [s for s in steps if not s.startswith("go build ")],
            sorted(("lock", *self.check_steps(), "npm --prefix webapp run build")),
        )
