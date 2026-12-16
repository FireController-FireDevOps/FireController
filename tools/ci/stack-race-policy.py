#!/usr/bin/env python3
"""Choose the race policy for one immutable pull-request event and PR snapshot."""

import argparse
import base64
import importlib
import json
import os
import re
import subprocess
import sys
import time
from collections import defaultdict
from functools import lru_cache
from pathlib import Path


exact_ci = importlib.import_module("exact-ci-proof")
DISPATCH_INPUTS = frozenset({"pull", "head", "base", "merge"})


SHA_RE = re.compile(r"^[0-9a-f]{40}$")
IMMUTABLE_GIT_ENDPOINT = re.compile(
    r"git/commits/[0-9a-f]{40}"
    r"|compare/[0-9a-f]{40}\.\.\.[0-9a-f]{40}\?per_page=1"
    r"|contents/\.github/workflows/ci\.yml\?ref=[0-9a-f]{40}"
)
REPOSITORY_RE = re.compile(r"^[^/\s]+/[^/\s]+$")
INVALID_REF_CHARS = set(" ~^:?*[\\")
PROVIDER_READ_ERRORS = (OSError, ValueError, TypeError, AttributeError, KeyError, subprocess.SubprocessError)


class InvalidInput(ValueError):
    """The event or API snapshot cannot safely support a scoped result."""


class BaseRevisionMoved(InvalidInput):
    """The same ready predecessor now compares against a different base SHA."""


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


def decide(event, pulls, expected_repository, contains_upstream):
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
    # Classify protected names as Actions does while keeping Git refs exact.
    if selected_base[1].lower() in ("main", "develop"):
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

    ready = {}
    nonterminal = set()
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
            ready[child_head] = pull
            nonterminal.update(path)
        if child_head in path_set:
            raise InvalidInput("reachable pull request branches contain a cycle")
        if color.get(child_head) == 2:
            raise InvalidInput("reachable pull request branch is ambiguous")
        color[child_head] = 1
        path.append(child_head)
        path_set.add(child_head)
        frames.append((child_head, pull["head"]["sha"], iter(children.get(child_head, ()))))

    for node, tip in ready.items():
        if node in nonterminal:
            continue
        try:
            if contains_upstream(selected, tip):
                return "scoped"
        except PROVIDER_READ_ERRORS:
            # This tip supplied no proof. Other validated tips still may.
            continue
    return "full"


def github_get(repo, endpoint):
    result = subprocess.run(
        ["gh", "api", f"repos/{repo}/{endpoint}"], capture_output=True,
        check=True, text=True, timeout=12,
    )
    return json.loads(result.stdout)


def github_open_pulls(repo):
    result = subprocess.run(
        ["gh", "api", "--paginate", "--slurp", f"repos/{repo}/pulls?state=open&per_page=100"],
        capture_output=True, check=True, text=True, timeout=30,
    )
    pages = json.loads(result.stdout)
    if not isinstance(pages, list) or not pages or not all(isinstance(page, list) for page in pages):
        raise InvalidInput("invalid fresh open pull request inventory")
    return [pull for page in pages for pull in page]


def reader_with_git_cache():
    """Reuse SHA-addressed Git facts while reading the live proof each time."""
    git_fact = lru_cache(maxsize=128)(github_get)

    def read(repo, endpoint):
        if IMMUTABLE_GIT_ENDPOINT.fullmatch(endpoint):
            return git_fact(repo, endpoint)
        return github_get(repo, endpoint)

    return read


def exact_merge(repo, pull, read=None):
    """Resolve GitHub's synthetic merge and verify its two immutable parents."""
    if pull.get("mergeable") is not True:
        raise InvalidInput("GitHub has not provided a mergeable comparison")
    merge = commit(pull.get("merge_commit_sha"))
    parents = (read or github_get)(repo, f"git/commits/{merge}").get("parents", [])
    expected = [pull["base"]["sha"], pull["head"]["sha"]]
    if [item.get("sha") for item in parents] != expected:
        raise InvalidInput("test merge parents differ from the PR comparison")
    return merge


