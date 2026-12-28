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
                   pr_base="new-base", mergeable=True, pull="7", base_from="old-base"):
        source = (WORKFLOWS / "rerun-ci-on-base-change.yml").read_text()
        body = source.split("        run: |\n", 1)[1]
        script = "\n".join(line[10:] for line in body.splitlines())
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            stub = root / "gh"
            # Deliberately support only the exact scoped GET: any mutation or
            # unrelated query fails this test rather than reaching GitHub.
            stub.write_text(
                "#!/bin/sh\n"
                'printf "%s\\n" "$*" >> calls\n'
                '[ "$#" = 2 ] && [ "$1" = api ] && [ "$2" = repos/o/r/pulls/7 ] || exit 97\n'
                "cat pr.json\n"
            )
            stub.chmod(0o755)
            (root / "pr.json").write_text(json.dumps({
                "head": {"sha": pr_head}, "base": {"ref": pr_base}, "mergeable": mergeable,
            }))
            env = dict(os.environ, PATH=f"{root}:{os.environ['PATH']}", GH_TOKEN="fixture", GH_REPO="o/r",
                       GITHUB_EVENT_NAME="pull_request", EVENT_ACTION=action, BASE_CHANGED=base_changed, BASE_FROM=base_from,
                       PULL=pull, HEAD_SHA="a" * 40, BASE_REF="new-base", GITHUB_STEP_SUMMARY=str(root / "summary"))
            result = subprocess.run(["bash", "-c", script], cwd=root, env=env, capture_output=True, text=True, timeout=5)
            summary, calls = (root / "summary"), (root / "calls")
            return result, summary.read_text() if summary.exists() else "", calls.read_text() if calls.exists() else ""

    def test_non_base_edits_do_not_contact_github(self):
        for args in ({"base_changed": "false"}, {"action": "synchronize"}, {"base_from": "new-base"}):
            result, summary, calls = self.run_notice(**args)
            self.assertEqual(result.returncode, 0, result.stderr)
            self.assertIn("Not a base change", summary)
            self.assertEqual(calls, "")

    def test_superseded_and_conflicting_comparisons_do_not_start_ci(self):
        for args, expected in (({"pr_head": "b" * 40}, "moved again"),
                               ({"pr_base": "different-base"}, "moved again"),
                               ({"mergeable": False}, "conflicts")):
            result, summary, calls = self.run_notice(**args)
            self.assertEqual(result.returncode, 0, result.stderr)
            self.assertIn(expected, summary)
            self.assertNotIn("::warning::", result.stdout)
            self.assertEqual(calls, "api repos/o/r/pulls/7\n")

    def test_current_retarget_warns_but_never_retries_an_old_workflow(self):
        result, summary, calls = self.run_notice()
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertIn("::warning::No CI was started for the new base", result.stdout)
        self.assertIn("keeps its original comparison", summary)
        self.assertIn("Synchronize the PR head", summary)
        self.assertEqual(calls, "api repos/o/r/pulls/7\n")

    def test_invalid_pr_identifier_fails_before_provider_call(self):
        result, _, calls = self.run_notice(pull="7/../actions")
        self.assertNotEqual(result.returncode, 0)
        self.assertIn("valid pull request", result.stderr)
        self.assertEqual(calls, "")
