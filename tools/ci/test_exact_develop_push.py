import importlib.util
from pathlib import Path
import unittest
spec = importlib.util.spec_from_file_location("proof", Path(__file__).with_name("exact-ci-proof.py"))
proof = importlib.util.module_from_spec(spec)
spec.loader.exec_module(proof)
SHA = "a" * 40
OWNER = {"id": proof.CANONICAL_REPOSITORY_ID, "full_name": proof.CANONICAL_REPOSITORY}

def run(i, number, **changes):
    return dict({"id": i, "run_number": number, "run_attempt": 2, "event": "push",
                "head_branch": "develop", "head_sha": SHA, "workflow_id": proof.CANONICAL_CI_WORKFLOW_ID,
                "path": proof.WORKFLOW + "@refs/heads/develop",
                "repository": OWNER, "head_repository": OWNER, "status": "completed",
                "conclusion": "success"}, **changes)

def job(**changes):
    return dict({"id": 71, "name": "validate", "run_id": 201, "run_attempt": 2,
                 "head_sha": SHA, "status": "completed", "conclusion": "success"}, **changes)

class ExactDevelopProof(unittest.TestCase):
    def evaluate(self, runs, jobs, expected, repeat=None):
        calls = []
        def read(endpoint):
            calls.append(endpoint)
            if len(calls) == 2:
                key, items = "jobs", jobs
            else:
                key, items = "workflow_runs", runs if len(calls) == 1 or repeat is None else repeat
            return {"total_count": len(items), key: items}
        self.assertIs(proof.exact_develop_push_green(SHA, read), expected)
        self.assertIn("event=push&branch=develop&head_sha=" + SHA, calls[0])
        if len(calls) > 1:
            self.assertIn("/actions/runs/201/attempts/2/jobs?", calls[1])

    def test_newest_exact_gate(self):
        self.evaluate([run(201, 8), run(200, 7)], [job()], True)
        self.evaluate([run(200, 7), run(201, 8)], [job()], True)

    def test_newest_verdict_is_stable_across_job_read(self):
        original = [run(201, 8)]
        for repeat in (
            [], [run(201, 8, run_attempt=3)], [run(201, 8, status="queued")],
            [run(201, 8, conclusion="cancelled")], [run(201, 8), run(202, 9)],
        ):
            self.evaluate(original, [job()], False, repeat=repeat)

    def test_only_current_own_verdict_qualifies(self):
        for changed in ({"run_attempt": 1}, {"head_sha": "b" * 40}, {"name": "stack-tip-validate"},
                        {"status": "in_progress"}, {"conclusion": "cancelled"}, {"conclusion": "failure"}):
            self.evaluate([run(201, 8)], [job(**changed)], False)
        self.evaluate([run(201, 8)], [job(), job(id=72)], False)
        self.evaluate([run(201, 8)], [], False)

    def test_no_fallback_to_other_runs(self):
        self.evaluate([], [], False)
        for changed in ({"status": "queued"}, {"conclusion": "cancelled"}, {"conclusion": "failure"},
                        {"event": "pull_request"}, {"head_branch": "main"}, {"workflow_id": 1},
                        {"head_sha": "b" * 40}, {"head_repository": {"id": 1, "full_name": "fork/repo"}}):
            self.evaluate([run(200, 7), run(201, 8, **changed)], [], False)
        self.evaluate([run(200, 8), run(201, 8)], [], False)

