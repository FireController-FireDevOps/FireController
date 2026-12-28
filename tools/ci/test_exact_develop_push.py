from contextlib import redirect_stdout, redirect_stderr
import importlib.util
from io import StringIO
from pathlib import Path
import unittest
from unittest.mock import patch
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
    def evaluate(self, runs, jobs, expected, repeat=None, direct=None):
        calls = []
        def read(endpoint):
            calls.append(endpoint)
            if endpoint.endswith("/actions/runs/201"):
                return max(runs, key=lambda item: item["run_number"]) if direct is None else direct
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

    def test_attempt_scoped_verdict_allows_omitted_attempt_not_conflicting_values(self):
        without = job()
        del without["run_attempt"]
        self.evaluate([run(201, 8)], [without], True)
        for bad in (None, True, 1, 3, "2"):
            self.evaluate([run(201, 8)], [job(run_attempt=bad)], False)

    def test_newest_verdict_is_stable_across_job_read(self):
        original = [run(201, 8)]
        for repeat in (
            [], [run(201, 8, run_attempt=3)], [run(201, 8, status="queued")],
            [run(201, 8, conclusion="cancelled")], [run(201, 8), run(202, 9)],
        ):
            self.evaluate(original, [job()], False, repeat=repeat)

    def test_stale_inventory_cannot_hide_a_direct_run_rerun(self):
        original = run(201, 8)
        for changes in (
            {"run_attempt": 3, "status": "queued", "conclusion": None},
            {"run_attempt": 3, "status": "in_progress", "conclusion": None},
            {"run_attempt": 3, "status": "completed", "conclusion": "success"},
            {"head_sha": "b" * 40}, {"id": 202}, {"run_number": 9},
            {"head_branch": "main"}, {"workflow_id": 1},
            {"head_repository": {"id": 1, "full_name": "fork/repo"}},
        ):
            self.evaluate([original], [job()], False, direct=dict(original, **changes))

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


