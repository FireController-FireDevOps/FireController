"""Regression contracts for the report-only topology workflow and ordinary CI."""

import contextlib
import io
import unittest
from unittest.mock import patch

from test_stack_race_policy import REPOSITORY, SCRIPT, decide, event_for, policy, pull, sha


class SafeStackFallbackTests(unittest.TestCase):
    def test_topology_workflow_only_reports(self):
        handler = SCRIPT.parents[2] / ".github/workflows/stack-tip-change.yml"
        text = handler.read_text()
        self.assertIn("permissions: {}", text)
        self.assertEqual(text.count("permissions:"), 1)
        self.assertIn("did not request a branch-selected workflow", text)
        self.assertIn("full ordinary pull-request CI", text)
        for capability in ("actions: write", "GH_TOKEN", "checkout@", "dispatches", "--mode refresh"):
            self.assertNotIn(capability, text)

    def test_production_selector_never_delegates_ready_pr_and_keeps_draft_scoping(self):
        for draft, expected in ((False, "full"), (True, "scoped")):
            with self.subTest(draft=draft):
                selected = pull(12, "pred", "current", draft=draft)
                tip = pull(13, "current", "tip", base_sha=sha("b"), head_sha=sha("c"))
                event = event_for(selected)
                # Without fallback the ready comparison can scope via this tip.
                self.assertEqual(decide(event, [selected, tip], REPOSITORY["full_name"]), "scoped")
                with patch.object(policy, "load_json", side_effect=[event, [selected, tip]]), \
                     patch.object(policy, "contains_upstream", side_effect=AssertionError("delegated proof")), \
                     contextlib.redirect_stdout(io.StringIO()) as output:
                    status = policy.main(["--event", "event", "--pulls", "pulls",
                                          "--repository", REPOSITORY["full_name"]])
                self.assertEqual(status, 0)
                self.assertEqual(output.getvalue().strip(), expected)
