"""Synthetic local setup archive and generated restore note regressions."""
import json
import unittest

import backup_key
import test_backup_key


class BackupKeyLocalJSONAndNote(unittest.TestCase):
    def setUp(self):
        f = self.fixture = test_backup_key.BackupKey()
        f.setUp()
        self.addCleanup(f.doCleanups)
        self.name = "files/var/lib/firecontroller/operator-hosted-v1/catalog.json"

    def test_local_json_recursively_screened_and_public_contents_preserved(self):
        f = self.fixture
        fixture_literal = "alphabeticfixturecredential"
        f.put("var/lib/firecontroller/operator-hosted-v1/hook.secret", "syntheticknownvalue")
        safe = json.dumps({"file": json.dumps({"env": [{"name": "FEATURE", "value": "enabled"}],
                                               "args": ["--token-file", "/operator/token"]})})
        f.catalog.write_text(safe)
        f.run_tool()
        self.assertIsNone(backup_key.embedded_json_problem(safe, [], self.name))
        self.assertEqual(json.loads(f.setup_files()[self.name]), {})
        self.assertIn(self.name + " field #1", f.setup_files()["OMITTED.txt"])

        for name, body in (
            ("environment", json.dumps({"file": json.dumps({"env": [{"name": "SMTP_PASS", "value": fixture_literal}]})})),
            ("arguments", json.dumps({"file": json.dumps(["--smtp-pass", fixture_literal])})),
            ("encoded root string", json.dumps(json.dumps({"env": [
                        {"name": "SMTP_PASS", "value": fixture_literal}]}))),
            ("double encoding", json.dumps({"file": json.dumps({"nested": json.dumps({"env":
                        [{"name": "SMTP_PASS", "value": fixture_literal}]})})})),
            ("known escaped value", json.dumps({"file": '{"plain":"synthetic\\u006bnownvalue"}'})),
            ("malformed outer JSON", '{"file":'),
            ("malformed embedded JSON", json.dumps({"file": '{"env":['})),
            ("duplicate outer key", '{"safe":1,"safe":2}'),
            ("duplicate embedded key", json.dumps({"file": '{"safe":1,"safe":2}'})),
            ("too deeply nested", json.dumps({"file": "[" * 80 + "0" + "]" * 80})),
            ("oversized JSON", json.dumps({"file": ". " * (1 << 19)})),
        ):
            with self.subTest(name=name):
                f.catalog.write_text(body)
                said = f.run_tool(code=1)
                self.assertNotIn(fixture_literal, said)
                self.assertNotIn("syntheticknownvalue", said)
                self.assertNotIn(self.name, f.setup_files())
                self.assertEqual(json.loads(f.result.read_text())["problem"], "set-up files")
                self.assertIn(backup_key.KEY, f.stored())
                self.assertIn(backup_key.NOTE, f.stored())
        f.catalog.write_text(safe)
        f.run_tool()
        self.assertIsNone(backup_key.embedded_json_problem(safe, [], self.name))
        self.assertEqual(json.loads(f.setup_files()[self.name]), {})
        self.assertIn(self.name + " field #1", f.setup_files()["OMITTED.txt"])
        self.assertEqual(set(json.loads(f.result.read_text())), {"version", "observed_at"})

    def test_restore_note_sets_private_config_mode_before_fetch(self):
        f = self.fixture
        f.run_tool()
        note = f.stored()[backup_key.NOTE]
        save = note.index("Save this as /PRIVATE/offsite.json:")
        fetch = note.index("fcd backup-fetch --config /PRIVATE/offsite.json")
        self.assertIn("chmod 600 /PRIVATE/offsite.json", note[save:fetch])
        self.assertIn("chmod 600 /PRIVATE/rclone.conf", note[:save])