class ExactBatchProof(unittest.TestCase):
    BRANCH = "claude/batch-test-7"
    NO_MAC = {"runner_id": 0, "steps": []}

    def evaluate(self, runs=None, mac=None, validate="success", repeat=None, **other):
        runs = [run(201, 8, head_branch=self.BRANCH)] if runs is None else runs
        jobs = {name: {"conclusion": "success"} for name in proof.BATCH_JOBS}
        jobs |= {proof.MACOS: mac or {"conclusion": "success"}, "validate": {"conclusion": validate}}
        jobs |= {"Publish tested container": {"conclusion": "skipped"}}
        jobs |= {name.replace("_", " "): changes for name, changes in other.items()}
        jobs = [{**job(id=n, name=name, runner_id=5, steps=[{}]), **changes}
                for n, (name, changes) in enumerate(jobs.items(), 1) if changes is not None]
        listings = [runs, runs if repeat is None else repeat]

        def read(endpoint):
            if "/jobs?" in endpoint:
                self.assertIn("/actions/runs/201/attempts/2/jobs?", endpoint)
                return {"total_count": len(jobs), "jobs": jobs}
            chosen = listings.pop(0)
            return {"total_count": len(chosen), "workflow_runs": chosen}
        return proof.exact_batch_push(SHA, read)

    def test_a_green_batch_branch_run_of_the_exact_commit_passes(self):
        self.assertEqual(self.evaluate(), (True, "run 201 passed"))
        own = run(201, 8, head_branch=self.BRANCH)
        self.assertTrue(self.evaluate([own, run(202, 9)])[0])  # develop's own run is another proof
        self.assertTrue(self.evaluate([own, run(200, 7, head_branch="claude/batch-test-6")])[0])
        for runs in ([], [run(201, 8)], [run(201, 8, head_branch="claude/other")]):
            self.assertFalse(self.evaluate(runs)[0])
        with self.assertRaises(ValueError):
            self.evaluate([dict(own, head_sha="b" * 40)])
        self.assertFalse(self.evaluate(repeat=[own, run(202, 9, head_branch=self.BRANCH)])[0])

    def test_batch_branch_matches_workflow_glob_and_valid_git_ref(self):
        for suffix in ('rc+1', 'α', '', 'rc@1'):
            with self.subTest(suffix=suffix):
                own = run(201, 8, head_branch='claude/batch-test-' + suffix)
                self.assertTrue(self.evaluate([own])[0])
        for branch in ('claude/batch-test-rc/1', 'claude/other-rc+1',
                       'claude/batch-test-rc.lock', 'claude/batch-test-rc..1',
                       'claude/batch-test-rc.', 'claude/batch-test-rc@{1',
                       'claude/batch-test-rc 1', 'claude/batch-test-rc\n1',
                       'claude/batch-test-rc*1', 'claude/batch-test-rc\\1'):
            with self.subTest(branch=branch):
                self.assertFalse(self.evaluate([run(201, 8, head_branch=branch)])[0])
        # A newly qualifying branch still cannot bypass the immutable proof checks.
        own = run(201, 8, head_branch='claude/batch-test-rc+1')
        with self.assertRaises(ValueError):
            self.evaluate([dict(own, head_sha='b' * 40)])
        self.assertFalse(self.evaluate([own], validate='failure')[0])

    def test_every_other_job_must_be_green(self):
        for changes in ({"conclusion": "failure"}, {"conclusion": None, "status": "in_progress"},
                        {"conclusion": "skipped"}, {"conclusion": "cancelled", **self.NO_MAC}, None):
            passed, detail = self.evaluate(Container_runtime=changes)
            self.assertFalse(passed)
            self.assertIn("Container runtime", detail)
        self.assertFalse(self.evaluate(New_job={"conclusion": "failure"})[0])

    def test_mac_runner_admission_does_not_override_full_gate(self):
        for mac in ({"conclusion": "cancelled", **self.NO_MAC}, {"conclusion": "cancelled", "runner_id": None, "steps": []},
                    {"status": "queued", "conclusion": None, **self.NO_MAC}, {"conclusion": "failure"},
                    {"conclusion": "cancelled"}, {"conclusion": "timed_out"},
                    {"status": "in_progress", "conclusion": None}, {"conclusion": "skipped", **self.NO_MAC}):
            self.assertFalse(self.evaluate(mac=mac, validate="failure")[0])
            self.assertFalse(self.evaluate(mac=mac)[0])
        self.assertFalse(self.evaluate(validate="failure")[0])

    def test_newest_run_must_remain_completed_success(self):
        own = run(201, 8, head_branch=self.BRANCH)
        for change in ({"status": "queued"}, {"conclusion": "failure"}, {"run_attempt": 3}):
            self.assertFalse(self.evaluate(repeat=[dict(own, **change)])[0])
        for change in ({"status": "in_progress"}, {"conclusion": "failure"}):
            self.assertFalse(self.evaluate(runs=[dict(own, **change)])[0])

    def test_jobs_must_belong_to_exact_attempt_and_complete(self):
        self.assertFalse(self.evaluate(Container_runtime={"status": "in_progress"})[0])
        with self.assertRaises(ValueError):
            self.evaluate(Container_runtime={"run_attempt": 1})



if __name__ == "__main__":
    unittest.main()
