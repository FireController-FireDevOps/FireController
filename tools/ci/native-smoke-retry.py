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
import subprocess
import sys

MAX_RERUNS = 2
NATIVE_SMOKE = 'Native smoke ('
GATES = ('validate', 'stack-validate', 'review-validate')
PASSED = ('success', 'skipped', 'neutral')


def gh(*args: str) -> object:
    out = subprocess.run(['gh', 'api', *args], check=True, capture_output=True, text=True).stdout
    return json.loads(out) if out.strip() else None


def never_started(job: dict) -> bool:
    """A native smoke job GitHub cancelled before any runner took it."""
    return (
        job.get('name', '').startswith(NATIVE_SMOKE)
        and job.get('conclusion') == 'cancelled'
        and not job.get('runner_name')
        and not job.get('steps')
    )


def decide(run: dict, jobs: list[dict], current) -> tuple[bool, str]:
    """current() reads whether the run's commit is still current; it runs last."""
    if run.get('event') not in ('push', 'pull_request') or run.get('conclusion') != 'failure':
        return False, 'not a failed push or pull_request run'
    if (run.get('run_attempt') or 1) > MAX_RERUNS:
        return False, f'already rerun {MAX_RERUNS} times'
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
    return bool(lost) and all(j in lost or j.get('conclusion') == 'success' for j in native)


def is_current(repository: str, run: dict) -> bool:
    head = run['head_sha']
    if run['event'] == 'push':
        ref = gh(f"repos/{repository}/git/ref/heads/{run['head_branch']}")
        return ref['object']['sha'] == head
    for pull in run.get('pull_requests') or []:
        live = gh(f"repos/{repository}/pulls/{pull['number']}")
        if live.get('state') == 'open' and live['head']['sha'] == head:
            return True
    return False


def main(argv: list[str]) -> int:
    parser = argparse.ArgumentParser(description=__doc__.splitlines()[0])
    parser.add_argument('--repository', required=True)
    parser.add_argument('--run', type=int, required=True)
    parser.add_argument('--attempt', type=int, help='with --macos-lost: the attempt to read')
    parser.add_argument('--macos-lost', action='store_true',
                        help='print macos_lost=true|false for this attempt and change nothing')
    args = parser.parse_args(argv)
    if args.macos_lost:
        if not args.attempt or args.attempt < 1:
            parser.error('--macos-lost needs --attempt')
        jobs = gh(f'repos/{args.repository}/actions/runs/{args.run}/attempts/{args.attempt}/jobs?per_page=100')['jobs']
        print(f'macos_lost={str(only_macos_lost(jobs)).lower()}')
        return 0
    run = gh(f'repos/{args.repository}/actions/runs/{args.run}')
    attempt = run.get('run_attempt') or 1
    jobs = gh(f'repos/{args.repository}/actions/runs/{args.run}/attempts/{attempt}/jobs?per_page=100')['jobs']
    rerun, reason = decide(run, jobs, lambda: is_current(args.repository, run))
    print(f'run {args.run} attempt {attempt}: ' + ('rerun' if rerun else 'leave') + f' ({reason})')
    if rerun:
        gh('-X', 'POST', f'repos/{args.repository}/actions/runs/{args.run}/rerun-failed-jobs')
    return 0


if __name__ == '__main__':
    sys.exit(main(sys.argv[1:]))
