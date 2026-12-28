"""Synthetic named-secret and batch-staleness regressions."""
import json
import unittest

import backup_key
import test_backup_key


class BackupKeyBatchScreening(unittest.TestCase):
    def setUp(self):
        self.fixture = test_backup_key.BackupKey()
        self.fixture.setUp()
        self.addCleanup(self.fixture.doCleanups)

    def test_pass_and_passphrase_literals_are_screened_without_bypass_false_positives(self):
        f = self.fixture
        service = f.host / "etc/systemd/system/firecontroller-a.service"
        service_name = "files/etc/systemd/system/firecontroller-a.service"
        catalog_name = "files/var/lib/firecontroller/operator-hosted-v1/catalog.json"
        safe = "[Service]\nEnvironment=FEATURE_BYPASS=enabled\nExecStart=/bin/tool --bypass enabled --passphrase-file /operator/passphrase\n"
        service.write_text(safe)
        f.catalog.write_text(json.dumps({"bypass": "enabled", "compass": "north",
                                         "passphrase_file": "/operator/passphrase"}))
        f.run_tool()
        self.assertIsNone(backup_key.looks_secret(safe, []))
        self.assertEqual(f.setup_files()[service_name], "[Service]\n")
        self.assertIn(service_name + " line 2", f.setup_files()["OMITTED.txt"])
        self.assertIn(service_name + " line 3", f.setup_files()["OMITTED.txt"])
        self.assertIn(catalog_name, f.setup_files())

        literal = "alphabeticfixturevalue"
        for name in ("PASS", "SMTP_PASS", "ssh-passphrase"):
            with self.subTest():
                f.catalog.write_text(json.dumps({"env": [{"name": name, "value": literal}]}))
                service.write_text("[Service]\nEnvironment=" + name + "=" + literal + "\n")
                said = f.run_tool(code=1)
                self.assertNotIn(literal, said)
                self.assertNotIn(catalog_name, f.setup_files())
                self.assertNotIn(service_name, f.setup_files())
        f.catalog.write_text("{}")
        service.write_text("[Service]\nExecStart=/bin/tool --smtp-pass " + literal + "\n")
        said = f.run_tool(code=1)
        self.assertNotIn(literal, said)
        self.assertNotIn(service_name, f.setup_files())

    def test_unreadable_or_malformed_batch_replaces_stale_success(self):
        f = self.fixture
        config = f.batch.read_text()
        for damaged in (None, "{", "{}", '{"configs":null}', '{"configs":"path"}',
                        '{"configs":[]}', '{"configs":[1]}', '{"configs":[""]}'):
            with self.subTest():
                # Seed a retained success rather than starting without a report.
                f.result.write_text('{"version":1,"observed_at":"2026-01-02T00:00:00Z"}\n')
                if damaged is None:
                    f.batch.unlink(missing_ok=True)
                else:
                    f.batch.write_text(damaged)
                said = f.run_tool(code=1)
                self.assertNotIn("Traceback", said)
                result = json.loads(f.result.read_text())
                self.assertEqual(result["problem"], "batch settings")
                self.assertNotEqual(result["observed_at"], "2026-01-02T00:00:00Z")
                self.assertEqual(result["failing_since"], result["observed_at"])
        # Preserve the beginning of an existing failure, rather than resetting it.
        f.result.write_text('{"version":1,"observed_at":"2026-01-02T00:00:00Z","failing_since":"2026-01-01T00:00:00Z","problem":"earlier failure"}\n')
        f.run_tool(code=1)
        self.assertEqual(json.loads(f.result.read_text())["failing_since"], "2026-01-01T00:00:00Z")
        # --only must not read the malformed batch or replace its result.
        f.batch.write_text("{}")
        previous = f.result.read_bytes()
        f.run_tool("--only", str(f.root / "offsite.json"))
        self.assertEqual(f.result.read_bytes(), previous)
        f.batch.write_text(config)
        f.run_tool()
        self.assertEqual(set(json.loads(f.result.read_text())), {"version", "observed_at"})


if __name__ == "__main__":
    unittest.main()
