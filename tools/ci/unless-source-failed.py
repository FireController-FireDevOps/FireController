#!/usr/bin/env python3
"""Run a long CI step, stopping it early once this run's source checks fail.

A red source check already fails validate, so a race shard or packaged
qualification step still running only holds a runner. This wrapper runs the
command and polls the run's jobs; once the source job concludes failure it
stops the command and exits 1, so the step, its job and the run all end
failed. Cancelling the run instead would mark it cancelled, which hides a red
branch from the branch CI alert and from deploys.

Without a token or run identity, or for a push to main (whose full result
stays visible), the command simply runs to completion. Provider errors never
stop the command.

Usage: unless-source-failed.py -- COMMAND [ARGS...]
"""

import importlib.util
import json
import os
import signal
import subprocess
import sys
import time
import urllib.request
from pathlib import Path

# CI invokes this file with Python -I. Resolve the trusted sibling directly
# rather than adding an ambient working directory to module search.
_lock_spec = importlib.util.spec_from_file_location("machine_lock", Path(__file__).resolve().with_name("machine_lock.py"))
machine_lock = importlib.util.module_from_spec(_lock_spec)
_lock_spec.loader.exec_module(machine_lock)

SOURCE_JOB = 'Source and browser checks'
POLL_SECONDS = 30
STOP_GRACE_SECONDS = 10
STOP_KILL_WAIT_SECONDS = 5
CANCEL_POLL_SECONDS = 0.2


def watching(env: dict) -> bool:
    if not (env.get('GH_TOKEN') and env.get('GITHUB_REPOSITORY')):
        return False
    if not all(isinstance(env.get(key), str) and env[key].isascii() and env[key].isdigit()
               and int(env[key]) > 0 for key in ('GITHUB_RUN_ID', 'GITHUB_RUN_ATTEMPT')):
        return False
    return not (env.get('GITHUB_EVENT_NAME') == 'push' and env.get('GITHUB_REF') == 'refs/heads/main')


def source_failed(jobs: list, env: dict) -> bool:
    # Never terminate a child on stale, ambiguous, or incomplete job evidence.
    source = [job for job in jobs if job.get('name') == SOURCE_JOB]
    return (len(source) == 1 and type(source[0].get('run_id')) is int
            and source[0]['run_id'] == int(env['GITHUB_RUN_ID'])
            and type(source[0].get('run_attempt')) is int
            and source[0]['run_attempt'] == int(env['GITHUB_RUN_ATTEMPT'])
            and source[0].get('status') == 'completed' and source[0].get('conclusion') == 'failure')


def read_jobs(env: dict) -> list:
    api = env.get('GITHUB_API_URL', 'https://api.github.com')
    attempt = env['GITHUB_RUN_ATTEMPT']
    url = f"{api}/repos/{env['GITHUB_REPOSITORY']}/actions/runs/{env['GITHUB_RUN_ID']}/attempts/{attempt}/jobs?per_page=100"
    request = urllib.request.Request(url, headers={
        'Accept': 'application/vnd.github+json',
        'Authorization': f"Bearer {env['GH_TOKEN']}",
        'X-GitHub-Api-Version': '2022-11-28',
    })
    with urllib.request.urlopen(request, timeout=15) as response:
        inventory = json.load(response)
    jobs = inventory.get('jobs')
    if (not isinstance(jobs, list) or type(inventory.get('total_count')) is not int
            or inventory['total_count'] != len(jobs) or len(jobs) > 100
            or any(not isinstance(job, dict) or type(job.get('id')) is not int or job['id'] <= 0
                   or type(job.get('run_id')) is not int or job['run_id'] != int(env['GITHUB_RUN_ID'])
                   or 'run_attempt' in job and (type(job['run_attempt']) is not int
                                                or job['run_attempt'] != int(attempt)) for job in jobs)
            or len({job['id'] for job in jobs}) != len(jobs)):
        raise ValueError('incomplete or ambiguous attempt inventory')
    # The numbered endpoint establishes attempt identity where GitHub omits
    # the optional job-level field. Do not infer it from an unscoped reader,
    # mutate provider rows, or accept an explicitly contradictory value.
    return [dict(job, run_attempt=int(attempt)) if 'run_attempt' not in job else job
            for job in jobs]


def stop(process: subprocess.Popen) -> None:
    # Popen created this session; do not signal after its leader has been
    # reaped (the numeric pgid could have been reused). Keep the leader
    # unreaped throughout the grace interval, even if it exits on TERM,
    # because its descendants may still be running in the original group.
    if process.returncode is not None:
        return
    machine_lock._signal_owned_group(process, signal.SIGTERM)
    time.sleep(STOP_GRACE_SECONDS)
    machine_lock._signal_owned_group(process, signal.SIGKILL)
    process.wait(timeout=STOP_KILL_WAIT_SECONDS)


class _TerminationRequested(BaseException):
    """Break a blocking provider read without treating it as a provider error."""


def run(command: list, env: dict, read=read_jobs, poll=POLL_SECONDS) -> int:
    # The token authorizes this wrapper's read of one run, not the build/test.
    child_env = dict(env)
    child_env.pop('GH_TOKEN', None)
    interrupted = None
    reading = False
    completion_decided = False

    def remember_termination(_signum, _frame):
        nonlocal interrupted
        if interrupted or completion_decided:
            return
        interrupted = _signum
        # Do not raise while Popen is creating the group or observing leader
        # exit. The bounded loop below observes the recorded signal.
        if reading:
            raise _TerminationRequested()

    previous = {sig: signal.getsignal(sig) for sig in machine_lock.cancellation_signals()}
    try:
        for sig in previous:
            signal.signal(sig, remember_termination)
        if interrupted:
            return 128 + interrupted
        process = subprocess.Popen(command, start_new_session=True, env=child_env)
        try:
            watch = watching(env)
            next_read = time.monotonic() + poll
            with machine_lock._child_completion(process.pid) as ended:
                while not interrupted:
                    if ended():
                        # Commit to normal completion only after observing exit.
                        # A TERM recorded before this decision wins and retains
                        # group custody; a later TERM cannot change that result.
                        completion_decided = True
                        if interrupted:
                            break
                        return machine_lock._reap_owned(process)
                    if interrupted:
                        break
                    if watch and time.monotonic() >= next_read:
                        try:
                            reading = True
                            if interrupted:
                                raise _TerminationRequested()
                            failed = source_failed(read(env), env)
                        except Exception:  # provider trouble never stops the command
                            failed = False
                        finally:
                            reading = False
                        if failed:
                            print(f'{SOURCE_JOB} failed in this run; stopping this step early.', file=sys.stderr, flush=True)
                            break
                        next_read = time.monotonic() + poll
                    delay = min(CANCEL_POLL_SECONDS, max(0, next_read - time.monotonic())) if watch else CANCEL_POLL_SECONDS
                    time.sleep(delay)
        except _TerminationRequested:
            pass
        except BaseException:
            stop(process)
            raise
        stop(process)
        return 128 + interrupted if interrupted else 1
    finally:
        for sig, handler in previous.items():
            signal.signal(sig, handler)


def main(argv: list) -> int:
    if len(argv) < 2 or argv[0] != '--':
        print(__doc__.strip().splitlines()[-1], file=sys.stderr)
        return 2
    status = run(argv[1:], dict(os.environ))
    # Popen reports signal exits as negative signal numbers; the shell
    # contract for a signal-terminated child is 128 + signal.
    return 128 - status if status < 0 else status


if __name__ == '__main__':
    sys.exit(main(sys.argv[1:]))
