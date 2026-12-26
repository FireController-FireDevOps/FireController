#!/usr/bin/env python3
"""Rerun a CI run that failed only because GitHub never gave a native smoke job a runner.

GitHub sometimes runs out of hosted runners of one kind (macOS arm64 most
often) and cancels a queued job with "The job was not acquired by Runner of
type hosted even after multiple attempts". The job then has no runner and no
steps, and validate fails because a required job did not pass. Nothing about
the change was tested or found wrong, so the failed jobs are rerun, at most
MAX_RERUNS times per run, and only while the run's commit is still current.
Any other failure is left alone, and validate still decides the result.
"""
from __future__ import annotations

import argparse
import json
import re
import subprocess
import sys

MAX_RERUNS = 2
NATIVE_SMOKE = 'Native smoke ('
GATES = ('validate', 'stack-validate')
PASSED = ('success', 'skipped', 'neutral')


def gh(*args: str) -> object:
    out = subprocess.run(['gh', 'api', *args], check=True, capture_output=True, text=True).stdout
    return json.loads(out) if out.strip() else None


def never_started(job: dict) -> bool:
    """A native smoke job GitHub cancelled before any runner took it."""
    return (
        job.get('name', '').startswith(NATIVE_SMOKE)
        and job.get('conclusion') == 'cancelled'
        and job.get('status') == 'completed'
        and 'runner_id' in job and (job['runner_id'] is None or type(job['runner_id']) is int and job['runner_id'] == 0)
        and job.get('runner_name') in (None, '')
        and job.get('steps') == []
    )


def decide(run: dict, jobs: list[dict], current) -> tuple[bool, str]:
    """current() reads whether the run's commit is still current; it runs last."""
    if run.get('event') not in ('push', 'pull_request') or run.get('status') != 'completed' or run.get('conclusion') != 'failure':
        return False, 'not a failed push or pull_request run'
    if type(run.get('run_attempt')) is not int or not 1 <= run['run_attempt'] <= MAX_RERUNS:
        return False, f'invalid attempt or already rerun {MAX_RERUNS} times'
    failed = [j for j in jobs if j.get('conclusion') not in PASSED]
    lost = [j for j in failed if never_started(j)]
    if not lost:
        return False, 'no native smoke job was left without a runner'
    other = [j['name'] for j in failed if j not in lost and j.get('name') not in GATES]
    if other:
        return False, 'other jobs failed: ' + ', '.join(sorted(other))
    if not current():
        return False, "the run's commit is no longer current"
    return True, 'no runner for ' + ', '.join(sorted(j['name'] for j in lost))


def only_macos_lost(jobs: list[dict]) -> bool:
    """Every native smoke job passed except macOS ones GitHub never gave a runner.

    Ben, 23 Dec 2026: a Mac that never got a machine holds nothing up, and a
    real Mac failure still counts. Validate uses this for its own run.
    """
    native = [j for j in jobs if j.get('name', '').startswith(NATIVE_SMOKE)]
    lost = [j for j in native if never_started(j) and 'macos' in j['name']]
    return (bool(lost) and sum(j.get('name') == 'Native smoke (windows-latest)' for j in native) == 1
            and all(j in lost or (j.get('status') == 'completed' and j.get('conclusion') == 'success') for j in native))


def sha(value) -> bool:
    return isinstance(value, str) and re.fullmatch(r'[0-9a-f]{40}', value) is not None


def same_repository(repository: str, run: dict) -> bool:
    own, head = run.get('repository'), run.get('head_repository')
    return (isinstance(own, dict) and isinstance(head, dict)
            and type(own.get('id')) is int and own['id'] > 0
            and type(head.get('id')) is int and head['id'] == own['id']
            and all(isinstance(item.get('full_name'), str) and item['full_name'].lower() == repository.lower()
                    for item in (own, head)))


