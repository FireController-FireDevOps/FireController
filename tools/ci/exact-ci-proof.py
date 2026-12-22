#!/usr/bin/env python3
"""Find direct GitHub Actions proof for the immutable PR comparison."""

import json
import os
from pathlib import Path
import re
import subprocess
import sys
import time


WORKFLOW = ".github/workflows/ci.yml"
MACOS = "Native smoke (macos-latest)"
FULL_PROOF_STEP = "Retain exact full CI proof"
MACOS_PROOF_STEP = "Retain exact macOS proof"
NO_PROOF = (False, False)


def sha(value):
    return isinstance(value, str) and re.fullmatch(r"[0-9a-f]{40}", value) is not None


def identifier(value):
    return type(value) is int and value > 0


def complete_items(response, key):
    items = response[key]
    if (not isinstance(items, list) or type(response["total_count"]) is not int
            or response["total_count"] != len(items) or len(items) > 100):
        raise ValueError("incomplete GitHub inventory")
    ids = [item["id"] for item in items]
    if not all(map(identifier, ids)) or len(set(ids)) != len(ids):
        raise ValueError("ambiguous GitHub object identity")
    return items


def github_reader():
    deadline = time.monotonic() + 30

    def read(endpoint):
        remaining = deadline - time.monotonic()
        if remaining <= 0:
            raise TimeoutError("GitHub read budget exhausted")
        response = subprocess.run(
            ["gh", "api", "--method", "GET", endpoint],
            capture_output=True, check=True, timeout=min(8, remaining),
        ).stdout
        if len(response) > 4 * 1024 * 1024:
            raise ValueError("GitHub response exceeds evidence budget")
        return json.loads(response)

    return read


CANONICAL_REPOSITORY = "FireController-FireDevOps/FireController"
CANONICAL_REPOSITORY_ID = 1418705294
CANONICAL_CI_WORKFLOW_ID = 384212344


def only_macos_unacquired(jobs):
    """Whether every job passed except a macOS smoke GitHub had no machine for.

    GitHub cancels such a job after 15 minutes and fails the whole run, though
    `validate` accepts it. A macOS job that got a machine always counts.
    """
    macos = [job for job in jobs if job["name"] == MACOS]
    return (
        len(macos) == 1 and macos[0]["status"] == "completed" and macos[0]["conclusion"] == "cancelled"
        and macos[0]["steps"] == [] and macos[0]["runner_id"] in (None, 0)
        and all(job["status"] == "completed" and job["conclusion"] in ("success", "skipped")
                for job in jobs if job is not macos[0])
    )


def exact_develop_push_green(source, read):
    """Require a stable newest run and attempt across an exact validate job read."""
    if not sha(source):
        return False
    repo = f"repos/{CANONICAL_REPOSITORY}"
    endpoint = (
        f"{repo}/actions/workflows/{CANONICAL_CI_WORKFLOW_ID}/runs"
        f"?event=push&branch=develop&head_sha={source}&per_page=100"
    )

    def exact(run):
        return (
            run["event"] == "push" and run["head_branch"] == "develop"
            and run["head_sha"] == source and run["workflow_id"] == CANONICAL_CI_WORKFLOW_ID
            and run["path"].partition("@")[0] == WORKFLOW
            and all(
                run[key]["id"] == CANONICAL_REPOSITORY_ID
                and run[key]["full_name"].lower() == CANONICAL_REPOSITORY.lower()
                for key in ("repository", "head_repository")
            )
            and identifier(run["run_number"]) and identifier(run["run_attempt"])
        )

    def newest_completed():
        runs = complete_items(read(endpoint), "workflow_runs")
        if not runs or not all(map(exact, runs)):
            return None
        if len({run["run_number"] for run in runs}) != len(runs):
            return None
        run = max(runs, key=lambda item: item["run_number"])
        if run["status"] != "completed" or run["conclusion"] not in ("success", "failure"):
            return None
        return run

    run = newest_completed()
    if run is None:
        return False
    run_id, attempt = run["id"], run["run_attempt"]
    jobs = complete_items(
        read(f"{repo}/actions/runs/{run_id}/attempts/{attempt}/jobs?per_page=100"), "jobs",
    )
    verdicts = [job for job in jobs if job["name"] == "validate"]
    if len(verdicts) != 1 or not all(
        verdicts[0][key] == expected for key, expected in (
            ("run_id", run_id), ("run_attempt", attempt), ("head_sha", source),
            ("status", "completed"), ("conclusion", "success"),
        )
    ):
        return False
    if run["conclusion"] != "success" and not only_macos_unacquired(jobs):
        return False

    confirmed = newest_completed()
    return confirmed is not None and all(
        confirmed[key] == run[key] for key in ("id", "run_number", "run_attempt", "conclusion")
    )


def matches_comparison(run, repository, repository_id, number, base, head, merge):
    if (run["event"] != "pull_request" or run["path"].partition("@")[0] != WORKFLOW
            or run["head_sha"] not in (head["sha"], merge)
            or run["head_branch"] != head["ref"]
            or not identifier(run["workflow_id"])):
        return False
    for owner in (run["repository"], run["head_repository"]):
        if owner["id"] != repository_id or owner["full_name"].lower() != repository.lower():
            return False
    associations = [pr for pr in run["pull_requests"] if pr["number"] == number]
    if len(associations) != 1:
        return False
    comparison = associations[0]
    return all(
        comparison[side]["repo"]["id"] == repository_id
        and comparison[side]["ref"] == expected["ref"]
        and comparison[side]["sha"] == expected["sha"]
        for side, expected in (("base", base), ("head", head))
    )


