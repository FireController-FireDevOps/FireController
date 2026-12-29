"""Synthetic unsupported-file and systemd-list-reset recovery proofs."""
import io
import json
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

    def test_comment_flood_does_not_spend_omission_budget(self):
        f = self.fixture
        unit = "etc/systemd/system/firecontroller-a.service"
        f.put(unit, "[Service]\n" + "#\n" * 400000 + "Unknown=yes\nUser=nobody\n")
        with patch.object(backup_key, "cluster_inventory", return_value=[]):
            body, _ = backup_key.setup_files(f.host, [], "fixture")
        with zipfile.ZipFile(io.BytesIO(body)) as archive:
            self.assertEqual(archive.read("files/" + unit), b"[Service]\nUser=nobody\n")
            lines = archive.read("OMITTED.txt").decode().splitlines()
            self.assertEqual([line for line in lines if unit + " line " in line],
                             ["files/" + unit + " line 400002"])

    def test_shared_omission_limit_keeps_previous_setup_and_updates_key(self):
        f = self.fixture
        f.run_tool()
        previous = f.setup_files()
        f.key("second-key")
        for suffix in ("", ".d/10-b.conf"):
            f.put("etc/systemd/system/firecontroller-a.service" + suffix, "[Service]\n" + "x\n" * 8300)
        self.assertIn("setup omissions", f.run_tool(code=1))
        self.assertIn("second-key", f.stored()[backup_key.KEY])
        self.assertEqual(previous, f.setup_files())
        self.assertEqual(json.loads(f.result.read_text())["problem"], "set-up files")

    def test_omission_bytes_include_line_breaks_and_cross_sources(self):
        with patch.object(backup_key, "MAX_OMISSION_BYTES", 12):
            omissions = backup_key.SetupOmissions()
            backup_key.project_fields(None, {}, "a", omissions)
            backup_key.project_unit("x", "b", omissions)
            omissions.append("")
            with self.assertRaisesRegex(backup_key.Failed, "setup omissions"):
                omissions.append("c")

    def test_optional_drop_ins_still_require_main_units(self):
        root = self.fixture.host
        unit = "etc/systemd/system/firecontroller-a.service"
        directory = root / (unit + ".d")
        (directory / "10-b.conf").unlink()
        with patch.object(backup_key, "cluster_inventory", return_value=[]):
            for absent in (False, True):
                if absent:
                    directory.rmdir()
                body, failures = backup_key.setup_files(root, [], "fixture")
                self.assertEqual(failures, [])
                with zipfile.ZipFile(io.BytesIO(body)) as archive:
                    self.assertIn("files/" + unit, archive.namelist())
                    self.assertFalse(any(".d/" in name for name in archive.namelist()))
            (root / unit).unlink()
            with self.assertRaisesRegex(backup_key.Failed, "no set-up file matches etc/systemd"):
                backup_key.setup_files(root, [], "fixture")

    def test_selected_drop_in_read_error_still_fails(self):
        read = backup_key.read_local

        def read_unless_drop_in(path):
            if path.name == "10-b.conf":
                raise PermissionError("fixture drop-in")
            return read(path)

        with patch.object(backup_key, "cluster_inventory", return_value=[]), \
                patch.object(backup_key, "read_local", side_effect=read_unless_drop_in):
            with self.assertRaisesRegex(PermissionError, "fixture drop-in"):
                backup_key.setup_files(self.fixture.host, [], "fixture")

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

    def test_empty_comparison_file_never_prints_its_name(self):
        f = self.fixture
        f.put("var/lib/firecontroller/operator-hosted-v1/" + test_backup_key.TOKEN + ".token", "")
        said = f.run_tool(code=1)
        self.assertIn("found nothing to check for in a comparison file", said)
        self.assertNotIn(test_backup_key.TOKEN, said)

    def test_screened_items_are_listed_even_without_field_omissions(self):
        f = self.fixture
        token = test_backup_key.TOKEN
        f.catalog.write_text('{"value":"' + token + '"}')
        catalog = str(f.catalog.relative_to(f.host))
        items = [{"kind": "ConfigMap", "metadata": {"name": token}},
                 {"kind": "ConfigMap", "metadata": {"name": "settings"}, "data": {"option": token}}]
        for mixed in (False, True):
            inventory = items + ([{"kind": "Unknown"}] if mixed else [])
            with self.subTest(mixed=mixed), \
                    patch.object(backup_key, "cluster_inventory", return_value=inventory), \
                    patch.object(backup_key, "hosted_settings", return_value=[catalog]), \
                    patch.object(backup_key, "SETUP_FILES", ()), \
                    patch.object(backup_key, "LEGACY_DESTINATIONS", "none/*.json"):
                body, failures = backup_key.setup_files(f.host, [], "fixture")
                self.assertEqual(len(failures), 3)
                with zipfile.ZipFile(io.BytesIO(body)) as archive:
                    self.assertEqual(archive.namelist(), ["OMITTED.txt"])
                    omitted = archive.read("OMITTED.txt").decode()
                    self.assertNotIn(token, omitted)
                    self.assertIn("Kubernetes resource #1 (ConfigMap) (screened out)", omitted)
                    self.assertIn("Kubernetes resource #2 (ConfigMap) (screened out)", omitted)
                    self.assertIn("files/" + catalog + " (screened out)", omitted)
                    self.assertEqual("Kubernetes resource #3" in omitted, mixed)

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
