"""Synthetic recovery-note sizing and literal argument screening."""
import io
import json
import unittest
import zipfile
from unittest.mock import patch

import backup_key
import test_backup_key


class BackupKeyRecovery(unittest.TestCase):
    def setUp(self):
        self.fixture = test_backup_key.BackupKey()
        self.addCleanup(self.fixture.doCleanups)
        self.fixture.setUp()

    def test_rejected_resource_names_never_reach_diagnostics(self):
        f = self.fixture
        for fields in ({}, {"binaryData": {"bad": "not-base64!"}}):
            item = {"kind": "ConfigMap", "metadata": {"name": test_backup_key.TOKEN}, **fields}
            with self.subTest(fields=fields), patch.object(backup_key, "cluster_inventory", return_value=[item]):
                archive, rejected = backup_key.setup_files(f.host, [], "fixture")
                self.assertEqual(len(rejected), 1)
                self.assertIn("Kubernetes resource #1", rejected[0])
                self.assertNotIn(test_backup_key.TOKEN, rejected[0])
                with zipfile.ZipFile(io.BytesIO(archive)) as contents:
                    for member in contents.infolist():
                        self.assertNotIn(test_backup_key.TOKEN, member.filename)
                        self.assertNotIn(test_backup_key.TOKEN.encode(), contents.read(member))

    def test_setup_without_a_merge_gate_or_hosted_service(self):
        f = self.fixture
        # An explicit controller argument list can prove these features are off.
        prefix = f.kubectl.read_text().split("kind =")[0]

        def deployment(*args):
            item = {"kind": "Deployment", "metadata": {"name": "firecontroller"},
                    "spec": {"template": {"spec": {"containers": [{"name": "controller", "args": list(args)}]}}}}
            f.kubectl.write_text(prefix +
                                 "print(" + repr(json.dumps({"items": [item]})) + ")\n")

        (f.catalog.parent / "merge-gate.json").unlink()
        deployment("--data-dir=/data", "--review-catalog=/operator/catalog.json")
        f.run_tool()
        self.assertIn("files/var/lib/firecontroller/operator-hosted-v1/catalog.json", f.setup_files())
        before = f.setup_files()
        f.catalog.unlink()
        for flag in ("--review-catalog=/operator/catalog.json", "-merge-gate-config"):
            deployment("--data-dir=/data", flag)
            self.assertIn("no set-up file matches", f.run_tool(code=1))
            self.assertEqual(f.setup_files(), before)
        deployment("--data-dir=/data")
        f.run_tool()
        files = f.setup_files()
        self.assertIn("files/etc/firecontroller/offsite-batch.json", files)
        self.assertNotIn("files/var/lib/firecontroller/operator-hosted-v1/catalog.json", files)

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
