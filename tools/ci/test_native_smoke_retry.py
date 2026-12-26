import copy
import importlib.util
import unittest
from pathlib import Path
from unittest.mock import patch

HERE = Path(__file__).resolve().parent
spec = importlib.util.spec_from_file_location('native_smoke_retry', HERE / 'native-smoke-retry.py')
retry = importlib.util.module_from_spec(spec)
spec.loader.exec_module(retry)

RUN = {'event': 'pull_request', 'status': 'completed', 'conclusion': 'failure', 'run_attempt': 1}


def job(name, conclusion='success', runner='GitHub Actions 1', steps=True):
    return {'name': name, 'status': 'completed', 'conclusion': conclusion, 'runner_name': runner,
            'runner_id': 7 if runner else None, 'steps': [{'name': 'Set up job'}] if steps else []}


def no_runner(os='macos-latest'):
    # As GitHub reports a job it never found a runner for (FC #223, 22 Dec 2026).
    return job(f'Native smoke ({os})', 'cancelled', runner='', steps=False)


def jobs(*extra):
    return [job('Detect changes'), job('Native smoke (windows-latest)'), *extra]


def current():
    return True


class OnlyMacosLostTest(unittest.TestCase):
    def test_lost_mac_with_green_windows_holds_nothing_up(self):
        self.assertTrue(retry.only_macos_lost(jobs(no_runner(), job('validate', 'in_progress'))))

    def test_nothing_lost_is_not_a_lost_mac(self):
        self.assertFalse(retry.only_macos_lost(jobs(job('Native smoke (macos-latest)'))))

    def test_a_real_mac_failure_still_counts(self):
        for ran in (job('Native smoke (macos-latest)', 'failure'),
                    job('Native smoke (macos-latest)', 'cancelled'),
                    job('Native smoke (macos-latest)', 'cancelled', runner='', steps=True)):
            self.assertFalse(retry.only_macos_lost(jobs(ran)))

    def test_windows_must_still_pass(self):
        failed_windows = [job('Native smoke (windows-latest)', 'failure'), no_runner()]
        self.assertFalse(retry.only_macos_lost(failed_windows))
        self.assertFalse(retry.only_macos_lost([job('Detect changes'), no_runner('windows-latest'), no_runner()]))


class DecideTest(unittest.TestCase):
    def test_reruns_when_only_a_runner_was_missing(self):
        rerun, reason = retry.decide(RUN, jobs(no_runner(), job('validate', 'failure')), current)
        self.assertTrue(rerun)
        self.assertIn('Native smoke (macos-latest)', reason)

    def test_stack_validate_counts_as_the_gate(self):
        self.assertTrue(retry.decide(RUN, jobs(no_runner(), job('stack-validate', 'failure')), current)[0])

    def test_develop_push_reruns(self):
        run = dict(RUN, event='push')
        self.assertTrue(retry.decide(run, jobs(no_runner(), job('validate', 'failure')), current)[0])

    def test_a_job_that_started_is_not_a_missing_runner(self):
        ran = job('Native smoke (macos-latest)', 'cancelled')
        self.assertFalse(retry.decide(RUN, jobs(ran, job('validate', 'failure')), current)[0])
        timed_out = job('Native smoke (macos-latest)', 'cancelled', runner='', steps=True)
        self.assertFalse(retry.decide(RUN, jobs(timed_out, job('validate', 'failure')), current)[0])
        failed = job('Native smoke (macos-latest)', 'failure', runner='', steps=False)
        self.assertFalse(retry.decide(RUN, jobs(failed, job('validate', 'failure')), current)[0])

    def test_other_cancelled_jobs_do_not_match(self):
        lost_linux = job('Race (1)', 'cancelled', runner='', steps=False)
        self.assertFalse(retry.decide(RUN, jobs(lost_linux, job('validate', 'failure')), current)[0])

    def test_any_other_failure_is_left_alone(self):
        rerun, reason = retry.decide(RUN, jobs(no_runner(), job('Race (1)', 'failure'), job('validate', 'failure')), current)
        self.assertFalse(rerun)
        self.assertIn('Race (1)', reason)

    def test_at_most_two_reruns(self):
        lost = jobs(no_runner(), job('validate', 'failure'))
        self.assertTrue(retry.decide(dict(RUN, run_attempt=2), lost, current)[0])
        self.assertFalse(retry.decide(dict(RUN, run_attempt=3), lost, current)[0])
        for bad in (0, None, True, "1"):
            self.assertFalse(retry.decide(dict(RUN, run_attempt=bad), lost, current)[0])

    def test_only_failed_push_and_pr_runs(self):
        lost = jobs(no_runner(), job('validate', 'failure'))
        self.assertFalse(retry.decide(dict(RUN, conclusion='cancelled'), lost, current)[0])
        self.assertFalse(retry.decide(dict(RUN, event='workflow_dispatch'), lost, current)[0])

    def test_a_superseded_commit_is_not_rerun(self):
        rerun, reason = retry.decide(RUN, jobs(no_runner(), job('validate', 'failure')), lambda: False)
        self.assertFalse(rerun)
        self.assertIn('no longer current', reason)

    def test_current_is_read_only_for_a_match(self):
        def unexpected():
            raise AssertionError('read the current commit for a non-matching run')
        self.assertFalse(retry.decide(RUN, jobs(job('validate', 'failure')), unexpected)[0])

    def test_only_explicit_unassigned_completed_cancellation(self):
        for update in ({"runner_id": 12}, {"steps": None}, {"status": "in_progress"}):
            lost = dict(no_runner(), **update)
            self.assertFalse(retry.decide(RUN, jobs(lost, job('validate', 'failure')), current)[0])
        unknown = no_runner()
        del unknown["runner_id"]
        self.assertFalse(retry.decide(RUN, jobs(unknown, job('validate', 'failure')), current)[0])

    def test_workflow_matches_the_rule(self):
        workflow = (HERE.parents[1] / '.github/workflows/native-smoke-retry.yml').read_text()
        self.assertIn('workflows: [CI]', workflow)
        self.assertIn('tools/ci/native-smoke-retry.py', workflow)
        self.assertIn(f'run_attempt <= {retry.MAX_RERUNS}', workflow)
        self.assertIn('actions: write', workflow)
        self.assertIn('--attempt', workflow)
        ci = (HERE.parents[1] / '.github/workflows/ci.yml').read_text()
        self.assertIn('name: CI\n', ci)
        self.assertIn('name: Native smoke (${{ matrix.os }})', ci)