def has_artifact(artifacts, name, run, repository_id):
    matches = [artifact for artifact in artifacts if artifact["name"] == name]
    if len(matches) != 1 or matches[0]["expired"] is not False:
        return False
    # The list is scoped to this run. When GitHub also returns attachment
    # metadata, require it to agree with the scope and the selected run.
    attachment = matches[0].get("workflow_run")
    return "workflow_run" not in matches[0] or (
        attachment["id"] == run["id"]
        and attachment["repository_id"] == repository_id
        and attachment["head_repository_id"] == repository_id
        and attachment["head_sha"] == run["head_sha"]
    )


def successful_job(jobs, name, run_id, step=None):
    matches = [job for job in jobs if job["name"] == name]
    if len(matches) != 1:
        return False
    job = matches[0]
    if (job["run_id"] != run_id or job.get("run_attempt", 1) != 1
            or job["status"] != "completed" or job["conclusion"] != "success"):
        return False
    if step is None:
        return True
    steps = [entry for entry in job["steps"] if entry["name"] == step]
    return len(steps) == 1 and steps[0]["status"] == "completed" and steps[0]["conclusion"] == "success"


def predecessor_proof(read, endpoint, run, repository_id, merge, development):
    artifacts = complete_items(read(f"{endpoint}/artifacts?per_page=100"), "artifacts")
    full = run["conclusion"] == "success" and has_artifact(
        artifacts, f"fc-full-ci-{merge}-1", run, repository_id,
    )
    macos = has_artifact(artifacts, f"fc-macos-{merge}-1", run, repository_id)
    if not (full or macos):
        return NO_PROOF
    jobs = complete_items(read(f"{endpoint}/attempts/1/jobs?per_page=100"), "jobs")
    run_id = run["id"]
    full_jobs = [
        "Select development checks" if development else "Select checks",
        "Source and browser checks", "Packaged qualification", "Native smoke (windows-latest)",
        *(f"Go race ({shard})" for shard in range(12)),
    ]
    if development:
        full_jobs.append("Container runtime")
    native_pass = successful_job(jobs, MACOS, run_id, MACOS_PROOF_STEP)
    macos = macos and native_pass
    full = (
        full and macos and successful_job(jobs, "validate", run_id, FULL_PROOF_STEP)
        and all(successful_job(jobs, name, run_id) for name in full_jobs)
    )
    return full, macos


def find_proof(env, read):
    if (env.get("GITHUB_EVENT_NAME") != "pull_request" or env.get("GITHUB_RUN_ATTEMPT") != "1"
            or not env.get("GH_TOKEN")):
        return NO_PROOF
    repository = env["GITHUB_REPOSITORY"]
    merge = env["GITHUB_SHA"]
    current_run_id = int(env["GITHUB_RUN_ID"])
    if not re.fullmatch(r"[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+", repository) or not sha(merge) or current_run_id < 1:
        return NO_PROOF

    event = json.loads(Path(env["GITHUB_EVENT_PATH"]).read_text(encoding="utf-8"))
    number = event["number"]
    pull = event["pull_request"]
    repository_id = event["repository"]["id"]
    base, head = pull["base"], pull["head"]
    if (not identifier(repository_id) or not identifier(number) or pull["number"] != number
            or env["GITHUB_REF"] != f"refs/pull/{number}/merge"
            or not base["ref"] or base["ref"].lower() in ("main", "develop") or not head["ref"]
            or not sha(base["sha"]) or not sha(head["sha"])
            or event["repository"]["full_name"].lower() != repository.lower()
            or any(side["repo"]["id"] != repository_id or side["repo"]["full_name"].lower() != repository.lower()
                   for side in (base, head))):
        return NO_PROOF

    repo = f"repos/{repository}/actions"
    # The run inventory may associate a PR run with its head SHA; the exact
    # merge SHA is established independently by the artifact name and job.
    runs = complete_items(read(
        f"{repo}/workflows/ci.yml/runs?event=pull_request&head_sha={head['sha']}&per_page=100"
    ), "workflow_runs")
    predecessors = [run for run in runs if run["id"] < current_run_id
                    and matches_comparison(run, repository, repository_id, number, base, head, merge)]
    for run in sorted(predecessors, key=lambda run: run["id"], reverse=True)[:5]:
        if run["status"] != "completed" or run["conclusion"] not in ("success", "failure"):
            return NO_PROOF
        if type(run["run_attempt"]) is not int or run["run_attempt"] != 1:
            return NO_PROOF
        endpoint = f"{repo}/runs/{run['id']}"
        proof = predecessor_proof(read, endpoint, run, repository_id, merge,
                                  env.get("FC_CI_DEVELOPMENT") == "true")
        if any(proof):
            current = read(endpoint)
            if (not matches_comparison(current, repository, repository_id, number, base, head, merge)
                    or any(current[field] != run[field] for field in (
                        "id", "workflow_id", "head_sha", "run_attempt", "status", "conclusion",
                    ))):
                return NO_PROOF
            return proof
        if run["conclusion"] == "failure":
            return NO_PROOF
    return NO_PROOF


def main():
    try:
        heavy, macos = find_proof(os.environ, github_reader())
    except (OSError, ValueError, KeyError, TypeError, AttributeError, subprocess.SubprocessError) as error:
        # Exception text can contain provider output or PR metadata.
        print(f"Exact CI proof lookup failed: {type(error).__name__}; running normal checks.", file=sys.stderr)
        heavy, macos = NO_PROOF
    print(f"heavy={str(heavy).lower()}")
    print(f"macos={str(macos).lower()}")


if __name__ == "__main__":
    main()
