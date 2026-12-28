"""Synthetic recovery-note and historical-key collision regressions."""
import datetime
import unittest
import uuid
from unittest import mock

import backup_key
import test_backup_key


class BackupKeyHistory(unittest.TestCase):
    def setUp(self):
        fixture = test_backup_key.BackupKey()
        fixture.setUp()
        self.addCleanup(fixture.doCleanups)
        self.fixture = fixture
        self.config = fixture.root / "offsite.json"
        self.now = datetime.datetime(2026, 12, 28, 3, 4, 5, tzinfo=datetime.timezone.utc)
        self.history = fixture.cloud / "place" / backup_key.FOLDER

    def test_shared_drive_is_identified_without_cloud_login(self):
        self.fixture.conf.write_text(
            "[cloud]\ntype = drive\nteam_drive = fixture-shared-drive\nroot_folder_id =\n"
            "token = fixture-private-token\nclient_id = fixture-private-client-id\n"
            "client_secret = fixture-private-client-secret\n\n"
            "[locked]\ntype = crypt\nremote = cloud:place\npassword = first-key\npassword2 = salt\n"
        )
        backup_key.keep(self.config, self.now)
        stored = self.fixture.stored()
        self.assertIn("team_drive = fixture-shared-drive", stored[backup_key.NOTE])
        self.assertIn("root_folder_id =", stored[backup_key.NOTE])
        for credential in ("fixture-private-token", "fixture-private-client-id", "fixture-private-client-secret"):
            self.assertNotIn(credential, stored[backup_key.NOTE] + stored[backup_key.KEY])
        self.assertNotIn("first-key", stored[backup_key.NOTE])

    def test_same_second_rotations_retain_each_key_and_legacy_history(self):
        backup_key.keep(self.config, self.now)
        legacy_name = "backup-key-until-20261228-030405.conf"
        original_legacy = b"older fixture bytes"
        (self.history / legacy_name).write_bytes(original_legacy)
        first = (self.history / backup_key.KEY).read_bytes()

        self.fixture.key("second-key")
        first_result = backup_key.keep(self.config, self.now)
        second = (self.history / backup_key.KEY).read_bytes()
        self.fixture.key("third-key")
        second_result = backup_key.keep(self.config, self.now)

        # No old name (including the legacy timestamp-only form) is overwritten.
        self.assertEqual((self.history / legacy_name).read_bytes(), original_legacy)
        retained = {p.name: p.read_bytes() for p in self.history.glob("backup-key-until-*.conf")
                    if p.name != legacy_name}
        self.assertEqual(len(retained), 2)
        self.assertEqual(set(retained.values()), {first, second})
        for name in retained:
            self.assertRegex(name, r"^backup-key-until-20261228-030405-[0-9a-f]{32}\.conf$")
        self.assertIn(b"password = third-key", (self.history / backup_key.KEY).read_bytes())
        for key in ("first-key", "second-key", "third-key"):
            self.assertNotIn(key, first_result + second_result)
        note = (self.history / backup_key.NOTE).read_text()
        self.assertIn("backup-key-until-DATE.conf", note)
        self.assertIn("backup-key-until-DATE-ID.conf", note)

    def test_history_copy_is_immutable_and_a_refusal_keeps_current_key(self):
        backup_key.keep(self.config, self.now)
        active = (self.history / backup_key.KEY).read_bytes()
        ident = uuid.UUID("12345678-1234-4234-9234-123456789abc")
        retained_name = "backup-key-until-20261228-030405-" + ident.hex + ".conf"
        existing = self.history / retained_name
        existing.write_bytes(b"already retained fixture bytes")
        self.fixture.key("second-key")
        actual_run = backup_key.Folder.run

        # Model an immutable-copy refusal on a name already present remotely.
        # It must never be retried as an ordinary overwrite of that key file.
        def refuse_history(folder, *args):
            if args[0] == "copyto" and args[2].endswith(retained_name):
                self.assertIn("--immutable", args)
                self.assertNotIn("--ignore-times", args)
                raise backup_key.RetryableFailed("rclone copyto failed (exit 1)")
            return actual_run(folder, *args)

        with mock.patch.object(backup_key.uuid, "uuid4", return_value=ident), \
                mock.patch.object(backup_key.Folder, "run", new=refuse_history):
            with self.assertRaises(backup_key.RetryableFailed):
                backup_key.keep(self.config, self.now)
        self.assertEqual((self.history / backup_key.KEY).read_bytes(), active)
        self.assertEqual(existing.read_bytes(), b"already retained fixture bytes")