def contains_upstream(repo, upstream, tip, read=None):
    read = read or github_get
    current = read(repo, f"pulls/{tip['number']}")
    if pull_state(current) != "open" or snapshot_event_tuple(current) != snapshot_event_tuple(tip):
        return False
    merge = exact_merge(repo, current, read)
    parents = {current["base"]["sha"], current["head"]["sha"]}
    for revision in {upstream["base"]["sha"], upstream["head"]["sha"]} - parents:
        comparison = read(repo, f"compare/{revision}...{merge}?per_page=1")
        if comparison.get("merge_base_commit", {}).get("sha") != revision:
            return False
    # A develop-only rollout cannot delegate until the default branch receives
    # the trusted close/draft workflow. The descendant's branch must also
    # accept a dispatch if it later becomes the new tip of a shorter stack.
    handler = read(repo, "contents/.github/workflows/stack-tip-change.yml")
    if handler.get("type") != "file":
        return False

    def actions_read(endpoint):
        return read(repo, endpoint.removeprefix(f"repos/{repo}/"))

    return (supports_dispatch(repo, upstream["head"]["sha"], read)
            and exact_ci.has_exact_full_tip_ci(repo, current, merge, actions_read))


def block_entries(lines, indent):
    """Read unquoted block keys at one level of the checked-in workflow style."""
    entries = {}
    for line in lines:
        if not line.strip() or line.lstrip().startswith("#"):
            continue
        if len(line) - len(line.lstrip(" ")) > indent and entries:
            body.append(line)
            continue
        key = re.fullmatch(rf" {{{indent}}}([A-Za-z0-9_.-]+): *(.*?)\s*", line)
        if key is None or key[1] in entries:
            raise InvalidInput("cannot prove the workflow dispatch input mapping")
        body = []
        entries[key[1]] = (key[2], body)
    return entries


def declares_stack_dispatch(workflow):
    def mapping(entries, key, indent):
        value, body = entries.get(key, ("", []))
        return block_entries(body, indent) if not value else {}

    try:
        root = block_entries(workflow.splitlines(), 0)
        events = mapping(root, "on", 2)
        dispatch = mapping(events, "workflow_dispatch", 4)
        inputs = mapping(dispatch, "inputs", 6)
        jobs = mapping(root, "jobs", 2)
        if set(inputs) != DISPATCH_INPUTS or "stack-comparison" not in jobs:
            return False
        for name in inputs:
            fields = mapping(inputs, name, 8)
            if fields.get("type") != ("string", []) or fields.get("required") != ("true", []):
                return False
        return True
    except InvalidInput:
        return False


def supports_dispatch(repo, head, read=None):
    source = (read or github_get)(repo, f"contents/.github/workflows/ci.yml?ref={head}")
    if source.get("type") != "file" or source.get("encoding") != "base64":
        return False
    workflow = base64.b64decode(source["content"]).decode("utf-8")
    return declares_stack_dispatch(workflow)


def affected_predecessors(event, current, pulls, repo):
    """Resolve ready ancestors of the changed stack edge in the live snapshot."""
    transition = event.get("action")
    event_tuple = immutable_event_tuple(event, repo)
    if event_tuple[1] != event_tuple[4]:
        return [], []
    now = snapshot_event_tuple(current)
    if now[:2] != event_tuple[:2] or now[4:7] != event_tuple[4:7]:
        return [], []  # A newer branch topology superseded this event.

    after = [pull for pull in pulls if pull["number"] != current["number"]]
    if pull_state(current) == "open":
        after.append(current)
    head_rows = defaultdict(list)
    for pull in after:
        if pull_state(pull) == "open":
            try:
                head = pull_head_node(pull)
            except InvalidInput:
                # An unusable head has no index key. Keep the row in the graph
                # so decide() still validates it if its base is reachable.
                continue
            head_rows[head].append(pull)

    if transition == "edited":
        change = event.get("changes", {}).get("base")
        if change is None:
            return [], []  # Title and body edits change no stack edge.
        former_ref = branch(change["ref"]["from"])
        commit(change["sha"]["from"])
        if former_ref == event_tuple[2]:
            return [], []  # The event did not change the base ref.
        former_parents = head_rows[event_tuple[1], former_ref]
        if len(former_parents) != 1:
            return [], []
        # Overlay the old branch edge on the live graph only to pick a target.
        # A parent that advanced still needs its current exact comparison.
        former_base = dict(current["base"], ref=former_ref, sha=former_parents[0]["head"]["sha"])
        previous = dict(current, base=former_base)
    elif now[2] != event_tuple[2]:
        return [], []  # The separate retarget event handles the former base.
    elif transition == "closed":
        if pull_state(current) != "closed":
            return [], []
        previous = current
    elif transition == "converted_to_draft":
        if pull_state(current) != "open" or current.get("draft") is not True:
            return [], []
        previous = current
    else:
        return [], []

    visited = {pull_head_node(previous)}
    child = previous
    targets = []
    while (node := pull_base_node(child)) not in visited:
        visited.add(node)
        parents = head_rows[node]
        if len(parents) != 1:
            break
        parent = parents[0]
        if parent["head"]["sha"] != child["base"]["sha"] or node[0] != event_tuple[1]:
            break
        child = parent
        if not parent["draft"] and pull_base_node(parent)[1].lower() not in ("main", "develop"):
            targets.append(parent)
    return targets, after


