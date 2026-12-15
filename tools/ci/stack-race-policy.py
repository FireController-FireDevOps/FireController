#!/usr/bin/env python3
"""Choose the race policy for one immutable pull-request event and PR snapshot."""

import argparse
import json
import re
import sys
from collections import defaultdict
from pathlib import Path


SHA_RE = re.compile(r"^[0-9a-f]{40}$")
REPOSITORY_RE = re.compile(r"^[^/\s]+/[^/\s]+$")
INVALID_REF_CHARS = set(" ~^:?*[\\")


class InvalidInput(ValueError):
    """The event or API snapshot cannot safely support a scoped result."""


def valid_branch_ref(value):
    """Return whether value is a GitHub branch name accepted as a Git ref."""
    if not isinstance(value, str) or not value or value == "@":
        return False
    if value.startswith("/") or value.endswith("/") or value.endswith("."):
        return False
    if "//" in value or ".." in value or "@{" in value:
        return False
    if any(ord(char) < 32 or ord(char) == 127 or char in INVALID_REF_CHARS for char in value):
        return False
    components = value.split("/")
    return all(not part.startswith(".") and not part.endswith(".lock") for part in components)


def repository(value):
    """Read a GitHub repository identity as (numeric ID, canonical name)."""
    if not isinstance(value, dict):
        raise InvalidInput("repository identity is missing")
    repo_id = value.get("id")
    full_name = value.get("full_name")
    if isinstance(repo_id, bool) or not isinstance(repo_id, int) or repo_id <= 0:
        raise InvalidInput("repository ID is invalid")
    if not isinstance(full_name, str) or not REPOSITORY_RE.fullmatch(full_name):
        raise InvalidInput("repository name is invalid")
    return repo_id, full_name.casefold()


def branch(value):
    if not valid_branch_ref(value):
        raise InvalidInput("branch ref is invalid")
    return value


def commit(value):
    if not isinstance(value, str) or not SHA_RE.fullmatch(value):
        raise InvalidInput("commit SHA is invalid")
    return value


def positive_number(value):
    if isinstance(value, bool) or not isinstance(value, int) or value <= 0:
        raise InvalidInput("pull request number is invalid")
    return value


def required_bool(value, name):
    if not isinstance(value, bool):
        raise InvalidInput(f"{name} is invalid")
    return value


def pull_base_node(pull):
    base = pull.get("base")
    if not isinstance(base, dict):
        raise InvalidInput("pull request base is missing")
    base_repo_id, _ = repository(base.get("repo"))
    return base_repo_id, branch(base.get("ref"))


def pull_head_node(pull):
    head = pull.get("head")
    if not isinstance(head, dict):
        raise InvalidInput("pull request head is missing")
    head_repo_id, _ = repository(head.get("repo"))
    return head_repo_id, branch(head.get("ref"))


def validate_edge(pull):
    """Validate immutable edge evidence once the row can affect this chain."""
    base = pull.get("base")
    head = pull.get("head")
    if not isinstance(base, dict) or not isinstance(head, dict):
        raise InvalidInput("pull request branch evidence is missing")
    commit(base.get("sha"))
    commit(head.get("sha"))
    required_bool(pull.get("draft"), "descendant draft state")


def pull_state(pull):
    state = pull.get("state")
    if state not in ("open", "closed"):
        raise InvalidInput("pull request state is invalid")
    return state


def immutable_event_tuple(event, expected_repository):
    if not isinstance(event, dict) or not isinstance(event.get("pull_request"), dict):
        raise InvalidInput("event is not a pull request event")
    event_repo_id, event_repo_name = repository(event.get("repository"))
    if event_repo_name != expected_repository.casefold():
        raise InvalidInput("event repository does not match the requested repository")
    pr = event["pull_request"]
    number = positive_number(pr.get("number"))
    if "number" in event and positive_number(event.get("number")) != number:
        raise InvalidInput("event pull request numbers disagree")

    base = pr.get("base")
    head = pr.get("head")
    if not isinstance(base, dict) or not isinstance(head, dict):
        raise InvalidInput("event pull request branches are missing")
    base_repo_id, base_repo_name = repository(base.get("repo"))
    head_repo_id, head_repo_name = repository(head.get("repo"))
    if base_repo_id != event_repo_id or base_repo_name != event_repo_name:
        raise InvalidInput("event base repository does not match the event repository")
    return (
        number,
        base_repo_id,
        branch(base.get("ref")),
        commit(base.get("sha")),
        head_repo_id,
        head_repo_name,
        branch(head.get("ref")),
        commit(head.get("sha")),
        required_bool(pr.get("draft"), "event draft state"),
    )


