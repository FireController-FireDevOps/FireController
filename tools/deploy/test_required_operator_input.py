import unittest
from unittest.mock import patch

import artifact_operation
import artifact_retention
import rehearsal_storage_contract


class RequiredOperatorInputTest(unittest.TestCase):
    def test_retention_apply_refuses_before_acquiring_lease(self):
        argv = ["retention", "--root", "/unused", "--manifest", "/unused",
                "--lock-file", "/unused", "--current-revision", "current",
                "--verified-rollback-revision", "previous", "--apply"]
        with (patch("sys.argv", argv), patch("sys.stdout", None),
              patch.object(artifact_retention, "open_lease") as lease):
            with self.assertRaisesRegex(artifact_retention.Refuse, "writable stdout"):
                artifact_retention.main()
        lease.assert_not_called()

    def test_operation_modes_refuse_before_dispatch(self):
        for mode in ([], ["--producer-only"], ["--consumer"]):
            argv = ["operation", "--root", "/unused", "--lock-file", "/unused",
                    *mode]
            with (self.subTest(mode=mode), patch("sys.argv", argv),
                  patch("sys.stdout", None), patch.object(artifact_operation, "execute") as execute):
                with self.assertRaisesRegex(artifact_retention.Refuse, "writable stdout"):
                    artifact_operation.main()
                execute.assert_not_called()

    def test_installer_policy_requires_object(self):
        import rehearsal_operation

        for raw in (b"null", b"[]", b"true", b"23", b'"scalar"'):
            with (self.subTest(raw=raw),
                  patch.object(rehearsal_operation, "verified_file", return_value=(None, None, raw))):
                with self.assertRaisesRegex(rehearsal_storage_contract.Refuse, "cannot load"):
                    rehearsal_storage_contract.read_installer_policy("/unused")
        with patch.object(rehearsal_operation, "verified_file",
                          return_value=(None, None, b'{"abi":"fixture"}')):
            self.assertEqual(rehearsal_storage_contract.read_installer_policy("/unused"),
                             {"abi": "fixture"})
