import importlib.util
import os
import subprocess
import tempfile
import unittest
from pathlib import Path
from unittest.mock import patch

HERE = Path(__file__).resolve().parent
spec = importlib.util.spec_from_file_location('test_coverage', HERE / 'test-coverage.py')
coverage = importlib.util.module_from_spec(spec)
spec.loader.exec_module(coverage)


class TestCoverage(unittest.TestCase):
    def setUp(self):
        # Both fixture Git commands and coverage.check must use the fixture's
        # own index, not an inherited index/worktree from a parent Git hook.
        env = {k: v for k, v in os.environ.items() if not k.startswith("GIT_")}
        environment = patch.dict(os.environ, env, clear=True)
        environment.start()
        self.addCleanup(environment.stop)

    def repo(self, files: dict[str, str]) -> Path:
        directory = tempfile.TemporaryDirectory()
        self.addCleanup(directory.cleanup)
        root = Path(directory.name)
        for path, text in files.items():
            (root / path).parent.mkdir(parents=True, exist_ok=True)
            (root / path).write_text(text, encoding='utf-8')
        subprocess.run(['git', 'init', '-q', '.'], cwd=root, check=True)
        subprocess.run(['git', 'add', '-A'], cwd=root, check=True)
        return root

    def test_discover_line_covers_its_folder(self):
        root = self.repo({'Makefile': "check:\n\tpython3 -m unittest discover -s tools/a -p 'test_*.py'\n", 'tools/a/test_x.py': ''})
        self.assertEqual(coverage.check(root), [])

    def test_list_form_inside_python_c_counts(self):
        make = 'check:\n\tpython3 -c \'subprocess.run([sys.executable, "-m", "unittest", "discover", "-s", "tools/a", "-p", "test_*.py"])\'\n'
        root = self.repo({'Makefile': make, 'tools/a/test_x.py': ''})
        self.assertEqual(coverage.check(root), [])

    def test_workflow_lines_count(self):
        root = self.repo({'.github/workflows/w.yml': "run: python3 -m unittest discover -s tools/a -p 'test_x*.py'\n", 'tools/a/test_x.py': ''})
        self.assertEqual(coverage.check(root), [])

    def test_commented_discovery_does_not_count(self):
        root = self.repo({
            'Makefile': "# python3 -m unittest discover -s tools/a -p 'test_*.py'\n",
            '.github/workflows/w.yml': "# run: python3 -m unittest discover -s tools/a -p 'test_*.py'\n",
            'tools/a/test_x.py': '',
        })
        self.assertEqual(len(coverage.check(root)), 1)

    def test_unrun_file_fails(self):
        root = self.repo({'Makefile': "check:\n\tpython3 -m unittest discover -s tools/a -p 'test_one.py'\n", 'tools/a/test_one.py': '', 'tools/a/test_two.py': '', 'tools/b/test_three.py': ''})
        problems = coverage.check(root)
        self.assertEqual(len(problems), 2)
        self.assertIn('tools/a/test_two.py is not run by CI', problems[0])
        self.assertIn('tools/b/test_three.py is not run by CI', problems[1])

    def test_nested_file_is_not_covered_by_parent_folder(self):
        root = self.repo({'Makefile': "check:\n\tpython3 -m unittest discover -s tools -p 'test_*.py'\n", 'tools/a/test_x.py': ''})
        self.assertEqual(len(coverage.check(root)), 1)

    def test_skip_list_needs_a_reason_and_must_stay_current(self):
        root = self.repo({
            'Makefile': "check:\n\tpython3 -m unittest discover -s tools/a -p 'test_*.py'\n",
            'tools/a/test_run.py': '', 'tools/b/test_skipped.py': '', 'tools/b/test_bare.py': '',
            coverage.SKIPS: '# comment\ntools/b/test_skipped.py Needs hardware.\ntools/b/test_bare.py\ntools/a/test_run.py Was flaky.\ntools/gone/test_old.py Removed.\n',
        })
        problems = coverage.check(root)
        self.assertEqual(len(problems), 3, problems)
        self.assertIn('test_bare.py needs a reason', problems[0])
        self.assertIn('tools/a/test_run.py is run by CI but still listed', problems[1])
        self.assertIn('tools/gone/test_old.py, which is not a tracked test file', problems[2])

    def test_this_repository_passes(self):
        self.assertEqual(coverage.check(HERE.parents[1]), [])


if __name__ == '__main__':
    unittest.main()
