"""Synthetic coverage for literal credential names, adjacent YAML and Kubernetes JSON."""
import io
import json
import unittest
import zipfile
from unittest import mock

import backup_key
import test_backup_key


class BackupKeyNestedScreening(unittest.TestCase):
    def setUp(self):
        f = self.fixture = test_backup_key.BackupKey()
        f.setUp()
        self.addCleanup(f.doCleanups)
        f.put("var/lib/firecontroller/operator-hosted-v1/hook.secret", "syntheticknownvalue")
        self.literal = "alphabeticfixture"

    def archive(self, items):
        with mock.patch.object(backup_key, "cluster_inventory", return_value=items):
            body, omitted = backup_key.setup_files(self.fixture.host, [], "example")
        with zipfile.ZipFile(io.BytesIO(body)) as archive:
            files = {name: archive.read(name) for name in archive.namelist() if name.startswith("kubernetes/")}
        self.assertNotIn(self.literal, str(omitted))
        self.assertNotIn("syntheticknownvalue", str(omitted))
        return files, omitted

    def test_secret_key_names_screened_without_losing_references(self):
        f = self.fixture
        path = f.host / "etc/systemd/system/firecontroller-a.service"
        name = "files/etc/systemd/system/firecontroller-a.service"
        safe = "[Service]\nEnvironment=S3_SECRET_KEY_FILE=/operator/key\nExecStart=/bin/tool --secret-key-ref key-reference\n"
        path.write_text(safe)
        f.run_tool()
        self.assertIsNone(backup_key.looks_secret(safe, []))
        self.assertEqual(f.setup_files()[name], "[Service]\n")
        self.assertIn(name + " line 2", f.setup_files()["OMITTED.txt"])
        self.assertIn(name + " line 3", f.setup_files()["OMITTED.txt"])
        for line in ("Environment=S3_SECRET_KEY=" + self.literal,
                     "ExecStart=/bin/tool --secret-key " + self.literal):
            with self.subTest():
                path.write_text("[Service]\n" + line + "\n")
                said = f.run_tool(code=1)
                self.assertNotIn(self.literal, said)
                self.assertNotIn(name, f.setup_files())
                self.assertEqual(json.loads(f.result.read_text())["problem"], "set-up files")
        path.write_text(safe)

        def deployment(name, env):
            return {"kind": "Deployment", "metadata": {"name": name}, "spec": {"env": env}}
        reference = deployment("reference", [
            {"name": "SECRET_KEY_FILE", "value": "/operator/key"},
            {"name": "secretKeyRef", "value": "key-name"},
            {"name": "SECRET_KEY", "valueFrom": {"secretKeyRef": {"name": "existing", "key": "secret_key"}}},
        ])
        items = [reference] + [deployment(name, [{"name": key, "value": self.literal}])
                               for name, key in (("underscored", "SECRET_KEY"), ("camel", "secretKey"), ("prefixed", "AWS_SECRET_KEY"))]
        files, omitted = self.archive(items)
        self.assertEqual(set(files), {"kubernetes/deployment-reference.json"})
        self.assertEqual(json.loads(files["kubernetes/deployment-reference.json"]),
                         {"kind": "Deployment", "metadata": reference["metadata"], "spec": {}})
        self.assertEqual(len(omitted), 3)

    def test_adjacent_yaml_name_value_pairs_in_either_order(self):
        v = self.literal
        payloads = {
            "name-first": f"env:\n  - name: SMTP_PASS\n    value: {v}\n",
            "value-first": f"env:\n  - value: {v}\n    name: SMTP_PASS\n",
            "quoted": f'env:\n  - "name": "SECRET_KEY" # name\n    value: "{v}" # value\n',
            "plain-mapping": f"name: SECRET_KEY\nvalue: '{v}'\n",
            "comment-between": f"env:\n  - name: SMTP_PASS\n    # comment\n    value: {v}\n",
            "safe-feature": "env:\n  - name: FEATURE\n    value: enabled\n",
            "safe-file": "env:\n  - value: /operator/key\n    name: SECRET_KEY_FILE\n",
            "safe-ref": "env:\n  - name: SECRET_KEY\n    valueFrom:\n      secretKeyRef:\n        name: reference\n        key: secret_key\n",
            "safe-separate-items": "items:\n  - name: SMTP_PASS\n  - value: ordinary\n",
            "safe-different-level": "name: SMTP_PASS\nother:\n  value: ordinary\n",
            "safe-empty": 'env:\n  - name: SMTP_PASS\n    value: "" # no value\n',
        }
        items = [{"kind": "ConfigMap", "metadata": {"name": name}, "data": {"config.yaml": text}}
                 for name, text in payloads.items()]
        files, omitted = self.archive(items)
        safe = {name for name in payloads if name.startswith("safe-")}
        self.assertEqual(set(files), {f"kubernetes/configmap-{name}.json" for name in safe})
        self.assertEqual(len(omitted), len(payloads)-len(safe))
        for name in safe:
            self.assertFalse(backup_key.yaml_named_pair(payloads[name]))
            self.assertEqual(json.loads(files[f"kubernetes/configmap-{name}.json"]),
                             {"kind": "ConfigMap", "metadata": {"name": name}})

    def test_nested_json_any_kubernetes_object_preserves_middleware_references(self):
        embedded = json.dumps({"env": [{"name": "SMTP_PASS", "value": self.literal}]})
        safe = json.dumps({"env": [{"name": "FEATURE", "value": "enabled"}],
                           "args": ["--secret-key-file", "/operator/key"]})
        def item(kind, name, encoded):
            return {"kind": kind, "metadata": {"name": name, "annotations": {"app-config": encoded}}}
        def middleware(name, encoded, reference="auth-reference"):
            return dict(item("Middleware", name, encoded), apiVersion="traefik.io/v1alpha1",
                        spec={"basicAuth": {"secret": reference}})
        deployment = item("Deployment", "app-env", safe)
        deployment["spec"] = {"template": {"spec": {"containers": [
            {"env": [{"name": "APP_CONFIG", "value": embedded}]}]}}}
        controls = [item("Deployment", "safe-json", safe), middleware("safe-auth", safe)]
        items = controls + [deployment, item("Service", "nested", embedded),
                 item("ConfigMap", "nested-annotation", embedded), middleware("nested", embedded),
                 middleware("known-reference", safe, "syntheticknownvalue"),
                 item("Deployment", "known-nested", '{"plain":"synthetic\\u006bnownvalue"}'),
                 item("Deployment", "malformed", '{"env":['),
                 item("Deployment", "depth", "[" * 80 + "0" + "]" * 80)]
        files, omitted = self.archive(items)
        self.assertEqual(set(files), {"kubernetes/deployment-safe-json.json", "kubernetes/middleware-safe-auth.json"})
        self.assertEqual(len(omitted), len(items)-len(controls))
        for control in controls:
            path = f"kubernetes/{control['kind'].lower()}-{control['metadata']['name']}.json"
            self.assertIsNone(backup_key.kubernetes_embedded_json_problem(control, []))
            self.assertEqual(json.loads(files[path]), dict(control, metadata={"name": control["metadata"]["name"]}))

    def test_unrecognized_values_never_enter_setup_or_omission_report(self):
        f = self.fixture
        private = "anordinaryunrecognizedsetting"
        f.catalog.write_text(json.dumps({"version": 1, "capabilities": [
            {"id": "hosted", "channels": ["hosted"], "extra": private,
             "authentication_environment": {"HOME": "/operator/home", private: private}}]}))
        f.put("etc/systemd/system/firecontroller-a.service",
              "[Service]\nUser=firecontroller\nNewOption=" + private + "\nExecStart=/bin/tool " + private + "\n")
        f.put("etc/firecontroller/future.json", json.dumps({"version": 1, private: "anything"}))
        env = {"name": "DB", "valueFrom": {"secretKeyRef": {"name": "db", "key": "access"}}}
        item = {"kind": "Deployment", "metadata": {"name": "app", "annotations": {private: private}},
                "spec": {"replicas": 2, "template": {"spec": {"containers": [
                    {"name": "app", "env": [env, {"name": "UNKNOWN", "value": private}],
                     "future": [{"name": "unrecognized", "value": private}]}]}}}}
        with mock.patch.object(backup_key, "cluster_inventory", return_value=[item]):
            body, failures = backup_key.setup_files(f.host, [], "example")
        self.assertEqual(failures, [])
        with zipfile.ZipFile(io.BytesIO(body)) as archive:
            files = {k: archive.read(k).decode() for k in archive.namelist()}
        self.assertNotIn(private, str(files))
        self.assertNotIn("files/etc/firecontroller/future.json", files)
        self.assertEqual(files["files/etc/systemd/system/firecontroller-a.service"], "[Service]\nUser=firecontroller\n")
        catalog = json.loads(files["files/var/lib/firecontroller/operator-hosted-v1/catalog.json"])
        self.assertEqual(catalog, {"version": 1, "capabilities": [
            {"id": "hosted", "channels": ["hosted"], "authentication_environment": {"HOME": "/operator/home"}}]})
        spec = json.loads(files["kubernetes/deployment-app.json"])["spec"]
        self.assertEqual(spec["replicas"], 2)
        self.assertEqual(spec["template"]["spec"]["containers"], [{"name": "app", "env": [env, {"name": "UNKNOWN"}]}])
        self.assertIn("containers[0].env[1].value", files["OMITTED.txt"])
        self.assertIn("unsupported local setup file", files["OMITTED.txt"])
