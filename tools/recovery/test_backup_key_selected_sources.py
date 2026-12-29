"""Synthetic actual selected destination credentials and optional legacy layout."""
import json
import unittest
from pathlib import Path
from unittest.mock import patch

import backup_key
import test_backup_key


class BackupKeySelectedSources(unittest.TestCase):
    def setUp(self):
        f = self.fixture = test_backup_key.BackupKey()
        f.setUp()
        self.addCleanup(f.doCleanups)
        # Match documented /etc/firecontroller and offsite/rclone-configs layout
        # under the synthetic root. No legacy config or hosted credential source.
        (f.host / "var/lib/firecontroller/operator-offsite-v1/s3/offsite.json").unlink()
        (f.catalog.parent / "github.token").unlink()
        f.catalog.unlink()
        (f.catalog.parent / "merge-gate.json").unlink()
        self.config = f.host / "etc/firecontroller/offsite-s3.json"
        self.login = f.host / "var/lib/firecontroller-offsite/rclone-configs/s3.conf"
        self.login.parent.mkdir(parents=True)
        self.login.write_bytes(f.conf.read_bytes())
        self.config.write_text(json.dumps(dict(json.loads((f.root / "offsite.json").read_text()),
                                              rclone_config=str(self.login))))
        f.batch.write_text(json.dumps({"configs": [str(self.config)]}))
        f.kubectl.write_text(f.kubectl.read_text().split("kind =")[0] +
                             "print(" + repr(json.dumps({"items": [{
                                 "kind": "Deployment", "metadata": {"name": "firecontroller"},
                                 "spec": {"template": {"spec": {"containers": [
                                     {"name": "controller", "args": ["--data-dir=/data"]}]}}}}]})) + ")\n")
        self.folder = f.cloud / "place" / backup_key.FOLDER

    def test_documented_layout_without_hosted_secrets_or_legacy_config(self):
        f = self.fixture
        f.run_tool()
        archive = f.setup_files()
        self.assertIn("files/etc/firecontroller/offsite-s3.json", archive)
        self.assertNotIn("files/var/lib/firecontroller-offsite/rclone-configs/s3.conf", archive)
        self.assertNotIn("secret-token", str(archive))
        self.assertNotIn("problem", json.loads(f.result.read_text()))

    def test_selected_secret_is_screened_even_inside_allowed_unit_value(self):
        f = self.fixture
        # An opaque, non-token-shaped credential copied into an otherwise
        # allowed value would pass projection without selected comparison.
        value = "opaquealphabeticfixture"
        self.login.write_text(self.login.read_text().replace("secret-token", value))
        f.put("etc/systemd/system/firecontroller-a.service", "[Service]\nUser=" + value + "\n")
        said = f.run_tool(code=1)
        self.assertNotIn(value, said)
        self.assertIn("LEFT OUT:", said)
        self.assertNotIn("files/etc/systemd/system/firecontroller-a.service", f.setup_files())
        self.assertNotIn(value, str(f.setup_files()))

    def test_all_selected_destinations_contribute_comparison_values(self):
        f = self.fixture
        other_login = self.login.with_name("other.conf")
        value = "otheropaquealphabeticfixture"
        other_login.write_text(self.login.read_text().replace("secret-token", value)
                               .replace("cloud:place", "cloud:other"))
        (f.cloud / "other").mkdir()
        other = self.config.with_name("offsite-other.json")
        other.write_text(json.dumps(dict(json.loads(self.config.read_text()), rclone_config=str(other_login))))
        f.batch.write_text(json.dumps({"configs": [str(self.config), str(other)]}))
        f.put("etc/systemd/system/firecontroller-a.service", "[Service]\nUser=" + value + "\n")
        said = f.run_tool(code=1)
        self.assertNotIn(value, said)
        self.assertNotIn("files/etc/systemd/system/firecontroller-a.service", f.setup_files())
        self.assertTrue((f.cloud / "other" / backup_key.FOLDER / backup_key.SETUP).is_file())

    def test_recovered_destination_does_not_hide_unwritten_setup(self):
        f = self.fixture
        def recovered(path, now, setup, *, lock_fd):
            self.assertIsNone(setup)
            return "synthetic key check completed"
        with patch.object(backup_key, "setup_files", side_effect=backup_key.SelectedDestinationUnavailable(self.config)), \
                patch.object(backup_key, "keep", side_effect=recovered):
            failed = backup_key.attempt([self.config], (f.host, [], "fixture"))
            self.assertEqual(failed, ["set-up files"])

    def test_unselected_credentials_are_not_opened_selected_missing_blocks_archive(self):
        f = self.fixture
        f.run_tool()
        before = (self.folder / backup_key.SETUP).read_bytes()
        unused = f.host / "etc/firecontroller/offsite-unused.json"
        forbidden = self.login.with_name("unselected.conf")
        unused.write_text(json.dumps(dict(json.loads(self.config.read_text()), rclone_config=str(forbidden))))
        opened = set()
        original = Path.open
        def read(path, *args, **kwargs):
            opened.add(path)
            self.assertNotEqual(path, forbidden)
            return original(path, *args, **kwargs)
        with patch.object(Path, "open", read), patch.object(backup_key, "cluster_inventory", return_value=[]):
            # Keep mocks explicit: the hosted flags from the real fake kubectl
            # prove these files are optional in the subprocess tests above.
            f.catalog.write_text("{}")
            (f.catalog.parent / "merge-gate.json").write_text("{}")
            result, omitted = backup_key.setup_files(f.host, [], "fixture", paths=[self.config])
            self.assertTrue(result)
            self.assertIn(self.login, opened)
            self.assertFalse(omitted)
        self.login.unlink()
        f.run_tool(code=1)
        self.assertEqual((self.folder / backup_key.SETUP).read_bytes(), before)


if __name__ == "__main__":
    unittest.main()
