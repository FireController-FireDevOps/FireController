import importlib.util
import unittest
from pathlib import Path
from unittest.mock import patch

HERE = Path(__file__).resolve().parent
spec = importlib.util.spec_from_file_location('develop_contains_head', HERE / 'develop-contains-head.py')
check = importlib.util.module_from_spec(spec)
spec.loader.exec_module(check)
check.RETRY_SECONDS = 0


class DecideTest(unittest.TestCase):
    def test_skip_only_unchanged_latest_status(self):
        head = 'a' * 40
        current = dict(context=check.CONTEXT, state='success', description='PR into develop')
        for status, writes in [(current, 0), (dict(current, state='failure'), 1),
                               (dict(current, description='older'), 1), (dict(current, context='other'), 1)]:
            pages = [{'statuses': []}, {'statuses': [status]}]
            with self.subTest(status=status), patch.object(check, 'gh', return_value=pages) as api:
                check.post('owner/repo', head, 'success', 'PR into develop')
                self.assertEqual(api.call_args_list[0].args, ('--paginate', '--slurp', f'repos/owner/repo/commits/{head}/status?per_page=100'))
                self.assertEqual(sum('POST' in call.args for call in api.call_args_list), writes)

    def test_repeat_scan_skips_only_unchanged_verdict(self):
        head = "a" * 40
        latest, writes = {}, []

        def api(*args, **options):
            if args[0] == "--paginate":
                return [{"statuses": list(latest.values())}]
            self.assertEqual(args[:3], ("-X", "POST", f"repos/owner/repo/statuses/{head}"))
            fields = dict(arg.split("=", 1) for arg in args[4::2])
            latest[fields["context"]] = fields
            writes.append(fields["state"])

        with patch.object(check, "gh", side_effect=api):
            for state in ("failure", "failure", "success", "success", "failure"):
                check.post("owner/repo", head, state, "same" * 40)
            check.post("owner/repo", head, "failure", "same" * 40, deduplicate=False)
        self.assertEqual(writes, ["failure", "success", "failure", "failure"])

    def test_status_read_failure_does_not_prevent_a_correction(self):
        with patch.object(check, 'gh', side_effect=[OSError(), None]) as api:
            check.post('owner/repo', 'a' * 40, 'failure', 'could not verify')
            self.assertIn('POST', api.call_args.args)

    def test_invalidation_never_spends_its_budget_reading_the_old_status(self):
        for state, options in [('pending', {}), ('failure', {'timeout': 2})]:
            with self.subTest(state=state), patch.object(check, 'gh') as api:
                check.post('owner/repo', 'a' * 40, state, 'rechecking', **options)
                api.assert_called_once()
                self.assertIn('POST', api.call_args.args)
                self.assertEqual(api.call_args.kwargs, options)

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
        self.assertIn('types: [opened, synchronize, reopened, edited, closed]', workflow)
        self.assertIn("github.event.pull_request.head.repo.full_name == github.repository", workflow)
        self.assertIn('TRIGGER_HEAD: ${{ github.event.pull_request.head.sha }}', workflow)
        self.assertIn('TRIGGER_PULL: ${{ github.event.pull_request.number || inputs.pull }}', workflow)
        self.assertIn('--trigger-head "$TRIGGER_HEAD"', workflow)
        self.assertIn('--trigger-pull "$TRIGGER_PULL"', workflow)
        # Without this GitHub cancels a waiting run, which reads as failed CI.
        self.assertIn('queue: max\n      cancel-in-progress: false', workflow)


