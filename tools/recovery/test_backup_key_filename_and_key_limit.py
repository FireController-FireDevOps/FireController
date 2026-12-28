"""Synthetic private-filename screening and bounded remote-key reads."""
import datetime
import io
import json
import os
import sys
import unittest
import zipfile
from unittest.mock import patch

import backup_key
import test_backup_key

KEY_LIMIT = 1 << 20


class BackupKeyFilenameAndKeyLimit(unittest.TestCase):
    def setUp(self):
        self.fixture = test_backup_key.BackupKey()
        self.fixture.setUp()
        self.addCleanup(self.fixture.doCleanups)

    def test_private_supported_filenames_never_enter_archive_or_diagnostics(self):
        f = self.fixture
        token = test_backup_key.TOKEN
        f.put("etc/systemd/system/firecontroller-" + token + ".service",
              "[Service]\nUnknownSetting=anything\nExecStart=/bin/true\n")
        f.put("etc/firecontroller/offsite-" + token + ".json",
              json.dumps({"version": 1, "password": token}))
        f.put("var/lib/firecontroller/operator-offsite-v1/" + token + "/offsite.json", "{}")
        f.put("etc/systemd/system/firecontroller-ordinary.service",
              "[Service]\nExecStart=/bin/true\n")
        with patch.object(backup_key, "cluster_inventory", return_value=[]):
            body, failures = backup_key.setup_files(f.host, [], "fixture")
        self.assertEqual(len(failures), 3)
        self.assertTrue(all("Local setup file #" in line for line in failures))
        self.assertNotIn(token, "\n".join(failures))
        with zipfile.ZipFile(io.BytesIO(body)) as archive:
            self.assertIn("files/etc/systemd/system/firecontroller-ordinary.service", archive.namelist())
            self.assertNotIn(token, "\n".join(archive.namelist()))
            for name in archive.namelist():
                self.assertNotIn(token.encode(), archive.read(name))
            self.assertEqual(archive.read("OMITTED.txt").decode().count("name withheld"), 3)
        said = f.run_tool(code=1)
        self.assertEqual(said.count("LEFT OUT: Local setup file #"), 3)
        self.assertNotIn(token, said)
        self.assertEqual(json.loads(f.result.read_text())["problem"], "set-up files")

    def test_oversized_remote_key_refused_before_mutation_with_batch_health(self):
        f = self.fixture
        f.run_tool()
        folder = f.cloud / "place" / backup_key.FOLDER
        active = folder / backup_key.KEY
        active.write_bytes(b"x" * (KEY_LIMIT + 1))
        before = {p.name: p.read_bytes() for p in folder.iterdir()}
        f.key("second-key")
        (f.root / "calls").unlink()
        said = f.run_tool(code=1)
        self.assertIn("recovery key exceeds", said)
        self.assertNotIn("copyto", (f.root / "calls").read_text())
        self.assertEqual({p.name: p.read_bytes() for p in folder.iterdir()}, before)
        report = json.loads(f.result.read_text())
        self.assertIn("failing_since", report)
        self.assertEqual(report["problem"], f.root.name.lower())

    def test_exact_limit_damaged_key_preserved_in_history(self):
        f = self.fixture
        f.run_tool()
        folder = f.cloud / "place" / backup_key.FOLDER
        body = b"z" * KEY_LIMIT
        (folder / backup_key.KEY).write_bytes(body)
        f.key("second-key")
        f.run_tool()
        self.assertIn(b"password = second-key", (folder / backup_key.KEY).read_bytes())
        history = list(folder.glob("backup-key-until-*.conf"))
        self.assertEqual(len(history), 1)
        self.assertEqual(history[0].read_bytes(), body)

    def test_key_reader_stops_a_child_that_ignores_remote_head(self):
        f = self.fixture
        done = f.root / "stream-completed"
        arguments = f.root / "stream-arguments"
        pid_file = f.root / "stream-pid"
        fake = f.root / "stream-rclone"
        fake.write_text("#!%s\n" % sys.executable +
                        "import json, os, pathlib, sys\n"
                        "pathlib.Path(%r).write_text(json.dumps(sys.argv[3:]))\n" % str(arguments) +
                        "pathlib.Path(%r).write_text(str(os.getpid()))\n" % str(pid_file) +
                        "for _ in range(128): os.write(1, b'x' * 65536)\n"
                        "pathlib.Path(%r).touch()\n" % str(done))
        fake.chmod(0o700)
        folder = backup_key.Folder(str(fake), f.conf, "cloud:place", f.root)
        with self.assertRaisesRegex(backup_key.Failed, "recovery key exceeds"):
            folder.read(backup_key.KEY)
        self.assertFalse(done.exists())
        with self.assertRaises(ProcessLookupError):
            os.kill(int(pid_file.read_text()), 0)
        self.assertEqual(json.loads(arguments.read_text())[-2:], ["--head", str(KEY_LIMIT + 1)])

    def test_generated_oversized_key_refused_before_remote_operations(self):
        f = self.fixture
        f.key("x" * KEY_LIMIT)
        with self.assertRaisesRegex(backup_key.Failed, "generated recovery key exceeds"):
            backup_key.keep(f.root / "offsite.json", datetime.datetime.now(datetime.timezone.utc))
        self.assertFalse((f.root / "calls").exists())


if __name__ == "__main__":
    unittest.main()
