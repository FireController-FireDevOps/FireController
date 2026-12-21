"""Local unit checks only; no sudo, chroot or actual mount."""
from pathlib import Path
from tempfile import TemporaryDirectory
from types import SimpleNamespace
import unittest
from unittest.mock import patch
import errno
import os
import subprocess
import sys

import qualify_scoped_launches as fixture


class ScopeMatrixTests(unittest.TestCase):
    def test_volume_pressure_control_is_not_satisfied_by_quota_alone(self):
        for mode in ("wal", "temp"):
            with self.subTest(mode=mode):
                witness = dict(state="sqlite_full", mode=mode, main_bytes=4096,
                               blocked_parent_write=True, blocked_outside_write=True,
                               wal_peak=4096 if mode == "wal" else 0,
                               kernel_errno=errno.ENOSPC)
                fixture.verify_volume_pressure_witness(witness, mode, 8192)
                with self.assertRaises(AssertionError):
                    fixture.verify_volume_pressure_witness(
                        dict(witness, kernel_errno=errno.EDQUOT), mode, 8192)

    def test_rendezvous_failure_survives_supervisor_refusal(self):
        import qualify_supervised_report_witness as witness_fixture

        for observed in (False, True):
            with self.subTest(observed=observed), TemporaryDirectory() as scratch:
                root = Path(scratch)
                outside = root/'outside'
                outside.mkdir()
                wrapper, runner = root/'wrapper', root/'runner'
                wrapper.touch()
                runner.touch()
                fixture_refusal = witness_fixture.bounded.Refuse("supervisor declined witness")
                caught = []

                def simulated_execute(**_kwargs):
                    ended = SimpleNamespace(poll=lambda: 1)
                    try:
                        witness_fixture.supervisor.wait_scoped_cgroup_empty(
                            ended, None, None, None, None, float("inf"))
                    except RuntimeError as exc:
                        caught.append(exc)
                    raise fixture_refusal

                with (
                    patch.object(witness_fixture.sqlite3, "connect"),
                    patch.object(witness_fixture.bounded, "execute", side_effect=simulated_execute),
                    self.assertRaisesRegex(RuntimeError, "original producer never reached fixture rendezvous") as raised,
                ):
                    witness_fixture.qualify(root, outside, wrapper, runner, observed=observed)
                self.assertEqual([str(exc) for exc in caught],
                                 ["original producer never reached fixture rendezvous"])
                self.assertIs(raised.exception.__cause__, caught[0])
                self.assertIs(raised.exception.__context__, fixture_refusal)

    def test_public_entrypoint_refuses_optimized_interpreter_before_work(self):
        result = subprocess.run(
            [sys.executable, "-B", "-O", fixture.__file__],
            capture_output=True, text=True, timeout=5,
        )
        self.assertEqual(result.returncode, 1)
        self.assertEqual(result.stdout, "")
        self.assertIn("fixture qualification requires Python assertions enabled", result.stderr)

    def test_pressure_preserves_nonempty_scaffold_and_requires_reaped_exit_45(self):
        import hashlib
        import rehearsal_storage_contract as storage
        from artifact_retention import Refuse

        with TemporaryDirectory() as scratch:
            work = Path(scratch).resolve()
            output = work / "output"
            output.mkdir(mode=0o700)
            marker = output / "full-observed"
            marker.write_bytes(b"fixture pressure proof")
            (work / "tmp").mkdir(mode=0o700)
            (work / "write-scope").write_bytes(b"original fixture launcher")
            launcher_sha = hashlib.sha256(b"original fixture launcher").hexdigest()
            evidence = {"state": "failed_foreground_reaped", "exit_code": 45}
            with self.assertRaisesRegex(Refuse, "scoped failure output remains unresolved") as raised:
                fixture.operation.publish_reaped_scoped_failure(storage, work, launcher_sha, evidence, None)
            self.assertIs(type(raised.exception), storage.ScopedFailureOutputUnresolved)
            self.assertTrue(fixture.known_foreground_pressure(raised.exception))
            other = Refuse("scoped failure output remains unresolved")
            other.__cause__ = fixture.operation.KnownForegroundFailure(evidence)
            self.assertFalse(fixture.known_foreground_pressure(other))
            for code in (0, 46, -15):
                other = storage.ScopedFailureOutputUnresolved("scoped failure output remains unresolved")
                other.__cause__ = fixture.operation.KnownForegroundFailure(dict(evidence, exit_code=code))
                self.assertFalse(fixture.known_foreground_pressure(other))
            self.assertEqual(marker.read_bytes(), b"fixture pressure proof")
            for name in ("scoped-failure-intent.json", "failure.json"):
                self.assertFalse((work / name).exists())
            self.assertFalse(fixture.known_foreground_pressure(Refuse("rehearsal left descendants")))
            self.assertFalse(fixture.known_foreground_pressure(
                fixture.operation.KnownForegroundFailure(evidence)))

    def test_traced_foreground_refuses_logical_full_without_kernel_write(self):
        from scoped_sqlite_trace import ScopedTracePin, ScopedTraceReceipt, qualify_scoped_capture

        root = Path("/fixture")
        for kind in ("wal", "temp"):
            work = root / f"fg-{kind}-full-kernel-write"
            process = SimpleNamespace(pid=31, returncode=None)
            evidence = {"state": "failed_foreground_reaped", "exit_code": 45}
            refusal = fixture.ScopedFailureOutputUnresolved("scoped failure output remains unresolved")
            refusal.__cause__ = fixture.operation.KnownForegroundFailure(evidence)
            self.assertTrue(fixture.known_foreground_pressure(refusal))

            def logical_full(pid, pidfd, private_work, _deadline, cancelled, **_kwargs):
                self.assertEqual((pid, pidfd, private_work), (31, 17, work))
                self.assertFalse(cancelled())
                return qualify_scoped_capture(
                    ScopedTracePin((pid, 2), (3, 4), 3, (5, 6)),
                    ScopedTraceReceipt(sqlite_code=fixture.sqlite3.SQLITE_FULL),
                    read_events=lambda _pin: (),
                    require_current_pin=lambda _pin: None,
                )

            def fake_reap(child, _timeout, cancelled):
                self.assertIs(child, process)
                self.assertTrue(cancelled())
                child.returncode = 45
                return child.returncode

            def fake_execute(**_kwargs):
                with self.assertRaisesRegex(RuntimeError, "disposable foreground trace refused") as observed:
                    fixture.operation.wait_foreground(process, 5, lambda: False)
                self.assertIsInstance(observed.exception.__cause__, ValueError)
                self.assertEqual(str(observed.exception.__cause__), "no qualifying scoped SQLite capacity write")
                raise refusal

            with (
                self.subTest(kind=kind),
                patch.object(fixture, "_prepare_launch_fixture", return_value=({}, None, None, None)),
                patch.object(fixture, "require_unmounted_case") as check_scope,
                patch.object(fixture, "trace_owned_foreground", side_effect=logical_full) as observe,
                patch.object(fixture.operation, "execute", side_effect=fake_execute),
                patch.object(fixture.operation, "wait_foreground", side_effect=fake_reap) as reap,
                patch.object(fixture.os, "getpgid", return_value=31),
                patch.object(fixture.os, "pidfd_open", return_value=17, create=True),
                patch.object(fixture.os, "close"),
                patch.object(Path, "read_bytes") as read_marker,
                patch.object(fixture, "reclaim_case") as reclaim,
                self.assertRaises(fixture.ScopedFailureOutputUnresolved) as caught,
            ):
                fixture.launch(root, None, None, None, supervised=False, kind=kind,
                               pressure=True, trace_observer=True)
            self.assertIs(caught.exception, refusal)
            self.assertEqual(process.returncode, 45)
            check_scope.assert_called_once_with(root, work)
            observe.assert_called_once()
            reap.assert_called_once()
            read_marker.assert_not_called()
            reclaim.assert_not_called()

    def test_fresh_trace_is_rejected_without_creating_fixture_files(self):
        with TemporaryDirectory() as scratch:
            outside = Path(scratch)
            with self.assertRaisesRegex(ValueError, "before reclamation"):
                fixture.launch(None, outside, None, None, supervised=False,
                               kind="wal", pressure=True, fresh=True, trace_observer=object())
            self.assertEqual(list(outside.iterdir()), [])

    def test_supervised_pressure_refuses_unresolved_custody_despite_marker(self):
        with TemporaryDirectory() as scratch:
            work = Path(scratch).resolve()
            lease = work / "original.lock"
            lease.touch(mode=0o600)
            output = work / "output"
            output.mkdir()
            marker = output / "full-observed"
            marker.write_bytes(b"unchanged pressure witness")
            with fixture.operation.open_lease(lease, readonly=True) as consumer:
                custody = fixture.SupervisedPressureCustody(work, lease, consumer)
                custody.launches = 1
                with patch.object(fixture.supervised_failure, "revalidate_qualified_failure") as revalidate:
                    for refusal in ("scoped failure output remains unresolved", "supervisor outcome unresolved"):
                        with self.assertRaisesRegex(RuntimeError, "custody not qualified"):
                            custody.verify(fixture.artifact_retention.Refuse(refusal))
                    revalidate.assert_not_called()
                self.assertEqual(marker.read_bytes(), b"unchanged pressure witness")

    def test_supervised_pressure_revalidates_original_lease_and_unit_before_reclaim(self):
        with TemporaryDirectory() as scratch:
            work = Path(scratch).resolve()
            lease = work / "original.lock"
            lease.touch(mode=0o600)
            message = "scoped failure output remains unresolved"
            refusal = fixture.ScopedFailureOutputUnresolved(message)
            with fixture.operation.open_lease(lease, readonly=True) as consumer:
                with patch.object(fixture.supervised_failure, "qualify_failure") as native_observer:
                    custody = fixture.SupervisedPressureCustody(work, lease, consumer)
                    custody.launches = 1
                    original = {"invocation": "a" * 32}
                    proof = {"exit_code": 45, "supervisor": original}
                    native_observer.return_value = proof
                    self.assertIs(custody.qualify_failure(work, lease, consumer, original, 45), proof)
                    native_observer.assert_called_once_with(work, lease, consumer, original, 45)
                    with patch.object(fixture.supervised_failure, "revalidate_qualified_failure") as revalidate:
                        with self.assertRaisesRegex(RuntimeError, "custody not qualified"):
                            custody.verify(fixture.artifact_retention.Refuse(message))
                        revalidate.assert_not_called()
                        with fixture.operation.open_lease(lease, readonly=True) as rival:
                            fixture.fcntl.flock(rival, fixture.fcntl.LOCK_EX | fixture.fcntl.LOCK_NB)
                            with self.assertRaises(BlockingIOError):
                                custody.verify(refusal)
                            revalidate.assert_not_called()
                        custody.verify(refusal)
                        revalidate.assert_called_once_with(work, lease, consumer, proof, 45)
                        with fixture.operation.open_lease(lease, readonly=True) as rival:
                            with self.assertRaises(BlockingIOError):
                                fixture.fcntl.flock(rival, fixture.fcntl.LOCK_EX | fixture.fcntl.LOCK_NB)
                        revalidate.side_effect = fixture.artifact_retention.Refuse("original unit changed")
                        with self.assertRaisesRegex(fixture.artifact_retention.Refuse, "original unit changed"):
                            custody.verify(refusal)

    def test_each_pressure_case_is_followed_by_a_fresh_positive(self):
        with patch.object(fixture, "launch") as launch:
            fixture.run_matrix("root", "protected", "wrapper", "runner")
        self.assertEqual(len(launch.call_args_list), 12)
        for i, (supervised, kind) in enumerate(((False, "wal"), (False, "temp"),
                                                (True, "wal"), (True, "temp"))):
            group = launch.call_args_list[i*3:i*3+3]
            self.assertEqual([(c.kwargs["pressure"], c.kwargs["fresh"]) for c in group],
                             [(False, False), (True, False), (False, True)])
            self.assertTrue(all(c.kwargs["supervised"] == supervised and c.kwargs["kind"] == kind
                                for c in group))

    def test_reclaim_refuses_residual_mount_before_any_delete(self):
        with TemporaryDirectory() as scratch:
            root = Path(scratch).resolve()
            work = root / "unit-wal-ok"
            work.mkdir()
            marker = work / "retained.txt"
            marker.write_bytes(b"fixture workspace marker")
            device = root.stat().st_dev
            valid = SimpleNamespace(target=root, device=(os.major(device), os.minor(device)),
                                    filesystem="ext4")
            nested = SimpleNamespace(target=work / "proc", device=(0, 0), filesystem="proc")
            with (patch.object(fixture, "parse_mounts", return_value=[valid, nested]),
                  patch.object(fixture.subprocess, "run") as elevate,
                  patch.object(fixture.shutil, "rmtree") as recursive):
                with self.assertRaisesRegex(RuntimeError, "residual fixture child mount"):
                    fixture.reclaim_case(root, work, supervised=True)
                elevate.assert_not_called()
                recursive.assert_not_called()
            self.assertTrue(work.is_dir())
            self.assertEqual(marker.read_bytes(), b"fixture workspace marker")

    def test_only_empty_known_systemd_scaffolding_uses_elevation(self):
        with TemporaryDirectory() as scratch:
            root = Path(scratch).resolve()
            work = root / "unit-wal-ok"
            (work / "root").mkdir(parents=True)
            (work / "leftover").write_bytes(b"ordinary workspace fixture")
            scaffold = work / "root"
            original_lstat = Path.lstat
            device = root.stat().st_dev
            expected = ["/usr/bin/sudo", "-n", "--", "/usr/bin/rmdir", "--", str(scaffold)]
            valid = SimpleNamespace(target=root, device=(os.major(device), os.minor(device)),
                                    filesystem="ext4")
            def lstat(path):
                result = original_lstat(path)
                if path == scaffold:
                    return SimpleNamespace(st_mode=result.st_mode, st_uid=0, st_dev=result.st_dev)
                return result
            def fake_elevation(command, *, check):
                self.assertEqual(command, expected)
                self.assertTrue(check)
                scaffold.rmdir()
            with (patch.object(Path, "lstat", lstat),
                  patch.object(fixture, "parse_mounts", return_value=[valid]),
                  patch.object(fixture.subprocess, "run", side_effect=fake_elevation) as elevate):
                fixture.reclaim_case(root, work, supervised=True)
                elevate.assert_called_once()
            self.assertFalse(work.exists())

    def test_symlink_cannot_request_elevation(self):
        with TemporaryDirectory() as scratch:
            root = Path(scratch).resolve()
            work = root / "unit-wal-ok"
            work.mkdir()
            (work / "root").symlink_to(root, target_is_directory=True)
            device = root.stat().st_dev
            valid = SimpleNamespace(target=root, device=(os.major(device), os.minor(device)),
                                    filesystem="ext4")
            with (patch.object(fixture, "parse_mounts", return_value=[valid]),
                  patch.object(fixture.subprocess, "run") as elevate):
                with self.assertRaisesRegex(RuntimeError, "unexpected systemd root scaffolding"):
                    fixture.reclaim_case(root, work, supervised=True)
                elevate.assert_not_called()
