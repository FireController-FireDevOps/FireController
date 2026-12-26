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
    def run_check(self, source, checkout=None, committed=False, filename="a.go", base="HEAD~1"):
        with tempfile.TemporaryDirectory() as root:
            env = {**os.environ, "GIT_CONFIG_GLOBAL": os.devnull, "GIT_CONFIG_NOSYSTEM": "1"}
            git = lambda *args: subprocess.run(["git", "--literal-pathspecs", "-C", root, *args], check=True, env=env, capture_output=True)
            git("init", "-q")
            git("-c", "user.name=t", "-c", "user.email=t@example.invalid", "commit", "-q", "--allow-empty", "-m", "base")
            Path(root, filename).write_text(source)
            git("add", "--", filename)
            git("-c", "user.name=t", "-c", "user.email=t@example.invalid", "commit", "-q", "-m", "change")
            if checkout is not None:
                Path(root, filename).write_text(checkout)
            if committed:
                env["PRE_PUSH_COMMITTED"] = "1"
            return subprocess.run([str(SCRIPT), base], cwd=root, env=env, capture_output=True, text=True)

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


    def run_hook(self, source, *, ref="refs/heads/topic", missing_base=False, other_commit=False, deletion=False):
        # Invoke the hook against synthetic local refs, without pushing or
        # contacting a remote. Copy the checker so its normal path is used.
        hook = SCRIPT.parents[2] / ".githooks" / "pre-push"
        zero = "0" * 40
        with tempfile.TemporaryDirectory() as root:
            env = {**os.environ, "GIT_CONFIG_GLOBAL": os.devnull, "GIT_CONFIG_NOSYSTEM": "1"}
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
            checker = Path(root, "tools", "ci", SCRIPT.name)
            checker.parent.mkdir(parents=True)
            shutil.copy2(SCRIPT, checker)
            local = zero if deletion else (base if other_commit else head)
            return subprocess.run(
                [str(hook), "origin", "unused-local-only"], cwd=root, env=env,
                input=f"refs/heads/topic {local} {ref} {zero}\n",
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

    def test_hook_develop_requires_exact_checkout_but_deletion_has_no_source(self):
        source = "package a\nfunc  A(){}\n"
        mismatch = self.run_hook(source, ref="refs/heads/develop", other_commit=True)
        self.assertEqual(mismatch.returncode, 1, mismatch.stderr)
        self.assertIn("check out", mismatch.stderr)
        unrelated = self.run_hook(source, other_commit=True, missing_base=True)
        self.assertEqual(unrelated.returncode, 0, unrelated.stderr)
        deleted = self.run_hook(source, deletion=True, missing_base=True)
        self.assertEqual(deleted.returncode, 0, deleted.stderr)


if __name__ == "__main__":
    unittest.main()
