import importlib.util
import os
import subprocess
import tempfile
import sys
import unittest
from pathlib import Path
from unittest.mock import patch

HERE = Path(__file__).resolve().parent
spec = importlib.util.spec_from_file_location('test_coverage', HERE / 'test-coverage.py')
coverage = importlib.util.module_from_spec(spec)
spec.loader.exec_module(coverage)


class TestCoverage(unittest.TestCase):
    """Keep the old misleading recipe and workflow cases as negative controls.

    No script text is credit, even when the script looks runnable. Positive
    controls now run real discovery. Partial controls pass only the subset of
    files whose execution was observed, independent of the surrounding text.
    """
    def assert_complete_run(self, root):
        self.assertTrue(coverage.check(root), 'source alone must never count')
        suites = sorted({os.path.relpath(path.parent, root / 'tools')
                         for path in root.rglob('test_*.py')})
        self.assertEqual(coverage.check(root, coverage.run_suites(root, suites)), [])


    def setUp(self):
        # Both fixture Git commands and coverage.check must use the fixture's
        # own index, not an inherited index/worktree from a parent Git hook.
        env = {k: v for k, v in os.environ.items() if not k.startswith("GIT_")}
        environment = patch.dict(os.environ, env, clear=True)
        environment.start()
        self.addCleanup(environment.stop)

    def write_workflow(self, path: Path, text: str):
        """Wrap abbreviated fixtures in a real job/steps mapping."""
        lines = text.splitlines()
        if lines and lines[0].startswith('run:'):
            text = 'jobs:\n  fixture:\n    steps:\n      - ' + lines[0] + '\n'
            text += ''.join('        ' + line + '\n' for line in lines[1:])
        elif 'steps:' in lines:
            index = lines.index('steps:')
            text = ''.join(line + '\n' for line in lines[:index])
            text += 'jobs:\n  fixture:\n'
            text += ''.join('    ' + line + '\n' for line in lines[index:])
        path.write_text(text, encoding='utf-8')

    def repo(self, files: dict[str, str]) -> Path:
        directory = tempfile.TemporaryDirectory()
        self.addCleanup(directory.cleanup)
        root = Path(directory.name)
        for path, text in files.items():
            (root / path).parent.mkdir(parents=True, exist_ok=True)
            if path.startswith('.github/workflows/'):
                self.write_workflow(root / path, text)
            else:
                if Path(path).name.startswith('test_') and path.endswith('.py') and not text:
                    text = 'import unittest\nclass Sample(unittest.TestCase):\n    def test_loaded(self): pass\n'
                (root / path).write_text(text, encoding='utf-8')
        subprocess.run(['git', 'init', '-q', '.'], cwd=root, check=True)
        subprocess.run(['git', 'add', '-A'], cwd=root, check=True)
        return root

    def test_only_completed_tests_credit_a_file(self):
        skipped = """import unittest
class Sample(unittest.TestCase):
    @unittest.skip("missing tool")
    def test_disabled(self): pass
"""
        root = self.repo({
            'tools/a/test_decorated.py': skipped,
            'tools/a/test_setup.py': """import unittest
class Sample(unittest.TestCase):
    def setUp(self): self.skipTest("missing tool")
    def test_disabled(self): pass
""",
            'tools/a/test_mixed.py': skipped + '    def test_active(self): pass\n',
        })
        executed = coverage.run_suites(root, ['a'])
        self.assertEqual(executed, {'tools/a/test_mixed.py'})
        self.assertEqual(len(coverage.check(root, executed)), 2)

    def test_function_test_case_credits_its_callable_not_the_loader(self):
        root = self.repo({
            'tools/a/test_class.py': '',
            'tools/a/test_callable.py': """def test_ok(): pass
""",
            'tools/a/test_loader.py': """import unittest
from test_callable import test_ok
def load_tests(loader, tests, pattern):
    return unittest.TestSuite((unittest.FunctionTestCase(test_ok),))
""",
            'tools/a/test_unsupported.py': """import unittest
def load_tests(loader, tests, pattern):
    return unittest.TestSuite((unittest.FunctionTestCase(bool),))
""",
        })
        executed = coverage.run_suites(root, ['a'])
        self.assertEqual(executed, {'tools/a/test_class.py', 'tools/a/test_callable.py'})
        self.assertEqual(len(coverage.check(root, executed)), 2)

    def test_discovery_uses_its_own_suite_imports_not_the_launcher_directory(self):
        root = self.repo({
            'tools/ci/suite_helper.py': 'VALUE = "ci"\n',
            'tools/ci/test_isolation.py': """import unittest
from pathlib import Path
import suite_helper
class Sample(unittest.TestCase):
    def test_own_helper_and_cwd(self):
        self.assertEqual(suite_helper.VALUE, "ci")
        self.assertTrue(Path("tools/ci").is_dir())
""",
            'tools/deploy/suite_helper.py': 'VALUE = "deploy"\n',
            'tools/deploy/test_isolation.py': """import importlib.util
import unittest
from pathlib import Path
import suite_helper
class Sample(unittest.TestCase):
    def test_own_helper_and_cwd(self):
        self.assertEqual(suite_helper.VALUE, "deploy")
        self.assertTrue(Path("tools/deploy").is_dir())
        self.assertIsNone(importlib.util.find_spec("machine_lock"))
""",
        })
        with patch.dict(os.environ, {'PYTHONPATH': ''}):
            executed = coverage.run_suites(root, ['ci', 'deploy'])
        self.assertEqual(executed, {'tools/ci/test_isolation.py', 'tools/deploy/test_isolation.py'})

    def test_tracked_inventory_ignores_foreign_git_repository_environment(self):
        workflow = 'run: echo no-tests\n'
        root = self.repo({'.github/workflows/w.yml': workflow, 'tools/a/test_uncovered.py': ''})
        foreign = self.repo({'.github/workflows/w.yml': workflow})
        expected = coverage.check(root)
        self.assertEqual(len(expected), 1)
        self.assertIn('tools/a/test_uncovered.py is not run by CI', expected[0])
        for env in (
                {'GIT_INDEX_FILE': str(foreign / '.git/index')},
                {'GIT_DIR': str(foreign / '.git'), 'GIT_WORK_TREE': str(foreign)},
                {'GIT_DIR': str(foreign / '.git'), 'GIT_WORK_TREE': str(foreign),
                 'GIT_INDEX_FILE': str(foreign / '.git/index')}):
            with self.subTest(env=env), patch.dict(os.environ, env):
                self.assertEqual(coverage.check(root), expected)

    def test_only_direct_job_step_run_is_workflow_evidence(self):
        direct = "python3 -m unittest discover -s tools/a -p 'test_*.py'"
        root = self.repo({'.github/workflows/w.yml': '', 'tools/a/test_x.py': ''})
        workflow = root / '.github/workflows/w.yml'
        for text in (
                'run: ' + direct + '\n',  # invalid bare root run
                'jobs:\n  fixture:\n    steps:\n      - name: inert\n        env:\n          run: ' + direct + '\n        run: echo no-tests\n',
                'jobs:\n  fixture:\n    steps:\n      - uses: actions/setup-python@v5\n        with:\n          run: ' + direct + '\n',
                'jobs:\n  fixture:\n    defaults:\n      run: ' + direct + '\n    steps:\n      - run: echo no-tests\n',
                'jobs:\n  fixture:\n    env:\n      steps:\n        - run: ' + direct + '\n    steps:\n      - run: echo no-tests\n'):
            with self.subTest(text=text):
                workflow.write_text(text, encoding='utf-8')
                problems = coverage.check(root)
                self.assertEqual(len(problems), 1)
                self.assertIn('tools/a/test_x.py is not run by CI', problems[0])
        for text in (
                'jobs:\n  fixture:\n    steps:\n      - run: ' + direct + '\n',
                'jobs:\n  fixture:\n    steps:\n      - name: real\n        env:\n          run: echo inert\n        run: |\n          ' + direct + '\n'):
            with self.subTest(text=text):
                workflow.write_text(text, encoding='utf-8')
                self.assert_complete_run(root)

    def test_literal_disabled_workflow_steps_and_jobs_are_not_evidence(self):
        direct = "python3 -m unittest discover -s tools/a -p 'test_*.py'"
        root = self.repo({
            'Makefile': 'check:\n\t' + direct + '\n',
            '.github/workflows/w.yml': '',
            'tools/a/test_x.py': '',
        })
        workflow = root / '.github/workflows/w.yml'
        for command in (direct, 'make check'):
            for condition in (
                'if: false # disabled',
                "'if': FALSE",
                '"if": "false"',
                "if: 'false'",
                'if: ${{ false }}',
                'if: "${{FALSE}}"',
            ):
                for text in (
                    'jobs:\n  fixture:\n    ' + condition + '\n    steps:\n      - run: ' + command + '\n',
                    'jobs:\n  fixture:\n    steps:\n      - run: ' + command + '\n    ' + condition + '\n',
                    'jobs:\n  fixture:\n    steps:\n      - ' + condition + '\n        run: ' + command + '\n',
                    'jobs:\n  fixture:\n    steps:\n      - run: |\n          ' + command + '\n        ' + condition + '\n',
                ):
                    with self.subTest(text=text):
                        workflow.write_text(text, encoding='utf-8')
                        problems = coverage.check(root)
                        self.assertEqual(len(problems), 1, problems)
                        self.assertIn('test_x.py is not run by CI', problems[0])
            for text in (
                'jobs:\n  fixture:\n    if: >-\n      ${{ false }}\n    steps:\n      - run: ' + command + '\n',
                'jobs:\n  fixture:\n    steps:\n      - if: |\n          false\n        run: ' + command + '\n',
            ):
                with self.subTest(text=text):
                    workflow.write_text(text, encoding='utf-8')
                    self.assertEqual(len(coverage.check(root)), 1)
            for text in (
                'jobs:\n  fixture:\n    if: true\n    steps:\n      - if: ${{ always() }}\n        run: ' + command + '\n',
                'jobs:\n  fixture:\n    env:\n      if: false\n    steps:\n      - run: ' + command + '\n        env:\n          if: false\n',
                'jobs:\n  fixture:\n    steps:\n      - if: false\n        run: echo unused\n      - run: ' + command + '\n',
                'jobs:\n  fixture:\n    if: false\n    steps:\n      - run: echo unused\n  enabled:\n    steps:\n      - run: ' + command + '\n',
                "jobs:\n  fixture:\n    steps:\n      - if: ${{ 'false' }}\n        run: " + command + '\n',
            ):
                with self.subTest(text=text):
                    workflow.write_text(text, encoding='utf-8')
                    self.assert_complete_run(root)

    def test_discover_line_covers_its_folder(self):
        root = self.repo({'Makefile': "check:\n\tpython3 -m unittest discover -s tools/a -p 'test_*.py'\n", '.github/workflows/w.yml': 'run: make check\n', 'tools/a/test_x.py': ''})
        self.assert_complete_run(root)

    def test_relative_dot_prefixed_discovery_directory_counts(self):
        root = self.repo({
            'Makefile': "check:\n\tpython3 -m unittest discover -s './tools/a/' -p 'test_*.py'\n",
            '.github/workflows/w.yml': 'run: make check\n', 'tools/a/test_x.py': '',
        })
        self.assert_complete_run(root)
        self.write_workflow(root / '.github/workflows/w.yml', "run: python3 -m unittest discover -s ./tools/a -p 'test_*.py'\n")
        self.assert_complete_run(root)

    def test_list_form_inside_python_c_counts(self):
        make = 'check:\n\tpython3 -c \'import subprocess, sys; subprocess.run([sys.executable, "-m", "unittest", "discover", "-s", "tools/a", "-p", "test_*.py"])\'\n'
        root = self.repo({'Makefile': make, '.github/workflows/w.yml': 'run: make check\n', 'tools/a/test_x.py': ''})
        self.assert_complete_run(root)

    def test_discovery_needs_an_active_workflow_path_and_literal_pattern(self):
        run = "run: python3 -m unittest discover -s tools/a -p "
        for path, pattern, runs in (
            ('nested/ci.yml', "'test_*.py'", False),
            ('ci.yaml', "'test_*.py'", True),
            ('ci.yml', 'test_*.py', False),
            ('ci.yml', '"test_*.py"', True),
            ('ci.yml', r'test_\*.py', True),
        ):
            with self.subTest(path=path, pattern=pattern):
                root = self.repo({'.github/workflows/' + path: run + pattern + '\n', 'tools/a/test_x.py': ''})
                self.assertTrue(coverage.check(root))
                if runs:
                    self.assert_complete_run(root)

    def test_workflow_lines_count(self):
        root = self.repo({'.github/workflows/w.yml': "run: python3 -m unittest discover -s tools/a -p 'test_x*.py'\n", 'tools/a/test_x.py': ''})
        self.assert_complete_run(root)

    def test_only_executed_wrappers_and_discoverable_names_count(self):
        root = self.repo({
            'Makefile': "check:\n\tpython3 -m unittest discover -s tools/a -p 'test_*.py'\n",
            '.github/workflows/w.yml': 'run: make check\n',
            'tools/a/test_x.py': '', 'tools/a/test_not-importable.py': '',
        })
        self.assertEqual(len(coverage.check(root, ['tools/a/test_x.py'])), 1)
        for command in ('python3 -c pass tools/ci/unless-source-failed.py -- make check',
                        'python3 -V tools/ci/unless-source-failed.py -- make check'):
            (root / '.github/workflows/w.yml').write_text('jobs:\n  ci:\n    steps:\n      - run: ' + command + '\n')
            self.assertEqual(len(coverage.check(root)), 2)

    def test_printed_discovery_is_not_a_command(self):
        root = self.repo({
            'Makefile': "check:\n\techo python3 -m unittest discover -s tools/a -p 'test_*.py'\n",
            '.github/workflows/w.yml': "run: make check\n",
            'tools/a/test_x.py': '',
        })
        self.assertEqual(len(coverage.check(root)), 1)
        for command in (
            "echo 'python3 -m unittest discover -s tools/a -p test_*.py'",
            "echo '&&' python3 -m unittest discover -s tools/a -p 'test_*.py'",
            r"echo \; python3 -m unittest discover -s tools/a -p 'test_*.py'",
            "echo ignored # ; python3 -m unittest discover -s tools/a -p 'test_*.py'",
            "python3 -c 'print([\"discover\", \"-s\", \"tools/a\", \"-p\", \"test_*.py\"])'",
        ):
            with self.subTest(command=command):
                self.write_workflow(root / '.github/workflows/w.yml', 'run: ' + command + '\n')
                self.assertEqual(len(coverage.check(root)), 1)

    def test_executable_discovery_after_shell_setup_and_list_assignment(self):
        make = "check:\n\tumask 022 && python3 -B -m unittest discover -s 'tools/a' -p 'test_one.py'\n"
        make += "\tumask 022 && python3 -c 'import subprocess, sys; code = subprocess.run([sys.executable, \"-m\", \"unittest\", \"discover\", \"-s\", \"tools/a\", \"-p\", \"test_two.py\"]).returncode; sys.exit(code)'\n"
        root = self.repo({'Makefile': make, '.github/workflows/w.yml': 'run: make check\n',
                          'tools/a/test_one.py': '', 'tools/a/test_two.py': ''})
        self.assert_complete_run(root)

    def test_unreachable_short_circuit_commands_do_not_count(self):
        direct = "python3 -m unittest discover -s tools/a -p 'test_*.py'"
        root = self.repo({
            'Makefile': "check:\n\t" + direct + "\n",
            '.github/workflows/w.yml': 'run: true || ' + direct + '\n',
            'tools/a/test_x.py': '',
        })
        workflow = root / '.github/workflows/w.yml'
        for command in (direct, 'make check'):
            for branch in (
                'true || ' + command,
                'false && ' + command + ' || true',
                'true ||\n  ' + command,
                'true || # comment\n  ' + command,
                'echo ignored | ' + command,
                command + ' & true',
            ):
                with self.subTest(branch=branch):
                    self.write_workflow(workflow, 'run: |\n  ' + branch + '\n')
                    problems = coverage.check(root)
                    self.assertEqual(len(problems), 1, problems)
                    self.assertIn('test_x.py is not run by CI', problems[0])
            for sequential in (
                "echo '||' && " + command,
                'true || false; ' + command,
                'true || false\n  ' + command,
                'umask 022 &&\n  ' + command,
            ):
                with self.subTest(command=sequential):
                    self.write_workflow(workflow, 'run: |\n  ' + sequential + '\n')
                    self.assert_complete_run(root)

        self.write_workflow(workflow, 'run: make check\n')
        for recipe in ('true || ' + direct, 'true || $(MAKE) local'):
            with self.subTest(recipe=recipe):
                (root / 'Makefile').write_text(
                    'check:\n\t' + recipe + '\nlocal:\n\t' + direct + '\n')
                problems = coverage.check(root)
                self.assertEqual(len(problems), 1, problems)
                self.assertIn('test_x.py is not run by CI', problems[0])

    def test_unsupported_shell_control_does_not_prove_execution(self):
        direct = "python3 -m unittest discover -s tools/a -p 'test_*.py'"
        root = self.repo({
            'Makefile': "check:\n\t" + direct + "\n",
            '.github/workflows/w.yml': '',
            'tools/a/test_x.py': '',
        })
        workflow = root / '.github/workflows/w.yml'
        for command in (direct, 'make check'):
            for script in (
                'false && ' + command + '; true',
                'false && ' + command + '\ntrue',
                'if false; then ' + command + '; fi',
                'if false; then\n' + command + '\nfi',
                'cat <<\'EOF\'\n' + command + '\nEOF',
                'never() {\n' + command + '\n}',
                'for item in; do\n' + command + '\ndone',
                'exit 0; ' + command,
            ):
                with self.subTest(script=script):
                    self.write_workflow(workflow, 'run: |\n' + '\n'.join('  ' + line for line in script.splitlines()) + '\n')
                    problems = coverage.check(root)
                    self.assertEqual(len(problems), 1, problems)
                    self.assertIn('test_x.py is not run by CI', problems[0])
        for script in (
            'umask 022 && ' + direct,
            'make check && ' + direct,
            'true && ' + direct,
            'echo "if; then; fi" && ' + direct,
        ):
            with self.subTest(script=script):
                self.write_workflow(workflow, 'run: ' + script + '\n')
                self.assert_complete_run(root)

        self.write_workflow(workflow, 'run: make check\n')
        for var in ('$(MAKE)', '$' + '{MAKE}'):
            with self.subTest(var=var):
                (root / 'Makefile').write_text(
                    'check:\n\t' + var + ' local\nlocal:\n\t' + direct + '\n')
                self.assert_complete_run(root)

    def test_commented_discovery_does_not_count(self):
        root = self.repo({
            'Makefile': "# python3 -m unittest discover -s tools/a -p 'test_*.py'\n",
            '.github/workflows/w.yml': "# run: python3 -m unittest discover -s tools/a -p 'test_*.py'\n",
            'tools/a/test_x.py': '',
        })
        self.assertEqual(len(coverage.check(root)), 1)

    def test_unrun_file_fails(self):
        root = self.repo({'Makefile': "check:\n\tpython3 -m unittest discover -s tools/a -p 'test_one.py'\n", '.github/workflows/w.yml': 'run: make check\n', 'tools/a/test_one.py': '', 'tools/a/test_two.py': '', 'tools/b/test_three.py': ''})
        problems = coverage.check(root, ['tools/a/test_one.py'])
        self.assertEqual(len(problems), 2)
        self.assertIn('tools/a/test_two.py is not run by CI', problems[0])
        self.assertIn('tools/b/test_three.py is not run by CI', problems[1])

    def test_nested_file_is_not_covered_by_parent_folder(self):
        root = self.repo({'Makefile': "check:\n\tpython3 -m unittest discover -s tools -p 'test_*.py'\n", '.github/workflows/w.yml': 'run: make check\n', 'tools/a/test_x.py': '', 'tools/test_direct.py': ''})
        problems = coverage.check(root, ['tools/test_direct.py'])
        self.assertEqual(len(problems), 1, problems)
        self.assertIn('tools/a/test_x.py is not run by CI', problems[0])
        self.write_workflow(root / '.github/workflows/w.yml', "run: make check && python3 -m unittest discover -s tools/a -p 'test_*.py'\n")
        self.assert_complete_run(root)

    def test_skip_list_needs_a_reason_and_must_stay_current(self):
        root = self.repo({
            'Makefile': "check:\n\tpython3 -m unittest discover -s tools/a -p 'test_*.py'\n",
            '.github/workflows/w.yml': 'run: make check\n',
            'tools/a/test_run.py': '', 'tools/b/test_skipped.py': '', 'tools/b/test_bare.py': '',
            coverage.SKIPS: '# comment\ntools/b/test_skipped.py Needs hardware.\ntools/b/test_bare.py\ntools/a/test_run.py Was flaky.\ntools/gone/test_old.py Removed.\n',
        })
        problems = coverage.check(root, ['tools/a/test_run.py'])
        self.assertEqual(len(problems), 3, problems)
        self.assertIn('test_bare.py needs a reason', problems[0])
        self.assertIn('tools/a/test_run.py is run by CI but still listed', problems[1])
        self.assertIn('tools/gone/test_old.py, which is not a tracked test file', problems[2])

    def test_make_credits_only_recipes_known_to_run(self):
        recipe = "tests:\n\tpython3 -m unittest discover -s tools/a -p 'test_*.py'\n"
        files = {'.github/workflows/w.yml': 'run: make tests\n', 'tools/a/test_x.py': ''}
        for variable in ('SHELL := /bin/true', '.SHELLFLAGS := -n -c', 'MAKEFLAGS += -n'):
            with self.subTest(variable=variable):
                self.assertTrue(coverage.check(self.repo({**files, 'Makefile': variable + '\n' + recipe})))
        for existing in ('tests', 'tests/file'):
            with self.subTest(existing=existing):
                fixture = {**files, existing: '', 'Makefile': recipe}
                self.assertTrue(coverage.check(self.repo(fixture)))
                fixture['Makefile'] += '.PHONY: tests\n'
                self.assert_complete_run(self.repo(fixture))

    def test_shell_state_can_disable_an_entire_run_block(self):
        discover = "python3 -m unittest discover -s tools/a -p 'test_*.py'"
        for setup in ('set -n', "trap 'exit 0' DEBUG"):
            for command in (discover, 'make tests'):
                with self.subTest(setup=setup, command=command):
                    root = self.repo({'.github/workflows/w.yml': f'run: |\n  {setup}\n  {command}\n',
                                      'tools/a/test_x.py': '', 'Makefile': 'tests:\n\t' + discover + '\n'})
                    self.assertTrue(coverage.check(root))

    def test_local_only_make_targets_do_not_claim_ci_coverage(self):
        root = self.repo({
            'Makefile': "ci: prereq # local\n\t$(CHECK_MACHINE_LOCK) $(MAKE) recursive\n"
                        "prereq: | ordered\n\tpython3 -m unittest discover -s tools/a -p 'test_a.py'\n"
                        "ordered: ; python3 -m unittest discover -s tools/a -p 'test_b.py'\n"
                        "recursive:\n\t$(MAKE) leaf\n"
                        "leaf:\n\tpython3 -m unittest discover -s tools/a -p 'test_c.py'\n"
                        "local:\n\tpython3 -m unittest discover -s tools/a -p 'test_local.py'\n",
            '.github/workflows/w.yml': "steps:\n  - name: make local\n    run: |\n      echo 'make local'\n      # make local\n      python3 -I tools/ci/unless-source-failed.py -- make ci\n    env:\n      INERT: make local\n",
            **{f'tools/a/{name}': '' for name in ('test_a.py', 'test_b.py', 'test_c.py', 'test_local.py')},
        })
        problems = coverage.check(root, ['tools/a/test_a.py', 'tools/a/test_b.py', 'tools/a/test_c.py'])
        self.assertEqual(len(problems), 1, problems)
        self.assertIn('test_local.py is not run by CI', problems[0])
        self.write_workflow(root / '.github/workflows/w.yml', 'run: make ci local\n')
        self.assert_complete_run(root)

    def test_quoted_and_escaped_shell_separators_do_not_reach_make_goals(self):
        root = self.repo({
            'Makefile': "ci:\n\techo '&&' $(MAKE) local\n\tpython3 -m unittest discover -s tools/a -p 'test_ci.py'\n"
                        "local:\n\tpython3 -m unittest discover -s tools/a -p 'test_local.py'\n",
            '.github/workflows/w.yml': 'run: make ci\n',
            'tools/a/test_ci.py': '', 'tools/a/test_local.py': '',
        })
        for command in ("echo '&&' make local", r"echo \; make local", "echo ignored # ; make local"):
            with self.subTest(command=command):
                self.write_workflow(root / '.github/workflows/w.yml', 'run: make ci && ' + command + '\n')
                problems = coverage.check(root, ['tools/a/test_ci.py'])
                self.assertEqual(len(problems), 1, problems)
                self.assertIn('test_local.py is not run by CI', problems[0])
        self.write_workflow(root / '.github/workflows/w.yml', 'run: make ci && make local\n')
        self.assert_complete_run(root)

    def test_uninvoked_makefile_and_non_command_workflow_fields_do_not_count(self):
        root = self.repo({
            'Makefile': "local:\n\tpython3 -m unittest discover -s tools/a -p 'test_*.py'\n",
            '.github/workflows/w.yml': "steps:\n  - run: |\n      echo 'no tests'\n    env:\n      EXAMPLE: python3 -m unittest discover -s tools/a -p 'test_*.py'\n  - name: make local\n    run: echo 'make local'\n",
            'tools/a/test_x.py': '',
        })
        self.assertEqual(len(coverage.check(root)), 1)

    def test_conditional_make_assignment_does_not_replace_a_defined_variable(self):
        recipe = "\tpython3 -m unittest discover -s tools/a -p 'test_*.py'\n"
        tail = "ci: $(CHECKS)\ninert:\n\ttrue\ntests:\n" + recipe
        root = self.repo({
            'Makefile': tail,
            '.github/workflows/w.yml': 'run: make ci\n',
            'tools/a/test_x.py': '',
        })
        for definition in ("CHECKS = inert\nCHECKS ?= tests\n",
                           "CHECKS := inert\nCHECKS ?= tests\n",
                           "CHECKS =\nCHECKS ?= tests\n",
                           "CHECKS = unsupported/path\nCHECKS ?= tests\n"):
            with self.subTest(definition=definition):
                (root / 'Makefile').write_text(definition + tail)
                self.assertEqual(len(coverage.check(root)), 1)
        for definition in ("CHECKS ?= tests\n",
                           "CHECKS ?= inert\nCHECKS = tests\n",
                           "CHECKS = tests\nCHECKS ?= inert\n"):
            with self.subTest(definition=definition):
                (root / 'Makefile').write_text(definition + tail)
                self.assert_complete_run(root)

    def test_directory_change_does_not_credit_root_relative_commands(self):
        direct = "python3 -m unittest discover -s tools/a -p 'test_*.py'"
        root = self.repo({
            'Makefile': 'ci:\n\t' + direct + '\n',
            '.github/workflows/w.yml': '',
            'tools/a/test_x.py': '',
            'tools/other/tools/a/test_x.py': '',
        })
        workflow = root / '.github/workflows/w.yml'
        for invocation in (direct, 'make ci'):
            for prefix in ('cd tools/other\n', 'cd tools/other; ', 'cd tools/other && ',
                           'P=1 cd tools/other; ', 'builtin cd tools/other; ',
                           'command cd tools/other; ', 'pushd tools/other; ', 'popd; '):
                with self.subTest(invocation=invocation, prefix=prefix):
                    script = prefix + invocation
                    self.write_workflow(workflow, 'run: |\n' + '\n'.join('  ' + line for line in script.splitlines()) + '\n')
                    problems = coverage.check(root)
                    self.assertEqual(len(problems), 2, problems)
        # Each workflow step and ordinary Make recipe line has an independent
        # shell; neither a separate cd nor a printed example changes its cwd.
        self.write_workflow(workflow, 'steps:\n  - run: cd tools/other\n  - run: ' + direct + '\n')
        self.assertEqual(len(coverage.check(root, ['tools/a/test_x.py'])), 1)
        self.write_workflow(workflow, 'run: echo "cd tools/other" && ' + direct + '\n')
        self.assertEqual(len(coverage.check(root, ['tools/a/test_x.py'])), 1)
        self.write_workflow(workflow, 'run: make ci\n')
        (root / 'Makefile').write_text('ci:\n\tcd tools/other\n\t' + direct + '\n')
        self.assertEqual(len(coverage.check(root, ['tools/a/test_x.py'])), 1)

    def test_workflow_working_directory_metadata_does_not_credit_root(self):
        direct = "python3 -m unittest discover -s tools/a -p 'test_*.py'"
        root = self.repo({
            'Makefile': 'ci:\n\t' + direct + '\n',
            '.github/workflows/w.yml': '',
            'tools/a/test_x.py': '',
            'webapp/tools/a/test_x.py': '',
        })
        workflow = root / '.github/workflows/w.yml'
        nested = "python3 -m unittest discover -s webapp/tools/a -p 'test_*.py'"
        for command in (direct, 'make ci'):
            for step in (
                '  - working-directory: webapp\n    run: ' + command,
                '  - run: ' + command + '\n    working-directory: webapp',
                '  - name: Nested\n    working-directory: "webapp"\n    run: |\n      ' + command,
                '  - run: |\n      ' + command + "\n    working-directory: 'webapp'",
                '  - run: ' + command + '\n    working-directory: ${{ matrix.cwd }}',
            ):
                with self.subTest(step=step):
                    self.write_workflow(workflow, 'steps:\n' + step + '\n  - run: ' + nested + '\n')
                    problems = coverage.check(root, ['webapp/tools/a/test_x.py'])
                    self.assertEqual(len(problems), 1, problems)
                    self.assertIn('tools/a/test_x.py is not run by CI', problems[0])
            for default in (
                'defaults:\n  run:\n    working-directory: webapp\nsteps:\n  - run: ' + command,
                'jobs:\n  work:\n    defaults:\n      run:\n        working-directory: webapp\n    steps:\n      - run: ' + command,
                'defaults: {run: {working-directory: webapp}}\nsteps:\n  - run: ' + command,
            ):
                with self.subTest(default=default):
                    self.write_workflow(workflow, default + '\n')
                    self.assertEqual(len(coverage.check(root)), 2)
            self.write_workflow(workflow, 'steps:\n  - run: ' + command + '\n    working-directory: "."\n  - run: ' + nested + '\n')
            self.assert_complete_run(root)

    def test_make_invocation_overrides_do_not_credit_default_prerequisites(self):
        recipe = "\tpython3 -m unittest discover -s tools/a -p 'test_*.py'\n"
        make = "CHECKS = tests\nci: $(CHECKS)\ninert:\n\ttrue\ntests:\n" + recipe
        root = self.repo({'Makefile': make, '.github/workflows/w.yml': '', 'tools/a/test_x.py': ''})
        workflow = root / '.github/workflows/w.yml'
        for invocation in ('make ci CHECKS=inert', 'make CHECKS=inert ci',
                           'python3 -I tools/ci/unless-source-failed.py -- make ci CHECKS=inert',
                           'CHECKS=inert make ci', 'env CHECKS=inert make ci'):
            with self.subTest(invocation=invocation):
                self.write_workflow(workflow, 'run: ' + invocation + '\n')
                self.assertEqual(len(coverage.check(root)), 1)
        self.write_workflow(workflow, 'run: make ci\n')
        self.assert_complete_run(root)
        (root / 'Makefile').write_text('ci:\n\t$(MAKE) inner CHECKS=inert\n' + make.replace('ci: $(CHECKS)', 'inner: $(CHECKS)'))
        self.assertEqual(len(coverage.check(root)), 1)

    def test_python_wrapper_rejects_early_exit_and_unsupported_paths(self):
        call = 'subprocess.run([sys.executable, "-m", "unittest", "discover", "-s", "tools/a", "-p", "test_*.py"])'
        imports = 'import subprocess, sys; '
        root = self.repo({'Makefile': '', '.github/workflows/w.yml': '', 'tools/a/test_x.py': ''})
        workflow = root / '.github/workflows/w.yml'
        for source in (
            imports + 'sys.exit(0); ' + call,
            imports + 'raise SystemExit(0); ' + call,
            imports + 'exec("sys.exit(0)"); ' + call,
            imports + 'subprocess = None; ' + call,
            imports + 'sys.executable = "/bin/true"; ' + call,
            imports + call[:-1] + ', cwd="webapp")',
            call,
        ):
            with self.subTest(source=source):
                self.write_workflow(workflow, "run: python3 -c '" + source + "'\n")
                self.assertEqual(len(coverage.check(root)), 1)
        for source in (
            imports + call,
            imports + 'code = ' + call + '.returncode; sys.exit(code)',
            'import os, subprocess, sys, tempfile; d = tempfile.TemporaryDirectory(); '
            'link = os.path.join(d.name, "tmp"); os.symlink(d.name, link); code = ' +
            call[:-1] + ', env={**os.environ, "TMPDIR": link}).returncode; d.cleanup(); sys.exit(code)',
        ):
            with self.subTest(source=source):
                self.write_workflow(workflow, "run: python3 -c '" + source + "'\n")
                self.assert_complete_run(root)

    def test_make_simple_assignment_captures_current_value(self):
        recipe = "\tpython3 -m unittest discover -s tools/a -p 'test_*.py'\n"
        tail = "ci: $(CHECKS)\ninert: ; true\ntests:\n" + recipe
        root = self.repo({
            'Makefile': tail,
            '.github/workflows/w.yml': 'jobs:\n  fixture:\n    steps:\n      - run: make ci\n',
            'tools/a/test_x.py': '',
        })
        makefile = root / 'Makefile'
        for definition in (
            "NEXT = inert\nCHECKS := $(NEXT)\nNEXT = tests\n",
            "NEXT = inert\nCHECKS ::= $(NEXT)\nNEXT = tests\n",
            "CHECKS := $(LATER)\nLATER = tests\n",
            "CHECKS := $(CHECKS)\nCHECKS ?= tests\n",
        ):
            with self.subTest(definition=definition):
                makefile.write_text(definition + tail)
                self.assertEqual(len(coverage.check(root)), 1)
        for definition in (
            "NEXT = inert\nCHECKS = $(NEXT)\nNEXT = tests\n",
            "NEXT = tests\nCHECKS := $(NEXT)\nNEXT = inert\n",
            "NEXT = tests\nINDIRECT = $(NEXT)\nCHECKS := $(INDIRECT)\nNEXT = inert\n",
            "CHECKS = tests\nCHECKS := $(CHECKS)\n",
        ):
            with self.subTest(definition=definition):
                makefile.write_text(definition + tail)
                self.assert_complete_run(root)

    def test_make_conditional_rules_follow_actual_invocation(self):
        recipe = "\tpython3 -m unittest discover -s tools/a -p 'test_*.py'\n"
        root = self.repo({
            'Makefile': '',
            '.github/workflows/w.yml': '',
            'tools/a/test_x.py': '',
        })
        makefile, workflow = root / 'Makefile', root / '.github/workflows/w.yml'

        def run(command):
            workflow.write_text('jobs:\n  fixture:\n    steps:\n      - run: ' + command + '\n')

        run('make ci')
        for branch in (
            'ifeq (1,0)\nci: tests\ntests:\n' + recipe + 'endif\n',
            'ifneq (1,1)\nci: tests\ntests:\n' + recipe + 'endif\n',
            'ifdef UNKNOWN\nci: tests\ntests:\n' + recipe + 'endif\n',
            'ifeq (0,0)\nifeq (1,0)\nci: tests\ntests:\n' + recipe + 'endif\nendif\n',
        ):
            with self.subTest(branch=branch):
                makefile.write_text('ci: ; true\n' + branch)
                self.assertEqual(len(coverage.check(root)), 1)
        for branch in (
            'ifeq (1,1)\nci: tests\ntests:\n' + recipe + 'endif\n',
            'ifeq (1,0)\nci: ; true\nelse\nci: tests\ntests:\n' + recipe + 'endif\n',
        ):
            with self.subTest(branch=branch):
                makefile.write_text(branch)
                self.assert_complete_run(root)

        makefile.write_text('ci: ; true\ngate: ; true\n'
                            'ifneq ($(filter gate,$(MAKECMDGOALS)),)\n'
                            'ci: tests\ntests:\n' + recipe + 'endif\n')
        run('make gate; make ci')
        self.assertEqual(len(coverage.check(root)), 1)
        run('make gate ci')
        self.assert_complete_run(root)

        # A recursive invocation has its own MAKECMDGOALS, not the parent's.
        makefile.write_text('ifneq ($(filter parent,$(MAKECMDGOALS)),)\n'
                            'parent:\n\t$(MAKE) leaf\nelse\nleaf: tests\ntests:\n'
                            + recipe + 'endif\n')
        run('make parent')
        self.assert_complete_run(root)

    def test_unsupported_make_rules_cannot_credit_partial_prerequisites(self):
        recipe = "\tpython3 -m unittest discover -s tools/a -p 'test_*.py'\n"
        root = self.repo({
            'Makefile': '',
            '.github/workflows/w.yml': 'jobs:\n  fixture:\n    steps:\n      - run: make ci\n',
            'tools/a/test_x.py': '',
        })
        makefile = root / 'Makefile'
        for rule in (
            'ci: tests $(UNRESOLVED)\n',
            'ci: tests | $(UNRESOLVED)\n',
            'ci: CHECKS=inert\nci: tests\n',
            'ci:: tests\n',
        ):
            with self.subTest(rule=rule):
                makefile.write_text(rule + 'tests:\n' + recipe)
                self.assertEqual(len(coverage.check(root)), 1)
        # A later ordinary recipe replaces an earlier one for the same goal.
        makefile.write_text('ci:\n' + recipe + 'ci: ; true\n')
        self.assertEqual(len(coverage.check(root)), 1)

    def test_later_empty_recipe_overrides_discovery_but_bare_rule_keeps_it(self):
        discovery = "tests:\n\tpython3 -m unittest discover -s tools/a -p 'test_*.py'\n"
        root = self.repo({
            'Makefile': discovery,
            '.github/workflows/w.yml': 'run: make tests\n',
            'tools/a/test_x.py': '',
        })
        for rule in ('tests: ;', 'tests: ; # empty', 'tests:\n\t# no tests', 'tests:\n\t'):
            with self.subTest(rule=rule):
                (root / 'Makefile').write_text(discovery + rule + '\n')
                self.assertEqual(len(coverage.check(root)), 1)
        for rule in ('tests:', 'tests: # no recipe', 'tests: extra\nextra: ;', 'tests:\n  # no recipe'):
            with self.subTest(rule=rule):
                (root / 'Makefile').write_text(discovery + rule + '\n')
                self.assert_complete_run(root)

    def test_workflow_shell_must_execute_the_script(self):
        direct = "python3 -m unittest discover -s tools/a -p 'test_*.py'"
        root = self.repo({
            'Makefile': 'tests:\n\t' + direct + '\n',
            '.github/workflows/w.yml': '',
            'tools/a/test_x.py': '',
        })
        workflow = root / '.github/workflows/w.yml'
        for command in (direct, 'make tests'):
            for text in (
                'steps:\n  - shell: bash -n {0}\n    run: ' + command,
                'steps:\n  - run: |\n      ' + command + '\n    shell: "bash -n {0}"',
                "defaults:\n  run:\n    shell: 'bash -n {0}'\nsteps:\n  - run: " + command,
                'jobs:\n  job:\n    steps:\n      - run: ' + command + '\n    defaults:\n      run:\n        shell: bash -n {0}',
                'defaults: {run: {shell: "bash -n {0}"}}\nsteps:\n  - run: ' + command,
            ):
                with self.subTest(text=text):
                    self.write_workflow(workflow, text + '\n')
                    self.assertEqual(len(coverage.check(root)), 1)
            for text in (
                'steps:\n  - shell: bash -n {0}\n    run: echo ignored\n  - run: ' + command,
                'steps:\n  - shell: bash --noprofile --norc -eo pipefail {0}\n    run: ' + command,
                'defaults:\n  run:\n    shell: bash -n {0}\nsteps:\n  - shell: sh\n    run: ' + command,
                'defaults:\n  run:\n    shell: bash -n {0}\njobs:\n  job:\n    defaults:\n      run:\n        shell: bash\n    steps:\n      - run: ' + command,
            ):
                with self.subTest(text=text):
                    self.write_workflow(workflow, text + '\n')
                    self.assert_complete_run(root)

    def test_empty_module_and_early_success_are_not_evidence(self):
        root = self.repo({'tools/a/test_empty.py': '# no tests', 'tools/a/test_good.py': ''})
        executed = coverage.run_suites(root, ['a'])
        self.assertEqual(executed, {'tools/a/test_good.py'})
        self.assertIn('test_empty.py is not run', coverage.check(root, executed)[0])
        (root / 'tools/a/test_empty.py').write_text('import os; os._exit(0)')
        with self.assertRaises(FileNotFoundError):
            coverage.run_suites(root, ['a'])

    def test_only_complete_success_sets_the_required_step_output(self):
        root = self.repo({f'tools/{suite}/test_fixture.py': '' for suite in coverage.SUITES})
        result = root / 'output'
        def invoke():
            return subprocess.run([sys.executable, str(HERE / 'test-coverage.py'), '--root', str(root)],
                                  env={**os.environ, 'GITHUB_OUTPUT': str(result)}, capture_output=True, timeout=20)
        ok = invoke()
        self.assertEqual(ok.returncode, 0, ok.stderr)
        self.assertEqual(result.read_text(), 'python_tests=passed\n')
        result.unlink()
        module = root / 'tools/ci/test_fixture.py'
        for body in ('# empty', 'raise RuntimeError()', 'import os; os._exit(0)',
                     'import unittest\nclass Broken(unittest.TestCase):\n    def test_error(self): self.fail()'):
            with self.subTest(body=body):
                module.write_text(body)
                self.assertNotEqual(invoke().returncode, 0)
                self.assertFalse(result.exists())

    def test_this_repository_requires_a_completed_run(self):
        root = HERE.parents[1]
        workflow = (root / '.github/workflows/ci.yml').read_text()
        self.assertIn('      - id: selection\n        run: make workflow-check ci-selection-check ', workflow)
        self.assertIn('PYTHON_TESTS: ${{ steps.selection.outputs.python_tests }}\n'
                      '        run: test "$PYTHON_TESTS" = passed', workflow)
        self.assertIn('ci-selection-check:\n\tpython3 tools/ci/test-coverage.py\n', (root / 'Makefile').read_text())
        self.assertTrue(coverage.check(root))


if __name__ == '__main__':
    unittest.main()
