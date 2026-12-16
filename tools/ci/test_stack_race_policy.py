"""Focused proofs for conservative CI policy selection over a pull-request stack."""

import contextlib
import importlib.util
import io
import json
from pathlib import Path
import subprocess
import tempfile
import unittest
from unittest.mock import call, patch


SCRIPT = Path(__file__).with_name("stack-race-policy.py")
SPEC = importlib.util.spec_from_file_location("stack_race_policy", SCRIPT)
policy = importlib.util.module_from_spec(SPEC)
SPEC.loader.exec_module(policy)

REPOSITORY = {"id": 41, "full_name": "FireController/FireController"}
FORK = {"id": 92, "full_name": "benhook1013/FireController"}
OTHER = {"id": 77, "full_name": "someone/Other"}


def sha(char):
    return char * 40


def pull(number, base_ref, head_ref, *, base_repo=REPOSITORY, head_repo=REPOSITORY,
         base_sha=None, head_sha=None, draft=False):
    return {
        "number": number,
        "state": "open",
        "draft": draft,
        "base": {
            "ref": base_ref,
            "sha": base_sha or sha("a"),
            "repo": dict(base_repo),
        },
        "head": {
            "ref": head_ref,
            "sha": head_sha or sha("b"),
            "repo": dict(head_repo),
        },
    }


def event_for(selected):
    return {
        "number": selected["number"],
        "repository": dict(REPOSITORY),
        "pull_request": {
            "number": selected["number"],
            "base": dict(selected["base"]),
            "head": dict(selected["head"]),
            "draft": selected["draft"],
        },
    }


def decide(event, pulls, repo):
    return policy.decide(event, pulls, repo, lambda *_: True)


def refresh_candidates(event, current, pulls, repo):
    return policy.predecessors_needing_full(event, current, pulls, repo, lambda *_: True)


