"""Synthetic unsupported-file and systemd-list-reset recovery proofs."""
import io
import unittest
import zipfile
from unittest.mock import patch

import backup_key
import test_backup_key


class BackupKeySetupDiagnostics(unittest.TestCase):
    def setUp(self):
        self.fixture = test_backup_key.BackupKey()
        self.fixture.setUp()
        self.addCleanup(self.fixture.doCleanups)

    def test_names_distinguish_unknown_files_without_exporting_unsafe_names(self):
        f = self.fixture
        for name in ("future-a.json", "future-b.json", "line\nbreak.json",
                     test_backup_key.TOKEN + ".json"):
            f.put("etc/firecontroller/" + name, "{}")
        with patch.object(backup_key, "cluster_inventory", return_value=[]):
            body, failures = backup_key.setup_files(f.host, [], "fixture")
        self.assertEqual(failures, [])
        with zipfile.ZipFile(io.BytesIO(body)) as archive:
            omitted = archive.read("OMITTED.txt").decode()
            for name in ("future-a.json", "future-b.json"):
                self.assertIn("unsupported local setup file: files/etc/firecontroller/" + name, omitted)
                self.assertNotIn("files/etc/firecontroller/" + name, archive.namelist())
            self.assertNotIn(test_backup_key.TOKEN, omitted)
            self.assertNotIn("line\nbreak", omitted)
            self.assertEqual(omitted.count("unsupported local setup file (name withheld)"), 2)

    def test_recognized_empty_assignments_preserve_reset_before_replacement(self):
        omitted = []
        text = ("[Service]\nExecStart=\nExecStart=/bin/new\n"
                "Unknown=\nExecStart\n[Unit]\nAfter=  \nAfter=network.target\n"
                "[Install]\nWantedBy=\nWantedBy=multi-user.target\n")
        self.assertEqual(backup_key.project_unit(text, "synthetic.conf", omitted),
                         "[Service]\nExecStart=\nExecStart=/bin/new\n"
                         "[Unit]\nAfter=  \nAfter=network.target\n"
                         "[Install]\nWantedBy=\nWantedBy=multi-user.target\n")
        self.assertEqual(omitted, ["synthetic.conf line 4", "synthetic.conf line 5"])
        literal = "secret-token"
        self.assertIsNotNone(backup_key.looks_secret("[Service]\nExecStart=\nExecStart=/bin/tool --token " + literal, {literal}))


if __name__ == "__main__":
    unittest.main()
