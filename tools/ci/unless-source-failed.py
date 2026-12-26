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

import contextlib
import json
import os
import select
import signal
import subprocess
import sys
import time
import urllib.request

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
                   or job.get('run_id') != int(env['GITHUB_RUN_ID'])
                   or job.get('run_attempt') != int(attempt) for job in jobs)
            or len({job['id'] for job in jobs}) != len(jobs)):
        raise ValueError('incomplete or ambiguous attempt inventory')
    return jobs


@contextlib.contextmanager
def _child_completion(pid):
    """Observe leader exit without freeing its process-group identity."""
    waitid = getattr(os, 'waitid', None)
    if waitid is not None:
        yield lambda: waitid(os.P_PID, pid, os.WEXITED | os.WNOHANG | os.WNOWAIT) is not None
        return
    # macOS Python versions without os.waitid use a non-reaping process event.
    with select.kqueue() as queue:
        event = select.kevent(pid, filter=select.KQ_FILTER_PROC,
                              flags=select.KQ_EV_ADD | select.KQ_EV_ONESHOT,
                              fflags=select.KQ_NOTE_EXIT)
        try:
            queue.control([event], 0, 0)
        except ProcessLookupError:
            yield lambda: True
        else:
            yield lambda: bool(queue.control(None, 1, 0))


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


class _TerminationRequested(BaseException):
    """Break a blocking provider read without treating it as a provider error."""


def run(command: list, env: dict, read=read_jobs, poll=POLL_SECONDS) -> int:
    # The token authorizes this wrapper's read of one run, not the build/test.
    child_env = dict(env)
    child_env.pop('GH_TOKEN', None)
    interrupted = False
    reading = False
    completion_decided = False

    def remember_termination(_signum, _frame):
        nonlocal interrupted
        if interrupted or completion_decided:
            return
        interrupted = True
        # Do not raise while Popen is creating the group or observing leader
        # exit. The bounded loop below observes the recorded signal.
        if reading:
            raise _TerminationRequested()

    previous = signal.signal(signal.SIGTERM, remember_termination)
    try:
        if interrupted:
            return 128 + signal.SIGTERM
        process = subprocess.Popen(command, start_new_session=True, env=child_env)
        try:
            watch = watching(env)
            next_read = time.monotonic() + poll
            with _child_completion(process.pid) as ended:
                while not interrupted:
                    if ended():
                        # Commit to normal completion only after observing exit.
                        # A TERM recorded before this decision wins and retains
                        # group custody; a later TERM cannot change that result.
                        completion_decided = True
                        if interrupted:
                            break
                        return process.wait()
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
        return 128 + signal.SIGTERM if interrupted else 1
    finally:
        signal.signal(signal.SIGTERM, previous)


def main(argv: list) -> int:
    if len(argv) < 2 or argv[0] != '--':
        print(__doc__.strip().splitlines()[-1], file=sys.stderr)
        return 2
    return run(argv[1:], dict(os.environ))


if __name__ == '__main__':
    sys.exit(main(sys.argv[1:]))
