"""Exercise collection with synthetic paths and no live deployment."""
import io
import os
import tarfile
import unittest
from unittest.mock import patch

import server_kit
import test_server_kit


class KitBoundaries(unittest.TestCase):
    def setUp(self):
        f = self.f = test_server_kit.ServerKit()
        f.setUp()
        self.addCleanup(f.doCleanups)

    def test_declared_and_resolved_settings_overlap_refused_before_collection(self):
        f = self.f
        alias = f.top / "settings-alias"
        alias.symlink_to(f.root, target_is_directory=True)
        for settings in (f.root, f.top, f.root / "data", f.root / "operator-hosted-v1",
                         alias, alias / "managed-backups"):
            with self.subTest(settings=settings):
                body = io.BytesIO()
                with patch.object(server_kit, "objects", side_effect=AssertionError("started collection")):
                    with self.assertRaisesRegex(SystemExit, "overlap"):
                        server_kit.collect(f.settings, body, f.units, settings, f.offsite_root)
                self.assertEqual(body.getvalue(), b"")

    def test_fifo_is_reported_without_opening_it(self):
        f = self.f
        paths = [f.root / "operator-hosted-v1/status", f.units / "firecontroller-pipe"]
        for path in paths:
            os.mkfifo(path)
        original = os.open

        def checked(path, *args, **kwargs):
            self.assertNotIn(os.path.basename(path), [p.name for p in paths])
            return original(path, *args, **kwargs)

        with patch.object(server_kit.os, "open", checked):
            kit = f.collect()
        manifest = server_kit.read_kit(kit)
        with tarfile.open(kit) as archive:
            for path in paths:
                self.assertEqual(manifest["skipped"].count(str(path) + ": unsupported file type"), 1)
                self.assertNotIn(str(path), manifest["saved"])
                self.assertNotIn("files" + str(path), archive.getnames())

    def test_individually_selected_record_and_unit_folder_are_excluded(self):
        f = self.f
        f.settings["instance_file"] = str(f.root / "data" / "firecontroller.sqlite")
        units = f.root / "managed-backups"
        unit = units / "firecontroller-example.service.d" / "test.conf"
        unit.parent.mkdir(parents=True)
        unit.write_text("synthetic contents")
        output = f.top / "private-kit.tar.gz"
        with output.open("wb") as body:
            server_kit.collect(f.settings, body, units, f.top / "host-settings", f.offsite_root)
        skipped = server_kit.read_kit(output)["skipped"]
        with tarfile.open(output) as archive:
            for path in (f.settings["instance_file"], str(unit.parent)):
                self.assertTrue(any(s.startswith(path + ":") for s in skipped), skipped)
                self.assertNotIn("files" + path, archive.getnames())
            self.assertNotIn("files" + str(unit), archive.getnames())
