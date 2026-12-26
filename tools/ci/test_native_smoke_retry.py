import importlib.util
import unittest
from pathlib import Path

HERE = Path(__file__).resolve().parent
spec = importlib.util.spec_from_file_location('native_smoke_retry', HERE / 'native-smoke-retry.py')
retry = importlib.util.module_from_spec(spec)
spec.loader.exec_module(retry)

RUN = {'event': 'pull_request', 'conclusion': 'failure', 'run_attempt': 1}


def job(name, conclusion='success', runner='GitHub Actions 1', steps=True):
    return {'name': name, 'conclusion': conclusion, 'runner_name': runner,
            'steps': [{'name': 'Set up job'}] if steps else []}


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

    def test_workflow_matches_the_rule(self):
        workflow = (HERE.parents[1] / '.github/workflows/native-smoke-retry.yml').read_text()
        self.assertIn('workflows: [CI]', workflow)
        self.assertIn('tools/ci/native-smoke-retry.py', workflow)
        self.assertIn(f'run_attempt <= {retry.MAX_RERUNS}', workflow)
        self.assertIn('actions: write', workflow)
        ci = (HERE.parents[1] / '.github/workflows/ci.yml').read_text()
        self.assertIn('name: CI\n', ci)
        self.assertIn('name: Native smoke (${{ matrix.os }})', ci)


if __name__ == '__main__':
    unittest.main()
