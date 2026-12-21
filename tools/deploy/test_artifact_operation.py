import fcntl
import hashlib
import io
import json
import os
from pathlib import Path
import sys
import stat
from unittest.mock import Mock, patch
import subprocess
import time
import unittest

from artifact_test_fixtures import captured_report, temporary_root

import artifact_operation as operation
import artifact_retention as retention
import artifact_schedule as schedule
import artifact_inspect as inspector
from artifact_retention import Refuse


class OperationTests(unittest.TestCase):
    def test_shared_recovery_path_is_checked_once_in_each_identity_pass(self):
        root = Path("/inert")
        entries = [
            {"path": "source-a", "recovery_path": "shared-copy"},
            {"path": "source-b", "recovery_path": "shared-copy"},
        ]
        lock = Mock(st_dev=1, st_ino=10)
        manifest = Mock(st_dev=1, st_ino=11)
        first = Mock(st_dev=1, st_ino=12)
        second = Mock(st_dev=1, st_ino=13)
        shared = Mock(st_dev=1, st_ino=14)
        with patch.object(operation, "regular", side_effect=[
            (None, first), (None, second), (None, shared),
            (None, first), (None, second), (None, first),
        ]) as regular, patch.object(operation, "artifact_identity", side_effect=lambda info: info.st_ino):
            self.assertEqual(operation.enrolled_source_identities(root, entries, lock, manifest), [12, 13])
            with self.assertRaisesRegex(Refuse, "recovery copy aliases a deletion candidate"):
                operation.enrolled_source_identities(root, entries, lock, manifest)
        self.assertEqual([call.args[1] for call in regular.call_args_list],
                         ["source-a", "source-b", "shared-copy"] * 2)

    def test_cli_standard_descriptor_refusals_precede_side_effects(self):
        cli = (
            (operation, ["--root", ".", "--lock-file", "lease", "--producer-only", "--", "synthetic"],
             "execute"),
            (retention, ["--root", ".", "--lock-file", "lease", "--manifest", "manifest",
                         "--current-revision", "current", "--verified-rollback-revision", "rollback",
                         "--apply"], "open_lease"),
            (schedule, ["--lock-file", "lease", "--config", "config"], "inspect"),
        )
        for module, args, effect in cli:
            for failed_fd, name, swapped in ((0, "stdin", os.O_WRONLY),
                                             (1, "stdout", os.O_RDONLY),
                                             (2, "stderr", os.O_RDONLY)):
                for invalid in (None, swapped, getattr(os, "O_PATH", swapped)):
                    with self.subTest(tool=module.__name__, descriptor=name, mode=invalid):
                        def flags(fd, request):
                            self.assertEqual(request, fcntl.F_GETFL)
                            if fd == failed_fd:
                                if invalid is None:
                                    raise OSError("fixture standard descriptor is closed")
                                return invalid
                            return os.O_RDONLY if fd == 0 else os.O_WRONLY

                        def capture_guard():
                            try:
                                retention.require_entrypoint_stdio()
                            except Refuse as exc:
                                guard_reason.append(str(exc))
                                raise

                        guard_reason = []
                        error = SystemExit if module is schedule else Refuse
                        with (captured_report() as report, patch.object(sys, "argv", [module.__name__, *args]),
                              patch.object(sys, "stderr", io.StringIO() if module is schedule else None) as diagnostic,
                              patch.object(fcntl, "fcntl", side_effect=flags),
                              patch.object(schedule, "require_entrypoint_stdio", side_effect=capture_guard),
                              patch.object(module, effect) as mutation,
                              patch.object(operation.subprocess, "Popen") as launch):
                            with self.assertRaises(error) as refused:
                                module.main()
                            if module is schedule:
                                self.assertEqual(refused.exception.code, 1)
                                self.assertEqual(len(guard_reason), 1)
                                self.assertIn(name, guard_reason[0])
                                report.seek(0)
                                if failed_fd == 1:
                                    self.assertEqual(report.read(), "")
                                    self.assertIn(name, diagnostic.getvalue())
                                else:
                                    self.assertEqual(json.load(report), {
                                        "state": "refused", "action": "inspect enrollment custody"})
                                    self.assertEqual(diagnostic.getvalue(), "")
                            else:
                                self.assertIn(name, str(refused.exception))
                        mutation.assert_not_called()
                        launch.assert_not_called()

    def test_inspector_refusal_does_not_write_to_unproven_report_stream(self):
        args = ["artifact_inspect", "--lock-file", "lease", "--config", "config"]
        with (captured_report() as report, patch.object(sys, "argv", args),
              patch.object(sys, "stderr", io.StringIO()) as diagnostic,
              patch.object(inspector, "inspect") as inspect):
            report_fd = report.fileno()
            self.assertNotIn(report_fd, (0, 1, 2))

            def flags(fd, _):
                if fd in (0, report_fd):
                    raise OSError("fixture descriptor unavailable")
                return os.O_WRONLY

            with patch.object(fcntl, "fcntl", side_effect=flags), self.assertRaises(SystemExit) as caught:
                inspector.main()
            self.assertEqual(caught.exception.code, 1)
            report.seek(0)
            self.assertEqual(report.read(), "")
        self.assertIn("readable stdin required", diagnostic.getvalue())
        inspect.assert_not_called()

    def test_inspector_with_valid_standard_descriptors_reaches_inspection(self):
        args = ["artifact_inspect", "--lock-file", "lease", "--config", "config"]
        result = {"headroom_alert": False}
        with (captured_report() as report, patch.object(sys, "argv", args),
              patch.object(sys, "stderr", io.StringIO()) as diagnostic,
              patch.object(fcntl, "fcntl", side_effect=lambda fd, _: os.O_RDONLY if fd == 0 else os.O_WRONLY),
              patch.object(inspector, "inspect", return_value=result) as inspect):
            inspector.main()
            report.seek(0)
            self.assertEqual(json.load(report), result)
        self.assertEqual(diagnostic.getvalue(), "")
        inspect.assert_called_once_with(Path("config"), Path("lease"))

    def test_schedule_refusal_does_not_write_to_unproven_report_stream(self):
        args = ["artifact_schedule", "--lock-file", "lease", "--config", "config"]
        with (captured_report() as report, patch.object(sys, "argv", args),
              patch.object(sys, "stderr", io.StringIO()) as diagnostic,
              patch.object(schedule, "inspect") as inspect):
            report_fd = report.fileno()
            self.assertNotIn(report_fd, (0, 1, 2))

            def flags(fd, _):
                if fd in (0, report_fd):
                    raise OSError("fixture descriptor unavailable")
                return os.O_WRONLY

            with patch.object(fcntl, "fcntl", side_effect=flags), self.assertRaises(SystemExit) as caught:
                schedule.main()
            self.assertEqual(caught.exception.code, 1)
            report.seek(0)
            self.assertEqual(report.read(), "")
        self.assertIn("readable stdin required", diagnostic.getvalue())
        inspect.assert_not_called()

    def test_schedule_with_valid_standard_descriptors_reaches_inspection(self):
        args = ["artifact_schedule", "--lock-file", "lease", "--config", "config"]
        result = {"headroom_alert": False}
        with (captured_report() as report, patch.object(sys, "argv", args),
              patch.object(sys, "stderr", io.StringIO()) as diagnostic,
              patch.object(fcntl, "fcntl", side_effect=lambda fd, _: os.O_RDONLY if fd == 0 else os.O_WRONLY),
              patch.object(schedule, "inspect", return_value=result) as inspect):
            schedule.main()
            report.seek(0)
            self.assertEqual(json.load(report), result)
        self.assertEqual(diagnostic.getvalue(), "")
        inspect.assert_called_once_with(Path("config"), Path("lease"))

    def test_cli_producer_emits_terminal_report_to_real_descriptor(self):
        args = ["artifact_operation", "--root", ".", "--lock-file", "fixture.lock",
                "--manifest", "fixture.json", "--", "synthetic"]
        result = {"state": "terminal", "publication_attestation": "a" * 64}
        with (captured_report() as report, patch.object(sys, "argv", args),
              patch.object(operation, "execute", return_value=result) as execute):
            operation.main()
            self.assertGreater(os.fstat(report.fileno()).st_size, 0)
            report.seek(0)
            self.assertEqual(json.load(report), result)
        execute.assert_called_once()

    def test_enrollment_refuses_when_handoff_stream_unavailable(self):
        args = ["artifact_operation", "--root", ".", "--lock-file", "fixture.lock",
                "--manifest", "fixture.json", "--", "synthetic"]
        with (patch.object(sys, "argv", args), patch.object(sys, "stdout", None),
              patch.object(operation, "execute") as execute, self.assertRaisesRegex(Refuse, "writable stdout")):
            operation.main()
        execute.assert_not_called()

    def test_closed_stderr_refuses_before_lease_acquisition(self):
        with (patch.object(operation.fcntl, "fcntl", side_effect=OSError("stderr unavailable")),
              patch.object(operation, "open_lease") as open_lease,
              patch.object(operation.subprocess, "Popen") as launch,
              self.assertRaisesRegex(Refuse, "writable stderr")):
            operation.execute(self.root, self.lock, ["synthetic"], producer_only=True)
        open_lease.assert_not_called()
        launch.assert_not_called()

    def test_enrollment_requires_distinct_existing_file_identities(self):
        from types import SimpleNamespace

        def info(number):
            return SimpleNamespace(st_dev=1, st_ino=number, st_ctime_ns=0)
        entries = [{"path": "one", "recovery_path": "safe-one"},
                   {"path": "two", "recovery_path": "safe-two"}]
        for inventory, reason in (
            ({"one": 3, "two": 3}, "enrolled sources alias"),
            ({"one": 3, "two": 4, "safe-two": 3}, "recovery copy aliases"),
        ):
            def observe(root, path):
                if path not in inventory:
                    raise FileNotFoundError(path)
                return Path(path), info(inventory[path])
            with patch.object(operation, "regular", observe), self.assertRaisesRegex(Refuse, reason):
                operation.enrolled_source_identities(Path("."), entries, info(1), info(2))

    def setUp(self):
        self.root = temporary_root(self)
        self.lock = self.root / "lease"
        self.lock.touch(mode=0o600)
        self.manifest = self.root / "manifest.json"
        self.manifest.write_text(json.dumps({"version": 1, "workflow_receipt": "terminal.json", "artifacts": []}))

    def execute(self, code="pass", **kwargs):
        return operation.execute(self.root, self.lock, [sys.executable, "-c", code],
                                 kwargs.pop("manifest", self.manifest), **kwargs)

    def test_terminal_receipt_binds_manifest_and_lock(self):
        result = self.execute()
        self.assertEqual(result["state"], "terminal")
        self.assertEqual(result["manifest_sha256"], hashlib.sha256(self.manifest.read_bytes()).hexdigest())
        self.assertEqual(result["lock_identity"], [self.lock.stat().st_dev, self.lock.stat().st_ino])
        with self.assertRaisesRegex(Refuse, "terminal receipt already exists"):
            self.execute()

    def test_producer_refuses_aliased_enrollment_before_dispatch(self):
        source = self.root / "one"
        source.write_bytes(b"fixture")
        os.link(source, self.root / "two")
        for recovery in ("safe-one", "safe-two"):
            (self.root / recovery).write_bytes(b"fixture")
        digest = hashlib.sha256(b"fixture").hexdigest()
        entries = [dict(path=name, recovery_path="safe-" + name, sha256=digest,
                        revision="a" * 40, kind="build", terminal=True, expires_at=1)
                   for name in ("one", "two")]
        self.manifest.write_text(json.dumps(dict(version=1, workflow_receipt="terminal.json", artifacts=entries)))
        with patch.object(operation.subprocess, "Popen") as launch:
            with self.assertRaisesRegex(Refuse, "enrolled sources alias"):
                self.execute()
            launch.assert_not_called()
        self.assertFalse((self.root / "terminal.json").exists())

    def test_terminal_syncs_receipt_then_directory_before_return(self):
        events = []
        fsync = os.fsync
        directory = self.root.stat()
        receipt = self.root / "terminal.json"
        witness = operation.receipt_witness_path(receipt)

        def track(fd):
            info = os.fstat(fd)
            event = None
            if stat.S_ISREG(info.st_mode):
                event = ("file", (info.st_dev, info.st_ino), receipt.exists())
            elif os.path.samestat(info, directory) and receipt.exists():
                try:
                    linked = witness.stat()
                except FileNotFoundError:
                    linked_identity = None
                else:
                    linked_identity = (linked.st_dev, linked.st_ino)
                event = ("directory", (info.st_dev, info.st_ino), json.loads(receipt.read_text()), linked_identity)
            fsync(fd)
            if event is not None:
                events.append(event)

        with patch.object(operation.os, "fsync", side_effect=track):
            result = self.execute()
        self.assertEqual(result["state"], "terminal")
        attestation = result.pop("publication_attestation")
        self.assertRegex(attestation, r"^[0-9a-f]{64}$")
        verified = receipt.stat()
        self.assertEqual(events[:2], [
            ("file", (verified.st_dev, verified.st_ino), False),
            ("directory", (directory.st_dev, directory.st_ino), result, None),
        ])

        witness_info = witness.stat()
        self.assertEqual(events[2:], [
            ("file", (witness_info.st_dev, witness_info.st_ino), True),
            ("directory", (directory.st_dev, directory.st_ino), result, (witness_info.st_dev, witness_info.st_ino)),
        ])

    def test_overlap_or_nul_refuses_before_producer_launch(self):
        row = dict(path="artifact", recovery_path="backup", revision="1"*40,
                   sha256="a"*64, kind="build", terminal=True, expires_at=0)
        for field, value in (("path", "terminal.json"), ("path", "artifact\0hidden"),
                             ("recovery_path", "backup\0hidden"),
                             ("recovery_path", "terminal.json.committed"),
                             ("path", "terminal.json/nested/output"),
                             ("path", "terminal.json.committed/nested/output"),
                             ("recovery_path", "terminal.json/nested/output"),
                             ("recovery_path", "terminal.json.committed/nested/output")):
            with self.subTest(field=field, value=value):
                self.manifest.write_text(json.dumps({"version": 1, "workflow_receipt":
                    "terminal.json", "artifacts": [dict(row, **{field: value})]}))
                with patch.object(operation.subprocess, "Popen") as launch, self.assertRaisesRegex(Refuse, "non-canonical relative artifact path" if "\0" in value
                                        else "receipt metadata overlaps enrollment"):
                    self.execute()
                launch.assert_not_called()
        row.update(path="other/terminal.json/output", recovery_path="other/terminal.json.committed/output")
        self.manifest.write_text(json.dumps({"version": 1, "workflow_receipt":
            "terminal.json", "artifacts": [row]}))
        self.assertEqual(self.execute()["artifact_identities"], [None])

    def test_failed_receipt_link_rollback_never_creates_apply_authority(self):
        from types import SimpleNamespace
        import artifact_retention as retention

        original = self.root / "artifact"
        recovery = self.root / "backup"
        receipt = self.root / "terminal.json"
        for path in (original, recovery):
            path.write_bytes(b"fixture")
        row = dict(path=original.name, recovery_path=recovery.name, revision="3"*40,
                   sha256=hashlib.sha256(b"fixture").hexdigest(), kind="build",
                   terminal=True, expires_at=0)
        self.manifest.write_text(json.dumps({"version": 1, "workflow_receipt":
            receipt.name, "artifacts": [row]}))
        def fail_sync(fd):
            if stat.S_ISDIR(os.fstat(fd).st_mode):
                raise OSError("fixture directory sync failure")
        with patch.object(os, "fsync", side_effect=fail_sync), \
                patch.object(os, "unlink", side_effect=OSError("fixture rollback failure")), \
                self.assertRaisesRegex(OSError, "fixture rollback failure"):
            self.execute()
        self.assertEqual(json.loads(receipt.read_bytes())["state"], "terminal")
        self.assertFalse(operation.receipt_witness_path(receipt).exists())
        opts = SimpleNamespace(root=self.root, manifest=self.manifest, apply=False,
            current_revision="1"*40, verified_rollback_revision="2"*40,
            max_verify_bytes=1024, min_free_bytes=0)
        with retention.open_lease(self.lock) as held, patch.object(retention, "active_paths", return_value=[]):
            fcntl.flock(held, fcntl.LOCK_EX | fcntl.LOCK_NB)
            self.assertEqual(retention.collect_locked(opts, held)["mode"], "dry-run")
            opts.apply = True
            with self.assertRaisesRegex(Refuse, "publication unconfirmed"):
                retention.collect_locked(opts, held)
        self.assertEqual(original.read_bytes(), b"fixture")

    def test_failure_never_issues_receipt(self):
        with self.assertRaisesRegex(Refuse, "operation failed; no terminal receipt issued"):
            self.execute("raise SystemExit(1)")
        self.assertFalse((self.root / "terminal.json").exists())

    def test_producer_cannot_run_during_consumer_lease(self):
        with self.lock.open() as lock:
            fcntl.flock(lock, fcntl.LOCK_SH | fcntl.LOCK_NB)
            with self.assertRaises(BlockingIOError):
                self.execute()

    def test_child_output_is_separate_from_wrapper_json(self):
        result = subprocess.run(
            [sys.executable, operation.__file__, "--root", str(self.root),
             "--lock-file", str(self.lock), "--consumer", "--", sys.executable, "-c",
             "import os; os.fstat(int(os.environ['FC_ARTIFACT_LEASE_FD'])); print('fixture detail')"],
            capture_output=True, text=True, timeout=5)
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertEqual(json.loads(result.stdout), {"state": "consumer_finished"})
        self.assertIn("fixture detail", result.stderr)

    def test_consumer_does_not_issue_receipt(self):
        self.assertEqual(self.execute(manifest=None, consumer=True)["state"], "consumer_finished")
        self.assertFalse((self.root / "terminal.json").exists())

    def test_manifest_mutation_refused(self):
        with self.assertRaisesRegex(Refuse, "enrollment changed during operation"):
            self.execute("from pathlib import Path; Path('manifest.json').write_text('{}')")
        self.assertFalse((self.root / "terminal.json").exists())

    def test_equivalent_manifest_bytes_are_not_interchangeable(self):
        before = self.manifest.read_bytes()
        with self.assertRaisesRegex(Refuse, "enrollment changed during operation"):
            self.execute("from pathlib import Path; p=Path('manifest.json'); p.write_bytes(p.read_bytes()+b' ')")
        self.assertNotEqual(self.manifest.read_bytes(), before)
        self.assertEqual(json.loads(self.manifest.read_bytes()), json.loads(before))
        self.assertFalse((self.root / "terminal.json").exists())

    def test_non_file_manifest_refused_before_launch(self):
        from unittest.mock import patch
        with patch.object(operation.subprocess, "Popen") as launch, self.assertRaisesRegex(Refuse, "unsafe or oversized metadata file"):
            self.execute(manifest=self.root)
        launch.assert_not_called()

    def test_non_file_manifest_at_completion_never_issues_receipt(self):
        with self.assertRaisesRegex(Refuse, "unsafe or oversized metadata file"):
            self.execute("from pathlib import Path; p=Path('manifest.json'); p.unlink(); p.mkdir()")
        self.assertFalse((self.root / "terminal.json").exists())

    def test_symlink_receipt_refused(self):
        (self.root / "terminal.json").symlink_to(self.root / "absent")
        with self.assertRaisesRegex(Refuse, "terminal receipt already exists"):
            self.execute()

    def test_missing_worker_ready_still_releases_fixture_lease(self):
        wrapper = Mock()
        wrapper.poll.return_value = 1
        release = self.root / "fixture-finish"

        def prove_release(*args):
            self.assertTrue(release.exists(), "release must precede lease verification")

        with (patch.object(subprocess, "Popen", return_value=wrapper),
              patch.object(fcntl, "flock", side_effect=prove_release) as flock,
              self.assertRaisesRegex(AssertionError, "fixture worker was not ready")):
            self.test_child_keeps_lease_when_wrapper_is_killed()
        flock.assert_called_once()
        wrapper.kill.assert_not_called()

    def test_child_keeps_lease_when_wrapper_is_killed(self):
        release = self.root / "fixture-finish"
        # The test owns the release rendezvous before the wrapper starts. The
        # worker can therefore retire even if readiness never appeared.
        child = """
import time
from pathlib import Path
Path("ready").touch()
deadline = time.monotonic() + 20
while not Path("fixture-finish").exists():
    if time.monotonic() >= deadline:
        raise TimeoutError("fixture did not receive its release")
    time.sleep(.02)
"""
        launcher = """
import runpy, subprocess, sys
from pathlib import Path
source = Path(sys.argv[1])
sys.path.insert(0, str(source.parent))
sys.argv = [str(source), *sys.argv[2:]]
real = subprocess.Popen
def track(*args, **kwargs):
    if not kwargs.get("start_new_session"):
        raise AssertionError("fixture requires a dedicated worker session")
    return real(*args, **kwargs)
subprocess.Popen = track
runpy.run_path(str(source), run_name="__main__")
"""
        command = [sys.executable, "-c", launcher, operation.__file__,
                   "--root", str(self.root), "--lock-file", str(self.lock),
                   "--manifest", str(self.manifest), "--", sys.executable, "-c", child]
        wrapper = subprocess.Popen(command, stdout=subprocess.DEVNULL,
                                   stderr=subprocess.DEVNULL, start_new_session=True)
        try:
            deadline = time.monotonic() + 3
            while not (self.root / "ready").exists() and wrapper.poll() is None and time.monotonic() < deadline:
                time.sleep(.02)
            self.assertTrue((self.root / "ready").exists(), "fixture worker was not ready")
            wrapper.kill()
            wrapper.wait(timeout=3)
            with self.lock.open() as lock:
                with self.assertRaises(BlockingIOError):
                    fcntl.flock(lock, fcntl.LOCK_EX | fcntl.LOCK_NB)
            self.assertFalse((self.root / "terminal.json").exists())
        finally:
            release.touch(exist_ok=True)
            if wrapper.poll() is None:
                wrapper.kill()
                wrapper.wait(timeout=3)
            deadline = time.monotonic() + 3
            while True:
                with self.lock.open() as lock:
                    try:
                        fcntl.flock(lock, fcntl.LOCK_EX | fcntl.LOCK_NB)
                        break
                    except BlockingIOError:
                        if time.monotonic() >= deadline:
                            self.fail("fixture worker retained the lease after release")
                time.sleep(.01)


if __name__ == "__main__":
    unittest.main()
