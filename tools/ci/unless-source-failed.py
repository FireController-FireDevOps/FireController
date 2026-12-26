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

import json
import os
import signal
import subprocess
import sys
import time
import urllib.request

SOURCE_JOB = 'Source and browser checks'
POLL_SECONDS = 30
STOP_GRACE_SECONDS = 10
STOP_KILL_WAIT_SECONDS = 5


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
                   or job.get('run_id') != int(env['GITHUB_RUN_ID'])
                   or job.get('run_attempt') != int(attempt) for job in jobs)
            or len({job['id'] for job in jobs}) != len(jobs)):
        raise ValueError('incomplete or ambiguous attempt inventory')
    return jobs


def stop(process: subprocess.Popen) -> None:
    # Popen created this session; do not signal after its leader has been
    # reaped (the numeric pgid could have been reused). Keep the leader
    # unreaped throughout the grace interval, even if it exits on TERM,
    # because its descendants may still be running in the original group.
    if process.returncode is not None:
        return
    try:
        os.killpg(process.pid, signal.SIGTERM)
    except ProcessLookupError:
        pass
    else:
        time.sleep(STOP_GRACE_SECONDS)
        try:
            os.killpg(process.pid, signal.SIGKILL)
        except ProcessLookupError:
            pass
    process.wait(timeout=STOP_KILL_WAIT_SECONDS)


def run(command: list, env: dict, read=read_jobs, poll=POLL_SECONDS) -> int:
    # The token authorizes this wrapper's read of one run, not the build/test.
    child_env = dict(env)
    child_env.pop('GH_TOKEN', None)
    process = subprocess.Popen(command, start_new_session=True, env=child_env)
    try:
        if not watching(env):
            return process.wait()
        while True:
            try:
                return process.wait(timeout=poll)
            except subprocess.TimeoutExpired:
                pass
            try:
                failed = source_failed(read(env), env)
            except Exception:  # provider trouble never stops the command
                failed = False
            if failed:
                print(f'{SOURCE_JOB} failed in this run; stopping this step early.', file=sys.stderr, flush=True)
                break
    except BaseException:
        stop(process)
        raise
    stop(process)
    return 1


def main(argv: list) -> int:
    if len(argv) < 2 or argv[0] != '--':
        print(__doc__.strip().splitlines()[-1], file=sys.stderr)
        return 2
    return run(argv[1:], dict(os.environ))


if __name__ == '__main__':
    sys.exit(main(sys.argv[1:]))
