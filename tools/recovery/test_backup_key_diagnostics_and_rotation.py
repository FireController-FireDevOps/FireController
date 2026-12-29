"""Synthetic recovery destination labels, safe kind diagnostics and rotation boundaries."""
import io
import json
import unittest
import zipfile
from unittest.mock import patch

import backup_key
import test_backup_key


class BackupKeyDiagnosticsAndRotation(unittest.TestCase):
    def setUp(self):
        f = self.fixture = test_backup_key.BackupKey()
        f.setUp()
        self.addCleanup(f.doCleanups)

    def test_distinct_documented_destination_failure_names(self):
        f = self.fixture
        directory = f.host / "etc/firecontroller"
        paths = [directory / "offsite-s3.json", directory / "offsite-google.json"]
        for path in paths:
            path.write_bytes((f.root / "offsite.json").read_bytes())
        f.batch.write_text(json.dumps({"configs": list(map(str, paths))}))
        (f.root / "down").touch()
        said = f.run_tool(code=1)
        self.assertIn("destination-1: FAILED:", said)
        self.assertIn("destination-2: FAILED:", said)
        result = json.loads(f.result.read_text())
        self.assertEqual(result["problem"], "destination-1, destination-2")
        for path in paths:
            self.assertNotIn(path.stem, said + f.result.read_text())

    def test_batch_and_only_keep_private_names_out_of_results(self):
        f = self.fixture
        good = f.root / "private_Cloud7.json"
        good.write_bytes((f.root / "offsite.json").read_bytes())
        bad = f.root / "private_Bucket9" / "offsite.json"
        f.batch.write_text(json.dumps({"configs": [str(good), str(bad)]}))
        said = f.run_tool(code=1)
        self.assertIn("destination-1: key written", said)
        self.assertIn("destination-2: FAILED: FileNotFoundError", said)
        report = f.result.read_text()
        self.assertEqual(json.loads(report)["problem"], "destination-2")
        success = f.run_tool("--only", str(good))
        failure = f.run_tool("--only", str(bad), code=1)
        self.assertIn("destination-1: ", success)
        self.assertIn("destination-1: FAILED: FileNotFoundError", failure)
        self.assertEqual(f.result.read_text(), report)
        for private in (good.stem, bad.parent.name):
            self.assertNotIn(private.lower(), (said + report + success + failure).lower())

    def test_unsafe_filename_cannot_inject_diagnostic_line(self):
        f = self.fixture
        path = f.root / "unsafe\nlabel.json"
        path.write_bytes((f.root / "offsite.json").read_bytes())
        (f.root / "down").touch()
        said = f.run_tool("--only", str(path), code=1)
        self.assertIn("destination-1: FAILED:", said)
        self.assertNotIn("unsafe-label", said)
        self.assertNotIn("unsafe\nlabel", said)

    def test_safe_kind_reported_but_private_resource_name_withheld(self):
        f = self.fixture
        for fields in ({}, {"binaryData": {"bad": "not-base64!"}}):
            item = {"kind": "ConfigMap", "metadata": {"name": test_backup_key.TOKEN}, **fields}
            with self.subTest(fields=fields), patch.object(backup_key, "cluster_inventory", return_value=[item]):
                body, rejected = backup_key.setup_files(f.host, [], "fixture")
            self.assertEqual(len(rejected), 1)
            self.assertIn("Kubernetes resource #1 (ConfigMap)", rejected[0])
            self.assertNotIn(test_backup_key.TOKEN, rejected[0])
            with zipfile.ZipFile(io.BytesIO(body)) as archive:
                self.assertNotIn("kubernetes/configmap-" + test_backup_key.TOKEN + ".json", archive.namelist())

    def test_new_crypt_over_same_base_is_refused_without_mutation(self):
        f = self.fixture
        f.run_tool()
        folder = f.cloud / "place" / backup_key.FOLDER
        old = {p.name: p.read_bytes() for p in folder.iterdir()}
        original = f.conf.read_text()
        config_path = f.root / "offsite.json"
        config_path.write_text(json.dumps(dict(json.loads(config_path.read_text()), remote="vault:bundles")))
        added = "\n[vault]\ntype = crypt\nremote = cloud:place\npassword = second-key\n"
        for text in (original + added, original.split("[locked]")[0] + added):
            with self.subTest(retained="[locked]" in text):
                f.conf.write_text(text)
                (f.root / "calls").unlink()
                out = f.run_tool("--only", str(config_path), code=1)
                self.assertIn("previous note retained", out)
                self.assertNotIn("copyto", (f.root / "calls").read_text())
                self.assertEqual({p.name: p.read_bytes() for p in folder.iterdir()}, old)

        # New binding + distinct backing folder has an independent note/key.
        # Do not move/delete the historical folder or weaken its selector check.
        (f.cloud / "generation-2").mkdir()
        f.conf.write_text(original + added.replace("cloud:place", "cloud:generation-2"))
        f.run_tool("--only", str(config_path))
        new_folder = f.cloud / "generation-2" / backup_key.FOLDER
        self.assertIn(b"[vault]", (new_folder / backup_key.KEY).read_bytes())
        self.assertIn(b'"remote": "vault:bundles"', (new_folder / backup_key.NOTE).read_bytes())
        self.assertEqual({p.name: p.read_bytes() for p in folder.iterdir()}, old)


if __name__ == "__main__":
    unittest.main()
