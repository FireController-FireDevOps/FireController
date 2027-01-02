import importlib.util
import json
import os
from pathlib import Path
import subprocess
import sys
import tempfile
import unittest
from unittest.mock import patch

HERE = Path(__file__).resolve().parent
SCRIPT = HERE / "tests-not-on-develop.py"
WEBAPP = HERE.parents[1] / "webapp"


class TestsNotOnDevelopTest(unittest.TestCase):
    def setUp(self):
        temporary = tempfile.TemporaryDirectory()
        self.addCleanup(temporary.cleanup)
        self.root = Path(temporary.name).resolve()
        self.env = {k: v for k, v in os.environ.items() if not k.startswith("GIT_")}
        self.env.update(GIT_CONFIG_NOSYSTEM="1", GIT_CONFIG_GLOBAL=os.devnull)

    def git(self, *args):
        identity = ("-c", "user.name=t", "-c", "user.email=t@example.invalid", "-c", "commit.gpgsign=false")
        subprocess.run(["git", *identity, *args], cwd=self.root, env=self.env, check=True)

    def commit(self, files, develop=False):
        if not (self.root / ".git").exists():
            self.git("init", "-q")
        for name, body in files.items():
            path = self.root / name
            path.parent.mkdir(parents=True, exist_ok=True)
            path.write_text(body)
        self.git("add", ".")
        self.git("commit", "-qm", "change")
        if develop:
            self.git("update-ref", "refs/remotes/origin/develop", "HEAD")

    def run_script(self, *args, cwd=None):
        return subprocess.run([sys.executable, str(SCRIPT), *args], cwd=cwd or self.root, env=self.env,
                              capture_output=True, text=True)

    def test_reports_what_each_slice_adds_and_develop_lacks(self):
        self.commit({"a_test.go": "package a\nfunc TestShared(t *testing.T) {}\n"}, develop=True)
        self.git("branch", "base")
        self.commit({"b_test.go": "package a\nfunc TestLower(t *testing.T) {}\n"})
        self.git("branch", "lower")
        self.commit({"tools/x/test_y.py": "import unittest\nclass T(unittest.TestCase):\n    def test_upper(self): pass\n"})
        result = self.run_script("base", "lower", "HEAD", cwd=self.root / "tools/x")
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertEqual(result.stdout, "lower: 1 tests, 1 not on develop\n  TestLower  [b_test.go]\n"
                         "HEAD: 1 tests, 1 not on develop\n  test_upper  [tools/x/test_y.py]\n")

    def test_lost_case_in_a_kept_file_shows_even_when_its_name_is_reused(self):
        python = "import unittest\nclass A(unittest.TestCase):\n    def test_one(self): pass\n"
        second = "class B(unittest.TestCase):\n    def test_one(self): pass\n"
        self.commit({"test_a.py": python, "a_test.go": "package a\nfunc TestKept() {}\n"}, develop=True)
        self.commit({"test_a.py": python + second, "a_test.go": "package a\nfunc TestKept() {}\nfunc TestLost() {}\n"})
        result = self.run_script("HEAD")
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertEqual(result.stdout, "HEAD: 4 tests, 2 not on develop\n"
                         "  TestLost  [a_test.go]\n  test_one  [test_a.py]\n")

    def test_moved_test_is_not_missing(self):
        self.commit({"new_test.go": "package a\nfunc TestMoved() {}\n"}, develop=True)
        self.git("rm", "-q", "new_test.go")
        self.commit({"old_test.go": "package a\nfunc TestMoved() {}\n"})
        self.assertEqual(self.run_script("HEAD").stdout, "HEAD: 1 tests, 0 not on develop\n")

    def test_unlisted_file_on_either_side_is_not_a_clean_comparison(self):
        for broken in ("test_a.py", "a.test.ts"):
            with self.subTest(broken):
                self.commit({broken: "import missing_module\n"}, develop=True)
                result = self.run_script("HEAD")
                self.assertNotEqual(result.returncode, 0)
                self.assertIn("INCOMPLETE", result.stderr)
                self.assertIn(f"origin/develop: {broken}", result.stderr)

    def test_overlapping_python_discovery_does_not_count_failed_import_placeholder(self):
        root = "import unittest\nclass A(unittest.TestCase):\n    def test_root(self): pass\n"
        extra = "import unittest\nfrom . import helper\nclass B(unittest.TestCase):\n    def test_extra(self): pass\n"
        self.commit({"test_root.py": root}, develop=True)
        self.commit({"pkg/__init__.py": "", "pkg/helper.py": "", "pkg/test_extra.py": extra})
        result = self.run_script("HEAD")
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertEqual(result.stdout, "HEAD: 2 tests, 1 not on develop\n  test_extra  [pkg/test_extra.py]\n")

    def test_load_tests_errors_leave_discovery_incomplete(self):
        base = (
            "import unittest\n"
            "class T(unittest.TestCase):\n"
            "    def test_one(self): pass\n"
        )
        self.commit({"test_a.py": base}, develop=True)
        for keep_failed_case in (True, False):
            with self.subTest(keep_failed_case=keep_failed_case):
                hook = (
                    "\ndef load_tests(loader, tests, pattern):\n"
                    "    missing = loader.loadTestsFromName('inventory_missing_example')\n"
                )
                if keep_failed_case:
                    hook += "    tests.addTests(missing)\n"
                hook += "    return tests\n"
                self.commit({"test_a.py": base + hook})
                result = self.run_script("HEAD")
                self.assertNotEqual(result.returncode, 0)
                self.assertIn("HEAD: 1 tests, 0 not on develop", result.stdout)
                self.assertIn("INCOMPLETE", result.stderr)
                self.assertIn("Python discovery error", result.stderr)

    def test_failed_lister_keeps_names_but_marks_inventory_incomplete(self):
        self.commit({"test_a.py": "import unittest\nclass T(unittest.TestCase):\n    def test_one(self): pass\n"}, develop=True)
        spec = importlib.util.spec_from_file_location("inventory_fixture", SCRIPT)
        module = importlib.util.module_from_spec(spec)
        spec.loader.exec_module(module)
        self.assertIsNotNone(module.TEST_FILE.search("editorial-markdown.browser.mjs"))
        real_run = subprocess.run

        def fake_lister(args, *extra, **kwargs):
            if isinstance(args, list) and args[:2] == [sys.executable, "-c"]:
                Path(args[-1]).write_text(json.dumps({"files": {"test_a.py": ["test_one"]}, "failed": [], "unmatched": 0}))
                return subprocess.CompletedProcess(args, 1)
            return real_run(args, *extra, **kwargs)

        cwd = Path.cwd()
        try:
            os.chdir(self.root)
            with patch.object(module.subprocess, "run", side_effect=fake_lister):
                found, missing = module.inventory("HEAD")
        finally:
            os.chdir(cwd)
        self.assertEqual(found, {"test_a.py": ["test_one"]})
        self.assertEqual(missing, [f"{Path(sys.executable).name} test lister exited 1"])

    def test_unknown_ref_fails(self):
        self.commit({"a_test.go": "package a\n"}, develop=True)
        result = self.run_script("no-such-ref")
        self.assertNotEqual(result.returncode, 0)
        self.assertIn("no-such-ref", result.stderr)

    @unittest.skipUnless((WEBAPP / "node_modules/vitest").exists(), "needs npm ci in webapp")
    def test_vitest_lists_every_declaration_form_without_running_tests(self):
        (self.root / "webapp/src").mkdir(parents=True)
        (self.root / "tools").mkdir()
        (self.root / "webapp/package.json").write_text('{"type": "module"}')
        (self.root / "webapp/node_modules").symlink_to(WEBAPP / "node_modules")
        # The forms that reading the source kept missing.
        (self.root / "webapp/src/forms.test.tsx").write_text(r"""import { describe, it, test } from 'vitest';
const f = () => { throw new Error('a test ran'); };
const render = (x: unknown) => x, flag = false, value = '';
it.skip('skip', f); it.todo('todo'); it.skipIf(true)('skipIf', f); test.runIf(false)('runIf', f);
it(/* reason */ 'comment', f); it ('spaced', f);
test.each ([0, 1]) /* reason */ ('row %i', f);
describe('suite', () => { it('one line', f) }); describe.skip('off', () => { it('in skipped suite', f) });
const label = () => `${render(<div>Use ` here</div>)}`; it('after template', f);
if (flag) /[/*]/.test(value); test('after regex', f);
for (const n of ['a', 'b']) it('computed ' + n, f);
it('half \uD83D', f);
""")
        (self.root / "webapp/src/only.test.ts").write_text(
            "import { it } from 'vitest';\nit.only('only', () => {}); it('beside only', () => {});\n")
        (self.root / "webapp/src/empty.test.ts").write_text("export {};\n")
        (self.root / "webapp/src/broken.test.ts").write_text(
            "import { it } from 'vitest';\nimport './missing';\nit('hidden', () => {});\n")
        (self.root / "tools/node.test.mjs").write_text(
            "import test from 'node:test';\ntest('node case', () => { throw new Error('a test ran'); });\n")
        (self.root / "webapp/src/sample.browser.mjs").write_text(
            "import { test } from 'node:test';\ntest('browser case', () => { throw new Error('a test ran'); });\n")
        output = self.root / "names.json"
        result = subprocess.run(["node", HERE / "list-js-tests.mjs", self.root, output], capture_output=True, text=True)
        self.assertTrue(output.exists(), result.stderr)
        self.assertNotIn("a test ran", result.stdout + result.stderr)
        self.assertIn("missing", result.stderr)
        # The empty and broken files are absent, so the comparison reports them.
        self.assertEqual(json.loads(output.read_text()), {
            "webapp/src/forms.test.tsx": [
                "skip", "todo", "skipIf", "runIf", "comment", "spaced", "row 0", "row 1", "one line",
                "in skipped suite", "after template", "after regex", "computed a", "computed b", "half \ud83d"],
            "webapp/src/only.test.ts": ["only", "beside only"],
            "tools/node.test.mjs": ["node case"],
            "webapp/src/sample.browser.mjs": ["browser case"],
        })


if __name__ == "__main__":
    unittest.main()
