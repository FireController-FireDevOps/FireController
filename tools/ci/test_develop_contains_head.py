import importlib.util
import unittest
from pathlib import Path

HERE = Path(__file__).resolve().parent
spec = importlib.util.spec_from_file_location('develop_contains_head', HERE / 'develop-contains-head.py')
check = importlib.util.module_from_spec(spec)
spec.loader.exec_module(check)


class DecideTest(unittest.TestCase):
    def test_pr_into_develop_passes_without_compare(self):
        self.assertEqual(check.decide('develop', None)[0], 'success')

    def test_contained_head_passes_even_when_behind_develop(self):
        self.assertEqual(check.decide('main', {'status': 'ahead', 'behind_by': 0, 'ahead_by': 40})[0], 'success')
        self.assertEqual(check.decide('dot/stack', {'status': 'identical', 'behind_by': 0})[0], 'success')

    def test_head_with_commits_develop_lacks_fails(self):
        state, description = check.decide('main', {'status': 'diverged', 'behind_by': 3, 'ahead_by': 9})
        self.assertEqual(state, 'failure')
        self.assertIn('3 commit(s)', description)
        self.assertEqual(check.decide('main', {'status': 'behind', 'behind_by': 1})[0], 'failure')

    def test_unreadable_compare_fails(self):
        self.assertEqual(check.decide('main', {})[0], 'failure')

    def test_workflow_runs_this_checker(self):
        workflow = (HERE.parents[1] / '.github/workflows/develop-contains-head.yml').read_text()
        self.assertIn('ref: develop', workflow)
        self.assertIn('tools/ci/develop-contains-head.py', workflow)
        self.assertIn('statuses: write', workflow)


if __name__ == '__main__':
    unittest.main()
