import copy
import importlib.util
import subprocess
import unittest
from pathlib import Path
from unittest.mock import patch

HERE = Path(__file__).resolve().parent
spec = importlib.util.spec_from_file_location('native_smoke_retry', HERE / 'native-smoke-retry.py')
retry = importlib.util.module_from_spec(spec)
spec.loader.exec_module(retry)

RUN = {'event': 'pull_request', 'status': 'completed', 'conclusion': 'failure', 'run_attempt': 1}


def job(name, conclusion='success', runner='GitHub Actions 1', steps=True, *, status='completed'):
    return {'name': name, 'status': status, 'conclusion': conclusion, 'runner_name': runner,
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
        self.assertTrue(retry.only_macos_lost(jobs(no_runner(), job('validate', None, status='in_progress'))))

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

    def test_review_validate_counts_as_the_gate_only_for_an_unstarted_job(self):
        gate = job('review-validate', 'failure')
        self.assertTrue(retry.decide(RUN, jobs(no_runner('windows-latest'), gate), current)[0])
        self.assertFalse(retry.decide(RUN, jobs(no_runner(), job('Go tests', 'failure'), gate), current)[0])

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

    def test_deleted_push_branch_is_not_current(self):
        run = dict(self.run, event="push")
        missing = subprocess.CalledProcessError(1, ["gh", "api"], stderr="gh: Not Found (HTTP 404)\n")
        with patch.object(retry, "gh", side_effect=missing) as provider:
            self.assertFalse(retry.is_current(self.REPO, run))
            provider.assert_called_once_with("repos/fixture/repo/git/ref/heads/topic")
        for error in ("gh: Forbidden (HTTP 403)", "gh: Server Error (HTTP 500)", "network failure"):
            failed = subprocess.CalledProcessError(1, ["gh", "api"], stderr=error)
            with patch.object(retry, "gh", side_effect=failed):
                with self.assertRaises(subprocess.CalledProcessError):
                    retry.is_current(self.REPO, run)

    def test_push_branch_ref_preserves_slashes_and_encodes_reserved_characters(self):
        for branch, endpoint in (
            ("claude/batch-test-build#1", "claude/batch-test-build%231"),
            ("claude/batch-test-build%23", "claude/batch-test-build%2523"),
            ("claude/batch-test-build+1", "claude/batch-test-build%2B1"),
        ):
            with self.subTest(branch=branch):
                run = dict(self.run, event="push", head_branch=branch)
                with patch.object(retry, "gh", return_value={"object": {"sha": self.HEAD}}) as provider:
                    self.assertTrue(retry.is_current(self.REPO, run))
                    provider.assert_called_once_with(f"repos/fixture/repo/git/ref/heads/{endpoint}")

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
        fork["head"]["repo"] = dict(self.OWNER, id=21)
        self.assertEqual(fork["base"]["repo"], self.OWNER)
        with patch.object(retry, "gh") as provider:
            self.assertFalse(retry.is_current(self.REPO, dict(self.run, pull_requests=[fork])))
            provider.assert_not_called()

    def test_failed_only_rerun_carries_only_proven_prior_passes(self):
        run = dict(self.run, run_attempt=2)
        def numbered(j, id, attempt):
            return dict(j, id=id, run_id=70, run_attempt=attempt, head_sha=self.HEAD)
        def listing(rows):
            return {"total_count": len(rows), "jobs": rows}
        prior = [numbered(j, i, 1) for i, j in enumerate(
            jobs(no_runner(), job("validate", "failure")), 1)]
        current = [numbered(j, i, 2) for i, j in enumerate(
            [no_runner(), job("validate", "failure")], 10)]
        history = list(reversed(prior + current))
        self.assertFalse(retry.only_macos_lost(current), "current-only listing has no Windows witness")
        with patch.object(retry, "gh", side_effect=[listing(current), listing(history)]) as provider:
            effective = retry.attempt_jobs(self.REPO, run)
            self.assertTrue(retry.only_macos_lost(effective))
            self.assertTrue(retry.decide(run, effective, lambda: True)[0])
            self.assertEqual({j["id"] for j in effective}, {1, 2, 10, 11})
            self.assertEqual(provider.call_args_list[0].args, ("repos/fixture/repo/actions/runs/70/attempts/2/jobs?per_page=100",))
            self.assertEqual(provider.call_args_list[1].args, ("repos/fixture/repo/actions/runs/70/jobs?filter=all&per_page=100",))
        # A real native failure on the exact current attempt cannot be waived.
        real_fail = [dict(current[0], conclusion="failure"), current[1]]
        with patch.object(retry, "gh", side_effect=[listing(real_fail), listing(prior + real_fail)]):
            effective = retry.attempt_jobs(self.REPO, run)
            self.assertFalse(retry.only_macos_lost(effective))
            self.assertFalse(retry.decide(run, effective, lambda: True)[0])
        # Do not resurrect an older unpassed job, or guess from missing,
        # duplicate, future or conflicting history.
        bad_histories = [
            [dict(prior[0], conclusion="failure"), *prior[1:], *current],
            [*prior, current[0]],  # current listing mismatch
            [*prior, dict(current[0], name="different"), current[1]],  # same ID, different name
            [*prior, *current, dict(prior[0], id=99)],  # duplicate job name in attempt
            [dict(prior[0], run_attempt=3), *prior[1:], *current],
            [dict(prior[0], head_sha="b"*40), *prior[1:], *current],
            current,  # prior attempt history absent
            # No current macOS witness: earlier loss cannot be carried.
            [*prior, current[1]],
        ]
        for bad in bad_histories:
            with self.subTest(bad=bad):
                with patch.object(retry, "gh", side_effect=[listing(current), listing(bad)]):
                    with self.assertRaises(ValueError):
                        retry.attempt_jobs(self.REPO, run)

        over_cap = [numbered(job(f"job-{i}"), 1000+i, 1) for i in range(101)]
        for incomplete in ({"total_count": len(history)+1, "jobs": history},
                           listing(over_cap + current)):
            with patch.object(retry, "gh", side_effect=[listing(current), incomplete]):
                with self.assertRaises(ValueError):
                    retry.attempt_jobs(self.REPO, run)

    def test_numbered_missing_attempt_is_proven_with_prior_numbered_witness(self):
        run = dict(self.run, run_attempt=2)
        def listing(rows):
            return {"total_count": len(rows), "jobs": rows}
        prior = [dict(j, id=i, run_id=70, run_attempt=1, head_sha=self.HEAD)
                 for i, j in enumerate(jobs(no_runner(), job("validate", "failure")), 1)]
        current = [dict(j, id=i, run_id=70, head_sha=self.HEAD)
                   for i, j in enumerate([no_runner(), job("validate", "failure")], 10)]
        untouched = copy.deepcopy(current)
        with patch.object(retry, "gh", side_effect=[listing(current), listing(prior + current)]):
            effective = retry.attempt_jobs(self.REPO, run)
            self.assertTrue(retry.only_macos_lost(effective))
            self.assertEqual({j["run_attempt"] for j in effective}, {1, 2})
            self.assertEqual(current, untouched)
        # The numbered attempt 1 path also knows the missing attempt label.
        with patch.object(retry, "gh", return_value=listing(current)):
            effective = retry.attempt_jobs(self.REPO, self.run)
            self.assertTrue(all(j["run_attempt"] == 1 for j in effective))
            self.assertEqual(current, untouched)
        missing_prior = dict(prior[0])
        del missing_prior["run_attempt"]
        historical = [missing_prior, *prior[1:], *current]
        untouched_history = copy.deepcopy(historical)
        with patch.object(retry, "gh", side_effect=[listing(current), listing(historical), listing(prior)]) as provider:
            effective = retry.attempt_jobs(self.REPO, run)
            self.assertTrue(retry.only_macos_lost(effective))
            self.assertEqual({j["id"] for j in effective}, {1, 2, 10, 11})
            self.assertEqual(provider.call_args_list[2].args, ("repos/fixture/repo/actions/runs/70/attempts/1/jobs?per_page=100",))
            self.assertEqual(historical, untouched_history)
        unnamed = dict(current[0], name="wrong-name")
        contradiction = dict(current[0], run_attempt=1)
        for historical in ([*prior, unnamed, current[1]],
                           [*prior, contradiction, current[1]],
                           [*prior, dict(current[0], head_sha="c"*40), current[1]]):
            with patch.object(retry, "gh", side_effect=[listing(current), listing(historical)]):
                with self.assertRaises(ValueError):
                    retry.attempt_jobs(self.REPO, run)
        for wrong in (1, None, True, "2"):
            with patch.object(retry, "gh", return_value=listing([dict(current[0], run_attempt=wrong), current[1]])):
                with self.assertRaises(ValueError):
                    retry.attempt_jobs(self.REPO, run)

    def test_prior_attempt_omission_requires_complete_bidirectional_witness(self):
        run = dict(self.run, run_attempt=3)
        def listing(rows):
            return {"total_count": len(rows), "jobs": rows}
        def numbered(row, id, attempt):
            return dict(row, id=id, run_id=70, run_attempt=attempt, head_sha=self.HEAD)
        first = [numbered(job("Detect changes"), 1, 1),
                 numbered(job("Native smoke (windows-latest)"), 2, 1),
                 numbered(no_runner(), 3, 1)]
        second = [numbered(no_runner(), 10, 2)]
        current = [numbered(no_runner(), 20, 3),
                   numbered(job("validate", "failure"), 21, 3)]
        history = [dict(row) for row in first + second + current]
        for row in history:
            del row["run_attempt"]
        with patch.object(retry, "gh", side_effect=[
                listing(current), listing(list(reversed(history))), listing(first), listing(second)]) as provider:
            effective = retry.attempt_jobs(self.REPO, run)
            self.assertEqual({row["id"]: row["run_attempt"] for row in effective}, {1: 1, 2: 1, 20: 3, 21: 3})
            self.assertTrue(retry.only_macos_lost(effective))
            self.assertEqual(provider.call_count, 4)
        for prior1, prior2, all_rows in (
                (first[:-1], second, history),  # missing numbered row
                (first + [numbered(job("unlisted"), 99, 1)], second, history),
                (first, [dict(second[0], id=3), second[0]], history),
                ([dict(first[0], name="different"), *first[1:]], second, history),
                ([dict(first[0], conclusion="failure"), *first[1:]], second, history),
                ([dict(first[0], status="in_progress"), *first[1:]], second, history),
                (first, second, [dict(history[0], run_attempt=2), *history[1:]]),
                (first, second, [*history[:-1], dict(history[-1], conclusion="success")]),
                (first, second, [*history, dict(history[0], id=99)])):
            with self.subTest(prior1=prior1, prior2=prior2, all_rows=all_rows):
                with patch.object(retry, "gh", side_effect=[
                        listing(current), listing(all_rows), listing(prior1), listing(prior2)]):
                    with self.assertRaises(ValueError):
                        retry.attempt_jobs(self.REPO, run)
        for invalid in (None, True, "1", 0, 4):
            with patch.object(retry, "gh", side_effect=[
                    listing(current), listing([dict(history[0], run_attempt=invalid), *history[1:]])]):
                with self.assertRaises(ValueError):
                    retry.attempt_jobs(self.REPO, run)
        with patch.object(retry, "gh") as provider:
            with self.assertRaises(ValueError):
                retry.attempt_jobs(self.REPO, dict(run, run_attempt=101))
            provider.assert_not_called()

    def test_explicit_current_history_must_match_numbered_status_and_conclusion(self):
        run = dict(self.run, run_attempt=2)
        def listing(rows):
            return {"total_count": len(rows), "jobs": rows}
        prior = [dict(j, id=i, run_id=70, run_attempt=1, head_sha=self.HEAD)
                 for i, j in enumerate(jobs(no_runner()), 1)]
        current = [dict(j, id=i, run_id=70, run_attempt=2, head_sha=self.HEAD)
                   for i, j in enumerate([no_runner(), job("validate", "failure")], 10)]
        for changed in (dict(current[0], status="in_progress"), dict(current[0], conclusion="failure")):
            with patch.object(retry, "gh", side_effect=[listing(current), listing(prior + [changed, current[1]])]):
                with self.assertRaises(ValueError):
                    retry.attempt_jobs(self.REPO, run)

    def test_macos_lost_changed_attempt_after_history_is_false(self):
        run = dict(self.run, run_attempt=2)
        prior = [dict(j, id=i, run_id=70, run_attempt=1, head_sha=self.HEAD)
                 for i, j in enumerate(jobs(no_runner(), job("validate", "failure")), 1)]
        current_jobs = [dict(j, id=i, run_id=70, run_attempt=2, head_sha=self.HEAD)
                        for i, j in enumerate([no_runner(), job("validate", None, status="in_progress")], 10)]
        history = prior + current_jobs
        args = ["--repository", self.REPO, "--run", "70", "--attempt", "2", "--macos-lost"]
        with patch.object(retry, "gh", side_effect=[run, {"total_count": len(current_jobs), "jobs": current_jobs},
                          {"total_count": len(history), "jobs": history}, dict(run, run_attempt=3)]):
            with patch("builtins.print") as printed:
                self.assertEqual(retry.main(args), 0)
                printed.assert_called_once_with("macos_lost=false")
        with patch.object(retry, "gh", side_effect=[run, {"total_count": len(current_jobs), "jobs": current_jobs},
                          {"total_count": len(history), "jobs": history}, run]) as provider:
            with patch("builtins.print") as printed:
                self.assertEqual(retry.main(args), 0)
                printed.assert_called_once_with("macos_lost=true")
            self.assertEqual(provider.call_count, 4)
            self.assertFalse(any(call.args[0] == "-X" for call in provider.call_args_list))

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
