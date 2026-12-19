"""Inert coverage for original supervised disposition custody metadata."""
from contextlib import ExitStack, redirect_stderr
import io
import json
import sys
import os
from pathlib import Path
import tempfile
import unittest
from unittest.mock import patch

import bounded_rehearsal as bounded

from artifact_retention import Refuse
from artifact_test_fixtures import captured_report
from supervised_equivalent import lease_bindings, prepared_intent, require_unmounted_recovery_workspace


class SupervisedContinuationTest(unittest.TestCase):
    def test_refuses_mounted_workspace_and_data_without_mount_operations(self):
        with tempfile.TemporaryDirectory() as directory:
            work = Path(directory).resolve() / "operation"
            data = work / "data"
            data.mkdir(parents=True)
            require_unmounted_recovery_workspace(work)
            for mounted in (work, data):
                with (self.subTest(mounted=mounted),
                      patch.object(Path, "is_mount", autospec=True, side_effect=lambda path: path == mounted),
                      self.assertRaisesRegex(Refuse, "mounted or noncanonical")):
                    require_unmounted_recovery_workspace(work)

    def test_only_forward_intent_with_exact_original_lease_order_and_identity(self):
        with tempfile.TemporaryDirectory() as directory, ExitStack() as files:
            root = Path(directory).resolve()
            work = root / "operation"
            work.mkdir()
            held = [
                (root / name, files.enter_context((root / name).open("w+b")))
                for name in ("budget", "source", "consumer")
            ]
            bindings = lease_bindings(held)
            info = work.stat()
            proof = {
                "source_sha256": "1" * 64, "output_sha256": "1" * 64,
                "lease_identity": bindings[-1][1:],
                "supervisor": {"work_identity": [info.st_dev, info.st_ino]},
            }
            intent = {
                "version": 2, "state": "prepared", "evidence": proof,
                "database_bytes": 7, "runner_bytes": 1, "runner_identity": [9, 10],
                "original_leases": bindings,
            }
            prepared_intent(work, intent, proof, held)
            old = {k: v for k, v in intent.items() if k != "original_leases"}
            old["version"] = 1
            with self.assertRaisesRegex(Refuse, "original lease identity"):
                prepared_intent(work, old, proof, held)
            with self.assertRaisesRegex(Refuse, "original lease identity"):
                prepared_intent(work, intent, proof, [held[1], held[0], held[2]])
            substitute = root / "other-budget"
            with substitute.open("w+b") as handle:
                with self.assertRaisesRegex(Refuse, "original lease identity"):
                    prepared_intent(work, intent, proof, [(substitute, handle), *held[1:]])
            self.assertTrue(work.exists())
            self.assertTrue(all(os.fstat(handle.fileno()).st_ino for _, handle in held))


class SupervisedDispatchTest(unittest.TestCase):
    argv = ["bounded_rehearsal.py", "--root", "/root-fixture", "--operation", "owned",
            "--budget-lease", "/budget", "--source-lease", "/source", "--lease", "/consumer"]

    def test_dispatches_only_exact_recovery_arguments(self):
        receipt = {"state": "verified_supervised_equivalents_removed"}
        with (patch.object(sys, "argv", self.argv + ["--settle-supervised", "--source-owner-uid", "12"]),
              patch.object(bounded.supervised_equivalent, "recover_prepared", return_value=receipt) as recover,
              patch.object(bounded, "execute") as run, captured_report() as output):
            bounded.main()
            output.seek(0)
            printed = json.load(output)
        run.assert_not_called()
        recover.assert_called_once_with(root="/root-fixture", operation_name="owned", budget_lease="/budget",
                                        source_lease="/source", lease="/consumer", source_owner_uid=12,
                                        source_lease_uid=None)
        self.assertEqual(printed, receipt)

    def test_other_modes_launch_inputs_and_report_option_refuse_before_dispatch(self):
        for extra in (["--settle-success"], ["--settle-scoped-report"], ["--settle-scoped-failure"],
                      ["--prepare-equivalent-disposition"], ["--supervised"],
                      ["--source", "/new"], ["--runner", "/new"], ["--storage-policy-file", "/new"]):
            with (self.subTest(extra=extra), patch.object(sys, "argv", self.argv + ["--settle-supervised"] + extra),
                  patch.object(bounded.supervised_equivalent, "recover_prepared") as recover,
                  patch.object(bounded, "execute") as run, redirect_stderr(io.StringIO())):
                with self.assertRaises(SystemExit) as error:
                    bounded.main()
                self.assertEqual(error.exception.code, 2)
                recover.assert_not_called()
                run.assert_not_called()
