from pathlib import Path
import unittest

from artifact_retention import Refuse
from supervised_failure import checked_scoped_report_supervisor_witness, unit_for


class ScopedReportSupervisorWitness(unittest.TestCase):
    def setUp(self):
        self.work = Path("/synthetic/private/operation")
        self.unit = unit_for(self.work)
        self.manager = ":1.42"
        self.invocation = "a" * 32
        self.digest = "b" * 64
        self.group = "/system.slice/" + self.unit
        self.identity = [32, 109]
        self.receipt = (f"Running as unit: {self.unit}; invocation ID: {self.invocation}\n"
                        "Finished with result: success\n"
                        "Main processes terminated with: code=exited/status=0\n").encode()

    def checked(self, *, receipt=None, cgroup=None, empty_identity=None, populated=0):
        return checked_scoped_report_supervisor_witness(
            self.work, self.invocation, self.digest, self.manager, self.group if cgroup is None else cgroup,
            self.identity, self.identity.copy() if empty_identity is None else empty_identity, populated,
            self.receipt if receipt is None else receipt)

    def test_exact_original_wait_and_same_empty_cgroup(self):
        result = self.checked()
        self.assertEqual(result, dict(version=1, unit=self.unit, invocation=self.invocation,
                                     launch_sha256=self.digest, manager=self.manager,
                                     cgroup=self.group, cgroup_identity=[32, 109],
                                     outcome="normal_exit_and_empty_original_cgroup"))
        self.identity[1] += 1
        self.assertEqual(result["cgroup_identity"], [32, 109])

    def test_refuses_missing_moved_or_unsettled_original_observation(self):
        unresolved, unproven = "original supervised report witness unresolved", "normal supervised exit unproven"
        launcher = "original supervised report launcher identity unproven"
        for change, reason in (
                (dict(cgroup=""), unresolved), (dict(empty_identity=[32, 110]), unresolved),
                (dict(empty_identity=[]), unresolved), (dict(populated=1), unresolved),
                (dict(populated=False), unresolved), (dict(populated=None), unresolved),
                (dict(receipt=b""), unproven),
                (dict(receipt=self.receipt.replace(self.invocation.encode(), b"c" * 32)), launcher),
                (dict(receipt=self.receipt.replace(self.unit.encode(), b"unrelated.service")), launcher),
                (dict(receipt=self.receipt.replace(b"code=exited", b"code=killed")), unproven),
                (dict(receipt=self.receipt.replace(b"result: success", b"result: timeout")), unproven)):
            with self.subTest(change=change), self.assertRaisesRegex(Refuse, reason):
                self.checked(**change)

    def test_final_read_of_same_pinned_descriptor_after_waiting_client_exits(self):
        from types import SimpleNamespace
        from unittest.mock import Mock, patch
        import supervised_failure as supervisor

        for final, expect in ((0, True), (1, False), (OSError("unavailable"), False)):
            with (self.subTest(final=final),
                  patch.object(supervisor, "select", SimpleNamespace(
                      poll=Mock(), POLLPRI=1, POLLERR=2, POLLHUP=4)),
                  patch.object(supervisor.time, "monotonic", return_value=0),
                  patch.object(supervisor, "pinned_populated", side_effect=(1, final)) as sample,
                  patch.object(supervisor.os, "fstat", return_value=SimpleNamespace(
                      st_dev=32, st_ino=109)) as stat):
                result = supervisor.wait_scoped_cgroup_empty(
                    Mock(poll=Mock(return_value=0)), 10, 11, self.identity, self.invocation, 1)
                self.assertEqual([call.args for call in sample.call_args_list], [(11,), (11,)])
                if expect:
                    self.assertEqual(result, (self.invocation, self.identity, [32, 109], 0))
                    stat.assert_called_once_with(10)
                else:
                    self.assertIsNone(result)
                    stat.assert_not_called()

    def test_exited_waiting_client_does_not_extend_observation_deadline(self):
        from types import SimpleNamespace
        from unittest.mock import Mock, patch
        import supervised_failure as supervisor

        with (patch.object(supervisor, "select", SimpleNamespace(
                  poll=Mock(), POLLPRI=1, POLLERR=2, POLLHUP=4)),
              patch.object(supervisor.time, "monotonic", side_effect=(0, 1)),
              patch.object(supervisor, "pinned_populated", return_value=1) as sample):
            result = supervisor.wait_scoped_cgroup_empty(
                Mock(poll=Mock(return_value=0)), 10, 11, self.identity, self.invocation, 1)
            self.assertIsNone(result)
            sample.assert_called_once_with(11)

    def test_invalid_invocation_refuses_before_querying_unit(self):
        from unittest.mock import Mock, patch
        import supervised_failure as supervisor

        for bad in ({}, {"invocation": None}, {"invocation": "0" * 32},
                    {"invocation": "not-an-invocation"}):
            with self.subTest(bad=bad), patch.object(supervisor, "properties") as properties:
                with self.assertRaisesRegex(Refuse, "invalid supervisor invocation"):
                    supervisor.qualify_failure(self.work, None, Mock(), {"unit": self.unit, **bad}, 45)
                properties.assert_not_called()

    def test_fast_normal_exit_completes_without_recoverable_witness(self):
        from contextlib import nullcontext
        from tempfile import TemporaryDirectory
        from unittest.mock import Mock, patch
        import supervised_failure as supervisor

        with TemporaryDirectory() as directory:
            work = Path(directory)
            command = ["fixture-launch"]
            process = Mock()
            process.poll.return_value = 0
            process.wait.return_value = 0

            def launch(*args, **kwargs):
                kwargs["stderr"].write(self.receipt.replace(self.unit.encode(), unit_for(work).encode()))
                return process

            with patch.object(supervisor, "scoped_report_command", return_value=command), \
                 patch.object(supervisor, "properties", return_value={"LoadState": "not-found"}), \
                 patch.object(supervisor, "observe_manager", return_value=nullcontext((self.manager, lambda: self.manager))), \
                 patch.object(supervisor.subprocess, "Popen", side_effect=launch):
                self.assertEqual(supervisor.run_scoped_report(work, work / "lease", None, command), (0, None))

    def test_ordinary_launcher_keeps_service_streams_out_of_the_receipt(self):
        from types import SimpleNamespace
        from unittest.mock import patch
        import rehearsal_operation
        import supervised_failure as supervisor

        with patch.object(rehearsal_operation, "validate_supervised_paths"), patch.object(
            supervisor.os, "geteuid", return_value=10001, create=True,
        ):
            command = supervisor.scoped_report_command(
                "/fixture/work", "/fixture/lease", SimpleNamespace(st_dev=32, st_ino=42),
            )
        launcher = command[:command.index("/write-scope")]
        self.assertNotIn("--pipe", launcher)
        self.assertIn("--wait", launcher)
        self.assertIn("--collect", launcher)
        for channel in ("Input", "Output", "Error"):
            expected = f"--property=Standard{channel}="
            self.assertEqual([arg for arg in launcher if arg.startswith(expected)], [expected + "null"])
        self.assertIn("--property=BindReadOnlyPaths=/fixture/lease:/artifact.lease", launcher)
        self.assertEqual(command[-10:], [
            "--data-dir", "/data", "--report", "/output/rehearsal.json",
            "--lease-file", "/artifact.lease", "--lease-device", "32", "--lease-inode", "42",
        ])

    def test_name_only_original_receipt_finishes_even_with_positive_cgroup_sample(self):
        receipt = self.receipt.replace(f"; invocation ID: {self.invocation}".encode(), b"")
        self.exercise_scoped_client(final_lookup_fails=False, interrupt=False, receipt=receipt, name_only=True)

    def test_wrong_unit_and_wrong_invocation_refuse_even_with_positive_cgroup_sample(self):
        for receipt in (
            self.receipt.replace(self.unit.encode(), b"unrelated.service"),
            self.receipt.replace(self.invocation.encode(), b"b" * 32),
        ):
            with self.subTest(receipt=receipt):
                self.exercise_scoped_client(
                    final_lookup_fails=False, interrupt=False, receipt=receipt, refuse=True,
                )

    def test_valid_live_result_with_stable_manager_returns_original_witness(self):
        self.exercise_scoped_client(final_lookup_fails=False, interrupt=False)

    def test_valid_live_result_survives_final_manager_lookup_failure(self):
        self.exercise_scoped_client(final_lookup_fails=True, interrupt=False)

    def test_valid_live_result_with_changed_final_manager_has_no_witness(self):
        self.exercise_scoped_client(final_lookup_fails=False, interrupt=False, final_manager=":1.43")

    def test_interrupt_stops_only_owned_client_and_reraises(self):
        self.exercise_scoped_client(final_lookup_fails=False, interrupt=True)

    def exercise_scoped_client(self, *, final_lookup_fails, interrupt, receipt=None, name_only=False, refuse=False, final_manager=None):
        from contextlib import nullcontext
        from tempfile import TemporaryDirectory
        from unittest.mock import Mock, patch
        import supervised_failure as supervisor

        with TemporaryDirectory() as directory:
            work = Path(directory)
            command = ["fixture-launch"]
            unit = supervisor.unit_for(work)
            process = Mock()
            process.poll.return_value = None
            process.wait.return_value = 0
            owner_lookup = Mock(side_effect=[
                self.manager,
                OSError("manager unavailable") if final_lookup_fails else (final_manager or self.manager),
            ])
            live = dict(LoadState="loaded", ActiveState="active", ControlGroup="/system.slice/" + unit,
                        InvocationID=self.invocation)

            def launch(*args, **kwargs):
                body = self.receipt if receipt is None else receipt
                kwargs["stderr"].write(body.replace(self.unit.encode(), unit.encode()))
                return process

            with patch.object(supervisor, "scoped_report_command", return_value=command), \
                 patch.object(supervisor, "properties", side_effect=[{"LoadState": "not-found"}, live, live]), \
                 patch.object(supervisor, "observe_manager", return_value=nullcontext((self.manager, owner_lookup))), \
                 patch.object(supervisor, "pin_scoped_report_cgroup", return_value=nullcontext((1, 2, [32, 109]))), \
                 patch.object(supervisor, "pinned_populated", return_value=1), \
                 patch.object(supervisor, "wait_scoped_cgroup_empty") as observe, \
                 patch.object(supervisor.subprocess, "Popen", side_effect=launch):
                if not interrupt:
                    observe.return_value = (self.invocation, [32, 109], [32, 109], 0)
                    if refuse:
                        with self.assertRaisesRegex(Refuse, "launcher identity unproven"):
                            supervisor.run_scoped_report(work, work / "lease", None, command)
                        return
                    result, witness = supervisor.run_scoped_report(work, work / "lease", None, command)
                    self.assertEqual(result, 0)
                    if final_lookup_fails or name_only or (final_manager is not None and final_manager != self.manager):
                        self.assertIsNone(witness)
                    else:
                        self.assertEqual(witness["unit"], unit)
                        self.assertEqual(witness["invocation"], self.invocation)
                        self.assertEqual(witness["manager"], self.manager)
                    self.assertEqual(owner_lookup.call_count, 1 if name_only else 2)
                    process.terminate.assert_not_called()
                else:
                    observe.side_effect = KeyboardInterrupt
                    with self.assertRaises(KeyboardInterrupt):
                        supervisor.run_scoped_report(work, work / "lease", None, command)
                    process.terminate.assert_called_once_with()
                    process.wait.assert_called_once_with(timeout=5)
                    process.kill.assert_not_called()


