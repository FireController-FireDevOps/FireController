"""Contract tests for the required CI result gate."""

import os
from pathlib import Path
import subprocess
from tempfile import TemporaryDirectory
import unittest


GATE = Path(__file__).with_name("validate-ci.sh")
SELECTOR = GATE.with_name("select-stack-qualification.sh")


class ValidateCiTests(unittest.TestCase):
    def setUp(self):
        self.env = os.environ.copy()
        self.env.update(
            {
                "CHANGES_RESULT": "success",
                "STATIC_RESULT": "success",
                "DOCS_ONLY": "false",
                "QUALIFICATION_RESULT": "success",
                "NATIVE_RESULT": "success",
                "CONTAINER_RESULT": "success",
                "LINUX_RESULT": "success",
                "DEVELOPMENT": "false",
                "WEBSITE_ONLY": "false",
                "EVENT_NAME": "pull_request",
                "SAME_REPOSITORY": "true",
                "BASE_REF": "main",
                "SOURCE_REF": "refs/pull/42/merge",
                "RACE_MODE": "full",
                "NATIVE_OS": '["windows-latest","macos-latest"]',
                "HEAVY_REUSE": "false",
                "MACOS_REUSE": "false",
            }
        )

    def gate(self, **overrides):
        env = self.env.copy()
        env.update(overrides)
        return subprocess.run(
            ["bash", str(GATE)], env=env, capture_output=True, text=True
        )

    def assert_rejected(self, **overrides):
        result = self.gate(**overrides)
        self.assertNotEqual(result.returncode, 0, result.stdout + result.stderr)

    def test_protected_pull_request_requires_full_inventory(self):
        self.assertEqual(self.gate().returncode, 0)

    def test_push_requires_full_inventory(self):
        self.assertEqual(
            self.gate(
                EVENT_NAME="push",
                SAME_REPOSITORY="false",
                BASE_REF="",
                SOURCE_REF="refs/heads/main",
            ).returncode,
            0,
        )

    def test_full_protected_run_cannot_skip_macos_without_reuse_proof(self):
        self.assert_rejected(NATIVE_OS='["windows-latest"]')

    def test_docs_only_branch_preserves_required_linux_proof(self):
        docs = {
            "DOCS_ONLY": "true",
            "QUALIFICATION_RESULT": "skipped",
            "NATIVE_RESULT": "skipped",
            "CONTAINER_RESULT": "skipped",
            "LINUX_RESULT": "success",
            "DEVELOPMENT": "true",
            "BASE_REF": "main",
        }
        self.assertEqual(self.gate(**docs).returncode, 0)
        self.assert_rejected(**{**docs, "LINUX_RESULT": "skipped"})

    def test_develop_website_push_keeps_its_full_required_jobs(self):
        website = {
            "EVENT_NAME": "push",
            "SAME_REPOSITORY": "false",
            "BASE_REF": "",
            "SOURCE_REF": "refs/heads/develop",
            "DEVELOPMENT": "true",
            "WEBSITE_ONLY": "true",
            "NATIVE_RESULT": "skipped",
            "NATIVE_OS": '["windows-latest"]',
            "BASE_REF": "feature/stack",
        }
        self.assertEqual(self.gate(**website).returncode, 0)
        self.assert_rejected(**{**website, "RACE_MODE": "light"})

    def test_light_mode_is_limited_to_verified_stack_pr_shape(self):
        light = {
            "RACE_MODE": "light",
            "LINUX_RESULT": "skipped",
            "NATIVE_OS": '["windows-latest"]',
            "BASE_REF": "feature/stack",
        }
        self.assertEqual(self.gate(**light).returncode, 0)
        self.assert_rejected(**{**light, "SAME_REPOSITORY": "false"})
        self.assert_rejected(**{**light, "BASE_REF": "develop"})
        self.assert_rejected(**{**light, "EVENT_NAME": "push"})
        self.assert_rejected(**{**light, "LINUX_RESULT": "success"})
        self.assert_rejected(**{**light, "NATIVE_OS": '["windows-latest","macos-latest"]'})

    def test_light_pr_into_main_waits_for_reviews_to_close(self):
        light = {
            "RACE_MODE": "light",
            "LINUX_RESULT": "skipped",
            "NATIVE_OS": '["windows-latest"]',
            "BASE_REF": "main",
            "HEAD_REF": "claude/slice",
        }
        self.assertEqual(self.gate(**light).returncode, 0)
        self.assert_rejected(**{**light, "HEAD_REF": "develop"})
        self.assert_rejected(**{**light, "SAME_REPOSITORY": "false"})
        self.assert_rejected(**{**light, "EVENT_NAME": "push"})
        self.assert_rejected(**{**light, "LINUX_RESULT": "success"})

    def test_batch_reuse_requires_develop_and_fresh_publication_inputs(self):
        reuse = dict(DEVELOPMENT="true", EVENT_NAME="push", SOURCE_REF="refs/heads/develop",
                     BASE_REF="", BATCH_RUN="201", HEAVY_REUSE="true", MACOS_REUSE="false",
                     NATIVE_OS='["windows-latest"]', LINUX_RESULT="skipped",
                     QUALIFICATION_RESULT="skipped", NATIVE_RESULT="skipped")
        self.assertEqual(self.gate(**reuse).returncode, 0)
        self.assertEqual(self.gate(**reuse, WEBSITE_ONLY="true").returncode, 0)
        docs = dict(reuse, DOCS_ONLY="true", CONTAINER_RESULT="skipped")
        self.assertEqual(self.gate(**docs).returncode, 0)
        self.assert_rejected(**dict(docs, BATCH_RUN=""))
        for key, value in (("BATCH_RUN", ""), ("BATCH_RUN", "0"), ("EVENT_NAME", "pull_request"),
                           ("SOURCE_REF", "refs/heads/main"), ("DEVELOPMENT", "false"),
                           ("RACE_MODE", "light"), ("MACOS_REUSE", "true"), ("HEAVY_REUSE", "false"),
                           ("LINUX_RESULT", "cancelled"), ("NATIVE_RESULT", "failure"),
                           ("QUALIFICATION_RESULT", "failure"), ("CONTAINER_RESULT", "skipped"),
                           ("STATIC_RESULT", "skipped")):
            with self.subTest(key=key):
                self.assert_rejected(**{**reuse, key: value})

    def test_heavy_reuse_requires_exact_prior_proof_shape(self):
        reuse = {
            "HEAVY_REUSE": "true",
            "MACOS_REUSE": "true",
            "LINUX_RESULT": "skipped",
            "QUALIFICATION_RESULT": "skipped",
            "NATIVE_RESULT": "skipped",
            "NATIVE_OS": '["windows-latest"]',
            "BASE_REF": "feature/stack",
        }
        self.assertEqual(self.gate(**reuse).returncode, 0)
        self.assert_rejected(**{**reuse, "RACE_MODE": "light"})
        self.assert_rejected(**{**reuse, "BASE_REF": "main"})
        self.assert_rejected(**{**reuse, "BASE_REF": "develop"})
        self.assert_rejected(**{**reuse, "MACOS_REUSE": "false"})
        self.assert_rejected(**{**reuse, "LINUX_RESULT": "success"})
        self.assert_rejected(**{**reuse, "QUALIFICATION_RESULT": "success"})
        self.assert_rejected(**{**reuse, "NATIVE_RESULT": "success"})

    def test_development_reuse_also_requires_container_to_be_skipped(self):
        reuse = {
            "DEVELOPMENT": "true",
            "HEAVY_REUSE": "true",
            "MACOS_REUSE": "true",
            "LINUX_RESULT": "skipped",
            "QUALIFICATION_RESULT": "skipped",
            "NATIVE_RESULT": "skipped",
            "CONTAINER_RESULT": "skipped",
            "NATIVE_OS": '["windows-latest"]',
            "BASE_REF": "feature/stack",
        }
        self.assertEqual(self.gate(**reuse).returncode, 0)
        self.assert_rejected(**{**reuse, "CONTAINER_RESULT": "success"})


    def test_macos_without_a_runner_holds_nothing_up(self):
        for result in ("failure", "cancelled"):
            self.assertEqual(self.gate(NATIVE_RESULT=result, NATIVE_MACOS_LOST="true").returncode, 0)
            self.assert_rejected(NATIVE_RESULT=result, NATIVE_MACOS_LOST="false")
            self.assert_rejected(NATIVE_RESULT=result, NATIVE_MACOS_LOST="")

    def test_develop_push_runs_windows_only_and_main_keeps_macos(self):
        push = dict(EVENT_NAME="push", SAME_REPOSITORY="false", BASE_REF="", SOURCE_REF="refs/heads/develop", DEVELOPMENT="true")
        self.assertEqual(self.gate(NATIVE_OS='["windows-latest"]', **push).returncode, 0)
        self.assert_rejected(**push)
        self.assert_rejected(NATIVE_OS='["windows-latest"]', NATIVE_RESULT="cancelled", **push)
        main = dict(push, SOURCE_REF="refs/heads/main", DEVELOPMENT="false")
        self.assertEqual(self.gate(**main).returncode, 0)
        self.assert_rejected(NATIVE_OS='["windows-latest"]', **main)
        self.assert_rejected(NATIVE_RESULT="cancelled", **main)

    def script(self, script, *args, gh, **env):
        """Run a CI script against a fake gh; return its outputs and gh's calls."""
        with TemporaryDirectory() as path:
            directory = Path(path)
            (directory / "gh").write_text('#!/bin/sh\nprintf "%s\\n" "$*" >> "$CALLS"\n' + gh, encoding="utf-8")
            (directory / "sleep").write_text("#!/bin/sh\n", encoding="utf-8")
            for name in ("gh", "sleep"):
                (directory / name).chmod(0o700)
            result = subprocess.run(["bash", str(script), *args], capture_output=True, text=True, env={
                "PATH": f"{directory}:{os.defpath}", "CALLS": str(directory / "calls"),
                "GH_REPO": "o/r", "GITHUB_OUTPUT": str(directory / "output"),
                "GITHUB_STEP_SUMMARY": str(directory / "summary"), **env,
            })
            self.assertEqual(result.returncode, 0, result.stderr)
            read = lambda name: (directory / name).read_text() if (directory / name).exists() else ""
            return read("output"), read("calls").splitlines(), result.stdout

    def test_full_ci_label_turns_a_light_stack_run_full(self):
        for gh, full, calls in (("echo bug; echo full-ci", "true", 1), ("echo not-full-ci", "false", 1),
                                ("true", "false", 1), ("exit 1", "false", 3)):
            with self.subTest(gh=gh):
                output, seen, _ = self.script(SELECTOR, "label", gh=gh, PR_NUMBER="7")
                self.assertEqual(output, f"full={full}\n")
                self.assertEqual(len(seen), calls)
                self.assertIn("repos/o/r/issues/7/labels", seen[0])
        for label, mode in (("true", "full"), ("false", "light"), ("", "light")):
            output, _, _ = self.script(SELECTOR, "race", gh="exit 1", STACK_POLICY="scoped", FULL_LABEL=label)
            self.assertEqual(output, f"mode={mode}\n")
        # The run the label asks for must be the complete one.
        self.assertEqual(self.gate(BASE_REF="feature/stack").returncode, 0)
        self.assert_rejected(BASE_REF="feature/stack", LINUX_RESULT="skipped")

    def test_full_ci_status_tells_quick_checks_from_full_ones(self):
        merge, head = "a" * 40, "b" * 40

        def report(latest="", **env):
            gh = f'case "$*" in *POST*) ;; *) echo "{latest}" ;; esac'
            _, calls, _ = self.script(GATE.with_name("full-ci-status.sh"), gh=gh, **{
                "GITHUB_SHA": merge, "PR_HEAD": head, "RACE_MODE": "light", "DOCS_ONLY": "false",
                "JOB_STATUS": "success", "STACK_PR": "true", "GITHUB_SERVER_URL": "https://github.com",
                "GITHUB_RUN_ID": "12", "GITHUB_RUN_ATTEMPT": "1", **env})
            posts = [call for call in calls if "POST" in call]
            self.assertLessEqual(len(posts), 1)
            if not posts:
                return None
            # FireController reruns only the linked run, on the merge named here.
            self.assertIn(f"repos/o/r/statuses/{head} ", posts[0])
            self.assertIn("context=Full CI ", posts[0])
            self.assertIn(f"merge {merge}", posts[0])
            self.assertIn("target_url=https://github.com/o/r/actions/runs/12/attempts/1", posts[0])
            return posts[0].split("state=")[1].split()[0]

        self.assertEqual(report(), "pending")
        self.assertEqual(report(latest=f"success Full checks passed on merge {'c' * 40}"), "pending")
        self.assertIsNone(report(latest=f"success Full checks passed on merge {merge}"))
        self.assertIsNone(report(JOB_STATUS="failure"))
        self.assertIsNone(report(STACK_PR="false"))
        self.assertEqual(report(RACE_MODE="full"), "success")
        self.assertEqual(report(RACE_MODE="full", JOB_STATUS="failure"), "failure")
        self.assertIsNone(report(RACE_MODE="full", JOB_STATUS="cancelled"))
        self.assertEqual(report(DOCS_ONLY="true"), "success")

    def test_full_ci_status_retries_the_read_that_keeps_a_full_verdict(self):
        merge = "a" * 40
        for failures, reads, posts in ((2, 3, 0), (3, 3, 1)):
            with self.subTest(failures=failures):
                gh = (f'case "$*" in *POST*) exit 0 ;; esac\n[ "$(grep -vc POST "$CALLS")" -gt {failures} ] || exit 1\n'
                      f'echo "success Full checks passed on merge {merge}"')
                _, calls, _ = self.script(
                    GATE.with_name("full-ci-status.sh"), gh=gh, GITHUB_SHA=merge, PR_HEAD="b" * 40,
                    RACE_MODE="light", DOCS_ONLY="false", JOB_STATUS="success", STACK_PR="true",
                    GITHUB_SERVER_URL="https://github.com", GITHUB_RUN_ID="12", GITHUB_RUN_ATTEMPT="1")
                sent = [call for call in calls if "POST" in call]
                self.assertEqual((len(calls) - len(sent), len(sent)), (reads, posts))
                # An unreadable status still asks for the full run.
                self.assertTrue(all("state=pending" in call for call in sent))

    def test_full_ci_status_that_github_refuses_only_warns(self):
        _, calls, output = self.script(
            GATE.with_name("full-ci-status.sh"), gh="exit 1", GITHUB_SHA="a" * 40, PR_HEAD="b" * 40,
            RACE_MODE="full", DOCS_ONLY="false", JOB_STATUS="success", STACK_PR="false",
            GITHUB_SERVER_URL="https://github.com", GITHUB_RUN_ID="12", GITHUB_RUN_ATTEMPT="1")
        self.assertEqual(len(calls), 3)
        self.assertIn("::warning::", output)


if __name__ == "__main__":
    unittest.main()
