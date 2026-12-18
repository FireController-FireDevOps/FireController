"""Inert coverage for original supervised disposition custody metadata."""
from contextlib import ExitStack
import os
from pathlib import Path
import tempfile
import unittest

from artifact_retention import Refuse
from supervised_equivalent import lease_bindings, prepared_intent


class SupervisedContinuationTest(unittest.TestCase):
    def test_only_forward_intent_with_exact_original_lease_order_and_identity(self):
        with tempfile.TemporaryDirectory() as directory, ExitStack() as files:
            root = Path(directory)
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
