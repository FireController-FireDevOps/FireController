"""Synthetic setup-archive secret screening regressions."""
import json
import unittest

import backup_key
import test_backup_key


class BackupKeySecrets(unittest.TestCase):
    def setUp(self):
        self.fixture = test_backup_key.BackupKey()
        self.addCleanup(self.fixture.doCleanups)
        self.fixture.setUp()
        self.catalog_name = "files/var/lib/firecontroller/operator-hosted-v1/catalog.json"

    def archive(self):
        return self.fixture.setup_files()

    def put_secret(self, name, text):
        self.fixture.put("var/lib/firecontroller/" + name, text)

    def test_short_alert_url_allows_setup_but_its_private_path_never_copies(self):
        self.put_secret("operator-hosted-v1/health-push.url", "https://ntfy.sh/my-topic\n")
        self.put_secret("operator-hosted-v1/health-alive.url", "https://monitor.example/only-letters\n")
        self.fixture.catalog.write_text(json.dumps({"public": "https://monitor.example/ready"}))
        self.fixture.run_tool()
        self.assertIn(self.catalog_name, self.archive())
        for private in ("my-topic", "only-letters"):
            with self.subTest():
                self.fixture.catalog.write_text(json.dumps({"unlabelled": private}))
                said = self.fixture.run_tool(code=1)
                self.assertNotIn(private, said)
                self.assertNotIn(self.catalog_name, self.archive())

    def test_format_aware_known_credentials_need_no_token_shape(self):
        self.put_secret("operator-hosted-v1/github-webhook.secret", "synthetic-webhook\n")
        self.put_secret("operator-hosted-v1/merge-gate.pem",
                        "-----BEGIN PRIVATE KEY-----\nYWJjZGVm\n-----END PRIVATE KEY-----\n")
        self.put_secret("operator-offsite-v1/s3/rclone.conf",
                        '[cloud]\naccess_key_id = synthetic-access\ntoken = {"access_token":"synthetic-oauth","token_type":"Bearer"}\n')
        self.put_secret("operator-coderabbit-one/home/auth.json", '{"token":{"refresh_token":"synthetic-login"}}')
        self.fixture.run_tool()
        for private in ("synthetic-webhook", "YWJjZGVm", "synthetic-access", "synthetic-oauth", "synthetic-login"):
            with self.subTest():
                self.fixture.catalog.write_text(json.dumps({"unlabelled": private}))
                said = self.fixture.run_tool(code=1)
                self.assertNotIn(private, said)
                self.assertNotIn(self.catalog_name, self.archive())

    def test_very_short_private_values_do_not_match_unrelated_substrings(self):
        fixture = self.fixture
        fixture.run_tool()
        expected = set(self.archive())
        self.put_secret("operator-hosted-v1/health-push.url", "https://example.test/a\n")
        self.put_secret("operator-hosted-v1/github-webhook.secret", "he\n")
        fixture.catalog.write_text(json.dumps({"public": "the archive is ordinary", "path": "https://other.example/another"}))
        fixture.run_tool()
        self.assertEqual(set(self.archive()), expected)
        for private in ("a", "he", "https://example.test/a", "https://other.example/a/suffix", "prefix he suffix"):
            with self.subTest():
                fixture.catalog.write_text(json.dumps({"unlabelled": private}))
                fixture.run_tool(code=1)
                self.assertNotIn(self.catalog_name, self.archive())
        # Longer private values remain substring-checked, not merely whole
        # words; this example can evade a boundary-only match.
        self.put_secret("operator-hosted-v1/health-alive.url", "https://example.test/long-topic\n")
        fixture.catalog.write_text(json.dumps({"unlabelled": "prefixlong-topicsuffix"}))
        fixture.run_tool(code=1)
        self.assertNotIn(self.catalog_name, self.archive())

    def test_literal_secret_fields_are_excluded_but_references_survive(self):
        # Real setup_files serializes Kubernetes objects, not a regex-only
        # surrogate. Exercise both JSON and inline service assignments.
        fixture = self.fixture
        fixture.kubectl.write_text("""#!%s
import json, sys
is_cluster = "-n" not in sys.argv
item = {"kind": "ClusterIssuer" if is_cluster else "ConfigMap", "metadata": {"name": "one"}}
if not is_cluster:
    item["data"] = {"password": "syntheticpass"}
print(json.dumps({"items": [item]}))
""" % test_backup_key.sys.executable)
        fixture.catalog.write_text(json.dumps({
            "private_key_file": "/operator/key.pem",
            "secretKeyRef": {"name": "existing-secret", "key": "token"},
            "secret": {"secretName": "existing-secret"},
            "env": [{"name": "PASSWORD", "valueFrom": {"secretKeyRef": {"name": "existing-secret", "key": "password"}}}],
        }))
        said = fixture.run_tool(code=1)
        self.assertNotIn("syntheticpass", said)
        files = self.archive()
        self.assertNotIn("kubernetes/configmap-one.json", files)
        self.assertIn(self.catalog_name, files)
        for payload in (
            {"nested": {"apiKey": "letters"}},
            {"nested": {"password": "x"}},
            {"env": [{"name": "DB_PASSWORD", "value": "short"}]},
            {"outer": {"secret": "plainwords"}},
        ):
            with self.subTest():
                fixture.catalog.write_text(json.dumps(payload))
                fixture.run_tool(code=1)
                self.assertNotIn(self.catalog_name, self.archive())
        service = fixture.host / "etc/systemd/system/firecontroller-a.service"
        service.write_text('[Service]\nEnvironment="DB_PASSWORD=short"\n')
        fixture.run_tool(code=1)
        self.assertNotIn("files/etc/systemd/system/firecontroller-a.service", self.archive())
        self.assertIsNone(backup_key.looks_secret('[Service]\nExecStart=/bin/tool --token-file /operator/token\n', set()))


if __name__ == "__main__":
    unittest.main()
