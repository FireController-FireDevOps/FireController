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
        for change in (dict(cgroup=""), dict(empty_identity=[32, 110]),
                       dict(empty_identity=[]), dict(populated=1), dict(populated=False),
                       dict(populated=None), dict(receipt=b""),
                       dict(receipt=self.receipt.replace(self.invocation.encode(), b"c" * 32)),
                       dict(receipt=self.receipt.replace(self.unit.encode(), b"unrelated.service")),
                       dict(receipt=self.receipt.replace(b"code=exited", b"code=killed")),
                       dict(receipt=self.receipt.replace(b"result: success", b"result: timeout"))):
            with self.subTest(change=change), self.assertRaises(Refuse):
                self.checked(**change)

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

    def test_valid_live_result_with_stable_manager_returns_original_witness(self):
        self.exercise_scoped_client(final_lookup_fails=False, interrupt=False)

    def test_valid_live_result_survives_final_manager_lookup_failure(self):
        self.exercise_scoped_client(final_lookup_fails=True, interrupt=False)

    def test_interrupt_stops_only_owned_client_and_reraises(self):
        self.exercise_scoped_client(final_lookup_fails=False, interrupt=True)

    def exercise_scoped_client(self, *, final_lookup_fails, interrupt):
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
                self.manager, OSError("manager unavailable") if final_lookup_fails else self.manager,
            ])
            live = dict(LoadState="loaded", ActiveState="active", ControlGroup="/system.slice/" + unit,
                        InvocationID=self.invocation)

            def launch(*args, **kwargs):
                kwargs["stderr"].write(self.receipt.replace(self.unit.encode(), unit.encode()))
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
                    result, witness = supervisor.run_scoped_report(work, work / "lease", None, command)
                    self.assertEqual(result, 0)
                    if final_lookup_fails:
                        self.assertIsNone(witness)
                    else:
                        self.assertEqual(witness["unit"], unit)
                        self.assertEqual(witness["invocation"], self.invocation)
                        self.assertEqual(witness["manager"], self.manager)
                    self.assertEqual(owner_lookup.call_count, 2)
                    process.terminate.assert_not_called()
                else:
                    observe.side_effect = KeyboardInterrupt
                    with self.assertRaises(KeyboardInterrupt):
                        supervisor.run_scoped_report(work, work / "lease", None, command)
                    process.terminate.assert_called_once_with()
                    process.wait.assert_called_once_with(timeout=5)
                    process.kill.assert_not_called()