def recovery_coverage(event, parent, after, repo, contains_upstream):
    """Report whether a surviving tip covers the parent and whether proof was incomplete."""
    parent_event = {"repository": event["repository"], "pull_request": parent}
    incomplete = None

    def observed_proof(upstream, tip):
        nonlocal incomplete
        try:
            return contains_upstream(upstream, tip)
        except PROVIDER_READ_ERRORS as error:
            incomplete = error
            return False

    try:
        return decide(parent_event, after, repo, observed_proof) == "scoped", incomplete
    except InvalidInput as error:
        return False, error


def predecessors_needing_full(event, current, pulls, repo, contains_upstream):
    """Initial recovery treats missing positive coverage conservatively."""
    targets, after = affected_predecessors(event, current, pulls, repo)
    return [parent for parent in targets
            if not recovery_coverage(event, parent, after, repo, contains_upstream)[0]]


def same_predecessor(expected, observed):
    # Only the base SHA may change. The PR, repositories, refs, head SHA
    # and draft state remain bound to the originally selected predecessor.
    return expected[:3] == observed[:3] and expected[4:] == observed[4:]


def refresh_tip(repo, event, pulls):
    number = positive_number(event["pull_request"]["number"])
    repo_id = event["repository"]["id"]
    current = github_get(repo, f"pulls/{number}")
    read = reader_with_git_cache()

    def proof(upstream, tip):
        return contains_upstream(repo, upstream, tip, read)

    targets = predecessors_needing_full(event, current, pulls, repo, proof)
    failures = []
    moved = []
    for target in targets:
        try:
            dispatch_full(repo, repo_id, target)
        except BaseRevisionMoved:
            moved.append(target)
        except PROVIDER_READ_ERRORS as error:
            failures.append(f"PR #{target['number']}: {error}")
    if moved:
        failures.extend(refresh_moved_bases(repo, event, number, moved, proof))
    if failures:
        raise InvalidInput("could not refresh " + "; ".join(failures))


def refresh_moved_bases(repo, event, number, moved, proof):
    """Recompute the affected chain once, without admitting new predecessors."""
    try:
        pulls = github_open_pulls(repo)
        current = github_get(repo, f"pulls/{number}")
        targets, after = affected_predecessors(event, current, pulls, repo)
        by_number = {target["number"]: target for target in targets}
    except PROVIDER_READ_ERRORS as error:
        numbers = ", ".join(f"#{target['number']}" for target in moved)
        return [f"PRs {numbers}: fresh recovery inventory unavailable: {error}"]

    failures = []
    for target in moved:
        fresh = by_number.get(target["number"])
        try:
            if fresh is None or not same_predecessor(snapshot_event_tuple(target), snapshot_event_tuple(fresh)):
                raise InvalidInput("the same ready predecessor is no longer provable in the affected chain")
            covered, incomplete = recovery_coverage(event, fresh, after, repo, proof)
            if covered:
                print(f"PR #{target['number']} already has exact full coverage from a remaining tip.")
                continue
            if incomplete is not None:
                raise InvalidInput(f"could not determine coverage for the fresh comparison: {incomplete}")
            dispatch_full(repo, event["repository"]["id"], fresh)
        except PROVIDER_READ_ERRORS as error:
            failures.append(f"PR #{target['number']}: {error}")
    return failures


