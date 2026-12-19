import io
import unittest
from unittest.mock import patch

import artifact_operation
import artifact_retention
import artifact_schedule
import rehearsal_storage_contract


class RequiredOperatorInputTest(unittest.TestCase):
    def test_manual_collector_refuses_unavailable_stdout_before_acquiring_lease(self):
        argv = ["retention", "--root", "/unused", "--manifest", "/unused",
                "--lock-file", "/unused", "--current-revision", "current",
                "--verified-rollback-revision", "previous"]
        for options in ([], ["--apply"]):
            with (self.subTest(options=options), patch("sys.argv", argv + options),
                  patch("sys.stdout", None), patch.object(artifact_retention, "open_lease") as lease,
                  self.assertRaisesRegex(artifact_retention.Refuse, "writable stdout")):
                artifact_retention.main()
            lease.assert_not_called()

    def test_inspector_reports_unavailable_stdout_to_stderr_before_inspection(self):
        argv = ["inspection", "--config", "/unused", "--lock-file", "/unused"]
        stderr = io.StringIO()
        with (patch("sys.argv", argv), patch("sys.stdout", None), patch("sys.stderr", stderr),
              patch.object(artifact_schedule, "inspect") as inspect,
              self.assertRaises(SystemExit) as stopped):
            artifact_schedule.main()
        inspect.assert_not_called()
        self.assertEqual(stopped.exception.code, 1)
        self.assertIn("writable stdout", stderr.getvalue())

    def test_inspector_argument_status_is_distinct_from_headroom_status(self):
        valid = ["inspection", "--config", "/unused", "--lock-file", "/unused"]
        for argv, status, output in ((valid[:3], 1, "Invalid enrollment inspection arguments."),
                                     (valid + ["--unrecognized"], 1, "Invalid enrollment inspection arguments."),
                                     (["inspection", "--help"], 0, "--lock-file")):
            stdout, stderr = io.StringIO(), io.StringIO()
            with (self.subTest(argv=argv), patch("sys.argv", argv),
                  patch("sys.stdout", stdout), patch("sys.stderr", stderr),
                  patch.object(artifact_schedule, "inspect") as inspect,
                  patch.object(artifact_schedule, "require_entrypoint_stdio") as check,
                  self.assertRaises(SystemExit) as stopped):
                artifact_schedule.main()
            inspect.assert_not_called()
            check.assert_not_called()
            self.assertEqual(stopped.exception.code, status)
            self.assertIn(output, stderr.getvalue() if status else stdout.getvalue())

        for alert in (False, True):
            stdout = io.StringIO()
            with (self.subTest(headroom_alert=alert), patch("sys.argv", valid),
                  patch("sys.stdout", stdout), patch.object(artifact_schedule, "require_entrypoint_stdio"),
                  patch.object(artifact_schedule, "inspect", return_value={"headroom_alert": alert}) as inspect):
                if alert:
                    with self.assertRaises(SystemExit) as stopped:
                        artifact_schedule.main()
                    self.assertEqual(stopped.exception.code, 2)
                else:
                    self.assertIsNone(artifact_schedule.main())
                inspect.assert_called_once()
                self.assertEqual(stdout.getvalue(), '{"headroom_alert": ' + str(alert).lower() + '}\n')

    def test_operation_modes_refuse_before_dispatch(self):
        for mode in ([], ["--producer-only"], ["--consumer"]):
            argv = ["operation", "--root", "/unused", "--lock-file", "/unused",
                    *mode]
            with (self.subTest(mode=mode), patch("sys.argv", argv),
                  patch("sys.stdout", None), patch.object(artifact_operation, "execute") as execute):
                with self.assertRaisesRegex(artifact_retention.Refuse, "writable stdout"):
                    artifact_operation.main()
                execute.assert_not_called()

    def test_rehearsal_entrypoints_refuse_before_policy_or_dispatch(self):
        import bounded_rehearsal
        import rehearsal_operation

        plain = ["rehearsal", "--root", "/unused", "--lease", "/unused",
                 "--source", "/unused", "--source-sha256", "checked",
                 "--runner", "/unused", "--runner-sha256", "checked",
                 "--revision", "current", "--operation", "fixture",
                 "--storage-policy-file", "/unused"]
        bounded = ["bounded", "--root", "/unused", "--lease", "/unused",
                   "--budget-lease", "/unused", "--source-lease", "/unused",
                   "--operation", "fixture"]
        recovery = ("--settle-supervised", "--settle-success", "--settle-scoped-report",
                    "--settle-scoped-failure")
        entries = [(rehearsal_operation, plain), (bounded_rehearsal, bounded + plain[5:15]
                    + ["--storage-policy-file", "/unused"])]
        entries.extend((bounded_rehearsal, bounded + [mode] +
                        (["--storage-policy-file", "/unused"] if mode == "--settle-scoped-failure" else []))
                       for mode in recovery)
        for module, argv in entries:
            with (self.subTest(argv=argv), patch("sys.argv", argv), patch("sys.stdout", None),
                  patch.object(rehearsal_storage_contract, "read_installer_policy") as read,
                  patch.object(rehearsal_operation, "execute") as simple,
                  patch.object(bounded_rehearsal, "execute") as scheduled,
                  patch.object(bounded_rehearsal, "recover_successful_disposition") as recover_success,
                  patch.object(bounded_rehearsal, "recover_scoped_report") as recover_report,
                  patch.object(bounded_rehearsal, "recover_scoped_failure") as recover_failure,
                  patch.object(bounded_rehearsal.supervised_equivalent, "recover_prepared") as recover_supervised):
                with self.assertRaisesRegex(artifact_retention.Refuse, "writable stdout"):
                    module.main()
                for dispatch in (read, simple, scheduled, recover_success, recover_report,
                                 recover_failure, recover_supervised):
                    dispatch.assert_not_called()

    def test_foreground_descriptor_bound_matches_packaged_launcher(self):
        from rehearsal_launch_contract import check_foreground_lease_fd

        for fd in (3, 17, 1048575):
            check_foreground_lease_fd(fd)
        for fd in (2, 1048576, 3.0, True, "3"):
            with self.subTest(fd=fd), self.assertRaisesRegex(ValueError, "descriptor outside"):
                check_foreground_lease_fd(fd)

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