class DevelopReuse(unittest.TestCase):
    def setUp(self):
        self.env = {
            "GITHUB_EVENT_NAME": "push", "GITHUB_REF": "refs/heads/develop", "GH_TOKEN": "fixture",
            "GITHUB_RUN_ID": "202", "GITHUB_RUN_NUMBER": "9", "GITHUB_RUN_ATTEMPT": "1",
            "GITHUB_SHA": SHA, "GITHUB_WORKFLOW_SHA": SHA,
            "GITHUB_REPOSITORY": proof.CANONICAL_REPOSITORY,
            "GITHUB_REPOSITORY_ID": str(proof.CANONICAL_REPOSITORY_ID),
        }
        self.candidate = run(201, 8, head_branch="claude/batch-test-7", run_attempt=1, path=proof.WORKFLOW)
        self.direct = self.candidate.copy()
        self.runs = [self.candidate, run(202, 9, status="in_progress", conclusion=None)]
        self.repeat = self.runs
        self.jobs = [job(id=i, name=name, run_attempt=1) for i, name in enumerate(
            [*sorted(proof.BATCH_JOBS), proof.MACOS, "validate"], 1)]
        self.upload = {"name": proof.FULL_PROOF_STEP, "status": "completed", "conclusion": "success"}
        self.jobs[-1]["steps"] = [self.upload]
        self.jobs.append(job(id=20, name="Publish tested container", run_attempt=1, conclusion="skipped"))
        self.artifact = {"size_in_bytes": 200, "expires_at": "2099-01-01T00:00:00Z",
                         "id": 50, "name": f"fc-full-ci-{SHA}-1", "expired": False,
                         "workflow_run": {"id": 201, "head_branch": self.candidate["head_branch"], "head_sha": SHA, "repository_id": OWNER["id"],
                                          "head_repository_id": OWNER["id"]}}
        self.artifacts = [self.artifact]

    def evaluate(self, reuse=False):
        prefix = f"repos/{proof.CANONICAL_REPOSITORY}/actions"
        endpoint = f"{prefix}/runs/201"
        inventories = iter([self.runs, self.repeat])

        def read(url):
            if url == endpoint:
                return self.direct
            if url == f"{prefix}/workflows/{proof.CANONICAL_CI_WORKFLOW_ID}/runs?event=push&head_sha={SHA}&per_page=100":
                key, rows = "workflow_runs", next(inventories)
            elif url == endpoint + "/attempts/1/jobs?per_page=100":
                key, rows = "jobs", self.jobs
            elif url == endpoint + "/artifacts?per_page=100":
                key, rows = "artifacts", self.artifacts
            else:
                self.fail(url)
            return {key: rows, "total_count": len(rows)}

        out = StringIO()
        with patch.dict(proof.os.environ, self.env, clear=True), patch.object(proof, "github_reader", return_value=read):
            with redirect_stdout(out), redirect_stderr(StringIO()):
                proof.main()
        self.assertEqual(out.getvalue(), "batch_run=201\nheavy=true\nmacos=false\n" if reuse
                         else "heavy=false\nmacos=false\n")

    def test_direct_full_candidate_only(self):
        self.evaluate(True)
        for key, value in (("GITHUB_REF", "refs/heads/main"), ("GITHUB_RUN_ATTEMPT", "2"),
                           ("GITHUB_WORKFLOW_SHA", "b" * 40), ("GITHUB_RUN_ID", "201"),
                           ("GITHUB_RUN_NUMBER", "8"), ("GITHUB_REPOSITORY_ID", "1"), ("GH_TOKEN", "")):
            with self.subTest(key=key), patch.dict(self.env, {key: value}):
                self.evaluate()

    def test_no_job_or_mac_waivers(self):
        for row in self.jobs[:-1]:
            for result in ("skipped", "cancelled", "failure"):
                with self.subTest(name=row["name"], result=result), patch.dict(row, conclusion=result):
                    self.evaluate()
        for change in ({"run_attempt": 2}, {"run_id": 200}, {"head_sha": "b" * 40},
                       {"status": "queued"}, {"name": "unrelated"}):
            with patch.dict(self.jobs[0], change):
                self.evaluate()
        self.jobs.pop(0)
        self.evaluate()

    def test_unusable_proof(self):
        for change in ({"expired": True}, {"size_in_bytes": 0}, {"expires_at": "2020-01-01T00:00:00Z"},
                       {"name": f"fc-full-ci-{SHA}-2"}, {"workflow_run": {"id": 200}}):
            with patch.dict(self.artifact, change):
                self.evaluate()
        with patch.dict(self.upload, conclusion="skipped"):
            self.evaluate()
        self.artifacts.append(dict(self.artifact, id=51))
        self.evaluate()
        self.artifacts = []
        self.evaluate()

    def test_unreadable_proof_and_newer_failure_run_normally(self):
        with patch.object(proof, "complete_items", side_effect=TimeoutError):
            self.evaluate()
        self.runs.append(dict(self.candidate, id=205, run_number=10, conclusion="failure"))
        self.evaluate()

    def test_wrong_or_changing_candidate(self):
        for change in ({"path": "other.yml"}, {"path": proof.WORKFLOW + "@refs/heads/main"},
                       {"workflow_id": 3}, {"run_attempt": 2},
                       {"head_branch": "main"}, {"event": "pull_request"}, {"head_sha": "b" * 40},
                       {"conclusion": "cancelled"}, {"status": "queued"}, {"head_repository": {}}):
            with patch.dict(self.candidate, change), patch.dict(self.direct, change):
                self.evaluate()
        self.repeat = [*self.runs, dict(self.candidate, id=203, run_number=10)]
        self.evaluate()
        self.repeat = self.runs
        self.direct["run_attempt"] = 2
        self.evaluate()


