"""Synthetic private-kit directory metadata and restore regression."""
import os
import stat
import tarfile
import unittest
from unittest.mock import patch

import server_kit
import test_server_kit


class ServerKitDirectories(unittest.TestCase):
    def setUp(self):
        f = self.fixture = test_server_kit.ServerKit()
        f.setUp()
        self.addCleanup(f.doCleanups)

    def test_private_directory_modes_and_owners_survive_extraction(self):
        f = self.fixture
        health = f.root / "operator-health"
        offsite = f.root / "operator-offsite-v1"
        connection = offsite / "s3"
        credential = connection / "rclone.conf"
        host_config = f.top / "host-settings"
        drop_in = f.units / "firecontroller-batch.service.d"
        directories = (health, offsite, connection, host_config, drop_in, f.login,
                       f.root / "operator-hosted-v1")
        for directory in directories:
            directory.mkdir(parents=True, exist_ok=True)
            directory.chmod(0o700)
        credential.write_text("synthetic credential")
        credential.chmod(0o600)
        # Empty health/host-setting directories also need their metadata.
        kit = f.collect()
        restored = f.top / "restore-private"
        restored.mkdir(mode=0o700)
        with tarfile.open(kit) as archive:
            members = []
            for source in directories:
                member = archive.getmember("files" + str(source))
                info = source.stat()
                self.assertTrue(member.isdir())
                self.assertEqual((member.mode, member.uid, member.gid),
                                 (0o700, info.st_uid, info.st_gid))
                members.append(member)
            members.append(archive.getmember("files" + str(credential)))
            self.assertFalse(any("/releases/" in n or n.endswith("/releases")
                                 for n in archive.getnames()))
            # Only known synthetic regular files/directories enter this private
            # extraction, never arbitrary archive names or link targets.
            archive.extractall(restored, members=members, numeric_owner=True,
                               filter="fully_trusted")
        for source in directories:
            target = restored / ("files" + str(source))
            info = target.stat()
            original = source.stat()
            self.assertEqual(stat.S_IMODE(info.st_mode), 0o700)
            self.assertEqual((info.st_uid, info.st_gid), (original.st_uid, original.st_gid))
        restored_credential = restored / ("files" + str(credential))
        self.assertEqual(restored_credential.read_text(), "synthetic credential")
        replacement = restored_credential.with_suffix(".new")
        replacement.write_text("synthetic updated credential")
        replacement.chmod(0o600)
        os.replace(replacement, restored_credential)
        self.assertEqual(restored_credential.read_text(), "synthetic updated credential")
        self.assertEqual(stat.S_IMODE(restored_credential.stat().st_mode), 0o600)
        # The existing manifest's file inventory remains backward-compatible.
        manifest = server_kit.read_kit(kit)
        self.assertIn(str(credential), manifest["saved"])
        self.assertTrue(set(map(str, directories)).issubset(manifest["directories"]))

    def test_directory_metadata_counts_against_archive_limit(self):
        f = self.fixture
        # The base kit (including its manifest scaffold and regular members)
        # must fit. The new directories alone require at least 96 tar header
        # blocks, while their manifest paths and existing files still fit.
        with patch.object(server_kit, "MAX_TOTAL", 32 << 10):
            base = server_kit.read_kit(f.collect())
            self.assertIn(str(f.top / "instance"), base["saved"])
            for i in range(96):
                (f.root / "operator-hosted-v1" / ("empty-%02d" % i)).mkdir()
            with self.assertRaisesRegex(SystemExit, "the private folders hold more than"):
                f.collect()

    def test_linked_selected_root_does_not_descend_into_target(self):
        f = self.fixture
        outside = f.top / "outside"
        outside.mkdir()
        (outside / "not-in-kit").write_text("unrelated")
        linked = f.units / "firecontroller-linked.service.d"
        linked.symlink_to(outside, target_is_directory=True)
        with tarfile.open(f.collect()) as archive:
            member = archive.getmember("files" + str(linked))
            self.assertTrue(member.issym())
            self.assertEqual(member.linkname, os.readlink(linked))
            self.assertFalse(any(n.endswith("/not-in-kit") for n in archive.getnames()))


if __name__ == "__main__":
    unittest.main()
