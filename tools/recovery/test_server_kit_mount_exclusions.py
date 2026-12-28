"""Only synthetic mounted paths; no runtime records may enter the setup kit."""
import sys
import tarfile
import unittest
from unittest.mock import patch

import server_kit
import test_server_kit


class ServerKitMountExclusions(unittest.TestCase):
    def setUp(self):
        self.fixture = test_server_kit.ServerKit()
        self.fixture.setUp()
        self.addCleanup(self.fixture.doCleanups)

    def set_mounts(self, paths):
        f = self.fixture
        kubectl = f.top / "kubectl"
        kubectl.write_text(test_server_kit.FAKE_KUBECTL % (sys.executable, list(map(str, paths))))

    def test_protected_mounted_descendants_are_not_walked_or_archived(self):
        f = self.fixture
        captures = f.root / "data/hosted-review-captures"
        backup = f.root / "managed-backups/nested"
        allowed = f.top / "extra-config"
        for directory in (captures, backup, allowed):
            directory.mkdir(parents=True)
        (captures / "synthetic-runtime-record").write_text("never collect runtime contents")
        (backup / "synthetic-backup-record").write_text("never collect backup contents")
        (allowed / "setup.conf").write_text("synthetic configuration")
        # A mounted path through an intermediate symlink also reaches the
        # protected tree; no content may be read via that alias.
        alias = f.top / "alias"
        alias.symlink_to(f.root / "data", target_is_directory=True)
        aliased_capture = alias / "hosted-review-captures"
        self.set_mounts((captures, backup, aliased_capture, allowed))
        walk = server_kit.folder_files
        visited = []

        def record(path, *args):
            visited.append(str(path))
            return walk(path, *args)

        with patch.object(server_kit, "folder_files", record):
            kit = f.collect()
        with tarfile.open(kit) as archive:
            names = archive.getnames()
            self.assertIn("files" + str(allowed / "setup.conf"), names)
            self.assertFalse(any("synthetic-runtime-record" in n or "synthetic-backup-record" in n for n in names))
            for protected in (captures, backup, aliased_capture):
                self.assertNotIn("files" + str(protected), names)
                self.assertNotIn(str(protected), visited)
        self.assertIn(str(allowed), visited)
        manifest = server_kit.read_kit(kit)
        for protected in (captures, backup, aliased_capture):
            self.assertIn(str(protected) + ": mounted, records excluded; recover from backups",
                          manifest["skipped"])
        self.assertFalse(any("synthetic-runtime-record" in s or "synthetic-backup-record" in s
                             for s in manifest["saved"] + manifest["directories"] + manifest["skipped"]))

    def test_mounted_ancestor_is_skipped_with_manual_recovery_diagnostic(self):
        f = self.fixture
        sibling = f.top / "unselected-config"
        sibling.mkdir()
        (sibling / "synthetic-unselected-content").write_text("do not walk the broad mount")
        self.set_mounts((f.top, f.root))
        kit = f.collect()
        manifest = server_kit.read_kit(kit)
        for ancestor in (f.top, f.root):
            self.assertIn(str(ancestor) + ": mounted, contains data root; put other contents back by hand",
                          manifest["skipped"])
        with tarfile.open(kit) as archive:
            self.assertFalse(any("synthetic-unselected-content" in n or "firecontroller.sqlite" in n
                                 for n in archive.getnames()))
        self.assertFalse(any("synthetic-unselected-content" in s for s in manifest["skipped"]))


if __name__ == "__main__":
    unittest.main()
