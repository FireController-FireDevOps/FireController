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

    def test_deployment_snapshots_and_rehearsal_are_not_setup(self):
        f = self.fixture
        protected = []
        for name in ("predeploy", "predeploy-work"):
            root = f.root / name
            nested = root / "nested"
            nested.mkdir(parents=True)
            snapshot = nested / "copy.sqlite"
            snapshot.write_bytes(b"synthetic records")
            alias = f.top / (name + "-alias")
            alias.symlink_to(root, target_is_directory=True)
            protected.extend((root, nested, snapshot, alias / "nested"))
        self.set_mounts(protected)
        kit = f.collect()
        with tarfile.open(kit) as archive:
            self.assertFalse(any(n.endswith("copy.sqlite") for n in archive.getnames()))
        manifest = server_kit.read_kit(kit)
        for path in protected:
            self.assertIn(str(path) + ": mounted, records excluded; recover from backups",
                          manifest["skipped"])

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
    def test_mounted_offsite_folders_only_save_selected_private_dependencies(self):
        import json
        f = self.fixture
        config = f.top / "host-settings"
        config.mkdir()
        f.offsite_root.mkdir(mode=0o700)
        folder = f.offsite_root / "rclone-configs"
        folder.mkdir(mode=0o700)
        selected = folder / "selected.conf"
        extra = folder / "extra.conf"
        for path in (selected, extra):
            path.write_text("fixture")
            path.chmod(0o600)
        (config / "offsite.json").write_text(json.dumps({"version": 1, "rclone_config": str(selected)}))
        alias = f.top / "mounted-alias"
        alias.symlink_to(folder, target_is_directory=True)
        self.set_mounts((f.offsite_root, folder, alias, f.login))
        for mode in (0o600, 0o644):
            selected.chmod(mode)
            with self.subTest(mode=mode):
                path = f.collect()
                manifest = server_kit.read_kit(path)
                with tarfile.open(path) as archive:
                    names = archive.getnames()
                self.assertNotIn("files" + str(extra), names)
                self.assertIn("files" + str(f.login / "auth.json"), names)
                self.assertEqual(names.count("files" + str(selected)), int(mode == 0o600))
                if mode == 0o644:
                    self.assertTrue(any(line.startswith(str(selected) + ": credential dependency")
                                        for line in manifest["skipped"]))


if __name__ == "__main__":
    unittest.main()
