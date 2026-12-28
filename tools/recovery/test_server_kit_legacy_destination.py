"""Synthetic legacy destination diagnostic without credential traversal."""
import io
import json
import tarfile
import unittest
from contextlib import redirect_stdout
from unittest.mock import patch

import server_kit
import test_server_kit


class ServerKitLegacyDestination(unittest.TestCase):
    def setUp(self):
        self.fixture = test_server_kit.ServerKit()
        self.fixture.setUp()
        self.addCleanup(self.fixture.doCleanups)

    def test_saved_legacy_destination_is_a_check_not_an_omission(self):
        f = self.fixture
        host = f.top / "host-settings"
        host.mkdir(mode=0o700)
        f.offsite_root.mkdir(mode=0o700)
        credential = f.offsite_root / "rclone.conf"
        credential.write_text("synthetic private dependency")
        credential.chmod(0o600)
        legacy = f.root / "operator-offsite-v1" / "legacy-destination.json"
        skipped = f.root / "operator-offsite-v1" / "oversized-destination.json"
        outside = f.top / "outside-destination.json"
        missing = f.top / "missing-destination.json"

        body = json.dumps({"version": 1, "rclone_config": str(credential)})
        legacy.write_text(body)
        outside.write_text(body)
        with skipped.open("wb") as out:
            out.truncate(server_kit.MAX_FILE + 1)
        (host / "batch.json").write_text(json.dumps(
            {"version": 1, "configs": list(map(str, (legacy, skipped, outside, missing)))}))
        kit_path = f.collect()
        kit = server_kit.read_kit(kit_path)
        expected_check = (str(legacy) + ": destination path already saved outside documented host settings; "
                          "credential dependency not checked; verify it by hand")
        self.assertIn(expected_check, kit.get("checks", []))
        self.assertIn(str(legacy), kit["saved"])
        self.assertFalse(any(line.startswith(str(legacy) + ":") for line in kit["skipped"]))
        for omitted in (skipped, outside, missing):
            self.assertNotIn(str(omitted), kit["saved"])
            self.assertIn(str(omitted) + ": destination configuration outside documented host settings; "
                          "put it back by hand", kit["skipped"])
            self.assertFalse(any(line.startswith(str(omitted) + ":") for line in kit["checks"]))
        with tarfile.open(kit_path) as archive:
            self.assertEqual(archive.extractfile("files" + str(legacy)).read(), body.encode())
            for excluded in (credential, skipped, outside, missing):
                self.assertNotIn("files" + str(excluded), archive.getnames())

        # The workstation's printed diagnostic must also distinguish a check
        # from an omission; no SSH call or real key is involved here.
        settings = f.top / "deploy.json"
        settings.write_text(json.dumps({**f.settings, "host": "root@server"}))
        output = io.StringIO()
        with patch.object(server_kit, "save", return_value=kit), redirect_stdout(output):
            self.assertEqual(server_kit.main(["--settings", str(settings),
                                              "--output-dir", str(f.top / "kits")]), 0)
        self.assertIn("  check: " + expected_check, output.getvalue())
        self.assertNotIn("  not saved: " + str(legacy), output.getvalue())
        self.assertIn("  not saved: " + str(outside), output.getvalue())


if __name__ == "__main__":
    unittest.main()
