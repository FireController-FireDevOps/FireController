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
import urllib.request

SOURCE_JOB = 'Source and browser checks'
POLL_SECONDS = 30
STOP_GRACE_SECONDS = 10


def watching(env: dict) -> bool:
    if not (env.get('GH_TOKEN') and env.get('GITHUB_REPOSITORY') and env.get('GITHUB_RUN_ID')):
        return False
    return not (env.get('GITHUB_EVENT_NAME') == 'push' and env.get('GITHUB_REF') == 'refs/heads/main')


def source_failed(jobs: list) -> bool:
    return any(job.get('name') == SOURCE_JOB and job.get('conclusion') == 'failure' for job in jobs)


def read_jobs(env: dict) -> list:
    api = env.get('GITHUB_API_URL', 'https://api.github.com')
    attempt = env.get('GITHUB_RUN_ATTEMPT', '1')
    url = f"{api}/repos/{env['GITHUB_REPOSITORY']}/actions/runs/{env['GITHUB_RUN_ID']}/attempts/{attempt}/jobs?per_page=100"
    request = urllib.request.Request(url, headers={
        'Accept': 'application/vnd.github+json',
        'Authorization': f"Bearer {env['GH_TOKEN']}",
        'X-GitHub-Api-Version': '2022-11-28',
    })
    with urllib.request.urlopen(request, timeout=15) as response:
        return json.load(response).get('jobs', [])


def stop(process: subprocess.Popen) -> None:
    try:
        os.killpg(process.pid, signal.SIGTERM)
        process.wait(timeout=STOP_GRACE_SECONDS)
    except subprocess.TimeoutExpired:
        os.killpg(process.pid, signal.SIGKILL)
        process.wait()
    except ProcessLookupError:
        process.wait()


def run(command: list, env: dict, read=read_jobs, poll=POLL_SECONDS) -> int:
    process = subprocess.Popen(command, start_new_session=True)
    try:
        if not watching(env):
            return process.wait()
        while True:
            try:
                return process.wait(timeout=poll)
            except subprocess.TimeoutExpired:
                pass
            try:
                failed = source_failed(read(env))
            except Exception:  # provider trouble never stops the command
                failed = False
            if failed:
                print(f'{SOURCE_JOB} failed in this run; stopping this step early.', file=sys.stderr, flush=True)
                stop(process)
                return 1
    except BaseException:
        stop(process)
        raise


def main(argv: list) -> int:
    if len(argv) < 2 or argv[0] != '--':
        print(__doc__.strip().splitlines()[-1], file=sys.stderr)
        return 2
    return run(argv[1:], dict(os.environ))


if __name__ == '__main__':
    sys.exit(main(sys.argv[1:]))
