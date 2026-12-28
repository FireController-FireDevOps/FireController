import contextlib
import io
import json
from pathlib import Path
import os
import subprocess
import sys
import time
from tempfile import TemporaryDirectory
import unittest
from unittest.mock import Mock, patch

sys.path.insert(0, str(Path(__file__).resolve().parent))
import batch_gate


class BatchGateTest(unittest.TestCase):
    def setUp(self):
        work = TemporaryDirectory()
        self.addCleanup(work.cleanup)
        self.home, self.repo = Path(work.name) / "home", Path(work.name) / "repo"
        self.repo.mkdir()
        self.env = {**{k: v for k, v in os.environ.items() if not k.startswith("GIT_")}, "HOME": str(self.home), "GIT_CONFIG_GLOBAL": os.devnull, "MAKEFLAGS": ""}
        self.env.update(FIRECONTROLLER_MACHINE_LOCK="off")
        self.env.pop("FIRECONTROLLER_MACHINE_LOCK_HOLDER", None)
        self.env.pop("HEAVY_JOB_RUNNER", None)
        self.env.pop("MAKE", None)
        self.env.pop("GNUMAKEFLAGS", None)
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
        with patch.object(Path, "home", return_value=self.home), patch.dict(os.environ, self.env, clear=True), \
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

    def test_gate_and_local_recipes_use_current_checkout(self):
        self.commit('check-predeploy build browser-smoke:\n\t@test -z "$$GIT_DIR$$GIT_WORK_TREE$$GIT_INDEX_FILE"\n', 'Makefile')
        other = self.repo.parent / 'other'
        self.git('clone', '-q', '.', str(other))
        self.env.update(GIT_DIR=str(other / '.git'), GIT_WORK_TREE=str(other),
                        GIT_INDEX_FILE=str(other / '.git/index'))
        (self.repo / 'file').write_text('edited')
        with self.assertRaisesRegex(SystemExit, 'tracked changes'):
            self.gate(lambda _: (True, ''))
        self.assertEqual(self.passed(), [])
        (self.repo / 'file').write_text('first')
        self.assertEqual(self.gate(None, '--local')[0], 0)

    def test_replacement_tree_cannot_attest_original_commit(self):
        original = self.commit("check-predeploy build browser-smoke:\n\t@false\n", "Makefile")
        replacement = self.commit("check-predeploy build browser-smoke:\n\t@true\n", "Makefile")
        self.git("checkout", "-q", "--detach", original)
        # Only this disposable fixture has a replacement ref. Git can retain
        # the original HEAD identity while materializing the replacement tree.
        self.git("replace", original, replacement)
        self.git("reset", "--hard", original)
        self.assertEqual(self.git("rev-parse", "HEAD"), original)
        self.assertEqual(self.git("status", "--porcelain"), "")
        self.assertIn("@true", (self.repo / "Makefile").read_text())
        self.env["GIT_NO_REPLACE_OBJECTS"] = "1"
        self.assertNotEqual(self.git("status", "--porcelain"), "")
        hosted = Mock(return_value=(True, "green"))
        with self.assertRaisesRegex(SystemExit, "tracked changes"):
            self.gate(hosted)
        hosted.assert_not_called()
        with self.assertRaisesRegex(SystemExit, "tracked changes"):
            self.gate(None, "--local")
        self.assertEqual(self.passed(), [])

        # A clean genuine tree remains eligible for hosted proof, even
        # when the unused replacement ref still exists; local checks must
        # execute the original failing recipe, not its replacement.
        self.git("reset", "--hard", original)
        self.assertIn("@false", (self.repo / "Makefile").read_text())
        self.assertEqual(self.git("status", "--porcelain"), "")
        self.assertEqual(self.gate(hosted)[0], 0)
        hosted.assert_called_once_with(original)
        self.assertNotEqual(self.gate(None, "--local")[0], 0)
        self.assertEqual(self.passed(), [original])
        self.assertEqual(self.git("show-ref", "--verify", "refs/replace/" + original).split()[0],
                         replacement)

    def test_local_gate_cannot_attest_a_checkout_switched_away_and_back(self):
        original = self.commit("check-predeploy build browser-smoke:\n\t@false\n", "Makefile")
        other = self.commit("check-predeploy build browser-smoke:\n\t@true\n", "Makefile")
        self.git("checkout", "-q", "--detach", original)
        import machine_lock
        run = machine_lock.run_group
        switched = False

        def move_caller_during_make(args, interrupted, **kwargs):
            nonlocal switched
            if not switched:
                self.git("checkout", "-q", "--detach", other)
                switched = True
            result = run(args, interrupted, **kwargs)
            if args[1] == "browser-smoke" or result:
                self.git("checkout", "-q", "--detach", original)
            return result

        before = self.git("worktree", "list", "--porcelain")
        with patch.object(machine_lock, "run_group", side_effect=move_caller_during_make):
            code, _ = self.gate(None, "--local")
        self.assertEqual(self.git("worktree", "list", "--porcelain"), before)
        self.assertTrue(switched)
        self.assertEqual(self.git("rev-parse", "HEAD"), original)
        self.assertNotEqual(code, 0)
        self.assertEqual(self.passed(), [])

    def test_private_qualification_keeps_tools_but_not_caller_ignored_sources(self):
        self.commit("node_modules/\nwebapp/node_modules/\nignored-source\n", ".gitignore")
        (self.repo / "webapp").mkdir()
        self.commit("{}", "webapp/package.json")
        for name in ("node_modules", "webapp/node_modules"):
            (self.repo / name).mkdir()
            (self.repo / name / "installed-tool").write_text("tool")
        (self.repo / "ignored-source").write_text("caller only")
        proof = self.repo.parent / "proof"
        self.env["PROOF"] = str(proof)
        self.env["GO_TEST_JOBS"] = "2"
        head = self.commit(
            "check-predeploy build browser-smoke:\n"
            "\t@test -f node_modules/installed-tool && test -f webapp/node_modules/installed-tool\n"
            "\t@test ! -e ignored-source && test \"$$GO_TEST_JOBS\" = 2\n"
            "\t@pwd > \"$$PROOF\"\n", "Makefile")
        before = self.git("worktree", "list", "--porcelain")
        self.assertEqual(self.gate(None, "--local")[0], 0)
        self.assertEqual(self.passed(), [head])
        checkout = Path(proof.read_text().strip())
        self.assertNotEqual(checkout, self.repo)
        self.assertFalse(checkout.exists())
        self.assertEqual(self.git("worktree", "list", "--porcelain"), before)
        self.assertEqual((self.repo / "ignored-source").read_text(), "caller only")
        self.assertTrue((self.repo / "node_modules/installed-tool").is_file())

    @unittest.skipUnless(sys.platform.startswith("linux"), "requires process and lock observation")
    def test_local_gate_signal_drains_private_workload_before_cleanup(self):
        self.exercise_local_gate_cancellation(independent_phase=False)

    @unittest.skipUnless(sys.platform.startswith("linux"), "requires phase watchdog")
    def test_local_gate_signal_drains_independent_phase_before_cleanup(self):
        self.exercise_local_gate_cancellation(independent_phase=True)

    def exercise_local_gate_cancellation(self, independent_phase):
        import fcntl
        import signal
        import shlex

        root = self.repo.parent
        lock = root / "machine.lock"
        ready, release = root / "ready", root / "release"
        workload = root / "workload.py"
        workload.write_text(
            "import os, signal, time\nfrom pathlib import Path\n"
            "signal.signal(signal.SIGTERM, signal.SIG_IGN)\n"
            f"Path({str(ready)!r}).write_text(str(os.getpid()))\n"
            f"while not Path({str(release)!r}).exists(): time.sleep(.02)\n")
        machine_lock = Path(batch_gate.__file__).with_name("machine_lock.py")
        if independent_phase:
            phase = root / "phase.py"
            phase.write_text(
                "import sys\n"
                f"sys.path.insert(0, {str(machine_lock.parent)!r})\n"
                "import machine_lock\n"
                f"sys.exit(machine_lock.run_held([{sys.executable!r}, {str(workload)!r}]))\n")
            workload_command = [sys.executable, str(phase)]
        else:
            workload_command = [sys.executable, str(workload)]
        command = shlex.join([sys.executable, str(machine_lock), "run", "--", *workload_command])
        self.commit("check-predeploy:\n\t@" + command +
                    "\nbuild browser-smoke:\n\t@true\n", "Makefile")
        before = self.git("worktree", "list", "--porcelain")
        env = {k: v for k, v in self.env.items() if k not in {
            "CI", "FIRECONTROLLER_MACHINE_LOCK", "FIRECONTROLLER_MACHINE_LOCK_HOLDER", "HEAVY_JOB_RUNNER"}}
        env.update(FIRECONTROLLER_MACHINE_LOCK_PATH=str(lock), TMPDIR=str(root))
        proc = subprocess.Popen([sys.executable, str(batch_gate.__file__), "--local"],
                                cwd=self.repo, env=env, start_new_session=True,
                                stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL)
        try:
            deadline = time.monotonic() + 8
            while not ready.exists() and proc.poll() is None and time.monotonic() < deadline:
                time.sleep(.02)
            self.assertTrue(ready.exists(), "private workload did not start")
            with lock.open("a+") as handle:
                with self.assertRaises(BlockingIOError):
                    fcntl.flock(handle, fcntl.LOCK_EX | fcntl.LOCK_NB)
                proc.send_signal(signal.SIGTERM)
                self.assertEqual(proc.wait(timeout=12), 128 + signal.SIGTERM)
                fcntl.flock(handle, fcntl.LOCK_EX | fcntl.LOCK_NB)
            pid = int(ready.read_text())
            stat = Path("/proc") / str(pid) / "stat"
            try:
                self.assertIn(stat.read_text().rsplit(") ", 1)[1].split()[0], ("Z", "X"))
            except FileNotFoundError:
                pass
            self.assertEqual(self.git("worktree", "list", "--porcelain"), before)
            self.assertEqual(self.passed(), [])
        finally:
            release.touch()
            if proc.poll() is None:
                proc.terminate()
                proc.wait(timeout=12)
            # A baseline failure can leave its own detached private checkout.
            # Wait for the disposable workload to release its lock before
            # removing only that fixture's unique temporary worktree.
            deadline = time.monotonic() + 8
            with lock.open("a+") as handle:
                while True:
                    try:
                        fcntl.flock(handle, fcntl.LOCK_EX | fcntl.LOCK_NB)
                        break
                    except BlockingIOError:
                        if time.monotonic() >= deadline:
                            raise
                        time.sleep(.02)
            for checkout in root.glob("fc-batch-gate-*/checkout"):
                if (checkout / ".git").is_file():
                    self.git("worktree", "remove", "--force", str(checkout))

    @unittest.skipUnless(sys.platform.startswith("linux"), "requires external runner custody")
    def test_local_gate_reuses_one_configured_external_turn_for_nested_make(self):
        import shutil
        import shlex
        if not shutil.which("flock"):
            self.skipTest("requires util-linux flock")
        root = self.repo.parent
        outer, local, log = root / "outer.lock", root / "local.lock", root / "targets"
        admission = root / "admission"
        runner = root / "runner.py"
        runner.write_text(
            "import os, sys\nfrom pathlib import Path\n"
            f"with Path({str(admission)!r}).open('a') as out: out.write('turn\\n')\n"
            f"os.execv({shutil.which('flock')!r}, [{shutil.which('flock')!r}, '--close', {str(outer)!r}, *sys.argv[1:]])\n")
        machine_lock = Path(batch_gate.__file__).with_name("machine_lock.py")
        command = shlex.join([sys.executable, str(machine_lock), "run", "--", "sh", "-c",
            f"! flock -n {shlex.quote(str(outer))} true && "
            f"! flock -n {shlex.quote(str(local))} true && "
            f'test -z "$HEAVY_JOB_RUNNER" && echo "$TARGET" >> {shlex.quote(str(log))}'])
        head = self.commit("check-predeploy build browser-smoke:\n\t@TARGET=$@ " + command.replace("$", "$$") + "\n", "Makefile")
        self.env.pop("CI", None)
        self.env.pop("FIRECONTROLLER_MACHINE_LOCK", None)
        self.env.update(FIRECONTROLLER_MACHINE_LOCK_PATH=str(local),
                        HEAVY_JOB_RUNNER=shlex.join([sys.executable, str(runner)]))
        self.assertEqual(self.gate(None, "--local")[0], 0)
        self.assertEqual(admission.read_text().splitlines(), ["turn"])
        self.assertEqual(log.read_text().splitlines(), list(batch_gate.LOCAL_TARGETS))
        self.assertEqual(self.passed(), [head])

    @unittest.skipUnless(sys.platform.startswith("linux"), "requires inherited machine turn")
    def test_local_gate_can_run_under_an_already_owned_turn(self):
        head = self.commit("check-predeploy build browser-smoke:\n\t@true\n", "Makefile")
        machine_lock = Path(batch_gate.__file__).with_name("machine_lock.py")
        env = {k: v for k, v in self.env.items() if k not in {
            "CI", "FIRECONTROLLER_MACHINE_LOCK", "FIRECONTROLLER_MACHINE_LOCK_HOLDER", "HEAVY_JOB_RUNNER"}}
        env.update(FIRECONTROLLER_MACHINE_LOCK_PATH=str(self.repo.parent / "machine.lock"))
        result = subprocess.run([sys.executable, str(machine_lock), "run", "--",
                                 sys.executable, str(batch_gate.__file__), "--local"],
                                cwd=self.repo, env=env, capture_output=True, text=True, timeout=15)
        self.assertEqual(result.returncode, 0, result.stdout + result.stderr)
        self.assertEqual(self.passed(), [head])

    def test_untracked_files_refuse_hosted_and_local_receipts(self):
        self.commit("check-predeploy build browser-smoke:\n\t@true\n", "Makefile")
        (self.repo / "new-source.go").write_text("package fixture")
        hosted = unittest.mock.Mock(return_value=(True, "green"))
        with self.assertRaisesRegex(SystemExit, "untracked files"):
            self.gate(hosted)
        hosted.assert_not_called()
        with self.assertRaisesRegex(SystemExit, "untracked files"):
            self.gate(None, "--local")
        self.assertEqual(self.passed(), [])

    def test_hidden_index_changes_refuse_hosted_and_local_receipts(self):
        self.commit("check-predeploy build browser-smoke:\n\t@touch make-ran\n", "Makefile")
        for flag, tag in (("assume-unchanged", "h"), ("skip-worktree", "S")):
            with self.subTest(flag=flag):
                self.git("update-index", "--" + flag, "file")
                (self.repo / "file").write_text("hidden edit")
                self.assertEqual(self.git("status", "--porcelain", "--untracked-files=all"), "")
                hosted = Mock(return_value=(True, "green"))
                with self.assertRaisesRegex(SystemExit, "assume-unchanged or skip-worktree"):
                    self.gate(hosted)
                hosted.assert_not_called()
                with self.assertRaisesRegex(SystemExit, "assume-unchanged or skip-worktree"):
                    self.gate(None, "--local")
                self.assertFalse((self.repo / "make-ran").exists())
                self.assertEqual(self.passed(), [])
                self.assertEqual((self.repo / "file").read_text(), "hidden edit")
                self.assertEqual(self.git("ls-files", "-v", "file"), tag + " file")
                self.git("update-index", "--no-" + flag, "file")
                self.git("checkout", "--", "file")

    def test_hidden_index_changes_during_local_gate_refuse_receipt(self):
        for flag, tag in (("assume-unchanged", "h"), ("skip-worktree", "S")):
            with self.subTest(flag=flag):
                self.commit("check-predeploy build:\n\t@true\nbrowser-smoke:\n"
                            "\t@git update-index --" + flag + " file\n"
                            "\t@printf hidden > file\n", "Makefile")
                with self.assertRaisesRegex(SystemExit, "assume-unchanged or skip-worktree"):
                    self.gate(None, "--local")
                self.assertEqual(self.passed(), [])
                self.assertEqual((self.repo / "file").read_text(), "first")
                self.assertEqual(self.git("ls-files", "-v", "file"), "H file")

    def test_sparse_checkout_refuses_incomplete_gate_without_expanding_it(self):
        (self.repo / "included").mkdir()
        (self.repo / "omitted").mkdir()
        self.commit("included", "included/source")
        self.commit("omitted", "omitted/source")
        self.git("sparse-checkout", "init", "--cone")
        self.git("sparse-checkout", "set", "included")
        self.assertEqual(self.git("status", "--porcelain", "--untracked-files=all"), "")
        hosted = Mock(return_value=(True, "green"))
        with self.assertRaisesRegex(SystemExit, "complete unflagged checkout"):
            self.gate(hosted)
        hosted.assert_not_called()
        self.assertEqual(self.passed(), [])
        self.assertEqual(self.git("sparse-checkout", "list"), "included")
        self.assertEqual(self.git("ls-files", "-v", "omitted/source"), "S omitted/source")
        self.assertFalse((self.repo / "omitted/source").exists())

    def test_untracked_files_created_during_local_gate_refuse_receipt(self):
        self.commit("check-predeploy build:\n\t@true\nbrowser-smoke:\n\t@touch new-source.go\n", "Makefile")
        with self.assertRaisesRegex(SystemExit, "untracked files"):
            self.gate(None, "--local")
        self.assertEqual(self.passed(), [])

    def test_fixture_git_index_is_not_redirected_by_outer_environment(self):
        outside = self.home / "outside-index"
        self.env["GIT_INDEX_FILE"] = str(outside)
        self.assertEqual(self.gate(lambda _: (True, ""))[0], 0)
        self.assertFalse(outside.exists())

    def test_unreadable_github_is_not_a_pass(self):
        with patch.object(batch_gate.subprocess, "run", side_effect=OSError("GitHub is down")):
            self.assertEqual(batch_gate.hosted_run("a" * 40), (False, "GitHub could not be read: GitHub is down"))

    def test_malformed_github_run_path_reports_failure_and_records_nothing(self):
        commit = self.git("rev-parse", "HEAD")
        payload = {"total_count": 1, "workflow_runs": [{
            "id": 123, "event": "push", "head_sha": commit, "workflow_id": 384212344,
            "head_branch": "claude/batch-test-fixture", "path": None,
        }]}
        real_run = subprocess.run
        gh_calls = []

        def run(command, *args, **kwargs):
            if command[0] != "gh":
                return real_run(command, *args, **kwargs)
            gh_calls.append(command)
            return subprocess.CompletedProcess(command, 0, stdout=json.dumps(payload).encode())

        with patch.object(batch_gate.subprocess, "run", side_effect=run):
            code, errors = self.gate(batch_gate.hosted_run)
        self.assertEqual(code, 1)
        self.assertIn("GitHub could not be read", errors)
        self.assertEqual(len(gh_calls), 1)
        self.assertEqual(self.passed(), [])

    def test_local_gate_records_an_exact_commit_that_passed_every_target_without_asking_ci(self):
        good = self.commit("check-predeploy build browser-smoke:\n\t@true\n", "Makefile")
        self.assertEqual(self.gate(None, "--local")[0], 0)
        self.commit("check-predeploy build:\n\t@true\nbrowser-smoke:\n\t@false\n", "Makefile")
        self.assertNotEqual(self.gate(None, "--local")[0], 0)
        self.commit("check-predeploy browser-smoke:\n\t@true\nbuild:\n\t@git -c user.name=t -c user.email=t@example.invalid commit -q --allow-empty -m moved\n", "Makefile")
        with self.assertRaises(SystemExit):
            self.gate(None, "--local")
        self.assertEqual(self.passed(), [good])

    def test_local_gate_refuses_inherited_make_ignore_errors(self):
        self.commit("check-predeploy build:\n\t@true\nbrowser-smoke:\n\t@false\n", "Makefile")
        for name in ("MAKEFLAGS", "GNUMAKEFLAGS"):
            for flags in ("i", "-i", "ki", "-ki", "-k -i", "--ignore-errors",
                          "--ign", "--ignore-e", "i -- VAR=ignored",
                          "--jobserver-auth=3,4 -i"):
                with self.subTest(name=name, flags=flags):
                    self.env[name] = flags
                    # Confirm the actual inherited Make mode would make a
                    # failing recipe look successful, not just parse a string.
                    self.assertEqual(subprocess.run(
                        ["make", "browser-smoke"], env=self.env,
                        stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL).returncode, 0)
                    with patch.object(batch_gate.subprocess, "run", wraps=subprocess.run) as run:
                        code, errors = self.gate(None, "--local")
                    self.assertNotEqual(code, 0)
                    self.assertIn("ignore-errors mode in " + name, errors)
                    self.assertFalse(any(call.args[0][0] == "make" for call in run.call_args_list))
                    self.assertEqual(self.passed(), [])
                    self.assertFalse((self.home / ".local/state/firecontroller/batch-gate.json").exists())
            self.env.pop(name, None)

    def test_local_gate_refuses_inherited_dry_run_and_touch(self):
        self.commit(".PHONY: check-predeploy build browser-smoke\n"
                    "check-predeploy build:\n\t@true\nbrowser-smoke:\n\t@false\n", "Makefile")
        for name in ("MAKEFLAGS", "GNUMAKEFLAGS"):
            for mode, flags_group in (
                ("dry-run", ("n", "-n", "kn", "-kn", "-k -n", "--dry-run",
                             "--dry", "--just-print", "--just-p", "--recon", "n -- VAR=ignored",
                             "--jobserver-auth=3,4 -n")),
                ("touch", ("t", "-t", "kt", "-kt", "-k -t", "--touch",
                           "--tou", "t -- VAR=ignored", "--jobserver-auth=3,4 -t")),
            ):
                for flags in flags_group:
                    with self.subTest(name=name, flags=flags):
                        self.env[name] = flags
                        # A real GNU Make invocation against this disposable
                        # failing recipe falsely succeeds under these modes.
                        self.assertEqual(subprocess.run(
                            ["make", "browser-smoke"], env=self.env,
                            stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL).returncode, 0)
                        with patch.object(batch_gate.subprocess, "run", wraps=subprocess.run) as run:
                            code, errors = self.gate(None, "--local")
                        self.assertNotEqual(code, 0)
                        self.assertIn(mode + " mode in " + name, errors)
                        self.assertFalse(any(call.args[0][0] == "make" for call in run.call_args_list))
                        self.assertEqual(self.passed(), [])
                        self.assertFalse((self.home / ".local/state/firecontroller/batch-gate.json").exists())
                self.env.pop(name, None)

    def test_make_flag_detection_preserves_arguments_and_jobserver(self):
        for flags in ("k -j2", "--jobserver-auth=3,4", "--jobserver-auth=fifo:/tmp/i",
                      "-I/tmp/i", "-I -i", "--include-dir=/tmp/i",
                      "--include-dir -i", "k -- X=i", r"k X=ignore\ -i",
                      "--eval=x=i", "X=i", "--jobserver-auth=fifo:/tmp/n-t",
                      "-I/tmp/n-t", "-I -n", "--include-dir=/tmp/t",
                      "--include-dir -t", "k -- X=-n", r"k X=touch\ -t",
                      "--eval=x=-t", "X=n", "X=t"):
            with self.subTest(flags=flags):
                self.assertFalse(batch_gate.make_disallowed_mode(flags))

        good = self.commit("check-predeploy build browser-smoke:\n\t@true\n", "Makefile")
        self.env["MAKEFLAGS"] = "k -j2 -- X=i"
        self.env["GNUMAKEFLAGS"] = "--no-print-directory"
        self.assertEqual(self.gate(None, "--local")[0], 0)
        self.assertEqual(self.passed(), [good])

    def test_local_receipt_requires_default_package_scope(self):
        self.commit('check-predeploy build browser-smoke:\n\t@test -z "$$GO_TEST_PACKAGES"\n', "Makefile")
        self.env["GO_TEST_PACKAGES"] = "./internal/core"
        self.assertEqual(self.gate(None, "--local")[0], 0)

    def test_local_receipt_uses_committed_race_scope_and_deadline(self):
        self.env.update(RACE_BASE="HEAD", PREDEPLOY_SLOW_SECONDS="0", GO_TEST_TIMEOUT="12h",
                        GO_TEST_RUN="TestOne", GO_TEST_SHARDS="5", GO_TEST_SHARD="1")
        recipe = ('check-predeploy build browser-smoke:\n'
                  '\t@test -z "$$RACE_BASE$$PREDEPLOY_SLOW_SECONDS$$GO_TEST_TIMEOUT"\n'
                  '\t@test -z "$$GO_TEST_RUN$$GO_TEST_SHARDS$$GO_TEST_SHARD"\n')
        head = self.commit(recipe, "Makefile")
        self.assertEqual(self.gate(None, "--local")[0], 0)
        self.assertEqual(self.passed(), [head])

    def test_local_receipt_ignores_go_test_filters(self):
        self.commit('check-predeploy build browser-smoke:\n\t@test -z "$$GOFLAGS" && test "$$GOENV" = off\n', "Makefile")
        defaults = self.repo.parent / "goenv"
        defaults.write_text("GOFLAGS=-skip=Test\n")
        self.env["GOENV"] = str(defaults)
        for flags in ("-short", ""):
            with self.subTest(flags=flags):
                self.env["GOFLAGS"] = flags
                self.assertEqual(self.gate(None, "--local")[0], 0)

    def test_local_gate_runs_the_checked_out_recipes(self):
        self.commit(".PHONY: check-predeploy build browser-smoke\n"
                    "check-predeploy build browser-smoke:\n\t@false\n", "Makefile")
        # An inherited extra makefile can make all recipe errors invisible.
        extra = self.repo.parent / "local.mk"
        extra.write_text(".IGNORE:\n")
        self.env["MAKEFILES"] = str(extra)
        self.assertNotEqual(self.gate(None, "--local")[0], 0)
        self.assertEqual(self.passed(), [])

    def test_local_gate_rejects_ignored_default_makefiles(self):
        self.commit("check-predeploy build browser-smoke:\n\t@false\n", "Makefile")
        self.commit("GNUmakefile\nshadow-ran\n", ".gitignore")
        (self.repo / ".git/info/exclude").write_text("makefile\n")
        for name in ("GNUmakefile", "makefile"):
            with self.subTest(name=name):
                alternate = self.repo / name
                if alternate.exists():
                    self.skipTest("alternate name aliases Makefile on this filesystem")
                alternate.write_text("check-predeploy build browser-smoke:\n\t@touch shadow-ran\n")
                try:
                    self.assertEqual(self.git("status", "--porcelain", "--untracked-files=all"), "")
                    self.assertEqual(self.git("check-ignore", name), name)
                    code, errors = self.gate(None, "--local")
                    self.assertNotEqual(code, 0, "ignored alternate Makefile qualified failing source")
                    self.assertIn(name, errors)
                    self.assertFalse((self.repo / "shadow-ran").exists())
                    self.assertEqual(self.passed(), [])
                finally:
                    alternate.unlink()
                    (self.repo / "shadow-ran").unlink(missing_ok=True)

    def test_local_gate_refuses_alternate_created_during_qualification(self):
        self.commit("GNUmakefile\n", ".gitignore")
        for target in ("check-predeploy", "browser-smoke"):
            with self.subTest(target=target):
                other = " ".join(name for name in batch_gate.LOCAL_TARGETS if name != target)
                self.commit(
                    other + ":\n\t@true\n"
                    + target + ":\n\t@printf 'check-predeploy build browser-smoke:\\n\\t@true\\n' > GNUmakefile\n",
                    "Makefile")
                try:
                    code, errors = self.gate(None, "--local")
                    self.assertNotEqual(code, 0)
                    self.assertIn("GNUmakefile", errors)
                    self.assertEqual(self.passed(), [])
                finally:
                    (self.repo / "GNUmakefile").unlink(missing_ok=True)

    def test_local_gate_requires_committed_makefile_not_ignored_substitute(self):
        self.commit("Makefile\n", ".gitignore")
        (self.repo / "Makefile").write_text("check-predeploy build browser-smoke:\n\t@true\n")
        self.assertEqual(self.git("status", "--porcelain", "--untracked-files=all"), "")
        code, errors = self.gate(None, "--local")
        self.assertNotEqual(code, 0)
        self.assertIn("committed regular Makefile", errors)
        self.assertEqual(self.passed(), [])

    def test_local_gate_ignores_an_inherited_noop_make_executable(self):
        self.commit(".PHONY: check-predeploy build browser-smoke failing\n"
                    "check-predeploy build:\n\t@true\n"
                    "browser-smoke:\n\t$(MAKE) failing\n"
                    "failing:\n\t@false\n", "Makefile")
        self.env["MAKE"] = "true"
        self.assertNotEqual(self.gate(None, "--local")[0], 0)
        self.assertEqual(self.passed(), [])

    def test_independent_worktrees_cannot_lose_simultaneous_receipts(self):
        # All children share HOME but use independent checkout directories.
        # Hold the post-read window open so an unlocked implementation reads
        # the same predecessor list before any child replaces it.
        commits = ["%040x" % n for n in range(1, 5)]
        barrier = self.repo.parent / "barrier"
        barrier.mkdir()
        self.home.mkdir()
        script = r"""
from pathlib import Path
import sys
import time

sys.path.insert(0, sys.argv[1])
import batch_gate

barrier, commit, count = Path(sys.argv[2]), sys.argv[3], int(sys.argv[4])
original = batch_gate.passed
def gated_read():
    result = original()
    (barrier / ("read-" + commit)).touch()
    deadline = time.monotonic() + 0.4
    while len(list(barrier.glob("read-*"))) < count and time.monotonic() < deadline:
        time.sleep(0.005)
    return result
batch_gate.passed = gated_read
(barrier / ("ready-" + commit)).touch()
deadline = time.monotonic() + 10
while not (barrier / "start").exists():
    if time.monotonic() >= deadline:
        raise SystemExit("start barrier was never released")
    time.sleep(0.005)
batch_gate.record(commit)
"""
        children = []
        # The receipt lock is correctness, not the optional heavy-work lock.
        env = {**self.env, "CI": "true", "FIRECONTROLLER_MACHINE_LOCK": "off"}
        try:
            for commit in commits:
                worktree = self.repo.parent / ("worktree-" + commit)
                worktree.mkdir()
                children.append(subprocess.Popen(
                    [sys.executable, "-c", script, str(Path(batch_gate.__file__).resolve().parent),
                     str(barrier), commit, str(len(commits))],
                    cwd=worktree, env=env, stdout=subprocess.PIPE, stderr=subprocess.PIPE, text=True,
                ))
            deadline = time.monotonic() + 5
            while len(list(barrier.glob("ready-*"))) < len(commits):
                if time.monotonic() >= deadline:
                    self.fail("receipt writers did not reach the start barrier")
                time.sleep(0.005)
            (barrier / "start").touch()
            for child in children:
                output, errors = child.communicate(timeout=10)
                self.assertEqual(child.returncode, 0, output + errors)
            self.assertCountEqual(self.passed(), commits)
        finally:
            for child in children:
                if child.poll() is None:
                    child.kill()
                    child.communicate()

    def test_windows_receipt_lock_uses_same_byte_and_releases_on_failure(self):
        # Native Windows is not the host of this Python suite; exercise the
        # stdlib byte-lock protocol without pretending to run its kernel API.
        lock = self.repo.parent / "windows-receipt.lock"
        fake = Mock(LK_LOCK=1, LK_UNLCK=0)
        with patch.dict(sys.modules, {"msvcrt": fake}), patch.object(batch_gate.os, "name", "nt"):
            with self.assertRaisesRegex(RuntimeError, "fixture"):
                with batch_gate.receipt_lock(lock):
                    self.assertEqual(fake.locking.call_count, 1)
                    raise RuntimeError("fixture")
        self.assertEqual(fake.locking.call_count, 2)
        acquired, released = [entry.args for entry in fake.locking.call_args_list]
        self.assertEqual(acquired[1:], (fake.LK_LOCK, 1))
        self.assertEqual(released, (acquired[0], fake.LK_UNLCK, 1))

    def test_unreadable_record_counts_as_no_gate_and_history_is_bounded(self):
        with patch.object(Path, "home", return_value=self.home):
            for n in range(batch_gate.KEEP + 5):
                batch_gate.record("%040x" % n)
            self.assertEqual(len(batch_gate.passed()), batch_gate.KEEP)
            batch_gate.receipt().write_text("{")
            self.assertEqual(batch_gate.passed(), [])


if __name__ == "__main__":
    unittest.main()
