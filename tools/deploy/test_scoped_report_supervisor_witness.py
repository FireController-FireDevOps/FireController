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
        self.terminal = dict(manager=self.manager, unit=self.unit, invocation=self.invocation,
                             state="inactive", job_pending=False, result="success",
                             wait_code="exited", wait_status=0, main_pid=0, control_pid=0,
                             cgroup=self.group, cgroup_identity=self.identity.copy(), populated=0)

    def checked(self, terminal):
        return checked_scoped_report_supervisor_witness(
            self.work, self.invocation, self.digest, self.manager, self.identity, terminal)

    def test_original_inactive_success_and_same_empty_cgroup(self):
        result = self.checked(self.terminal)
        self.assertEqual(result, dict(version=1, unit=self.unit, invocation=self.invocation,
                                     launch_sha256=self.digest, manager=self.manager,
                                     cgroup=self.group, cgroup_identity=[32, 109],
                                     outcome="normal_exit_and_empty_original_cgroup"))
        self.identity[1] += 1
        self.assertEqual(result["cgroup_identity"], [32, 109])

    def test_refuses_missing_or_unsettled_original_observation(self):
        for change in (dict(manager=":1.43"), dict(invocation="c" * 32),
                       dict(unit="unrelated.service"), dict(state="active"),
                       dict(job_pending=True), dict(result="timeout"),
                       dict(wait_code="killed"), dict(wait_status=1),
                       dict(main_pid=17), dict(control_pid=18),
                       dict(cgroup=""), dict(cgroup_identity=[32, 110]),
                       dict(populated=1), dict(populated=False), dict(populated=None)):
            with self.subTest(change=change), self.assertRaises(Refuse):
                self.checked(dict(self.terminal, **change))
        incomplete = self.terminal.copy()
        del incomplete["cgroup"]
        with self.assertRaises(Refuse):
            self.checked(incomplete)