def dispatch_full(repo, repo_id, target):
    endpoint = f"pulls/{target['number']}"
    fresh = github_get(repo, endpoint)
    for _ in range(3):
        if fresh.get("mergeable") is not None:
            break
        time.sleep(2)
        fresh = github_get(repo, endpoint)
    verify_stack_target(fresh, repo_id)
    expected, observed = snapshot_event_tuple(target), snapshot_event_tuple(fresh)
    if observed != expected:
        if same_predecessor(expected, observed):
            raise BaseRevisionMoved("the predecessor's base revision moved before dispatch")
        raise InvalidInput("the predecessor moved before dispatch")
    if not supports_dispatch(repo, fresh["head"]["sha"]):
        raise InvalidInput("predecessor lacks the exact stack dispatch input contract")
    merge = exact_merge(repo, fresh)
    payload = {"ref": target["head"]["ref"], "inputs": {
        "pull": str(target["number"]), "head": target["head"]["sha"],
        "base": target["base"]["sha"], "merge": merge,
    }}
    subprocess.run(
        ["gh", "api", "--method", "POST", f"repos/{repo}/actions/workflows/ci.yml/dispatches",
         "--input", "-"], input=json.dumps(payload), check=True, text=True, timeout=20,
    )
    print(f"GitHub accepted full stack CI request for PR #{target['number']} at {merge}; qualification pending.")
    # Dispatch acceptance is not admission. Detect a move while the request
    # was in flight; the dispatched verifier still guards later movement.
    accepted = github_get(repo, endpoint)
    verify_stack_target(accepted, repo_id)
    accepted_comparison = snapshot_event_tuple(accepted)
    if accepted_comparison != expected:
        if same_predecessor(expected, accepted_comparison):
            raise BaseRevisionMoved("the predecessor's base revision moved after dispatch acceptance")
        raise InvalidInput("the predecessor moved after dispatch acceptance")


def verify_stack_target(pull, repo_id):
    if (pull_state(pull) != "open" or pull.get("draft") is not False
            or pull_head_node(pull)[0] != repo_id
            or pull_base_node(pull)[0] != repo_id
            or pull_base_node(pull)[1].lower() in ("main", "develop")):
        raise InvalidInput("the requested PR is not a ready same-repository stack comparison")


def verify_dispatch(repo, event, event_head, event_ref):
    inputs = event["inputs"]
    number_text = inputs["pull"]
    if not isinstance(number_text, str) or not re.fullmatch(r"[1-9][0-9]*", number_text):
        raise InvalidInput("invalid dispatch PR number")
    number = int(number_text)
    repository_id, repository_name = repository(event["repository"])
    if repository_name != repo.casefold():
        raise InvalidInput("dispatch belongs to another repository")
    head, base, merge = (commit(inputs[name]) for name in ("head", "base", "merge"))
    mismatch = "the dispatch does not match the current immutable stack comparison"
    endpoint = f"pulls/{number}"
    for attempt in range(4):
        current = github_get(repo, endpoint)
        verify_stack_target(current, repository_id)
        if (current["number"] != number or head != event_head or head != current["head"]["sha"]
                or event_ref != f"refs/heads/{current['head']['ref']}"):
            raise InvalidInput(mismatch)
        current_base = commit(current["base"]["sha"])
        if base != current_base:
            # Only offer recovery for the original exact merge, never for an
            # unrelated payload that merely names the current head.
            parents = github_get(repo, f"git/commits/{merge}").get("parents", [])
            if [item.get("sha") for item in parents] != [base, head]:
                raise InvalidInput(mismatch)
            raise InvalidInput(
                f"PR #{number} base advanced from {base} to {current_base} before qualification. "
                "Use a fresh pull-request comparison event for full CI; "
                "do not rerun this stale dispatch."
            )
        if current.get("mergeable") is not None or attempt == 3:
            break
        time.sleep(2)
    if merge != exact_merge(repo, current):
        raise InvalidInput(mismatch)
    return merge


def load_json(path):
    with Path(path).open(encoding="utf-8") as source:
        return json.load(source)


def main(argv=None):
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--event", required=True, help="path to the exact GitHub pull_request event JSON")
    parser.add_argument("--pulls", help="path to a flattened GitHub open pull request JSON array")
    parser.add_argument("--repository", required=True, help="expected OWNER/REPO")
    parser.add_argument("--mode", choices=("scope", "refresh", "verify-dispatch"), default="scope")
    args = parser.parse_args(argv)
    try:
        event = load_json(args.event)
        if args.mode == "verify-dispatch":
            merge = verify_dispatch(args.repository, event, os.environ["GITHUB_SHA"], os.environ["GITHUB_REF"])
            print(f"merge={merge}")
            return 0
        pulls = load_json(args.pulls)
        if args.mode == "refresh":
            refresh_tip(args.repository, event, pulls)
            return 0
        # A topology change must not depend on an automatic branch-selected
        # workflow. Keep ordinary full checks on ready comparisons.
        verdict = decide(event, pulls, args.repository, lambda *_: False)
    except (OSError, UnicodeError, json.JSONDecodeError, InvalidInput, RecursionError,
            TypeError, AttributeError, KeyError, subprocess.SubprocessError) as error:
        if args.mode != "scope":
            print(f"Stack CI {args.mode} failed: {error}", file=sys.stderr)
            return 1
        verdict = "full"
    print(verdict)
    return 0


if __name__ == "__main__":
    sys.exit(main())