class ExactBatchProof(unittest.TestCase):
    BRANCH = "claude/batch-test-7"
    NO_MAC = {"runner_id": 0, "steps": []}

    def evaluate(self, runs=None, mac=None, validate="success", repeat=None, latest=None, direct=None, **other):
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
                if "filter=all" in endpoint:
                    self.assertIn("/actions/runs/201/jobs?filter=all", endpoint)
                    items = jobs if latest is None else latest
                else:
                    self.assertIn("/actions/runs/201/attempts/2/jobs?", endpoint)
                    items = jobs
                return {"total_count": len(items), "jobs": items}
            if endpoint.endswith("/actions/runs/201"):
                return max((item for item in runs if proof.BATCH_BRANCH.fullmatch(item["head_branch"])),
                           key=lambda item: item["run_number"]) if direct is None else direct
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

    def test_only_a_mac_job_no_machine_took_is_let_through(self):
        for mac in ({"conclusion": "cancelled", **self.NO_MAC}, {"conclusion": "cancelled", "runner_id": None, "steps": []},
                    {"status": "queued", "conclusion": None, **self.NO_MAC}):
            passed, detail = self.evaluate(mac=mac, validate="failure")
            self.assertTrue(passed)
            self.assertIn("without Native smoke (macos-latest)", detail)
        for mac in ({"conclusion": "failure"}, {"conclusion": "cancelled"}, {"conclusion": "timed_out"},
                    {"status": "in_progress", "conclusion": None}, {"conclusion": "skipped", **self.NO_MAC}):
            self.assertFalse(self.evaluate(mac=mac, validate="failure")[0])
        self.assertFalse(self.evaluate(validate="failure")[0])


    def test_newest_run_must_remain_completed_success(self):
        own = run(201, 8, head_branch=self.BRANCH)
        for change in ({"status": "queued"}, {"conclusion": "failure"}, {"run_attempt": 3}):
            self.assertFalse(self.evaluate(repeat=[dict(own, **change)])[0])
        for change in ({"status": "in_progress"}, {"conclusion": "failure"}):
            self.assertFalse(self.evaluate(runs=[dict(own, **change)])[0])

    def test_stale_batch_inventory_cannot_hide_direct_run_rerun(self):
        own = run(201, 8, head_branch=self.BRANCH)
        for changes in (
            {"run_attempt": 3, "status": "queued", "conclusion": None},
            {"run_attempt": 3, "status": "in_progress", "conclusion": None},
            {"run_attempt": 3, "status": "completed", "conclusion": "success"},
            {"head_sha": "b" * 40}, {"id": 202}, {"run_number": 9},
            {"head_branch": "claude/batch-test-other"}, {"workflow_id": 1},
            {"repository": {"id": 1, "full_name": "fork/repo"}},
        ):
            self.assertFalse(self.evaluate([own], direct=dict(own, **changes))[0])

    def test_numbered_batch_jobs_allow_omitted_attempt_fields(self):
        own = run(201, 8, head_branch=self.BRANCH)
        current = [job(id=i, name=name) for i, name in enumerate(sorted(proof.BATCH_JOBS | {proof.MACOS, "validate"}), 1)]
        for item in current:
            del item["run_attempt"]
        calls = []
        def read(endpoint):
            calls.append(endpoint)
            if "/attempts/2/jobs?" in endpoint:
                return {"total_count": len(current), "jobs": current}
            if endpoint.endswith("/actions/runs/201"):
                return own
            return {"total_count": 1, "workflow_runs": [own]}
        self.assertTrue(proof.exact_batch_push(SHA, read)[0])
        self.assertEqual(len(calls), 4)

    def test_failed_only_rerun_uses_effective_successful_jobs_and_current_validate(self):
        own = run(201, 8, head_branch=self.BRANCH)
        prior = [job(id=i, name=name, run_attempt=1)
                 for i, name in enumerate(sorted(proof.BATCH_JOBS), 1)
                 if name not in (proof.MACOS, "validate")]
        current = [job(id=50, name=proof.MACOS), job(id=51, name="validate")]
        latest = prior + current
        # Current job identity is independently bound by its numbered
        # inventory even when the history row omits the attempt field.
        del current[0]["run_attempt"]
        # Older failed records are superseded by the latest attempt for a name.
        latest = latest + [job(id=30, name=proof.MACOS, run_attempt=1, conclusion="failure")]
        def evaluate(numbered, effective, repeat=None, selected_run=own):
            calls = []
            def read(endpoint):
                calls.append(endpoint)
                if f"/attempts/{selected_run['run_attempt']}/jobs?" in endpoint:
                    return {"total_count": len(numbered), "jobs": numbered}
                if "/jobs?filter=all" in endpoint:
                    return {"total_count": len(effective), "jobs": effective}
                if endpoint.endswith("/actions/runs/201"):
                    return selected_run
                selected = selected_run if len(calls) == 1 or repeat is None else repeat
                return {"total_count": 1, "workflow_runs": [selected]}
            result = proof.exact_batch_push(SHA, read)
            return result, calls
        # An older pass cannot fill a gap across a missing attempt.
        gap = [dict(item, run_attempt=3) for item in current]
        with self.assertRaises(ValueError):
            evaluate(gap, prior + gap, selected_run=dict(own, run_attempt=3))
        result, calls = evaluate(current, latest)
        self.assertTrue(result[0], result)
        self.assertEqual(len(calls), 5)
        # No old validate, no missing or failed carried job, and no stale
        # publication when the provider starts a newer attempt.
        self.assertFalse(evaluate(current[:1], latest)[0][0])
        self.assertFalse(evaluate(current, latest[1:])[0][0])
        self.assertFalse(evaluate(current, [dict(latest[0], conclusion="failure")] + latest[1:])[0][0])
        self.assertFalse(evaluate(current, latest, dict(own, run_attempt=3))[0][0])
        for bad in (
            [dict(latest[0], run_id=999)] + latest[1:],
            [dict(latest[0], head_sha="b"*40)] + latest[1:],
            [dict(latest[0], run_attempt=3)] + latest[1:],
            [dict(latest[0], run_attempt=2)] + latest[1:],
            [dict(latest[0], run_attempt=True)] + latest[1:],
            latest + [dict(latest[0], id=99)],
            latest[:-2] + [dict(latest[-2], id=99)] + latest[-1:],
            latest[:-2] + [dict(latest[-2], conclusion="failure")] + latest[-1:],
            latest[:-2] + [dict(latest[-2], run_attempt=1)] + latest[-1:],
            [dict(latest[0], run_attempt=None)] + latest[1:],
        ):
            with self.assertRaises(ValueError):
                evaluate(current, bad)

        # A prior job's newest attempt is authoritative even if an older
        # attempt had the opposite verdict; the current attempt is three.
        third = dict(own, run_attempt=3)
        numbered = [job(id=50, name=proof.MACOS, run_attempt=3), job(id=51, name="validate", run_attempt=3)]
        older = [dict(item) for item in prior]
        index = next(i for i, item in enumerate(older) if item["name"] == "Container runtime")
        old = older[index]
        older[index] = dict(old, conclusion="failure")
        renewed = dict(old, id=60, run_attempt=2, conclusion="success")
        self.assertTrue(evaluate(numbered, older + [renewed] + numbered, selected_run=third)[0][0])
        older[index] = dict(old, conclusion="success")
        renewed["conclusion"] = "failure"
        self.assertFalse(evaluate(numbered, older + [renewed] + numbered, selected_run=third)[0][0])

    def test_missing_retained_attempt_is_bound_only_by_complete_numbered_history(self):
        own = run(201, 8, head_branch=self.BRANCH, run_attempt=3)
        older = [job(id=i, name=name, run_attempt=1)
                 for i, name in enumerate(sorted(proof.BATCH_JOBS), 1)
                 if name not in (proof.MACOS, "validate")]
        older += [job(id=40, name=proof.MACOS, run_attempt=1, conclusion="failure")]
        second = [job(id=50, name="Container runtime", run_attempt=2)]
        current = [job(id=60, name=proof.MACOS, run_attempt=3), job(id=61, name="validate", run_attempt=3)]
        without_attempt = lambda item: {k:v for k,v in item.items() if k != "run_attempt"}
        history = [without_attempt(item) for item in older + second + current]

        def evaluate(rows=history, first=older, later=second, direct=own, first_count=None, selected=own):
            calls = []
            def read(endpoint):
                calls.append(endpoint)
                if "/attempts/1/jobs?" in endpoint:
                    return {"total_count": len(first) if first_count is None else first_count, "jobs": first}
                if "/attempts/2/jobs?" in endpoint:
                    return {"total_count": len(later), "jobs": later}
                if f"/attempts/{selected['run_attempt']}/jobs?" in endpoint:
                    return {"total_count": len(current), "jobs": [dict(item,run_attempt=selected['run_attempt']) for item in current]}
                if "/jobs?filter=all" in endpoint:
                    return {"total_count": len(rows), "jobs": rows}
                if endpoint.endswith("/actions/runs/201"):
                    return direct
                return {"total_count": 1, "workflow_runs": [selected]}
            return proof.exact_batch_push(SHA, read), calls

        result, calls = evaluate(first=[without_attempt(item) for item in older], later=[without_attempt(item) for item in second])
        self.assertTrue(result[0], result)
        self.assertEqual(len(calls), 7)  # newest, current jobs, all history, prior 1/2 jobs, final newest/direct
        self.assertFalse(evaluate(direct=dict(own,run_attempt=4))[0][0])
        # The most recent numbered occurrence of a carried job is what counts.
        failed = dict(second[0], conclusion="failure")
        failed_history = [without_attempt(failed) if item["id"] == failed["id"] else item for item in history]
        self.assertFalse(evaluate(rows=failed_history, later=[failed])[0][0])
        for changes in (
            {"first_count": len(older)+1},  # partial numbered inventory
            {"first": older[1:]},  # omission from numbered history
            {"rows": history[1:]},  # omission from filter=all history
            {"first": [dict(older[0],head_sha="b"*40)] + older[1:]},
            {"later": [dict(second[0],id=older[0]["id"])]},
            {"later": [dict(second[0],conclusion="failure")]},
            {"rows": [dict(history[0],run_attempt=2)] + history[1:]},
            {"rows": [dict(history[0],run_attempt=None)] + history[1:]},
            {"selected": dict(own,run_attempt=101)},
        ):
            with self.subTest(changes=changes), self.assertRaises(ValueError):
                evaluate(**changes)

    def test_jobs_must_belong_to_exact_attempt_and_complete(self):
        self.assertFalse(self.evaluate(Container_runtime={"status": "in_progress"})[0])
        with self.assertRaises(ValueError):
            self.evaluate(Container_runtime={"run_attempt": 1})



if __name__ == "__main__":
    unittest.main()
