import json
import os
from pathlib import Path
import shutil
import subprocess
import tempfile
import unittest


WORKFLOWS = Path(__file__).resolve().parents[2] / ".github/workflows"


@unittest.skipUnless(shutil.which("jq"), "jq is required to run the GitHub Actions notice step")
class TestBaseChangeNotice(unittest.TestCase):
    def run_notice(self, *, action="edited", base_changed="true", pr_head="a" * 40,
                   pr_base="new-base", mergeable=True, pull="7", base_from="old-base", qualified_base=None, run_list_failure=False):
        source = (WORKFLOWS / "rerun-ci-on-base-change.yml").read_text()
        body = source.split("        run: |\n", 1)[1]
        script = "\n".join(line[10:] for line in body.splitlines())
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            stub = root / "gh"
            # Support only the exact PR and run-list reads. Any mutation or
            # unrelated query fails this test rather than reaching GitHub.
            stub.write_text(
                "#!/bin/sh\n"
                'printf "%s\\n" "$*" >> calls\n'
                '[ "$#" = 2 ] && [ "$1" = api ] && [ "$2" = repos/o/r/pulls/7 ] || exit 97\n'
                "cat pr.json\n"
            )
            stub.chmod(0o755)
            public = root / "curl"
            public.write_text(
                '#!/bin/sh\n'
                'printf "%s\\n" "$*" >> calls\n'
                '[ "$4" = "https://api.github.com/repos/o/r/actions/workflows/ci.yml/runs?event=pull_request&head_sha=$HEAD_SHA&status=success&per_page=100&page=1" ] || exit 97\n'
                + ('exit 22\n' if run_list_failure else 'cat runs.json\n')
            )
            public.chmod(0o755)
            (root / "pr.json").write_text(json.dumps({
                "head": {"sha": pr_head}, "base": {"ref": pr_base}, "mergeable": mergeable,
            }))
            if qualified_base:
                pr = json.loads((root / "pr.json").read_text())
                pr["base"]["sha"] = "c" * 40
                (root / "pr.json").write_text(json.dumps(pr))
                pr["base"]["sha"] = qualified_base
                pr["number"] = 7
                (root / "runs.json").write_text(json.dumps({"workflow_runs": [
                    {"head_sha": pr_head, "conclusion": "success", "pull_requests": [pr]}]}))
            env = dict(os.environ, PATH=f"{root}:{os.environ['PATH']}", GH_TOKEN="fixture", GH_REPO="o/r",
                       GITHUB_EVENT_NAME="pull_request", EVENT_ACTION=action, BASE_CHANGED=base_changed, BASE_FROM=base_from,
                       PULL=pull, HEAD_SHA="a" * 40, BASE_REF="new-base", GITHUB_STEP_SUMMARY=str(root / "summary"))
            result = subprocess.run(["bash", "-c", script], cwd=root, env=env, capture_output=True, text=True, timeout=5)
            summary, calls = (root / "summary"), (root / "calls")
            return result, summary.read_text() if summary.exists() else "", calls.read_text() if calls.exists() else ""

    def test_delayed_notice_requires_current_base_sha(self):
        for base, status in (("c", 0), ("d", 1)):
            result, summary, calls = self.run_notice(qualified_base=base * 40)
            self.assertEqual(result.returncode, status, result.stderr)
            self.assertIn("ci.yml/runs?", calls)
            self.assertEqual("CI passed" in summary, status == 0)

    def test_unavailable_run_list_fails_with_recovery_notice(self):
        result, summary, calls = self.run_notice(
            qualified_base="c" * 40, run_list_failure=True
        )
        self.assertEqual(result.returncode, 1, result.stderr)
        self.assertIn("::error::", result.stdout)
        self.assertIn("could not check CI qualification", summary)
        self.assertIn("Retry this notice", summary)
        self.assertIn("ci.yml/runs?", calls)
        self.assertNotIn("CI passed", summary)

    def test_non_base_edits_do_not_contact_github(self):
        # A same-branch re-set only refreshes GitHub's base commit.
        for args in ({"base_changed": "false"}, {"action": "synchronize"}, {"base_from": "new-base"}):
            result, summary, calls = self.run_notice(**args)
            self.assertEqual(result.returncode, 0, result.stderr)
            self.assertIn("Not a base change", summary)
            self.assertEqual(calls, "")

    def test_superseded_comparisons_pass_quietly(self):
        for args in ({"pr_head": "b" * 40}, {"pr_base": "different-base"}):
            result, summary, calls = self.run_notice(**args)
            self.assertEqual(result.returncode, 0, result.stderr)
            self.assertIn("moved again", summary)
            self.assertNotIn("::error::", result.stdout)
            self.assertEqual(calls, "api repos/o/r/pulls/7\n")

    def test_retarget_without_fresh_ci_fails_on_the_head(self):
        for args, expected in (({}, "No CI ran for PR #7 on its new base"),
                               ({"mergeable": False}, "conflicts with its new base")):
            result, summary, calls = self.run_notice(**args)
            self.assertEqual(result.returncode, 1, result.stderr)
            self.assertIn("::error::", result.stdout)
            self.assertIn(expected, summary)
            self.assertIn("push the head", summary.lower())
            self.assertEqual(calls, "api repos/o/r/pulls/7\n")

    def test_invalid_pr_identifier_fails_before_provider_call(self):
        result, _, calls = self.run_notice(pull="7/../actions")
        self.assertNotEqual(result.returncode, 0)
        self.assertIn("valid pull request", result.stderr)
        self.assertEqual(calls, "")
