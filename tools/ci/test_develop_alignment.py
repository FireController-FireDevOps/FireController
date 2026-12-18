import importlib.util
import os
import subprocess
import tempfile
import unittest
from contextlib import redirect_stdout, redirect_stderr
from io import StringIO
from pathlib import Path

spec = importlib.util.spec_from_file_location("develop_alignment", Path(__file__).with_name("develop-alignment.py"))
alignment = importlib.util.module_from_spec(spec)
spec.loader.exec_module(alignment)


class DevelopAlignmentTest(unittest.TestCase):
    def setUp(self):
        self.dir = tempfile.TemporaryDirectory()
        self.addCleanup(self.dir.cleanup)
        self.cwd = os.getcwd()
        os.chdir(self.dir.name)
        self.addCleanup(os.chdir, self.cwd)
        self.git("init", "-q", "-b", "main")
        self.git("config", "user.email", "fixture@example.invalid")
        self.git("config", "user.name", "Fixture")
        self.commit("app.py", ["def base():", "    return 'base value'"])
        self.main = self.head()

    def git(self, *args):
        return subprocess.run(["git", *args], check=True, capture_output=True, text=True).stdout.strip()

    def head(self):
        return self.git("rev-parse", "HEAD")

    def commit(self, path, lines):
        Path(path).write_text("\n".join(lines) + "\n")
        self.git("add", path)
        self.git("commit", "-q", "-m", path)

    def run_check(self, head, develop, allowance=0):
        with redirect_stdout(StringIO()), redirect_stderr(StringIO()):
            return alignment.main(["--base", self.main, "--head", head, "--develop", develop, "--allowance", str(allowance)])

    def test_slice_of_develop_and_stale_develop_code_pass(self):
        self.git("checkout", "-q", "-b", "develop")
        self.commit("feature.py", ["def feature():", "    return 'first version of feature'"])
        sliced = self.head()
        # develop later rewrites the feature; the slice still carries the old text
        self.commit("feature.py", ["def feature():", "    return 'second version of feature'"])
        self.assertEqual(self.run_check(sliced, self.head()), 0)

    def test_new_stack_only_content_fails_beyond_allowance(self):
        self.git("checkout", "-q", "-b", "develop")
        self.commit("feature.py", ["def feature():", "    return 'develop feature'"])
        develop = self.head()
        self.git("checkout", "-q", "-b", "stack")
        self.commit("feature.py", ["def feature():", "    return 'develop feature'", "def stack_only_feature():", "    return 'never reached develop'"])
        self.assertEqual(self.run_check(self.head(), develop), 1)
        self.assertEqual(self.run_check(self.head(), develop, allowance=2), 0)

    def test_trivial_lines_are_ignored(self):
        self.git("checkout", "-q", "-b", "develop")
        develop = self.head()
        self.git("checkout", "-q", "-b", "stack")
        self.commit("app.py", ["def base():", "    return 'base value'", "", "}", "pass"])
        self.assertEqual(self.run_check(self.head(), develop), 0)


if __name__ == "__main__":
    unittest.main()
