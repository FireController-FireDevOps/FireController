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
