"""Synthetic server-kit transport integrity regressions."""
import gzip
import io
import json
import os
import tarfile
import unittest
from unittest.mock import patch

import server_kit
import test_server_kit


class ServerKitIntegrity(unittest.TestCase):
    def setUp(self):
        self.fixture = test_server_kit.ServerKit()
        self.fixture.setUp()
        self.addCleanup(self.fixture.doCleanups)

    def test_changed_link_cannot_reserve_an_unsaved_hardlink_target(self):
        f = self.fixture
        link = f.root / "operator-hosted-v1/a-link"
        target = link.with_name("b-settings")
        target.write_text("settings")
        link.symlink_to(target.name)
        original = tarfile.TarFile.gettarinfo

        def changed(archive, *args, **kwargs):
            if kwargs.get("arcname") == "files" + str(link):
                link.unlink()
                os.link(target, link)
            return original(archive, *args, **kwargs)

        with patch.object(tarfile.TarFile, "gettarinfo", changed):
            with self.assertRaisesRegex(SystemExit, "metadata"):
                f.collect()

    def test_hardlinks_outside_selected_settings_are_skipped(self):
        f = self.fixture
        f.offsite_root.mkdir(mode=0o700)
        unused = f.offsite_root / "unused.conf"
        unused.write_text("synthetic")
        records = f.root / "data/firecontroller.sqlite"
        folder = f.root / "operator-hosted-v1"
        aliases = [folder / "record-link", folder / "second-link", folder / "credential-link"]
        for source, alias in zip([records, records, unused], aliases):
            os.link(source, alias)
        with tarfile.open(f.collect()) as archive:
            manifest = json.load(archive.extractfile("kit.json"))
            for alias in aliases:
                self.assertNotIn("files" + str(alias), archive.getnames())
                self.assertNotIn(str(alias), manifest["saved"])
                self.assertIn(str(alias) + ": hardlink outside selected settings", manifest["skipped"])

    def test_hardlinked_host_settings_use_saved_target_for_dependencies(self):
        f = self.fixture
        config = f.top / "host-settings"
        config.mkdir()
        f.offsite_root.mkdir(mode=0o700)
        credential = f.offsite_root / "rclone.conf"
        credential.write_bytes(b"synthetic")
        credential.chmod(0o600)
        for selector in ("offsite.json", "batch.json", "offsite-batch.json"):
            with self.subTest(selector=selector):
                for item in config.iterdir():
                    item.unlink()
                dest = config / ("offsite.json" if selector == "offsite.json" else "member.json")
                dest.write_text(json.dumps({"version": 1, "rclone_config": str(credential)}))
                selected = config / selector
                if selected != dest:
                    selected.write_text(json.dumps({"version": 1, "configs": [str(dest)]}))
                os.link(selected, config / "a.json")
                with tarfile.open(f.collect()) as archive:
                    self.assertTrue(archive.getmember("files" + str(selected)).islnk())
                    self.assertEqual(archive.extractfile("files" + str(credential)).read(), b"synthetic")

    def test_save_rejects_corrupt_or_truncated_final_gzip_trailer(self):
        f = self.fixture
        generated = io.BytesIO()
        server_kit.collect(f.settings, generated, f.units, f.top / "host-settings", f.offsite_root)
        original = generated.getvalue()
        # The manifest and tar end markers are intact. Only the later gzip
        # trailer is invalid, and the transport itself reports success.
        corrupt_crc = original[:-8] + bytes([original[-8] ^ 1]) + original[-7:]
        corrupt_size = original[:-1] + bytes([original[-1] ^ 1])
        # Valid DEFLATE framing and unchanged tar headers, but the content
        # covered by the original gzip CRC has been altered.
        payload = gzip.decompress(original)
        altered = payload.replace(b"instance_1", b"instance_X")
        self.assertNotEqual(payload, altered)
        corrupt_payload = gzip.compress(altered)[:-8] + original[-8:]
        for phase, body in (("truncated", original[:-1]), ("CRC", corrupt_crc),
                            ("size", corrupt_size), ("payload", corrupt_payload), ("intact", original)):
            with self.subTest(phase=phase):
                output = f.top / (phase + ".tar.gz")
                def transfer(*args, **kwargs):
                    kwargs["stdout"].write(body)
                with patch("subprocess.run", transfer):
                    if phase == "intact":
                        self.assertIn(str(f.top / "instance"),
                                      server_kit.save({**f.settings, "host": "fake"}, output)["saved"])
                        self.assertEqual(output.read_bytes(), original)
                        self.assertEqual(output.stat().st_mode & 0o777, 0o600)
                    else:
                        with self.assertRaises((OSError, EOFError, tarfile.TarError)):
                            server_kit.save({**f.settings, "host": "fake"}, output)
                        self.assertFalse(output.exists())
                self.assertFalse(output.with_name(output.name + ".partial").exists())

    def test_publication_uses_one_open_file_and_private_directory(self):
        import os
        f = self.fixture
        archive = f.collect().read_bytes()
        output = f.top / "saved.tar.gz"
        saved = {}
        link = os.link

        def receive(*args, stdout, **kwargs):
            saved["info"] = os.fstat(stdout.fileno())
            stdout.write(archive)

        def publish(source, dest, **kwargs):
            self.assertEqual(dest, output.name)
            self.assertTrue(os.path.samestat(os.fstat(kwargs["dst_dir_fd"]), f.top.stat()))
            self.assertTrue(os.path.samestat(os.stat(source, dir_fd=kwargs.get("src_dir_fd")), saved["info"]))
            link(source, dest, **kwargs)

        with patch("subprocess.run", receive), patch.object(os, "link", publish):
            server_kit.save({**f.settings, "host": "fake"}, output)
            self.assertTrue(os.path.samestat(output.stat(), saved["info"]))
            with self.assertRaises(FileExistsError):
                server_kit.save({**f.settings, "host": "fake"}, output)
        self.assertEqual(output.read_bytes(), archive)
        self.assertFalse(list(f.top.glob("*.partial")))

    def test_save_refuses_a_nonprivate_directory_before_transfer(self):
        f = self.fixture
        shared = f.top / "shared"
        shared.mkdir()
        shared.chmod(0o755)
        with patch("subprocess.run", side_effect=AssertionError("started transfer")):
            with self.assertRaises(OSError):
                server_kit.save({**f.settings, "host": "fake"}, shared / "kit.tar.gz")
