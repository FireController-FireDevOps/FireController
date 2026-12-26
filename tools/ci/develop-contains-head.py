#!/usr/bin/env python3
"""Post the "Develop contains head" status on open PRs.

A head shared only by PRs into develop passes. If any open PR with that
head targets another base, develop must already contain the commit. The
status is shared by head SHA, so mixed base requirements are checked together
even when --pull selects one PR. Without --pull, every open head is checked.
"""
from __future__ import annotations

import argparse
import json
import re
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
    if compare is not None and type(compare.get('behind_by')) is int and compare['behind_by'] == 0 and compare.get('status') in ('ahead', 'identical'):
        return 'success', 'develop contains this head'
    behind = compare.get('behind_by') if compare else None
    detail = f'{behind} commit(s)' if type(behind) is int else 'commits'
    return 'failure', f'develop lacks {detail} of this head; merge the head into develop'


def pull_identity(pull: dict) -> tuple[int, str, str]:
    number, head, base = pull['number'], pull['head']['sha'], pull['base']['ref']
    if (type(number) is not int or number <= 0 or not isinstance(head, str)
            or re.fullmatch(r'[0-9a-f]{40}', head) is None
            or not isinstance(base, str) or not base):
        raise ValueError("invalid pull identity")
    return number, head, base


def groups(pages: list) -> dict[str, list[tuple[int, str, str]]]:
    """Validate the complete, paginated open inventory before judging heads."""
    if not isinstance(pages, list) or not all(isinstance(page, list) for page in pages):
        raise ValueError("invalid open pull inventory")
    by_head = {}
    seen = set()
    for page in pages:
        for pull in page:
            if not isinstance(pull, dict) or pull.get('state') != 'open':
                raise ValueError("invalid open pull")
            identity = pull_identity(pull)
            number, head, _ = identity
            if number in seen:
                raise ValueError("ambiguous open pull inventory")
            seen.add(number)
            by_head.setdefault(head, []).append(identity)
    return by_head


def open_groups(repository: str) -> dict[str, list[tuple[int, str, str]]]:
    return groups(gh('--paginate', '--slurp', f'repos/{repository}/pulls?state=open&per_page=100'))


def develop_pin(repository: str) -> str:
    value = gh(f'repos/{repository}/git/ref/heads/{INTEGRATION}')
    if (not isinstance(value, dict) or value.get('ref') != f'refs/heads/{INTEGRATION}'
            or not isinstance(value.get('object'), dict)
            or value['object'].get('type') != 'commit'
            or not isinstance(value['object'].get('sha'), str)
            or re.fullmatch(r'[0-9a-f]{40}', value['object']['sha']) is None):
        raise ValueError("invalid develop ref")
    return value['object']['sha']


def evaluate_group(repository: str, head: str, pulls: list[tuple[int, str, str]]) -> tuple[str, str, str | None]:
    if not pulls or any(item[1] != head for item in pulls):
        return 'failure', 'could not verify all pull requests sharing this head', None
    if all(base == INTEGRATION for _, _, base in pulls):
        return (*decide(INTEGRATION, None), None)
    # One status is shared by all open PRs on this commit. Even when a
    # selected PR targets develop, a sibling targeting main/another stack
    # branch requires actual ancestry. Pin develop before comparing.
    try:
        pin = develop_pin(repository)
        compare = gh(f'repos/{repository}/compare/{head}...{pin}?per_page=1')
    except (OSError, ValueError, TypeError, KeyError, subprocess.SubprocessError):
        return 'failure', 'could not verify develop contains this exact head', None
    if (not isinstance(compare, dict) or not isinstance(compare.get('base_commit'), dict)
            or compare['base_commit'].get('sha') != head):
        return 'failure', 'could not verify develop contains this exact head', None
    if decide('', compare)[0] == 'success' and (
            not isinstance(compare.get('merge_base_commit'), dict)
            or compare['merge_base_commit'].get('sha') != head):
        return 'failure', 'could not verify develop contains this exact head', None
    return (*decide('', compare), pin)


def post(repository: str, sha: str, state: str, description: str) -> None:
    gh('-X', 'POST', f'repos/{repository}/statuses/{sha}', '-f', f'state={state}', '-f', f'context={CONTEXT}', '-f', f'description={description[:140]}')


def main(argv: list[str]) -> int:
    parser = argparse.ArgumentParser(description=__doc__.splitlines()[0])
    parser.add_argument('--repository', required=True)
    parser.add_argument('--pull', type=int)
    args = parser.parse_args(argv)
    selected = None
    if args.pull is not None:
        pull = gh(f'repos/{args.repository}/pulls/{args.pull}')
        if pull.get('state') != 'open':
            return 0
        selected = pull_identity(pull)
        if selected[0] != args.pull:
            raise ValueError("selected pull identity changed")
    try:
        by_head = open_groups(args.repository)
    except (OSError, ValueError, TypeError, KeyError, subprocess.SubprocessError):
        if selected is None:
            raise
        post(args.repository, selected[1], 'failure', 'could not verify all open pull requests sharing this head')
        return 1
    if selected is not None:
        head = selected[1]
        group = by_head.get(head, [])
        if selected not in group:
            post(args.repository, head, 'failure', 'selected pull changed or inventory incomplete')
            return 1
        by_head = {head: group}
    for head, pulls in sorted(by_head.items()):
        state, description, pin = evaluate_group(args.repository, head, pulls)
        if state == 'success':
            try:
                confirmed = open_groups(args.repository).get(head, [])
                if sorted(confirmed) != sorted(pulls):
                    state, description = 'failure', 'open pull requirements changed while checking this head'
                elif pin is not None and develop_pin(args.repository) != pin:
                    state, description = 'failure', 'develop changed while checking this head'
            except (OSError, ValueError, TypeError, KeyError, subprocess.SubprocessError):
                state, description = 'failure', 'could not confirm current requirements for this head'
        post(args.repository, head, state, description)
        for number, _, base in pulls:
            print(f"#{number} {head[:12]} into {base}: {state} ({description})")
    # The status carries the verdict; this job only fails on its own errors.
    return 0


if __name__ == '__main__':
    sys.exit(main(sys.argv[1:]))
