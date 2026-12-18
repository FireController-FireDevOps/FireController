import fcntl
import hashlib
import io
import json
import os
from pathlib import Path
import time
import sys
import unittest

from artifact_test_fixtures import captured_report, temporary_root
from unittest.mock import patch

import artifact_operation as operation
import artifact_retention
import artifact_inspect as inspector
from artifact_retention import Refuse


class InspectorArgumentTests(unittest.TestCase):
    def test_inspector_argument_status_is_distinct_from_headroom_status(self):
        valid = ["inspection", "--config", "/unused", "--lock-file", "/unused"]
        for argv, status, output in ((valid[:3], 1, "required"),
                                     (valid + ["--unrecognized"], 1, "unrecognized arguments"),
                                     (["inspection", "--help"], 0, "--lock-file")):
            stdout, stderr = io.StringIO(), io.StringIO()
            with (self.subTest(argv=argv), patch("sys.argv", argv),
                  patch("sys.stdout", stdout), patch("sys.stderr", stderr),
                  patch.object(inspector, "inspect") as inspect,
                  patch.object(inspector, "require_entrypoint_stdio") as check,
                  self.assertRaises(SystemExit) as stopped):
                inspector.main()
            inspect.assert_not_called()
            check.assert_not_called()
            self.assertEqual(stopped.exception.code, status)
            self.assertIn(output, stderr.getvalue() if status else stdout.getvalue())

        for alert in (False, True):
            stdout = io.StringIO()
            with (self.subTest(headroom_alert=alert), patch("sys.argv", valid),
                  patch("sys.stdout", stdout), patch.object(inspector, "require_entrypoint_stdio"),
                  patch.object(inspector, "inspect", return_value={"headroom_alert": alert}) as inspect):
                if alert:
                    with self.assertRaises(SystemExit) as stopped:
                        inspector.main()
                    self.assertEqual(stopped.exception.code, 2)
                else:
                    self.assertIsNone(inspector.main())
                inspect.assert_called_once()
                self.assertEqual(stdout.getvalue(), '{"headroom_alert": ' + str(alert).lower() + '}\n')