class CurrentAttemptTest(unittest.TestCase):
    REPO = "fixture/repo"
    OWNER = {"id": 20, "full_name": REPO}
    HEAD = "a" * 40
    BASE = "b" * 40

    def setUp(self):
        self.pull = {
            "number": 8, "state": "open",
            "head": {"sha": self.HEAD, "ref": "topic", "repo": self.OWNER},
            "base": {"sha": self.BASE, "ref": "stack-parent", "repo": self.OWNER},
        }
        self.run = dict(RUN, id=70, head_sha=self.HEAD, head_branch="topic",
                        repository=self.OWNER, head_repository=self.OWNER, pull_requests=[self.pull])

    def test_same_head_retarget_or_changed_base_is_not_current(self):
        with patch.object(retry, "gh", return_value=self.pull) as provider:
            self.assertTrue(retry.is_current(self.REPO, self.run))
            provider.assert_called_once_with("repos/fixture/repo/pulls/8")
        for field, value in (("ref", "different-parent"), ("sha", "c" * 40)):
            live = copy.deepcopy(self.pull)
            live["base"][field] = value
            with patch.object(retry, "gh", return_value=live):
                self.assertFalse(retry.is_current(self.REPO, self.run))

    def test_ambiguous_or_fork_association_is_never_current(self):
        for run in (dict(self.run, pull_requests=[]), dict(self.run, pull_requests=[self.pull, self.pull]),
                    dict(self.run, head_repository={"id": 21, "full_name": "fork/repo"})):
            with patch.object(retry, "gh") as provider:
                self.assertFalse(retry.is_current(self.REPO, run))
                provider.assert_not_called()
        fork = copy.deepcopy(self.pull)
        fork["head"]["repo"]["id"] = 21
        with patch.object(retry, "gh") as provider:
            self.assertFalse(retry.is_current(self.REPO, dict(self.run, pull_requests=[fork])))
            provider.assert_not_called()

    def test_changed_run_attempt_after_job_read_never_posts(self):
        exact_jobs = [dict(j, id=i, run_id=70, run_attempt=1, head_sha=self.HEAD)
                      for i, j in enumerate(jobs(no_runner(), job("validate", "failure")), 1)]
        listing = {"total_count": len(exact_jobs), "jobs": exact_jobs}
        args = ["--repository", self.REPO, "--run", "70", "--attempt", "1"]
        with patch.object(retry, "gh", side_effect=[self.run, listing, self.pull, dict(self.run, run_attempt=2)]) as provider:
            self.assertEqual(retry.main(args), 0)
            self.assertEqual(provider.call_count, 4)
            self.assertFalse(any(call.args[0] == "-X" for call in provider.call_args_list))
        with patch.object(retry, "gh", return_value=dict(self.run, run_attempt=2)) as provider:
            self.assertEqual(retry.main(args), 0)
            provider.assert_called_once()

    def test_exact_current_run_is_the_only_post_target(self):
        exact_jobs = [dict(j, id=i, run_id=70, run_attempt=1, head_sha=self.HEAD)
                      for i, j in enumerate(jobs(no_runner(), job("validate", "failure")), 1)]
        listing = {"total_count": len(exact_jobs), "jobs": exact_jobs}
        args = ["--repository", self.REPO, "--run", "70", "--attempt", "1"]
        with patch.object(retry, "gh", side_effect=[self.run, listing, self.pull, self.run, None]) as provider:
            self.assertEqual(retry.main(args), 0)
            self.assertEqual(provider.call_count, 5)
            self.assertEqual(provider.call_args.args,
                             ("-X", "POST", "repos/fixture/repo/actions/runs/70/rerun-failed-jobs"))
        for bad in ({"total_count": len(exact_jobs) + 1, "jobs": exact_jobs},
                    {"total_count": len(exact_jobs), "jobs": [dict(exact_jobs[0], run_attempt=2), *exact_jobs[1:]]}):
            with patch.object(retry, "gh", side_effect=[self.run, bad]) as provider:
                with self.assertRaises(ValueError):
                    retry.main(args)
                self.assertEqual(provider.call_count, 2)


if __name__ == '__main__':
    unittest.main()