class SharedHeadStatusTest(unittest.TestCase):
    HEAD = "a" * 40
    DEVELOP = "c" * 40
    REPO = "fixture/repo"

    def setUp(self):
        self.develop = {"number": 1, "state": "open",
                        "head": {"sha": self.HEAD, "repo": {"full_name": self.REPO}},
                        "base": {"ref": "develop"}}
        self.main = {"number": 2, "state": "open",
                     "head": {"sha": self.HEAD, "repo": {"full_name": self.REPO}},
                     "base": {"ref": "main"}}
        self.contains = {"status": "ahead", "behind_by": 0,
                         "base_commit": {"sha": self.HEAD}, "merge_base_commit": {"sha": self.HEAD}}
        self.lacks = {"status": "diverged", "behind_by": 1, "base_commit": {"sha": self.HEAD},
                      "merge_base_commit": {"sha": "b" * 40}}

    def evaluate(self, pages, compare, selected=None, confirmed=None, final_develop=None, pending=False):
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
            if pending:
                self.assertEqual(post.call_count, 2)
                self.assertEqual(post.call_args_list[0].args[:3], (self.REPO, self.HEAD, "pending"))
            else:
                post.assert_called_once()
            self.assertEqual(post.call_args.args[:2], (self.REPO, self.HEAD))
            return code, post.call_args.args[2], read.call_count

    def test_mixed_requirements_post_one_final_verdict_independent_of_order_or_selection(self):
        for pages in ([[self.main, self.develop]], [[self.develop], [self.main]]):
            for selected in (None, 1, 2):
                self.assertEqual(self.evaluate(pages, self.lacks, selected, pending=selected is not None)[:2], (0, "failure"))
                self.assertEqual(self.evaluate(pages, self.contains, selected, pending=selected is not None)[:2], (0, "success"))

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

    def test_closed_explicit_pull_rescans_remaining_sibling(self):
        self.main["state"] = "closed"
        self.assertEqual(self.evaluate([[self.develop]], None, 2)[:2], (0, "success"))

    def test_one_failed_status_post_does_not_leave_later_stale_green(self):
        second_head = "b" * 40
        second = {**self.main, "head": {"sha": second_head, "repo": {"full_name": self.REPO}}}
        pages = [[second, self.develop]]  # scan order is by head, not inventory order
        statuses = {self.HEAD: "failure", second_head: "success"}
        posts = []

        def provider(*args):
            if args[0] == "--paginate":
                if args[-1].endswith("/status?per_page=100"):
                    return [{"statuses": []}]
                return pages
            if args[0].endswith("/git/ref/heads/develop"):
                return {"ref": "refs/heads/develop", "object": {"type": "commit", "sha": self.DEVELOP}}
            if args[0] == f"repos/{self.REPO}/compare/{second_head}...{self.DEVELOP}?per_page=1":
                return {**self.lacks, "base_commit": {"sha": second_head}}
            if args[:2] == ("-X", "POST"):
                head = args[2].rsplit("/", 1)[-1]
                state = args[4].removeprefix("state=")
                posts.append((head, state))
                if head == self.HEAD:
                    raise OSError("uncertain POST")
                statuses[head] = state
                return {}
            self.fail(f"unexpected provider call {args}")

        with patch.object(check, "gh", side_effect=provider):
            result = check.main(["--repository", self.REPO])
        self.assertEqual(result, 1)
        self.assertEqual(posts, [(self.HEAD, "success"), (second_head, "failure")])
        self.assertEqual(statuses, {self.HEAD: "failure", second_head: "failure"})

    def test_incomplete_or_ambiguous_selected_inventory_posts_failure(self):
        for pages in ([], [[self.main]], [[self.develop, self.develop]]):
            self.assertEqual(self.evaluate(pages, self.contains, 1)[:2], (1, "failure"))


