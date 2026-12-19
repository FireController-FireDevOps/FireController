"""Inert regression checks for the observed-launch report recovery contract."""
from contextlib import ExitStack, nullcontext
import json
from pathlib import PurePosixPath
from types import SimpleNamespace
import unittest
from unittest.mock import Mock, patch

import supervised_failure as supervisor


class FixturePath(PurePosixPath):
    def resolve(self):
        return self

    def lstat(self):
        return SimpleNamespace(st_dev=3, st_ino=4)


class ObservedScopedReportTests(unittest.TestCase):
    def setUp(self):
        self.work = FixturePath("/fixture/work")
        self.lease = FixturePath("/fixture/lease")
        self.lease_stat = self.lease.lstat()
        self.unit = supervisor.unit_for(self.work)
        self.group = "/system.slice/" + self.unit
        self.invocation = "a" * 32
        self.owner = ":1.4"
        self.command = ["inert-observed-launch"]
        self.launch_digest = supervisor.scoped_report_command_sha256(self.command)
        self.start = {"version": 1, "unit": self.unit, "work": str(self.work),
                      "work_identity": [7, 8], "lease": str(self.lease),
                      "lease_identity": [3, 4], "command_sha256": self.launch_digest}
        self.receipt = (f"Running as unit: {self.unit}; invocation ID: {self.invocation}\n"
                        "Main processes terminated with: code=exited, status=0/SUCCESS\n"
                        "Finished with result: success\n").encode("ascii")

    def test_retained_seal_binds_observed_start_and_refuses_cross_variant(self):
        def read_start(path, limit, *, private_mask):
            self.assertEqual((path, limit, private_mask),
                             (self.work / "supervisor-start.json", 16 * 1024, 0o077))
            return json.dumps(self.start).encode(), SimpleNamespace(st_nlink=1)

        driver_os = SimpleNamespace(geteuid=lambda: 7, path=SimpleNamespace(
            lexists=lambda path: path.name == "supervisor-start.json"))
        with ExitStack() as stack:
            for name, value in {
                "Path": FixturePath, "os": driver_os,
                "ident": Mock(side_effect=lambda p: [3, 4] if p == self.lease else [7, 8]),
                "observed_command": Mock(return_value=self.command),
                "bounded_regular_file": Mock(side_effect=read_start),
            }.items():
                stack.enter_context(patch.object(supervisor, name, value))
            witness = supervisor.checked_observed_scoped_report_witness(
                self.work, self.lease, self.lease_stat, self.launch_digest, self.invocation,
                self.owner, self.group, [9, 10], [9, 10], 0, self.receipt)
            self.assertEqual(witness["version"], 2)
            self.assertEqual(witness["launch_variant"], "failure-observed-scoped")
            verify = supervisor.checked_retained_scoped_supervisor_witness
            verify(self.work, self.lease, self.lease_stat, witness)
            old = {k: v for k, v in witness.items() if k not in {"launch_variant", "start_sha256"}}
            for changed, reason in (
                    (dict(old, version=1), "ordinary scoped witness cannot qualify an observed launch"),
                    (dict(witness, launch_variant="ordinary"), "original observed scoped supervisor start digest changed"),
                    (dict(witness, start_sha256="f" * 64), "original observed scoped supervisor start digest changed"),
                    (dict(witness, version=3), "unknown original scoped supervisor witness version")):
                with self.subTest(changed=changed), self.assertRaisesRegex(supervisor.Refuse, reason):
                    verify(self.work, self.lease, self.lease_stat, changed)
            for field, changed in (("lease_identity", [3, 9]), ("work_identity", [False, 8]),
                                   ("command_sha256", "f" * 64)):
                with self.subTest(field=field), patch.dict(self.start, {field: changed}):
                    with self.assertRaisesRegex(supervisor.Refuse, "original scoped supervisor start changed"):
                        verify(self.work, self.lease, self.lease_stat, witness)

    def test_observed_scoped_flow_uses_one_fake_launcher_and_keeps_outcomes_separate(self):
        sample = (self.invocation, [9, 10], [9, 10], 0)
        success = {"version": 2, "invocation": self.invocation}
        name_only = self.receipt.replace(b"; invocation ID: " + self.invocation.encode("ascii"), b"")
        self.assertNotEqual(name_only, self.receipt)
        rows = ((0, sample, self.owner, False, "success"),
                (0, sample, self.owner, False, "name-only"),
                (0, sample, ":1.5", False, "unknown"),
                (0, None, self.owner, False, "unknown"),
                (46, None, self.owner, True, "failure"),
                (-1, sample, self.owner, False, "unknown"))
        for code, observed, final_owner, observer_error, expected in rows:
            with self.subTest(code=code, expected=expected, observed=observed):
                process = SimpleNamespace(wait=Mock(return_value=code))
                record = Mock()

                def launch(*_args, **_kwargs):
                    record.assert_called_once_with(self.work / "supervisor-start.json", self.start)
                    return process

                fake_launch = Mock(side_effect=launch)
                fake_subprocess = SimpleNamespace(Popen=fake_launch, DEVNULL=None,
                                                   SubprocessError=RuntimeError,
                                                   TimeoutExpired=TimeoutError)
                receipt = name_only if expected == "name-only" else self.receipt
                fake_receipt = SimpleNamespace(seek=Mock(), read=Mock(return_value=receipt))
                fake_temp = SimpleNamespace(TemporaryFile=lambda **_: nullcontext(fake_receipt))
                watch = (Mock(side_effect=ValueError("fixture observation unavailable"))
                         if observer_error else Mock(return_value=observed))
                seal = Mock(return_value=success)
                callback = Mock(return_value=final_owner)
                with ExitStack() as stack:
                    for name, value in {
                        "Path": FixturePath, "subprocess": fake_subprocess, "tempfile": fake_temp,
                        "ident": Mock(side_effect=lambda path: [3, 4] if path == self.lease else [7, 8]),
                        "observed_command": Mock(return_value=self.command),
                        "properties": Mock(return_value={"LoadState": "not-found"}),
                        "observe_optional_manager": lambda: nullcontext((self.owner, callback)),
                        "observe_original_scoped_group": watch, "new_json": record,
                        "checked_observed_scoped_report_witness": seal,
                        "os": SimpleNamespace(geteuid=lambda: 7, environ={}),
                    }.items():
                        stack.enter_context(patch.object(supervisor, name, value))
                    result = supervisor.run_observed_scoped_report(
                        self.work, self.lease, self.lease_stat, self.command)
                self.assertEqual(result.code, code)
                fake_launch.assert_called_once()
                self.assertIs(fake_launch.call_args.args[0], self.command)
                watch.assert_called_once()
                self.assertIs(watch.call_args.args[0], process)
                self.assertEqual(watch.call_args.args[1:4], (self.unit, self.group, self.owner))
                written = [call.args[0].name for call in record.call_args_list]
                self.assertEqual(written, ["supervisor-start.json"] +
                                 (["supervisor-observed.json"] if expected == "failure" else []))
                if expected == "success":
                    self.assertIs(result.success_witness, success)
                    self.assertIsNone(result.failure_binding)
                    seal.assert_called_once_with(
                        self.work, self.lease, self.lease_stat, self.launch_digest,
                        self.invocation, self.owner, self.group, [9, 10], [9, 10], 0, self.receipt)
                elif expected == "failure":
                    self.assertEqual(result.failure_binding["invocation"], self.invocation)
                    self.assertIsNone(result.success_witness)
                    seal.assert_not_called()
                else:
                    self.assertIsNone(result.failure_binding)
                    self.assertIsNone(result.success_witness)
                    seal.assert_not_called()
                    if expected == "name-only":
                        callback.assert_not_called()
