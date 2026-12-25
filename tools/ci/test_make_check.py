import os
import shutil
import subprocess
import tempfile
import unittest
from pathlib import Path

MAKEFILE = Path(__file__).resolve().parents[2] / "Makefile"

DOCS_GO_STEP = "go test -count=1 -run ^TestDocumentedCommandsAndToolsExist$ ./internal/cli"
BUDGET_PACKAGE = "github.com/FireController-FireDevOps/FireController/internal/reviewruntime"
BUDGET_TEST = "TestHostedCompletionUnchangedPollingSurvivesJournalLimitAndRestart"
BUDGET_STEPS = (
    "go list ./...",
    f"go test -race=false -list ^{BUDGET_TEST}$ {BUDGET_PACKAGE}",
    f"go test -race=false -v -count=1 -timeout=20m -run ^{BUDGET_TEST}$ {BUDGET_PACKAGE}",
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
            "import subprocess, sys\n"
            "from pathlib import Path\n"
            "with Path('calls').open('a') as calls:\n"
            "    calls.write('lock\\n')\n"
            "sys.exit(subprocess.call(sys.argv[sys.argv.index('--') + 1:]))\n"
        )
        for suite, marker in (("ci", "ci-selection"), ("deploy", "deploy-selection"), ("release", "release-selection")):
            directory = self.root / "tools" / suite
            directory.mkdir(exist_ok=True)
            verify_deploy_environment = (
                "        self.assertTrue(Path(os.environ['TMPDIR']).is_symlink())\n"
                "        self.assertNotEqual(Path(os.environ['TMPDIR']), Path(os.environ['TMPDIR']).resolve())\n"
                "        previous = os.umask(0o022)\n"
                "        os.umask(previous)\n"
                "        self.assertEqual(previous, 0o022)\n"
            ) if suite == "deploy" else ""
            fixture = "test_package_clients.py" if suite == "release" else "test_marker.py"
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
        for name in ("go", "gofmt", "actionlint", "npm"):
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
        env = {k: v for k, v in os.environ.items() if k not in {"MAKEFLAGS", "MFLAGS", "MAKELEVEL", "MAKEOVERRIDES"}}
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

    def test_check_dry_run_prints_steps_without_running_lock_or_workloads(self):
        output = self.make("-n", "check").stdout
        self.assertIn("go test -race", output)
        self.assertIn("go vet", output)
        self.assertIn("npm run docs:check", output)
        self.assertFalse((self.root / "calls").exists())

    def read_steps(self, *args):
        calls = self.root / "calls"
        calls.unlink(missing_ok=True)
        self.make(*args)
        steps = calls.read_text().splitlines()
        return sorted(s.split(" -", 1)[0].rstrip() if s.startswith(("go test -race ", "actionlint -")) else s.rstrip() for s in steps)

    def test_check_shares_all_explicit_check_steps(self):
        goals = ("check-steps", "workflow-check", "ci-selection-check", "browser-check", "fmt-check", "test", "docs-check", "test-race", "test-budgets", "vet")
        expected = sorted(("lock", "actionlint", "ci-selection", "deploy-selection", "release-selection", "npm --prefix webapp run check", "gofmt -l cmd internal tools", "go test", "go vet ./...", DOCS_GO_STEP, "npm run docs:check", *BUDGET_STEPS))
        for args in (("check",), ("-j2", "check", "test-race"), ("-j2", "test-race", "check"), ("-j4", "check", *goals), ("-j4", *goals, "check")):
            with self.subTest(args=args):
                self.assertEqual(self.read_steps(*args), expected)

    def test_check_steps_still_work_without_check(self):
        expected = {
            "workflow-check": ["actionlint"],
            "ci-selection-check": ["ci-selection", "deploy-selection", "release-selection"],
            "browser-check": ["npm --prefix webapp run check"],
            "fmt-check": ["gofmt -l cmd internal tools"],
            "test": ["go test", "go vet ./...", *BUDGET_STEPS],
            "test-budgets": BUDGET_STEPS,
            "test-race": ["go test"],
            "vet": ["go vet ./..."],
            "docs-check": [DOCS_GO_STEP, "npm run docs:check"],
        }
        for goal, steps in expected.items():
            with self.subTest(goal=goal):
                self.assertEqual(self.read_steps(goal), sorted(steps))
        self.assertEqual(self.read_steps("check-steps"), sorted(s for goal, steps in expected.items() if goal not in {"test-race", "test-budgets", "vet"} for s in steps))

    def test_check_does_not_swallow_an_unrelated_goal(self):
        steps = self.read_steps("-j2", "check", "build")
        self.assertEqual(steps.count("lock"), 1)
        self.assertEqual(steps.count("npm --prefix webapp run build"), 1)
        self.assertEqual(sum(s.startswith("go build ") for s in steps), 3)