class StackRacePolicyTests(unittest.TestCase):
    def test_shared_reader_caches_only_sha_addressed_git_facts(self):
        repo = REPOSITORY["full_name"]
        immutable = [
            f"git/commits/{sha('a')}", f"compare/{sha('a')}...{sha('b')}?per_page=1",
            f"contents/.github/workflows/ci.yml?ref={sha('a')}",
        ]
        mutable = [
            "pulls/12", "contents/.github/workflows/stack-tip-change.yml",
            "contents/.github/workflows/ci.yml?ref=main", "actions/workflows/ci.yml/runs",
            "actions/runs/34", "actions/runs/34/artifacts", "actions/runs/34/attempts/1/jobs",
        ]
        with patch.object(policy, "github_get", side_effect=lambda _repo, _path: object()) as get:
            read = policy.reader_with_git_cache()
            for endpoint in immutable:
                self.assertIs(read(repo, endpoint), read(repo, endpoint))
            for endpoint in mutable:
                self.assertIsNot(read(repo, endpoint), read(repo, endpoint))
        self.assertEqual(get.call_count, len(immutable) + 2 * len(mutable))

    def test_only_the_deepest_ready_comparison_can_supply_upstream_coverage(self):
        selected = pull(12, "stack/parent", "stack/child", head_sha=sha("b"))
        child = pull(13, "stack/child", "stack/middle", base_sha=sha("b"), head_sha=sha("c"))
        tip = pull(14, "stack/middle", "stack/tip", base_sha=sha("c"), head_sha=sha("d"))
        candidates = []

        def contains(_upstream, candidate):
            candidates.append(candidate["number"])
            return False

        self.assertEqual(policy.decide(event_for(selected), [selected, child, tip],
                                       REPOSITORY["full_name"], contains), "full")
        self.assertEqual(candidates, [14])

    def test_indeterminate_terminal_tip_still_checks_next_tip_for_exact_proof(self):
        selected = pull(12, "stack/parent", "stack/child", head_sha=sha("b"))
        first = pull(13, "stack/child", "stack/first", base_sha=sha("b"), head_sha=sha("c"))
        second = pull(14, "stack/child", "stack/second", base_sha=sha("b"), head_sha=sha("d"))
        merge = sha("e")
        second_current = dict(second, mergeable=True, merge_commit_sha=merge)
        repo = REPOSITORY["full_name"]
        replies = {
            "pulls/13": dict(first, mergeable=None),
            "pulls/14": second_current,
            f"git/commits/{merge}": {"parents": [{"sha": sha("b")}, {"sha": sha("d")}]},
            f"compare/{sha('a')}...{merge}?per_page=1": {"merge_base_commit": {"sha": sha("a")}},
            "contents/.github/workflows/stack-tip-change.yml": {"type": "file"},
        }
        for exact, mode in ((True, "scoped"), (False, "full")):
            with (self.subTest(mode=mode),
                  patch.object(policy, "github_get", side_effect=lambda _repo, path: replies[path]) as read,
                  patch.object(policy, "supports_dispatch", return_value=True),
                  patch.object(policy.exact_ci, "has_exact_full_tip_ci", return_value=exact) as proof):
                result = policy.decide(
                    event_for(selected), [selected, first, second], repo,
                    lambda upstream, tip: policy.contains_upstream(repo, upstream, tip),
                )
                self.assertEqual(result, mode)
                self.assertEqual([call.args[1] for call in read.call_args_list][:2], ["pulls/13", "pulls/14"])
                proof.assert_called_once()
                self.assertEqual(proof.call_args.args[:3], (repo, second_current, merge))

    def test_github_tip_comparison_must_include_both_upstream_revisions(self):
        selected = pull(12, "stack/parent", "stack/child", head_sha=sha("b"))
        tip = pull(14, "stack/middle", "stack/tip", base_sha=sha("c"), head_sha=sha("d"))
        current = dict(tip, mergeable=True, merge_commit_sha=sha("e"))
        responses = {
            "pulls/14": current,
            f"git/commits/{sha('e')}": {"parents": [{"sha": sha("c")}, {"sha": sha("d")}]},
            f"compare/{sha('a')}...{sha('e')}?per_page=1": {"merge_base_commit": {"sha": sha("a")}},
            f"compare/{sha('b')}...{sha('e')}?per_page=1": {"merge_base_commit": {"sha": sha("a")}},
            "contents/.github/workflows/stack-tip-change.yml": {"type": "file"},
        }
        with patch.object(policy, "github_get", side_effect=lambda _repo, path: responses[path]):
            self.assertFalse(policy.contains_upstream(REPOSITORY["full_name"], selected, tip))
            responses[f"compare/{sha('b')}...{sha('e')}?per_page=1"]["merge_base_commit"]["sha"] = sha("b")
            with (patch.object(policy, "supports_dispatch", return_value=True),
                  patch.object(policy.exact_ci, "has_exact_full_tip_ci", return_value=True)):
                self.assertTrue(policy.contains_upstream(REPOSITORY["full_name"], selected, tip))
            with (patch.object(policy, "supports_dispatch", return_value=True),
                  patch.object(policy.exact_ci, "has_exact_full_tip_ci", return_value=False)):
                self.assertFalse(policy.contains_upstream(REPOSITORY["full_name"], selected, tip))
            with patch.object(policy, "supports_dispatch", return_value=False):
                self.assertFalse(policy.contains_upstream(REPOSITORY["full_name"], selected, tip))
            responses[f"git/commits/{sha('e')}"]["parents"].reverse()
            with self.assertRaises(policy.InvalidInput):
                policy.contains_upstream(REPOSITORY["full_name"], selected, tip)

    def test_canonical_dispatch_declares_all_input_names_as_required_strings(self):
        workflow = (SCRIPT.parents[2] / ".github/workflows/ci.yml").read_text()
        self.assertTrue(policy.declares_stack_dispatch(workflow))
        for name in sorted(policy.DISPATCH_INPUTS):
            with self.subTest(input_name=name):
                self.assertFalse(policy.declares_stack_dispatch(
                    workflow.replace(f"      {name}:\n", f"      legacy_{name}:\n", 1),
                ))
        wrong_type = workflow.replace("        type: string", "        type: boolean", 1)
        self.assertFalse(policy.declares_stack_dispatch(wrong_type))

    def test_concurrent_tip_close_and_draft_bridge_retarget_still_refresh_former_predecessor(self):
        upstream = pull(12, "stack/parent", "stack/upstream", head_sha=sha("b"))
        bridge = pull(13, "develop", "stack/draft", base_sha=sha("f"), head_sha=sha("c"), draft=True)
        closed = pull(14, "stack/draft", "stack/tip", base_sha=sha("c"), head_sha=sha("d"))
        closed["state"] = "closed"
        edit = dict(event_for(bridge), action="edited", changes={
            "base": {"ref": {"from": "stack/upstream"}, "sha": {"from": sha("b")}},
        })
        close = dict(event_for(closed), action="closed")
        live = [upstream, bridge]
        repo = REPOSITORY["full_name"]
        self.assertEqual(refresh_candidates(close, closed, live, repo), [])
        self.assertEqual(refresh_candidates(edit, bridge, live, repo), [upstream])

    def test_edit_away_rechecks_an_upstream_pr_after_its_draft_bridge_returns(self):
        upstream = pull(12, "stack/parent", "stack/upstream", head_sha=sha("b"))
        away = pull(13, "develop", "stack/draft", base_sha=sha("f"), head_sha=sha("c"), draft=True)
        returned = dict(away, base=dict(away["base"], ref="stack/upstream", sha=sha("b")))
        tip = pull(14, "stack/draft", "stack/tip", base_sha=sha("c"), head_sha=sha("d"))
        closed = dict(tip, state="closed")
        edit_away = dict(event_for(away), action="edited", changes={
            "base": {"ref": {"from": "stack/upstream"}, "sha": {"from": sha("b")}},
        })
        edit_back = dict(event_for(returned), action="edited", changes={
            "base": {"ref": {"from": "develop"}, "sha": {"from": sha("f")}},
        })
        repo = REPOSITORY["full_name"]
        self.assertEqual(refresh_candidates(dict(event_for(closed), action="closed"),
                                            closed, [upstream, away], repo), [])
        self.assertEqual(refresh_candidates(edit_back, returned, [upstream, returned], repo), [])
        self.assertEqual(refresh_candidates(edit_away, returned, [upstream, returned], repo), [upstream])
        self.assertEqual(refresh_candidates(edit_away, returned, [upstream, returned, tip], repo), [])

    def test_reachable_unusable_head_cannot_grant_scope_or_suppress_exact_recovery(self):
        upstream = pull(12, "stack/parent", "stack/upstream", head_sha=sha("b"))
        tip = pull(13, "stack/upstream", "stack/tip", base_sha=sha("b"), head_sha=sha("c"))
        fork = pull(90, "stack/upstream", "retired-fork", base_sha=sha("b"), head_repo=FORK)
        fork["head"]["repo"] = None
        closed = dict(tip, state="closed")
        event = dict(event_for(closed), action="closed")
        repo = REPOSITORY["full_name"]
        with self.assertRaises(policy.InvalidInput):
            decide(event_for(upstream), [upstream, fork], repo)
        self.assertEqual(refresh_candidates(event, closed, [upstream, fork], repo), [upstream])

    def test_close_or_draft_selects_nearest_ready_ancestor_once_no_other_tip_qualifies(self):
        upstream = pull(12, "stack/parent", "stack/upstream", head_sha=sha("b"))
        bridge = pull(13, "stack/upstream", "stack/draft", base_sha=sha("b"), head_sha=sha("c"), draft=True)
        tip = pull(14, "stack/draft", "stack/tip", base_sha=sha("c"), head_sha=sha("d"))
        sibling = pull(15, "stack/draft", "stack/other", base_sha=sha("c"), head_sha=sha("e"))
        for action, transition in (("closed", {"state": "closed"}), ("converted_to_draft", {"draft": True})):
            with self.subTest(action=action):
                current = dict(tip, **transition)
                event = dict(event_for(current), action=action)
                self.assertEqual(refresh_candidates(event, current, [upstream, bridge],
                                                            REPOSITORY["full_name"]), [upstream])
                self.assertEqual(refresh_candidates(event, current, [upstream, bridge, sibling],
                                                            REPOSITORY["full_name"]), [])
                self.assertEqual(refresh_candidates(event, tip, [upstream, bridge],
                                                            REPOSITORY["full_name"]), [])

    def test_retarget_refreshes_the_former_predecessor_only_when_it_loses_its_last_ready_tip(self):
        upstream = pull(12, "stack/parent", "stack/upstream", head_sha=sha("b"))
        departed = pull(13, "main", "stack/departed", base_sha=sha("e"), head_sha=sha("c"))
        other_tip = pull(14, "stack/upstream", "stack/other", base_sha=sha("b"), head_sha=sha("d"))
        event = dict(event_for(departed), action="edited", changes={
            "base": {"ref": {"from": "stack/upstream"}, "sha": {"from": sha("b")}},
        })
        self.assertEqual(refresh_candidates(event, departed, [upstream], REPOSITORY["full_name"]),
                         [upstream])
        self.assertEqual(refresh_candidates(event, departed, [upstream, other_tip],
                                                    REPOSITORY["full_name"]), [])
        title_edit = dict(event, changes={"title": {"from": "old title"}})
        self.assertEqual(refresh_candidates(title_edit, departed, [upstream],
                                                    REPOSITORY["full_name"]), [])
        returned = dict(departed, base=dict(departed["base"], ref="stack/upstream", sha=sha("b")))
        self.assertEqual(refresh_candidates(event, returned, [upstream],
                                                    REPOSITORY["full_name"]), [])

    def test_refresh_checks_earlier_predecessors_even_when_the_nearest_keeps_exact_coverage(self):
        with tempfile.TemporaryDirectory() as directory:
            def git(*args):
                return subprocess.check_output(
                    ["git", "-c", "user.name=CI fixture", "-c", "user.email=ci@example.invalid", *args],
                    cwd=directory, text=True,
                ).strip()

            def commit(label, *parents):
                parent_args = [arg for parent in parents for arg in ("-p", parent)]
                return git("commit-tree", "4b825dc642cb6eb9a060e54bf8d69288fbee4904",
                           "-m", label, *parent_args)

            def comparison(row):
                merge = commit(f"test merge {row['number']}", row["base"]["sha"], row["head"]["sha"])
                return dict(row, mergeable=True, merge_commit_sha=merge)

            git("init", "--quiet", "--object-format=sha1")
            root = commit("root")
            base_a = commit("advanced base of A", root)
            head_a = commit("A did not absorb its advanced base", root)
            head_b = commit("B contains A's head but not its base", head_a)
            head_c = commit("departed tip includes A's base", head_b, base_a)
            head_d = commit("remaining tip covers B only", head_b)
            head_e = commit("remaining tip covers both A and B", head_b, base_a)

            a = pull(12, "stack/parent", "stack/a", base_sha=base_a, head_sha=head_a)
            b = pull(13, "stack/a", "stack/b", base_sha=head_a, head_sha=head_b)
            c = pull(14, "stack/b", "stack/departed", base_sha=head_b, head_sha=head_c)
            d = pull(15, "stack/b", "stack/remaining", base_sha=head_b, head_sha=head_d)
            e = pull(16, "stack/b", "stack/complete", base_sha=head_b, head_sha=head_e)
            closed = dict(c, state="closed")
            event = dict(event_for(closed), action="closed")
            repo = REPOSITORY["full_name"]
            comparisons = {str(row["number"]): comparison(row) for row in (a, b, c, d, e)}

            def read(_repo, endpoint):
                category, argument = endpoint.split("/", 1)
                if category == "pulls":
                    return comparisons[argument]
                if category == "git":
                    merge = argument.removeprefix("commits/")
                    return {"parents": [{"sha": revision} for revision in git("show", "-s", "--format=%P", merge).split()]}
                if category == "compare":
                    left, right = argument.split("?", 1)[0].split("...")
                    return {"merge_base_commit": {"sha": git("merge-base", left, right)}}
                self.assertEqual(endpoint, "contents/.github/workflows/stack-tip-change.yml")
                return {"type": "file"}

            def proof(upstream, tip):
                return policy.contains_upstream(repo, upstream, tip, read)

            with (patch.object(policy, "supports_dispatch", return_value=True),
                  patch.object(policy.exact_ci, "has_exact_full_tip_ci", return_value=True)):
                self.assertTrue(proof(a, c))
                self.assertTrue(proof(b, d))
                self.assertFalse(proof(a, d))
                self.assertEqual(policy.predecessors_needing_full(event, closed, [a, b, d], repo, proof), [a])
                self.assertEqual(policy.predecessors_needing_full(event, closed, [a, b], repo, proof), [b, a])
                self.assertEqual(policy.predecessors_needing_full(event, closed, [a, b, e], repo, proof), [])

    def test_draft_leaf_removal_with_an_exact_surviving_tip_does_not_refresh(self):
        predecessor = pull(12, "stack/parent", "stack/upstream", head_sha=sha("b"))
        draft = pull(13, "stack/upstream", "stack/departed", base_sha=sha("b"), head_sha=sha("c"), draft=True)
        other = pull(14, "stack/upstream", "stack/other", base_sha=sha("b"), head_sha=sha("d"))
        closed = dict(draft, state="closed")
        event = dict(event_for(closed), action="closed")
        self.assertEqual(policy.predecessors_needing_full(event, closed, [predecessor, other],
                                                        REPOSITORY["full_name"], lambda *_: True), [])

    def test_refresh_attempts_other_exact_targets_when_one_dispatch_fails(self):
        earlier = pull(12, "stack/parent", "stack/earlier", head_sha=sha("b"))
        nearest = pull(13, "stack/earlier", "stack/nearest", base_sha=sha("b"), head_sha=sha("c"))
        tip = pull(14, "stack/nearest", "stack/tip", base_sha=sha("c"), head_sha=sha("d"))
        closed = dict(tip, state="closed")
        event = dict(event_for(closed), action="closed")
        repo = REPOSITORY["full_name"]
        with (patch.object(policy, "github_get", return_value=closed),
              patch.object(policy, "contains_upstream", return_value=False),
              patch.object(policy, "dispatch_full", side_effect=[policy.InvalidInput("moved"), None]) as dispatch):
            with self.assertRaisesRegex(policy.InvalidInput, "PR #13: moved"):
                policy.refresh_tip(repo, event, [earlier, nearest])
        self.assertEqual([call.args[2]["number"] for call in dispatch.call_args_list], [13, 12])

    def test_invalid_predecessor_read_does_not_prevent_dispatch_of_another_exact_target(self):
        earlier = pull(12, "stack/parent", "stack/earlier", head_sha=sha("b"))
        nearest = pull(13, "stack/earlier", "stack/nearest", base_sha=sha("b"), head_sha=sha("c"))
        tip = pull(14, "stack/nearest", "stack/tip", base_sha=sha("c"), head_sha=sha("d"))
        closed = dict(tip, state="closed")
        event = dict(event_for(closed), action="closed")
        repo = REPOSITORY["full_name"]
        api = {
            "pulls/14": closed,
            "pulls/12": dict(earlier, mergeable=True, merge_commit_sha=sha("e")),
            f"git/commits/{sha('e')}": {"parents": [{"sha": sha("a")}, {"sha": sha("b")}]},
        }
        for failure in (json.JSONDecodeError("empty response", "", 0), [], {}):
            with self.subTest(failure=failure):
                def read(_repo, endpoint):
                    if endpoint != "pulls/13":
                        return api[endpoint]
                    if isinstance(failure, Exception):
                        raise failure
                    return failure

                with (patch.object(policy, "github_get", side_effect=read),
                      patch.object(policy, "supports_dispatch", return_value=True),
                      patch.object(policy.subprocess, "run") as run,
                      contextlib.redirect_stdout(io.StringIO())):
                    with self.assertRaisesRegex(policy.InvalidInput, "PR #13"):
                        policy.refresh_tip(repo, event, [earlier, nearest])
                run.assert_called_once()
                self.assertEqual(json.loads(run.call_args.kwargs["input"]), {
                    "ref": "stack/earlier",
                    "inputs": {"pull": "12", "head": sha("b"), "base": sha("a"), "merge": sha("e")},
                })

    def test_retarget_dispatch_uses_the_former_predecessors_current_exact_comparison(self):
        upstream = pull(12, "stack/parent", "stack/upstream", head_sha=sha("d"))
        moved = pull(13, "main", "stack/departed", base_sha=sha("e"), head_sha=sha("c"))
        moved_again = dict(moved, base=dict(moved["base"], ref="develop", sha=sha("f")))
        event = dict(event_for(moved), action="edited", changes={
            "base": {"ref": {"from": "stack/upstream"}, "sha": {"from": sha("b")}},
        })
        api = {
            "pulls/13": moved_again,
            "pulls/12": dict(upstream, mergeable=True, merge_commit_sha=sha("e")),
            f"git/commits/{sha('e')}": {"parents": [{"sha": sha("a")}, {"sha": sha("d")}]},
        }
        with (patch.object(policy, "github_get", side_effect=lambda _repo, path: api[path]),
              patch.object(policy, "supports_dispatch", return_value=True),
              patch.object(policy.subprocess, "run") as run,
              contextlib.redirect_stdout(io.StringIO())):
            policy.refresh_tip(REPOSITORY["full_name"], event, [upstream])
        run.assert_called_once()
        self.assertEqual(json.loads(run.call_args.kwargs["input"]), {
            "ref": "stack/upstream",
            "inputs": {"pull": "12", "head": sha("d"), "base": sha("a"), "merge": sha("e")},
        })

    def test_dispatch_requires_current_exact_head_base_merge_and_same_repository(self):
        tip = pull(12, "stack/parent", "stack/tip", head_sha=sha("b"))
        current = dict(tip, mergeable=True, merge_commit_sha=sha("c"))
        event = {"repository": REPOSITORY, "inputs": {
            "pull": "12", "head": sha("b"), "base": sha("a"), "merge": sha("c"),
        }}

        def github(_repo, endpoint):
            if endpoint == "pulls/12":
                return current
            self.assertEqual(endpoint, f"git/commits/{sha('c')}")
            return {"parents": [{"sha": sha("a")}, {"sha": sha("b")}]}

        with patch.object(policy, "github_get", side_effect=github):
            self.assertEqual(policy.verify_dispatch(REPOSITORY["full_name"], event, sha("b"),
                                                    "refs/heads/stack/tip"), sha("c"))
            with self.assertRaises(policy.InvalidInput):
                policy.verify_dispatch(REPOSITORY["full_name"], event, sha("d"), "refs/heads/stack/tip")
            current["draft"] = True
            with self.assertRaises(policy.InvalidInput):
                policy.verify_dispatch(REPOSITORY["full_name"], event, sha("b"), "refs/heads/stack/tip")

    def test_dispatch_polls_null_mergeability_and_revalidates_the_comparison(self):
        repo = REPOSITORY["full_name"]
        pending = dict(pull(12, "stack/parent", "stack/tip", head_sha=sha("b")), mergeable=None)
        ready = dict(pending, mergeable=True, merge_commit_sha=sha("c"))
        event = {"repository": REPOSITORY, "inputs": {
            "pull": "12", "head": sha("b"), "base": sha("a"), "merge": sha("c"),
        }}
        ref = "refs/heads/stack/tip"
        parents = {"parents": [{"sha": sha("a")}, {"sha": sha("b")}]}
        with (patch.object(policy, "github_get", side_effect=[pending, ready, parents]) as read,
              patch.object(policy.time, "sleep") as sleep):
            self.assertEqual(policy.verify_dispatch(repo, event, sha("b"), ref), sha("c"))
            self.assertEqual(read.call_args_list, [call(repo, "pulls/12")] * 2 + [
                call(repo, f"git/commits/{sha('c')}"),
            ])
            sleep.assert_called_once_with(2)
        with (patch.object(policy, "github_get", side_effect=[pending, dict(ready, draft=True)]),
              patch.object(policy.time, "sleep"),
              self.assertRaisesRegex(policy.InvalidInput, "not a ready same-repository")):
            policy.verify_dispatch(repo, event, sha("b"), ref)
        with (patch.object(policy, "github_get", return_value=pending) as read,
              patch.object(policy.time, "sleep") as sleep,
              self.assertRaisesRegex(policy.InvalidInput, "not provided a mergeable comparison")):
            policy.verify_dispatch(repo, event, sha("b"), ref)
        self.assertEqual(read.call_count, 4)
        self.assertEqual(sleep.call_count, 3)

    def test_queued_dispatch_base_drift_reports_recovery_for_only_the_exact_old_comparison(self):
        repo = REPOSITORY["full_name"]
        current = pull(12, "stack/parent", "stack/tip", base_sha=sha("e"), head_sha=sha("b"))
        event = {"repository": REPOSITORY, "inputs": {
            "pull": "12", "head": sha("b"), "base": sha("a"), "merge": sha("c"),
        }}
        ref = "refs/heads/stack/tip"
        original_merge = {"parents": [{"sha": sha("a")}, {"sha": sha("b")}]}
        with patch.object(policy, "github_get", side_effect=[current, original_merge]) as read:
            with self.assertRaisesRegex(
                policy.InvalidInput,
                f"PR #12 base advanced from {sha('a')} to {sha('e')}"
                r".*Use a fresh pull-request comparison event for full CI.*do not rerun this stale dispatch",
            ):
                policy.verify_dispatch(repo, event, sha("b"), ref)
            self.assertEqual(read.call_args_list, [call(repo, "pulls/12"), call(repo, f"git/commits/{sha('c')}")])

        for head, event_ref, responses in (
            (sha("d"), ref, [current]),
            (sha("b"), "refs/heads/stack/other", [current]),
            (sha("b"), ref, [current, {"parents": [{"sha": sha("d")}, {"sha": sha("b")}]}]),
        ):
            with (self.subTest(head=head, event_ref=event_ref, responses=responses),
                  patch.object(policy, "github_get", side_effect=responses),
                  self.assertRaisesRegex(policy.InvalidInput, "does not match the current immutable")):
                policy.verify_dispatch(repo, event, head, event_ref)

    def test_close_dispatch_pins_predecessor_despite_an_unrelated_retired_fork(self):
        predecessor = pull(12, "stack/parent", "stack/upstream", head_sha=sha("b"))
        tip = pull(13, "stack/upstream", "stack/tip", base_sha=sha("b"), head_sha=sha("c"))
        retired_fork = pull(90, "main", "retired-fork-work", head_repo=FORK)
        retired_fork["head"]["repo"] = None  # Github retains the open PR after fork removal.
        current = dict(tip, state="closed")
        event = dict(event_for(current), action="closed")
        api = {
            "pulls/13": current,
            "pulls/12": dict(predecessor, mergeable=True, merge_commit_sha=sha("d")),
            f"git/commits/{sha('d')}": {"parents": [{"sha": sha("a")}, {"sha": sha("b")}]},
        }
        with (patch.object(policy, "github_get", side_effect=lambda _repo, path: api[path]),
              patch.object(policy, "supports_dispatch", return_value=True),
              patch.object(policy.subprocess, "run") as run,
              contextlib.redirect_stdout(io.StringIO())):
            policy.refresh_tip(REPOSITORY["full_name"], event, [predecessor, retired_fork])
        run.assert_called_once()
        command = run.call_args.args[0]
        self.assertIn("repos/FireController/FireController/actions/workflows/ci.yml/dispatches", command)
        self.assertEqual(json.loads(run.call_args.kwargs["input"]), {
            "ref": "stack/upstream",
            "inputs": {"pull": "12", "head": sha("b"), "base": sha("a"), "merge": sha("d")},
        })

    def test_base_revision_drift_uses_one_fresh_chain_and_only_dispatches_the_new_exact_merge(self):
        repo = REPOSITORY["full_name"]
        predecessor = pull(12, "stack/parent", "stack/upstream", head_sha=sha("b"))
        closed = dict(pull(13, "stack/upstream", "stack/tip", base_sha=sha("b")), state="closed")
        fresh = dict(predecessor, base=dict(predecessor["base"], sha=sha("e")),
                     mergeable=True, merge_commit_sha=sha("f"))
        event = dict(event_for(closed), action="closed")
        api = {
            "pulls/13": closed,
            "pulls/12": fresh,
            f"git/commits/{sha('f')}": {"parents": [{"sha": sha("e")}, {"sha": sha("b")}]},
        }
        with (patch.object(policy, "github_get", side_effect=lambda _repo, path: api[path]) as read,
              patch.object(policy, "github_open_pulls", return_value=[fresh]) as inventory,
              patch.object(policy, "supports_dispatch", return_value=True),
              patch.object(policy.subprocess, "run") as run,
              contextlib.redirect_stdout(io.StringIO())):
            policy.refresh_tip(repo, event, [predecessor])
        inventory.assert_called_once_with(repo)
        self.assertEqual(read.call_args_list.count(call(repo, "pulls/13")), 2)
        run.assert_called_once()
        self.assertEqual(json.loads(run.call_args.kwargs["input"]), {
            "ref": "stack/upstream",
            "inputs": {"pull": "12", "head": sha("b"), "base": sha("e"), "merge": sha("f")},
        })

    def test_dispatch_acceptance_with_base_move_refreshes_exact_predecessor_once(self):
        repo = REPOSITORY["full_name"]
        prior = pull(12, "stack/parent", "stack/upstream", head_sha=sha("b"))
        prior = dict(prior, mergeable=True, merge_commit_sha=sha("d"))
        fresh = dict(prior, base=dict(prior["base"], sha=sha("e")), merge_commit_sha=sha("f"))
        moved_twice = dict(fresh, base=dict(fresh["base"], sha=sha("c")))
        closed = dict(pull(13, "stack/upstream", "stack/tip", base_sha=sha("b")), state="closed")
        event = dict(event_for(closed), action="closed")
        for second_accepted in (fresh, moved_twice):
            with self.subTest(second_accepted=second_accepted):
                observations = iter([prior, fresh, fresh, second_accepted])

                def read(_repo, endpoint):
                    if endpoint == "pulls/12":
                        return next(observations)
                    if endpoint == "pulls/13":
                        return closed
                    if endpoint == f"git/commits/{sha('d')}":
                        return {"parents": [{"sha": sha("a")}, {"sha": sha("b")}]}
                    self.assertEqual(endpoint, f"git/commits/{sha('f')}")
                    return {"parents": [{"sha": sha("e")}, {"sha": sha("b")}]}

                with (patch.object(policy, "github_get", side_effect=read),
                      patch.object(policy, "github_open_pulls", return_value=[fresh]) as inventory,
                      patch.object(policy, "supports_dispatch", return_value=True),
                      patch.object(policy.subprocess, "run") as run,
                      contextlib.redirect_stdout(io.StringIO()) as output):
                    if second_accepted is moved_twice:
                        with self.assertRaisesRegex(policy.InvalidInput, "after dispatch acceptance"):
                            policy.refresh_tip(repo, event, [prior])
                    else:
                        policy.refresh_tip(repo, event, [prior])
                inventory.assert_called_once_with(repo)
                self.assertEqual([json.loads(c.kwargs["input"])["inputs"] for c in run.call_args_list], [
                    {"pull": "12", "head": sha("b"), "base": sha("a"), "merge": sha("d")},
                    {"pull": "12", "head": sha("b"), "base": sha("e"), "merge": sha("f")},
                ])
                self.assertIn("qualification pending", output.getvalue())

    def test_base_revision_retry_refuses_a_replacement_pr_or_second_move(self):
        repo = REPOSITORY["full_name"]
        predecessor = pull(12, "stack/parent", "stack/upstream", head_sha=sha("b"))
        closed = dict(pull(13, "stack/upstream", "stack/tip", base_sha=sha("b")), state="closed")
        fresh = dict(predecessor, base=dict(predecessor["base"], sha=sha("e")), mergeable=True)
        moved_again = dict(fresh, base=dict(fresh["base"], sha=sha("f")))
        event = dict(event_for(closed), action="closed")
        for fresh_pulls, reason in (
            ([dict(fresh, number=22)], "same ready predecessor is no longer provable"),
            ([fresh], "base revision moved before dispatch"),
        ):
            with self.subTest(reason=reason):
                observations = iter([fresh, moved_again])

                def read(_repo, path):
                    if path == "pulls/13":
                        return closed
                    self.assertEqual(path, "pulls/12")
                    return next(observations)

                with (patch.object(policy, "github_get", side_effect=read),
                      patch.object(policy, "github_open_pulls", return_value=fresh_pulls) as inventory,
                      patch.object(policy.subprocess, "run") as run,
                      self.assertRaisesRegex(policy.InvalidInput, reason)):
                    policy.refresh_tip(repo, event, [predecessor])
                inventory.assert_called_once_with(repo)
                run.assert_not_called()

    def test_base_revision_retry_rechecks_live_tip_coverage_and_refuses_indeterminate_proof(self):
        repo = REPOSITORY["full_name"]
        predecessor = pull(12, "stack/parent", "stack/upstream", head_sha=sha("b"))
        closed = dict(pull(13, "stack/upstream", "stack/tip", base_sha=sha("b")), state="closed")
        fresh = dict(predecessor, base=dict(predecessor["base"], sha=sha("e")), mergeable=True)
        remaining = pull(14, "stack/upstream", "stack/remaining", base_sha=sha("b"), head_sha=sha("d"))
        event = dict(event_for(closed), action="closed")
        api = {"pulls/13": closed, "pulls/12": fresh}
        for error in (None, policy.InvalidInput("the surviving merge is indeterminate")):
            with self.subTest(error=error):
                def proof(_repo, parent, tip, _read):
                    self.assertEqual((parent, tip), (fresh, remaining))
                    if error is not None:
                        raise error
                    return True

                with (patch.object(policy, "github_get", side_effect=lambda _repo, path: api[path]),
                      patch.object(policy, "github_open_pulls", return_value=[fresh, remaining]) as inventory,
                      patch.object(policy, "contains_upstream", side_effect=proof) as coverage,
                      patch.object(policy.subprocess, "run") as run,
                      contextlib.redirect_stdout(io.StringIO()) as output):
                    if error is None:
                        policy.refresh_tip(repo, event, [predecessor])
                        self.assertIn("already has exact full coverage", output.getvalue())
                    else:
                        with self.assertRaisesRegex(policy.InvalidInput, "could not determine coverage"):
                            policy.refresh_tip(repo, event, [predecessor])
                inventory.assert_called_once_with(repo)
                coverage.assert_called_once()
                run.assert_not_called()

    def test_intermediate_ready_pr_scopes_when_a_ready_descendant_exists(self):
        selected = pull(12, "stack/parent", "stack/child")
        child = pull(13, "stack/child", "stack/tip", base_sha=sha("b"))

        self.assertEqual(decide(event_for(selected), [selected, child], "FireController/FireController"),
                         "scoped")

    def test_ready_predecessor_can_delegate_through_a_draft_bridge(self):
        selected = pull(12, "stack/parent", "stack/child")
        draft_child = pull(13, "stack/child", "stack/middle", base_sha=sha("b"), head_sha=sha("c"), draft=True)
        ready_tip = pull(14, "stack/middle", "stack/tip", base_sha=sha("c"), head_sha=sha("d"))

        self.assertEqual(decide(event_for(selected), [selected, draft_child, ready_tip],
                                       "FireController/FireController"), "scoped")
        self.assertEqual(decide(event_for(selected), [selected, draft_child],
                                "FireController/FireController"), "full")

    def test_ready_leaf_uses_full_and_verified_draft_without_descendant_scopes(self):
        ready_leaf = pull(12, "stack/parent", "stack/child")
        draft_leaf = pull(13, "stack/parent", "stack/draft", draft=True)

        self.assertEqual(decide(event_for(ready_leaf), [ready_leaf], "FireController/FireController"),
                         "full")
        self.assertEqual(decide(event_for(draft_leaf), [draft_leaf], "FireController/FireController"),
                         "scoped")

    def test_fork_leaf_and_protected_target_always_use_full(self):
        fork_leaf = pull(12, "stack/parent", "stack/fork", head_repo=FORK)
        protected = pull(13, "develop", "feature")
        child = pull(14, "feature", "next", base_sha=sha("b"))

        self.assertEqual(decide(event_for(fork_leaf), [fork_leaf], "FireController/FireController"),
                         "full")
        fork_draft = pull(15, "stack/parent", "draft-fork", head_repo=FORK, draft=True)
        self.assertEqual(decide(event_for(fork_draft), [fork_draft],
                                      "FireController/FireController"), "full")
        self.assertEqual(decide(event_for(protected), [protected, child],
                                       "FireController/FireController"), "full")

    def test_fork_descendant_cannot_stand_in_for_a_same_repo_tip(self):
        selected = pull(12, "stack/parent", "stack/child")
        fork_child = pull(13, "stack/child", "stack/tip", head_repo=FORK, base_sha=sha("b"))

        self.assertEqual(decide(event_for(selected), [selected, fork_child],
                                       "FireController/FireController"), "full")

    def test_protected_case_variants_always_use_full_ci(self):
        child = pull(13, "stack/child", "stack/tip", base_sha=sha("b"), head_sha=sha("c"))
        for base in ("Main", "DEVELop"):
            with self.subTest(base=base):
                selected = pull(12, base, "stack/child")
                with patch.object(policy, "contains_upstream", return_value=True) as proof:
                    self.assertEqual(policy.decide(event_for(selected), [selected, child],
                                                   REPOSITORY["full_name"], proof), "full")
                proof.assert_not_called()

    def test_reachable_stale_base_cannot_stand_in_for_a_same_repo_tip(self):
        selected = pull(12, "stack/parent", "stack/child")
        eligible = pull(13, "stack/child", "stack/eligible", base_sha=sha("b"))
        stale = pull(14, "stack/child", "stack/stale", base_sha=sha("c"))

        with patch.object(policy, "contains_upstream", return_value=True) as proof:
            with self.assertRaises(policy.InvalidInput):
                policy.decide(event_for(selected), [selected, eligible, stale], REPOSITORY["full_name"], proof)
        proof.assert_not_called()

    def test_unrelated_fork_row_with_invalid_head_does_not_reject_the_chain(self):
        selected = pull(12, "stack/parent", "stack/child")
        child = pull(13, "stack/child", "stack/tip", base_sha=sha("b"))
        unrelated = pull(90, "unrelated", "ignored", base_repo=REPOSITORY, head_repo=FORK)
        unrelated["head"] = {"ref": "bad..ref", "sha": "unknown", "repo": None}

        self.assertEqual(decide(event_for(selected), [selected, child, unrelated],
                                       "FireController/FireController"), "scoped")

    def test_matching_malformed_edge_duplicate_heads_and_cycles_fail_closed(self):
        selected = pull(12, "stack/parent", "stack/child")
        malformed = pull(13, "stack/child", "stack/tip", base_sha=sha("b"))
        malformed["head"]["sha"] = "short"
        with self.assertRaises(policy.InvalidInput):
            decide(event_for(selected), [selected, malformed], "FireController/FireController")

        child_a = pull(13, "stack/child", "stack/tip", base_sha=sha("b"))
        child_b = pull(14, "stack/child", "stack/tip", base_sha=sha("b"))
        with self.assertRaises(policy.InvalidInput):
            decide(event_for(selected), [selected, child_a, child_b], "FireController/FireController")

        cycle = pull(15, "stack/child", "stack/parent", base_sha=sha("b"))
        with self.assertRaises(policy.InvalidInput):
            decide(event_for(selected), [selected, cycle], "FireController/FireController")

    def test_stale_event_snapshot_mismatch_fails_closed(self):
        selected = pull(12, "stack/parent", "stack/child")
        event = event_for(selected)
        changed_head = pull(12, "stack/parent", "stack/child", head_sha=sha("c"))

        with self.assertRaises(policy.InvalidInput):
            decide(event, [changed_head], "FireController/FireController")

        event["pull_request"]["draft"] = True
        with self.assertRaises(policy.InvalidInput):
            decide(event, [selected], "FireController/FireController")

    def test_malformed_or_unavailable_files_print_full(self):
        with tempfile.TemporaryDirectory() as directory:
            event_path = Path(directory) / "event.json"
            pulls_path = Path(directory) / "pulls.json"
            event_path.write_text("{", encoding="utf-8")
            pulls_path.write_text("[]", encoding="utf-8")
            output = io.StringIO()
            with contextlib.redirect_stdout(output):
                self.assertEqual(policy.main(["--event", str(event_path), "--pulls", str(pulls_path),
                                              "--repository", "FireController/FireController"]), 0)
            self.assertEqual(output.getvalue(), "full\n")

            event_path.write_text("{}", encoding="utf-8")
            pulls_path.write_text("[]", encoding="utf-8")
            output = io.StringIO()
            with contextlib.redirect_stdout(output):
                self.assertEqual(policy.main(["--event", str(event_path), "--pulls", str(pulls_path),
                                              "--repository", "FireController/FireController"]), 0)
            self.assertEqual(output.getvalue(), "full\n")


if __name__ == "__main__":
    unittest.main()
