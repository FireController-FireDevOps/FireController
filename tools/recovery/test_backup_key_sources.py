"""Recovery through named aliases and screening of binary ConfigMap values."""
import base64
import io
import json
import unittest
import zipfile
from unittest import mock

import backup_key
import test_backup_key


class RecoverySources(unittest.TestCase):
    def setUp(self):
        self.fixture = test_backup_key.BackupKey()
        self.fixture.setUp()
        self.addCleanup(self.fixture.doCleanups)

    def test_recovery_preserves_aliases_without_cloud_logins(self):
        conf = self.fixture.conf
        conf.write_text(conf.read_text().replace("cloud:place", "target:place") +
                        "[via]\ntype = alias\nremote = locked:sub\ntoken = private-login\n"
                        "[target]\ntype = alias\nremote = cloud:root\n")
        config = self.fixture.root / "offsite.json"
        config.write_text(json.dumps(dict(json.loads(config.read_text()), remote="via:bundles")))
        self.assertIn("key written", self.fixture.run_tool())
        stored = self.fixture.stored()
        key, note = stored[backup_key.KEY], stored[backup_key.NOTE]
        restored = backup_key.sections(key)
        self.assertEqual(restored["via"]["remote"], "locked:sub")
        self.assertEqual(restored["locked"]["password"], "first-key")
        self.assertEqual(restored["locked"]["remote"], "target:place")
        self.assertEqual(restored["target"]["remote"], "cloud:root")
        self.assertIn("[cloud]", note)
        self.assertIn('"remote": "via:bundles"', note)
        self.assertNotIn("private-login", key + note)
        self.assertNotIn("secret-token", key + note)

    def test_unresolved_remote_never_reports_plain_success(self):
        for kind, target in (("alias", "missing:path"), ("alias", "locked:cycle"),
                             ("alias", "local-path"), ("union", "cloud:place"),
                             ("crypt", "locked:path")):
            with self.subTest(kind=kind, target=target):
                self.fixture.key("unused", kind=kind)
                settings = backup_key.sections(self.fixture.conf.read_text())
                settings["locked"]["remote"] = target
                with self.assertRaises(backup_key.Failed):
                    backup_key.documents({"remote": "locked:bundles", "instance_id": "instance_0123456789abcdef0123456789abcdef"}, settings)

    def test_binary_configmap_is_screened_before_archiving(self):
        def encoded(payload):
            return base64.b64encode(payload).decode()

        self.fixture.put("var/lib/firecontroller/operator-hosted-v1/hook.secret", "swordfish")
        data = {"safe": encoded(b"public config"), "known": encoded(b"swordfish"),
                "named": encoded(b'{"password":"hidden"}'), "opaque": encoded(b"\xff"),
                "malformed": "***"}
        items = [{"kind": "ConfigMap", "metadata": {"name": name}, "binaryData": {"file": value}}
                 for name, value in data.items()]
        with mock.patch.object(backup_key, "cluster_inventory", return_value=items):
            body, omitted = backup_key.setup_files(self.fixture.host, [], "example")
        with zipfile.ZipFile(io.BytesIO(body)) as archive:
            maps = [name for name in archive.namelist() if name.startswith("kubernetes/")]
            self.assertEqual(maps, ["kubernetes/configmap-safe.json"])
            self.assertIsNone(backup_key.binary_data_problem(items[0], []))
            self.assertEqual(json.loads(archive.read(maps[0])), {"kind": "ConfigMap", "metadata": {"name": "safe"}})
            self.assertIn(maps[0] + ".binaryData", archive.read("OMITTED.txt").decode())
        self.assertEqual(len(omitted), len(items) - 1)
        for private in ("swordfish", "hidden", data["known"], data["named"]):
            self.assertNotIn(private, str(omitted))
