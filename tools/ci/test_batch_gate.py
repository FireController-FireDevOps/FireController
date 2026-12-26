import contextlib
import io
from pathlib import Path
import os
import subprocess
import sys
from tempfile import TemporaryDirectory
import unittest
from unittest.mock import patch

sys.path.insert(0, str(Path(__file__).resolve().parent))
import batch_gate


class BatchGateTest(unittest.TestCase):
    def setUp(self):
        work = TemporaryDirectory()
        self.addCleanup(work.cleanup)
        self.home, self.repo = Path(work.name) / "home", Path(work.name) / "repo"
        self.repo.mkdir()
        self.env = {**os.environ, "HOME": str(self.home), "GIT_CONFIG_GLOBAL": os.devnull, "MAKEFLAGS": ""}
        self.env.pop("MAKE", None)
        self.git("init", "-q")
        self.commit("first")
        self.addCleanup(os.chdir, os.getcwd())
        os.chdir(self.repo)

    def git(self, *args):
        return subprocess.run(["git", "-c", "user.name=t", "-c", "user.email=t@example.invalid", *args], cwd=self.repo,
                              env=self.env, check=True, capture_output=True, text=True).stdout.strip()

    def commit(self, text, name="file"):
        (self.repo / name).write_text(text)
        self.git("add", name)
        self.git("commit", "-qm", "gate")
        return self.git("rev-parse", "HEAD")

    def gate(self, hosted=None, *argv):
        with patch.object(Path, "home", return_value=self.home), patch.dict(os.environ, self.env), \
                patch.object(batch_gate, "hosted_run", hosted), \
                contextlib.redirect_stdout(io.StringIO()), contextlib.redirect_stderr(io.StringIO()) as errors:
            return batch_gate.main(list(argv)), errors.getvalue()

    def passed(self):
        with patch.object(Path, "home", return_value=self.home):
            return batch_gate.passed()

    def test_records_only_an_exact_clean_commit_that_ci_passed(self):
        first = self.git("rev-parse", "HEAD")
        only_first = lambda commit: (commit == first, "verdict on " + commit)
        self.assertEqual(self.gate(only_first)[0], 0)
        self.assertEqual(self.passed(), [first])

        second = self.commit("second")
        code, errors = self.gate(only_first)
        self.assertEqual(code, 1)
        self.assertIn("verdict on " + second, errors)
        (self.repo / "file").write_text("edited")
        with self.assertRaises(SystemExit):
            self.gate(lambda _: (True, ""))
        self.assertEqual(self.passed(), [first])

        self.git("checkout", "-q", "file")
        self.assertEqual(self.gate(lambda _: (True, ""))[0], 0)
        self.assertEqual(self.passed(), [second, first])

    def test_unreadable_github_is_not_a_pass(self):
        with patch.object(batch_gate.subprocess, "run", side_effect=OSError("GitHub is down")):
            self.assertEqual(batch_gate.hosted_run("a" * 40), (False, "GitHub could not be read: GitHub is down"))

    def test_local_gate_records_an_exact_commit_that_passed_every_target_without_asking_ci(self):
        good = self.commit("check-predeploy build browser-smoke:\n\t@true\n", "Makefile")
        self.assertEqual(self.gate(None, "--local")[0], 0)
        self.commit("check-predeploy build:\n\t@true\nbrowser-smoke:\n\t@false\n", "Makefile")
        self.assertNotEqual(self.gate(None, "--local")[0], 0)
        self.commit("check-predeploy browser-smoke:\n\t@true\nbuild:\n\t@git -c user.name=t -c user.email=t@example.invalid commit -q --allow-empty -m moved\n", "Makefile")
        with self.assertRaises(SystemExit):
            self.gate(None, "--local")
        self.assertEqual(self.passed(), [good])

    def test_unreadable_record_counts_as_no_gate_and_history_is_bounded(self):
        with patch.object(Path, "home", return_value=self.home):
            for n in range(batch_gate.KEEP + 5):
                batch_gate.record("%040x" % n)
            self.assertEqual(len(batch_gate.passed()), batch_gate.KEEP)
            batch_gate.receipt().write_text("{")
            self.assertEqual(batch_gate.passed(), [])


if __name__ == "__main__":
    unittest.main()
