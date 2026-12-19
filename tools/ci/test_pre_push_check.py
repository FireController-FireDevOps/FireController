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
    def run_check(self, source, checkout=None, committed=False):
        with tempfile.TemporaryDirectory() as root:
            env = {**os.environ, "GIT_CONFIG_GLOBAL": os.devnull, "GIT_CONFIG_NOSYSTEM": "1"}
            git = lambda *args: subprocess.run(["git", "-C", root, *args], check=True, env=env, capture_output=True)
            git("init", "-q")
            git("-c", "user.name=t", "-c", "user.email=t@example.invalid", "commit", "-q", "--allow-empty", "-m", "base")
            Path(root, "a.go").write_text(source)
            git("add", "a.go")
            git("-c", "user.name=t", "-c", "user.email=t@example.invalid", "commit", "-q", "-m", "change")
            if checkout is not None:
                Path(root, "a.go").write_text(checkout)
            if committed:
                env["PRE_PUSH_COMMITTED"] = "1"
            return subprocess.run([str(SCRIPT), "HEAD~1"], cwd=root, env=env, capture_output=True, text=True)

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


if __name__ == "__main__":
    unittest.main()
