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
                "IS_DRAFT": "false",
                "RACE_MODE": "full",
                "RACE_PACKAGES": "",
                "RACE_SHARDS": "",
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

    def test_docs_only_is_valid_for_a_stack_event_but_refused_on_protected_bases(self):
        docs = {
            "DOCS_ONLY": "true",
            "LINUX_RESULT": "skipped",
            "QUALIFICATION_RESULT": "skipped",
            "NATIVE_RESULT": "skipped",
        }
        result = self.gate(**docs, BASE_REF="feature/stack")
        self.assertEqual(result.returncode, 0, result.stdout + result.stderr)
        self.assert_rejected(**docs, BASE_REF="Main")
        self.assert_rejected(**docs, BASE_REF="DeVeLoP")

    def test_selector_selects_light_without_provider_reads_for_same_repo_stack(self):
        with TemporaryDirectory() as path:
            directory = Path(path)
            provider = directory / "gh"
            provider.write_text('#!/bin/sh\ntouch "$PROVIDER_READS"\nexit 1\n', encoding="utf-8")
            provider.chmod(0o700)
            output = directory / "output"
            reads = directory / "provider-reads"
            for base, draft in (("Main", "true"), ("DEVELOP", "true"), ("feature/stack", "false"), ("feature/stack", ""), ("feature/stack", "true")):
                with self.subTest(base=base, draft=draft):
                    output.write_text("", encoding="utf-8")
                    result = subprocess.run(
                        ["bash", str(SELECTOR), "topology"], capture_output=True, text=True, env={
                            "PATH": f"{directory}:{os.defpath}",
                            "GITHUB_EVENT_NAME": "pull_request",
                            "SAME_REPOSITORY": "true",
                            "BASE_REF": base,
                            "IS_DRAFT": draft,
                            "GITHUB_OUTPUT": str(output),
                            "GITHUB_REPOSITORY": "example/unit",
                            "RUNNER_TEMP": path,
                            "PROVIDER_READS": str(reads),
                        },
                    )
                    self.assertEqual(result.returncode, 0, result.stderr)
                    expected = "light" if base == "feature/stack" else "full"
                    self.assertEqual(output.read_text(encoding="utf-8"), f"policy={expected}\n")
                    self.assertFalse(reads.exists())

    def test_light_mode_keeps_protected_and_exact_required_jobs(self):
        light = {
            "BASE_REF": "feature/stack",
            "RACE_MODE": "light",
            "LINUX_RESULT": "skipped",
            "NATIVE_OS": '["windows-latest"]',
        }
        for draft in ("true", "false"):
            with self.subTest(draft=draft):
                self.assertEqual(self.gate(**light, IS_DRAFT=draft).returncode, 0)
        for overrides in (
            {"BASE_REF": "main"}, {"BASE_REF": "MAIN"}, {"BASE_REF": "DeVeLoP"},
            {"BASE_REF": ""}, {"SAME_REPOSITORY": "false"}, {"EVENT_NAME": "push"},
            {"EVENT_NAME": "workflow_dispatch"}, {"RACE_PACKAGES": "example/pkg"},
            {"LINUX_RESULT": "success"}, {"QUALIFICATION_RESULT": "failure"},
            {"NATIVE_RESULT": "skipped"}, {"STATIC_RESULT": "failure"},
        ):
            with self.subTest(overrides=overrides):
                self.assert_rejected(**{**light, **overrides})

    def test_full_protected_run_cannot_skip_macos_without_reuse_proof(self):
        self.assert_rejected(NATIVE_OS='["windows-latest"]')

    def test_full_macos_reuse_requires_same_repository_stack_pr(self):
        reuse = {
            "BASE_REF": "feature/stack",
            "MACOS_REUSE": "true",
            "NATIVE_OS": '["windows-latest"]',
        }
        result = self.gate(**reuse)
        self.assertEqual(result.returncode, 0, result.stdout + result.stderr)
        for case, overrides in {
            "main": {"BASE_REF": "main"},
            "develop": {"BASE_REF": "develop"},
            "mixed main": {"BASE_REF": "Main"},
            "mixed develop": {"BASE_REF": "DeVeLoP"},
            "fork": {"SAME_REPOSITORY": "false"},
            "push": {"EVENT_NAME": "push", "BASE_REF": ""},
        }.items():
            with self.subTest(case=case):
                self.assert_rejected(**{**reuse, **overrides})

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
        }
        self.assertEqual(self.gate(**website).returncode, 0)
        self.assert_rejected(**{**website, "RACE_MODE": "draft"})

    def test_scoped_race_is_rejected_for_protected_base_or_fork(self):
        scoped = {
            "RACE_MODE": "scoped",
            "RACE_PACKAGES": "example/pkg",
            "RACE_SHARDS": "[0]",
            "NATIVE_OS": '["windows-latest"]',
            "BASE_REF": "feature/stack",
        }
        self.assertEqual(self.gate(**scoped).returncode, 0)
        for base in ("main", "MAIN", "DeVeLoP"):
            with self.subTest(base=base):
                self.assert_rejected(**{**scoped, "BASE_REF": base})
        self.assert_rejected(**{**scoped, "SAME_REPOSITORY": "false"})

    def test_draft_mode_is_limited_to_verified_stack_pr_shape(self):
        draft = {
            "RACE_MODE": "draft",
            "RACE_PACKAGES": "",
            "RACE_SHARDS": "",
            "LINUX_RESULT": "skipped",
            "NATIVE_OS": '["windows-latest"]',
            "BASE_REF": "feature/stack",
            "IS_DRAFT": "true",
        }
        self.assertEqual(self.gate(**draft).returncode, 0)
        self.assert_rejected(**{**draft, "IS_DRAFT": "false"})
        self.assert_rejected(**{**draft, "SAME_REPOSITORY": "false"})
        self.assert_rejected(**{**draft, "BASE_REF": "develop"})
        self.assert_rejected(**{**draft, "EVENT_NAME": "push"})

    def test_scoped_race_requires_windows_only_native_job(self):
        scoped = {
            "RACE_MODE": "scoped",
            "RACE_PACKAGES": "example/pkg",
            "RACE_SHARDS": "[0]",
            "NATIVE_OS": '["windows-latest"]',
            "BASE_REF": "feature/stack",
        }
        self.assert_rejected(**{**scoped, "NATIVE_OS": '["macos-latest"]'})
        self.assert_rejected(
            **{**scoped, "NATIVE_OS": '["windows-latest","macos-latest"]'}
        )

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
        self.assert_rejected(**{**reuse, "RACE_MODE": "scoped"})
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

    def test_s01_container_is_required_fresh_even_with_exact_older_proof(self):
        selected = {"S01_CONTAINER_REQUIRED": "true"}
        self.assertEqual(self.gate(**selected).returncode, 0)
        for status in ("skipped", "failure", "cancelled", ""):
            self.assert_rejected(**selected, CONTAINER_RESULT=status)
        reuse = dict(HEAVY_REUSE="true", MACOS_REUSE="true", LINUX_RESULT="skipped",
                     QUALIFICATION_RESULT="skipped", NATIVE_RESULT="skipped",
                     NATIVE_OS='["windows-latest"]', BASE_REF="feature/stack")
        self.assertEqual(self.gate(**selected, **reuse).returncode, 0)
        self.assert_rejected(**selected, **reuse, CONTAINER_RESULT="skipped")
        docs = dict(DOCS_ONLY="true", LINUX_RESULT="skipped", QUALIFICATION_RESULT="skipped",
                    NATIVE_RESULT="skipped", BASE_REF="feature/stack")
        self.assertEqual(self.gate(**selected, **docs, CONTAINER_RESULT="skipped").returncode, 0)
        self.assert_rejected(**selected, **docs, CONTAINER_RESULT="success")

    def test_macos_without_runner_cannot_replace_native_success(self):
        for result in ("failure", "cancelled", "skipped"):
            self.assert_rejected(NATIVE_RESULT=result, NATIVE_MACOS_LOST="true")

    def test_develop_push_keeps_both_native_platforms(self):
        push = dict(EVENT_NAME="push", SAME_REPOSITORY="false", BASE_REF="", SOURCE_REF="refs/heads/develop")
        self.assertEqual(self.gate(**push).returncode, 0)
        self.assert_rejected(NATIVE_OS='["windows-latest"]', **push)

    def test_light_pr_into_main_never_satisfies_current_required_gate(self):
        light = dict(RACE_MODE="light", LINUX_RESULT="skipped", NATIVE_OS='["windows-latest"]', BASE_REF="main", HEAD_REF="claude/slice")
        self.assert_rejected(**light)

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
            output, _, _ = self.script(SELECTOR, "race", gh="exit 1", STACK_POLICY="light", FULL_LABEL=label)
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
