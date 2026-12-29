"""Recovery input limits and consistency, using an isolated fake cloud."""
import datetime
import json
import unittest
from pathlib import Path
from unittest.mock import patch

import backup_key
import server_kit
import test_backup_key
import test_server_kit


class RecoveryInputs(unittest.TestCase):
    def setUp(self):
        self.fixture = f = test_backup_key.BackupKey()
        f.setUp()
        self.addCleanup(f.doCleanups)
        self.config = f.root / "offsite.json"
        self.now = datetime.datetime.now(datetime.timezone.utc)

    def test_bound_before_filtering_unrecognized_local_files(self):
        f = self.fixture
        for index in range(3):
            f.put(f"etc/firecontroller/extra{index}.json", json.dumps({"value": "a" * 1500}))
        with patch.object(backup_key, "MAX_SETUP_BYTES", 4096, create=True):
            with self.assertRaisesRegex(backup_key.Failed, "combined setup"):
                backup_key.setup_files(f.host, [str(f.kubectl)], "fc")

    def test_only_recovery_options_from_crypt(self):
        f = self.fixture
        f.conf.write_text(f.conf.read_text() + "client_secret = private-fixture\ntoken = private-token\n"
                          "filename_encoding = base64\npass_bad_blocks = false\n")
        backup_key.keep(self.config, self.now)
        key = f.stored()[backup_key.KEY]
        self.assertNotIn("private-", key)
        self.assertEqual(dict(backup_key.sections(key)["locked"]), {
            "type": "crypt", "remote": "cloud:place", "password": "first-key", "password2": "salt",
            "filename_encoding": "base64", "pass_bad_blocks": "false"})

    def test_invalid_selector_on_first_and_identical_note(self):
        config = dict(json.loads(self.config.read_text()), remote="locked:other//path")
        settings = backup_key.sections(self.fixture.conf.read_text())
        base, key, note = backup_key.documents(config, settings)
        for previous in (None, note.encode()):
            with self.subTest(first=previous is None), self.assertRaises(backup_key.Failed):
                backup_key.shared_note(previous, note, config, settings, base, key)

    def test_same_selector_with_different_alias_target_leaves_folder_untouched(self):
        f = self.fixture
        before = f.conf.read_text().replace("[locked]", "[locked]\ntype = alias\nremote = inner:path\n[inner]")
        f.conf.write_text(before)
        backup_key.keep(self.config, self.now)
        stored = f.stored()
        for changed in (before.replace("inner:path", "inner:moved"), before.replace("inner", "other")):
            with self.subTest(renamed="other" in changed):
                f.conf.write_text(changed)
                with self.assertRaisesRegex(backup_key.Failed, "chain"):
                    backup_key.keep(self.config, self.now)
                self.assertEqual(f.stored(), stored)


class KitSources(unittest.TestCase):
    def test_unreadable_sources_appear_in_manifest(self):
        f = test_server_kit.ServerKit()
        f.setUp()
        self.addCleanup(f.doCleanups)
        original = Path.iterdir

        def entries(directory):
            if directory in (f.root, f.units):
                raise PermissionError()
            return original(directory)

        with patch.object(Path, "iterdir", entries):
            skipped = server_kit.read_kit(f.collect())["skipped"]
        for source in (f.root, f.units):
            self.assertIn(str(source) + ": unreadable folder", skipped)