class TriggerCustodyTest(unittest.TestCase):
    REPO = "fixture/repo"
    HEAD = "a" * 40
    NEW_HEAD = "b" * 40

    def pull(self, number=2, head=None, state="open", base="main", owner=None):
        return {"number": number, "state": state,
                "head": {"sha": head or self.HEAD, "repo": {"full_name": owner or self.REPO}},
                "base": {"ref": base}}

    def run_scan(self, argv, live, pages):
        def provider(*args):
            if args[0] == "--paginate":
                if isinstance(pages, Exception):
                    raise pages
                return pages
            if args[0].endswith("/pulls/2"):
                if isinstance(live, Exception):
                    raise live
                return live
            self.fail(f"unexpected provider call {args}")

        with patch.object(check, "gh", side_effect=provider), patch.object(check, "post") as post:
            result = check.main(["--repository", self.REPO, *argv])
            return result, [call.args[:3] for call in post.call_args_list]

    def test_develop_only_trigger_skips_unchanged_success(self):
        trigger = self.pull(base="develop")
        def provider(*args, **options):
            if args[0].endswith("/pulls/2"):
                return trigger
            if args[-1].endswith("/status?per_page=100"):
                return [{"statuses": [{"context": check.CONTEXT, "state": "success",
                                       "description": "PR into develop"}]}]
            if args[0] == "--paginate":
                return [[trigger]]
            self.fail(f"unexpected provider call {args}")

        with patch.object(check, "gh", side_effect=provider):
            result = check.main(["--repository", self.REPO, "--trigger-head", self.HEAD,
                                 "--trigger-pull", "2"])
        self.assertEqual(result, 0)

    def test_retargeted_head_is_pending_before_slow_checks_and_checked_first(self):
        trigger = self.pull(head=self.NEW_HEAD)
        earlier = self.pull(number=1, base="develop")
        events = []

        def provider(*args):
            if args[0].endswith("/pulls/2"):
                return trigger
            if args[0] == "--paginate":
                return [[earlier, trigger]]
            if args[0].endswith("/git/ref/heads/develop"):
                events.append("pin")
                return {"ref": "refs/heads/develop", "object": {"type": "commit", "sha": "c" * 40}}
            if "/compare/" in args[0]:
                return {"status": "behind", "behind_by": 1, "base_commit": {"sha": self.NEW_HEAD}}
            self.fail(f"unexpected provider call {args}")

        def record(repo, head, state, description, *, deduplicate=True):
            if state != "pending":
                self.assertEqual(deduplicate, head != self.NEW_HEAD)
            events.append((head, state))

        with patch.object(check, "gh", side_effect=provider), patch.object(check, "post", side_effect=record):
            result = check.main(["--repository", self.REPO, "--trigger-head", self.NEW_HEAD, "--trigger-pull", "2"])
        self.assertEqual(result, 0)
        self.assertEqual(events, [(self.NEW_HEAD, "pending"), "pin", (self.NEW_HEAD, "failure"),
                                  (self.HEAD, "success")])

        # Explicit selection must also replace the old success before pinning
        # develop, even if the final write fails after the comparison.
        events.clear()

        def fail_final(*args, **kwargs):
            record(*args, **kwargs)
            if args[2] == "failure":
                raise OSError("status unavailable")

        with patch.object(check, "gh", side_effect=provider), patch.object(check, "post", side_effect=fail_final):
            result = check.main(["--repository", self.REPO, "--pull", "2"])
        self.assertEqual(result, 1)
        self.assertEqual(events, [(self.NEW_HEAD, "pending"), "pin", (self.NEW_HEAD, "failure")])

    def test_slow_scan_reserves_failure_writes_for_all_remaining_heads(self):
        pulls = [self.pull(number=i + 1, head=str(i) * 40) for i in range(9)]
        now = 0
        posts = []
        reads = 0

        def provider(*args, timeout=45):
            nonlocal now, reads
            if args[0] == "--paginate":
                return [pulls]
            if args[0].endswith("/git/ref/heads/develop"):
                reads += 1
                now += timeout
                raise OSError("slow read")
            if args[:2] == ("-X", "POST"):
                posts.append((args[2].rsplit("/", 1)[1], args[4]))
                now += timeout
                raise OSError("slow status endpoint")
            self.fail(f"unexpected provider call {args}")

        with patch.object(check.time, "monotonic", side_effect=lambda: now), patch.object(check, "gh", side_effect=provider):
            result = check.main(["--repository", self.REPO])
        self.assertEqual(result, 1)
        self.assertLess(now, 600)
        self.assertLess(reads, len(pulls))
        self.assertEqual(posts, [(pull["head"]["sha"], "state=failure") for pull in pulls])

    def test_expiry_during_confirmation_fails_current_and_unchecked_heads_only(self):
        pulls = [self.pull(number=i + 1, head=str(i) * 40, base="develop") for i in range(3)]
        now = 0
        inventories = 0

        def provider(*args):
            nonlocal inventories, now
            self.assertEqual(args[0], "--paginate")
            inventories += 1
            if inventories == 3:  # rechecking the second head
                now = 400
            return [pulls]

        with (patch.object(check.time, "monotonic", side_effect=lambda: now),
              patch.object(check, "gh", side_effect=provider), patch.object(check, "post") as post):
            result = check.main(["--repository", self.REPO])
        self.assertEqual(result, 1)
        self.assertEqual(inventories, 3)
        self.assertEqual([call.args[1:3] for call in post.call_args_list],
                         [("0" * 40, "success"), ("1" * 40, "failure"), ("2" * 40, "failure")])

    def test_close_event_rechecks_open_sibling_on_same_head(self):
        result, posts = self.run_scan(
            ["--trigger-head", self.HEAD, "--trigger-pull", "2"],
            self.pull(state="closed"), [[self.pull(number=1, base="develop")]],
        )
        self.assertEqual((result, posts), (0, [(self.REPO, self.HEAD, "success")]))
        # Closing the last PR needs no status on a head with no open comparisons.
        self.assertEqual(self.run_scan(["--trigger-head", self.HEAD, "--trigger-pull", "2"],
                                       self.pull(state="closed"), []), (0, []))

    def test_unreadable_inventory_invalidates_exact_event_and_current_heads(self):
        result, posts = self.run_scan(
            ["--trigger-head", self.HEAD, "--trigger-pull", "2"],
            self.pull(head=self.NEW_HEAD), OSError("inventory unavailable"),
        )
        self.assertEqual(result, 1)
        self.assertEqual(posts, [(self.REPO, self.HEAD, "failure"), (self.REPO, self.NEW_HEAD, "failure")])

    def test_manual_selected_trigger_and_closed_pull_fail_closed_when_inventory_unreadable(self):
        for argv in (["--trigger-pull", "2"], ["--pull", "2"]):
            result, posts = self.run_scan(argv, self.pull(state="closed"), OSError("inventory unavailable"))
            self.assertEqual((result, posts), (1, [(self.REPO, self.HEAD, "failure")]))

    def test_one_failed_read_is_retried_once(self):
        pages = [[self.pull(number=1, base="develop")]]
        with patch.object(check, "gh", side_effect=[OSError("blip"), pages]) as gh:
            self.assertEqual(list(check.open_groups(self.REPO)), [self.HEAD])
            self.assertEqual(gh.call_count, 2)
        with patch.object(check, "gh", side_effect=OSError("down")) as gh:
            with self.assertRaises(OSError):
                check.open_groups(self.REPO)
            self.assertEqual(gh.call_count, 2)

    def test_provider_calls_are_bounded_for_failure_fallback(self):
        with patch.object(check.subprocess, "run") as command:
            command.return_value.stdout = "{}"
            self.assertEqual(check.gh("fixture"), {})
            self.assertEqual(command.call_args.kwargs["timeout"], 45)

    def test_successful_inventory_retargeted_to_another_head_invalidates_both(self):
        result, posts = self.run_scan(
            ["--trigger-head", self.HEAD, "--trigger-pull", "2"],
            self.pull(), [[self.pull(head=self.NEW_HEAD, base="develop")]],
        )
        self.assertEqual((result, posts), (1, [(self.REPO, self.HEAD, "failure"),
                                              (self.REPO, self.NEW_HEAD, "failure")]))

    def test_successful_inventory_missing_live_selected_cannot_green_sibling(self):
        result, posts = self.run_scan(
            ["--trigger-head", self.HEAD, "--trigger-pull", "2"],
            self.pull(), [[self.pull(number=1, base="develop")]],
        )
        self.assertEqual((result, posts), (1, [(self.REPO, self.HEAD, "failure")]))

    def test_failed_trigger_lookup_still_invalidates_exact_event_head(self):
        argv = ["--trigger-head", self.HEAD, "--trigger-pull", "2"]
        for pages in (OSError("inventory unavailable"), [[self.pull(number=1, base="develop")]]):
            result, posts = self.run_scan(argv, OSError("pull unavailable"), pages)
            self.assertEqual((result, posts), (1, [(self.REPO, self.HEAD, "failure")]))

    def test_global_inventory_failure_cannot_invent_unknown_heads_or_use_fork_head(self):
        self.assertEqual(self.run_scan([], None, OSError("inventory unavailable")), (1, []))
        self.assertEqual(self.run_scan(["--trigger-pull", "2"], self.pull(owner="fork/repo"),
                                       OSError("inventory unavailable")), (1, []))

    def test_verified_fork_trigger_uses_complete_inventory_without_fallback_authority(self):
        fork = self.pull(owner="fork/repo", base="develop")
        argv = ["--trigger-pull", "2"]
        self.assertEqual(self.run_scan(argv, fork, [[fork]]),
                         (0, [(self.REPO, self.HEAD, "success")]))
        self.assertEqual(self.run_scan(argv, self.pull(owner="fork/repo", state="closed"), []),
                         (0, []))
        # No raw fork head may be written if it was not independently listed.
        self.assertEqual(self.run_scan(argv, fork, []), (1, []))
        moved = self.pull(owner="fork/repo", head=self.NEW_HEAD, base="develop")
        self.assertEqual(self.run_scan(argv, moved, [[fork]]),
                         (1, [(self.REPO, self.HEAD, "failure")]))
        # A missing fork sharing a listed sibling must not make that sibling green.
        sibling = self.pull(number=1, base="develop")
        self.assertEqual(self.run_scan(argv, fork, [[sibling]]),
                         (1, [(self.REPO, self.HEAD, "failure")]))
        malformed = self.pull(owner="not-a-repository", base="develop")
        self.assertEqual(self.run_scan(argv, malformed, [[fork]]),
                         (1, [(self.REPO, self.HEAD, "failure")]))

    def test_verified_fork_trigger_still_requires_pinned_ancestry_on_other_bases(self):
        fork = self.pull(owner="fork/repo")
        pin = "c" * 40
        for contained in (False, True):
            compares = []

            def provider(*args):
                if args[0].endswith("/pulls/2"):
                    return fork
                if args[0] == "--paginate":
                    return [[fork]]
                if args[0].endswith("/git/ref/heads/develop"):
                    return {"ref": "refs/heads/develop", "object": {"type": "commit", "sha": pin}}
                self.assertEqual(args, (f"repos/{self.REPO}/compare/{self.HEAD}...{pin}?per_page=1",))
                compares.append(args)
                return {"status": "ahead" if contained else "behind",
                        "behind_by": 0 if contained else 1,
                        "base_commit": {"sha": self.HEAD},
                        "merge_base_commit": {"sha": self.HEAD if contained else self.NEW_HEAD}}

            with patch.object(check, "gh", side_effect=provider), patch.object(check, "post") as post:
                self.assertEqual(check.main(["--repository", self.REPO, "--trigger-pull", "2"]), 0)
                self.assertEqual(len(compares), 1)
                post.assert_called_once()
                self.assertEqual(post.call_args.args[:3],
                                 (self.REPO, self.HEAD, "success" if contained else "failure"))

    def test_trigger_commit_must_be_exact_and_first_failed_post_does_not_block_second(self):
        with patch.object(check, "gh") as provider, patch.object(check, "post") as post:
            with self.assertRaises(SystemExit):
                check.main(["--repository", self.REPO, "--trigger-head", "not-a-sha"])
            provider.assert_not_called()
            post.assert_not_called()
        with patch.object(check, "post", side_effect=[OSError("first failed"), None]) as post:
            check.invalidate_heads(self.REPO, {self.HEAD, self.NEW_HEAD}, "fixture")
            self.assertEqual([call.args[:3] for call in post.call_args_list],
                             [(self.REPO, self.HEAD, "failure"), (self.REPO, self.NEW_HEAD, "failure")])


if __name__ == '__main__':
    unittest.main()
