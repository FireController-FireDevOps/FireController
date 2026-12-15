"""Focused proofs for conservative CI policy selection over a pull-request stack."""

import contextlib
import importlib.util
import io
import json
from pathlib import Path
import tempfile
import unittest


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


class StackRacePolicyTests(unittest.TestCase):
    def test_intermediate_ready_pr_scopes_when_a_ready_descendant_exists(self):
        selected = pull(12, "stack/parent", "stack/child")
        child = pull(13, "stack/child", "stack/tip", base_sha=sha("b"))

        self.assertEqual(policy.decide(event_for(selected), [selected, child], "FireController/FireController"),
                         "scoped")

    def test_draft_edges_connect_to_a_ready_tip_and_draft_intermediate_can_scope(self):
        selected = pull(12, "stack/parent", "stack/child", draft=True)
        draft_child = pull(13, "stack/child", "stack/middle", base_sha=sha("b"), draft=True)
        ready_tip = pull(14, "stack/middle", "stack/tip", base_sha=sha("b"))

        self.assertEqual(policy.decide(event_for(selected), [selected, draft_child, ready_tip],
                                       "FireController/FireController"), "scoped")

    def test_ready_leaf_uses_full_and_verified_draft_without_descendant_scopes(self):
        ready_leaf = pull(12, "stack/parent", "stack/child")
        draft_leaf = pull(13, "stack/parent", "stack/draft", draft=True)

        self.assertEqual(policy.decide(event_for(ready_leaf), [ready_leaf], "FireController/FireController"),
                         "full")
        self.assertEqual(policy.decide(event_for(draft_leaf), [draft_leaf], "FireController/FireController"),
                         "scoped")

    def test_fork_leaf_and_protected_target_always_use_full(self):
        fork_leaf = pull(12, "stack/parent", "stack/fork", head_repo=FORK)
        protected = pull(13, "develop", "feature")
        child = pull(14, "feature", "next", base_sha=sha("b"))

        self.assertEqual(policy.decide(event_for(fork_leaf), [fork_leaf], "FireController/FireController"),
                         "full")
        fork_draft = pull(15, "stack/parent", "draft-fork", head_repo=FORK, draft=True)
        self.assertEqual(policy.decide(event_for(fork_draft), [fork_draft],
                                      "FireController/FireController"), "full")
        self.assertEqual(policy.decide(event_for(protected), [protected, child],
                                       "FireController/FireController"), "full")

    def test_fork_descendant_cannot_stand_in_for_a_same_repo_tip(self):
        selected = pull(12, "stack/parent", "stack/child")
        fork_child = pull(13, "stack/child", "stack/tip", head_repo=FORK, base_sha=sha("b"))

        self.assertEqual(policy.decide(event_for(selected), [selected, fork_child],
                                       "FireController/FireController"), "full")

    def test_reachable_stale_base_cannot_stand_in_for_a_same_repo_tip(self):
        selected = pull(12, "stack/parent", "stack/child")
        child = pull(13, "stack/child", "stack/tip", base_sha=sha("c"))

        with self.assertRaises(policy.InvalidInput):
            policy.decide(event_for(selected), [selected, child], "FireController/FireController")

    def test_unrelated_fork_row_with_invalid_head_does_not_reject_the_chain(self):
        selected = pull(12, "stack/parent", "stack/child")
        child = pull(13, "stack/child", "stack/tip", base_sha=sha("b"))
        unrelated = pull(90, "unrelated", "ignored", base_repo=REPOSITORY, head_repo=FORK)
        unrelated["head"] = {"ref": "bad..ref", "sha": "unknown", "repo": None}

        self.assertEqual(policy.decide(event_for(selected), [selected, child, unrelated],
                                       "FireController/FireController"), "scoped")

    def test_matching_malformed_edge_duplicate_heads_and_cycles_fail_closed(self):
        selected = pull(12, "stack/parent", "stack/child")
        malformed = pull(13, "stack/child", "stack/tip", base_sha=sha("b"))
        malformed["head"]["sha"] = "short"
        with self.assertRaises(policy.InvalidInput):
            policy.decide(event_for(selected), [selected, malformed], "FireController/FireController")

        child_a = pull(13, "stack/child", "stack/tip", base_sha=sha("b"))
        child_b = pull(14, "stack/child", "stack/tip", base_sha=sha("b"))
        with self.assertRaises(policy.InvalidInput):
            policy.decide(event_for(selected), [selected, child_a, child_b], "FireController/FireController")

        cycle = pull(15, "stack/child", "stack/parent", base_sha=sha("b"))
        with self.assertRaises(policy.InvalidInput):
            policy.decide(event_for(selected), [selected, cycle], "FireController/FireController")

    def test_stale_event_snapshot_mismatch_fails_closed(self):
        selected = pull(12, "stack/parent", "stack/child")
        event = event_for(selected)
        changed_head = pull(12, "stack/parent", "stack/child", head_sha=sha("c"))

        with self.assertRaises(policy.InvalidInput):
            policy.decide(event, [changed_head], "FireController/FireController")

        event["pull_request"]["draft"] = True
        with self.assertRaises(policy.InvalidInput):
            policy.decide(event, [selected], "FireController/FireController")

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
