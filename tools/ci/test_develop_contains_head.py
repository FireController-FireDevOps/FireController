import importlib.util
import unittest
from pathlib import Path
from unittest.mock import patch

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


class SharedHeadStatusTest(unittest.TestCase):
    HEAD = "a" * 40
    DEVELOP = "c" * 40
    REPO = "fixture/repo"

    def setUp(self):
        self.develop = {"number": 1, "state": "open", "head": {"sha": self.HEAD}, "base": {"ref": "develop"}}
        self.main = {"number": 2, "state": "open", "head": {"sha": self.HEAD}, "base": {"ref": "main"}}
        self.contains = {"status": "ahead", "behind_by": 0,
                         "base_commit": {"sha": self.HEAD}, "merge_base_commit": {"sha": self.HEAD}}
        self.lacks = {"status": "diverged", "behind_by": 1, "base_commit": {"sha": self.HEAD},
                      "merge_base_commit": {"sha": "b" * 40}}

    def evaluate(self, pages, compare, selected=None, confirmed=None, final_develop=None):
        inventory_calls = 0
        pin_calls = 0
        def provider(*args):
            nonlocal inventory_calls, pin_calls
            if args[0] == "--paginate":
                inventory_calls += 1
                return pages if inventory_calls == 1 or confirmed is None else confirmed
            if args[0].endswith("/git/ref/heads/develop"):
                pin_calls += 1
                pin = self.DEVELOP if pin_calls == 1 or final_develop is None else final_develop
                return {"ref": "refs/heads/develop", "object": {"type": "commit", "sha": pin}}
            if args[0].endswith("/pulls/1"):
                return self.develop
            if args[0].endswith("/pulls/2"):
                return self.main
            self.assertEqual(args, (f"repos/{self.REPO}/compare/{self.HEAD}...{self.DEVELOP}?per_page=1",))
            if isinstance(compare, Exception):
                raise compare
            return compare

        argv = ["--repository", self.REPO]
        if selected is not None:
            argv += ["--pull", str(selected)]
        with patch.object(check, "gh", side_effect=provider) as read, patch.object(check, "post") as post:
            code = check.main(argv)
            post.assert_called_once()
            self.assertEqual(post.call_args.args[:2], (self.REPO, self.HEAD))
            return code, post.call_args.args[2], read.call_count

    def test_mixed_requirements_post_once_independent_of_order_or_selection(self):
        for pages in ([[self.main, self.develop]], [[self.develop], [self.main]]):
            for selected in (None, 1, 2):
                self.assertEqual(self.evaluate(pages, self.lacks, selected)[:2], (0, "failure"))
                self.assertEqual(self.evaluate(pages, self.contains, selected)[:2], (0, "success"))

    def test_only_develop_requires_no_compare(self):
        self.assertEqual(self.evaluate([[self.develop]], None), (0, "success", 2))
        self.assertEqual(self.evaluate([[self.develop]], None, 1), (0, "success", 3))

    def test_unbound_or_unavailable_comparison_never_posts_success(self):
        for compare in ({}, OSError("unavailable"), dict(self.contains, behind_by=False),
                        dict(self.contains, base_commit={"sha": "b" * 40}),
                        dict(self.contains, merge_base_commit={"sha": "b" * 40})):
            self.assertEqual(self.evaluate([[self.develop, self.main]], compare)[:2], (0, "failure"))

    def test_live_pull_requirements_and_develop_pin_are_rechecked_before_success(self):
        self.assertEqual(self.evaluate([[self.develop]], None, confirmed=[[self.develop, self.main]])[:2],
                         (0, "failure"))
        self.assertEqual(self.evaluate([[self.develop, self.main]], self.contains,
                                       confirmed=[[self.develop]])[:2], (0, "failure"))
        self.assertEqual(self.evaluate([[self.develop, self.main]], self.contains,
                                       final_develop="d" * 40)[:2], (0, "failure"))

    def test_incomplete_or_ambiguous_selected_inventory_posts_failure(self):
        for pages in ([], [[self.main]], [[self.develop, self.develop]]):
            self.assertEqual(self.evaluate(pages, self.contains, 1)[:2], (1, "failure"))


if __name__ == '__main__':
    unittest.main()
