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

    def test_a_macos_smoke_without_a_machine_does_not_block(self):
        """The jobs of run 51053499415, 22 Dec 2026: GitHub never had a free Mac."""
        failed = [run(201, 8, conclusion="failure")]
        mac = {"id": 72, "name": proof.MACOS, "conclusion": "cancelled", "steps": [], "runner_id": 0}
        others = [job(), job(id=73, name="Go race (0)"), job(id=74, name="Publish tested container", conclusion="skipped")]
        self.evaluate(failed, others + [job(**mac)], True)
        # A rerun, even one that has just finished, is judged on its own.
        self.evaluate(failed, others + [job(**mac)], False, repeat=[run(201, 8, conclusion="success")])
        for changed in ({"conclusion": "failure", "steps": [{"name": "Set up job"}], "runner_id": 9},
                        {"steps": [{"name": "Set up job"}], "runner_id": 9}, {"runner_id": 9},
                        {"conclusion": "failure"}, {"conclusion": "timed_out"},
                        {"status": "queued", "conclusion": None}, {"name": "Native smoke (windows-latest)"}):
            with self.subTest(macos=changed):
                self.evaluate(failed, others + [job(**dict(mac, **changed))], False)
        for conclusion in ("failure", "cancelled"):
            with self.subTest(other=conclusion):
                self.evaluate(failed, [job(), job(id=73, name="Go race (0)", conclusion=conclusion), job(**mac)], False)
        self.evaluate(failed, others, False)
        self.evaluate(failed, [job(id=73, name="Go race (0)"), job(**mac)], False)

if __name__ == "__main__":
    unittest.main()
