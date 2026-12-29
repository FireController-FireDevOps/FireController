"""Synthetic review regressions for recovery archive and per-destination isolation."""
import datetime
import io
import json
import unittest
import zipfile
from unittest import mock

import backup_key
import test_backup_key


class BackupKeyConfigMapAndRepair(unittest.TestCase):
    def setUp(self):
        f = self.fixture = test_backup_key.BackupKey()
        f.setUp()
        self.addCleanup(f.doCleanups)
        self.config = f.root / "offsite.json"
        self.now = datetime.datetime(2026, 12, 28, 8, 40, tzinfo=datetime.timezone.utc)
        self.history = f.cloud / "place" / backup_key.FOLDER

    def archive(self, items):
        with mock.patch.object(backup_key, "cluster_inventory", return_value=items):
            body, omitted = backup_key.setup_files(self.fixture.host, [], "example")
        with zipfile.ZipFile(io.BytesIO(body)) as archive:
            files = {name: archive.read(name) for name in archive.namelist() if name.startswith("kubernetes/")}
        return files, omitted

    def test_uri_password_with_empty_username(self):
        f = self.fixture
        name = "files/var/lib/firecontroller/operator-hosted-v1/catalog.json"
        f.catalog.write_text(json.dumps({"public": "redis://redis:6379"}))
        f.run_tool()
        self.assertIn(name, f.setup_files())
        for uri in ("redis://:alphabeticfixture@redis:6379", "redis://someone:alphabeticfixture@redis:6379"):
            with self.subTest():
                f.catalog.write_text(json.dumps({"REDIS_URL": uri}))
                said = f.run_tool(code=1)
                self.assertNotIn(uri, said)
                self.assertNotIn(name, f.setup_files())

    def test_only_valid_traefik_auth_secret_names_are_references(self):
        def middleware(name, spec, kind="Middleware", version="traefik.io/v1alpha1"):
            return {"apiVersion": version, "kind": kind, "metadata": {"name": name}, "spec": spec}
        self.fixture.put("var/lib/firecontroller/operator-hosted-v1/hook.secret", "knownfixture")
        safe = middleware("safe", {"basicAuth": {"secret": "auth-fixture-123456789012345678"},
                                   "digestAuth": {"secret": "auth-reference"}})
        items = [safe,
                 middleware("other-kind", {"basicAuth": {"secret": "literalfixture"}}, "ConfigMap"),
                 middleware("other-group", {"basicAuth": {"secret": "literalfixture"}}, version="other.io/v1"),
                 middleware("other-field", {"forwardAuth": {"secret": "literalfixture"}}),
                 middleware("other-secret", {"basicAuth": {"secret": "auth-name", "password": "literalfixture"}}),
                 middleware("invalid-name", {"basicAuth": {"secret": "literal.fixture:/invalid"}}),
                 middleware("known-value", {"digestAuth": {"secret": "knownfixture"}})]
        files, omitted = self.archive(items)
        self.assertEqual(set(files), {"kubernetes/middleware-safe.json"})
        self.assertEqual(json.loads(files["kubernetes/middleware-safe.json"]), safe)
        self.assertEqual(len(omitted), len(items)-1)
        self.assertNotIn("literalfixture", str(omitted))
        self.assertNotIn("knownfixture", str(omitted))

    def test_onedrive_id_is_public_recovery_selector(self):
        self.fixture.conf.write_text(self.fixture.conf.read_text().replace(
            "type = drive", "type = onedrive\ndrive_type = business\ndrive_id = public-fixture-drive"))
        backup_key.keep(self.config, self.now)
        stored = self.fixture.stored()
        self.assertIn("drive_id = public-fixture-drive", stored[backup_key.NOTE])
        self.assertNotIn("secret-token", stored[backup_key.NOTE])

    def test_damaged_key_bytes_are_retained_before_replacement(self):
        backup_key.keep(self.config, self.now)
        active = self.history / backup_key.KEY
        expected = active.read_bytes()
        damaged_bytes = (b"not ini", b"\xff\x00broken", b"[locked]\npassword=x\npassword=y\n")
        for damaged in damaged_bytes:
            with self.subTest():
                active.write_bytes(damaged)
                said = backup_key.keep(self.config, self.now)
                self.assertIn("earlier key kept", said)
                self.assertEqual(active.read_bytes(), expected)
                self.assertIn(damaged, [p.read_bytes() for p in self.history.glob("backup-key-until-*.conf")])
        active.write_bytes(damaged_bytes[0])
        original_write = backup_key.Folder.write

        def refuse_history(folder, name, body, *, immutable=False):
            self.assertTrue(immutable)
            self.assertTrue(name.startswith("backup-key-until-"))
            self.assertEqual(body, damaged_bytes[0])
            raise backup_key.RetryableFailed("synthetic immutable refusal")

        with mock.patch.object(backup_key.Folder, "write", new=refuse_history):
            with self.assertRaises(backup_key.RetryableFailed):
                backup_key.keep(self.config, self.now)
        self.assertEqual(active.read_bytes(), damaged_bytes[0])
        self.assertIs(backup_key.Folder.write, original_write)

    def test_configmap_structured_strings_screened_without_losing_public_settings(self):
        payloads = {
            "safe-json": ("public.json", '{"env":[{"name":"FEATURE","value":"enabled"}],"args":["--token-file","/operator/token"]}'),
            "safe-yaml": ("public.yaml", "env:\n  - name: FEATURE\n    value: enabled\n"),
            "safe-plain": ("readme", "Public setup instructions."),
            "safe-ini": ("settings.ini", "[Service]\nfeature=enabled\n"),
            "json-env": ("config.json", '{"env":[{"name":"SMTP_PASS","value":"alphabeticfixture"}]}'),
            "json-argv": ("argv", '["--smtp-pass","alphabeticfixture"]'),
            "nested-json": ("config", json.dumps({"file": json.dumps({"env": [{"name": "SMTP_PASS", "value": "alphabeticfixture"}]})})),
            "duplicate-json": ("config.json", '{"env":[{"name":"SMTP_PASS","value":"alphabeticfixture","value":""}]}'),
            "broken-json": ("config.json", '{"env":[{"name":"SMTP_PASS","value":"alphabeticfixture"}]'),
            "deep-json": ("config.json", "[" * 80 + "0" + "]" * 80),
            "large-json": ("config.json", json.dumps({"data": ". " * (1 << 19)})),
        }
        items = [{"kind": "ConfigMap", "metadata": {"name": name}, "data": {key: text}}
                 for name, (key, text) in payloads.items()]
        files, omitted = self.archive(items)
        self.assertEqual(set(files), {f"kubernetes/configmap-{name}.json" for name in payloads if name.startswith("safe-")})
        self.assertEqual(len(omitted), len(items)-4)
        self.assertNotIn("alphabeticfixture", str(omitted))
        for name in ("safe-json", "safe-yaml", "safe-plain", "safe-ini"):
            self.assertIsNone(backup_key.configmap_data_problem({"kind": "ConfigMap", "data": dict([payloads[name]])}, []))
            self.assertEqual(json.loads(files[f"kubernetes/configmap-{name}.json"]), {"kind": "ConfigMap", "metadata": {"name": name}})

    def test_bad_destination_types_are_isolated_and_replace_stale_success(self):
        f = self.fixture
        bad = f.root / "bad-settings" / "offsite.json"
        bad.parent.mkdir()
        original = json.loads(self.config.read_text())
        f.batch.write_text(json.dumps({"configs": [str(bad), str(self.config)]}))
        for invalid in ([], None, {**original, "remote": None}, {**original, "rclone_config": []},
                        {**original, "rclone_binary": 7}, {**original, "instance_id": {}}):
            with self.subTest():
                f.result.write_text('{"version":1,"observed_at":"2026-01-02T00:00:00Z"}\n')
                bad.write_text(json.dumps(invalid))
                (self.history / backup_key.KEY).unlink(missing_ok=True)
                said = f.run_tool(code=1)
                self.assertNotIn("Traceback", said)
                self.assertIn("key written", said)
                result = json.loads(f.result.read_text())
                self.assertEqual(result["problem"], "destination-1")
                self.assertEqual(result["failing_since"], result["observed_at"])
                self.assertNotEqual(result["observed_at"], "2026-01-02T00:00:00Z")
