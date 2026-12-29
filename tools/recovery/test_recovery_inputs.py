"""Recovery input limits and consistency, using an isolated fake cloud."""
import datetime
import json
import os
import unittest
from pathlib import Path
from unittest.mock import patch

import backup_key
import server_kit
import test_backup_key
import test_server_kit


# Step 4 from the batch 45 writer (7a3a2b203) with synthetic settings.
# Keep the original whitespace and commands independent of today's writer.
PRIOR_NOTE = """How to restore FireController from these backups
Discard this historical prose.

4. Save this as /PRIVATE/offsite.json:

       {
         "version": 1,
         "source_root": "/PRIVATE/none",
         "instance_id": "instance_0123456789abcdef0123456789abcdef",
         "state_dir": "/PRIVATE/state",
         "rclone_binary": "/PRIVATE/rclone",
         "rclone_config": "/PRIVATE/rclone.conf",
         "remote": "locked:bundles",
         "keep": 1,
         "timeout": "60m",
         "max_bundle_bytes": 17179869184
       }

   Then fetch the newest backup and restore it:
       fcd backup-fetch --config /PRIVATE/offsite.json --destination /PRIVATE/fetched
       fcd restore --bundle /PRIVATE/fetched/BACKUP_ID --data-dir /PRIVATE/data --timeout 45m

"""


class RecoveryInputs(unittest.TestCase):
    def setUp(self):
        self.fixture = f = test_backup_key.BackupKey()
        f.setUp()
        self.addCleanup(f.doCleanups)
        self.config = f.root / "offsite.json"
        self.now = datetime.datetime.now(datetime.timezone.utc)

    def test_inaccessible_folder_keeps_previous_setup_but_still_copies_key(self):
        f = self.fixture
        f.run_tool()
        before = f.setup_files()
        recursive = f.put("var/lib/firecontroller/operator-coderabbit-test/nested/cache/info", "")
        scan = os.scandir

        def checked(path):
            if path == blocked:
                raise PermissionError("private directory")
            return scan(path)

        for blocked in (f.catalog.parent, recursive.parent, f.host / "etc/systemd/system/firecontroller-a.service.d"):
            with self.subTest(folder=blocked), patch("os.scandir", side_effect=checked):
                key = f.cloud / "place" / backup_key.FOLDER / backup_key.KEY
                key.unlink()
                result = backup_key.attempt([str(self.config)], (f.host, [str(f.kubectl)], "firecontroller"), 1, 0)
                self.assertEqual(result, ["set-up files"])
                self.assertIn("password = first-key", key.read_text())
                self.assertEqual(f.setup_files(), before)

    def test_recovery_copy_runs_even_after_failed_oneshot(self):
        unit = Path(__file__).with_name("95-backup-key.conf").read_text()
        self.assertNotIn("ExecStartPost=", unit)
        self.assertIn("TimeoutStopSec=46min", unit)
        self.assertRegex(unit, r"(?m)^ExecStopPost=-/usr/bin/timeout --kill-after=30s 45m .*backup_key\.py --tries 3$")

    def test_prior_single_selector_is_upgraded_without_reusing_instructions(self):
        f = self.fixture
        self.config.write_text(json.dumps(dict(json.loads(self.config.read_text()), max_bundle_bytes=32 << 20)))
        folder = f.cloud / "place" / backup_key.FOLDER
        folder.mkdir()
        note = folder / backup_key.NOTE
        note.write_text(PRIOR_NOTE)
        self.assertIn("note written", f.run_tool())
        upgraded = note.read_text()
        self.assertNotIn("Discard this historical prose", upgraded)
        self.assertIn("chmod 600 /PRIVATE/offsite.json", upgraded)
        self.assertIn('"max_bundle_bytes": 33554432', upgraded)
        self.assertIn("up to date", f.run_tool())

    def test_old_delimiter_preserves_only_verified_selectors(self):
        config = dict(json.loads(self.config.read_text()), remote="locked:other")
        settings = backup_key.sections(self.fixture.conf.read_text())
        base, key, note = backup_key.documents(config, settings)

        def merge(old):
            return backup_key.shared_note(old.encode(), note, config, settings, base, key)

        combined = merge(PRIOR_NOTE)
        self.assertIn('"remote": "locked:bundles"', combined)
        self.assertIn('"remote": "locked:other"', combined)
        self.assertNotIn("Discard this historical prose", combined)
        old_end = "   Then fetch the newest backup and restore it:\n"
        for invalid in (
            PRIOR_NOTE.replace("instance_0123456789abcdef0123456789abcdef", "instance_1123456789abcdef0123456789abcdef"),
            PRIOR_NOTE.replace("locked:bundles", "locked:bad//path"),
            PRIOR_NOTE.replace("/PRIVATE/state", "/another/path"),
            PRIOR_NOTE.replace(old_end, "   Then fetch the newest backup:\n"),
            PRIOR_NOTE + old_end,
            PRIOR_NOTE + backup_key.NOTE_FETCH_END,
            combined.replace(backup_key.NOTE_FETCH_END, old_end),
        ):
            with self.assertRaises(backup_key.Failed):
                merge(invalid)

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

    def test_sectionless_key_is_preserved_before_repair(self):
        f = self.fixture
        backup_key.keep(self.config, self.now)
        folder = f.cloud / "place" / backup_key.FOLDER
        active = folder / backup_key.KEY
        original = active.read_bytes()
        for damaged in (b"", b"  \n", b"# only a comment\n; another comment\n"):
            with self.subTest(damaged=damaged):
                active.write_bytes(damaged)
                before = set(folder.iterdir())
                backup_key.keep(self.config, self.now)
                history = set(folder.iterdir()) - before
                self.assertEqual(len(history), 1)
                saved = history.pop()
                self.assertTrue(saved.match("backup-key-until-*.conf"))
                self.assertEqual(saved.read_bytes(), damaged)
                self.assertEqual(active.read_bytes(), original)
                self.assertEqual(backup_key.keep(self.config, self.now), "up to date")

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
