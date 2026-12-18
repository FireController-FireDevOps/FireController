#!/usr/bin/env python3
"""Post the "Develop contains head" status on open PRs.

A PR into develop always passes. Any other PR passes when develop contains
its head commit (GitHub's compare of head...develop shows develop ahead or
identical, nothing behind). Without --pull, every open PR is checked.
"""
from __future__ import annotations

import argparse
import json
import subprocess
import sys

CONTEXT = 'Develop contains head'
INTEGRATION = 'develop'


def gh(*args: str) -> object:
    out = subprocess.run(['gh', 'api', *args], check=True, capture_output=True, text=True).stdout
    return json.loads(out) if out.strip() else None


def decide(base_ref: str, compare: dict | None) -> tuple[str, str]:
    if base_ref == INTEGRATION:
        return 'success', 'PR into develop'
    if compare is not None and compare.get('behind_by') == 0 and compare.get('status') in ('ahead', 'identical'):
        return 'success', 'develop contains this head'
    behind = compare.get('behind_by') if compare else None
    detail = f'{behind} commit(s)' if isinstance(behind, int) else 'commits'
    return 'failure', f'develop lacks {detail} of this head; merge the head into develop'


def evaluate(repository: str, pull: dict) -> tuple[str, str]:
    head, base = pull['head']['sha'], pull['base']['ref']
    compare = None
    if base != INTEGRATION:
        compare = gh(f'repos/{repository}/compare/{head}...{INTEGRATION}?per_page=1')
    return decide(base, compare)


def post(repository: str, sha: str, state: str, description: str) -> None:
    gh('-X', 'POST', f'repos/{repository}/statuses/{sha}', '-f', f'state={state}', '-f', f'context={CONTEXT}', '-f', f'description={description[:140]}')


def main(argv: list[str]) -> int:
    parser = argparse.ArgumentParser(description=__doc__.splitlines()[0])
    parser.add_argument('--repository', required=True)
    parser.add_argument('--pull', type=int)
    args = parser.parse_args(argv)
    if args.pull:
        pulls = [gh(f'repos/{args.repository}/pulls/{args.pull}')]
    else:
        pulls = [p for page in gh('--paginate', '--slurp', f'repos/{args.repository}/pulls?state=open&per_page=100') for p in page]
    for pull in pulls:
        if pull.get('state') != 'open':
            continue
        state, description = evaluate(args.repository, pull)
        post(args.repository, pull['head']['sha'], state, description)
        print(f"#{pull['number']} {pull['head']['sha'][:12]} into {pull['base']['ref']}: {state} ({description})")
    # The status carries the verdict; this job only fails on its own errors.
    return 0


if __name__ == '__main__':
    sys.exit(main(sys.argv[1:]))
