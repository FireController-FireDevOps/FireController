"""Offline tests for post-switch local refresh diagnostics."""
import contextlib
import io
from pathlib import Path
import tempfile
import unittest
from unittest.mock import patch

import deploy


class LocalRefreshLifecycleTests(unittest.TestCase):
    def test_failure_reports_whether_the_local_client_switch_committed(self):
        with tempfile.TemporaryDirectory() as directory:
            tmp = Path(directory)
            root = tmp / "client-root"
            root.mkdir()
            source = "b" * 40
            for name in ("old-release", source):
                (root / name).mkdir()
            current = root / "current"
            current.symlink_to("old-release")
            archive = tmp / "local-clients" / deploy.local_client_archive()
            archive.parent.mkdir()
            archive.touch()
            archive.with_name(archive.name + ".sha256").write_text("synthetic-checksum")
            settings = {"clients": {"root": str(root)}}

            report = io.StringIO()
            with (contextlib.redirect_stdout(report),
                  patch.object(deploy.os, "replace", side_effect=PermissionError("synthetic selection refusal")),
                  patch.object(deploy, "install_fctl") as install):
                deploy.refresh_local_clients(source, tmp, settings)
            self.assertEqual(current.readlink(), Path("old-release"))
            self.assertIn("local clients NOT refreshed: synthetic selection refusal", report.getvalue())
            install.assert_not_called()

            report = io.StringIO()
            with (contextlib.redirect_stdout(report),
                  patch.object(deploy, "install_fctl", side_effect=PermissionError("synthetic launcher refusal"))):
                deploy.refresh_local_clients(source, tmp, settings)
            self.assertEqual(current.readlink(), Path(source))
            self.assertIn(f"local clients at {source}; refresh incomplete: install fctl", report.getvalue())
            self.assertNotIn("NOT refreshed", report.getvalue())