def snapshot_event_tuple(pull):
    number = positive_number(pull.get("number"))
    base = pull.get("base")
    head = pull.get("head")
    if not isinstance(base, dict) or not isinstance(head, dict):
        raise InvalidInput("snapshot pull request branches are missing")
    base_repo_id, base_repo_name = repository(base.get("repo"))
    head_repo_id, head_repo_name = repository(head.get("repo"))
    return (
        number,
        base_repo_id,
        branch(base.get("ref")),
        commit(base.get("sha")),
        head_repo_id,
        head_repo_name,
        branch(head.get("ref")),
        commit(head.get("sha")),
        required_bool(pull.get("draft"), "snapshot draft state"),
    )


def decide(event, pulls, expected_repository):
    """Return full/scoped; every uncertainty is represented by InvalidInput."""
    if not isinstance(expected_repository, str) or not REPOSITORY_RE.fullmatch(expected_repository):
        raise InvalidInput("requested repository name is invalid")
    event_tuple = immutable_event_tuple(event, expected_repository)
    event_repo_id, _ = repository(event["repository"])
    if not isinstance(pulls, list):
        raise InvalidInput("pull request snapshot is not an array")

    rows_by_number = {}
    for pull in pulls:
        if not isinstance(pull, dict):
            raise InvalidInput("pull request snapshot contains a non-object")
        number = positive_number(pull.get("number"))
        if number in rows_by_number:
            raise InvalidInput("pull request snapshot contains duplicate numbers")
        rows_by_number[number] = pull

    selected = rows_by_number.get(event_tuple[0])
    if selected is None or pull_state(selected) != "open":
        raise InvalidInput("event pull request is absent or no longer open")
    if snapshot_event_tuple(selected) != event_tuple:
        raise InvalidInput("event pull request no longer matches the current snapshot")
    selected_base = pull_base_node(selected)
    selected_head = pull_head_node(selected)
    if selected_base[0] != event_repo_id:
        raise InvalidInput("selected pull request targets another repository")
    selected_draft = required_bool(selected.get("draft"), "selected draft state")
    if selected_base[1] in ("main", "develop"):
        return "full"
    if selected_head[0] != event_repo_id:
        return "full"
    if selected_draft:
        # A draft gets an exact new comparison on ready_for_review.
        return "scoped"

    open_rows = []
    for number, pull in rows_by_number.items():
        if pull_state(pull) == "closed":
            continue
        base_node = pull_base_node(pull)
        open_rows.append((number, pull, base_node))

    children = defaultdict(list)
    heads = defaultdict(list)
    for number, pull, base_node in open_rows:
        if number == event_tuple[0]:
            continue
        children[base_node].append((number, pull))
        try:
            heads[pull_head_node(pull)].append((number, pull))
        except InvalidInput:
            # A malformed head on a valid, unrelated base cannot change this chain.
            continue

    heads[selected_head].append((event_tuple[0], selected))
    for rows in heads.values():
        if len(rows) > 1 and any(number == event_tuple[0] for number, _ in rows):
            raise InvalidInput("selected head branch is ambiguous")

    has_ready_descendant = False
    # Include the selected PR's base in the path so a descendant that loops back
    # to it is recognized as a cycle.
    path = [selected_base, selected_head]
    path_set = set(path)
    color = {selected_base: 1, selected_head: 1}
    frames = [(selected_head, selected["head"]["sha"], iter(children.get(selected_head, ())))]
    while frames:
        node, node_sha, iterator = frames[-1]
        try:
            _, pull = next(iterator)
        except StopIteration:
            frames.pop()
            color[node] = 2
            if len(path) > 1:
                path_set.remove(path.pop())
            continue

        child_head = pull_head_node(pull)
        # A fork is subject to separate CI admission and cannot replace a same-repo tip.
        if child_head[0] != event_repo_id:
            continue
        if pull["base"].get("sha") != node_sha:
            raise InvalidInput("reachable pull request is based on a different revision")
        if len(heads.get(child_head, ())) > 1:
            raise InvalidInput("reachable head branch is ambiguous")
        validate_edge(pull)
        draft = pull["draft"]
        if not draft:
            has_ready_descendant = True
        if child_head in path_set:
            raise InvalidInput("reachable pull request branches contain a cycle")
        if color.get(child_head) == 2:
            raise InvalidInput("reachable pull request branch is ambiguous")
        color[child_head] = 1
        path.append(child_head)
        path_set.add(child_head)
        frames.append((child_head, pull["head"]["sha"], iter(children.get(child_head, ()))))

    return "scoped" if has_ready_descendant else "full"


def load_json(path):
    with Path(path).open(encoding="utf-8") as source:
        return json.load(source)


def main(argv=None):
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--event", required=True, help="path to the exact GitHub pull_request event JSON")
    parser.add_argument("--pulls", required=True, help="path to a flattened GitHub open pull request JSON array")
    parser.add_argument("--repository", required=True, help="expected OWNER/REPO")
    args = parser.parse_args(argv)
    try:
        verdict = decide(load_json(args.event), load_json(args.pulls), args.repository)
    except (OSError, UnicodeError, json.JSONDecodeError, InvalidInput, RecursionError, TypeError):
        verdict = "full"
    print(verdict)
    return 0


if __name__ == "__main__":
    sys.exit(main())