def is_current(repository: str, run: dict) -> bool:
    head = run.get('head_sha')
    if not sha(head) or not same_repository(repository, run):
        return False
    if run.get('event') == 'push':
        branch = run.get('head_branch')
        if not isinstance(branch, str) or not branch:
            return False
        ref = gh(f"repos/{repository}/git/ref/heads/{branch}")
        return ref.get('object', {}).get('sha') == head
    if run.get('event') != 'pull_request':
        return False
    pulls = run.get('pull_requests')
    if not isinstance(pulls, list) or len(pulls) != 1:
        return False
    pull = pulls[0]
    if not isinstance(pull, dict) or type(pull.get('number')) is not int or pull['number'] <= 0:
        return False
    repo_id = run['repository']['id']

    def comparison(item):
        if not isinstance(item, dict):
            return None
        result = []
        for key in ('head', 'base'):
            side = item.get(key)
            if (not isinstance(side, dict) or not sha(side.get('sha'))
                    or not isinstance(side.get('ref'), str) or not side['ref']
                    or not isinstance(side.get('repo'), dict)
                    or type(side['repo'].get('id')) is not int or side['repo']['id'] != repo_id):
                return None
            result.append((side['sha'], side['ref']))
        return tuple(result)

    expected = comparison(pull)
    if expected is None or expected[0][0] != head:
        return False
    live = gh(f"repos/{repository}/pulls/{pull['number']}")
    return (live.get('state') == 'open' and live.get('number') == pull['number']
            and comparison(live) == expected)


def attempt_jobs(repository: str, run: dict) -> list[dict]:
    run_id, attempt = run['id'], run['run_attempt']
    response = gh(f'repos/{repository}/actions/runs/{run_id}/attempts/{attempt}/jobs?per_page=100')
    jobs = response.get('jobs')
    if (not isinstance(jobs, list) or type(response.get('total_count')) is not int
            or response['total_count'] != len(jobs) or not 0 < len(jobs) <= 100
            or any(not isinstance(job, dict) or type(job.get('id')) is not int or job['id'] <= 0
                   or job.get('run_id') != run_id or job.get('run_attempt') != attempt
                   or job.get('head_sha') != run['head_sha'] for job in jobs)
            or len({job['id'] for job in jobs}) != len(jobs)):
        raise ValueError('incomplete or ambiguous attempt jobs')
    return jobs


def main(argv: list[str]) -> int:
    parser = argparse.ArgumentParser(description=__doc__.splitlines()[0])
    parser.add_argument('--repository', required=True)
    parser.add_argument('--run', type=int, required=True)
    parser.add_argument('--attempt', type=int, help='with --macos-lost: the attempt to read')
    parser.add_argument('--macos-lost', action='store_true',
                        help='print macos_lost=true|false for this attempt and change nothing')
    args = parser.parse_args(argv)
    if not args.attempt or args.attempt < 1:
        parser.error('--attempt is required for an exact numbered run')
    endpoint = f'repos/{args.repository}/actions/runs/{args.run}'
    run = gh(endpoint)
    if run.get('id') != args.run or run.get('run_attempt') != args.attempt or not same_repository(args.repository, run):
        print('macos_lost=false' if args.macos_lost else f'run {args.run} attempt {args.attempt}: leave (run identity changed)')
        return 0
    if args.macos_lost:
        jobs = attempt_jobs(args.repository, run)
        print(f'macos_lost={str(only_macos_lost(jobs)).lower()}')
        return 0
    if args.attempt > MAX_RERUNS:
        return 0
    jobs = attempt_jobs(args.repository, run)

    def current():
        if not is_current(args.repository, run):
            return False
        final = gh(endpoint)
        return all(final.get(key) == run.get(key) for key in (
            'id', 'run_attempt', 'event', 'status', 'conclusion', 'head_sha',
            'head_branch', 'repository', 'head_repository', 'pull_requests',
        ))

    rerun, reason = decide(run, jobs, current)
    print(f'run {args.run} attempt {args.attempt}: ' + ('rerun' if rerun else 'leave') + f' ({reason})')
    if rerun:
        gh('-X', 'POST', f'repos/{args.repository}/actions/runs/{args.run}/rerun-failed-jobs')

    return 0


if __name__ == '__main__':
    sys.exit(main(sys.argv[1:]))