class InspectorTests(unittest.TestCase):
    def setUp(self):
        self.root = temporary_root(self)
        self.config = self.root / "config.json"
        self.lease = self.root / "lease"
        self.lease.touch(mode=0o600)
        from types import SimpleNamespace
        fixture_time = time.time()
        clock = patch.object(inspector, "time", SimpleNamespace(time=lambda: fixture_time))
        clock.start()
        self.addCleanup(clock.stop)
        self.settings = {
            "root": str(self.root),
            "manifest": str(self.root / "enrollment.json"),
            "current_revision": "a" * 40,
            "verified_rollback_revision": "b" * 40,
            "valid_until": fixture_time + 23 * 3600,
        }

    def write(self, **fields):
        self.config.write_text(json.dumps(self.settings | fields))
        self.config.chmod(0o600)

    def test_dry_run_holds_existing_custody_and_writes_nothing(self):
        for explicit in ({}, {"apply": False}):
            with self.subTest(explicit=explicit):
                self.write(**explicit)
                before = {p.name: p.read_bytes() for p in self.root.iterdir()}

                def collect(options, lock):
                    self.assertFalse(options.apply)
                    self.assertEqual(os.fstat(lock.fileno()).st_ino, self.lease.stat().st_ino)
                    with self.lease.open("rb") as competing, self.assertRaises(BlockingIOError):
                        fcntl.flock(competing, fcntl.LOCK_EX | fcntl.LOCK_NB)
                    return {"mode": "dry-run",
                            "files": [{"path": "private/output", "state": "eligible"},
                                      {"path": "private/retained", "state": "retained",
                                       "reason": "active_reference"}],
                            "verified_bytes": 12, "removed_attributed_allocated_bytes": 0,
                            "free_bytes": 100, "headroom_alert": False}

                with patch.object(inspector, "collect_locked", side_effect=collect):
                    result = inspector.inspect(self.config, self.lease)
                self.assertEqual(result["dispositions"], {"eligible": 1, "retained": 1})
                self.assertEqual(result["reasons"], {"active_reference": 1})
                self.assertEqual(result["verified_bytes"], 12)
                self.assertEqual(result["free_bytes"], 100)
                self.assertNotIn("private/", json.dumps(result))
                self.assertEqual({p.name: p.read_bytes() for p in self.root.iterdir()}, before)

    def test_apply_and_unproven_custody_never_reach_collection(self):
        for fields in ({"apply": True}, {"apply": "false"}, {"valid_until": 0}, {"max_verify_bytes": 0},
                       {"result_directory": str(self.root)}):
            with self.subTest(fields=fields):
                self.write(**fields)
                with patch.object(inspector, "collect_locked") as collect, self.assertRaises(Refuse):
                    inspector.inspect(self.config, self.lease)
                collect.assert_not_called()

    def test_malformed_config_emits_a_refusal_report(self):
        cases = (
            ({"current_revision": None}, "distinct current and verified rollback revisions required"),
            ({"verified_rollback_revision": []}, "distinct current and verified rollback revisions required"),
            ({"valid_until": 10**320}, "release custody configuration expired or unbounded"),
            ({"valid_until": float("inf")}, "release custody configuration expired or unbounded"),
        )
        for fields, reason in cases:
            with self.subTest(fields=fields):
                self.write(**fields)
                with self.assertRaisesRegex(Refuse, reason):
                    inspector.configuration(self.config, time.time())
                args = ["artifact_inspect", "--config", str(self.config), "--lock-file", str(self.lease)]
                with (captured_report() as report, patch.object(sys, "argv", args),
                      patch.object(inspector, "require_entrypoint_stdio"),
                      patch.object(inspector, "collect_locked") as collect):
                    with self.assertRaises(SystemExit) as caught:
                        inspector.main()
                    self.assertEqual(caught.exception.code, 1)
                    report.seek(0)
                    self.assertEqual(json.load(report)["state"], "refused")
                collect.assert_not_called()

    def test_malformed_enrollment_emits_a_refusal_report(self):
        import subprocess
        import sys

        self.write()
        manifest = self.root / "enrollment.json"
        receipt_path = self.root / "terminal.json"
        identical = b"fixture"
        for name in ("output", "recovery"):
            (self.root / name).write_bytes(identical)
        entry = dict(path="output", recovery_path="recovery", revision="c" * 40,
                     sha256=hashlib.sha256(identical).hexdigest(), expires_at=1,
                     kind="build", terminal=True)

        def enrollment(fields):
            manifest.write_text(json.dumps({"version": 1, "workflow_receipt": receipt_path.name,
                                           "artifacts": [entry | fields]}))

        for fields, diagnostic in (({"expires_at": 10**320}, "finite enrollment expiry"),
                                   ({"sha256": 123}, "valid SHA-256 enrollment digest")):
            with self.subTest(fields=fields):
                receipt_path.unlink(missing_ok=True)
                operation.receipt_witness_path(receipt_path).unlink(missing_ok=True)
                enrollment({})
                receipt = operation.execute(self.root, self.lease, [sys.executable, "-c", "pass"], manifest)
                # Keep real receipt, custody and validator checks; ambient hosts
                # can deny unrelated process inventory even for this dry run.
                def snapshot():
                    return {
                        p.relative_to(self.root): (p.stat().st_ino, p.stat().st_mode,
                                                   p.read_bytes() if p.is_file() else None)
                        for p in self.root.rglob("*")
                    }

                args = ["artifact_inspect", "--config", str(self.config), "--lock-file", str(self.lease)]

                def invoke(expected_code):
                    with (captured_report() as report, patch.object(sys, "argv", args),
                          patch.object(inspector, "require_entrypoint_stdio"),
                          patch.object(artifact_retention, "active_paths", return_value=[])):
                        if expected_code:
                            with self.assertRaises(SystemExit) as caught:
                                inspector.main()
                            self.assertEqual(caught.exception.code, expected_code)
                        else:
                            inspector.main()
                        report.seek(0)
                        return json.load(report)

                before = snapshot()
                self.assertEqual(invoke(0)["mode"], "dry-run")
                self.assertEqual(snapshot(), before)
                enrollment(fields)
                receipt["manifest_sha256"] = hashlib.sha256(manifest.read_bytes()).hexdigest()
                receipt_path.write_text(json.dumps(receipt))
                with self.assertRaisesRegex(Refuse, diagnostic):
                    inspector.inspect(self.config, self.lease)
                self.assertEqual(invoke(1)["state"], "refused")
                process = subprocess.run(
                    [sys.executable, inspector.__file__, "--config", str(self.config),
                     "--lock-file", str(self.lease)], capture_output=True, text=True, timeout=5)
                self.assertEqual(process.returncode, 1, process.stderr)
                self.assertEqual(json.loads(process.stdout)["state"], "refused")
                self.assertEqual(process.stderr, "")

    def test_nested_metadata_returns_refusal_from_both_entry_paths(self):
        import subprocess
        import sys

        manifest = self.root / "enrollment.json"
        self.write()
        normal_manifest = json.dumps({"version": 1, "workflow_receipt": "terminal.json", "artifacts": []})
        manifest.write_text(normal_manifest)
        operation.execute(self.root, self.lease, [sys.executable, "-c", "pass"], manifest)
        args = ["artifact_inspect", "--config", str(self.config), "--lock-file", str(self.lease)]
        with (captured_report() as report, patch.object(sys, "argv", args),
              patch.object(inspector, "require_entrypoint_stdio"),
              patch.object(artifact_retention, "active_paths", return_value=[])):
            inspector.main()
            report.seek(0)
            self.assertEqual(json.load(report)["mode"], "dry-run")
        nested = "[" * 1200 + "0" + "]" * 1200
        for destination in (self.config, manifest):
            with self.subTest(destination=destination.name):
                self.write()
                manifest.write_text(normal_manifest)
                destination.write_text(nested)
                result = subprocess.run(
                    [sys.executable, inspector.__file__, "--config", str(self.config),
                     "--lock-file", str(self.lease)], capture_output=True, text=True, timeout=5)
                self.assertEqual(result.returncode, 1, result.stderr)
                self.assertEqual(json.loads(result.stdout)["state"], "refused")
                self.assertEqual(result.stderr, "")

    def test_path_resolution_runtime_errors_receive_json_refusal(self):
        import sys
        self.write()
        manifest = Path(self.settings["manifest"])
        manifest.write_text(json.dumps({"version": 1, "workflow_receipt": "terminal.json", "artifacts": []}))
        operation.execute(self.root, self.lease, [sys.executable, "-c", "pass"], manifest)
        with patch.object(artifact_retention, "active_paths", return_value=[]):
            self.assertEqual(inspector.inspect(self.config, self.lease)["mode"], "dry-run")
        for field in ("root", "manifest", "lease"):
            with self.subTest(field=field):
                needle = self.lease if field == "lease" else Path(json.loads(self.config.read_text())[field])
                resolve = Path.resolve
                injected = RuntimeError("simulated Python 3.12 path resolution failure")
                def broken(path, *args, **kwargs):
                    if path == needle:
                        raise injected
                    return resolve(path, *args, **kwargs)
                with patch.object(Path, "resolve", broken), self.assertRaises(Refuse) as refused:
                    inspector.inspect(self.config, self.lease)
                self.assertIs(refused.exception.__cause__, injected)

    def test_refused_direct_invocation_does_not_write_bytecode(self):
        import shutil
        import subprocess
        import sys

        tools = self.root / "fresh"
        tools.mkdir()
        source = Path(inspector.__file__).parent
        for name in ("artifact_inspect.py", "artifact_retention.py"):
            shutil.copyfile(source / name, tools / name)
        env = dict(os.environ)
        env.pop("PYTHONDONTWRITEBYTECODE", None)
        cache = self.root / "pycache"
        cache.mkdir()
        env["PYTHONPYCACHEPREFIX"] = str(cache)
        for flags in (["-B"], []):
            with self.subTest(flags=flags):
                process = subprocess.run(
                    [sys.executable, *flags, str(tools / "artifact_inspect.py"),
                     "--config", str(self.config), "--lock-file", str(self.lease)],
                    capture_output=True, text=True, timeout=5, env=env)
                self.assertEqual(process.returncode, 1, process.stderr)
                self.assertEqual(json.loads(process.stdout)["state"], "refused")
                if flags:
                    self.assertEqual(list(cache.iterdir()), [])
                # The interpreter may cache stdlib imports before the script
                # can set its guard; it must not cache the local helper.
                self.assertEqual(list(cache.rglob("artifact_retention*.pyc")), [])
                self.assertEqual(sorted(p.name for p in tools.iterdir()), ["artifact_retention.py", "artifact_inspect.py"])

    def test_ambiguous_duplicate_apply_flag_fails_closed(self):
        self.write(apply=False)
        self.config.write_text('{"apply": true, ' + self.config.read_text()[1:])
        with patch.object(inspector, "collect_locked") as collect, self.assertRaises(Refuse):
            inspector.inspect(self.config, self.lease)
        collect.assert_not_called()

    def test_busy_or_missing_lease_not_replaced(self):
        self.config.write_text("malformed fixture")
        self.config.chmod(0o600)
        with self.lease.open("rb") as held, patch.object(inspector, "bounded_regular_file") as read:
            fcntl.flock(held, fcntl.LOCK_EX)
            with self.assertRaises(BlockingIOError):
                inspector.inspect(self.config, self.lease)
            read.assert_not_called()
        absent = self.root / "missing"
        with self.assertRaises(FileNotFoundError):
            inspector.inspect(self.config, absent)
        self.assertFalse(absent.exists())
