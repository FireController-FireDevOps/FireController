"""Private-kit metadata budget tests using only synthetic temporary files."""
import io
import os
import tarfile
import tempfile
import unittest
from pathlib import Path
from unittest.mock import patch

import server_kit
import test_server_kit


class ServerKitBudget(unittest.TestCase):
    def setUp(self):
        self.fixture = test_server_kit.ServerKit()
        self.fixture.setUp()
        self.addCleanup(self.fixture.doCleanups)

    def assert_over_budget(self):
        f = self.fixture
        output = io.BytesIO()
        with patch.object(server_kit, "MAX_TOTAL", 40 << 10):
            with self.assertRaisesRegex(SystemExit, "nothing was saved"):
                server_kit.collect(f.settings, output, f.units, f.top / "host-settings")
        # A cut-short collection cannot be recognized as a completed kit.
        output.seek(0)
        with tarfile.open(fileobj=output, mode="r:gz") as archive:
            self.assertNotIn("kit.json", archive.getnames())

    def test_empty_files_and_long_links_cannot_bypass_metadata_budget(self):
        f = self.fixture
        for kind in ("empty", "symlink"):
            with self.subTest(kind=kind):
                with tempfile.TemporaryDirectory(prefix="operator-budget-", dir=f.root) as folder:
                    for index in range(90):
                        item = Path(folder) / ("entry-%03d" % index)
                        if kind == "empty":
                            item.touch()
                        else:
                            item.symlink_to("missing-" + "x" * 150)
                    self.assert_over_budget()

    def test_skipped_manifest_entries_cannot_bypass_budget(self):
        f = self.fixture
        with tempfile.TemporaryDirectory(prefix="operator-budget-", dir=f.root) as folder:
            for index in range(230):
                item = Path(folder) / ("entry-%03d-" % index + "x" * 180)
                with item.open("wb") as out:
                    out.truncate(server_kit.MAX_FILE + 1)
            self.assert_over_budget()

    def test_under_budget_retains_regular_hardlink_and_symlink_metadata(self):
        f = self.fixture
        with tempfile.TemporaryDirectory(prefix="operator-budget-", dir=f.root) as folder:
            folder = Path(folder)
            first = folder / "a"
            second = folder / "b"
            link = folder / "link"
            first.write_bytes(b"x" * 513)
            os.link(first, second)
            link.symlink_to("missing-" + "x" * 150)
            with patch.object(server_kit, "MAX_TOTAL", 40 << 10):
                kit = f.collect()
            manifest = server_kit.read_kit(kit)
            self.assertTrue(set(map(str, (first, second, link))).issubset(manifest["saved"]))
            with tarfile.open(kit) as archive:
                regular = archive.getmember("files" + str(first))
                hardlink = archive.getmember("files" + str(second))
                symlink = archive.getmember("files" + str(link))
                self.assertEqual(regular.size, 513)
                self.assertTrue(hardlink.islnk())
                self.assertEqual(hardlink.linkname, regular.name)
                self.assertTrue(symlink.issym())
                self.assertEqual(symlink.linkname, os.readlink(link))
                self.assertEqual(archive.extractfile(hardlink).read(), first.read_bytes())


if __name__ == "__main__":
    unittest.main()
