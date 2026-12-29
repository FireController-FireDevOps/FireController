"""Synthetic rclone sections must never inherit another remote's settings."""
import configparser
import unittest
from pathlib import Path

import backup_key
import test_backup_key


class BackupKeyRemoteSections(unittest.TestCase):
    def test_unrelated_default_remote_login_is_not_exported(self):
        f = test_backup_key.BackupKey()
        f.setUp()
        self.addCleanup(f.doCleanups)
        private = "synthetic-other-account-login"
        f.conf.write_text("[DEFAULT]\ntype = drive\ntoken = " + private +
                          "\nclient_secret = " + private + "\nroot_folder_id = unrelated-folder\n\n" +
                          f.conf.read_text())
        before = f.conf.read_bytes()
        said = f.run_tool()
        stored = f.stored()
        # Boolean assertions intentionally never print the synthetic credential.
        self.assertFalse(private in stored[backup_key.KEY], "unrelated remote login exported in crypt key")
        self.assertFalse(private in stored[backup_key.NOTE] or private in said)
        self.assertFalse("unrelated-folder" in stored[backup_key.KEY] or "unrelated-folder" in stored[backup_key.NOTE])
        self.assertIn("password = first-key", stored[backup_key.KEY])
        self.assertEqual(f.conf.read_bytes(), before)

    def test_literal_default_remote_can_be_selected_as_crypt_or_cloud(self):
        config = {"remote": "DEFAULT:bundles", "instance_id": "instance_0123456789abcdef0123456789abcdef"}
        settings = backup_key.sections(
            "[DEFAULT]\ntype = crypt\nremote = cloud:place\npassword = synthetic-crypt-key\n"
            "[cloud]\ntype = drive\ntoken = synthetic-cloud-login\nroot_folder_id = folder1\n")
        base, key, note = backup_key.documents(config, settings)
        self.assertEqual(base, "cloud:place")
        self.assertIn("[DEFAULT]", key)
        self.assertTrue("synthetic-crypt-key" in key)
        self.assertFalse("synthetic-cloud-login" in key or "synthetic-cloud-login" in note)
        self.assertEqual(backup_key.sections(key).sections(), ["DEFAULT"])
        self.assertTrue(backup_key.sections(key)["DEFAULT"]["password"] == "synthetic-crypt-key")

        config["remote"] = "locked:bundles"
        settings = backup_key.sections(
            "[DEFAULT]\ntype = drive\ntoken = synthetic-cloud-login\nroot_folder_id = folder1\n"
            "[locked]\ntype = crypt\nremote = DEFAULT:place\npassword = synthetic-crypt-key\n")
        base, key, note = backup_key.documents(config, settings)
        self.assertEqual(base, "DEFAULT:place")
        self.assertIn("[DEFAULT]", note)
        self.assertIn("root_folder_id = folder1", note)
        self.assertFalse("synthetic-cloud-login" in key or "synthetic-cloud-login" in note)

    def test_no_remote_inherits_missing_type_or_options(self):
        for options in ("remote = cloud:place\n", "type = crypt\n"):
            with self.subTest(options=options):
                settings = backup_key.sections("[DEFAULT]\ntype = crypt\nremote = cloud:place\n"
                                               "[incomplete]\npassword = synthetic-crypt-key\n" + options +
                                               "[cloud]\ntype = drive\n")
                with self.assertRaises(backup_key.Failed):
                    backup_key.documents({"remote": "incomplete:bundles", "instance_id": "instance_0123456789abcdef0123456789abcdef"}, settings)

    def test_raw_case_preserving_sections_and_literal_default_secret_screening(self):
        raw = ("[DEFAULT]\nclient_secret = synthetic-login\n"
               "[None]\nCaseSensitive = raw%\n"
               "[ordinary]\nMiXeD = 100% %(not_interpolated)s\n")
        settings = backup_key.sections(raw)
        self.assertEqual(settings.sections(), ["DEFAULT", "None", "ordinary"])
        self.assertEqual(dict(settings["None"]), {"CaseSensitive": "raw%"})
        self.assertEqual(dict(settings["ordinary"]), {"MiXeD": "100% %(not_interpolated)s"})
        self.assertTrue("synthetic-login" in backup_key.secret_file_values(Path("rclone.conf"), raw))
        for name in ("DEFAULT", "None", "ordinary"):
            serialized = backup_key.section_text(name, {"MiXeD": "value% %(literal)s"})
            roundtrip = backup_key.sections(serialized)
            self.assertEqual(roundtrip.sections(), [name])
            self.assertEqual(dict(roundtrip[name]), {"MiXeD": "value% %(literal)s"})
        with self.assertRaises(configparser.Error):
            backup_key.sections("[DEFAULT]\nname = one\n[DEFAULT]\nname = two\n")
