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
        self.commit("check-predeploy build browser-smoke:\n\t@true\n")

    def git(self, *args):
        return subprocess.run(["git", "-c", "user.name=t", "-c", "user.email=t@example.invalid", *args], cwd=self.repo,
                              env=self.env, check=True, capture_output=True, text=True).stdout.strip()

    def commit(self, makefile):
        (self.repo / "Makefile").write_text(makefile)
        self.git("add", "Makefile")
        self.git("commit", "-qm", "gate")
        return self.git("rev-parse", "HEAD")

    def gate(self):
        return subprocess.run([sys.executable, batch_gate.__file__], cwd=self.repo, env=self.env,
                              capture_output=True, text=True).returncode

    def passed(self):
        with patch.object(Path, "home", return_value=self.home):
            return batch_gate.passed()

    def test_records_only_an_exact_clean_commit_that_passed_every_target(self):
        first = self.git("rev-parse", "HEAD")
        self.assertEqual(self.gate(), 0)
        self.assertEqual(self.passed(), [first])

        (self.repo / "Makefile").write_text("check-predeploy build browser-smoke:\n\t@true # edited\n")
        self.assertNotEqual(self.gate(), 0)
        self.commit("check-predeploy build:\n\t@true\nbrowser-smoke:\n\t@false\n")
        self.assertNotEqual(self.gate(), 0)
        self.commit("check-predeploy browser-smoke:\n\t@true\nbuild:\n\t@git -c user.name=t -c user.email=t@example.invalid commit -q --allow-empty -m moved\n")
        self.assertNotEqual(self.gate(), 0)
        self.assertEqual(self.passed(), [first])

        second = self.commit("check-predeploy build browser-smoke:\n\t@true\n")
        self.assertEqual(self.gate(), 0)
        self.assertEqual(self.passed(), [second, first])

    def test_unreadable_record_counts_as_no_gate_and_history_is_bounded(self):
        with patch.object(Path, "home", return_value=self.home):
            for n in range(batch_gate.KEEP + 5):
                batch_gate.record("%040x" % n)
            self.assertEqual(len(batch_gate.passed()), batch_gate.KEEP)
            batch_gate.receipt().write_text("{")
            self.assertEqual(batch_gate.passed(), [])


if __name__ == "__main__":
    unittest.main()
