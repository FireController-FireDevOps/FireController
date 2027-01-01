#!/usr/bin/env python3
"""Find direct GitHub Actions proof for an immutable PR comparison or batch commit."""

from datetime import datetime, timezone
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


def same_push_run(selected, current):
    """Whether two reads show one run, at one attempt, in one state."""
    return (
        all(identifier(current[key]) for key in ("id", "run_number", "run_attempt"))
        and all(current[key] == selected[key] for key in (
            "id", "run_number", "run_attempt", "event", "head_branch",
            "head_sha", "workflow_id", "status", "conclusion",
        ))
        and current["path"].partition("@")[0] == WORKFLOW
        and all(
            current[key]["id"] == CANONICAL_REPOSITORY_ID
            and current[key]["full_name"].lower() == CANONICAL_REPOSITORY.lower()
            for key in ("repository", "head_repository")
        )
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
        if run["status"] != "completed" or run["conclusion"] != "success":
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
    if len(verdicts) != 1 or not exact_job_owner(verdicts[0], run_id, source, attempt) or not all(
        verdicts[0][key] == expected for key, expected in (
            ("status", "completed"), ("conclusion", "success"),
        )
    ):
        return False
    confirmed = newest_completed()
    if confirmed is None or not same_push_run(run, confirmed):
        return False
    # An independently scoped run read catches a rerun that has not yet
    # appeared in the workflow inventory.
    return same_push_run(run, read(f"{repo}/actions/runs/{run_id}"))


def exact_job_owner(job, run_id, source, attempt, *, retained=False):
    """The numbered endpoint binds an attempt even if a job omits run_attempt."""
    if not identifier(job["run_id"]) or job["run_id"] != run_id or job["head_sha"] != source:
        return False
    if "run_attempt" not in job:
        return True
    observed = job["run_attempt"]
    return identifier(observed) and (observed <= attempt if retained else observed == attempt)


def exact_job_inventory(response, run_id, source, attempt, *, retained=False):
    jobs = complete_items(response, "jobs")
    by_name = {job["name"]: job for job in jobs}
    if (len(by_name) != len(jobs) or any(
            not isinstance(name, str) or not name
            or not exact_job_owner(job, run_id, source, attempt, retained=retained)
            for name, job in by_name.items())):
        raise ValueError("ambiguous GitHub jobs")
    return by_name


def bind_numbered_job_history(read, endpoint, run_id, source, attempt, current, history):
    """Bind omitted historical attempt fields only with exact earlier endpoints.

    The already bounded all-jobs inventory and every numbered inventory must
    agree in both directions. No job gains an attempt from list position or
    mere absence from the newest numbered attempt. Limit the extra fanout as
    well as the shared per-operation read deadline.
    """
    if attempt > 100:
        raise ValueError("numbered job history exceeds evidence budget")
    all_rows = {job["id"]: job for job in history}
    owners = {}
    for number in range(1, attempt + 1):
        numbered = current if number == attempt else exact_job_inventory(
            read(f"{endpoint}/attempts/{number}/jobs?per_page=100"), run_id, source, number)
        for name, row in numbered.items():
            job_id = row["id"]
            historical = all_rows.get(job_id)
            if (job_id in owners or historical is None or historical["name"] != name
                    or not exact_job_owner(historical, run_id, source, number)
                    or any(historical[key] != row[key] for key in ("status", "conclusion"))):
                raise ValueError("job history contradicts the numbered attempt")
            owners[job_id] = number
    if set(owners) != set(all_rows):
        raise ValueError("job history lacks exact numbered attempt identity")
    return owners


# The workflow's single '*' matches zero or more non-slash characters.
# With this fixed prefix, Git's remaining ref restrictions are on the suffix:
# forbidden characters, '..', '@{', and a terminal dot or '.lock'.
BATCH_BRANCH = re.compile(r"claude/batch-test-(?!.*(?:\.\.|@\{))[^/\x00-\x20\x7f~^:?*\[\\]*(?<!\.)(?<!\.lock)")
BATCH_JOBS = frozenset((
    "Select development checks", "Source and browser checks", "Packaged qualification", "Container runtime",
    "Native smoke (windows-latest)", *(f"Go race ({shard})" for shard in range(12)),
))


def newest_batch_run(source, read):
    repo = f"repos/{CANONICAL_REPOSITORY}/actions"
    runs = [run for run in complete_items(read(
        f"{repo}/workflows/{CANONICAL_CI_WORKFLOW_ID}/runs?event=push&head_sha={source}&per_page=100"
    ), "workflow_runs") if BATCH_BRANCH.fullmatch(run["head_branch"] or "")]
    if not runs:
        return None
    for run in runs:
        if (run["event"] != "push" or run["head_sha"] != source or run["workflow_id"] != CANONICAL_CI_WORKFLOW_ID
                or run["path"].partition("@")[0] != WORKFLOW
                or not identifier(run["run_number"]) or not identifier(run["run_attempt"])
                or any(run[key]["id"] != CANONICAL_REPOSITORY_ID
                       or run[key]["full_name"].lower() != CANONICAL_REPOSITORY.lower()
                       for key in ("repository", "head_repository"))):
            raise ValueError("unexpected GitHub run")
    if len({run["run_number"] for run in runs}) != len(runs):
        raise ValueError("ambiguous GitHub run number")
    return max(runs, key=lambda item: item["run_number"])


def exact_batch_push(source, read):
    """Judge a release candidate by its newest claude/batch-test-* push run: (passed, what to tell the deployer).

    Every job must have passed, except that hosted Macs are scarce: a Mac job no
    machine has taken doesn't hold the release up. One that ran must have passed."""
    if not sha(source):
        return False, "not a full commit SHA"
    repo = f"repos/{CANONICAL_REPOSITORY}/actions"

    run = newest_batch_run(source, read)
    if run is None:
        return False, "no claude/batch-test-* push run for this commit; push exactly this commit to one"
    run_id, attempt = run["id"], run["run_attempt"]
    endpoint = f"{repo}/runs/{run_id}"
    by_name = exact_job_inventory(
        read(f"{endpoint}/attempts/{attempt}/jobs?per_page=100"), run_id, source, attempt)
    # The numbered attempt must supply its own verdict. Only an unclaimed
    # Mac job on this attempt may leave the verdict outstanding.
    mac = by_name.get(MACOS)
    unclaimed = mac is not None and mac.get("runner_id", -1) in (None, 0) and mac.get("steps") == [] and (
        mac["status"] in ("queued", "waiting", "pending") or mac["conclusion"] == "cancelled")
    verdict = by_name.get("validate")
    if not unclaimed:
        if run["status"] != "completed" or run["conclusion"] != "success":
            return False, "not green in run %s: run is not a completed success" % run_id
        if verdict is None or verdict["status"] != "completed" or verdict["conclusion"] != "success":
            return False, "not green in run %s: validate" % run_id
    required = BATCH_JOBS if unclaimed else BATCH_JOBS | {MACOS, "validate"}
    if attempt > 1 and required - set(by_name):
        # A failed-only rerun may leave successful jobs in earlier attempts.
        # Read the bounded full run inventory (not filter=latest, which can
        # describe only the most recent execution). Reconcile current rows
        # against the numbered attempt and choose the highest attempt per
        # job name, never an arbitrary prior success.
        history = complete_items(
            read(f"{endpoint}/jobs?filter=all&per_page=100"), "jobs")
        current_ids = {job["id"]: name for name, job in by_name.items()}
        numbered_owners = {}
        if any(job["id"] not in current_ids and "run_attempt" not in job for job in history):
            numbered_owners = bind_numbered_job_history(read, endpoint, run_id, source, attempt, by_name, history)
        seen_current = set()
        seen_name_attempt = set()
        latest = {}
        for job in history:
            name = job["name"]
            if (not isinstance(name, str) or not name
                    or not exact_job_owner(job, run_id, source, attempt, retained=True)):
                raise ValueError("ambiguous GitHub jobs")
            if job["id"] in current_ids:
                current = by_name[current_ids[job["id"]]]
                if (name != current["name"] or not exact_job_owner(job, run_id, source, attempt)
                        or any(job[key] != current[key] for key in ("status", "conclusion"))):
                    raise ValueError("job history contradicts the numbered attempt")
                observed = attempt  # current endpoint authoritatively binds omission
                seen_current.add(job["id"])
            else:
                # For older rows, explicit positive identity is accepted.
                # Omission is only resolved by a complete numbered witness;
                # explicit null or malformed values are never inferred.
                observed = job.get("run_attempt", numbered_owners.get(job["id"]))
                if not identifier(observed) or observed >= attempt:
                    raise ValueError("job history contradicts the numbered attempt")
            if (name, observed) in seen_name_attempt:
                raise ValueError("ambiguous GitHub jobs")
            seen_name_attempt.add((name, observed))
            if name not in latest or observed > latest[name][0]:
                latest[name] = (observed, job)
        if seen_current != set(current_ids):
            raise ValueError("job history omits current numbered jobs")
        # Every observed attempt is in [1, attempt]. A missing number could
        # hide a newer failure for a job we are about to carry forward.
        if len(history) > len(by_name) and len({number for _, number in seen_name_attempt}) != attempt:
            raise ValueError("incomplete job attempt history")
        by_name = {name: pair[1] for name, pair in latest.items()}
    by_name.pop("Publish tested container", None)
    red = sorted({name for name, job in by_name.items()
                  if job["status"] != "completed" or job["conclusion"] != "success"} | (required - set(by_name)))
    if unclaimed:
        red = [name for name in red if name not in (MACOS, "validate")]
    if red:
        return False, "not green in run %s: %s" % (run["id"], ", ".join(red))
    confirmed = newest_batch_run(source, read)
    if (confirmed is None or not same_push_run(run, confirmed)
            or not same_push_run(run, read(endpoint))):
        return False, "the run changed; try again"
    return True, "run %s passed%s" % (run["id"], "; let through without %s: no Mac was free" % MACOS if unclaimed else "")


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


def has_artifact(artifacts, name, run, repository_id, *, batch=False):
    matches = [artifact for artifact in artifacts if artifact["name"] == name]
    if len(matches) != 1 or matches[0]["expired"] is not False:
        return False
    # The list is scoped to this run. When GitHub also returns attachment
    # metadata, require it to agree with the scope and the selected run.
    attachment = matches[0].get("workflow_run")
    if batch:
        expires = datetime.strptime(matches[0]["expires_at"], "%Y-%m-%dT%H:%M:%SZ").replace(tzinfo=timezone.utc)
        if (not identifier(matches[0]["size_in_bytes"]) or expires <= datetime.now(timezone.utc)
                or not attachment or attachment["head_branch"] != run["head_branch"]):
            return False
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
        full and macos and successful_job(jobs, "stack-validate", run_id, FULL_PROOF_STEP)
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


def batch_reuse_run(env, read):
    """A direct full push only. The deploy gate's Mac waiver and rerun carry never apply."""
    source = env.get("GITHUB_SHA")
    if (env.get("GITHUB_EVENT_NAME") != "push" or env.get("GITHUB_REF") != "refs/heads/develop"
            or env.get("GITHUB_RUN_ATTEMPT") != "1" or not env.get("GH_TOKEN")
            or env.get("GITHUB_REPOSITORY", "").lower() != CANONICAL_REPOSITORY.lower()
            or env.get("GITHUB_REPOSITORY_ID") != str(CANONICAL_REPOSITORY_ID)
            or not sha(source) or env.get("GITHUB_WORKFLOW_SHA") != source):
        return None
    run = newest_batch_run(source, read)
    if (not run or run["run_attempt"] != 1 or run["status"] != "completed" or run["conclusion"] != "success"
            or run["path"] not in (WORKFLOW, f"{WORKFLOW}@refs/heads/{run['head_branch']}")
            or run["id"] >= int(env["GITHUB_RUN_ID"]) or run["run_number"] >= int(env["GITHUB_RUN_NUMBER"])):
        return None

    run_id = run["id"]
    endpoint = f"repos/{CANONICAL_REPOSITORY}/actions/runs/{run_id}"
    artifacts = complete_items(read(f"{endpoint}/artifacts?per_page=100"), "artifacts")
    if not has_artifact(artifacts, f"fc-full-ci-{source}-1", run, CANONICAL_REPOSITORY_ID, batch=True):
        return None
    jobs = exact_job_inventory(read(f"{endpoint}/attempts/1/jobs?per_page=100"), run_id, source, 1)
    # Publication runs only on develop and main. No other job may be skipped.
    publish = jobs.pop("Publish tested container", None)
    if publish and (publish["status"] != "completed" or publish["conclusion"] != "skipped"):
        return None
    if (jobs.keys() != BATCH_JOBS | {MACOS, "validate"}
            or any(job["status"] != "completed" or job["conclusion"] != "success" for job in jobs.values())
            or not successful_job(jobs.values(), "validate", run_id, FULL_PROOF_STEP)):
        return None
    confirmed = newest_batch_run(source, read)
    if not confirmed or not same_push_run(run, confirmed) or confirmed["path"] != run["path"]:
        return None
    direct = read(endpoint)
    if not same_push_run(run, direct) or direct["path"] != run["path"]:
        return None
    return run_id


def main():
    try:
        read = github_reader()
        batch = batch_reuse_run(os.environ, read)
        if batch:
            print(f"batch_run={batch}")
            heavy, macos = True, False
        else:
            heavy, macos = find_proof(os.environ, read)
    except (OSError, ValueError, KeyError, TypeError, AttributeError, subprocess.SubprocessError) as error:
        # Exception text can contain provider output or PR metadata.
        print(f"Exact CI proof lookup failed: {type(error).__name__}; running normal checks.", file=sys.stderr)
        heavy, macos = NO_PROOF
    print(f"heavy={str(heavy).lower()}")
    print(f"macos={str(macos).lower()}")


if __name__ == "__main__":
    main()
