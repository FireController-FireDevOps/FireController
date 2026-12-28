#!/usr/bin/env python3
"""Post the "Develop contains head" status on open PRs.

A head shared only by PRs into develop passes. If any open PR with that
head targets another base, develop must already contain the commit. The
status is shared by head SHA, so mixed base requirements are checked together
even when --pull selects one PR. Without --pull, every open head is checked.
A trigger needing ancestry proof goes pending before comparisons begin.
A workflow trigger's exact head is a failure-only fallback when an inventory
read fails; it never authorizes a success or supplies unknown heads. If a
global scan fails before discovering any head, it cannot revoke unseen prior
statuses: it reports failure and a later readable scan must reconcile them.
"""
from __future__ import annotations

import argparse
import json
import re
import subprocess
import sys
import time

CONTEXT = 'Develop contains head'
INTEGRATION = 'develop'
RETRY_SECONDS = 5
CALL_SECONDS = 45
# The workflow has ten minutes including checkout. Stop starting checks at
# six minutes. One last read with retry can take 95 seconds. Share the rest
# of the nine-minute script budget across outstanding failure writes.
SCAN_SECONDS = 360
REPORT_SECONDS = 540
READ_ERRORS = (OSError, ValueError, TypeError, KeyError, subprocess.SubprocessError)


def gh(*args: str, timeout: float = CALL_SECONDS) -> object:
    out = subprocess.run(['gh', 'api', *args], check=True, capture_output=True, text=True, timeout=timeout).stdout
    return json.loads(out) if out.strip() else None


def read(*args: str) -> object:
    """Read once more after a failure, so one bad answer can't turn a PR red."""
    try:
        return gh(*args)
    except READ_ERRORS:
        time.sleep(RETRY_SECONDS)
        return gh(*args)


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
    return groups(read('--paginate', '--slurp', f'repos/{repository}/pulls?state=open&per_page=100'))


def develop_pin(repository: str) -> str:
    value = read(f'repos/{repository}/git/ref/heads/{INTEGRATION}')
    if (not isinstance(value, dict) or value.get('ref') != f'refs/heads/{INTEGRATION}'
            or not isinstance(value.get('object'), dict)
            or value['object'].get('type') != 'commit'
            or not isinstance(value['object'].get('sha'), str)
            or re.fullmatch(r'[0-9a-f]{40}', value['object']['sha']) is None):
        raise ValueError("invalid develop ref")
    return value['object']['sha']


class ScanExpired(Exception):
    pass


def check_time(deadline: float) -> None:
    if time.monotonic() >= deadline:
        raise ScanExpired


def evaluate_group(repository: str, head: str, pulls: list[tuple[int, str, str]], deadline: float) -> tuple[str, str, str | None]:
    if not pulls or any(item[1] != head for item in pulls):
        return 'failure', 'could not verify all pull requests sharing this head', None
    if all(base == INTEGRATION for _, _, base in pulls):
        return (*decide(INTEGRATION, None), None)
    # One status is shared by all open PRs on this commit. Even when a
    # selected PR targets develop, a sibling targeting main/another stack
    # branch requires actual ancestry. Pin develop before comparing.
    try:
        pin = develop_pin(repository)
        check_time(deadline)
        compare = read(f'repos/{repository}/compare/{head}...{pin}?per_page=1')
    except READ_ERRORS:
        return 'failure', 'could not verify develop contains this exact head', None
    if (not isinstance(compare, dict) or not isinstance(compare.get('base_commit'), dict)
            or compare['base_commit'].get('sha') != head):
        return 'failure', 'could not verify develop contains this exact head', None
    if decide('', compare)[0] == 'success' and (
            not isinstance(compare.get('merge_base_commit'), dict)
            or compare['merge_base_commit'].get('sha') != head):
        return 'failure', 'could not verify develop contains this exact head', None
    return (*decide('', compare), pin)


def verdict(repository: str, head: str, pulls: list[tuple[int, str, str]], deadline: float) -> tuple[str, str]:
    check_time(deadline)
    state, description, pin = evaluate_group(repository, head, pulls, deadline)
    if state == 'success':
        try:
            check_time(deadline)
            confirmed = open_groups(repository).get(head, [])
            if sorted(confirmed) != sorted(pulls):
                return 'failure', 'open pull requirements changed while checking this head'
            if pin is not None:
                check_time(deadline)
                if develop_pin(repository) != pin:
                    return 'failure', 'develop changed while checking this head'
        except READ_ERRORS:
            return 'failure', 'could not confirm current requirements for this head'
    return state, description


