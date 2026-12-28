"""Synthetic recovery-note sizing and literal argument screening."""
import json
import unittest

import backup_key
import test_backup_key


class BackupKeyRecovery(unittest.TestCase):
    def setUp(self):
        self.fixture = test_backup_key.BackupKey()
        self.addCleanup(self.fixture.doCleanups)
        self.fixture.setUp()

    def test_note_retains_configured_recovery_byte_limit(self):
        path = self.fixture.root / "offsite.json"
        config = json.loads(path.read_text())
        for limit in (32 << 20, 20 << 30, 1 << 40):
            with self.subTest(limit=limit):
                config["max_bundle_bytes"] = limit
                path.write_text(json.dumps(config))
                self.fixture.run_tool()
                note = self.fixture.stored()[backup_key.NOTE]
                fragment = note.split("4. Save this as /PRIVATE/offsite.json:", 1)[1].split("Then fetch", 1)[0]
                self.assertEqual(json.loads(fragment)["max_bundle_bytes"], limit)

    def test_space_separated_literal_service_credentials_are_not_exported(self):
        fixture = self.fixture
        service = fixture.host / "etc/systemd/system/firecontroller-a.service"
        service_name = "files/etc/systemd/system/firecontroller-a.service"
        # These are documented file selectors, not inline credentials.
        reference = "[Service]\nExecStart=/bin/tool --github-token-file /operator/github.token --credential-file /operator/login.token\n"
        service.write_text(reference)
        fixture.run_tool()
        self.assertEqual(fixture.setup_files()[service_name], reference)

        literal = "alphabeticfixturecredential"
        for command in (
            f"/bin/tool --s3-secret-access-key {literal}",
            f'/bin/tool "--s3-secret-access-key" "{literal}"',
            f"/bin/tool -password '{literal}'",
        ):
            with self.subTest():
                service.write_text("[Service]\nExecStart=" + command + "\n")
                said = fixture.run_tool(code=1)
                self.assertNotIn(literal, said)
                self.assertNotIn(service_name, fixture.setup_files())
        service.write_text(reference)
        fixture.run_tool()
        self.assertIn(service_name, fixture.setup_files())

    def test_json_argv_literal_credentials_are_not_exported(self):
        fixture = self.fixture
        name = "files/var/lib/firecontroller/operator-hosted-v1/catalog.json"
        fixture.catalog.write_text(json.dumps({"args": ["--token-file", "/operator/github.token"]}))
        fixture.run_tool()
        self.assertIn(name, fixture.setup_files())
        literal = "alphabeticfixturecredential"
        fixture.catalog.write_text(json.dumps({"args": ["--s3-secret-access-key", literal]}))
        said = fixture.run_tool(code=1)
        self.assertNotIn(literal, said)
        self.assertNotIn(name, fixture.setup_files())


if __name__ == "__main__":
    unittest.main()