class ScopedSupervisorClientBoundaries(unittest.TestCase):
    def test_deadline_is_checked_before_and_after_wait(self):
        from unittest.mock import Mock, patch
        import supervised_failure as supervisor

        for times, should_wait, accepted in (
            ((11,), False, False),
            ((9, 10), True, False),
            ((9, 11), True, False),
            ((9, 9.5), True, True),
        ):
            with self.subTest(times=times):
                client = Mock()
                client.wait.return_value = 0
                with patch.object(supervisor.time, "monotonic", side_effect=times):
                    if accepted:
                        self.assertEqual(supervisor._reap_scoped_report_client(client, 10), 0)
                    else:
                        with self.assertRaisesRegex(Refuse, "deadline; service unresolved"):
                            supervisor._reap_scoped_report_client(client, 10)
                if should_wait:
                    client.wait.assert_called_once_with(timeout=1)
                else:
                    client.wait.assert_not_called()

    def test_signal_during_launch_stops_only_the_returned_client(self):
        from unittest.mock import Mock, patch
        import supervised_failure as supervisor

        client = Mock()
        client.poll.return_value = None
        restored = []

        def interrupt(signum, frame):
            self.assertIs(restored[-1], interrupt)
            raise KeyboardInterrupt

        def change_handler(signum, handler):
            self.assertEqual(signum, supervisor.signal.SIGINT)
            restored.append(handler)

        def launch(*unused_args, **unused_kwargs):
            # Queue the interruption before the caller can take the handle.
            restored[-1](supervisor.signal.SIGINT, None)
            return client

        with (patch.object(supervisor.signal, "getsignal", return_value=interrupt),
              patch.object(supervisor.signal, "signal", side_effect=change_handler),
              patch.object(supervisor.subprocess, "Popen", side_effect=launch)):
            with self.assertRaises(KeyboardInterrupt):
                with supervisor._owned_supervisor_client([], None):
                    self.fail("deferred interruption reached the client body")
        client.terminate.assert_called_once_with()
        client.wait.assert_called_once_with(timeout=5)
        client.kill.assert_not_called()
        self.assertIs(restored[-1], interrupt)