def post(repository: str, sha: str, state: str, description: str, *, deduplicate: bool = True, **options: float) -> None:
    description = description[:140]
    # Never spend the invalidation budget on an optional read, or delay
    # clearing a stale green after a retarget.
    if deduplicate and state != 'pending' and 'timeout' not in options:
        # The combined status gives the latest result per context. An older
        # matching result in the history must never suppress a correction.
        try:
            pages = gh('--paginate', '--slurp', f'repos/{repository}/commits/{sha}/status?per_page=100', timeout=5)
            for page in pages:
                for status in page['statuses']:
                    if (status['context'] == CONTEXT and status['state'] == state
                            and status['description'] == description):
                        return
        except READ_ERRORS:
            # A failed comparison must still be able to turn a stale green red.
            pass
    gh('-X', 'POST', f'repos/{repository}/statuses/{sha}', '-f', f'state={state}',
       '-f', f'context={CONTEXT}', '-f', f'description={description}', **options)


def positive_pull(value: str) -> int:
    try:
        number = int(value)
    except ValueError as error:
        raise argparse.ArgumentTypeError("pull number must be positive") from error
    if number <= 0:
        raise argparse.ArgumentTypeError("pull number must be positive")
    return number


def exact_head(value: str) -> str:
    if re.fullmatch(r'[0-9a-f]{40}', value) is None:
        raise argparse.ArgumentTypeError("trigger head must be an exact lowercase commit SHA")
    return value


def invalidate_heads(repository: str, heads: set[str], description: str, deadline: float | None = None) -> None:
    """Attempt every known failure-only update even if one status write fails."""
    for index, head in enumerate(sorted(heads)):
        options = {}
        if deadline is not None:
            share = (deadline - time.monotonic()) / (len(heads) - index)
            if share <= 0:
                print(f"Out of time to invalidate {len(heads) - index} heads", file=sys.stderr)
                return
            options['timeout'] = min(CALL_SECONDS, share)
        try:
            post(repository, head, 'failure', description, deduplicate=False, **options)
        except READ_ERRORS:
            print(f"Could not invalidate exact head {head[:12]}", file=sys.stderr)
    if not heads:
        print("Open pull inventory unavailable; no exact trigger head to invalidate", file=sys.stderr)


def live_trigger(repository: str, number: int) -> tuple[tuple[int, str, str], str, bool]:
    pull = read(f'repos/{repository}/pulls/{number}')
    identity = pull_identity(pull)
    state = pull.get('state')
    owner = pull.get('head', {}).get('repo')
    # Verify fork identity for inventory consistency, but only a same-repo
    # live trigger grants failure-only fallback authority over its raw head.
    if (identity[0] != number or state not in ('open', 'closed')
            or not isinstance(owner, dict) or not isinstance(owner.get('full_name'), str)
            or re.fullmatch(r'[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+', owner['full_name']) is None):
        raise ValueError("trigger pull identity is not verified")
    return identity, state, owner['full_name'].lower() == repository.lower()


