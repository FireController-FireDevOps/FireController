"""Contract tests for the required CI result gate."""

import os
from pathlib import Path
import subprocess
import unittest


GATE = Path(__file__).with_name("validate-ci.sh")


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

if __name__ == "__main__":
    unittest.main()
