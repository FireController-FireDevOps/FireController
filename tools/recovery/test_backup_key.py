import io
import json
import subprocess
import sys
import tempfile
import unittest
import zipfile
from pathlib import Path

TOOL = Path(__file__).with_name("backup_key.py")
# Stands in for rclone: "cloud:" is a folder on disk.
RCLONE = """#!%s
import json, pathlib, shutil, sys
root = pathlib.Path(%r)
at = lambda name: root / name.split(":", 1)[1]
command, args = sys.argv[3], sys.argv[4:]
with open(root.parent / "calls", "a") as calls: calls.write(command + "\\n")
if (root.parent / "down").exists(): sys.exit("secret-token refused")
if command == "lsjson" and not at(args[0]).is_dir(): sys.exit(3)
elif command == "lsjson": print(json.dumps([{"Name": p.name} for p in at(args[0]).iterdir() if p.is_file()]))
elif command == "cat": sys.stdout.buffer.write(at(args[0]).read_bytes())
elif command == "copyto": at(args[1]).parent.mkdir(exist_ok=True); shutil.copyfile(args[0], at(args[1]))
else: sys.exit(2)
"""
KUBECTL = """#!%s
import json, pathlib, sys
down = pathlib.Path(%r)
if down.exists(): sys.exit("cluster-detail")
once = down.with_name("cluster-down-once")
if once.exists(): once.unlink(); sys.exit("cluster-detail")
kind = "ClusterIssuer" if "-n" not in sys.argv else "Deployment"
print(json.dumps({"items": [{"kind": kind, "metadata": {"name": "one", "uid": "u", "resourceVersion": "7"}, "spec": {"args": ["--token-file", "/operator/github.token"]}, "status": {}},
                            {"kind": "Secret", "metadata": {"name": "hidden"}, "data": {}}]}))
"""
TOKEN = "ordinary0looking1value2of3this4server"


