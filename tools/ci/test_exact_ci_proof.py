import copy
import importlib
import json
from pathlib import Path
import subprocess
import sys
from tempfile import TemporaryDirectory
import unittest
from unittest.mock import patch


proof = importlib.import_module("exact-ci-proof")
REPOSITORY = {"id": 101, "full_name": "example/firecontroller"}
BASE = {"ref": "stack/parent", "sha": "a" * 40, "repo": REPOSITORY}
HEAD = {"ref": "stack/child", "sha": "b" * 40, "repo": REPOSITORY}
MERGE = "c" * 40
PULL = {"number": 8, "head": HEAD, "base": BASE}
API = f"repos/{REPOSITORY['full_name']}/actions"
RUNS = f"{API}/workflows/ci.yml/runs?event=pull_request&head_sha={HEAD['sha']}&per_page=100"
PRIOR = f"{API}/runs/90"
ARTIFACTS = f"{PRIOR}/artifacts?per_page=100"
JOBS = f"{PRIOR}/attempts/1/jobs?per_page=100"


def complete(key, items):
    return {"total_count": len(items), key: items}


class ExactCIProofTests(unittest.TestCase):
    def setUp(self):
        directory = TemporaryDirectory()
        self.addCleanup(directory.cleanup)
        self.event_file = Path(directory.name) / "event.json"
        self.event = copy.deepcopy({"number": 8, "pull_request": PULL, "repository": REPOSITORY})
        self.env = {
            "GITHUB_EVENT_PATH": str(self.event_file), "GITHUB_EVENT_NAME": "pull_request",
            "GITHUB_RUN_ATTEMPT": "1", "GITHUB_REPOSITORY": REPOSITORY["full_name"],
            "GITHUB_REF": "refs/pull/8/merge", "GITHUB_SHA": MERGE, "GITHUB_RUN_ID": "91",
            "GH_TOKEN": "test-only-placeholder",
        }
        self.run = copy.deepcopy({
            "id": 90, "workflow_id": 33, "run_attempt": 1, "path": ".github/workflows/ci.yml",
            "status": "completed", "conclusion": "success", "event": "pull_request",
            "head_sha": HEAD["sha"], "head_branch": HEAD["ref"], "pull_requests": [PULL],
            "repository": REPOSITORY, "head_repository": REPOSITORY,
        })
        self.artifacts = [
            {"id": 201, "name": f"fc-full-ci-{MERGE}-1", "expired": False},
            {"id": 202, "name": f"fc-macos-{MERGE}-1", "expired": False,
             "workflow_run": {"id": 90, "repository_id": REPOSITORY["id"],
                              "head_repository_id": REPOSITORY["id"], "head_sha": HEAD["sha"]}},
        ]
        names = [
            "Select checks", "Source and browser checks", "Packaged qualification",
            "Native smoke (windows-latest)", proof.MACOS, "validate",
            *(f"Go race ({shard})" for shard in range(12)),
        ]
        self.jobs = [
            {"id": index, "run_id": 90, "name": name, "status": "completed", "conclusion": "success", "steps": []}
            for index, name in enumerate(names, 300)
        ]
        self.job(proof.MACOS)["steps"] = [self.step(proof.MACOS_PROOF_STEP)]
        self.job("validate")["steps"] = [self.step(proof.FULL_PROOF_STEP)]
        self.calls = []
        self.extra = {}

    def job(self, name):
        return next(job for job in self.jobs if job["name"] == name)

    def step(self, name):
        return {"name": name, "status": "completed", "conclusion": "success"}

    def read(self, endpoint):
        self.calls.append(endpoint)
        response = self.extra.get(endpoint)
        if response is None:
            response = {
                RUNS: complete("workflow_runs", [self.run]),
                ARTIFACTS: complete("artifacts", self.artifacts),
                JOBS: complete("jobs", self.jobs),
                PRIOR: self.run,
            }[endpoint]
        return copy.deepcopy(response)

    def evaluate(self):
        self.event_file.write_text(json.dumps(self.event), encoding="utf-8")
        return proof.find_proof(self.env, self.read)

    def test_full_and_macos_use_only_numbered_jobs_and_recheck_the_run(self):
        self.assertEqual(self.evaluate(), (True, True))
        self.assertEqual(self.calls, [RUNS, ARTIFACTS, JOBS, PRIOR])

    def test_tip_delegation_requires_the_latest_exact_successful_full_run(self):
        self.assertTrue(proof.has_exact_full_tip_ci(REPOSITORY["full_name"], PULL, MERGE, self.read))
        self.extra[RUNS] = complete("workflow_runs", [])
        self.assertFalse(proof.has_exact_full_tip_ci(REPOSITORY["full_name"], PULL, MERGE, self.read))
        newer = {**self.run, "id": 91, "status": "queued", "conclusion": None}
        self.extra[RUNS] = complete("workflow_runs", [newer, self.run])
        self.assertFalse(proof.has_exact_full_tip_ci(REPOSITORY["full_name"], PULL, MERGE, self.read))
        del self.extra[RUNS]
        self.assertFalse(proof.has_exact_full_tip_ci(REPOSITORY["full_name"], PULL, "d" * 40, self.read))
        self.job(proof.MACOS)["conclusion"] = "skipped"
        self.assertFalse(proof.has_exact_full_tip_ci(REPOSITORY["full_name"], PULL, MERGE, self.read))

    def test_direct_tip_evidence_is_rechecked_when_the_same_run_starts_a_rerun(self):
        repository = REPOSITORY["full_name"]
        self.assertTrue(proof.has_exact_full_tip_ci(repository, PULL, MERGE, self.read))
        self.assertTrue(proof.has_exact_full_tip_ci(repository, PULL, MERGE, self.read))
        # The inventory still shows attempt one while the run itself advances.
        self.extra[PRIOR] = {**self.run, "run_attempt": 2, "status": "in_progress", "conclusion": None}
        self.assertFalse(proof.has_exact_full_tip_ci(repository, PULL, MERGE, self.read))
        self.assertEqual(self.calls, [RUNS, ARTIFACTS, JOBS, PRIOR] * 3)

    def test_macos_only_when_another_family_failed(self):
        self.run["conclusion"] = "failure"
        self.job("Packaged qualification")["conclusion"] = "failure"
        self.assertEqual(self.evaluate(), (False, True))

    def test_no_reads_for_current_retry_protected_base_push_or_fork(self):
        for name, value in (("GITHUB_RUN_ATTEMPT", "2"), ("GITHUB_EVENT_NAME", "push")):
            with self.subTest(name=name), patch.dict(self.env, {name: value}):
                self.assertEqual(self.evaluate(), (False, False))
        for ref in ("main", "develop", "Main", "DEVELOP", "DeVeLoP"):
            with self.subTest(ref=ref):
                self.event["pull_request"]["base"]["ref"] = ref
                self.assertEqual(self.evaluate(), (False, False))
        self.event["pull_request"]["base"]["ref"] = "stack/parent"
        self.event["pull_request"]["head"]["repo"] = {"id": 102, "full_name": "example/fork"}
        self.assertEqual(self.evaluate(), (False, False))
        self.assertEqual(self.calls, [])

    def test_old_base_different_pr_or_workflow_never_reaches_artifacts(self):
        cases = [
            {"pull_requests": [{**PULL, "base": {**BASE, "sha": "d" * 40}}]},
            {"pull_requests": [{**PULL, "base": {**BASE, "ref": "stack/other"}}]},
            {"pull_requests": [{**PULL, "number": 9}]},
            {"pull_requests": []},
            {"path": ".github/workflows/other.yml"},
            {"id": 91},
            {"run_attempt": 2},
            {"status": "in_progress", "conclusion": None},
        ]
        original = self.run.copy()
        for changes in cases:
            with self.subTest(changes=changes):
                self.run = {**original, **changes}
                self.calls.clear()
                self.assertEqual(self.evaluate(), (False, False))
                self.assertEqual(self.calls, [RUNS])

    def test_merge_artifact_expiration_duplicate_and_attachment_are_checked(self):
        original = copy.deepcopy(self.artifacts)
        for mutate in (
            lambda artifacts: artifacts[1].update(name=f"fc-macos-{'e' * 40}-1"),
            lambda artifacts: artifacts[1].update(expired=True),
            lambda artifacts: artifacts.append({**artifacts[1], "id": 203}),
            lambda artifacts: artifacts[1]["workflow_run"].update(id=78),
        ):
            with self.subTest(mutate=mutate):
                self.artifacts = copy.deepcopy(original)
                mutate(self.artifacts)
                self.assertEqual(self.evaluate(), (False, False))

    def test_reuse_chain_or_missing_current_job_cannot_prove_heavy(self):
        self.job("validate")["steps"][0]["conclusion"] = "skipped"
        self.assertEqual(self.evaluate(), (False, True))
        self.job("validate")["steps"][0]["conclusion"] = "success"
        self.job("Go race (11)")["run_attempt"] = 2
        self.assertEqual(self.evaluate(), (False, True))
        self.job("Go race (11)")["run_attempt"] = 1
        self.job(proof.MACOS)["steps"] = []
        self.assertEqual(self.evaluate(), (False, False))

    def test_reused_intermediate_run_can_find_older_direct_proof(self):
        self.env["GITHUB_RUN_ID"] = "92"
        self.extra[RUNS] = complete("workflow_runs", [self.run, {**self.run, "id": 91}])
        self.extra[f"{API}/runs/91/artifacts?per_page=100"] = complete("artifacts", [])
        self.assertEqual(self.evaluate(), (True, True))

    def test_changed_attempt_on_final_read_revokes_proof(self):
        self.extra[PRIOR] = {**self.run, "run_attempt": 2}
        self.assertEqual(self.evaluate(), (False, False))

    def test_develop_full_proof_requires_the_develop_selector_and_container(self):
        self.env["FC_CI_DEVELOPMENT"] = "true"
        self.assertEqual(self.evaluate(), (False, True))
        self.job("Select checks")["name"] = "Select development checks"
        self.jobs.append({**self.job("Packaged qualification"), "id": 400, "name": "Container runtime"})
        self.assertEqual(self.evaluate(), (True, True))

    def test_cli_fails_closed_on_malformed_truncated_and_unavailable_provider_evidence(self):
        self.event_file.write_text(json.dumps(self.event), encoding="utf-8")
        errors = [
            ({"total_count": 2, "workflow_runs": [self.run]}, "ValueError"),
            (complete("workflow_runs", [{**self.run, "pull_requests": [{**PULL, "base": {}}]}]), "KeyError"),
            (subprocess.TimeoutExpired("gh", 8, output="private provider diagnostic"), "TimeoutExpired"),
        ]
        for result, name in errors:
            with self.subTest(result=result), patch.dict(proof.os.environ, self.env, clear=True):
                with patch.object(proof.subprocess, "run") as process, patch("builtins.print") as output:
                    if isinstance(result, Exception):
                        process.side_effect = result
                    else:
                        process.return_value = subprocess.CompletedProcess([], 0, json.dumps(result).encode())
                    proof.main()
                self.assertEqual([call.args for call in output.call_args_list], [
                    (f"Exact CI proof lookup failed: {name}; running normal checks.",),
                    ("heavy=false",), ("macos=false",),
                ])
                self.assertEqual(output.call_args_list[0].kwargs, {"file": proof.sys.stderr})
                self.assertEqual(output.call_args_list[1].kwargs, {})
                self.assertEqual(output.call_args_list[2].kwargs, {})
                self.assertEqual(process.call_args.args[0], ["gh", "api", "--method", "GET", RUNS])

    def test_cli_exact_comparison_mismatch_silently_returns_no_proof(self):
        self.event_file.write_text(json.dumps(self.event), encoding="utf-8")
        mismatch = {**self.run, "path": ".github/workflows/other.yml"}
        payload = json.dumps(complete("workflow_runs", [mismatch])).encode()
        with patch.dict(proof.os.environ, self.env, clear=True):
            with patch.object(proof.subprocess, "run", return_value=subprocess.CompletedProcess([], 0, payload)):
                with patch("builtins.print") as output:
                    proof.main()
        self.assertEqual([call.args for call in output.call_args_list], [("heavy=false",), ("macos=false",)])
        self.assertTrue(all(not call.kwargs for call in output.call_args_list))

    def test_cli_empty_run_inventory_silently_returns_no_proof(self):
        self.event_file.write_text(json.dumps(self.event), encoding="utf-8")
        payload = json.dumps(complete("workflow_runs", [])).encode()
        with patch.dict(proof.os.environ, self.env, clear=True):
            with patch.object(proof.subprocess, "run", return_value=subprocess.CompletedProcess([], 0, payload)):
                with patch("builtins.print") as output:
                    proof.main()
        self.assertEqual([call.args for call in output.call_args_list], [("heavy=false",), ("macos=false",)])
        self.assertTrue(all(not call.kwargs for call in output.call_args_list))


if __name__ == "__main__":
    sys.exit(unittest.main())