def main(argv: list[str]) -> int:
    parser = argparse.ArgumentParser(description=__doc__.splitlines()[0])
    parser.add_argument('--repository', required=True)
    parser.add_argument('--pull', type=positive_pull)
    parser.add_argument('--trigger-head', type=exact_head,
                        help='trusted same-repository workflow event head; failure-only fallback')
    parser.add_argument('--trigger-pull', type=positive_pull,
                        help='live PR to resolve for failure-only fallback while scanning all heads')
    args = parser.parse_args(argv)
    if args.pull is not None and (args.trigger_head is not None or args.trigger_pull is not None):
        parser.error("--pull selects one head group; trigger arguments are for a full scan")
    started = time.monotonic()
    selected = None
    selected_state = None
    known_heads = {args.trigger_head} if args.trigger_head is not None else set()
    trigger = None
    if args.trigger_pull is not None:
        try:
            trigger = live_trigger(args.repository, args.trigger_pull)
            if trigger[2]:
                known_heads.add(trigger[0][1])
        except READ_ERRORS:
            # An independent inventory can still be complete; do not make
            # a failed optional lookup suppress otherwise safe full scans.
            print("Could not verify the live trigger pull", file=sys.stderr)
    if args.pull is not None:
        pull = read(f'repos/{args.repository}/pulls/{args.pull}')
        selected_state = pull.get('state')
        selected = pull_identity(pull)
        if selected[0] != args.pull or selected_state not in ('open', 'closed'):
            raise ValueError("selected pull identity changed")
        known_heads.add(selected[1])
    try:
        by_head = open_groups(args.repository)
    except READ_ERRORS:
        invalidate_heads(args.repository, known_heads, 'could not verify all open pull requests sharing this head')
        return 1
    if selected is not None:
        head = selected[1]
        group = by_head.get(head, [])
        selected_heads = {listed_head for listed_head, pulls in by_head.items()
                          if any(number == selected[0] for number, _, _ in pulls)}
        if (selected_state == 'open' and selected not in group
                or selected_state == 'closed' and selected_heads):
            invalidate_heads(args.repository, {head} | selected_heads, 'selected pull changed or inventory incomplete')
            return 1
        # A closed PR may share this head with another still-open PR.
        # If nobody remains, there is no current comparison to report.
        by_head = {head: group} if group else {}

    uncertain = set()
    trigger_mismatch = False
    if trigger is not None:
        identity, state, same_repository = trigger
        group = by_head.get(identity[1], [])
        listed_heads = {head for head, pulls in by_head.items()
                        if any(number == identity[0] for number, _, _ in pulls)}
        if (state == 'open' and identity not in group
                or state == 'closed' and listed_heads):
            trigger_mismatch = True
            # A verified fork can constrain a listed comparison, not invent
            # status-write authority over its unlisted head.
            if same_repository or identity[1] in by_head:
                uncertain.add(identity[1])
            uncertain.update(listed_heads)
            if not same_repository and args.trigger_head is not None:
                uncertain.add(args.trigger_head)
    elif args.trigger_pull is not None:
        # A failed live trigger lookup may conceal a just-opened or retargeted
        # sibling from even an otherwise readable inventory. Refuse the
        # known event head and any listed head for that exact PR number.
        if args.trigger_head is not None:
            uncertain.add(args.trigger_head)
        uncertain.update(head for head, pulls in by_head.items()
                         if any(number == args.trigger_pull for number, _, _ in pulls))
    elif args.trigger_head is not None and args.trigger_head not in by_head:
        # No matching inventory row or independent live identity.
        uncertain.add(args.trigger_head)
    if uncertain:
        invalidate_heads(args.repository, uncertain, 'trigger pull changed or inventory incomplete')
        for head in uncertain:
            by_head.pop(head, None)
    write_failed = False
    # A retarget can leave the SHA unchanged and its previous develop-only
    # success still visible. Block that verdict before doing slow comparisons.
    priority = known_heads.intersection(by_head)
    pending = {head for head in priority if any(base != INTEGRATION for _, _, base in by_head[head])}
    for head in sorted(pending):
        try:
            post(args.repository, head, 'pending', 'checking whether develop contains this head')
        except READ_ERRORS:
            write_failed = True
            print(f"Could not mark exact head {head[:12]} pending", file=sys.stderr)

    ordered = sorted(priority) + sorted(by_head.keys() - priority)
    deadline = started + SCAN_SECONDS
    for index, head in enumerate(ordered):
        pulls = by_head[head]
        try:
            state, description = verdict(args.repository, head, pulls, deadline)
            check_time(deadline)
        except ScanExpired:
            print("Scan time exhausted, invalidating unchecked heads", file=sys.stderr)
            invalidate_heads(args.repository, set(ordered[index:]), 'time ran out before verification',
                             started + REPORT_SECONDS)
            return 1
        try:
            # After marking a head pending, always replace it. A stale
            # combined status can still show the previous final verdict.
            post(args.repository, head, state, description,
                 deduplicate=selected is None and head not in pending)
        except READ_ERRORS:
            # Commit statuses are shared by head. One failed or uncertain
            # POST must not leave every later head with its previous verdict.
            # Never retry an uncertain mutation; leave this head for a later
            # scan and keep the overall job observably failed.
            write_failed = True
            print(f"Could not update exact head {head[:12]}", file=sys.stderr)
            continue
        for number, _, base in pulls:
            print(f"#{number} {head[:12]} into {base}: {state} ({description})")
    # The status carries the verdict; this job only fails on its own errors.
    return int(write_failed or trigger_mismatch or bool(uncertain) or args.trigger_pull is not None and trigger is None)


if __name__ == '__main__':
    sys.exit(main(sys.argv[1:]))
