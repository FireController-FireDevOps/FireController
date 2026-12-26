"""The pre-push format check fails on an unformatted Go file it was given."""
import os
import shutil
import subprocess
import tempfile
import unittest
from pathlib import Path

SCRIPT = Path(__file__).resolve().parent / "pre-push-check.sh"


@unittest.skipUnless(shutil.which("gofmt") or shutil.which("go"), "needs Go")
class PrePushCheckTest(unittest.TestCase):
    def run_check(self, source, checkout=None, committed=False, filename="a.go", base="HEAD~1", default_base=None):
        with tempfile.TemporaryDirectory() as root:
            env = {k: v for k, v in os.environ.items() if not k.startswith("GIT_")}
            env.update(GIT_CONFIG_GLOBAL=os.devnull, GIT_CONFIG_NOSYSTEM="1")
            git = lambda *args: subprocess.run(["git", "--literal-pathspecs", "-C", root, *args], check=True, env=env, capture_output=True)
            git("init", "-q")
            git("-c", "user.name=t", "-c", "user.email=t@example.invalid", "commit", "-q", "--allow-empty", "-m", "base")
            Path(root, filename).write_text(source)
            git("add", "--", filename)
            git("-c", "user.name=t", "-c", "user.email=t@example.invalid", "commit", "-q", "-m", "change")
            if default_base == "related":
                git("update-ref", "refs/remotes/origin/develop", "HEAD~1")
            elif default_base == "unrelated":
                other = git("-c", "user.name=t", "-c", "user.email=t@example.invalid",
                            "commit-tree", "HEAD^{tree}", "-m", "unrelated").stdout.strip().decode()
                git("update-ref", "refs/remotes/origin/develop", other)
            if checkout is not None:
                Path(root, filename).write_text(checkout)
            if committed:
                env["PRE_PUSH_COMMITTED"] = "1"
            args = [str(SCRIPT)] if base is None else [str(SCRIPT), base]
            return subprocess.run(args, cwd=root, env=env, capture_output=True, text=True)

    def test_deletion_only_diff_does_not_expand_unset_arrays(self):
        # Invoke the system Bash explicitly: Apple's /bin/bash is 3.2, where
        # set -u treats an initialized empty array as unset.
        with tempfile.TemporaryDirectory() as root:
            env = {k: v for k, v in os.environ.items() if not k.startswith("GIT_")}
            env.update(GIT_CONFIG_GLOBAL=os.devnull, GIT_CONFIG_NOSYSTEM="1")
            def git(*args):
                subprocess.run(["git", "-C", root, *args], check=True, env=env, capture_output=True)
            git("init", "-q")
            Path(root, "a.go").write_text("package a\n")
            git("add", "a.go")
            git("-c", "user.name=t", "-c", "user.email=t@example.invalid", "commit", "-qm", "base")
            git("rm", "a.go")
            git("-c", "user.name=t", "-c", "user.email=t@example.invalid", "commit", "-qm", "deleted")
            for committed in (False, True):
                with self.subTest(committed=committed):
                    run_env = dict(env)
                    run_env.pop("PRE_PUSH_COMMITTED", None)
                    if committed:
                        run_env["PRE_PUSH_COMMITTED"] = "1"
                    result = subprocess.run(["/bin/bash", str(SCRIPT), "HEAD~1"], cwd=root, env=run_env, capture_output=True, text=True)
                    self.assertEqual(result.returncode, 0, result.stderr)

    def test_unformatted_go_fails(self):
        result = self.run_check("package a\nfunc  A(){}\n")
        self.assertEqual(result.returncode, 1, result.stderr)
        self.assertIn("a.go", result.stderr)

    def test_formatted_go_passes(self):
        result = self.run_check("package a\n\nfunc A() {}\n")
        self.assertEqual(result.returncode, 0, result.stderr)


    def test_push_refuses_a_checkout_that_differs_from_the_pushed_commit(self):
        # The unformatted commit must not pass on a reformatted checkout.
        result = self.run_check("package a\nfunc  A(){}\n", checkout="package a\n\nfunc A() {}\n", committed=True)
        self.assertEqual(result.returncode, 1, result.stderr)
        self.assertIn("differ from the checkout", result.stderr)

    def test_push_checks_the_committed_files(self):
        result = self.run_check("package a\nfunc  A(){}\n", committed=True)
        self.assertEqual(result.returncode, 1, result.stderr)
        self.assertIn("a.go", result.stderr)


    def test_odd_names_are_checked_and_compared_literally(self):
        for filename in ("a b.go", "a\nline.go", "café.go", "-a.go", ":(literal)a.go"):
            with self.subTest(filename=filename):
                result = self.run_check("package a\nfunc  A(){}\n", committed=True, filename=filename)
                self.assertEqual(result.returncode, 1, result.stderr)
                result = self.run_check("package a\nfunc  A(){}\n", checkout="package a\n\nfunc A() {}\n", committed=True, filename=filename)
                self.assertEqual(result.returncode, 1, result.stderr)
                self.assertIn("differ from the checkout", result.stderr)

    def test_invalid_base_cannot_silently_pass(self):
        result = self.run_check("package a\nfunc  A(){}\n", committed=True, base="does-not-exist")
        self.assertNotEqual(result.returncode, 0)

    def test_default_base_must_be_available_and_related(self):
        for default_base in (None, "unrelated"):
            with self.subTest(default_base=default_base):
                result = self.run_check("package a\n\nfunc A() {}\n", base=None, default_base=default_base)
                self.assertEqual(result.returncode, 1, result.stderr)
                self.assertIn("fetch origin develop or specify BASE", result.stderr)
        bad = self.run_check("package a\nfunc  A(){}\n", base=None, default_base="related")
        self.assertEqual(bad.returncode, 1, bad.stderr)
        self.assertIn("a.go", bad.stderr)
        good = self.run_check("package a\n\nfunc A() {}\n", base=None, default_base="related")
        self.assertEqual(good.returncode, 0, good.stderr)



    def run_hook(self, source, *, ref="refs/heads/topic", missing_base=False, other_commit=False, deletion=False,
                 annotated_tag=False, remote_tag=False, non_commit_tag=False):
        # Invoke the hook against synthetic local refs, without pushing or
        # contacting a remote. Copy the checker so its normal path is used.
        hook = SCRIPT.parents[2] / ".githooks" / "pre-push"
        zero = "0" * 40
        with tempfile.TemporaryDirectory() as root:
            env = {k: v for k, v in os.environ.items() if not k.startswith("GIT_")}
            env.update(GIT_CONFIG_GLOBAL=os.devnull, GIT_CONFIG_NOSYSTEM="1")
            git = lambda *args: subprocess.run(["git", "-C", root, *args], check=True, env=env, capture_output=True, text=True)
            git("init", "-q")
            git("-c", "user.name=t", "-c", "user.email=t@example.invalid", "commit", "-q", "--allow-empty", "-m", "base")
            base = git("rev-parse", "HEAD").stdout.strip()
            if not missing_base:
                git("update-ref", "refs/remotes/origin/develop", base)
            Path(root, "a.go").write_text(source)
            git("add", "a.go")
            git("-c", "user.name=t", "-c", "user.email=t@example.invalid", "commit", "-q", "-m", "change")
            head = git("rev-parse", "HEAD").stdout.strip()
            if other_commit:
                # The pushed ref really contains the unformatted source,
                # while the checkout contains a subsequent formatted commit.
                git("update-ref", "refs/heads/topic", head)
                Path(root, "a.go").write_text("package a\n\nfunc A() {}\n")
                git("add", "a.go")
                git("-c", "user.name=t", "-c", "user.email=t@example.invalid",
                    "commit", "-qm", "formatted checkout")
            local_ref, local_object, remote_object = "refs/heads/topic", head, zero
            if annotated_tag:
                target = git("rev-parse", head + "^{tree}").stdout.strip() if non_commit_tag else head
                git("-c", "user.name=t", "-c", "user.email=t@example.invalid", "-c", "tag.gpgsign=false",
                    "tag", "-a", "-m", "fixture tag", "test", target)
                local_ref = "refs/tags/test"
                local_object = git("rev-parse", local_ref).stdout.strip()
                self.assertNotEqual(local_object, target)
            if remote_tag:
                git("-c", "user.name=t", "-c", "user.email=t@example.invalid", "-c", "tag.gpgsign=false",
                    "tag", "-a", "-m", "old fixture tag", "old", base)
                remote_object = git("rev-parse", "refs/tags/old").stdout.strip()
                self.assertNotEqual(remote_object, base)
            checker = Path(root, "tools", "ci", SCRIPT.name)
            checker.parent.mkdir(parents=True)
            shutil.copy2(SCRIPT, checker)
            local = zero if deletion else local_object
            return subprocess.run(
                [str(hook), "origin", "unused-local-only"], cwd=root, env=env,
                input=f"{local_ref} {local} {ref} {remote_object}\n",
                capture_output=True, text=True,
            )

    def test_hook_checks_new_branch_against_stack_base(self):
        good = self.run_hook("package a\n\nfunc A() {}\n")
        self.assertEqual(good.returncode, 0, good.stderr)
        bad = self.run_hook("package a\nfunc  A(){}\n")
        self.assertEqual(bad.returncode, 1, bad.stderr)
        self.assertIn("a.go", bad.stderr)
        missing = self.run_hook("package a\nfunc  A(){}\n", missing_base=True)
        self.assertEqual(missing.returncode, 1, missing.stderr)
        self.assertIn("no merge base", missing.stderr)

    def test_hook_peels_annotated_tags_to_exact_source_commit(self):
        formatted = "package a\n\nfunc A() {}\n"
        unformatted = "package a\nfunc  A(){}\n"
        for remote_tag in (False, True):
            with self.subTest(remote_tag=remote_tag):
                kwargs = dict(ref="refs/tags/test", annotated_tag=True,
                              remote_tag=remote_tag, missing_base=remote_tag)
                good = self.run_hook(formatted, **kwargs)
                self.assertEqual(good.returncode, 0, good.stderr)
                bad = self.run_hook(unformatted, **kwargs)
                self.assertEqual(bad.returncode, 1, bad.stderr)
                self.assertIn("a.go", bad.stderr)
                mismatch = self.run_hook(unformatted, other_commit=True, **kwargs)
                self.assertEqual(mismatch.returncode, 1, mismatch.stderr)
                self.assertIn("check out", mismatch.stderr)
        tree_tag = self.run_hook(formatted, ref="refs/tags/test", annotated_tag=True, non_commit_tag=True)
        self.assertEqual(tree_tag.returncode, 1, tree_tag.stderr)
        self.assertIn("does not identify a commit", tree_tag.stderr)
        deleted = self.run_hook(formatted, ref="refs/tags/test", annotated_tag=True,
                                deletion=True, missing_base=True)
        self.assertEqual(deleted.returncode, 0, deleted.stderr)

    def test_hook_every_push_requires_exact_checkout_but_deletion_has_no_source(self):
        source = "package a\nfunc  A(){}\n"
        for ref in ("refs/heads/develop", "refs/heads/topic", "refs/tags/test"):
            for missing_base in (False, True):
                with self.subTest(ref=ref, missing_base=missing_base):
                    mismatch = self.run_hook(source, ref=ref, other_commit=True, missing_base=missing_base)
                    self.assertEqual(mismatch.returncode, 1, mismatch.stderr)
                    self.assertIn("check out", mismatch.stderr)
                    self.assertIn(ref, mismatch.stderr)
        deleted = self.run_hook(source, deletion=True, missing_base=True, other_commit=True)
        self.assertEqual(deleted.returncode, 0, deleted.stderr)


if __name__ == "__main__":
    unittest.main()