class BackupKey(unittest.TestCase):
    def setUp(self):
        temp = tempfile.TemporaryDirectory()
        self.addCleanup(temp.cleanup)
        self.root = Path(temp.name)
        self.cloud = self.root / "cloud"
        (self.cloud / "place").mkdir(parents=True)
        (self.cloud / "place" / "encrypted-archive").write_text("bytes")
        rclone = self.root / "rclone"
        rclone.write_text(RCLONE % (sys.executable, str(self.cloud)))
        rclone.chmod(0o700)
        self.conf = self.root / "rclone.conf"
        self.key("first-key")
        config = self.root / "offsite.json"
        config.write_text(json.dumps({"instance_id": "instance_0123456789abcdef0123456789abcdef", "rclone_binary": str(rclone), "rclone_config": str(self.conf), "remote": "locked:bundles"}))
        self.host = self.root / "host"
        self.batch = self.put("etc/firecontroller/offsite-batch.json", json.dumps({"configs": [str(config)]}))
        self.put("etc/systemd/system/firecontroller-a.service", "[Service]\nExecStart=/bin/true\n")
        self.put("etc/systemd/system/firecontroller-a.service.d/10-b.conf", "[Service]\n")
        self.catalog = self.put("var/lib/firecontroller/operator-hosted-v1/catalog.json", "{}")
        self.put("var/lib/firecontroller/operator-hosted-v1/merge-gate.json", '{"private_key_file": "/operator/merge-gate.pem"}')
        self.put("var/lib/firecontroller/operator-hosted-v1/github.token", TOKEN)
        self.put("var/lib/firecontroller/operator-offsite-v1/s3/offsite.json", "{}")
        self.result = self.host / "var/lib/firecontroller/operator-health/backup-key.json"
        self.result.parent.mkdir()
        self.kubectl = self.root / "kubectl"
        self.kubectl.write_text(KUBECTL % (sys.executable, str(self.root / "cluster-down")))
        self.kubectl.chmod(0o700)

    def put(self, name, text):
        path = self.host / name
        path.parent.mkdir(parents=True, exist_ok=True)
        path.write_text(text)
        return path

    def setup_files(self):
        with zipfile.ZipFile(io.BytesIO((self.cloud / "place" / "how-to-restore" / "set-up-files.zip").read_bytes())) as archive:
            return {name: archive.read(name).decode() for name in archive.namelist()}

    def key(self, password, kind="crypt"):
        self.conf.write_text(f"[cloud]\ntype = drive\ntoken = secret-token\nclient_secret = secret-client\nroot_folder_id = folder1\n\n"
                             f"[locked]\ntype = {kind}\nremote = cloud:place\npassword = {password}\npassword2 = salt\n")

    def run_tool(self, *args, code=0):
        result = subprocess.run([sys.executable, "-I", str(TOOL), "--batch", str(self.batch), "--root", str(self.host), "--kubectl", str(self.kubectl), *args],
                                capture_output=True, text=True)
        self.assertEqual(result.returncode, code, result.stderr)
        for secret in ("secret-", "first-key", "second-key", TOKEN, "cluster-detail"):
            self.assertNotIn(secret, result.stdout + result.stderr)
        return result.stdout + result.stderr

    def stored(self):
        return {p.name: p.read_text() for p in (self.cloud / "place").rglob("*") if p.is_file() and p.suffix != ".zip"}

    def test_key_and_note_are_stored_without_the_cloud_login(self):
        before = self.conf.read_bytes()
        self.assertIn("key written; note written; set-up files written", self.run_tool())
        stored = self.stored()
        self.assertEqual(set(stored), {"encrypted-archive", "backup-key.conf", "HOW-TO-RESTORE.txt"})
        self.assertIn("password = first-key", stored["backup-key.conf"])
        self.assertIn("root_folder_id = folder1", stored["HOW-TO-RESTORE.txt"])
        self.assertIn('"instance_id": "instance_0123456789abcdef0123456789abcdef"', stored["HOW-TO-RESTORE.txt"])
        self.assertNotIn("secret-", stored["backup-key.conf"] + stored["HOW-TO-RESTORE.txt"])
        self.assertNotIn("first-key", stored["HOW-TO-RESTORE.txt"])
        self.assertEqual(self.conf.read_bytes(), before)
        (self.root / "calls").unlink()
        self.assertIn("up to date", self.run_tool())
        self.assertNotIn("copyto", (self.root / "calls").read_text())

    def test_a_changed_key_replaces_it_and_the_earlier_one_stays(self):
        self.run_tool()
        self.key("second-key")
        self.assertIn("the earlier key kept", self.run_tool())
        stored = self.stored()
        self.assertIn("second-key", stored["backup-key.conf"])
        earlier = [text for name, text in stored.items() if name.startswith("backup-key-until-")]
        self.assertEqual(len(earlier), 1)
        self.assertIn("first-key", earlier[0])

    def test_a_deleted_key_comes_back_and_a_failure_is_reported(self):
        self.run_tool()
        (self.cloud / "place" / "how-to-restore" / "backup-key.conf").unlink()
        self.assertIn("key written", self.run_tool())
        (self.root / "down").touch()
        self.assertIn("FAILED", self.run_tool(code=1))
        (self.root / "calls").unlink()
        self.run_tool("--tries", "3", "--pause", "0", code=1)
        self.assertEqual((self.root / "calls").read_text().split(), ["lsjson"] * 3)

    def test_set_up_files_are_stored_without_server_made_fields_or_kubernetes_secrets(self):
        self.run_tool()
        files = self.setup_files()
        self.assertEqual(set(files), {"files/" + name for name in (
            "etc/firecontroller/offsite-batch.json", "etc/systemd/system/firecontroller-a.service", "etc/systemd/system/firecontroller-a.service.d/10-b.conf",
            "var/lib/firecontroller/operator-hosted-v1/catalog.json", "var/lib/firecontroller/operator-hosted-v1/merge-gate.json",
            "var/lib/firecontroller/operator-offsite-v1/s3/offsite.json")} | {"kubernetes/deployment-one.json", "kubernetes/clusterissuer-one.json", "OMITTED.txt"})
        self.assertIn("kubernetes/deployment-one.json.spec.args", files["OMITTED.txt"])
        self.assertNotIn("/operator/github.token", str(files))
        self.assertNotIn("args", json.loads(files["kubernetes/deployment-one.json"])["spec"])
        self.assertEqual(json.loads(files["kubernetes/deployment-one.json"])["metadata"], {"name": "one"})
        self.catalog.write_text('{"version": 1}')
        self.assertIn("set-up files written", self.run_tool())
        self.assertEqual(json.loads(self.setup_files()["files/var/lib/firecontroller/operator-hosted-v1/catalog.json"]), {"version": 1})

    def test_a_file_that_looks_secret_is_left_out_and_reported(self):
        for text in (TOKEN, "-----BEGIN RSA PRIVATE KEY-----", "ghp_" + "a1" * 18, "https://someone:pass@example.test/", "https://ntfy.sh/my-topic",
                     "https://example.test/hook?token=abc123", "https://example.test/a1b2c3d4e5f6a7b8c9d0e1", "password: a1b2c3d4e5f6a7b8c9d0", "Bearer abcdefghijklmnop1234"):
            with self.subTest(text):
                self.catalog.write_text(json.dumps({"value": text}))
                said = self.run_tool(code=1)
                self.assertIn("catalog.json holds what looks like", said)
                self.assertNotIn(text, said)
                self.assertNotIn("files/var/lib/firecontroller/operator-hosted-v1/catalog.json", self.setup_files())

    def test_set_up_files_that_cannot_be_read_keep_the_last_copy_and_the_key_still_goes(self):
        self.run_tool()
        before = self.setup_files()
        (self.root / "cluster-down").touch()
        (self.cloud / "place" / "how-to-restore" / "backup-key.conf").unlink()
        said = self.run_tool(code=1)
        self.assertIn("set-up files: FAILED", said)
        self.assertIn("key written", said)
        self.assertEqual(self.setup_files(), before)

    def test_deterministic_setup_failures_do_not_retry_and_keys_still_go(self):
        self.catalog.write_text(json.dumps({"value": TOKEN}))
        said = self.run_tool("--tries", "3", "--pause", "0", code=1)
        self.assertEqual(said.count("LEFT OUT:"), 1)
        self.assertEqual((self.root / "calls").read_text().split().count("lsjson"), 1)
        self.assertIn("password = first-key", self.stored()["backup-key.conf"])
        self.assertEqual(json.loads(self.result.read_text())["problem"], "set-up files")
        before = self.setup_files()
        self.catalog.unlink()
        self.key("second-key")
        (self.root / "calls").unlink()
        said = self.run_tool("--tries", "3", "--pause", "0", code=1)
        self.assertEqual(said.count("set-up files: FAILED:"), 1)
        self.assertEqual((self.root / "calls").read_text().split().count("lsjson"), 1)
        self.assertIn("password = second-key", self.stored()["backup-key.conf"])
        self.assertEqual(self.setup_files(), before)

    def test_unreadable_local_configuration_is_not_retried(self):
        self.conf.unlink()
        said = self.run_tool("--tries", "3", "--pause", "0", code=1)
        self.assertEqual(said.count("FAILED: FileNotFoundError"), 1)
        self.assertFalse((self.root / "calls").exists())
        self.assertEqual(json.loads(self.result.read_text())["problem"], "destination-1")

    def test_mixed_failures_retry_only_remote_destination_and_preserve_local_failure(self):
        missing_path = self.root / "local-config" / "offsite.json"
        missing_path.parent.mkdir()
        self.batch.write_text(json.dumps({"configs": [str(missing_path), str(self.root / "offsite.json")]}))
        (self.root / "down").touch()
        said = self.run_tool("--tries", "3", "--pause", "0", code=1)
        self.assertEqual(said.count("destination-1: FAILED:"), 1)
        self.assertIn("destination-1: FAILED: FileNotFoundError", said)
        self.assertEqual(said.count("destination-2: FAILED:"), 3)
        self.assertEqual([line.split(":")[0] for line in said.splitlines() if ": FAILED:" in line],
                         ["destination-1", "destination-2", "destination-2", "destination-2"])
        for private in (missing_path.parent.name, self.root.name):
            self.assertNotIn(private, said + self.result.read_text())
        self.assertEqual((self.root / "calls").read_text().split(), ["lsjson"] * 3)
        self.assertEqual(json.loads(self.result.read_text())["problem"], "destination-1, destination-2")

    def test_transient_setup_failure_retries_and_delivers_setup_to_already_updated_destination(self):
        (self.root / "cluster-down-once").touch()
        said = self.run_tool("--tries", "3", "--pause", "0")
        self.assertEqual(said.count("set-up files: FAILED:"), 1)
        self.assertEqual((self.root / "calls").read_text().split().count("lsjson"), 2)
        self.assertIn("set-up files written", said)
        self.assertIn("files/var/lib/firecontroller/operator-hosted-v1/catalog.json", self.setup_files())
        self.assertEqual(set(json.loads(self.result.read_text())), {"version", "observed_at"})

    def test_each_run_tells_firecontroller_what_failed_and_since_when(self):
        told = lambda: json.loads(self.result.read_text())
        self.run_tool()
        self.assertEqual(set(told()), {"version", "observed_at"})
        self.assertEqual(self.result.stat().st_mode & 0o777, 0o600)
        (self.root / "down").touch()
        (self.root / "cluster-down").touch()
        self.run_tool(code=1)
        self.assertEqual(told()["problem"], "set-up files, destination-1")
        self.assertEqual(told()["failing_since"], told()["observed_at"])
        self.result.write_text(json.dumps({**told(), "failing_since": "2026-12-01T00:00:00Z"}))
        self.run_tool(code=1)
        self.assertEqual(told()["failing_since"], "2026-12-01T00:00:00Z")
        (self.root / "down").unlink()
        (self.root / "cluster-down").unlink()
        self.run_tool()
        self.assertEqual(set(told()), {"version", "observed_at"})
        self.assertEqual([p.name for p in self.result.parent.iterdir()], ["backup-key.json"])

    def test_plain_backups_have_no_key(self):
        self.key("unused", kind="alias")
        self.assertIn("not encrypted", self.run_tool())
        self.assertEqual(set(self.stored()), {"encrypted-archive"})


if __name__ == "__main__":
    unittest.main()
