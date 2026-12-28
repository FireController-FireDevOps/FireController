"""Synthetic Kubernetes discovery and optional-resource inventory regressions."""
import json
import sys
import unittest

import test_backup_key


BUILTINS = ("deployments.apps", "services", "ingresses.networking.k8s.io", "configmaps",
            "networkpolicies.networking.k8s.io", "persistentvolumeclaims")
OPTIONAL = ("certificates.cert-manager.io", "ingressroutes.traefik.io",
            "middlewares.traefik.io", "clusterissuers.cert-manager.io")


class BackupKeyOptionalKinds(unittest.TestCase):
    def setUp(self):
        self.fixture = test_backup_key.BackupKey()
        self.fixture.setUp()
        self.addCleanup(self.fixture.doCleanups)
        self.settings = self.fixture.root / "kubectl-settings"
        self.calls = self.fixture.root / "kubectl-calls"
        self.fixture.kubectl.write_text("""#!%s
import json, pathlib, sys
settings = json.loads(pathlib.Path(%r).read_text())
calls = pathlib.Path(%r)
args = sys.argv[1:]
with calls.open("a") as out: out.write(json.dumps(args) + "\\n")
builtins = %r
optional = %r
present = settings["present"]
mode = settings["mode"]
if args[0] == "api-resources":
    if mode == "discovery-failed": sys.exit("cluster-detail")
    if mode == "discovery-malformed": print('{"items": []}'); sys.exit(0)
    if mode == "discovery-partial": print("configmaps"); sys.exit(0)
    print("\\n".join(list(builtins) + present))
    sys.exit(0)
selector = args[args.index("get") + 1]
if "," in selector:
    if set(selector.split(",")) != {name.split(".")[0] for name in builtins}: sys.exit("cluster-detail")
    if mode == "required-failed": sys.exit("cluster-detail")
    items = [] if mode == "required-empty" else [{"kind":"Deployment","metadata":{"name":"one"}}]
else:
    if selector not in optional or selector not in present or mode == "present-failed": sys.exit("cluster-detail")
    items = [{"kind":"IngressRoute","metadata":{"name":"route"}}] if selector == "ingressroutes.traefik.io" else []
print(json.dumps({"items":items}))
""" % (sys.executable, str(self.settings), str(self.calls), BUILTINS, OPTIONAL))

    def configure(self, present=(), mode="healthy"):
        self.settings.write_text(json.dumps({"present": list(present), "mode": mode}))
        self.calls.unlink(missing_ok=True)

    def commands(self):
        return [json.loads(line) for line in self.calls.read_text().splitlines()]

    def test_absent_crds_do_not_prevent_setup_refresh(self):
        self.configure()
        self.fixture.run_tool()
        names = self.fixture.setup_files()
        self.assertIn("kubernetes/deployment-one.json", names)
        self.assertEqual([name for name in names if name.startswith("kubernetes/")],
                         ["kubernetes/deployment-one.json"])
        calls = self.commands()
        self.assertEqual(sum(args[0] == "api-resources" for args in calls), 1)
        self.assertEqual(len(calls), 3, "only the first missing optional kind needed a GET")

    def test_present_empty_optional_kinds_and_ingressroutes(self):
        self.configure(OPTIONAL)
        self.fixture.run_tool()
        names = self.fixture.setup_files()
        self.assertIn("kubernetes/ingressroute-route.json", names)
        self.assertIn("kubernetes/deployment-one.json", names)
        calls = self.commands()
        self.assertFalse(any(args[0] == "api-resources" for args in calls))
        self.assertIn(["-n", "firecontroller", "get", "ingressroutes.traefik.io", "-o", "json"], calls)
        self.assertIn(["get", "clusterissuers.cert-manager.io", "-o", "json"], calls)

    def test_query_or_discovery_failure_keeps_last_good_archive(self):
        self.configure(OPTIONAL)
        self.fixture.run_tool()
        old = self.fixture.setup_files()
        cases = ((OPTIONAL, "present-failed"), ((), "discovery-failed"),
                 ((), "discovery-malformed"), ((), "discovery-partial"),
                 ((), "required-failed"), ((), "required-empty"))
        for present, mode in cases:
            with self.subTest(mode=mode):
                self.configure(present, mode)
                said = self.fixture.run_tool("--tries", "2", "--pause", "0", code=1)
                self.assertNotIn("cluster-detail", said)
                self.assertEqual(self.fixture.setup_files(), old)
                self.assertEqual(json.loads(self.fixture.result.read_text())["problem"], "set-up files")
                if mode.startswith("required"):
                    self.assertFalse(any(args[0] == "api-resources" for args in self.commands()))


if __name__ == "__main__":
    unittest.main()
